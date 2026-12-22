package expr

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/cascadia"
	"golang.org/x/net/html"
)

func parseHTML(t *testing.T, page string) (*html.Node, []*html.Node) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	var nodes []*html.Node
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		nodes = append(nodes, n)
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return doc, nodes
}

// A selector with an nth pseudo-class matches what cascadia matches with
// it, for every element of pages with few siblings and with many, among
// texts and comments and of several names.
func TestAnNthSelectorMatchesWhatCascadiaMatches(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	var page strings.Builder
	for _, siblings := range []int{3, fewSiblings - 1, fewSiblings, fewSiblings + 1, fewSiblings + 2, 150} {
		page.WriteString("<section>")
		for i := range siblings {
			switch random.IntN(6) {
			case 0:
				page.WriteString("text<!-- c -->")
			case 1:
				fmt.Fprintf(&page, `<p class="a">%d</p>`, i)
			case 2:
				fmt.Fprintf(&page, `<ul data-x=":nth-child(2n)"><li>1<li class="a">2<li>3<li>4</ul>`)
			default:
				fmt.Fprintf(&page, `<div class="%s"><b>%d</b><i>x</i><b>y</b></div>`, []string{"a", "b", "a b"}[random.IntN(3)], i)
			}
		}
		page.WriteString("</section>")
	}
	_, nodes := parseHTML(t, page.String())
	formulas := []string{"2n+1", "3n", "3n + 1", "-n+3", "n", "+n", "-2n+9", "odd", "EVEN", "5", "+2", "-1", "0", "0n+2", "n+40", "-n + 40", "7n-3", " 2N+1 "}
	shapes := []string{
		":%s(%s)", "div:%s(%s)", "div.a:%s(%s) > b", ".a :%s(%s)", "section > :%s(%s) b:last-child", "p:%s(%s) + div", "p:%s(%s) ~ ul li",
		"li:not(:%s(%s))", "div:not(.a, :%s(%s)):not(.b)", "p, div:%s(%s), li.a", `[data-x=":nth-child(2n)"]:%s(%s)`, `div:contains("),(>"):%s(%s)`, "*:%s(%s):first-of-type", " div:%s(%s)  ",
		"div:has(b:%s(%s))", "section:nth-child(2n+1)>div:%s(%s)", `div:matches(\d):%s(%s)`, "div/* c */:%s(%s)",
	}
	matched, apart := 0, 0
	for _, name := range []string{"nth-child", "nth-last-child", "nth-of-type", "nth-last-of-type", "NTH-last-Child"} {
		for _, formula := range formulas {
			for _, shape := range shapes {
				selector := fmt.Sprintf(shape, name, formula)
				want, err := cascadia.Compile(selector)
				got, gotErr := CompileCSS(selector)
				if (err == nil) != (gotErr == nil) {
					t.Fatalf("%s: %v, cascadia says %v", selector, gotErr, err)
				}
				if err != nil {
					continue
				}
				if got.group != nil {
					apart++
				}
				query := got.Query()
				for _, n := range nodes {
					if n.Type != html.ElementNode {
						continue
					}
					if query.Match(n) != want(n) {
						t.Fatalf("%s matches <%s %v>: %v, cascadia says %v", selector, n.Data, n.Attr, !want(n), want(n))
					}
					if want(n) {
						matched++
					}
				}
			}
		}
	}
	// The last three shapes hold what is left to cascadia whole.
	if all := 5 * len(formulas) * len(shapes); apart < all*3/4 || matched < 100_000 {
		t.Errorf("%d of %d selectors were taken apart, %d matches", apart, all, matched)
	}
}

// An nth pseudo-class over a long table counts its rows once: it counted
// them for every row, and forty thousand took more than half a minute.
func TestAnNthSelectorOverALongTableIsNotQuadratic(t *testing.T) {
	const rows = 40_000
	doc, _ := parseHTML(t, "<table>"+strings.Repeat("<tr><td>1</td></tr>", rows)+"</table>")
	for selector, want := range map[string]int{
		"tr:nth-last-child(3n+1)": 13_334, "tr:nth-child(2n)": rows / 2, "tr:nth-of-type(20000) td": 1, "tr:nth-last-of-type(odd) > td": rows / 2, "tr:not(:nth-last-child(2n))": rows / 2,
	} {
		compiled, err := CompileCSS(selector)
		if err != nil {
			t.Fatal(err)
		}
		began, query, got := time.Now(), compiled.Query(), 0
		var walk func(n *html.Node)
		walk = func(n *html.Node) {
			if time.Since(began) > 10*time.Second {
				return
			}
			if query.Match(n) {
				got++
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(doc)
		if got != want {
			t.Errorf("%s matched %d after %s, want %d within 10s", selector, got, time.Since(began), want)
		}
	}
}
