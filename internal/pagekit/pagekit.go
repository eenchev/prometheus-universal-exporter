// Package pagekit holds what the HTML pages of the exporter and of the
// target allocator share, so the two look and behave alike: the stylesheet
// and its light and dark colours, the theme picker and the script that
// applies the chosen theme before a page is first drawn, the project's logo
// as the browser-tab icon, the pages' Content-Security-Policy, the controls
// of a page that refreshes itself, and how a page writes a duration. Each
// page's bar and content stay its own program's.
package pagekit

import (
	"embed"
	"encoding/base64"
)

// pageFiles are the stylesheets and scripts the pages share, each a file of
// its own under pages/ so that an editor reads it as CSS, JavaScript or
// HTML. A file that names a Go constant places it as @@pagekit.name@@
// (Fill).
//
//go:embed pages
var pageFiles embed.FS

// pageFile is the file name of pages/, which the binary was built with.
func pageFile(name string) string {
	text, err := pageFiles.ReadFile("pages/" + name)
	if err != nil {
		panic("pagekit: " + err.Error())
	}
	return string(text)
}

// Style is the pages' shared stylesheet: the design tokens, the app shell
// (ChromeStyle) and the shared components (cards, KPI tiles, dense tables,
// buttons, form controls, the segmented control, pills and banners), the
// same design system as OTLP SwissKnife's. A page's own style uses only the
// tokens. The colours follow the theme chosen in the bar (ThemeHead), or
// with Auto, the default, the browser's light or dark preference, and the
// layout works at phone width.
var Style = Fill(pageFile("style.css"), map[string]string{"pagekit.LightColours": LightColours, "pagekit.DarkColours": DarkColours, "pagekit.Scale": Scale}) + selectStyle + ChromeStyle

// Scale is the design system's spacing on a 4/8 px scale, its one radius,
// its two text sizes, its monospace stack and its one motion.
const Scale = "--sp-1: 4px; --sp-2: 8px; --sp-3: 12px; --sp-4: 16px; --sp-5: 24px; --radius: 6px; --fs: 0.8125rem; --fs-sm: 0.75rem; --motion: 150ms ease-out; --mono: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;"

// LightColours and DarkColours are the pages' colours in each theme: four
// neutral surfaces (--bg the page, --surface-1 a card, --surface-2 a hover,
// a selected row or a sunken track, and --border, one line), three text
// levels, one accent (links, the active navigation marker, the focus ring,
// the one primary button and the main series), and four status pairs of a
// text colour and a tinted background: good, warn, bad and pending, for
// pills, dots and banners alone.
//
// --field is the border of a field that one types in or picks from (a search
// box, a select or a text area). It has a contrast of 3:1 or more against
// --bg, --surface-1 and --surface-2, as a control's boundary needs (WCAG
// 1.4.11), where --border, a card's and a table's rules, is lighter. Every
// element focused by the keyboard has the accent's outline (:focus-visible),
// in both themes.
//
// The dark colours apply when the browser prefers dark and no theme is
// chosen, and when Dark is chosen. color-scheme follows, so the browser's
// own parts of the page, its scrollbars and form controls, match.
const (
	LightColours = "--bg: #f6f6f4; --surface-1: #ffffff; --surface-2: #f0f0ee; --border: #e2e2df; --field: #858582; --text-primary: #191919; --text-secondary: #5c5c5c; --text-muted: #686868; --accent: #1a64c0; --on-accent: #ffffff; --series-1: #257de0; --grid: #ececea; --good: #0a7d24; --good-bg: #e3f4e6; --warn: #a15c00; --warn-bg: #fdf0d8; --bad: #c4302f; --bad-bg: #fbe4e3; --pending: #5a5a5a; --pending-bg: #ececea; " + lightJSONColours + " " + lightYAMLColours
	DarkColours  = "--bg: #111111; --surface-1: #191919; --surface-2: #222222; --border: #2e2e2e; --field: #707070; --text-primary: #efefef; --text-secondary: #9c9c9c; --text-muted: #8c8c8c; --accent: #338ced; --on-accent: #111111; --series-1: #338ced; --grid: #262626; --good: #3cc45a; --good-bg: #16301c; --warn: #e0a43a; --warn-bg: #33270f; --bad: #f07071; --bad-bg: #3a1a1a; --pending: #b0b0b0; --pending-bg: #2a2a2a; " + darkJSONColours + " " + darkYAMLColours
)

// lightJSONColours and darkJSONColours are the colours of the Collectors page's
// JSON viewer (jsonView): keys, strings, numbers, booleans, null and
// punctuation. Each has a contrast of 5.5:1 or more on the pages'
// background, panels and code in its theme, and they differ in hue enough
// to tell a key from a string, and a number from a string of digits.
const (
	lightJSONColours = "--json-key: #1e40af; --json-string: #166534; --json-number: #9a3412; --json-boolean: #7e22ce; --json-null: #be123c; --json-punct: #5f6368;"
	darkJSONColours  = "--json-key: #93c5fd; --json-string: #86efac; --json-number: #fdba74; --json-boolean: #d8b4fe; --json-null: #fda4af; --json-punct: #9aa0a6;"
)

// lightYAMLColours and darkYAMLColours are the colours of the Collectors page's
// collector editor (yamlLines) that the JSON viewer does not have: comments,
// a list's dashes, a block scalar's indicator and its text, anchors and
// aliases, tags, the exporter's {{param_…}} placeholders and ${NAME}
// references (each of the last two on a tint of its own), and a value that
// the page withholds, muted on grey. Keys, strings, numbers, booleans, null
// and punctuation take the JSON viewer's colours, so a key is one colour
// wherever the page shows it. Each has a contrast of 4.5:1 or more on the
// editor's backgrounds in its theme (the playground's and a configured
// collector's), on its tint, and on the band of a line that an error names.
// The selection is a tint that the text shows through.
const (
	lightYAMLColours = "--yaml-comment: #56657a; --yaml-dash: #92400e; --yaml-indicator: #a21caf; --yaml-block: #115e59; --yaml-anchor: #155e75; --yaml-tag: #854d0e; --yaml-param: #4338ca; --yaml-param-bg: #eef2ff; --yaml-env: #9d174d; --yaml-env-bg: #fdf2f8; --yaml-withheld: #4b5563; --yaml-withheld-bg: #e5e7eb; --editor-selection: rgba(59, 130, 246, 0.28);"
	darkYAMLColours  = "--yaml-comment: #8fa1b3; --yaml-dash: #fbbf24; --yaml-indicator: #f0abfc; --yaml-block: #5eead4; --yaml-anchor: #67e8f9; --yaml-tag: #fde047; --yaml-param: #a5b4fc; --yaml-param-bg: #272a4a; --yaml-env: #f9a8d4; --yaml-env-bg: #3a1a2c; --yaml-withheld: #b0b6bc; --yaml-withheld-bg: #34373c; --editor-selection: rgba(147, 197, 253, 0.3);"
)

// selectStyle draws the arrow of the pages' dropdowns itself: the browser's
// own arrow sits against the field's right edge, and its position differs
// between browsers. The arrow is two gradients in the muted text colour, so
// it follows the light or dark theme with no image, 14px in from the edge,
// and the text stops before it. The selector outweighs each page's own rule
// for its fields, whose background shorthand would otherwise remove the
// arrow.
var selectStyle = pageFile("select.css")

// Policy is the pages' Content-Security-Policy. Its img-src is for the
// icon (Icon), the logo in the bar (LogoImage) and the dropdowns' arrow
// (select.css), each a data: URL in the page.
const Policy = "default-src 'none'; img-src data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// The theme is chosen with the icon button in the top bar of every page,
// which goes from Auto, the default, which follows the browser's light or
// dark preference, to Light, to Dark and back to Auto; its icon shows the
// theme in force. The choice is kept in the browser's local storage, so it
// holds on every page and every visit; where the browser keeps none, as in
// some private windows, it holds until the page is left.
//
// It is the data-theme attribute of the html element (Style). ThemeHead sets
// it from what is stored before the page is first drawn, so a page never
// shows in the other theme first, and a page's refresh swaps in only its
// content, under that element, and keeps it. ThemeHead also marks the html
// element with the js class, so the shell shows the controls that need
// JavaScript (the theme button, the drawer's button). Without JavaScript
// nothing could be stored or applied, so the button stays hidden and the
// pages follow the browser.

// ThemeStorageKey is where the choice is kept: light or dark, and nothing
// for Auto. The exporter's pages and the allocator's share it, so a browser
// that opens both through one host keeps one choice.
const ThemeStorageKey = "theme"

// SidebarFoldedKey is where a wide screen keeps the sidebar folded away
// with the ☰ button: "1" while it is. The exporter's pages and the
// allocator's share it, as they share the theme.
const SidebarFoldedKey = "sidebarFolded"

// ThemeHead is the script every page's head runs first. Besides the theme,
// it folds the sidebar away before the page is first drawn when a wide
// screen left it folded (the side-folded class, ShellScript), and marks a
// Mac with the mac class, so a shortcut's hint names ⌘ there and Ctrl
// elsewhere (.on-mac and .off-mac, Style).
const ThemeHead = `<script id="theme-head">document.documentElement.classList.add("js"); try { const theme = localStorage.getItem("` + ThemeStorageKey + `"); if (theme === "light" || theme === "dark") document.documentElement.dataset.theme = theme; } catch (error) { /* Auto, then */ } try { if (localStorage.getItem("` + SidebarFoldedKey + `") === "1") document.documentElement.classList.add("side-folded"); } catch (error) { /* shown, then */ } if (/mac|iphone|ipad/i.test(navigator.userAgentData ? navigator.userAgentData.platform : navigator.platform)) document.documentElement.classList.add("mac");</script>`

// ThemeToggle is the theme's icon button in a page's top bar. Its script
// runs in a function of its own so that nothing it declares meets a page's
// own script.
var ThemeToggle = Fill(pageFile("theme-toggle.html"), map[string]string{"pagekit.ThemeStorageKey": ThemeStorageKey})

// ChromeStyle is the style of the app shell of every page: the skip link, a
// .layout of the .sidebar (the views of the page, its tools and its
// endpoints, a drawer from the ☰ button at phone width) and the .content,
// which holds the sticky header.top (the logo and the name, the .chips of
// the sections, and the .top-controls) and the main element; and the
// command palette.
var ChromeStyle = pageFile("chrome.css")

// ShellScript runs the app shell: the drawer of the sidebar at phone width
// (the ☰ button, a tap outside it, Esc or a pick closes it), the skip
// link, and the command palette, ⌘K or
// Ctrl+K, which finds every page and view the bar and the sidebar link; and
// the pages' own dropdown (select.js), which shows each select as a button
// and a list in the pages' style, the select kept, hidden, as what a form
// sends and a script reads; and the pages' own tooltip (tooltip.js) in
// place of the browser's, from a title or an SVG <title>; and the button
// that extends a table of more than 15 rows (long-tables.js); and the tabs of
// a card (tabs.js). A page places it after its main element.
var ShellScript = Fill(pageFile("shell.js"), map[string]string{"pagekit.SidebarFoldedKey": SidebarFoldedKey}) + pageFile("select.js") + pageFile("tooltip.js") + pageFile("help.js") + pageFile("tabs.js") + pageFile("long-tables.js")

// PageSwitch is the script that a page's shell has right after its
// sidebar: it scrolls the sidebar as far as it was on the page left, before
// the new page is first drawn, and keeps the one-step swap of the pages
// (Style) to the pages (page-switch.js).
var PageSwitch = `<script id="page-switch">` + pageFile("page-switch.js") + "</script>"

// Prefetch has a browser that knows speculation rules ask for a page of the
// top bar or the sidebar as its link is pressed, not once it is let go, so
// the page is there sooner by the length of the click. It is no earlier, as
// when the pointer comes over the link: a page got then could be minutes old
// when it is opened, and the pages show what is in force now. The sidebar's
// endpoints are left out, as their answers can be large and are no pages, and
// so are links to other sites. The rules are inline, which Policy's
// 'unsafe-inline' allows.
const Prefetch = `<script type="speculationrules">{"prefetch": [{"source": "document", "where": {"and": [{"href_matches": "/*"}, {"selector_matches": "header.top .brand, .chips a, .sidebar a"}, {"not": {"selector_matches": "[data-group=Endpoint] a, [aria-current]"}}]}, "eagerness": "conservative"}]}</script>`

// LogoImage is the logo for the top bar, a data: URL as Icon is.
var LogoImage = `<img src="data:image/svg+xml;base64,` + base64.StdEncoding.EncodeToString(Logo) + `" alt="" width="24" height="24">`

// Logo is the project's logo, docs/logo.svg, which the go:embed pattern
// cannot reach from here. logo.svg is a copy of it, and
// TestThePagesIconIsTheProjectsLogo fails as soon as the two differ.
//
//go:embed logo.svg
var Logo []byte

// Icon is the pages' browser-tab icon: the logo as a data: URL in the page
// itself, so it needs no request, neither one that a page's authentication
// would ask a credential for, nor one that a reverse proxy's path prefix
// would have to account for. Policy's img-src allows data: for it. It is
// written into each page's template text instead of being passed as data,
// because html/template would refuse a data: URL in an href.
var Icon = `<link rel="icon" type="image/svg+xml" href="data:image/svg+xml;base64,` + base64.StdEncoding.EncodeToString(Logo) + `">`
