package transform

import (
	"context"
	"fmt"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"golang.org/x/net/html"
)

// The css transform: goquery selections of an HTML document, per metric or
// per item.

func transformCSS(ctx context.Context, doc *goquery.Document, rules []model.MetricRule, c *model.Collector) (*model.MetricSet, error) {
	out := &model.MetricSet{}
	// A rule without items makes one series, and one with items adds its
	// own room when it knows how many it selected.
	single := 0
	for i := range rules {
		if rules[i].Items == "" {
			single++
		}
	}
	out.Metrics = growSeries(ctx, out.Metrics, single)
	err := forEachRule(ctx, c, rules, func(rule model.MetricRule) error {
		if rule.Items != "" {
			return transformCSSItems(ctx, out, doc, rule, c)
		}
		matcher, err := expr.CompileCSS(rule.Expression)
		if err != nil {
			return problem(fmt.Errorf("metric %q CSS selector %q: %w", rule.Name, rule.Expression, err))
		}
		selected, err := cssSelect(ctx, doc, matcher, rule)
		if err != nil {
			return err
		}
		if rule.Histogram != nil {
			return cssHistogram(ctx, out, selected, rule, c)
		}
		if len(selected) == 0 {
			if requiredRule(rule, c) {
				return problem(model.MarkError(fmt.Errorf("metric %q CSS selector %q matched no nodes", rule.Name, rule.Expression), model.ErrMissingValue))
			}
			return nil
		}
		// Without items a rule is one series, whose labels are static:
		// validation refuses expression labels, which need items. Several
		// elements would be several series no label tells apart.
		if len(selected) > 1 {
			return problem(model.Errorf("metric %q CSS selector %q matched %d elements, but without items a css metric is one value; set items to the elements, such as '#servers tr:has(td)', and select the value and each label within one", rule.Name, rule.Expression, model.Size(len(selected))))
		}
		text := strings.TrimSpace(htmlText(selected[0]))
		if isBlank(text) {
			if requiredRule(rule, c) {
				return problem(model.MarkError(fmt.Errorf("metric %q value is missing: CSS selector %q matched an element without a value", rule.Name, rule.Expression), model.ErrMissingValue))
			}
			return nil
		}
		value, err := ruleTextValue(rule, text)
		if err != nil {
			return problem(fmt.Errorf("metric %q: %w", rule.Name, err))
		}
		labels := make(map[string]string, len(rule.Labels))
		for _, label := range rule.Labels {
			if label.Static() {
				labels[label.Name] = label.Value
			}
		}
		if err := takeSeries(ctx, rule.Name); err != nil {
			return err
		}
		out.Metrics = append(out.Metrics, model.Metric{Name: rule.Name, Help: rule.Description, Type: rule.Type, Value: value, Labels: labels})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return noSeriesIsNil(out), nil
}

// cssHistogram counts in its histogram the values of a histogram rule
// without items: the whole text of each element its selector matched. A
// rule of another type refuses more than one such element, since nothing
// would tell their series apart. A histogram's values need nothing to tell
// them apart, and its labels are static, as for every css rule without
// items. An element without a value is a missing value, and one that is not
// a number is a failing value. Each is handled by required and error_mode,
// and under log and ignore the rule carries on with the other elements.
func cssHistogram(ctx context.Context, out *model.MetricSet, elements []*html.Node, rule model.MetricRule, c *model.Collector) error {
	if len(elements) == 0 {
		return emptyHistogram(ctx, out, &rule)
	}
	labels := make(map[string]string, len(rule.Labels))
	for _, label := range rule.Labels {
		labels[label.Name] = label.Value
	}
	for i, element := range elements {
		if err := interrupted(ctx, rule); err != nil {
			return err
		}
		text := strings.TrimSpace(htmlText(element))
		var problem error
		var value float64
		if isBlank(text) {
			if !requiredRule(rule, c) {
				continue
			}
			problem = model.MarkError(model.Errorf("metric %q value is missing for element %d: CSS selector %q matched an element without a value", rule.Name, model.Position(i), rule.Expression), model.ErrMissingValue)
		} else if v, err := ruleTextValue(rule, text); err != nil {
			problem = model.Errorf("metric %q element %d: %w", rule.Name, model.Position(i), err)
		} else {
			value = v
		}
		if problem != nil {
			if handleMetricError(ctx, c, rule, problem) {
				continue
			}
			return ruleFailure(c, rule, problem)
		}
		if err := observeValue(ctx, out, &rule, value, labels); err != nil {
			return err
		}
	}
	return nil
}

// transformCSSItems evaluates a rule item by item, as transformJQItems does:
// items selects the elements the metric is about — table rows, status
// entries — and the value selector and every label selector are matched
// within one item at a time. Without items the value is the whole text of
// each selected element, so a label can only read text that is part of the
// number; with items, the value and the labels are cells of the same row.
//
// Within one item the value selector and each label selector must match at
// most one element; more is an error, since there would be no telling which
// belongs to the series. A value selector matching nothing is a missing
// metric for that item, handled by required and error_mode like any other; a
// label selector matching nothing leaves the label off.
func transformCSSItems(ctx context.Context, out *model.MetricSet, doc *goquery.Document, rule model.MetricRule, c *model.Collector) error {
	fail := func(err error) (bool, error) {
		if handleMetricError(ctx, c, rule, err) {
			return true, nil
		}
		return false, ruleFailure(c, rule, err)
	}
	itemsMatcher, err := expr.CompileCSS(rule.Items)
	if err != nil {
		_, failure := fail(fmt.Errorf("metric %q items CSS selector %q: %w", rule.Name, rule.Items, err))
		return failure
	}
	valueMatcher, err := expr.CompileCSS(rule.Expression)
	if err != nil {
		_, failure := fail(fmt.Errorf("metric %q CSS selector %q: %w", rule.Name, rule.Expression, err))
		return failure
	}
	items, err := cssSelect(ctx, doc, itemsMatcher, rule)
	if err != nil {
		return err
	}
	if len(items) == 0 && rule.Histogram != nil {
		return emptyHistogram(ctx, out, &rule)
	}
	if len(items) == 0 && requiredRule(rule, c) {
		_, failure := fail(model.MarkError(fmt.Errorf("metric %q items CSS selector %q matched no nodes", rule.Name, rule.Items), model.ErrMissingValue))
		return failure
	}
	// The rule adds its series to the set itself, with room made for one of
	// each item.
	out.Metrics = growRuleSeries(ctx, out.Metrics, &rule, len(items))
	// What a selector matches within every item is found once, for all the
	// items together, when the first item needs it (cssWithinItems).
	var valueWithin *cssWithin
	labelsWithin := make([]*cssWithin, len(rule.Labels))
	labelErrs := make([]error, len(rule.Labels))
	// one is the trimmed text of the element selector matches within item, or
	// false when it matches none.
	one := func(within *cssWithin, index int, selector string) (string, bool, error) {
		switch within.count[index] {
		case 0:
			return "", false, nil
		case 1:
			return strings.TrimSpace(htmlText(within.first[index])), true, nil
		default:
			return "", false, model.Errorf("metric %q item %d: CSS selector %q matched %d elements; within an item it must match at most one", rule.Name, model.Position(index), selector, model.Size(within.count[index]))
		}
	}
	for index := range items {
		if err := interrupted(ctx, rule); err != nil {
			return err
		}
		if valueWithin == nil {
			if valueWithin, err = cssWithinItems(ctx, items, valueMatcher, rule); err != nil {
				return err
			}
		}
		text, found, err := one(valueWithin, index, rule.Expression)
		if err == nil && (!found || isBlank(text)) {
			if !requiredRule(rule, c) {
				continue
			}
			why := "matched nothing"
			if found {
				why = "matched an element without a value"
			}
			err = model.MarkError(model.Errorf("metric %q value is missing for item %d: CSS selector %q %s", rule.Name, model.Position(index), rule.Expression, why), model.ErrMissingValue)
		}
		var value float64
		if err == nil {
			value, err = ruleTextValue(rule, text)
			if err != nil {
				err = model.Errorf("metric %q item %d: %w", rule.Name, model.Position(index), err)
			}
		}
		labels := make(map[string]string, len(rule.Labels))
		for l, label := range rule.Labels {
			if err != nil {
				break
			}
			if label.Static() {
				labels[label.Name] = label.Value
				continue
			}
			if labelsWithin[l] == nil && labelErrs[l] == nil {
				matcher, compileErr := expr.CompileCSS(label.Expression)
				if compileErr != nil {
					labelErrs[l] = fmt.Errorf("metric %q label %q CSS selector %q: %w", rule.Name, label.Name, label.Expression, compileErr)
				} else if within, stopped := cssWithinItems(ctx, items, matcher, rule); stopped != nil {
					return stopped
				} else {
					labelsWithin[l] = within
				}
			}
			if labelErrs[l] != nil {
				err = labelErrs[l]
				break
			}
			var labelText string
			if labelText, _, err = one(labelsWithin[l], index, label.Expression); err == nil {
				labels[label.Name] = labelText
			}
		}
		if err == nil {
			if missing := missingRequiredLabel(rule, labels); missing != nil {
				err = model.Errorf("%w for item %d", missing, model.Position(index))
			}
		}
		if err != nil {
			if carryOn, failure := fail(err); !carryOn {
				return failure
			}
			continue
		}
		if err := addSeries(ctx, out, &rule, value, labels); err != nil {
			return err
		}
	}
	return nil
}

// cssStop ends the matching of a selector once the transform's context is
// done. A selector costs more than a look at each element: `tr:nth-child(2n)`
// counts the rows before each row, and `tr.x ~ tr` goes back over them, so
// over a table of tens of thousands of rows one selector took minutes, long
// after the probe's time was up. goquery matches a whole document before it
// gives back anything, so the exporter walks the document itself and asks
// after the context as it goes.
type cssStop struct {
	ctx     context.Context
	matches int
	stopped bool
}

// cssStopEvery is how many elements are matched between two looks at the
// context: one element of a large table may take a millisecond.
const cssStopEvery = 16

// done counts an element about to be matched, and reports whether the
// matching is to end.
func (s *cssStop) done() bool {
	if s.matches++; !s.stopped && s.matches%cssStopEvery == 0 && s.ctx.Err() != nil {
		s.stopped = true
	}
	return s.stopped
}

// cssSelect returns the elements of the document that selector matches, in
// document order, or the transform's failure when its context is done first.
// Only elements are asked about: the library matches text too for a selector
// such as `:contains('5')`, which then found the text as well as the element
// that holds it, two matches for one.
func cssSelect(ctx context.Context, doc *goquery.Document, selector *expr.CSSSelector, rule model.MetricRule) ([]*html.Node, error) {
	root := doc.Nodes[0]
	query := selector.Query()
	stop := cssStop{ctx: ctx}
	var selected []*html.Node
	for node := root; ; {
		if node.Type == html.ElementNode {
			if stop.done() {
				return nil, interruptedAt(ctx, rule.Name)
			}
			if query.Match(node) {
				selected = append(selected, node)
			}
		}
		if node.FirstChild != nil {
			node = node.FirstChild
			continue
		}
		for node != root && node.NextSibling == nil {
			node = node.Parent
		}
		if node == root {
			return selected, nil
		}
		node = node.NextSibling
	}
}

// cssWithin is what one selector matches within each item of a css rule
// with items: count[i] is how many elements it matches among the descendants
// of items[i], and first[i] the first of them in document order.
type cssWithin struct {
	count []int
	first []*html.Node
}

// cssWithinItems finds what selector matches within every item, in one walk
// of the items' subtrees. Matching item by item walked each item's subtree
// separately. Items nested in one another (divs or list entries hundreds
// deep) were walked once for every item around them, and each walk's matches
// were copied out, which cost the depth times the body. Whether a node
// matches a selector depends on the node and the document around it, never
// on the item it is looked for in. So each node is matched once here, and
// what lies within an item is the run of matches found while its subtree is
// walked. items are in document order, as a selection from the document
// holds them, so the walk meets nested items in that order. Only elements
// are matched, as in cssSelect, and the walk ends with the transform's
// failure when its context is done.
func cssWithinItems(ctx context.Context, items []*html.Node, selector *expr.CSSSelector, rule model.MetricRule) (*cssWithin, error) {
	w := &cssWithinWalk{
		items:    items,
		selector: selector.Query(),
		stop:     cssStop{ctx: ctx},
		matched:  make([]*html.Node, 0, len(items)),
		within:   &cssWithin{count: make([]int, len(items)), first: make([]*html.Node, len(items))},
	}
	for w.next < len(items) {
		w.next++
		w.item(w.next - 1)
	}
	if w.stop.stopped {
		return nil, interruptedAt(ctx, rule.Name)
	}
	return w.within, nil
}

// cssWithinWalk is the state of cssWithinItems' walk: matched holds every
// match found so far, in document order, and next is the item the walk
// meets next.
type cssWithinWalk struct {
	items    []*html.Node
	selector *expr.CSSQuery
	stop     cssStop
	matched  []*html.Node
	next     int
	within   *cssWithin
}

// item walks what is beneath items[i] and counts what was matched there as
// its own.
func (w *cssWithinWalk) item(i int) {
	before := len(w.matched)
	for child := w.items[i].FirstChild; child != nil; child = child.NextSibling {
		w.node(child)
	}
	if w.within.count[i] = len(w.matched) - before; w.within.count[i] > 0 {
		w.within.first[i] = w.matched[before]
	}
}

// node matches an element beneath an item, and walks what is beneath it: as
// an item of its own when it is the item the walk meets next.
func (w *cssWithinWalk) node(n *html.Node) {
	if n.Type != html.ElementNode || w.stop.done() {
		return
	}
	if w.selector.Match(n) {
		w.matched = append(w.matched, n)
	}
	if w.next < len(w.items) && w.items[w.next] == n {
		w.next++
		w.item(w.next - 1)
		return
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		w.node(child)
	}
}
