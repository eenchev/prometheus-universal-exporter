package fetch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// keptServer is a server of a line protocol: "login" is answered "ok", "ask"
// with how many were asked on the connection, "close" with the connection's
// end, and "bye" is counted.
type keptServer struct {
	*testutil.TCPStub
	mu    sync.Mutex
	conns []net.Conn
	byes  atomic.Int32
	beats atomic.Int32
}

func newKeptServer(t *testing.T) *keptServer {
	t.Helper()
	s := &keptServer{}
	s.TCPStub = testutil.NewTCPStub(t, func(conn net.Conn) {
		s.mu.Lock()
		s.conns = append(s.conns, conn)
		s.mu.Unlock()
		asked := 0
		lines := bufio.NewScanner(conn)
		for lines.Scan() {
			switch lines.Text() {
			case "login":
				_, _ = fmt.Fprintln(conn, "ok")
			case "ask":
				asked++
				_, _ = fmt.Fprintln(conn, asked)
			case "beat":
				s.beats.Add(1)
				_, _ = fmt.Fprintln(conn, "beaten")
			case "pong":
				s.beats.Add(100)
			case "bye":
				s.byes.Add(1)
				return
			case "close":
				return
			}
		}
		// The exporter closing its end is how a scrape's connection ends.
		_ = lines.Err()
	})
	return s
}

// last is the connection made last, of n.
func (s *keptServer) last(t *testing.T, n int) net.Conn {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.conns) != n {
		t.Fatalf("%d connections were made, want %d", len(s.conns), n)
	}
	return s.conns[n-1]
}

// keptLine is a connection to it.
type keptLine struct{ net *NetConn }

func (l *keptLine) ask(what string) (string, error) {
	if _, err := fmt.Fprintln(l.net, what); err != nil {
		return "", err
	}
	line, err := l.net.Reader.ReadString('\n')
	return strings.TrimSpace(line), err
}

// keptType is a request type of that protocol.
type keptType struct {
	*KeptConns[*keptLine]
	collector *model.Collector
	address   NetAddress
	login     string
	// change sets what a test wants of the connections kept.
	change func(*keptLine, *Kept)
}

func newKeptType(t *testing.T, addr string, idle time.Duration) *keptType {
	t.Helper()
	wait := model.Duration(idle)
	c := &model.Collector{Name: "c", Request: model.RequestConfig{Type: "line", KeepConnection: true, IdleTimeout: &wait}}
	k := &keptType{KeptConns: NewKeptConns[*keptLine]("line", nil), collector: c, address: NetAddress{Host: "127.0.0.1", HostPort: addr}}
	t.Cleanup(k.closeAll)
	return k
}

// scrape asks what on a connection, and returns the answer.
func (k *keptType) scrape(ctx context.Context, what string) (answer string, err error) {
	err = k.Use(ctx, k.Key(k.collector, k.address), k.login, func(ctx context.Context) (*keptLine, *Kept, error) {
		conn, err := NetDial(ctx, k.address, nil)
		if err != nil {
			return nil, nil, err
		}
		line := &keptLine{conn}
		if _, err := line.ask("login"); err != nil {
			conn.End()
			return nil, nil, err
		}
		kept := &Kept{Net: conn, Goodbye: func(context.Context) { _, _ = fmt.Fprintln(conn, "bye") }}
		if k.change != nil {
			k.change(line, kept)
		}
		return line, kept, nil
	}, func(line *keptLine, _ bool) error {
		answer, err = line.ask(what)
		return err
	})
	return answer, err
}

func (k *keptType) want(t *testing.T, answer string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if got, err := k.scrape(ctx, "ask"); err != nil || got != answer {
		t.Fatalf("the scrape got %q, %v, want %q", got, err, answer)
	}
}

// wantCounts waits for the pool to report the connections it has.
func (k *keptType) wantCounts(t *testing.T, open int, made uint64) {
	t.Helper()
	testutil.WaitFor(t, fmt.Sprintf("%d connections open and %d made", open, made), func() bool {
		o, m := k.counts("c")
		return o == open && m == made
	})
}

// With keep_connection scrapes share a connection; without, each makes its
// own and takes leave of the server.
func TestAKeptConnectionIsUsedAgain(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, time.Hour)
	for i := range 5 {
		k.want(t, strconv.Itoa(i+1))
	}
	k.wantCounts(t, 1, 1)
	if n := s.Accepted(); n != 1 {
		t.Errorf("five scrapes made %d connections, want 1", n)
	}
	k.collector.Request.KeepConnection = false
	k.want(t, "1")
	k.want(t, "1")
	if n := s.Accepted(); n != 3 {
		t.Errorf("two scrapes that keep no connection made %d", n-1)
	}
	k.wantCounts(t, 1, 1)
	testutil.WaitFor(t, "two goodbyes", func() bool { return s.byes.Load() == 2 })
}

// A connection the server closed while no scrape used it is noticed at once,
// and the next scrape makes another. One it closes as the scrape asks is
// replaced within the scrape.
func TestAConnectionTheServerClosedIsReplacedWithinTheScrape(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 0)
	k.want(t, "1")
	_ = s.last(t, 1).Close()
	k.wantCounts(t, 0, 1)
	k.want(t, "1")

	// The connection's end is seen by the scrape itself.
	closing := true
	err := k.Use(t.Context(), k.Key(k.collector, k.address), "", func(ctx context.Context) (*keptLine, *Kept, error) {
		conn, err := NetDial(ctx, k.address, nil)
		return &keptLine{conn}, &Kept{Net: conn}, err
	}, func(line *keptLine, reused bool) error {
		if reused != closing {
			t.Errorf("reused is %v", reused)
		}
		what := "ask"
		if closing {
			what, closing = "close", false
		}
		_, err := line.ask(what)
		return err
	})
	if err != nil {
		t.Fatalf("the scrape failed: %v", err)
	}
	k.wantCounts(t, 1, 3)
}

// A scrape is tried again only on a new connection, once, and only while it
// has time and was not refused for its answer's size.
func TestAFailureOnANewConnectionIsTheScrapes(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 0)
	k.want(t, "1")
	tried := 0
	fail := func(err error) error {
		tried = 0
		return k.Use(t.Context(), k.Key(k.collector, k.address), "", func(ctx context.Context) (*keptLine, *Kept, error) {
			conn, err := NetDial(ctx, k.address, nil)
			return &keptLine{conn}, &Kept{Net: conn}, err
		}, func(*keptLine, bool) error {
			tried++
			return err
		})
	}
	broken := errors.New("broken")
	if err := fail(broken); !errors.Is(err, broken) || tried != 2 {
		t.Errorf("the scrape was tried %d times and failed with %v, want 2 and broken", tried, err)
	}
	if err := fail(broken); !errors.Is(err, broken) || tried != 1 {
		t.Errorf("the scrape was tried %d times and failed with %v, want 1 and broken", tried, err)
	}
	k.wantCounts(t, 0, 3)
	k.want(t, "1")
	if err := fail(model.MarkError(broken, model.ErrLimitExceeded)); err == nil || tried != 1 {
		t.Errorf("a scrape refused for its size was tried %d times: %v", tried, err)
	}
	k.want(t, "1")
	if err := fail(context.DeadlineExceeded); err == nil || tried != 2 {
		t.Errorf("a scrape with time left was tried %d times: %v", tried, err)
	}
}

// A scrape that is cancelled, or panics, leaves no connection behind.
func TestAScrapeCutShortLeavesNoConnection(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 0)
	k.want(t, "1")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := k.scrape(ctx, "silence"); err == nil {
		t.Error("a scrape past its deadline did not fail")
	}
	k.wantCounts(t, 0, 1)
	k.want(t, "1")
	func() {
		defer func() { _ = recover() }()
		_ = k.Use(t.Context(), k.Key(k.collector, k.address), "", nil, func(*keptLine, bool) error { panic("oops") })
	}()
	k.wantCounts(t, 0, 2)
}

// A connection no scrape has for idle_timeout is closed, with a goodbye.
func TestAnIdleKeptConnectionIsClosed(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 30*time.Millisecond)
	k.want(t, "1")
	k.wantCounts(t, 0, 1)
	testutil.WaitFor(t, "a goodbye", func() bool { return s.byes.Load() == 1 })
	k.want(t, "1")
}

// A connection whose session expires is given to no scrape after it.
func TestAnExpiredKeptConnectionIsNotUsed(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 0)
	k.change = func(_ *keptLine, kept *Kept) { kept.Expires = time.Now().Add(30 * time.Millisecond) }
	k.want(t, "1")
	k.wantCounts(t, 0, 1)
	k.change = func(_ *keptLine, kept *Kept) { kept.Expires = time.Now().Add(-time.Second) }
	k.want(t, "1")
	k.wantCounts(t, 0, 2)
}

// The session is kept alive while no scrape uses the connection, and what the
// server asks then is answered, before a scrape reads its own answers.
func TestAnIdleKeptConnectionIsKeptAlive(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 0)
	k.change = func(line *keptLine, kept *Kept) {
		kept.Every = 10 * time.Millisecond
		kept.Beat = func() error {
			got, err := line.ask("beat")
			if err == nil && got != "beaten" {
				err = fmt.Errorf("the server answered %q", got)
			}
			return err
		}
	}
	k.want(t, "1")
	testutil.WaitFor(t, "three beats", func() bool { return s.beats.Load() >= 3 })
	for i := range 50 {
		time.Sleep(time.Duration(i%4) * 5 * time.Millisecond)
		k.want(t, strconv.Itoa(i+2))
	}
	k.wantCounts(t, 1, 1)

	k = newKeptType(t, s.Addr, 0)
	k.change = func(line *keptLine, kept *Kept) {
		kept.Unasked = func() error {
			if got, err := line.net.Reader.ReadString('\n'); err != nil || got != "ping\n" {
				return fmt.Errorf("%q: %w", got, err)
			}
			_, err := fmt.Fprintln(line.net, "pong")
			return err
		}
	}
	s.beats.Store(0)
	k.want(t, "1")
	_, _ = fmt.Fprintln(s.last(t, 2), "ping")
	testutil.WaitFor(t, "a pong", func() bool { return s.beats.Load() == 100 })
	k.want(t, "2")
	// What the type does not know ends the connection, as anything does
	// without Unasked.
	_, _ = fmt.Fprintln(s.last(t, 2), "nonsense")
	k.wantCounts(t, 0, 1)
	k.change = nil
	k.want(t, "1")
	_, _ = fmt.Fprintln(s.last(t, 3), "ping")
	k.wantCounts(t, 0, 2)
}

// A keepalive that fails ends the connection, and one that hangs holds no
// scrape up.
func TestAFailedKeepaliveEndsTheConnection(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 0)
	k.change = func(_ *keptLine, kept *Kept) {
		kept.Every, kept.Beat = 10*time.Millisecond, func() error { return errors.New("no answer") }
	}
	k.want(t, "1")
	k.wantCounts(t, 0, 1)
	k.change = func(_ *keptLine, kept *Kept) {
		kept.Every, kept.Beat = 10*time.Millisecond, func() error { panic("oops") }
	}
	k.want(t, "1")
	k.wantCounts(t, 0, 2)

	hanging := make(chan struct{})
	k.change = func(line *keptLine, kept *Kept) {
		kept.Every = 10 * time.Millisecond
		kept.Beat = func() error {
			close(hanging)
			_, err := line.ask("silence")
			return err
		}
	}
	k.want(t, "1")
	<-hanging
	k.change = nil
	began := time.Now()
	k.want(t, "1")
	if took := time.Since(began); took > keptAnswerWait-time.Second {
		t.Errorf("the scrape waited %s for a keepalive", took)
	}
	k.wantCounts(t, 1, 4)
}

// A changed secret, or a changed certificate file, makes a new connection.
func TestAKeptConnectionOfAnotherLoginIsNotUsed(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 0)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	k.collector.Request.TLS.CAFile = ca
	k.login = KeptLogin(k.collector, "user", "secret")
	k.want(t, "1")
	if again := KeptLogin(k.collector, "user", "secret"); again != k.login {
		t.Error("the same login differs")
	}
	if KeptLogin(k.collector, "users", "ecret") == k.login {
		t.Error("two logins are the same")
	}
	k.login = KeptLogin(k.collector, "user", "changed")
	k.want(t, "1")
	k.wantCounts(t, 1, 2)
	if err := os.WriteFile(ca, []byte("another"), 0o600); err != nil {
		t.Fatal(err)
	}
	k.login = KeptLogin(k.collector, "user", "changed")
	k.want(t, "1")
	k.wantCounts(t, 1, 3)
	testutil.WaitFor(t, "two goodbyes", func() bool { return s.byes.Load() == 2 })
	k.collector.Request.KeepConnection = false
	if KeptLogin(k.collector, "user", "secret") != "" {
		t.Error("a login is read for a connection that is not kept")
	}
}

// Scrapes at the same time have a connection each, of which a bounded number
// is kept.
func TestScrapesAtTheSameTimeShareNoKeptConnection(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 0)
	const scrapes = defaultKeptIdlePerTarget + 4
	var inside, all sync.WaitGroup
	inside.Add(scrapes)
	for range scrapes {
		all.Go(func() {
			err := k.Use(t.Context(), k.Key(k.collector, k.address), "", func(ctx context.Context) (*keptLine, *Kept, error) {
				conn, err := NetDial(ctx, k.address, nil)
				return &keptLine{conn}, &Kept{Net: conn}, err
			}, func(line *keptLine, _ bool) error {
				inside.Done()
				inside.Wait()
				if got, err := line.ask("ask"); err != nil || got != "1" {
					return fmt.Errorf("got %q: %w", got, err)
				}
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	k.wantCounts(t, defaultKeptIdlePerTarget, scrapes)

	// Many at once, over the same connections, each reads its own answers.
	for range 8 {
		all.Go(func() {
			for range 100 {
				if _, err := k.scrape(t.Context(), "ask"); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	all.Wait()
	k.wantCounts(t, defaultKeptIdlePerTarget, scrapes)
}

// Over all targets, the connections idle for the longest are closed past the
// bound.
func TestKeptConnectionsAreBoundedOverAllTargets(t *testing.T) {
	defer keptMaxIdle.Set(func() int { return 2 })()
	k := newKeptType(t, "", 0)
	servers := []*keptServer{newKeptServer(t), newKeptServer(t), newKeptServer(t)}
	for _, s := range servers {
		k.address.HostPort = s.Addr
		k.want(t, "1")
	}
	k.wantCounts(t, 2, 3)
	for i, s := range servers[1:] {
		k.address.HostPort = s.Addr
		k.want(t, "2")
		if n := s.Accepted(); n != 1 {
			t.Errorf("server %d got %d connections, want 1", i+1, n)
		}
	}
	testutil.WaitFor(t, "the first server's goodbye", func() bool { return servers[0].byes.Load() == 1 })
}

// A reload closes the connections of a collector it changed or removed, also
// the one a scrape has, and keeps the others and their counts.
func TestAReloadClosesTheKeptConnectionsItChanged(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 0)
	inForce := func(targets ...model.StaticTarget) { k.follow([]model.Collector{*k.collector}, targets) }
	inForce()
	k.want(t, "1")
	inForce()
	k.want(t, "2")
	k.wantCounts(t, 1, 1)

	before := *k.collector
	k.collector.Request.Username = "another"
	inForce()
	k.wantCounts(t, 0, 1)
	k.want(t, "1")
	k.wantCounts(t, 1, 2)
	// A debug run of an edited collector keeps nothing.
	edited := *k
	edited.collector = &before
	edited.want(t, "1")
	edited.want(t, "1")
	k.wantCounts(t, 1, 2)

	// A static target's own account keeps its connection too.
	password := filepath.Join(t.TempDir(), "password")
	target := model.StaticTarget{Collector: "c"}
	target.Request.Username, target.Request.PasswordFile = "third", password
	inForce(target)
	account := *k
	account.collector = WithTargetAccount(k.collector, TargetOverrides(&target))
	account.want(t, "1")
	account.want(t, "2")
	k.wantCounts(t, 2, 3)
	inForce()
	k.wantCounts(t, 1, 3)

	// Removed while a scrape has the connection.
	err := k.Use(t.Context(), k.Key(k.collector, k.address), "", nil, func(line *keptLine, _ bool) error {
		k.follow(nil, nil)
		_, err := line.ask("ask")
		return err
	})
	if err != nil {
		t.Error(err)
	}
	k.wantCounts(t, 0, 0)
	testutil.WaitFor(t, "every goodbye", func() bool { return int(s.byes.Load()) == s.Accepted() })
}

// At shutdown every connection takes leave before closeAll returns.
func TestShutdownTakesLeaveOnKeptConnections(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 0)
	left := atomic.Int32{}
	k.change = func(_ *keptLine, kept *Kept) {
		goodbye := kept.Goodbye
		kept.Goodbye = func(ctx context.Context) { goodbye(ctx); left.Add(1) }
	}
	k.want(t, "1")
	k.closeAll()
	if left.Load() != 1 {
		t.Error("closeAll returned before the goodbye was sent")
	}
	if open, made := k.counts("c"); open != 0 || made != 0 {
		t.Errorf("after shutdown %d connections are open and %d made", open, made)
	}
}

// A connection something else reads is watched in its place.
func TestAKeptConnectionThatIsWatched(t *testing.T) {
	c := &model.Collector{Name: "c", Request: model.RequestConfig{Type: "watched", KeepConnection: true}}
	pool := NewKeptConns[int]("watched", nil)
	gone, ended, made := make(chan struct{}), make(chan struct{}, 9), 0
	scrape := func() (number int) {
		t.Helper()
		if err := pool.Use(t.Context(), pool.Key(c, NetAddress{}), "", func(context.Context) (int, *Kept, error) {
			made++
			return made, &Kept{End: func() { ended <- struct{}{} }, Watch: func(ctx context.Context) error {
				select {
				case <-ctx.Done():
					return nil
				case <-gone:
					return net.ErrClosed
				}
			}}, nil
		}, func(conn int, _ bool) error { number = conn; return nil }); err != nil {
			t.Fatal(err)
		}
		return number
	}
	for range 3 {
		if n := scrape(); n != 1 {
			t.Errorf("a scrape had connection %d", n)
		}
	}
	gone <- struct{}{}
	<-ended
	if n := scrape(); n != 2 {
		t.Errorf("a scrape had connection %d after the first was gone", n)
	}
	pool.closeAll()
	<-ended
}

// idle_timeout is refused without keep_connection, and when negative.
func TestCheckKeepConnection(t *testing.T) {
	second, negative := model.Duration(time.Second), model.Duration(-1)
	for name, tc := range map[string]struct {
		keep bool
		idle *model.Duration
		says string
	}{
		"neither":  {},
		"kept":     {keep: true},
		"both":     {keep: true, idle: &second},
		"alone":    {idle: &second, says: "idle_timeout without request.keep_connection"},
		"negative": {keep: true, idle: &negative, says: "is negative"},
	} {
		err := CheckKeepConnection(&model.Collector{Request: model.RequestConfig{KeepConnection: tc.keep, IdleTimeout: tc.idle}})
		if (err != nil) != (tc.says != "") || err != nil && !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
