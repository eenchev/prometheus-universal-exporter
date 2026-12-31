//go:build !select_request_types || request_type_http

package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// mostAnswers follows the memory counted for answers until stop, which
// returns the most there was.
func mostAnswers() (stop func() int64) {
	done, ended := make(chan struct{}), make(chan int64)
	go func() {
		most := int64(0)
		for {
			held, _, _, _ := AnswerMemoryCounts()
			most = max(most, held)
			select {
			case <-done:
				ended <- most
				return
			case <-time.After(100 * time.Microsecond):
			}
		}
	}()
	return func() int64 {
		close(done)
		return <-ended
	}
}

// heldTrip makes a trip as the exporter does, its answers counted.
func heldTrip(ctx context.Context, target string, c *model.Collector) (*HTTPResponse, error) {
	ctx, hold := HoldAnswers(ctx)
	defer hold.Release()
	response, err := FetchCollector(ctx, target, c, RequestOverrides{}, nil)
	if err != nil {
		return nil, err
	}
	return response, hold.HoldForDecoding(ctx, response)
}

// Hundreds of chains that each fan out all end well with room for a few of
// their answers, by waiting for each other, and give back all they took.
func TestFanOutsWaitForRoomInsteadOfTakingMore(t *testing.T) {
	const (
		trips, items = 200, 20
		room         = 4 << 20
	)
	boundAnswers(t, room)
	answer := `{"count":7,"pad":"` + strings.Repeat("x", 10_000) + `"}`
	server, asked := loadServer(t, items, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) })
	c := loadCollector(t, model.ChainStep{Extract: map[string]model.ChainExtract{"count": jsonValue(".count")}},
		[]model.ChainStep{{Name: "total", Path: "/total", Query: map[string]string{"n": "{{chain.count}}"}}}, nil)
	stop := mostAnswers()
	var group sync.WaitGroup
	for range trips {
		group.Go(func() {
			if _, err := heldTrip(t.Context(), server.URL, c); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	// The oldest may go over the bound by what one of its answers takes, its
	// document at the end among them.
	if most, allowed := stop(), int64(room+(decodedBytes+1)*items*11_000); most > allowed {
		t.Errorf("the answers took %d bytes at once, want at most %d", most, allowed)
	}
	if got := asked.Load(); got != trips*(items+1) {
		t.Errorf("%d requests were made, want %d", got, trips*(items+1))
	}
}

// The pages of a pagination are counted together, decoded as they are kept,
// and pages of more than there is room for are still read, by one trip.
func TestPagesOfMoreThanTheRoomAreReadAlone(t *testing.T) {
	const pages, trips = 5, 20
	boundAnswers(t, 1<<20)
	item := `"` + strings.Repeat("x", 50_000) + `"`
	server, _ := loadServer(t, 0, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == strconv.Itoa(pages+1) {
			_, _ = io.WriteString(w, `{"items":[]}`)
			return
		}
		// The page's number, because a page given twice fails the trip.
		_, _ = fmt.Fprintf(w, `{"items":[%s,%s]}`, item, r.URL.Query().Get("page"))
	})
	c := chainCollector(t, "/pages", nil, nil, func(c *model.Collector) {
		c.Request.Own = HTTPConfig{Pagination: &model.PaginationConfig{Type: model.PaginationPage, Param: "page", Items: ".items", MaxPages: 10, Start: new(int)}}
		*httpRequest(c).Pagination.Start = 1
	})
	var group sync.WaitGroup
	for range trips {
		group.Go(func() {
			response, err := heldTrip(t.Context(), server.URL, c)
			if err != nil {
				t.Error(err)
			} else if got := strings.Count(string(response.Body), item); got != pages {
				t.Errorf("the merged document has %d items, want %d", got, pages)
			}
		})
	}
	group.Wait()
}

// All the work of a trip shares its deadline: a fan-out whose items are
// retried, and wait for room others do not give back, ends then, says what
// it waited for, and gives back what it had.
func TestAFanOutThatFindsNoRoomEndsAtTheDeadline(t *testing.T) {
	boundAnswers(t, 1<<20)
	_, busy := HoldAnswers(t.Context())
	defer busy.Release()
	var full atomic.Bool
	server, _ := loadServer(t, 100, func(w http.ResponseWriter, _ *http.Request) {
		if full.CompareAndSwap(false, true) {
			busy.Add(1 << 20)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	c := loadCollector(t, model.ChainStep{OnItemError: model.ChainItemSkip}, nil, func(c *model.Collector) {
		c.Request.Retry = model.RetryConfig{Attempts: 5, Backoff: model.Duration(time.Millisecond), Budget: everyRetry()}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err := heldTrip(ctx, server.URL, c)
	if !errors.Is(err, ErrAnswerMemory) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the trip ended with %v, not for want of memory", err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the trip took %s with a deadline of 300ms", took)
	}
	wantAnswers(t, 1<<20, 0)
}

// An answer that finds no room to be decoded in shows nothing of itself in
// the chain's report when a value it holds is secret, as which part of it
// is the secret is not known yet.
func TestAnAnswerWithoutRoomShowsNoSecret(t *testing.T) {
	// Room to read the answer beside the busy trip's, but not to decode it.
	boundAnswers(t, 400_000)
	_, busy := HoldAnswers(t.Context())
	defer busy.Release()
	busy.Add(100_000)
	server, _ := loadServer(t, 0, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"token":"hunter2","pad":"`+strings.Repeat("x", 50_000)+`"}`)
	})
	c := chainCollector(t, "/login", map[string]model.ChainExtract{"token": {JSON: ".token", Secret: true}},
		[]model.ChainStep{{Name: "next", Path: "/next", Headers: map[string]string{"X-Token": "{{chain.token}}"}}}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err := heldTrip(ctx, server.URL, c)
	if !errors.Is(err, ErrAnswerMemory) {
		t.Fatalf("the trip ended with %v, not for want of memory", err)
	}
	if excerpt := failedChain(t, err).Steps[0].Excerpt; excerpt != "" {
		t.Errorf("the report shows %.60s", excerpt)
	}
}
