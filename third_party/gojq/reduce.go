package gojq

import (
	"maps"
	"reflect"
	"strings"
	"unsafe"
)

// This file, and the lines that use it in compiler.go, are
// prometheus-universal-exporter's: see PATCH.md beside it.
//
// reduce $items[] as $x ({}; . + {($x): 1}) and reduce $items[] as $x ({};
// .[$x] = 1) make an object of the whole result so far at every step, which
// is the square of its keys in all: some seconds for twenty thousand. Where
// no one but the reduction can hold that result, a step here adds to it in
// place instead.
//
// That is decided from the text of the update alone, and only for one that
// is made of the few forms below, every other being compiled as gojq
// compiles it:
//
//   - . + E, .[K] = E, .[K] += E and the other arithmetic updates, and
//     .[K] |= F, of one or more indices K, or fields;
//   - ., U | U, E as $v | U, and if E then U else U end, of such updates U;
//   - .[E | G] = E, alone, where G is any expression at all, which is what
//     INDEX does.
//
// E, K and F are expressions that give exactly one value each (single), and
// that value is never the result itself: . is not one of them, nor is a
// function that may give its input back. So the result is on no stack and in
// no variable but the reduction's own when a step changes it. What an
// expression reads out of the result, .[$x] or a slice of an array, stays as
// it is: only the outermost object is written into, never a value within it,
// and an array is only added to past its end.

// accumulator is the result so far of a reduction, once the reduction has
// made it itself: the object or array whose address it holds. The reduction
// starts with a value that others may hold, and copies it at its first step.
type accumulator struct {
	at  unsafe.Pointer
	len int
}

func (a *accumulator) own(v any) any {
	switch w := v.(type) {
	case map[string]any:
		a.at = reflect.ValueOf(w).UnsafePointer()
	case []any:
		a.at, a.len = unsafe.Pointer(unsafe.SliceData(w)), len(w)
	default:
		a.at = nil
	}
	return v
}

func (a *accumulator) owns(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		return v != nil && a.at == reflect.ValueOf(v).UnsafePointer()
	case []any:
		return len(v) > 0 && a.at == unsafe.Pointer(unsafe.SliceData(v)) && a.len == len(v)
	}
	return false
}

func funcAccumulator(any, []any) any { return &accumulator{} }

// The names of the two functions below, by which made (maxvalue.go) knows
// that what they give is as much theirs as a new value.
const (
	accumulateAdd   = "_add into"
	accumulateIndex = "_setpath into"
)

// funcAccumulateAdd is funcOpAdd of the result so far v and args[0].
func funcAccumulateAdd(v any, args []any) any {
	a := args[1].(*accumulator)
	switch l := v.(type) {
	case map[string]any:
		if r, ok := args[0].(map[string]any); ok && len(r) > 0 && a.owns(l) {
			maps.Copy(l, r)
			return l
		}
	case []any:
		if r, ok := args[0].([]any); ok && len(r) > 0 && a.owns(l) {
			return a.own(append(l, r...))
		}
	}
	w := funcOpAdd(nil, v, args[0])
	// An empty side gives the other one, which is not new.
	if given(w, v) || given(w, args[0]) {
		return w
	}
	return a.own(w)
}

// funcAccumulateIndex sets the value at the path args[0] of the result so
// far v to args[1].
func funcAccumulateIndex(v any, args []any) any {
	path, n, a := args[0].([]any), args[1], args[2].(*accumulator)
	if l, ok := v.(map[string]any); ok && a.owns(l) {
		if k, ok := path[0].(string); ok {
			u, err := update(l[k], path[1:], n, nil)
			if err != nil {
				return &func2WrapError{"setpath", v, path, n, err}
			}
			l[k] = u
			return l
		}
	}
	w := setpath(v, path, n, nil)
	if _, failed := w.(error); failed {
		return w
	}
	return a.own(w)
}

// funcAccumulatePath is the path of the indices args for the result so far
// v, looked up one after the other as path(.[K]) does, whose error it gives.
func funcAccumulatePath(v any, args []any) any {
	path := make([]any, len(args))
	for i := range args {
		path[i] = args[len(args)-1-i]
		if v = funcIndex2(nil, v, path[i]); v != nil {
			if err, failed := v.(error); failed {
				return err
			}
		}
	}
	return path
}

// compileUpdate gives what compiles the update of a reduction whose result
// so far is in the variable v: into what adds to the result in place when
// the update has the form for it, and as gojq does otherwise. It is called
// where the reduction's first value has just been stored.
func (c *compiler) compileUpdate(e *Query, v [2]int) func() error {
	inPlace := false
	key := c.anyKey(e)
	if key == nil && (!c.accumulates(e, &inPlace) || !inPlace) {
		return func() error { return c.compileQuery(e) }
	}
	a := c.newVariable()
	c.append(&code{op: oppush, v: nil})
	c.append(&code{op: opcall, v: [3]any{funcAccumulator, 0, "_accumulator"}})
	c.append(&code{op: opstore, v: a})
	if key != nil {
		return func() error { return c.compileAnyKey(key, e.Right, v, a) }
	}
	return func() error { return c.compileAccumulate(e, a) }
}

// anyKey is E | G of an update .[E | G] = E, and nil for another. G may
// give any number of keys, each of which is set.
func (c *compiler) anyKey(e *Query) *Query {
	if e.Op != OpAssign || len(e.FuncDefs) > 0 || !c.single(e.Right, true) {
		return nil
	}
	t := e.Left.Term
	if t == nil || len(e.Left.FuncDefs) > 0 || t.Type != TermTypeIndex || len(t.SuffixList) > 0 || t.Index.IsSlice || t.Index.Start == nil {
		return nil
	}
	key := t.Index.Start
	if key.Op != OpPipe || len(key.FuncDefs) > 0 || len(key.Patterns) > 0 || !c.single(key.Left, true) {
		return nil
	}
	return key
}

// compileAnyKey compiles .[key] = value of the result so far, which is on
// the stack and in the variable v. The reduction stores the result of each
// key there before it asks for the next one, so that is where the next one
// finds it.
func (c *compiler) compileAnyKey(key, value *Query, v, a [2]int) error {
	defer c.newScopeDepth()()
	before := c.newVariable()
	c.append(&code{op: opstore, v: before})
	c.append(&code{op: opload, v: a})
	c.append(&code{op: opload, v: before})
	if err := c.compileSingle(value); err != nil {
		return err
	}
	c.append(&code{op: opload, v: before})
	if err := c.compileSingle(key); err != nil {
		return err
	}
	c.append(&code{op: opload, v: v})
	c.append(&code{op: opcall, v: [3]any{funcAccumulatePath, 1, "_path into"}})
	c.append(&code{op: opload, v: v})
	c.append(&code{op: opcall, v: [3]any{funcAccumulateIndex, 3, accumulateIndex}})
	return nil
}

// accumulates says whether e is an update of the forms above; inPlace is set
// when it has a step that changes the result.
func (c *compiler) accumulates(e *Query, inPlace *bool) bool {
	if len(e.FuncDefs) > 0 {
		return false
	}
	if t := e.Term; t != nil {
		if len(t.SuffixList) > 0 {
			return false
		}
		switch t.Type {
		case TermTypeIdentity:
			return true
		case TermTypeQuery:
			return c.accumulates(t.Query, inPlace)
		case TermTypeIf:
			if !c.single(t.If.Cond, true) || !c.accumulates(t.If.Then, inPlace) {
				return false
			}
			for _, elif := range t.If.Elif {
				if !c.single(elif.Cond, true) || !c.accumulates(elif.Then, inPlace) {
					return false
				}
			}
			return t.If.Else == nil || c.accumulates(t.If.Else, inPlace)
		}
		return false
	}
	switch e.Op {
	case OpPipe:
		if len(e.Patterns) == 0 {
			return c.accumulates(e.Left, inPlace) && c.accumulates(e.Right, inPlace)
		}
		return len(e.Patterns) == 1 && e.Patterns[0].Name != "" && c.single(e.Left, true) && c.accumulates(e.Right, inPlace)
	case OpAdd:
		*inPlace = true
		return e.Left.isIdentity() && c.single(e.Right, true)
	case OpAssign, OpUpdateAdd, OpUpdateSub, OpUpdateMul, OpUpdateDiv, OpUpdateMod:
		*inPlace = true
		return c.indices(e.Left) != nil && c.single(e.Right, true)
	case OpModify:
		*inPlace = true
		return c.indices(e.Left) != nil && c.single(e.Right, false)
	}
	return false
}

func (e *Query) isIdentity() bool {
	return e.Term != nil && e.Term.Type == TermTypeIdentity && len(e.Term.SuffixList) == 0 && len(e.FuncDefs) == 0
}

// maxIndices is the most indices of one path, each of which is an argument
// of a function (env.args).
const maxIndices = 16

// indices are the indices of e when it is .[K], .field or several of them
// after one another, each of a single value, and nil otherwise.
func (c *compiler) indices(e *Query) []*Index {
	t := e.Term
	if t == nil || len(e.FuncDefs) > 0 {
		return nil
	}
	var indices []*Index
	switch t.Type {
	case TermTypeIndex:
		indices = append(indices, t.Index)
	case TermTypeIdentity:
	default:
		return nil
	}
	for _, s := range t.SuffixList {
		if s.Index == nil {
			return nil
		}
		indices = append(indices, s.Index)
	}
	if len(indices) > maxIndices {
		return nil
	}
	for _, x := range indices {
		if !c.singleIndex(x, true) {
			return nil
		}
	}
	return indices
}

func (c *compiler) singleIndex(x *Index, result bool) bool {
	switch {
	case x.IsSlice:
		return false
	case x.Str != nil:
		return c.singleString(x.Str, result)
	case x.Start != nil:
		return c.single(x.Start, result)
	}
	return true
}

// Functions that give one value, or an error, for every input: with a new
// one, a number, a boolean or a text, which is never the object or array
// they were given, and others.
var (
	singleNew = " length/0 utf8bytelength/0 type/0 not/0 tostring/0 tojson/0 tonumber/0 keys/0 floor/0 ceil/0 round/0 sqrt/0 fabs/0" +
		" ascii_downcase/0 ascii_upcase/0 has/1 startswith/1 endswith/1 test/1 split/1 join/1 "
	singleAny = " fromjson/0 add/0 min/0 max/0 sort/0 unique/0 reverse/0 first/0 last/0 to_entries/0 from_entries/0 ltrimstr/1 rtrimstr/1 trim/0 "
)

// single says whether e gives exactly one value, or an error, and has no
// effect beside it; and, when result says that its input is the result so
// far, never that result itself.
func (c *compiler) single(e *Query, result bool) bool {
	if len(e.FuncDefs) > 0 {
		return false
	}
	if e.Term != nil {
		return c.singleTerm(e.Term, result)
	}
	switch e.Op {
	case OpPipe:
		// What the left side gives is not the result, so neither is what
		// the right side makes of it.
		return len(e.Patterns) == 0 && c.single(e.Left, result) && c.single(e.Right, false)
	case OpAdd, OpSub, OpMul, OpDiv, OpMod, OpEq, OpNe, OpGt, OpLt, OpGe, OpLe, OpAnd, OpOr:
		return c.single(e.Left, result) && c.single(e.Right, result)
	}
	return false
}

func (c *compiler) singleTerm(e *Term, result bool) bool {
	first := e.Type
	for _, s := range e.SuffixList {
		if s.Index == nil || !c.singleIndex(s.Index, result) {
			return false
		}
		if first == TermTypeIdentity {
			first = TermTypeIndex
		}
	}
	switch first {
	case TermTypeIdentity:
		return !result
	case TermTypeNull, TermTypeTrue, TermTypeFalse, TermTypeNumber:
		return true
	case TermTypeIndex:
		return e.Index == nil || c.singleIndex(e.Index, result)
	case TermTypeString:
		return c.singleString(e.Str, result)
	case TermTypeQuery:
		return c.single(e.Query, result)
	case TermTypeUnary:
		return c.singleTerm(e.Unary.Term, result)
	case TermTypeArray:
		return e.Array.Query == nil || c.single(e.Array.Query, result)
	case TermTypeObject:
		for _, kv := range e.Object.KeyVals {
			if kv.KeyString != nil && !c.singleString(kv.KeyString, result) ||
				kv.KeyQuery != nil && !c.single(kv.KeyQuery, result) ||
				kv.Val != nil && !c.single(kv.Val, result) {
				return false
			}
		}
		return true
	case TermTypeIf:
		for _, elif := range e.If.Elif {
			if !c.single(elif.Cond, result) || !c.single(elif.Then, result) {
				return false
			}
		}
		// Without else, what if gives is its input.
		return c.single(e.If.Cond, result) && c.single(e.If.Then, result) &&
			(e.If.Else == nil && !result || e.If.Else != nil && c.single(e.If.Else, result))
	case TermTypeFunc:
		return c.singleFunc(e.Func, result)
	}
	return false
}

func (c *compiler) singleString(e *String, result bool) bool {
	for _, q := range e.Queries {
		if q.Term == nil || q.Term.Str == nil && !c.single(q, result) {
			return false
		}
	}
	return true
}

func (c *compiler) singleFunc(e *Func, result bool) bool {
	if e.Name[0] == '$' {
		return true
	}
	name := " " + e.Name + "/" + string(rune('0'+len(e.Args))) + " "
	if !strings.Contains(singleNew, name) && (result || !strings.Contains(singleAny, name)) {
		return false
	}
	// The program's own function of the name, or the exporter's, may do
	// anything.
	if _, own := c.customFuncs[e.Name]; own {
		return false
	}
	if f, v := c.lookupFuncOrVariable(e.Name); f != nil || v != nil {
		return false
	}
	for _, s := range c.scopes {
		for _, f := range s.funcs {
			if f.name == e.Name {
				return false
			}
		}
	}
	for _, arg := range e.Args {
		if !c.single(arg, result) {
			return false
		}
	}
	return true
}

// compileAccumulate compiles e, an update accumulates takes, of the result
// so far on the stack, whose accumulator is in the variable a.
func (c *compiler) compileAccumulate(e *Query, a [2]int) error {
	if t := e.Term; t != nil {
		switch t.Type {
		case TermTypeQuery:
			return c.compileAccumulate(t.Query, a)
		case TermTypeIf:
			return c.compileAccumulateIf(t.If, a)
		}
		return nil
	}
	defer c.newScopeDepth()()
	switch e.Op {
	case OpPipe:
		if len(e.Patterns) == 0 {
			if err := c.compileAccumulate(e.Left, a); err != nil {
				return err
			}
			return c.compileAccumulate(e.Right, a)
		}
		c.append(&code{op: opdup})
		if err := c.compileSingle(e.Left); err != nil {
			return err
		}
		c.append(&code{op: opstore, v: c.pushVariable(e.Patterns[0].Name)})
		return c.compileAccumulate(e.Right, a)
	case OpAdd:
		v := c.newVariable()
		c.append(&code{op: opstore, v: v})
		c.append(&code{op: opload, v: a})
		c.append(&code{op: opload, v: v})
		if err := c.compileSingle(e.Right); err != nil {
			return err
		}
		c.append(&code{op: opload, v: v})
		c.append(&code{op: opcall, v: [3]any{funcAccumulateAdd, 2, accumulateAdd}})
		return nil
	}
	v := c.newVariable()
	c.append(&code{op: opstore, v: v})
	c.append(&code{op: opload, v: a})
	c.append(&code{op: opload, v: v})
	if err := c.compileValue(e); err != nil {
		return err
	}
	if xs := e.Left.toIndices(nil); xs != nil && e.Op == OpAssign {
		// gojq does not look the path up here either.
		c.append(&code{op: oppush, v: xs})
	} else {
		indices := c.indices(e.Left)
		for _, x := range indices {
			c.append(&code{op: opload, v: v})
			if err := c.compileIndexKey(x); err != nil {
				return err
			}
		}
		c.append(&code{op: opload, v: v})
		c.append(&code{op: opcall, v: [3]any{funcAccumulatePath, len(indices), "_path into"}})
	}
	c.append(&code{op: opload, v: v})
	c.append(&code{op: opcall, v: [3]any{funcAccumulateIndex, 3, accumulateIndex}})
	return nil
}

// compileValue compiles what e, an update of .[K], sets it to, of the result
// so far on the stack: E for .[K] = E, .[K] + E for .[K] += E, and .[K] | F
// for .[K] |= F.
func (c *compiler) compileValue(e *Query) error {
	value := &Query{Left: e.Left, Right: e.Right}
	switch e.Op {
	case OpAssign:
		value = e.Right
	case OpModify:
		value.Op = OpPipe
	case OpUpdateAdd:
		value.Op = OpAdd
	case OpUpdateSub:
		value.Op = OpSub
	case OpUpdateMul:
		value.Op = OpMul
	case OpUpdateDiv:
		value.Op = OpDiv
	case OpUpdateMod:
		value.Op = OpMod
	}
	return c.compileSingle(value)
}

// compileSingle compiles an expression whose value is not where a path
// leads, as gojq marks those of its assignments, conditions and bindings.
func (c *compiler) compileSingle(e *Query) error {
	defer c.newScopeDepth()()
	c.append(&code{op: opexpbegin})
	if err := c.compileQuery(e); err != nil {
		return err
	}
	c.append(&code{op: opexpend})
	return nil
}

func (c *compiler) compileIndexKey(x *Index) error {
	if k := x.toIndexKey(); k != nil {
		c.append(&code{op: opconst, v: k})
		return nil
	}
	if x.Str != nil {
		return c.compileString(x.Str)
	}
	return c.compileSingle(x.Start)
}

func (c *compiler) compileAccumulateIf(e *If, a [2]int) error {
	c.append(&code{op: opdup})
	if err := c.compileSingle(e.Cond); err != nil {
		return err
	}
	setjumpifnot := c.lazy(func() *code {
		return &code{op: opjumpifnot, v: len(c.codes)}
	})
	if err := c.compileAccumulate(e.Then, a); err != nil {
		return err
	}
	defer c.lazy(func() *code {
		return &code{op: opjump, v: len(c.codes)}
	})()
	setjumpifnot()
	if len(e.Elif) > 0 {
		return c.compileAccumulateIf(&If{e.Elif[0].Cond, e.Elif[0].Then, e.Elif[1:], e.Else}, a)
	}
	if e.Else != nil {
		return c.compileAccumulate(e.Else, a)
	}
	return nil
}
