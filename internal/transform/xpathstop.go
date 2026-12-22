package transform

import "context"

// The XPath engine knows no deadline: it evaluates an expression to its end.
// `count(//v[count(../preceding-sibling::i) > 5])` costs the square of the
// document, so over tens of thousands of nodes one expression took minutes.
// The probe went on long after its budget had passed and Prometheus had
// given up on it, and held its place in max_concurrent_probes. Asking after
// the context between the nodes of a rule does not help, because the time is
// spent before the first is known.
//
// The engine moves by the navigators the exporter hands it, and copies one
// at every step. So the copy asks after the context (xmlCursor, htmlCursor),
// and once it is done ends the evaluation the one way there is out of the
// engine: a panic, with a value of its own, which evaluateXPathRule recovers
// as the end of the transform and not as a failure of the rule.

// xpathStopEvery is how many steps of the engine pass between two looks at
// the context: few enough to stop within a millisecond or so, and enough
// that looking costs nothing beside the steps.
const xpathStopEvery = 1024

// xpathStop ends the engine's evaluations once ctx is done. One belongs to
// one transform, which runs in one goroutine.
type xpathStop struct {
	ctx   context.Context
	steps int
}

// xpathStopped is what check panics with.
type xpathStopped struct{}

// check counts a step of the engine, and panics with xpathStopped when the
// context is found done. A nil stop never is.
func (s *xpathStop) check() {
	if s == nil {
		return
	}
	if s.steps++; s.steps%xpathStopEvery == 0 && s.ctx.Err() != nil {
		panic(xpathStopped{})
	}
}

// withXPathStop is nodes with every evaluation of the engine ended once ctx
// is done.
func withXPathStop[N comparable](ctx context.Context, nodes xpathNodes[N]) xpathNodes[N] {
	stop := &xpathStop{ctx: ctx}
	rooted := startedXPathNodes(nodes, xpathStart{document: true, stop: stop})
	nodes = startedXPathNodes(nodes, xpathStart{stop: stop})
	nodes.rooted = &rooted
	return nodes
}
