package allocator

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The instances' addresses are ordered by address and then port, IPv4 before
// IPv6, numerically rather than as text, so 10.0.0.9 comes before 10.0.0.10
// on every instance. While none leads, the electable instance of the lowest
// address stands. One whose own address is not known stands only when no
// electable instance knows its own, and then that of the lowest id.
func TestPeersAreOrderedAndTheLowestElectableInstanceStands(t *testing.T) {
	addrs := []netip.AddrPort{
		netip.MustParseAddrPort("[fd00::1]:9116"),
		netip.MustParseAddrPort("10.0.0.10:9116"),
		netip.MustParseAddrPort("10.0.0.10:80"),
		netip.MustParseAddrPort("10.0.0.9:9116"),
		netip.MustParseAddrPort("[::1]:9116"),
		netip.MustParseAddrPort("192.168.0.1:9116"),
	}
	sort.Slice(addrs, func(i, j int) bool { return comparePeers(addrs[i], addrs[j]) < 0 })
	want := []string{"10.0.0.9:9116", "10.0.0.10:80", "10.0.0.10:9116", "192.168.0.1:9116", "[::1]:9116", "[fd00::1]:9116"}
	var got []string
	for _, a := range addrs {
		got = append(got, a.String())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ordered %v, want %v", got, want)
	}

	self := netip.MustParseAddrPort("10.0.0.10:9116")
	unknown := netip.AddrPort{}
	// peer is a live peer: its address, then e when it is electable, w when
	// it does not vote yet, k when it knows its own address, l when it leads
	// and f when it answered the last check, and its id after a colon.
	peer := func(spec string) livePeer {
		addr, rest, _ := strings.Cut(spec, " ")
		flags, id, _ := strings.Cut(rest, ":")
		has := func(f string) bool { return strings.Contains(flags, f) }
		at := netip.MustParseAddrPort(addr)
		return livePeer{at, peerAnswer{ID: id, Electable: has("e"), Waiting: has("w"), AddressKnown: has("k"), Leading: has("l")}, has("f"), at}
	}
	for what, c := range map[string]struct {
		self   netip.AddrPort
		waited bool
		others []string
		stands bool
	}{
		"lower than every other":               {self, false, []string{"10.0.0.11:9116 ek:a", "[fd00::1]:9116 ek:b"}, true},
		"an electable one lower":               {self, false, []string{"10.0.0.9:9116 ek:z", "10.0.0.11:9116 ek:a"}, false},
		"a lower one that sees no majority":    {self, false, []string{"10.0.0.9:9116 k:a"}, true},
		"a lower one that does not vote yet":   {self, false, []string{"10.0.0.9:9116 ewk:a"}, true},
		"as all start together":                {self, true, []string{"10.0.0.9:9116 ewk:a"}, false},
		"a lower one of unknown address":       {self, false, []string{"10.0.0.9:9116 e:a"}, true},
		"unknown, another knows its own":       {unknown, false, []string{"10.0.0.11:9116 ek:z"}, false},
		"unknown, another of a lower id":       {unknown, false, []string{"10.0.0.11:9116 e:a"}, false},
		"unknown, of the lowest id":            {unknown, false, []string{"10.0.0.9:9116 e:z"}, true},
		"unknown, the others not electable":    {unknown, false, []string{"10.0.0.9:9116 k:a", "10.0.0.11:9116 :b"}, true},
		"another process, electable and equal": {self, false, []string{"10.0.0.10:9117 ek:a"}, true},
	} {
		var others []livePeer
		for _, o := range c.others {
			others = append(others, peer(o))
		}
		if got := stands(c.self, "m", others, c.waited); got != c.stands {
			t.Errorf("%s: stands %v, want %v", what, got, c.stands)
		}
	}

	if _, ok := leaderAmong([]livePeer{peer("10.0.0.9:9116 ekf:a")}); ok {
		t.Error("an instance that does not lead was taken for the leader")
	}
	// The old leader, gone, answered that it leads before it went.
	leader, ok := leaderAmong([]livePeer{peer("10.0.0.9:9116 lk:a"), peer("10.0.0.11:9116 lkf:b")})
	if !ok || leader.String() != "10.0.0.11:9116" {
		t.Errorf("the leader is %s, %v; want the one that answered last, 10.0.0.11:9116", leader, ok)
	}
}

// --peers names a name resolved to every address it has, IPv4 addresses
// mapped into IPv6 written as IPv4, or an IP address taken as it is; the
// instance's own address is among them whether or not the name gives it, and a
// lookup that fails keeps the addresses the name gave last.
func TestPeersAreResolvedEveryRound(t *testing.T) {
	var answer []string
	var failure error
	a := New(nil, Options{Logger: testutil.QuietLogger(t)})
	a.UsePeers(PeerOptions{
		Peers: []string{"pue-allocator.monitoring.svc:9116", "10.0.0.5:9116", "[::ffff:10.0.0.4]:9116"},
		Self:  netip.MustParseAddrPort("10.0.0.20:9116"),
		Resolve: func(_ context.Context, host string) ([]string, error) {
			if host != "pue-allocator.monitoring.svc" {
				t.Errorf("looked %q up", host)
			}
			return answer, failure
		},
	})
	resolved := func() []string {
		var out []string
		for _, addr := range a.peers.resolve(context.Background()) {
			out = append(out, addr.String())
		}
		return out
	}
	answer = []string{"10.0.0.9", "::ffff:10.0.0.3", "fd00::1", "10.0.0.5"}
	want := []string{"10.0.0.3:9116", "10.0.0.4:9116", "10.0.0.5:9116", "10.0.0.9:9116", "10.0.0.20:9116", "[fd00::1]:9116"}
	if got := resolved(); !slices.Equal(got, want) {
		t.Fatalf("resolved %v, want %v", got, want)
	}
	answer, failure = nil, errors.New("no such host")
	if got := resolved(); !slices.Equal(got, want) {
		t.Errorf("a failed lookup resolved %v, want the addresses of the last, %v", got, want)
	}
	answer, failure = []string{"10.0.0.9"}, nil
	want = []string{"10.0.0.4:9116", "10.0.0.5:9116", "10.0.0.9:9116", "10.0.0.20:9116"}
	if got := resolved(); !slices.Equal(got, want) {
		t.Errorf("resolved %v, want %v", got, want)
	}
}

// A peers' name whose lookups keep failing the same way is warned of once,
// though the resolver's error names another port it asked from at each
// round, and its resolving again is logged once.
func TestAPeersNameFailingTheSameWayIsLoggedOnce(t *testing.T) {
	server := testutil.ClosedUDPPort(t)
	refused := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", server)
	}}
	answers := true
	var logs bytes.Buffer
	a := New(nil, Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	a.UsePeers(PeerOptions{
		Peers:        []string{"pue-allocator.monitoring.svc:9116"},
		CheckTimeout: 5 * time.Second,
		Resolve: func(ctx context.Context, host string) ([]string, error) {
			if answers {
				return []string{"10.0.0.9"}, nil
			}
			return refused.LookupHost(ctx, host+".")
		},
	})
	a.peers.resolve(context.Background())
	answers = false
	for range 3 {
		a.peers.resolve(context.Background())
	}
	if !strings.Contains(logs.String(), "->"+server+": read: connection refused") {
		t.Skipf("the lookups failed otherwise than in a refused exchange:\n%s", logs.String())
	}
	if n := strings.Count(logs.String(), "the peers' name does not resolve"); n != 1 {
		t.Errorf("warned %d times, want once:\n%s", n, logs.String())
	}
	answers = true
	a.peers.resolve(context.Background())
	a.peers.resolve(context.Background())
	if n := strings.Count(logs.String(), "the peers' name resolves again"); n != 1 {
		t.Errorf("its resolving again was logged %d times, want once:\n%s", n, logs.String())
	}
}

// --peers and --peers.self are read strictly: an entry needs a host and a
// port, and this instance's address is an IP address, taking the listen
// address's port when it names none.
func TestPeerFlagsAreParsed(t *testing.T) {
	if got, err := ParsePeers("pue-allocator:9116, 10.0.0.5:9116,[fd00::1]:9116"); err != nil || !slices.Equal(got, []string{"pue-allocator:9116", "10.0.0.5:9116", "[fd00::1]:9116"}) {
		t.Errorf("got %v, %v", got, err)
	}
	for _, bad := range []string{"pue-allocator", "pue-allocator:http", "a:9116,,b:9116", ":9116", "a:0", "a:70000"} {
		if _, err := ParsePeers(bad); err == nil {
			t.Errorf("--peers %q was taken", bad)
		}
	}
	for raw, want := range map[string]string{
		"10.0.3.7":        "10.0.3.7:9116",
		"10.0.3.7:8000":   "10.0.3.7:8000",
		"fd00::7":         "[fd00::7]:9116",
		"[fd00::7]:8000":  "[fd00::7]:8000",
		"::ffff:10.0.3.7": "10.0.3.7:9116",
	} {
		if got, err := ParseSelf(raw, ":9116"); err != nil || got.String() != want {
			t.Errorf("--peers.self %q is %v, %v; want %s", raw, got, err, want)
		}
	}
	for _, bad := range []string{"pue-allocator-0", "pue-allocator-0:9116", "10.0.3.7:0", ""} {
		if _, err := ParseSelf(bad, ":9116"); err == nil {
			t.Errorf("--peers.self %q was taken", bad)
		}
	}
	if _, err := ParseSelf("10.0.3.7", "localhost:http"); err == nil {
		t.Error("--peers.self without a port was taken beside a listen address of no numeric port")
	}
}
