package expr

import (
	"fmt"
	"regexp"
	"strings"
)

// The libraries word a mistake in an expression by their grammar. For two
// that are easily made and hard to read out of those words, what is mostly
// behind the mistake is added.

var jqUndefined = regexp.MustCompile(`^function not defined: ([A-Za-z_][A-Za-z0-9_]*)/0$`)

// jqHint is err, which jq gave of expression, with how to write a key that
// has a dash in it where that is what the expression seems to read: .a-b is
// .a less what a function b gives, which there is none of.
func jqHint(expression string, err error) error {
	m := jqUndefined.FindStringSubmatch(err.Error())
	if m == nil {
		return err
	}
	key := regexp.MustCompile(`\.([A-Za-z_][A-Za-z0-9_]*(?:-[A-Za-z0-9_]+)*-` + m[1] + `(?:-[A-Za-z0-9_]+)*)`).FindStringSubmatch(expression)
	if key == nil {
		return err
	}
	return fmt.Errorf("%w; a key with a dash in it is written in quotes, as .[%q]", err, key[1])
}

// xpathNoStep is what the XPath library says where a step, a name or a value
// is to stand and none does.
const xpathNoStep = "expression must evaluate to a node-set"

func xpathHint(err error) error {
	if !strings.HasSuffix(err.Error(), xpathNoStep) {
		return err
	}
	return fmt.Errorf("%w; a name, a * or a value is missing in it, as when it ends too soon", err)
}
