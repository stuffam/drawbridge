package service

import (
	"context"
	"errors"
	"net/netip"
	"slices"

	"github.com/stuffam/drawbridge/internal/diag"
	"github.com/stuffam/drawbridge/internal/firewall"
	"github.com/stuffam/drawbridge/internal/tlscert"
	"github.com/stuffam/drawbridge/internal/wg"
)

// ErrNoDiagnostics means the daemon has no host to run the diagnostics against.
var ErrNoDiagnostics = errors.New("this daemon can't run the diagnostics")

// Diagnose runs the host checks behind `drawbridge doctor` (docs/PLAN.md §6.6). It reads
// the host and the network and changes nothing, so it records no event.
func (s *Service) Diagnose(ctx context.Context) ([]diag.Check, error) {
	if s.Diag == nil {
		return nil, ErrNoDiagnostics
	}
	st, err := s.Store.Settings(ctx)
	if err != nil {
		return nil, err
	}
	in := diag.Input{
		Interface:    st.Interface,
		IPv4:         st.IPv4,
		IPv6:         st.IPv6,
		EndpointHost: st.EndpointHost,
		DNS:          st.DNS,
		GlobalIPv6:   st.GlobalIPv6,
	}
	if st.GlobalIPv6 && len(st.GlobalPrefixes) > 0 {
		in.GlobalPrefix = st.GlobalPrefixes[0]
	}
	switch dev, err := s.WG.Device(st.Interface); {
	case err == nil:
		in.TunnelUp, in.Peers = true, len(dev.Peers)
	case !errors.Is(err, wg.ErrNoDevice):
		in.TunnelErr = err
	}
	clients, err := s.Store.Clients(ctx)
	if err != nil {
		return nil, err
	}
	// An outdated config can have another cause, so it only says something about addresses
	// while a former prefix is kept.
	if st.GlobalIPv6 && len(st.FormerGlobalPools()) > 0 {
		for _, c := range clients {
			if configOutdated(st, c) {
				in.GlobalStale++
			}
		}
	}
	if s.Rec != nil && s.Rec.Firewall != nil {
		if state, err := s.Rec.FirewallState(ctx, st, clients); err != nil {
			in.FirewallErr = err
		} else {
			// An unchecked table is one the daemon hasn't applied yet (it does at its first
			// reconcile): it's loaded, and nothing says it differs.
			in.FirewallLoaded = state != firewall.TableMissing
			in.FirewallDiffers = state == firewall.TableDiffers
		}
	}

	// Only the server's own VPN addresses can be tested, and only when clients are told
	// to use them; a public resolver is the admin's or the internet's to keep up.
	srv, err := st.ServerAddrs()
	if err != nil {
		return nil, err
	}
	var own []netip.Addr
	for _, a := range []netip.Addr{srv.IPv4, srv.IPv6} {
		if a.IsValid() && slices.Contains(st.DNS, a) {
			own = append(own, a)
		}
	}
	for _, p := range s.probeAddrs(ctx, own) {
		in.DNSProbes = append(in.DNSProbes, diag.DNSResult{Address: p.Address, Answered: p.Answered, Detail: p.Detail})
	}
	// The certificate can change while the daemon runs, so it's read now and not at startup.
	host := *s.Diag
	if s.TLS != nil {
		info := s.TLS.Info()
		host.CertNotAfter, host.CertUploaded = info.NotAfter, info.Source == tlscert.Uploaded
	}
	return diag.Run(ctx, host, in), nil
}
