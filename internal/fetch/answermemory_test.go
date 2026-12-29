package fetch

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// boundAnswers has the answers take at most most bytes until the test ends,
// which then fails when any are still counted.
func boundAnswers(t *testing.T, most int64) {
	t.Helper()
	restore := SetAnswerMemory(most)
	t.Cleanup(func() {
		wantAnswers(t, 0, 0)
		restore()
	})
}

// wantAnswers fails the test unless so many bytes are counted, and so many
// waits.
func wantAnswers(t *testing.T, held int64, waiting int) {
	t.Helper()
	if gotHeld, _, gotWaiting, _ := AnswerMemoryCounts(); gotHeld != held || gotWaiting != waiting {
		t.Errorf("answers take %d bytes and %d wait, want %d and %d", gotHeld, gotWaiting, held, waiting)
	}
}

// taken begins take in a goroutine of the test's bubble and returns what says
// how it ended, nil while it waits.
func taken(take func() error) (ended func() *error) {
	var got *error
	go func() {
		err := take()
		got = &err
	}()
	return func() *error {
		synctest.Wait()
		return got
	}
}

// Reading waits at half of the bound and decoding at the whole of it, and
// what a trip gives back goes to the oldest trip that waits, whichever began
// to wait first.
func TestAnswersWaitForRoomOldestTripFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		boundAnswers(t, 1000)
		ctx, first := HoldAnswers(t.Context())
		_, second := HoldAnswers(ctx)
		_, third := HoldAnswers(ctx)
		if err := first.Read(ctx, 400); err != nil {
			t.Fatal(err)
		}
		if err := first.Work(ctx, 50); err != nil {
			t.Fatal(err)
		}
		younger := taken(func() error { return third.Read(ctx, 300) })
		if younger() != nil {
			t.Fatal("an answer was read past half of the bound")
		}
		older := taken(func() error { return second.Read(ctx, 300) })
		if older() != nil {
			t.Fatal("an answer was read past half of the bound")
		}
		wantAnswers(t, 700, 2)
		first.Settle(200)
		if older() == nil || younger() != nil {
			t.Error("the room went to the younger trip")
		}
		first.Release()
		second.Release()
		if younger() == nil {
			t.Error("the younger trip still waits with room for it")
		}
		third.Release()
	})
}

// A trip that keeps its answers goes on past the half of the bound that others
// read within, to three quarters of it.
func TestATripThatKeepsItsAnswersGoesOnFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		boundAnswers(t, 1000)
		ctx, other := HoldAnswers(t.Context())
		_, keeps := HoldAnswers(ctx)
		other.Add(450)
		if err := keeps.Keep(ctx, 20); err != nil {
			t.Fatal(err)
		}
		waits := taken(func() error { return other.Read(ctx, 10) })
		if waits() != nil {
			t.Error("an answer was read past half of the bound")
		}
		if next := taken(func() error { return keeps.Read(ctx, 100) }); next() == nil {
			t.Error("the trip that keeps its answers does not read the next")
		}
		keeps.Release()
		if waits() == nil {
			t.Error("an answer waits with room for it")
		}
		other.Release()
	})
}

// Trips that all wait for each other's room do not wait for ever: the oldest
// goes on over the bound, alone.
func TestTripsThatWaitForEachOtherGoOnOneByOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		boundAnswers(t, 1000)
		ctx, first := HoldAnswers(t.Context())
		_, second := HoldAnswers(ctx)
		first.Add(500)
		second.Add(500)
		one := taken(func() error { return first.Read(ctx, 600) })
		if one() != nil {
			t.Fatal("a trip went over the bound while another was at work")
		}
		two := taken(func() error { return second.Read(ctx, 600) })
		if one() == nil || two() != nil {
			t.Fatalf("with both waiting, the oldest alone goes on; got %v and %v", one(), two())
		}
		first.Release()
		if two() == nil {
			t.Error("the last trip waits for nobody")
		}
		second.Release()
	})
}

// The parts of a trip wait as trips do, and the trip that waits for them does
// not hold them back.
func TestAPartOfATripGoesOnWhileTheTripWaitsForIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		boundAnswers(t, 1000)
		ctx, trip := HoldAnswers(t.Context())
		trip.Add(900)
		partCtx, one := HoldAnswerPart(ctx, 0)
		_, two := HoldAnswerPart(ctx, 1)
		if first := taken(func() error { return one.Read(partCtx, 800) }); first() == nil {
			t.Fatal("a part waits for the trip that waits for it")
		}
		second := taken(func() error { return two.Read(partCtx, 800) })
		if second() != nil {
			t.Fatal("two parts went over the bound at once")
		}
		one.Release()
		if second() == nil {
			t.Error("the second part waits for nobody")
		}
		two.Release()
		trip.Release()
	})
}

// A wait ends at the trip's deadline with an error that says why, and is
// counted.
func TestAWaitForRoomEndsAtTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		boundAnswers(t, 1000)
		_, busy := HoldAnswers(t.Context())
		busy.Add(900)
		_, _, _, before := AnswerMemoryCounts()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		_, late := HoldAnswers(ctx)
		began := time.Now()
		err := late.Work(ctx, 100)
		if !errors.Is(err, ErrAnswerMemory) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "1000 bytes") {
			t.Errorf("got %v", err)
		}
		if waited := time.Since(began); waited != 3*time.Second {
			t.Errorf("waited %s, want the deadline's 3s", waited)
		}
		if _, _, _, failed := AnswerMemoryCounts(); failed != before+1 {
			t.Errorf("%d waits are counted as failed, want 1 more than %d", failed, before)
		}
		late.Release()
		busy.Release()
	})
}

// An answer is counted as it comes, and then for what it is, whatever length
// it was said to have; without a trip nothing is counted.
func TestAnAnswerIsCountedForItsSize(t *testing.T) {
	boundAnswers(t, 1<<20)
	body := strings.Repeat("x", 100_000)
	for _, declared := range []int64{0, 100_000, 200_000} {
		ctx, hold := HoldAnswers(t.Context())
		read := func(r io.Reader) ([]byte, error) { return ReadBody(r, 1<<20, declared) }
		got, err := readCounted(ctx, strings.NewReader(body), 1<<20, declared, read)
		if err != nil || string(got) != body {
			t.Fatalf("declared as %d: read %d bytes, %v", declared, len(got), err)
		}
		wantAnswers(t, 100_000, 0)
		hold.Release()
		if got, err = readCounted(t.Context(), strings.NewReader(body), 1<<20, declared, read); err != nil || string(got) != body {
			t.Fatalf("without a trip: read %d bytes, %v", len(got), err)
		}
		wantAnswers(t, 0, 0)
	}
}
