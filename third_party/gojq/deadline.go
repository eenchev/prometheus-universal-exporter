package gojq

import "unicode/utf8"

// This file, and the line that uses it in execute.go, are
// prometheus-universal-exporter's: see PATCH.md beside it.

// call is f, the function name, of x and args. The functions that compare
// each item of one array with each of another take the product of the two
// lengths, minutes for two of a hundred thousand, and a program sees that
// its context has ended between its functions alone. Here they look at every
// comparison, and give the context's error once it has. What they give
// otherwise is what f does.
func (env *env) call(f func(any, []any) any, name string, x any, args []any) any {
	switch name {
	case "_subtract", "contains", "inside", "indices", "index", "rindex":
	default:
		return f(x, args)
	}
	done := env.ctx.Done()
	if done == nil {
		return f(x, args)
	}
	s := &stoppable{done: done}
	var v any
	switch name {
	case "_subtract":
		l, ok := args[0].([]any)
		r, both := args[1].([]any)
		if !ok || !both {
			return f(x, args)
		}
		v = s.subtract(l, r)
	case "contains":
		v = s.contains(x, args[0])
	case "inside":
		v = s.contains(args[0], x)
	default:
		vs, xs, ok := indexed(x, args[0])
		if !ok {
			return f(x, args)
		}
		v = s.index(name, vs, xs)
	}
	if s.stopped {
		return env.ctx.Err()
	}
	return v
}

// stoppable is a function that ends early once done is closed: stopped is
// then set, and what the function gives is not its result.
type stoppable struct {
	done    <-chan struct{}
	stopped bool
}

func (s *stoppable) stop() bool {
	if !s.stopped {
		select {
		case <-s.done:
			s.stopped = true
		default:
		}
	}
	return s.stopped
}

// subtract is funcOpSub of two arrays.
func (s *stoppable) subtract(l, r []any) any {
	v := make([]any, 0, len(l))
L:
	for _, l := range l {
		for _, r := range r {
			if s.stop() {
				return nil
			}
			if Compare(l, r) == 0 {
				continue L
			}
		}
		v = append(v, l)
	}
	return v
}

// contains is funcContains.
func (s *stoppable) contains(l, r any) any {
	switch lv := l.(type) {
	case []any:
		if rv, ok := r.([]any); ok {
			return s.containsAll(lv, rv)
		}
	case map[string]any:
		if rv, ok := r.(map[string]any); ok {
			if len(lv) < len(rv) {
				return false
			}
			for k, r := range rv {
				if l, ok := lv[k]; !ok || s.contains(l, r) != true {
					return false
				}
			}
			return true
		}
	}
	return funcContains(l, r)
}

func (s *stoppable) containsAll(l, r []any) bool {
R:
	for _, r := range r {
		for _, l := range l {
			if s.stop() {
				return false
			}
			if s.contains(l, r) == true {
				continue R
			}
		}
		return false
	}
	return true
}

// indexed are the arrays that funcIndices, funcIndex and funcRindex look
// for x in v with, and false where they look for a text in a text, or fail.
func indexed(v, x any) (vs, xs []any, ok bool) {
	switch v := v.(type) {
	case []any:
		if xs, ok := x.([]any); ok {
			return v, xs, true
		}
		return v, []any{x}, true
	case string:
		if x, ok := x.(string); ok && (!utf8.ValidString(v) || !utf8.ValidString(x)) {
			return explode(v), explode(x), true
		}
	}
	return nil, nil, false
}

// index is funcIndices, funcIndex or funcRindex, as name says, of arrays.
func (s *stoppable) index(name string, vs, xs []any) any {
	rs := []any{}
	last := len(vs) - len(xs)
	for n := 0; n <= last && len(xs) > 0; n++ {
		i := n
		if name == "rindex" {
			i = last - n
		}
		if s.stop() {
			return nil
		}
		if Compare(vs[i:i+len(xs)], xs) != 0 {
			continue
		}
		if name != "indices" {
			return i
		}
		rs = append(rs, i)
	}
	if name != "indices" {
		return nil
	}
	return rs
}
