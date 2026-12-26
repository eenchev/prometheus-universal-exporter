package fetch

import (
	"context"
	"errors"
	"math"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// All connections together take half of the files the process may open, and
// have no bound where the limit is not known.
func TestSocketsAreBoundedByTheOpenFilesLimit(t *testing.T) {
	for limit, want := range map[uint64]int{0: 0, 1: 1, 1024: 512, math.MaxUint64: math.MaxInt32} {
		if got := maxSockets(limit); got != want {
			t.Errorf("with %d files there may be %d sockets, want %d", limit, got, want)
		}
	}
}

// boundSockets has at most so many sockets open until restore is called, once
// those that earlier tests left are closed: the connections of a server that
// has stopped are closed a moment after it.
func boundSockets(t *testing.T, most int) (restore func()) {
	t.Helper()
	testutil.WaitFor(t, "earlier tests' connections to be closed", func() bool {
		if place := oldestIdle(); place != nil {
			place.close(place)
		}
		open, _, _, _ := SocketCounts()
		return open == 0
	})
	return SetSockets(most)
}

// pipeDial makes connections that reach nothing.
func pipeDial(context.Context, string, string) (net.Conn, error) {
	conn, _ := net.Pipe()
	return conn, nil
}

// wantSockets fails the test unless so many sockets are counted, and waited
// for.
func wantSockets(t *testing.T, open, waiting int) {
	t.Helper()
	if gotOpen, _, gotWaiting, _ := SocketCounts(); gotOpen != open || gotWaiting != waiting {
		t.Errorf("%d sockets are counted and %d waited for, want %d and %d", gotOpen, gotWaiting, open, waiting)
	}
}

// A dial at the bound waits for a connection to be closed, and fails at its
// deadline as one that says nothing of the target.
func TestADialWaitsForASocket(t *testing.T) {
	defer boundSockets(t, 1)()
	synctest.Test(t, func(t *testing.T) {
		dial := SocketDial(pipeDial)
		first, err := dial(t.Context(), "tcp", "192.0.2.1:80")
		if err != nil {
			t.Fatal(err)
		}
		short, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err = dial(short, "tcp", "192.0.2.2:80")
		if !errors.Is(err, ErrSocketLimit) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "ulimit -n") {
			t.Errorf("a dial that found no room failed with %v", err)
		}
		made := make(chan error, 1)
		go func() {
			conn, err := dial(t.Context(), "tcp", "192.0.2.2:80")
			if err == nil {
				err = conn.Close()
			}
			made <- err
		}()
		synctest.Wait()
		wantSockets(t, 1, 1)
		// Closing twice gives one place back.
		_ = first.Close()
		_ = first.Close()
		if err := <-made; err != nil {
			t.Error(err)
		}
		wantSockets(t, 0, 0)
	})
}

// Connecting to a name takes two sockets until it is made, but for a bound
// of one; a dial that failed takes none.
func TestConnectingToANameTakesTwoSockets(t *testing.T) {
	for most, making := range map[int]int{0: 2, 1: 2, 4: 2} {
		restore := boundSockets(t, most)
		conn, err := SocketDial(func(ctx context.Context, network, address string) (net.Conn, error) {
			wantSockets(t, making, 0)
			return pipeDial(ctx, network, address)
		})(t.Context(), "tcp", "target.example:80")
		if err != nil {
			t.Fatal(err)
		}
		wantSockets(t, 1, 0)
		_ = conn.Close()
		if _, err := SocketDial(func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("refused") })(t.Context(), "tcp", "target.example:80"); err == nil {
			t.Error("a failed dial gave no error")
		}
		wantSockets(t, 0, 0)
		restore()
	}
	for address, want := range map[string]int{"192.0.2.1:80": 1, "[2001:db8::1]:80": 1, "[fe80::1%eth0]:80": 1, "192.0.2.1": 1, "target.example:80": 2} {
		if got := socketsToReach("tcp", address); got != want {
			t.Errorf("connecting to %s takes %d sockets, want %d", address, got, want)
		}
	}
	if got := socketsToReach("unix", "/run/target.sock"); got != 1 {
		t.Errorf("connecting to a Unix socket takes %d sockets, want 1", got)
	}
}

// A scrape that has a connection goes before those that have none, and gives
// up soon, so that scrapes that each hold what another waits for all end.
func TestAScrapeThatHoldsASocketDoesNotWaitForLong(t *testing.T) {
	defer boundSockets(t, 2)()
	synctest.Test(t, func(t *testing.T) {
		dial := SocketDial(pipeDial)
		var held []net.Conn
		for range 2 {
			conn, err := dial(t.Context(), "tcp", "192.0.2.1:80")
			if err != nil {
				t.Fatal(err)
			}
			held = append(held, conn)
		}
		var order []string
		done := make(chan struct{})
		wait := func(name string, ctx context.Context) {
			go func() {
				if conn, err := dial(ctx, "tcp", "192.0.2.1:80"); err == nil {
					order = append(order, name)
					time.Sleep(time.Millisecond)
					_ = conn.Close()
				} else {
					t.Errorf("%s: %v", name, err)
				}
				done <- struct{}{}
			}()
			synctest.Wait()
		}
		wait("none", t.Context())
		wait("holding", HoldingSocket(t.Context()))
		_ = held[0].Close()
		<-done
		<-done
		if strings.Join(order, " ") != "holding none" {
			t.Errorf("served in the order %v", order)
		}
		again, err := dial(t.Context(), "tcp", "192.0.2.1:80")
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		if _, err := dial(HoldingSocket(t.Context()), "tcp", "192.0.2.1:80"); !errors.Is(err, ErrSocketLimit) || errors.Is(err, context.DeadlineExceeded) || time.Since(began) != heldSocketWait {
			t.Errorf("a scrape that holds a socket failed after %s with %v", time.Since(began), err)
		}
		_ = again.Close()
		_ = held[1].Close()
	})
}

// Idle connections are closed for a scrape that waits, the one idle for the
// longest first and those of pools with limits of their own after them, and
// one that becomes idle while a scrape waits is closed then.
func TestIdleConnectionsMakeRoomForAScrape(t *testing.T) {
	defer boundSockets(t, 2)()
	synctest.Test(t, func(t *testing.T) {
		dial := SocketDial(pipeDial)
		var closed []string
		idle := func(name string) (become func()) {
			conn, err := dial(t.Context(), "tcp", "192.0.2.1:80")
			if err != nil {
				t.Fatal(err)
			}
			return func() {
				KeepIdle(func(*IdlePlace) {
					closed = append(closed, name)
					_ = conn.Close()
				})
			}
		}
		idle("first")()
		becomes := idle("second")
		one, err := dial(t.Context(), "tcp", "192.0.2.1:80")
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(time.Second, becomes)
		began := time.Now()
		two, err := dial(t.Context(), "tcp", "192.0.2.1:80")
		if err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(began); waited != time.Second {
			t.Errorf("waited %s for the connection that became idle after a second", waited)
		}
		if strings.Join(closed, " ") != "first second" {
			t.Errorf("closed %v", closed)
		}

		spare := one
		SpareSockets(func() bool {
			if spare == nil {
				return false
			}
			_ = spare.Close()
			spare = nil
			return true
		})
		defer func() { spareSockets.pools = spareSockets.pools[:len(spareSockets.pools)-1] }()
		three, err := dial(t.Context(), "tcp", "192.0.2.1:80")
		if err != nil {
			t.Fatal(err)
		}
		_ = two.Close()
		_ = three.Close()
		wantSockets(t, 0, 0)
	})
}

// Every dialer of the request types counts its connections: a net.Dialer is
// used within a file that hands it to SocketDial, once for each.
func TestEveryDialerCountsItsSockets(t *testing.T) {
	dialer, counted := regexp.MustCompile(`net\.Dialer\{|net\.Dialer$|net\.DialUnix\(|icmpDial\(`), regexp.MustCompile(`SocketDial\(`)
	// proxypin.go's DialThroughProxy is counted by its caller, and a
	// database's connection by its pool.
	elsewhere := map[string]bool{"proxypin.go": true, "sql/sqldriver.go": true}
	err := filepath.WalkDir(".", func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "fetchtest" {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || elsewhere[filepath.ToSlash(path)] {
			return nil
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if dialer.Match(text) && !counted.Match(text) && !strings.Contains(string(text), "var icmpDial") {
			t.Errorf("%s dials without fetch.SocketDial, so its connections are not counted against the files the exporter may open", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
