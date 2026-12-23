//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vishvananda/netns"
)

const (
	// The /64 the server's network is renumbered to, as an ISP does.
	newSrvAddr6, newSrvGW6 = "2001:db8:9::1", "2001:db8:9::fe"
	// A proxy entry that something else on the host made.
	foreignProxy = "2001:db8:1::beef"
	inboundPort  = "8081"
)

// proxies returns the addresses the kernel has proxy NDP entries for on the server's uplink.
func (s *server) proxies() []string {
	s.t.Helper()
	var addrs []string
	for line := range strings.Lines(run(s.t, "ip", "-n", s.tp.srv, "-6", "neigh", "show", "proxy", "dev", "srv0")) {
		if f := strings.Fields(line); len(f) > 0 {
			addrs = append(addrs, f[0])
		}
	}
	slices.Sort(addrs)
	return addrs
}

func wantProxies(t *testing.T, srv *server, what string, want ...string) {
	t.Helper()
	slices.Sort(want)
	eventually(t, 10*time.Second, what, func() error {
		if got := srv.proxies(); !slices.Equal(got, want) {
			return fmt.Errorf("the uplink's proxy entries are %v, want %v", got, want)
		}
		return nil
	})
}

// globalIn returns the config's address in prefix.
func globalIn(t *testing.T, cfg clientConfig, prefix string) string {
	t.Helper()
	for _, a := range cfg.addrs {
		if netip.MustParsePrefix(prefix).Contains(a.Addr()) {
			return a.Addr().String()
		}
	}
	t.Fatalf("the config's addresses %v have none in %s", cfg.addrs, prefix)
	return ""
}

// startInbound accepts connections in the client's namespace at addr, and tells each caller the
// source address it came from.
func startInbound(t *testing.T, tp *topology, addr string) {
	t.Helper()
	var ln net.Listener
	var err error
	inNS(t, tp.cliNS, func() { ln, err = net.Listen("tcp", net.JoinHostPort(addr, inboundPort)) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			host, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
			_, _ = io.WriteString(conn, host)
			_ = conn.Close()
		}
	}()
}

// dialInbound connects from src, in ns, to the client's listener at addr, and returns the source
// address the client saw.
func dialInbound(t *testing.T, ns netns.NsHandle, src, addr string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(src)}}
	var conn net.Conn
	var err error
	inNS(t, ns, func() { conn, err = d.DialContext(ctx, "tcp", net.JoinHostPort(addr, inboundPort)) })
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	b, err := io.ReadAll(conn)
	return string(b), err
}

// inboundSources are where connections to a client come from: a host on the server's own network
// (its router, at lan), and one on the internet, behind that router.
func inboundSources(lan string) map[string]string {
	return map[string]string{"the LAN": lan, "the internet": web6}
}

func wantInboundBlocked(t *testing.T, tp *topology, lan, addr string) {
	t.Helper()
	for name, src := range inboundSources(lan) {
		got, err := dialInbound(t, tp.netNS, src, addr)
		var nerr net.Error
		if !errors.As(err, &nerr) || !nerr.Timeout() {
			t.Errorf("a connection to %s from %s: the client saw %q, err %v; want a timeout (dropped)", addr, name, got, err)
		}
	}
	// A timeout proves nothing if the packets never got as far as the server: it must have
	// answered for the client's address, so that what stopped them is its firewall.
	if !answersFor(t, tp, addr) {
		t.Errorf("the server didn't answer neighbor discovery for %s, so the firewall wasn't tested", addr)
	}
}

func wantInboundAllowed(t *testing.T, tp *topology, lan, addr string) {
	t.Helper()
	for name, src := range inboundSources(lan) {
		eventually(t, 15*time.Second, "a connection to "+addr+" from "+name, func() error {
			got, err := dialInbound(t, tp.netNS, src, addr)
			if err == nil && got != src {
				err = fmt.Errorf("the client saw source %s, want %s", got, src)
			}
			return err
		})
	}
}

// wantInboundUnanswered checks that connections to a client that has never connected get past the
// firewall: WireGuard has nowhere to send them and says so at once, where a drop is silent.
func wantInboundUnanswered(t *testing.T, tp *topology, lan, addr string) {
	t.Helper()
	for name, src := range inboundSources(lan) {
		if _, err := dialInbound(t, tp.netNS, src, addr); !errors.Is(err, syscall.EHOSTUNREACH) {
			t.Errorf("a connection to %s from %s: err %v, want %v", addr, name, err, syscall.EHOSTUNREACH)
		}
	}
}

// answersFor reports whether the server's network has a link-layer address for addr, which only
// the server's proxy entry can have given it.
func answersFor(t *testing.T, tp *topology, addr string) bool {
	t.Helper()
	return strings.Contains(run(t, "ip", "-n", tp.net, "-6", "neigh", "show", addr, "dev", "n-srv"), "lladdr")
}

// Clients' own public addresses, in the kernel: what the internet sees as the source, what can
// connect to a client, and which addresses the server answers for on its network.
func TestGlobalIPv6(t *testing.T) {
	tp := newTopology(t)
	startWeb(t, tp)
	srv := newServer(t, tp)
	ip := func(ns string, args ...string) { run(t, "ip", append([]string{"-n", ns}, args...)...) }
	// The package's sysctl file does this on a real host.
	srv.sh("echo 1 >/proc/sys/net/ipv6/conf/all/proxy_ndp")

	srv.tunnel("up")
	srv.startDaemonWith("--drift-interval", "1s", "--global-prefix-settle", "2s")
	srv.cli("server", "set", "--endpoint", srvAddr4, "--global-ipv6=true")
	srv.cli("client", "add", "phone")
	// The tablet never connects. It's here for what the server does about a second client.
	srv.cli("client", "add", "tablet")
	config := func(t *testing.T, name string) clientConfig {
		t.Helper()
		return parseConfigWith(t, srv.cli("client", "config", name), 3)
	}
	cfg := config(t, "phone")
	global := globalIn(t, cfg, "2001:db8:1::/64")
	tablet := globalIn(t, config(t, "tablet"), "2001:db8:1::/64")

	dev, err := srv.device()
	if err != nil {
		t.Fatal(err)
	}
	var vpn4, vpn6 netip.Prefix
	for _, a := range dev.Addrs {
		if a.Addr().Is4() {
			vpn4 = a.Masked()
		} else if a.Addr().IsPrivate() {
			vpn6 = a.Masked()
		}
	}
	cl := newClient(t, tp)
	configure := func(cfg clientConfig) {
		cl.configure(cfg, vpn4, vpn6)
		// The client's answers to the LAN go through the tunnel, as everything does on a phone.
		for _, router := range []string{srvGW6, newSrvGW6} {
			ip(tp.cli, "-6", "route", "add", router+"/128", "dev", "wgc")
		}
	}
	configure(cfg)

	// Each step starts from the state the one before left, so a failure ends the test.
	step := func(name string, fn func(t *testing.T)) {
		t.Helper()
		if !t.Run(name, fn) {
			t.FailNow()
		}
	}

	step("outbound keeps the client's own address", func(t *testing.T) {
		wantSource(t, cl, web6, global)
		wantSource(t, cl, web4, srvAddr4)
	})

	startInbound(t, tp, global)
	step("inbound is blocked by default", func(t *testing.T) {
		wantInboundBlocked(t, tp, srvGW6, global)
	})

	step("inbound works when allowed", func(t *testing.T) {
		srv.cli("client", "inbound", "phone", "allow")
		wantInboundAllowed(t, tp, srvGW6, global)
		// Allowing one client opens no other. That a drop can be told from an opening here is
		// checked by opening it.
		wantInboundBlocked(t, tp, srvGW6, tablet)
		srv.cli("client", "inbound", "tablet", "allow")
		wantInboundUnanswered(t, tp, srvGW6, tablet)
		srv.cli("client", "inbound", "tablet", "block")

		srv.cli("client", "inbound", "phone", "block")
		wantInboundBlocked(t, tp, srvGW6, global)
	})

	step("a link flap restores the entry", func(t *testing.T) {
		wantProxies(t, srv, "the clients' entries before the flap", global, tablet)
		ip(tp.srv, "link", "set", "srv0", "down")
		// The entries must be gone before the link is back, or finding them afterward shows
		// nothing. Whether the kernel or a reconcile removed them doesn't matter, and a reconcile
		// that began before the link went down may put them back for a moment.
		wantProxies(t, srv, "the entries to go with the link")
		ip(tp.srv, "link", "set", "srv0", "up")
		ip(tp.srv, "-6", "addr", "add", srvAddr6+"/64", "dev", "srv0", "nodad")
		ip(tp.srv, "route", "replace", "default", "via", srvGW4)
		ip(tp.srv, "-6", "route", "replace", "default", "via", srvGW6)
		wantProxies(t, srv, "the clients' entries after the flap", global, tablet)
		// The router's cached neighbor entry would hide a server that no longer answers.
		ip(tp.net, "-6", "neigh", "flush", "dev", "n-srv")
		wantSource(t, cl, web6, global)
	})

	step("a foreign entry survives", func(t *testing.T) {
		ip(tp.srv, "-6", "neigh", "add", "proxy", foreignProxy, "dev", "srv0")
		// The client's entry coming back shows that a reconcile ran with the foreign one there.
		ip(tp.srv, "-6", "neigh", "del", "proxy", global, "dev", "srv0")
		wantProxies(t, srv, "a reconcile that keeps the foreign entry", foreignProxy, global, tablet)
	})

	step("pausing stops answering", func(t *testing.T) {
		srv.cli("client", "pause", "phone")
		if got := srv.proxies(); slices.Contains(got, global) || len(got) != 2 {
			t.Fatalf("with the client paused, the proxy entries are %v, want only %s and %s", got, foreignProxy, tablet)
		}
		ip(tp.net, "-6", "neigh", "flush", "dev", "n-srv")
		if got, err := dialInbound(t, tp.netNS, srvGW6, global); err == nil {
			t.Fatalf("a paused client accepted a connection (it saw %s)", got)
		}
		if answersFor(t, tp, global) {
			t.Fatal("the server still answers for a paused client's address")
		}

		srv.cli("client", "resume", "phone")
		wantProxies(t, srv, "the client's entry after resuming", foreignProxy, global, tablet)
		ip(tp.net, "-6", "neigh", "flush", "dev", "n-srv")
		cl.setPeer(cfg) // a new handshake at once, rather than when WireGuard's timers start one
		wantSource(t, cl, web6, global)
	})

	const outdated, current = "outdated", "current"
	wantConfig := func(t *testing.T, want string) {
		t.Helper()
		for line := range strings.Lines(srv.cli("client", "list")) {
			// NAME, STATE, CONFIG, and so on.
			if f := strings.Fields(line); len(f) > 2 && f[0] == "phone" {
				if f[2] != want {
					t.Fatalf("client list has the config as %s, want %s", f[2], want)
				}
				return
			}
		}
		t.Fatal("client list doesn't have the client")
	}

	var newGlobal, newTablet string
	step("a new prefix keeps old configs", func(t *testing.T) {
		wantConfig(t, current)
		ip(tp.net, "-6", "addr", "add", newSrvGW6+"/64", "dev", "n-srv", "nodad")
		ip(tp.net, "-6", "addr", "del", srvGW6+"/64", "dev", "n-srv")
		ip(tp.srv, "-6", "addr", "add", newSrvAddr6+"/64", "dev", "srv0", "nodad")
		ip(tp.srv, "-6", "route", "replace", "default", "via", newSrvGW6)
		ip(tp.srv, "-6", "addr", "del", srvAddr6+"/64", "dev", "srv0")

		eventually(t, 20*time.Second, "the daemon to adopt the new prefix", func() error {
			if show := srv.cli("server", "show"); !strings.Contains(show, "addresses in 2001:db8:9:") {
				return fmt.Errorf("server show:\n%s", show)
			}
			return nil
		})
		// The client still has only its old address, which is translated now.
		wantSource(t, cl, web6, newSrvAddr6)
		wantSource(t, cl, web4, srvAddr4)
		wantConfig(t, outdated)

		cfg = config(t, "phone")
		newGlobal = globalIn(t, cfg, "2001:db8:9::/64")
		wantConfig(t, current)
		newTablet = globalIn(t, config(t, "tablet"), "2001:db8:9::/64")
		wantProxies(t, srv, "the entries to move to the new addresses", foreignProxy, newGlobal, newTablet)
		if err := cl.wg.Delete("wgc"); err != nil {
			t.Fatal(err)
		}
		configure(cfg)
		wantSource(t, cl, web6, newGlobal)

		// The new address is guarded as the old one was.
		startInbound(t, tp, newGlobal)
		wantInboundBlocked(t, tp, newSrvGW6, newGlobal)
		srv.cli("client", "inbound", "phone", "allow")
		wantInboundAllowed(t, tp, newSrvGW6, newGlobal)
		srv.cli("client", "inbound", "phone", "block")
	})

	step("turning it off", func(t *testing.T) {
		srv.cli("server", "set", "--global-ipv6=false")
		wantProxies(t, srv, "the clients' entries to go", foreignProxy)
		// The client's config still has the public address, and it's translated.
		wantSource(t, cl, web6, newSrvAddr6)
		wantSource(t, cl, web4, srvAddr4)
	})

	step("tunnel down leaves none of ours", func(t *testing.T) {
		srv.cli("server", "set", "--global-ipv6=true")
		wantProxies(t, srv, "the clients' entries with global IPv6 on again", foreignProxy, newGlobal, newTablet)
		srv.tunnel("down")
		time.Sleep(3 * time.Second) // three drift checks, which mustn't put it back
		if got := srv.proxies(); !slices.Equal(got, []string{foreignProxy}) {
			t.Fatalf("after tunnel down, the proxy entries are %v, want only %s", got, foreignProxy)
		}
	})
}
