//go:build !select_request_types || request_type_http

package allocator

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// cluster is a number of instances on one clock, each a peer of all, whose
// requests to each other go over a network the test cuts.
type cluster struct {
	t     *testing.T
	in    *Inputs
	clock *fakeClock
	addrs []netip.AddrPort
	// second, when set, are the instances' other addresses, those of a name
	// with an IPv4 and an IPv6 address for each. deaf is one that nothing
	// reaches.
	second    []netip.AddrPort
	deaf      netip.AddrPort
	count     int
	instances []*Allocator

	mu sync.Mutex
	// side is the part of a cut network each instance is in.
	side []int
	// lose, when set, says what becomes of a request: its answer is lost, or
	// it is delivered only later (late), its sender having given up on it.
	lose func() (answer, late bool)
	late []func()
}

// newCluster starts n instances of a --peers.count of count.
func newCluster(t *testing.T, n, count int) *cluster {
	t.Helper()
	c := &cluster{t: t, in: mustLoad(t, writeInputs(t, testConfig, "", "")), clock: newFakeClock(), count: count, side: make([]int, n), instances: make([]*Allocator, n)}
	for i := range n {
		c.addrs = append(c.addrs, netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, 0, byte(i + 1)}), 9116))
	}
	for i := range n {
		c.start(i)
	}
	return c
}

// link is the network as the instance from sees it.
type link struct {
	c    *cluster
	from int
}

func (l link) RoundTrip(r *http.Request) (*http.Response, error) {
	host := netip.MustParseAddrPort(r.URL.Host)
	to := max(slices.Index(l.c.addrs, host), slices.Index(l.c.second, host))
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	deliver := func() *httptest.ResponseRecorder {
		l.c.mu.Lock()
		a := l.c.instances[to]
		l.c.mu.Unlock()
		rec := httptest.NewRecorder()
		a.Handler("").ServeHTTP(rec, httptest.NewRequest(r.Method, r.URL.Path, bytes.NewReader(body)))
		return rec
	}
	l.c.mu.Lock()
	cut := to < 0 || host == l.c.deaf || l.c.side[l.from] != l.c.side[to]
	lost := false
	if !cut && l.c.lose != nil {
		var late bool
		if lost, late = l.c.lose(); late {
			cut = true
			l.c.late = append(l.c.late, func() { deliver() })
		}
	}
	l.c.mu.Unlock()
	if cut {
		return nil, errors.New("no route")
	}
	rec := deliver()
	if lost {
		return nil, errors.New("the answer was lost")
	}
	return rec.Result(), nil
}

// start starts the instance i, anew when it ran before.
func (c *cluster) start(i int) {
	a := New(c.in, Options{Clock: c.clock, Logger: slog.New(slog.DiscardHandler)})
	var list []string
	for _, addr := range slices.Concat(c.addrs, c.second) {
		list = append(list, addr.String())
	}
	a.UsePeers(PeerOptions{Peers: list, Self: c.addrs[i], Count: c.count, SnapshotWait: -1, Client: &http.Client{Transport: link{c, i}}})
	c.mu.Lock()
	c.instances[i] = a
	c.mu.Unlock()
	c.t.Cleanup(a.BeginShutdown)
}

// cut puts each instance in the side of the network given for it.
func (c *cluster) cut(side ...int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	copy(c.side, side)
}

// round runs a round of the instance i.
func (c *cluster) round(i int) {
	p := c.instances[i].peers
	p.round(c.t.Context())
	if p.fetch != nil {
		<-p.fetch.done
	}
}

// run runs every instance's rounds for d, and reports the leaders at the end.
func (c *cluster) run(d time.Duration) []int {
	c.t.Helper()
	for end := c.clock.Now().Add(d); c.clock.Now().Before(end); c.clock.Advance(DefaultPeerCheckInterval) {
		for i := range c.instances {
			c.round(i)
			c.atMostOne()
		}
	}
	return c.leaders()
}

func (c *cluster) leaders() []int {
	var out []int
	for i, a := range c.instances {
		a.peers.mu.Lock()
		if a.peers.leads(c.clock.Now()) {
			out = append(out, i)
		}
		a.peers.mu.Unlock()
	}
	return out
}

func (c *cluster) atMostOne() {
	c.t.Helper()
	if l := c.leaders(); len(l) > 1 {
		c.t.Fatalf("the instances %v lead at once", l)
	}
}

// aWhile is longer than any vote holds and an election takes.
const aWhile = 40 * time.Second

// A leader needs a majority of the instances there should be: 1 of 1, 2 of 2,
// 2 of 3, 3 of 4. While a rolling update runs one more, it needs a majority of
// those there are.
func TestALeaderNeedsAMajority(t *testing.T) {
	for _, c := range [][3]int{{1, 1, 1}, {2, 1, 2}, {2, 2, 2}, {2, 3, 2}, {3, 3, 2}, {3, 4, 3}, {4, 4, 3}, {4, 2, 3}, {5, 5, 3}, {6, 6, 4}, {1, 2, 2}, {0, 0, 1}} {
		if got := quorumOf(c[0], c[1]); got != c[2] {
			t.Errorf("of %d instances, %d found, a leader needs %d, want %d", c[0], c[1], got, c[2])
		}
	}
}

// An instance found at two addresses, as those of a name with an IPv4 and an
// IPv6 address for each are, is one: it votes once, and is counted and shown
// once, by whichever address answers.
func TestAnInstanceAtTwoAddressesIsOne(t *testing.T) {
	for n := 2; n <= 4; n++ {
		c := newCluster(t, n, n)
		for i := range n {
			// The order of the second addresses is not that of the first.
			c.second = append(c.second, netip.AddrPortFrom(netip.MustParseAddr(fmt.Sprintf("fd00::%d", 9-i)), 9116))
		}
		for i := range n {
			c.start(i)
		}
		if got := c.run(aWhile); !slices.Equal(got, []int{0}) {
			t.Fatalf("of %d instances at two addresses each, %v lead, want the first", n, got)
		}
		for i, a := range c.instances {
			a.mu.Lock()
			st := a.peersStatusLocked(c.clock.Now())
			a.mu.Unlock()
			if st.LiveInstances != n || len(st.Instances) != n || st.Quorum != n/2+1 || !st.HasQuorum {
				t.Errorf("the instance %d of %d shows %d live, %d listed and a majority of %d", i, n, st.LiveInstances, len(st.Instances), st.Quorum)
			}
		}
		changes := c.instances[1].peers.leaderChanges
		c.mu.Lock()
		c.deaf = c.addrs[0]
		c.mu.Unlock()
		if got := c.run(aWhile); !slices.Equal(got, []int{0}) {
			t.Fatalf("with the leader reached at its second address only, %v lead", got)
		}
		if now := c.instances[1].peers.leaderChanges; now != changes {
			t.Errorf("the leader's other address was taken for another leader: %d changes, %d before", now, changes)
		}
		// Of four, two together hold two votes, though each has two addresses.
		c.cut(0, 0, 1, 1)
		want := map[int]int{2: 1, 3: 1, 4: 0}[n]
		if got := c.run(aWhile); len(got) != want {
			t.Errorf("of %d instances with the first two cut off from the rest, %v lead, want %d", n, got, want)
		}
	}
}

// Of two instances cut off from each other neither leads: the one that did
// leads on for its votes' lease and no longer, and the other never does. Once
// they reach each other again, one leads.
func TestOfTwoInstancesCutOffNeitherLeads(t *testing.T) {
	c := newCluster(t, 2, 0)
	if got := c.run(aWhile); !slices.Equal(got, []int{0}) {
		t.Fatalf("the leaders are %v, want the lowest address", got)
	}
	lease := c.instances[0].peers.o.voteLease()
	c.cut(0, 1)
	if got := c.run(lease - 2*DefaultPeerCheckInterval); !slices.Equal(got, []int{0}) {
		t.Errorf("the leaders are %v before the leader's votes ran out", got)
	}
	if got := c.run(2 * aWhile); len(got) != 0 {
		t.Fatalf("cut off from each other, %v leads", got)
	}
	for i, a := range c.instances {
		s := a.Status().Peers
		if s.Role != "deciding" || s.Leader != "" || s.Quorum != 2 || s.HasQuorum || s.ExpectedInstances != 2 {
			t.Errorf("instance %d says %+v", i, s)
		}
		if a.discovering.Load() {
			t.Errorf("instance %d asks its sources without leading", i)
		}
		page := ask(a.Handler(""), "/", "").Body.String()
		requireIn(t, page, "No instance leads", "1 of the 2 instances a leader needs")
		var b strings.Builder
		_ = a.WriteMetrics(&b)
		requireIn(t, b.String(), "pue_allocator_is_leader 0\n", "pue_allocator_peers 1\n", "pue_allocator_peers_needed 2\n")
	}
	c.cut(0, 0)
	if got := c.run(aWhile); len(got) != 1 {
		t.Errorf("reaching each other again, the leaders are %v, want one", got)
	}
}

// Four instances cut into halves have no leader, and cut into three and one
// the three have, also when the old leader is the one.
func TestOfFourInstancesOnlyThreeTogetherLead(t *testing.T) {
	c := newCluster(t, 4, 4)
	c.run(aWhile)
	c.cut(0, 0, 1, 1)
	if got := c.run(2 * aWhile); len(got) != 0 {
		t.Errorf("cut in halves, %v leads", got)
	}
	c.cut(0, 0, 0, 0)
	if got := c.run(aWhile); len(got) != 1 {
		t.Fatalf("the leaders are %v, want one", got)
	}
	old := c.leaders()[0]
	side := make([]int, 4)
	side[old] = 1
	c.cut(side...)
	if got := c.run(aWhile); len(got) != 1 || got[0] == old {
		t.Errorf("the leaders are %v, want one of the three without %d", got, old)
	}
}

// A leader stays when an instance of a lower address comes.
func TestALeaderStaysWhenALowerInstanceComes(t *testing.T) {
	c := newCluster(t, 3, 3)
	c.cut(1, 0, 0)
	if got := c.run(aWhile); !slices.Equal(got, []int{1}) {
		t.Fatalf("the leaders are %v, want 1", got)
	}
	c.cut(0, 0, 0)
	if got := c.run(aWhile); !slices.Equal(got, []int{1}) {
		t.Errorf("the leaders are %v, want 1 still", got)
	}
}

// An instance that shuts down gives its votes back, so another leads at its
// next round rather than once the votes have run out.
func TestALeaderThatShutsDownIsReplacedAtOnce(t *testing.T) {
	c := newCluster(t, 3, 3)
	c.run(aWhile)
	old := c.instances[0]
	old.BeginShutdown()
	if got := c.leaders(); len(got) != 0 {
		t.Fatalf("shutting down, %v leads", got)
	}
	old.peers.resign()
	testutil.WaitFor(t, "the votes to be given back", func() bool {
		for _, a := range c.instances[1:] {
			a.peers.mu.Lock()
			held := !a.peers.ballot.until.IsZero()
			a.peers.mu.Unlock()
			if held {
				return false
			}
		}
		return true
	})
	c.round(1)
	if got := c.leaders(); !slices.Equal(got, []int{1}) {
		t.Errorf("the leaders are %v, want 1", got)
	}
}

// The other instance of two restarting does not end the leading: the vote it
// gave before is the leader's, who says so, and the new process renews it at
// once though it votes for no other yet.
func TestALeaderKeepsTheVoteOfAnInstanceThatRestarts(t *testing.T) {
	c := newCluster(t, 2, 2)
	c.run(aWhile)
	for range 3 {
		c.start(1)
		for range 12 {
			c.clock.Advance(DefaultPeerCheckInterval)
			c.round(0)
			if got := c.leaders(); !slices.Equal(got, []int{0}) {
				t.Fatalf("with the other restarted the leaders are %v, want 0 still", got)
			}
		}
	}
}

// Whatever becomes of the network and the instances, two never lead at once:
// here it is cut at random, requests are lost or arrive once their sender has
// given up on them, instances restart and rounds stall. Whole again, one
// leads.
func TestTwoInstancesNeverLeadAtOnce(t *testing.T) {
	const steps = 5000
	for n := 2; n <= 5; n++ {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			r := rand.New(rand.NewPCG(uint64(n), 7))
			c := newCluster(t, n, n)
			// Requests run beside the test, so the network draws its own numbers,
			// under the cluster's lock.
			net := rand.New(rand.NewPCG(uint64(n), 8))
			c.lose = func() (answer, late bool) { x := net.IntN(100); return x < 5, x >= 95 }
			led := map[int]bool{}
			for range steps {
				switch x := r.IntN(100); {
				case x < 3:
					side := make([]int, n)
					for i := range side {
						side[i] = r.IntN(2)
					}
					c.cut(side...)
				case x < 6:
					c.cut(make([]int, n)...)
				case x < 7:
					c.start(r.IntN(n))
				case x < 12:
					c.mu.Lock()
					late := c.late
					c.late = nil
					c.mu.Unlock()
					for _, deliver := range late {
						deliver()
					}
				case x < 13:
					c.clock.Advance(time.Duration(r.IntN(12000)) * time.Millisecond)
				case x < 60:
					c.clock.Advance(time.Duration(r.IntN(1000)) * time.Millisecond)
				default:
					c.round(r.IntN(n))
				}
				c.atMostOne()
				for _, i := range c.leaders() {
					led[i] = true
				}
			}
			// Of two, the lower always stands first.
			if len(led) < min(n-1, 2) {
				t.Errorf("only %v ever led: the test tries too little", led)
			}
			c.mu.Lock()
			c.lose = nil
			c.mu.Unlock()
			c.cut(make([]int, n)...)
			if got := c.run(aWhile); len(got) != 1 {
				t.Errorf("whole again, the leaders are %v, want one", got)
			}
		})
	}
}

// A vote is one instance's until it runs out or is given back, by a request
// later than the one it was given to; an instance that has just started gives
// it only to one that holds the vote its address gave before.
func TestAVoteIsOneInstancesAtATime(t *testing.T) {
	c := newCluster(t, 2, 2)
	p := c.instances[0].peers
	ask := func(want bool, what, id string, sequence uint64, hold float64, held bool) {
		t.Helper()
		if got := p.vote(voteRequest{ID: id, Sequence: sequence, HoldSeconds: hold, Held: held}, c.clock.Now()); got != want {
			t.Errorf("%s: granted %v, want %v", what, got, want)
		}
	}
	ask(false, "just started", "a", 1, 10, false)
	ask(true, "just started, held before", "a", 2, 10, true)
	ask(false, "another, claiming it too", "b", 1, 10, true)
	c.clock.Advance(aWhile)
	ask(true, "another, once it ran out", "b", 2, 10, false)
	ask(false, "while it is b's", "a", 3, 10, false)
	ask(true, "renewed", "b", 4, 10, false)
	ask(false, "given back by a request that arrives late", "b", 3, 0, false)
	ask(false, "given back by one that does not hold it", "a", 4, 0, false)
	ask(false, "still b's", "a", 5, 10, false)
	ask(true, "given back", "b", 5, 0, false)
	ask(false, "asked for by a request that arrives late", "b", 4, 10, false)
	ask(true, "free again", "a", 6, 10, false)
	ask(true, "asked for less long", "a", 7, 1, false)
	c.clock.Advance(5 * time.Second)
	ask(false, "held for as long as was promised first", "b", 6, 10, false)
}

// An instance that starts without finding a majority forms no member list:
// it knows nothing of the discovered targets, and bundles without them would
// take them from the exporters, which keep their last bundle meanwhile. It
// forms once there is a leader and what its sources found is known.
func TestTheFirstMemberListWaitsForALeader(t *testing.T) {
	c := newCluster(t, 2, 2)
	c.in = mustLoad(t, writeInputs(t, testConfig, "", `probe_jobs:
  - name: websites
    collector: demo
    target_template: https://{{address}}/health
    discovery:
      - file_sd: {files: ["/nonexistent/*.json"]}
`))
	c.cut(0, 1)
	c.start(0)
	c.start(1)
	a := c.instances[0]
	a.awaitFirstLeader()
	beat(t, a, "r1")
	for range 20 {
		c.round(0)
		keepBeating(t, a, c.clock, 20*time.Second, "r1")
	}
	if got := effective(a); got != nil {
		t.Fatalf("with no leader ever the member list is %v", got)
	}
	c.cut(0, 0)
	c.round(0)
	keepBeating(t, a, c.clock, 2*time.Minute, "r1")
	if got := effective(a); !slices.Equal(got, []string{"r1"}) {
		t.Errorf("with a leader the member list is %v", got)
	}
}

// --peers.count may be left out only when every entry of --peers is an IP
// address, and is no fewer than the entries.
func TestThePeersCountIsChecked(t *testing.T) {
	for _, c := range []struct {
		peers string
		count int
		want  string
	}{
		{"10.0.0.1:9116,[fd00::1]:9116", 0, ""},
		{"pue-allocator:9116", 2, ""},
		{"pue-allocator:9116", 0, "is a name"},
		{"10.0.0.1:9116,10.0.0.2:9116", 1, "--peers has 2 entries"},
		{"10.0.0.1:9116", -1, "from 1 to 1000"},
		{"10.0.0.1:9116", 1001, "from 1 to 1000"},
	} {
		peers, err := ParsePeers(c.peers)
		if err != nil {
			t.Fatal(err)
		}
		err = CheckPeerCount(peers, c.count)
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("--peers=%s --peers.count=%d: %v, want %q", c.peers, c.count, err, c.want)
		}
	}
}
