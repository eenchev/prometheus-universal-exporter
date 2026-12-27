package decode

import (
	"math/bits"

	"gopkg.in/yaml.v3"
)

// The YAML library (gopkg.in/yaml.v3 v3.0.1, decode.go, mapping) refuses a
// key written twice by comparing every two keys of a mapping. Nothing
// switches that off. A mapping of n keys costs n(n-1)/2 comparisons: 5 s for
// the 40,000 keys of a 600 kB body. Where keys are written twice, it also
// makes a text for each two of them: 137 MB for a key written 1200 times in
// 6 kB. limits.max_response_bytes bounds the body, not what the library
// makes of it, so a target's answer could stall the exporter or exhaust its
// memory.
//
// So a document is scanned once before it is decoded (yamlLearnt). Only a
// document the library would handle badly is decoded some other way than
// by the library as a whole:
//
//   - The library decodes a document with no duplicate key and no mapping
//     of more than yamlLargeMapping keys, as it always did. It also decodes
//     one with duplicate keys but no such mapping, if the library lists its
//     problems in no more than yamlProblemTextDecoded bytes.
//   - Any other document with duplicate keys is refused here (yamlRefusal)
//     with the error the library would have made. Its first problems are
//     worded and the rest counted, without making the list.
//   - A document with no duplicate key and a large mapping is decoded by
//     yamlWalk. It decodes the large mappings a part at a time and hands
//     everything else to the library.
//
// Either way a document costs time and memory linear in its size. The scan
// uses a stack no deeper than the document is nested. The library's parser,
// which itself makes a call for each level, bounds that at 10,000 levels of
// indentation and 10,000 of brackets. learn, yamlRefusal.read and
// yamlWalk.learn call themselves for what a node holds and follow no alias.
// The problem total is added up without a call for each node (listed).
// yamlWalk calls itself as the library's own decoding does: for each node
// in another and for what an alias stands for. Each such node is counted
// against what the library allows the aliases of a document.
//
// A document decodes into a value nested MaxDepth deep at most, as every
// response does. A document whose sequences and mappings nest deeper,
// counting an alias as what it stands for, is refused before anything
// decodes it (yamlTooDeep). Neither the parser nor the library's decoding
// keeps a document within that. The decoding follows an alias into what it
// stands for, so a chain of anchors that each hold an alias of the previous
// one is a stack as deep as the chain is long, with no bound. The one count
// bounds both the value and the stack. Where there is no alias, it is found
// in the single scan (learn). Where there is one, it is added up through the
// aliases like the problems, without a call for each node (deepest).

// yamlLargeMapping is the most keys a mapping may have for the library to
// decode it whole. It is also how many keys of a larger mapping are handed
// to the library at a time. With 128 keys the library compares each key with
// 64 others on average, a small part of the cost of decoding the key and its
// value. Measured on a mapping of 200,000 keys, parts of 8 to 128 keys
// decode in the same time, about 1 µs a key. Parts of 256 take 1.3 times as
// long, of 512 1.7 times and of 1024 2.5 times. Few documents have a mapping
// of more than 128 keys, so few are decoded differently than before.
const yamlLargeMapping = 128

// yamlProblemTextDecoded is the most text the problems of a document may
// come to for the library to be left to list them. Each problem counts as
// yamlProblemText bytes plus its key. That is about a thousand problems of
// short keys: a key of one or two bytes written 45 times, and one of three
// bytes written 44 times. Past it the list is not made. The text is bounded
// rather than the number of problems because a problem holds its key: a
// thousand problems of a key of 200 kB would be 200 MB.
const (
	yamlProblemTextDecoded = 64 << 10
	yamlProblemText        = 64
)

// yamlKeysCompared is the most keys a mapping may have for its keys to be
// compared two by two, as the library does, when it is scanned for a
// duplicate key. That allocates nothing and, up to this size, costs less
// than a table of the keys. Measured: 24 keys are compared in 0.7 µs and put
// in a table in 1.0 µs; 32 keys in 1.5 µs and 1.2 µs. Most mappings of a
// document are that small.
const yamlKeysCompared = 24

// yamlKeysKept is how many keys the table kept from one mapping to the next
// has room for; a larger mapping is given a table of its own, since a table
// costs its size to empty.
const yamlKeysKept = 1024

// yamlCountless is where a count that could grow with the square of the
// document, or with what its aliases expand to, stops growing.
const yamlCountless = 1 << 62

func yamlPlus(a, b uint64) uint64 {
	if sum := a + b; sum >= a && sum < yamlCountless {
		return sum
	}
	return yamlCountless
}

func yamlTimes(a, b uint64) uint64 {
	if over, product := bits.Mul64(a, b); over == 0 && product < yamlCountless {
		return product
	}
	return yamlCountless
}

// yamlKey is what the library tells two keys of a mapping apart by: the
// kind of node and its text, which is empty for a key that is a sequence or
// a mapping and the anchor's name for an alias.
type yamlKey struct {
	kind  yaml.Kind
	value string
}

// yamlTwice is what a mapping with keys written twice comes to: how many
// problems the library lists for it, one for each two of a key written k
// times, and how much text they are counted as.
type yamlTwice struct {
	problems, text uint64
}

// yamlLearnt is what one scan of a document tells about it: whether any
// mapping is large, how many problems the duplicate keys come to, and which
// mappings have them.
//
// The problems are counted as the library lists them when nothing else
// stops it. A mapping with a duplicate key is not read further. Neither is
// the value of a key that is itself such a mapping.
type yamlLearnt struct {
	large    int
	hasLarge bool
	// aliases is whether the document has an alias anywhere.
	aliases bool
	// problems is how many problems the library lists for the document read
	// in its order, an alias not followed.
	problems uint64
	twice    map[*yaml.Node]yamlTwice
	// seen is the table of a mapping's keys, kept for the next mapping.
	seen map[yamlKey]uint32
	// lists is how much text the problems under an anchored node come to.
	lists map[*yaml.Node]uint64
	// inside is how many sequences and mappings the node being looked at is
	// in, itself counted, and nested the most that came to: how deep the
	// document is nested as it is written, an alias not followed.
	inside, nested int
	// depths is how deep an anchored node is nested through its aliases
	// (deepest).
	depths map[*yaml.Node]uint64
	// compared counts the comparisons of two keys, for the tests.
	compared int
	// notScalar is the first key, in document order, that is a sequence, a
	// mapping or an alias of one; nil when there is none (yamlNotScalarKey).
	// notScalarLines holds the lines such keys are on: true for a sequence
	// or a mapping, false for what an alias stands for. Those lines are
	// where the library reports such a key (ofNotScalarKey).
	notScalar      *yaml.Node
	notScalarLines map[int]bool
}

// notScalarKey takes key, a key that is a sequence or a mapping or an alias
// of one, as one more such key.
func (l *yamlLearnt) notScalarKey(key *yaml.Node) {
	if l.notScalar == nil {
		l.notScalar, l.notScalarLines = key, map[int]bool{}
	}
	if key.Kind != yaml.AliasNode {
		l.notScalarLines[key.Line] = true
	} else if _, has := l.notScalarLines[key.Alias.Line]; !has {
		l.notScalarLines[key.Alias.Line] = false
	}
}

// keys is an empty table for the keys of a mapping of so many pairs. It is
// left to grow with the different keys it is given, which may be one.
func (l *yamlLearnt) keys(pairs int) map[yamlKey]uint32 {
	if pairs > yamlKeysKept {
		return map[yamlKey]uint32{}
	}
	if l.seen == nil {
		l.seen = map[yamlKey]uint32{}
	}
	clear(l.seen)
	return l.seen
}

// writtenTwice counts the problems the library lists for mapping n itself.
func (l *yamlLearnt) writtenTwice(n *yaml.Node) yamlTwice {
	var twice yamlTwice
	keys := n.Content
	if len(keys) <= 2*yamlKeysCompared {
		for i := 0; i < len(keys); i += 2 {
			kind, value := keys[i].Kind, keys[i].Value
			for j := i + 2; j < len(keys); j += 2 {
				if keys[j].Kind == kind && keys[j].Value == value {
					twice.problems++
					twice.text += yamlProblemText + uint64(len(value))
				}
			}
		}
		pairs := len(keys) / 2
		l.compared += pairs * (pairs - 1) / 2
		return twice
	}
	seen := l.keys(len(keys) / 2)
	for i := 0; i < len(keys); i += 2 {
		key := yamlKey{keys[i].Kind, keys[i].Value}
		// A key written before as many times is a problem with each of them.
		before := seen[key]
		seen[key] = before + 1
		twice.problems = yamlPlus(twice.problems, uint64(before))
		twice.text = yamlPlus(twice.text, yamlTimes(uint64(before), yamlProblemText+uint64(len(key.value))))
	}
	return twice
}

// learn scans n and everything under it. counted is whether the library,
// reading the document in its order, reads n at all. A scalar and an alias
// have nothing under them and are only looked at as keys.
//
// A sequence and a mapping are each a level of nesting; the document that
// holds them is none. The level is tracked here, where every node is
// visited once anyway, so a document without an alias needs no second pass
// for its depth.
func (l *yamlLearnt) learn(n *yaml.Node, counted bool) {
	if n.Kind != yaml.MappingNode {
		outside := l.inside
		if n.Kind == yaml.SequenceNode {
			l.inside++
			l.nested = max(l.nested, l.inside)
		}
		for _, child := range n.Content {
			switch child.Kind {
			case yaml.ScalarNode:
			case yaml.AliasNode:
				l.aliases = true
			default:
				l.learn(child, counted)
			}
		}
		l.inside = outside
		return
	}
	l.inside++
	l.nested = max(l.nested, l.inside)
	if len(n.Content)/2 > l.large {
		l.hasLarge = true
	}
	if twice := l.writtenTwice(n); twice.problems > 0 {
		if l.twice == nil {
			l.twice = map[*yaml.Node]yamlTwice{}
		}
		l.twice[n] = twice
		if counted {
			l.problems = yamlPlus(l.problems, twice.problems)
		}
		counted = false
	}
	for i, child := range n.Content {
		switch child.Kind {
		case yaml.ScalarNode:
		case yaml.AliasNode:
			l.aliases = true
			if i%2 == 0 && child.Alias != nil && child.Alias.Kind != yaml.ScalarNode {
				l.notScalarKey(child)
			}
		default:
			if i%2 == 0 {
				l.notScalarKey(child)
			}
			l.learn(child, counted && (i%2 == 0 || !l.isWrittenTwice(n.Content[i-1])))
		}
	}
	l.inside--
}

// isWrittenTwice reports whether n is a mapping with a key written twice.
func (l *yamlLearnt) isWrittenTwice(n *yaml.Node) bool {
	if n.Kind != yaml.MappingNode {
		return false
	}
	_, twice := l.twice[n]
	return twice
}

// listed is how much text the problems come to that the library lists when
// it decodes root. That is the problems of every mapping under root, plus
// those of a mapping an alias stands for once more at each alias. It is
// never less than what the library makes, which reads no further than the
// first anchor that holds itself.
//
// A node is added up with what it holds and with what its aliases stand
// for. That goes as deep as the aliases follow one another, not as deep as
// the nodes nest. A mapping with a duplicate key is read no further, so
// each anchor written in it may first be met through an alias in the anchor
// written after it. So the nodes being added up are kept in a list, and no
// call waits on another. A call for each node would make a stack as deep as
// there are anchors.
func (l *yamlLearnt) listed(root *yaml.Node) uint64 {
	// The document is added up as the one node a list of itself holds.
	whole := yaml.Node{Content: []*yaml.Node{root}}
	var few [16]yamlListing
	open := append(few[:0], yamlListing{of: &whole})
	for {
		at := &open[len(open)-1]
		if at.next == len(at.of.Content) {
			// Added up: counted for what holds it, or for the alias that
			// stands for it there.
			text := at.text
			if at.of.Anchor != "" {
				l.lists[at.of] = text
			}
			open = open[:len(open)-1]
			if len(open) == 0 {
				return text
			}
			open[len(open)-1].text = yamlPlus(open[len(open)-1].text, text)
			continue
		}
		n := at.of.Content[at.next]
		at.next++
		for n.Kind == yaml.AliasNode && n.Alias != nil {
			n = n.Alias
		}
		switch n.Kind {
		case yaml.ScalarNode, yaml.AliasNode:
			continue
		case yaml.MappingNode:
			if twice, ok := l.twice[n]; ok {
				at.text = yamlPlus(at.text, twice.text)
				continue
			}
		}
		if n.Anchor != "" {
			// Counted once, however many aliases stand for it; and an alias under
			// it that stands for it adds nothing.
			if text, known := l.lists[n]; known {
				at.text = yamlPlus(at.text, text)
				continue
			}
			if l.lists == nil {
				l.lists = map[*yaml.Node]uint64{}
			}
			l.lists[n] = 0
		}
		open = append(open, yamlListing{of: n})
	}
}

// yamlListing is a node being added up by listed: how many of the nodes it
// holds are added, and what they come to.
type yamlListing struct {
	of   *yaml.Node
	next int
	text uint64
}

// yamlDepthFrame is a node whose depth deepest is finding: how many of the
// nodes it holds have been looked at, and the deepest of those.
type yamlDepthFrame struct {
	of    *yaml.Node
	next  int
	child uint64
}

// yamlDepthChildren is how many nodes n holds for deepest: those of a
// sequence or a mapping, and the one an alias stands for.
func yamlDepthChildren(n *yaml.Node) int {
	if n.Kind == yaml.AliasNode {
		if n.Alias == nil {
			return 0
		}
		return 1
	}
	return len(n.Content)
}

// yamlDepthChild is the ith node n holds, for deepest.
func yamlDepthChild(n *yaml.Node, i int) *yaml.Node {
	if n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n.Content[i]
}

// deepest is how deep the document under root is nested, counting what its
// aliases stand for. A scalar is no level. A sequence or a mapping is 1 more
// than the deepest node it holds. An alias is what it stands for. This is
// the count the JSON decoder keeps of its arrays and objects, so a document
// is refused over MaxDepth in either format. The decoded value nests that
// deep and no deeper. It nests less deep only where it is not nested as the
// document is written. The value of a merge key is a node its mapping holds
// and counts as written, one level in, though its keys become the mapping's
// own. The same goes for a key that is a sequence or a mapping, with which
// no document decodes.
//
// This counting also lets the one number bound the decoding's stack. The
// library calls itself for each sequence and mapping in another, for what
// an alias stands for and for a merge (decode.go: unmarshal, sequence,
// mapping, alias, merge). It bounds none of them. 100,000 anchors that each
// hold an alias of the previous one (`a0: &a0 [x]`, `a1: &a1 [*a0]`, ...)
// are a 64 MB stack. 320,000 of them, which fit in a 10 MiB body, are a
// 256 MB one. Past about 100 MiB of body the stack would pass Go's own 1 GB
// limit, which is fatal and caught by no recover. A level here is a
// sequence or a mapping, with at most one alias and one merge on the way to
// it. That is the most the library calls itself for one level. So a document
// within MaxDepth decodes in under 10 MB of stack, which Go, growing a stack
// by doubling it, holds in one of 16 MB. Measured: 10,000 plainly nested
// sequences or mappings decode in a stack grown to 4 or 8 MB. 10,000 that
// each hold an alias of the previous one decode in 8 MB. 10,000 mappings
// each merged into the next through an alias decode in 16 MB; that is the
// most a level costs, about 950 bytes. yamlWalk, which calls itself as the
// library does, takes less per level.
//
// It is added up without a call for each node, in a stack no deeper than the
// document is nested. As in listed, the nodes being added up are kept in a
// list. An alias chain then costs a long list on the heap, not a deep
// goroutine stack, which no recover catches when it is too deep. The depth
// of a node with an anchor is memoised, so an alias of it is not followed
// again and the whole is linear in the document. A node met again while its
// depth is still being found is part of a cycle (an anchor that holds
// itself). It counts as 0 there, so the adding up terminates and the
// library is left to refuse the document (yamlHoldsItself).
func (l *yamlLearnt) deepest(root *yaml.Node) uint64 {
	// The document is the one node a list of itself holds.
	whole := yaml.Node{Content: []*yaml.Node{root}}
	var few [16]yamlDepthFrame
	open := append(few[:0], yamlDepthFrame{of: &whole})
	for {
		at := &open[len(open)-1]
		if at.next == yamlDepthChildren(at.of) {
			depth := at.child
			node := at.of
			if node.Kind == yaml.SequenceNode || node.Kind == yaml.MappingNode {
				depth++
			}
			if node.Anchor != "" {
				l.depths[node] = depth
			}
			open = open[:len(open)-1]
			if len(open) == 0 {
				return depth
			}
			if depth > open[len(open)-1].child {
				open[len(open)-1].child = depth
			}
			continue
		}
		n := yamlDepthChild(at.of, at.next)
		at.next++
		if n == nil {
			continue
		}
		if n.Anchor != "" {
			// Counted once, however many aliases stand for it; a node met while
			// its depth is still open is in a cycle and counts as 0.
			if depth, known := l.depths[n]; known {
				if depth > at.child {
					at.child = depth
				}
				continue
			}
			if l.depths == nil {
				l.depths = map[*yaml.Node]uint64{}
			}
			l.depths[n] = 0
		}
		open = append(open, yamlDepthFrame{of: n})
	}
}

// tooDeep reports whether the scanned document under root is nested deeper
// than a response may be, MaxDepth. As written, it nests as deep as learn
// found. Only a document with an alias, which may stand for something nested
// deeper than where it is written, is walked again for this.
func (l *yamlLearnt) tooDeep(root *yaml.Node) bool {
	return l.nested > MaxDepth || l.aliases && l.deepest(root) > MaxDepth
}

// The ways a document is decoded.
const (
	yamlByLibrary = iota
	yamlByParts
	yamlRefused
)

// way is how the document under root, looked through, is to be decoded.
func (l *yamlLearnt) way(root *yaml.Node) int {
	switch {
	case l.twice == nil && !l.hasLarge:
		return yamlByLibrary
	case l.twice == nil:
		return yamlByParts
	case !l.hasLarge && l.listed(root) <= yamlProblemTextDecoded:
		return yamlByLibrary
	}
	return yamlRefused
}

// yamlReading decodes a parsed document. large is yamlLargeMapping, and
// less in tests, which are told of each node handed to the library.
type yamlReading struct {
	large int
	hands func(n *yaml.Node)
	// list makes the body a list of its documents
	// (decoder.yaml.documents).
	list bool
}

// value is the document under root as the YAML library decodes it into
// plain values, or the error it refuses it with.
func (r yamlReading) value(root *yaml.Node) (v any, err error) {
	learnt := yamlLearnt{large: r.large}
	learnt.learn(root, true)
	// A document nested deeper than a response may be is refused before
	// anything decodes it, on every way, the library's own included: that is
	// where the deepest stack is (deepest).
	if learnt.tooDeep(root) {
		return nil, yamlTooDeep()
	}
	if learnt.notScalar != nil {
		// The library panics on a key that is no scalar in a mapping merged
		// into another (yamlNotScalarKey); a panic of the exporter's own is
		// the error decodeYAML makes of it.
		defer func() {
			if failed := recover(); failed != nil {
				if at := yamlPanicPlace(); at.library {
					v, err = nil, yamlNotScalarKey(learnt.notScalar)
				} else {
					v, err = nil, yamlPanicked(failed, at)
				}
			}
		}()
	}
	switch learnt.way(root) {
	case yamlByParts:
		walk := yamlWalk{large: r.large, hands: r.hands, aliases: learnt.aliases, known: map[*yaml.Node]yamlKnown{}, expanding: map[*yaml.Node]bool{}}
		walk.null = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}
		walk.learn(root)
		v, err := walk.value(root)
		if err == nil && len(walk.problems) > 0 {
			err = &yaml.TypeError{Errors: walk.problems}
		}
		if err != nil {
			return nil, learnt.failure(err)
		}
		return v, nil
	case yamlRefused:
		if err := learnt.refusal(root); !learnt.ofNotScalarKey(err) {
			return nil, err
		}
		return nil, yamlNotScalarKey(learnt.notScalar)
	}
	// Decoded into a variable of its own, which escapes, so that the result
	// does not, on the other ways.
	var decoded any
	if err := root.Decode(&decoded); err != nil {
		return nil, learnt.failure(err)
	}
	return decoded, nil
}
