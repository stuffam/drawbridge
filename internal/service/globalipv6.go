package service

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/stuffam/drawbridge/internal/ipam"
	"github.com/stuffam/drawbridge/internal/model"
	"github.com/stuffam/drawbridge/internal/store"
)

// Global IPv6 (docs/superpowers/specs/2026-12-23-global-ipv6-design.md): turning it on and off,
// following the uplink's prefix, and each client's inbound switch. The reconciler does the rest.

// DefaultGlobalPrefixSettle is how long the current prefix must have been gone, and a new one
// usable, before the new one is adopted.
const DefaultGlobalPrefixSettle = 5 * time.Minute

// globalFollow is the prefix waiting to be adopted. It's kept in memory: a restart starts the
// wait over, and nothing is written until the prefix is adopted.
type globalFollow struct {
	mu        sync.Mutex
	candidate netip.Prefix
	since     time.Time
}

func (s *Service) globalSettle() time.Duration {
	if s.GlobalPrefixSettle > 0 {
		return s.GlobalPrefixSettle
	}
	return DefaultGlobalPrefixSettle
}

// usablePrefixes returns the public prefixes the uplinks have now.
func (s *Service) usablePrefixes() []netip.Prefix {
	if s.Rec.Global == nil {
		return nil
	}
	var out []netip.Prefix
	for _, g := range s.Rec.Global() {
		out = append(out, g.Prefix)
	}
	return out
}

// pickPrefix returns the prefix to use of the detected ones: one that was used before, the most
// recent first, else the first detected. It returns false when there is none.
func pickPrefix(stored, detected []netip.Prefix) (netip.Prefix, bool) {
	for _, p := range stored {
		if slices.Contains(detected, p) {
			return p, true
		}
	}
	if len(detected) == 0 {
		return netip.Prefix{}, false
	}
	return detected[0], true
}

// turnOnGlobal turns global IPv6 on in st, with a prefix from those detected. The tag is made
// the first time and never changes, so that clients keep their addresses.
func turnOnGlobal(st *model.Settings, detected []netip.Prefix) error {
	if !st.IPv6.IsValid() {
		return &model.InvalidError{Err: errors.New("the VPN has no IPv6 subnet")}
	}
	prefix, ok := pickPrefix(st.GlobalPrefixes, detected)
	if !ok {
		return &model.InvalidError{Err: errors.New("the host has no global IPv6 /64 on its uplink to share")}
	}
	if st.GlobalTag == 0 {
		tag, err := ipam.NewGlobalTag(nil)
		if err != nil {
			return err
		}
		st.GlobalTag = tag
	}
	st.UseGlobalPrefix(prefix)
	st.GlobalIPv6 = true
	return nil
}

// FollowGlobalPrefix adopts the uplink's new prefix once the current one has been unusable, and
// the new one usable, for the settle time. The daemon calls it on each drift tick, before Sync.
// While global IPv6 is off, or no prefix is usable, it changes nothing. A settings change on
// probation makes it wait: the clock keeps running, and a later tick adopts the prefix.
func (s *Service) FollowGlobalPrefix(ctx context.Context) {
	st, err := s.Store.Settings(ctx)
	if err != nil {
		s.Log.Warn("can't follow the uplink's global IPv6 prefix", "err", err)
		return
	}
	f := &s.globalFollow
	f.mu.Lock()
	defer f.mu.Unlock()
	if !st.GlobalIPv6 || len(st.GlobalPrefixes) == 0 {
		f.candidate = netip.Prefix{}
		return
	}
	current := st.GlobalPrefixes[0]
	detected := s.usablePrefixes()
	next, ok := pickPrefix(st.GlobalPrefixes, detected)
	if !ok || slices.Contains(detected, current) {
		f.candidate = netip.Prefix{}
		return
	}
	// Among prefixes never used, keep waiting for the same one while it's there, even if
	// another that sorts earlier appears.
	if !slices.Contains(st.GlobalPrefixes, next) && slices.Contains(detected, f.candidate) {
		next = f.candidate
	}
	if next != f.candidate {
		f.candidate, f.since = next, s.now()
		return
	}
	if s.now().Sub(f.since) < s.globalSettle() {
		return
	}
	ctx = WithActor(ctx, Actor{Name: "drawbridge", Via: ViaSystem})
	_, applied, err := s.changeSettings(ctx,
		Event{Kind: "server.global_prefix_changed", Category: CategorySystem}, "the new global IPv6 prefix", false,
		func(st *model.Settings) error {
			// The settings may have changed since they were read above.
			if st.GlobalIPv6 && len(st.GlobalPrefixes) > 0 && st.GlobalPrefixes[0] == current {
				st.UseGlobalPrefix(next)
			}
			return nil
		}, prefixChange)
	switch {
	case errors.Is(err, store.ErrChangePending):
	case err != nil:
		s.Log.Error("can't adopt the uplink's new global IPv6 prefix", "err", err)
	default:
		f.candidate = netip.Prefix{}
		if w := applied.Warning(); w != "" {
			s.Log.Warn("adopted the uplink's new global IPv6 prefix", "warning", w)
		}
	}
}

// prefixChange describes an adopted prefix, for the event log.
func prefixChange(a, b model.Settings) map[string]string {
	if len(a.GlobalPrefixes) == 0 || len(b.GlobalPrefixes) == 0 || a.GlobalPrefixes[0] == b.GlobalPrefixes[0] {
		return nil
	}
	return map[string]string{"from": a.GlobalPrefixes[0].String(), "to": b.GlobalPrefixes[0].String()}
}

// SetInboundIPv6 allows (true) or blocks (false) connections that a client didn't start from
// reaching its global IPv6 address. Setting the value it already has does nothing.
func (s *Service) SetInboundIPv6(ctx context.Context, ref store.Ref, allowed bool) (model.Client, Applied, error) {
	before, err := s.Store.Client(ctx, ref)
	if err != nil {
		return model.Client{}, Applied{}, err
	}
	if before.InboundIPv6 == allowed {
		return before, Applied{}, nil
	}
	c, err := s.Store.SetInboundIPv6(ctx, store.ByID(before.ID), allowed)
	if err != nil {
		return model.Client{}, Applied{}, err
	}
	what := "blocked"
	if allowed {
		what = "allowed"
	}
	s.record(ctx, Event{Kind: "client.inbound_" + what, Client: &c})
	return c, s.apply(ctx, "the client's inbound setting"), nil
}
