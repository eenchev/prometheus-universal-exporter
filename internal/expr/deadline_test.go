package expr

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// longLists are two arrays that share no item, a run of one item, and a
// shorter run that ends in another: what each function that compares one
// array's items with another's has the most to do with.
func longLists(n int) map[string]any {
	a, b, run, end := make([]any, n), make([]any, n), make([]any, 2*n), make([]any, n)
	for i := range n {
		a[i], b[i], run[i], run[n+i], end[i] = i, -i-1, 0, 0, 0
	}
	end[n-1] = 1
	return map[string]any{"a": a, "b": b, "run": run, "end": end}
}

// A program that compares every item of a long list with every item of
// another stops when its time is spent, though it is inside one function of
// gojq, which looked at the time only between functions: a probe of such a
// rule held a core for minutes after it had been answered.
func TestAComparisonOfLongListsStopsAtTheDeadline(t *testing.T) {
	input := longLists(200_000)
	for _, program := range []string{
		`.a - .b`, `.a -= .b | .a`, `try (.a - .b) catch 1`,
		`.a as $a | .a | reverse | contains($a)`, `{x: (.a | reverse)} | contains({x: [range(200000)]})`, `.a as $a | .a | reverse | inside($a)`,
		`.end as $e | .run | indices($e)`, `.end as $e | .run | index($e)`, `.end as $e | .run | rindex($e)`,
	} {
		code, err := CompileJQ(program)
		if err != nil {
			t.Fatalf("%s: %v", program, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		began := time.Now()
		value, _ := code.RunWithContext(ctx, input, JQBindings{}.Values(input)...).Next()
		cancel()
		if took := time.Since(began); !errors.Is(asError(value), context.DeadlineExceeded) || took > 10*time.Second {
			t.Errorf("%s: gave %.60v after %s, want the deadline's error soon after 50ms", program, value, took)
		}
	}
}

// With a deadline that is not reached, those functions give what gojq gives
// without one, whose own functions then run: results and errors both.
func TestTheFunctionsThatStopAtTheDeadlineGiveWhatGojqGives(t *testing.T) {
	values := `(null, 1, 1.5, nan, "ab", "abab", "", "\u00e9b", [], [1], [1, 2], [2, 1, 2, 1], [[1, 2], [3]], [[1], [3]], ["ab", "b"], ["b"], [nan], {}, {a: [1, 2], b: "xy"}, {a: [2]}, {a: null}, [{a: [1, 2]}], [{a: [1]}], true)`
	for _, call := range []string{`$l - $r`, `$l | contains($r)`, `$l | inside($r)`, `$l | indices($r)`, `$l | index($r)`, `$l | rindex($r)`,
		`("\($l)" | .[1:]) | index($r)`, `[$l, $r] | . - [$r]`} {
		program := `[` + values + ` as $l | ` + values + ` as $r | try (` + call + `) catch {error: .}]`
		code, err := CompileJQ(program)
		if err != nil {
			t.Fatalf("%s: %v", call, err)
		}
		run := func(ctx context.Context) []any {
			value, _ := code.RunWithContext(ctx, nil, JQBindings{}.Values(nil)...).Next()
			list, ok := value.([]any)
			if !ok {
				t.Fatalf("%s gave %v", call, value)
			}
			return list
		}
		ctx, cancel := context.WithCancel(context.Background())
		want, got := run(context.Background()), run(ctx)
		cancel()
		for i := range want {
			// As text, since a NaN equals nothing.
			if w, g := fmt.Sprintf("%#v", want[i]), fmt.Sprintf("%#v", got[i]); w != g {
				t.Errorf("%s, pair %d: %s with a deadline, %s without", call, i, g, w)
			}
		}
	}
	bad := map[string]any{"v": "a\xffb\xff", "x": "\xff"}
	for _, call := range []string{"indices", "index", "rindex"} {
		code, err := CompileJQ(`.x as $x | .v | ` + call + `($x)`)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		want, _ := code.RunWithContext(context.Background(), bad, JQBindings{}.Values(nil)...).Next()
		got, _ := code.RunWithContext(ctx, bad, JQBindings{}.Values(nil)...).Next()
		cancel()
		if !reflect.DeepEqual(got, want) || want == nil {
			t.Errorf("%s of invalid UTF-8: %v with a deadline, %v without", call, got, want)
		}
	}
}
