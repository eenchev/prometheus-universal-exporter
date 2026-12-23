package expr

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/alloctest"
)

// reduceUpdates are updates of reduce that add to the result in place, of
// items {k, v, g}, and, after them, ones that only look as if they could,
// where the result so far is held elsewhere as well.
var reduceUpdates = []string{
	`. + {($x.k): $x.v}`, `.[$x.k] = $x.v`, `. + [$x.v]`, `. + [$x.k, $x.v]`, `.[$x.k] += 1`, `.[$x.k] += $x.v`, `.[$x.g][$x.k] = $x.v`,
	`.[$x.g] += [$x.v]`, `.[$x.g].n += 1`, `.[$x.g][$x.k] += $x.v`, `.[$x.k] |= . + 1`, `.[$x.k] |= tostring`, `.[$x.k] -= 1`, `.[$x.k] *= 2`, `.[$x.k] /= 2`, `.[$x.k] %= 2`,
	`.a = $x.v`, `.a.b = $x.v`, `.a += $x.v`, `.["\($x.k)!"] = $x.v`, `."q\($x.k)" = 1`, `.[$x.v] = $x.k`, `.[1] = $x`, `.[-1] = $x.v`, `.[length] = $x.v`,
	`. + {($x.k): .[$x.k]}`, `. + {($x.g): .}`, `. + {last: .[$x.g]}`, `.[$x.k] = .[$x.g]`, `.[$x.k] = {old: .[$x.g], n: length}`, `. + {k: keys}`, `. + [.[$x.v]]`,
	`. + [.[{start: 0, end: $x.v}]]`, `. + .[{start: 0, end: null}]`, `.[0] = .[{start: 0, end: null}]`, `.[$x.k] = (.[$x.g] // 0)`,
	`if has($x.k) then . else . + {($x.k): $x.v} end`, `if .[$x.k] then .[$x.k] += 1 elif $x.v > 2 then . + {($x.k): 0} else .z = 1 end`, `if $x.v > 1 then .[$x.k] = 1 end`,
	`$x.k as $k | .[$k] = 1`, `.[$x.g] as $o | . + {($x.k): $o} | .[$x.g] = $x.v`, `.n += 1 | .s += $x.v`, `(.n += 1) | (. + {($x.k): .n})`, `. + $x`, `. + $x.v`, `. + null`, `. + {}`,
	`.[$x.k | ascii_upcase] = 1`, `.[$x | .k, .g] = $x.v`, `.[$x | empty] = 1`, `.[$x | .k | tostring] = $x`, `.[$x | .k, error("stop")] = 1`, `. + {($x.k): ($x.v | -. | tostring)}`, `. + {a: 1} | . + [1]`,
	`.[$x.nothing] = 1`, `. + {($x.v): 1}`, `. + error("stop")`, `.[$x.k] = $x.v - "a"`, `.[$x.g].a.b = 1`, `. + {c: ($x.k + "é" | length)}`, `.[$x.k] = ($x.v == 2 and has("a") | not)`,

	`. as $o | . + {($x.k): $o}`, `.[$x.k] = .`, `. + {($x.k): [.]}`, `. + [.]`, `. + .`, `.[$x.k] = ([., .] | length)`, `(., .) | .[$x.k] = 1`, `. + ({a: $x.v}, {b: 1})`, `.[$x.k, $x.g] = $x.v`,
	`.[$x.k] = ($x.v, 9)`, `.[$x.k] |= empty`, `.[$x.k]? = 1`, `.[$x.k] //= $x.v`, `(. + {($x.k): 1})`, `del(.[$x.k]) | .[$x.g] = 1`, `. + {($x.k): 1} | . as $o | .o = $o`, `to_entries | from_entries | .[$x.k] = 1`,
	`.[0:1] = [$x.v]`, `. + ltrimstr("a")`, `. + first`, `[.[]?] + [$x.v]`, `empty`, `if ($x.v, true) then .[$x.k] = $x.v else . end`, `def length: .; .[$x.k] = length`,
}

// reduce gives, for every update, what the same reduction gives where every
// step copies: a foreach, which hands out each result so far and so may
// never write into one, and whose last state is the reduction's result. The
// value the reduction starts from, and everything else that holds a result
// or a part of one, is afterwards as it was.
func TestAReductionThatAddsInPlaceGivesWhatACopyingOneGives(t *testing.T) {
	const items = `[{k: "a", v: 1, g: "g"}, {k: "b", v: 2, g: "h"}, {k: "a", v: 3, g: "g"}, {k: "g", v: 0, g: "a"}, {k: "c", v: 2, g: "g"}, {k: "h", v: 1, g: "h"}]`
	run := func(program string, input any) []any {
		t.Helper()
		code, err := CompileJQ(program)
		if err != nil {
			t.Fatalf("%s: %v", program, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		var values []any
		for iter := code.RunWithContext(ctx, input, JQBindings{}.Values(input)...); ; {
			value, more := iter.Next()
			if !more {
				return values
			}
			if err, failed := value.(error); failed {
				value = "error: " + err.Error()
			}
			values = append(values, value)
		}
	}
	compared := 0
	for _, update := range reduceUpdates {
		for _, start := range []string{`null`, `{}`, `[]`, `{a: 1, g: {a: 1}}`, `[1, 2, 3]`, `[[1], 2]`, `"text"`, `1`, `{a: {b: 1}, n: 1}`, `$given`, `($given, {}, $given)`} {
			// The copying twin: a comma, which no update that writes in
			// place has, with the state read back where an update gives
			// none.
			prefix, body := "", update
			if at := strings.Index(update, "; ."); strings.HasPrefix(update, "def ") {
				prefix, body = update[:at+1]+" ", update[at+2:]
			}
			program := func(update string) string {
				return prefix + `{a: 5, g: {a: 2, h: [1]}, h: 7} as $given | [` + items + ` as $items | ` + start + ` as $start | [try (reduce $items[] as $x ($start; ` + update + `)) catch {error: .}], $start, $given, $items]`
			}
			if start == `($given, {}, $given)` {
				program = func(update string) string {
					return prefix + `{a: 5, g: {a: 2, h: [1]}} as $given | [try (reduce ` + items + `[] as $x (` + start + `; ` + update + `)) catch {error: .}, $given]`
				}
			}
			got, want := run(program(body), nil), run(program(`(`+body+`), empty`), nil)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("reduce … as $x (%s; %s)\n gives %v\n  want %v", start, update, got, want)
			}
			compared++
		}
	}
	if compared < 800 {
		t.Errorf("compared %d reductions", compared)
	}
}

// An input the reduction starts from is not written into: it is the decoded
// response, which other rules read at the same time.
func TestAReductionLeavesItsInputAlone(t *testing.T) {
	for _, program := range []string{`reduce (1, 2) as $x (.; .a = $x)`, `reduce (1, 2) as $x (.; .b.c += $x)`, `reduce (1, 2) as $x (.b; .c = $x)`, `reduce (1, 2) as $x (.l; . + [$x])`, `reduce (1, 2) as $x ({}; . + $ENV | .b = 1)`, `. as $i | reduce (1, 2) as $x ({}; . + $i | .c = $x)`, `. as $i | reduce (1, 2) as $x ([]; . + $i.l)`} {
		list := make([]any, 1, 8)
		list[0] = 1
		input := map[string]any{"a": 0, "b": map[string]any{"c": 1}, "l": list}
		want := fmt.Sprint(input)
		code, err := CompileJQ(program)
		if err != nil {
			t.Fatalf("%s: %v", program, err)
		}
		if value, _ := code.RunWithContext(t.Context(), input, JQBindings{}.Values(input)...).Next(); asError(value) != nil {
			t.Errorf("%s: %v", program, value)
		}
		if got := fmt.Sprint(input); got != want || list[:2][1] != nil {
			t.Errorf("%s left its input %s, want %s", program, got, want)
		}
	}
}

// A reduction that makes an object or a list of a hundred thousand items
// takes a step an item: it copied everything it had so far at each, which
// took a minute and more. Under the race detector, where a step takes many
// times as long, it is a fifth of that.
func TestAReductionToALongResultIsNotQuadratic(t *testing.T) {
	n := alloctest.UnlessRaced(100_000, 20_000)
	for program, want := range map[string]int{
		`reduce range($n) as $i ({}; . + {"\($i)": $i}) | length`:                                    n,
		`reduce range($n) as $i ({}; .["\($i)"] = $i) | length`:                                      n,
		`reduce range($n) as $i ({}; .["\($i % ($n / 2))"] += 1) | length`:                           n / 2,
		`reduce range($n) as $i ({}; .["\($i)"].count += 1) | length`:                                n,
		`reduce range($n) as $i ([]; . + [$i]) | length`:                                             n,
		`reduce range($n) as $i ({}; "\($i)" as $k | if has($k) then . else .[$k] = 1 end) | length`: n,
		`INDEX(range($n); .) | length`:                                                               n,
	} {
		code, err := CompileJQ(strings.ReplaceAll(program, "$n", strconv.Itoa(n)))
		if err != nil {
			t.Fatalf("%s: %v", program, err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		began := time.Now()
		value, _ := code.RunWithContext(ctx, nil, JQBindings{}.Values(nil)...).Next()
		cancel()
		if value != want {
			t.Errorf("%s: gave %v after %s, want %d within a minute", program, value, time.Since(began), want)
		}
	}
}
