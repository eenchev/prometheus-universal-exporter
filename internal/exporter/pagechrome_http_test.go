//go:build !select_request_types || request_type_http

package exporter

import (
	"html"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
)

// The app shell of the pages (pagechrome.go): the top bar and the sidebar.

// chromeOpening is how the top bar starts.
const chromeOpening = `<header class="top">`

// Every HTML page the exporter serves carries the top bar, once: the logo
// and the name, which lead back to the landing page, the pages as its
// sections, the Overview first and the one shown marked, and the
// documentation; and before it the skip link and the sidebar. The pages are found by following every link from the
// landing page, as a visitor would, so a page added later and linked from
// any page is held to it too; each level of web.ui.debug and a static targets
// path several segments deep, which puts the status page further down, are
// crawled behind a proxy's path prefix. The status page's content section,
// which its refresh swaps in, carries no bar of its own.
func TestEveryPageCarriesTheBar(t *testing.T) {
	const base = "https://proxy.example/exporter"
	href := regexp.MustCompile(`href="([^"]*)"`)
	bar := regexp.MustCompile(`(?s)<header class="top">.*?</header>`)
	back := regexp.MustCompile(`<a class="brand" href="([^"]*)">`)
	barLink := regexp.MustCompile(`<a href="([^"]*)"( aria-current="page")?>([^<]*)</a>`)
	for _, debug := range []DebugLevel{DebugOff, DebugEdit, DebugFull} {
		for _, staticPath := range []string{"/static-targets", "/static/targets/deep"} {
			server := landingServer(t, weatherConfig())
			server.SetDebug(debug)
			server.SetStaticTargetsPath(staticPath)
			status := staticPath + "/status"
			// The endpoints page is linked under Help, not in the bar.
			// The debug tools are on the collectors page, not a page of their own.
			want := map[string]string{"/": "Overview", "/collectors": "Collectors", status: "Status", "/endpoints": ""}
			// Without OTLP export the sidebar has no OTLP group, so the
			// endpoint test's page is reached from nowhere.
			where := "web.ui.debug=" + debug.String() + ", " + status
			pages := map[string]bool{}
			seen := map[string]bool{"/": true}
			queue := []string{"/"}
			for len(queue) > 0 {
				local := queue[0]
				queue = queue[1:]
				response := getPath(server, http.MethodGet, local)
				if !strings.HasPrefix(response.Header().Get("Content-Type"), "text/html") {
					continue
				}
				body := response.Body.String()
				path, _, _ := strings.Cut(local, "?")
				pages[path] = true
				from, err := url.Parse(base + local)
				if err != nil {
					t.Fatal(err)
				}
				for _, match := range href.FindAllStringSubmatch(body, -1) {
					target, err := from.Parse(html.UnescapeString(match[1]))
					if err != nil || target.Host != "proxy.example" || !strings.HasPrefix(target.Path, "/exporter") {
						continue
					}
					next := strings.TrimPrefix(target.Path, "/exporter")
					if next == "" {
						next = "/"
					}
					if target.RawQuery != "" {
						next += "?" + target.RawQuery
					}
					if !seen[next] {
						seen[next] = true
						queue = append(queue, next)
					}
				}
				if n := strings.Count(body, chromeOpening); n != 1 {
					t.Errorf("%s: %s has the bar %d times", where, local, n)
					continue
				}
				if !strings.Contains(body, "<body>\n<a class=\"skip-link\" href=\"#main\">Skip to the content</a>\n<header class=\"top\">") ||
					!strings.Contains(body, "<div class=\"content\">\n<main id=\"main\" tabindex=\"-1\"") || !strings.Contains(body, "</header>\n<div class=\"layout\">") || !strings.Contains(body, `<aside class="sidebar" id="sidebar">`) {
					t.Errorf("%s: %s does not open with the shell: the skip link, the bar, the sidebar below it, then its main element", where, local)
				}
				// The bar: every page, each reached from here, the one shown marked.
				var current []string
				reached := map[string]bool{}
				for _, link := range barLink.FindAllStringSubmatch(bar.FindString(body), -1) {
					if link[2] != "" {
						current = append(current, link[3])
					}
					target, err := from.Parse(html.UnescapeString(link[1]))
					if err != nil {
						t.Fatal(err)
					}
					if target.Host != "proxy.example" {
						continue // the documentation
					}
					if !strings.HasPrefix(target.Path+"/", base[len("https://proxy.example"):]+"/") {
						t.Errorf("%s: %s links %q, outside the prefix: %s", where, local, link[1], target)
						continue
					}
					reached[strings.TrimPrefix(target.Path, "/exporter")] = true
				}
				if want[path] == "" && len(current) != 0 || want[path] != "" && (len(current) != 1 || current[0] != want[path]) {
					t.Errorf("%s: %s marks %q as the page shown, want %q", where, local, current, want[path])
				}
				for page := range want {
					if page != path && want[page] != "" && !reached[page] {
						t.Errorf("%s: the bar of %s does not lead to %s", where, local, page)
					}
				}
				if home := back.FindStringSubmatch(body); home == nil {
					t.Errorf("%s: %s has no way back to the landing page", where, local)
				} else if target, err := from.Parse(home[1]); err != nil || target.Path != "/exporter/" {
					t.Errorf("%s: the logo of %s leads to %q, not the landing page", where, local, home[1])
				}
			}
			if got, wanted := slices.Sorted(maps.Keys(pages)), slices.Sorted(maps.Keys(want)); !slices.Equal(got, wanted) {
				t.Errorf("%s: the HTML pages reached are %q, want %q", where, got, wanted)
			}
			fragment := getPath(server, http.MethodGet, status+"?format=fragment").Body.String()
			for _, part := range []string{"<header", "<nav", "<html", "<main"} {
				if strings.Contains(fragment, part) {
					t.Errorf("%s: the status page's fragment has %s", where, part)
				}
			}
			if !strings.Contains(fragment, `<section class="card" id="targets">`) {
				t.Errorf("%s: the status page's fragment is not its content:\n%.300s", where, fragment)
			}
		}
	}
}

// Every page draws its dropdowns' chevron itself, an SVG of its own with
// room inside the border, rather than the browser's own arrow, which sits
// against the edge; the rule outweighs each page's own rule for its fields,
// which sets the background with its shorthand.
func TestEveryPagesDropdownsHaveTheirArrowInFromTheEdge(t *testing.T) {
	for _, want := range []string{
		":root select:not([multiple]) { appearance: none; -webkit-appearance: none; padding-right: 28px; background-image: url(\"data:image/svg+xml,",
		"background-repeat: no-repeat; background-position: right 10px center;",
	} {
		if !strings.Contains(pageStyle, want) {
			t.Errorf("the pages' style lacks %q", want)
		}
	}
}

// Every page sets the theme kept in the browser in its head, before anything
// is drawn, and marks the page as run with JavaScript; its top bar has the
// theme's icon button, which goes from Auto to Light to Dark and back, and
// which stays hidden without JavaScript: the pages then follow the browser.
// The status page's fragment, which its refresh swaps in under the html
// element the theme is set on, has neither.
func TestEveryPageOffersTheThemeAndSetsItBeforeItIsDrawn(t *testing.T) {
	server := landingServer(t, weatherConfig())
	server.SetDebug(DebugFull)
	status := server.staticTargetsStatusEndpoint()
	button := `<button type="button" class="icon-btn theme-btn" id="theme" data-theme-shown="auto" title="Theme: auto (as the system). Click for light." aria-label="Theme: auto (as the system). Click for light.">`
	for _, path := range []string{"/", "/collectors", "/collectors?playground=1", status} {
		page := getPath(server, http.MethodGet, path).Body.String()
		head, body, _ := strings.Cut(page, "</head>")
		script := strings.Index(head, `<script id="theme-head">document.documentElement.classList.add("js"); try { const theme = localStorage.getItem("theme"); if (theme === "light" || theme === "dark") document.documentElement.dataset.theme = theme; }`)
		if script < 0 || script > strings.Index(head, "<style>") {
			t.Errorf("%s does not set the theme in its head before its style:\n%.2000s", path, head)
		}
		bar := regexp.MustCompile(`(?s)<header class="top">.*?</header>`).FindString(body)
		if strings.Count(page, button) != 1 || !strings.Contains(bar, button) {
			t.Errorf("%s has no theme button in its bar:\n%s", path, bar)
		}
		requireContains(t, bar, `const next = {auto: "light", light: "dark", dark: "auto"};`, `localStorage.setItem("theme", theme);`, `localStorage.removeItem("theme");`, `delete root.dataset.theme;`)
	}
	requireContains(t, pageStyle, ":root:not(.js) .theme-btn, :root:not(.js) .menu-btn { display: none !important; }")
	fragment := getPath(server, http.MethodGet, status+"?format=fragment").Body.String()
	if strings.Contains(fragment, "theme") {
		t.Errorf("the status page's fragment touches the theme:\n%.300s", fragment)
	}
}

// The dark colours apply where the browser prefers dark unless Light is
// chosen, and where Dark is chosen whatever it prefers; color-scheme follows
// each, so the browser's own controls match.
func TestThePagesStyleHasBothThemesChosen(t *testing.T) {
	requireContains(t, pageStyle,
		":root { color-scheme: light; "+pagekit.LightColours+" "+pagekit.Scale+" }",
		`@media (prefers-color-scheme: dark) { :root:where(:not([data-theme="light"])) { color-scheme: dark; `+pagekit.DarkColours+` } }`,
		`:root[data-theme="dark"] { color-scheme: dark; `+pagekit.DarkColours+` }`,
	)
	if strings.Count(pageStyle, "prefers-color-scheme") != 1 {
		t.Error("a rule follows the browser's preference unguarded by the theme chosen")
	}
}

// Every page has the shell's sidebar, whose list of the page's cards and
// whose drawer at phone width its script runs, and the command palette;
// the sidebar links the exporter's endpoints, relative to the page.
func TestEveryPageHasTheSidebarAndItsScript(t *testing.T) {
	server := landingServer(t, weatherConfig())
	server.SetDebug(DebugEdit)
	status := server.staticTargetsStatusEndpoint()
	for path, up := range map[string]string{"/": "", "/collectors": "", "/collectors?playground=1": "", "/endpoints": "", status: "../"} {
		page := getPath(server, http.MethodGet, path).Body.String()
		requireContains(t, page,
			`<a href="`+up+`static-targets">Static targets</a><a href="`+up+`static-targets/status?format=json">Status as JSON</a><a href="`+up+relativeLink(server.selfMetricsEndpoint())+`">Self-metrics</a><a href="`+up+`health">Health</a><a href="`+up+`ready">Ready</a>`,
			`<button type="button" class="icon-btn menu-btn" id="menu-btn" aria-label="Pages and views" aria-controls="sidebar" aria-expanded="false">☰</button>`,
			`palette.className = "palette";`,
			// Help, on every screen: the documentation and the endpoints
			// page, which the top bar does not repeat.
			`<p class="group-title" aria-hidden="true">Help</p>
<div role="group" aria-label="Help" data-group="Help"><a href="`+up+`endpoints"`,
			// The pages' own dropdown, which keeps the select as what a form
			// sends, and their own tooltip.
			`button.setAttribute("role", "combobox");`, `select.classList.add("select-native");`,
			`select.dispatchEvent(new Event("change", { bubbles: true }));`, `:root select.select-native { display: none; }`,
			`tip.id = "page-tooltip";`, `.tooltip { position: fixed;`,
			"</main>",
		)
		if strings.Index(page, `palette.className = "palette";`) < strings.Index(page, "</main>") {
			t.Errorf("%s runs the shell's script before its main element", path)
		}
	}
}
