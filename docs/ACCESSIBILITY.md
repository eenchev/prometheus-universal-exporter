# Accessibility and keyboard

This page tells how the web pages of the exporter and the target allocator
work with the keyboard, screen readers and both color themes. The pages are
the landing page (`/`), the
[Collectors page](AUTHENTICATION.md#probing-from-the-browser)
(`/collectors`) with its
[debug tools](DEBUGGING.md#debugging-on-the-collectors-page), the
[status page](ENDPOINTS.md#status-page) and the target allocator's [status page](ALLOCATOR.md#status-page).

You can use all of the pages with the keyboard only. Prometheus, curl and the
other clients do not use the pages; nothing on this page changes a scrape.

## Keys

The modifier key is **⌘** on a Mac. On Linux and Windows, it is **Ctrl**.

| Key | Where | What it does |
| --- | --- | --- |
| Tab, Shift+Tab | all pages | Moves the focus to the next or the previous control. The first stop is **Skip to the content**. |
| ⌘K or Ctrl+K | all pages | Opens the command palette: type to filter the pages, the views and the endpoints, ↑ and ↓ to choose, Enter to open, Esc to close. |
| Esc | all pages, phone width | Closes the side menu and gives the focus back to the menu button. |
| ↓, ↑, Home, End, Enter or Space | a dropdown | Opens its list. In the list ↓ ↑ Home End move, Enter, Space or Tab choose, Esc closes. A typed letter goes to the next option that starts with it. |
| ↓, ↑, Home, End | Collectors page, list of the collectors | Moves along the collectors shown. ↓ goes from the filter to the first, ↑ from the first back to the filter. Tab goes through them too, and **Skip the list** goes past them. |
| Enter or Space | sortable table heading | Sorts the table by the column. A second press sorts it the other way. |
| ⌘+Enter or Ctrl+Enter | Collectors page, from anywhere on the page | Probes, as **Probe** does, or in the playground runs, as **Run** does. |
| Tab, Shift+Tab | Collectors page, collector editor | Indents or outdents the line or the selected lines by two spaces. |
| Esc, then Tab | Collectors page, collector editor | Leaves the editor. The keyboard is never caught in it. |
| ←, →, Home, End | Collectors page, result tabs (**Table**, **Text**, **OTLP**) | Moves to and shows the previous, the next (around the ends), the first or the last view. Tab goes on into the view shown. |
| ←, → | landing page, configuration tabs | Moves to and shows the other view. |
| ↑, ↓, Home, End | Collectors page, fold buttons beside the editor | Moves to the previous, the next, the first or the last fold button. |
| ↑, ↓, Home, End, Enter or Space | Collectors page, **Pick values** tree, table, elements or lines | Moves along the values in view. Enter or Space picks one, or leaves out one already picked. Its form is the next Tab stop after them; with several picked, the list of their metrics comes before the form. |
| Enter | Collectors page, folded YAML | Opens the YAML for editing at the top line in view. |
| ⌘A or Ctrl+A | Collectors page, YAML in view | Selects the YAML, as in a text area. |
| Enter | Collectors page, value of the last request parameter | Adds a parameter row. |
| ⌘ or Ctrl and the mouse wheel, or a pinch | allocator status page, diagram | Zooms the diagram. The **−**, **+** and **Reset** buttons do the same. |

## Focus

- A text or a table that scrolls is a Tab stop when nothing in it is, named
  by the heading above it.
- Choosing a collector on the Collectors page moves the focus to its name,
  and going back to the list moves it to the collector left.
- A 2 px ring in the accent color shows the control that has the focus
  (`:focus-visible`), in both themes.
- When a request parameter row is removed on the Collectors page, the focus goes
  to the row that took its place, the row before it, or the button that adds
  a row. It is not lost to the top of the page.
- Typing in a table's filter box does not lose the focus or the caret when
  the page refreshes its content.
- Nothing on the Collectors page runs before **Probe**, **Debug** or **Run** is pressed, also when the
  page opens from a link with a collector and a target in its address.

## Layout

- With the system's *reduce motion* setting on, the Collectors page changes
  between its list and a collector at once, and the side menu folds at once.
- Each page has a top bar, over the whole width, with the name, the page chips (the current one
  marked with `aria-current="page"`), the documentation link and the theme
  button, and a side menu with the endpoints.
- Below 900 px wide the side menu is a drawer that the **☰** button opens
  below the top bar (`aria-expanded`, `aria-controls`). The button again,
  choosing a link, a tap outside it or pressing Esc closes it. Without JavaScript the side menu shows above the content.
- A dropdown is a button (`role="combobox"`, `aria-expanded`,
  `aria-activedescendant`) that opens a list of its options
  (`role="listbox"`), the chosen one marked `aria-selected` and with a ✓.
  The page's `<select>` stays behind it, hidden, and is what a form sends;
  without JavaScript the `<select>` shows instead.
- A tooltip shows above what the mouse rests on, or what the keyboard
  focuses, and is tied to it with `aria-describedby`. Esc hides it.
  On a touch screen a tap shows that of a histogram's bar on the OTLP tab.
  Without JavaScript the browser's own tooltip shows.
- On a touch screen (`pointer: coarse`) the buttons, fields, chips and menu
  links are at least 40 px high, and check boxes and radio buttons 20 px.

## Names and structure

- Each page has `lang="en"`, one `h1` heading, a `main` landmark that the
  skip link focuses, and a browser tab title such as
  "Collectors · Prometheus Universal Exporter". The top bar, the page chips
  and the side menu are navigation landmarks with their own names.
- Each input, select and text area has a label or an `aria-label`. A request
  parameter with a bad name is marked `aria-invalid`.
- A sortable table's headings are buttons with `aria-sort`. Without
  JavaScript they stay plain headings, and the filter box is hidden.
- A table of more than 15 rows has a button under it that shows 15 more.
  When it has shown the last of them it goes away, and the focus moves to the
  first of the rows it showed. Without JavaScript every row shows.
- The count of the rows that match a filter, the refresh state of the status
  pages, the zoom level of the allocator's diagram and the Collectors page's
  result are live regions (`aria-live="polite"`). A screen reader reads them
  when they change.
- The Collectors page's result views (**Table**, **Text**, **OTLP**) are tabs
  (`role="tab"`, `aria-selected`) that follow the WAI-ARIA tabs pattern:
  only the tab shown is in the Tab order, and the arrow keys move between
  the tabs. The copy buttons are toggle buttons
  (`aria-pressed`), and the response modes are a radio group.
- A cut long value in a table (an error, a target, labels) is a disclosure
  whose name is its visible start and, for screen readers only, "show the
  whole error" or the like.
- A box that scrolls sideways, such as a wide table at phone width, becomes
  a Tab stop named by its card's heading when nothing in it can take the
  focus, so the arrow keys can scroll it.
- The status page's strip of recent results is hidden from screen readers
  (`aria-hidden`), and a text for screen readers (`sr-only`) tells the same.
- The dangerous debug mode warning is an alert (`role="alert"`).
- The `/collectors` form also probes with JavaScript off, without a target
  credential.

## Color and contrast

The theme button in each page's top bar goes from **Auto** (the default,
which follows the browser's light or dark preference) to **Light**, then
**Dark**, then back. Its name and its tooltip say the theme in force and the
next one. The choice is kept in the browser. `color-scheme` follows the
theme, so the browser's own scrollbars and form controls match it. The
layout works at phone width.

A link in running text (a paragraph, a list item or a table cell) is
underlined, so it is not told from the text around it by color alone.

Status is never told by color alone: a pill or a banner has its word
(**ok**, **failing**, **down**), and a dot sits beside a count that says
the same.

Tests read the pages' colors and check them in both themes:

- `internal/pagekit/contrast_test.go`: the primary, secondary and muted
  text, links and the status colors on every surface at 4.5:1 or more; each
  status color on its pill background and the text of a primary button at
  4.5:1 or more; the accent and the border of a field at 3:1 or more
  (WCAG 1.4.11); the focus ring on every element that the keyboard focuses.
  It also checks that the two dark rules are the same, and that the shared
  style uses only the color tokens.
- `internal/exporter/chaindiagramcolours_http_test.go`,
  `internal/allocator/barcolours_test.go` and
  `internal/allocator/topology_test.go`: the workflow diagram, the bars and
  the topology diagram in both themes.

The Collectors page's JSON viewer colors are 5.5:1 or more, and its YAML editor
colors 4.5:1 or more, on their backgrounds.

## axe-core audit

Last run on 2026-12-21, with axe-core 4.14.1 in Chrome, on exporter commit
`65f3712` with the fixes below. Rules: WCAG 2.0, 2.1 and 2.2 at levels A and
AA, and axe's best practices.

Pages: the exporter's landing page, `/collectors`, the static targets'
status page, the debug page (`web.ui.debug: edit`, since then part of
`/collectors`) before and after a run with
the OTLP view on, and the Target Allocator's status page. Each at 1440 px
and 390 px wide, in the light and the dark theme: 24 runs.

**Result: no violations, and nothing left open.** The first run found
three, all fixed:

| Rule | Where | Fix |
| --- | --- | --- |
| `link-in-text-block` (serious) | links in paragraphs and table cells, dark theme: the accent is under 3:1 against the text | Links in running text are underlined. |
| `label-content-name-mismatch` (serious) | the static targets' status page at 390 px: a cut long value's `aria-label` replaced its visible text | The name is the visible start, and "(show the whole …)" for screen readers only. |
| `scrollable-region-focusable` (serious) | the allocator's status page at 390 px: a wide table with nothing focusable in it | A box that scrolls is a Tab stop when nothing in it is. |

The Collectors page was checked again on 2026-12-21, after it took in the
debug page: its list, a collector, an answer and the playground, at each
`web.ui.debug` level and in dangerous mode, in both themes and widths, 60
runs. The first run found one, fixed: the *Response* text scrolled at 390 px
without being a Tab stop (`scrollable-region-focusable`).

What axe could not decide, checked by hand or left for review:

- **Color contrast** of text on the top bar's gradient and on the menu
  button's icon: axe cannot read a gradient. `internal/pagekit/contrast_test.go`
  checks the token pairs these use.
- **Name and visible text** of the menu button (an icon) and the debug
  editor's fold buttons (arrows): they have no visible words, and their
  `aria-label`s name what they do.
- **Target size** of the debug editor's fold buttons was 14 × 20 px, below
  the 24 px of WCAG 2.5.8. Fixed: the editor's lines are 24 px and each fold
  button is 24 × 24 px, with the gutter widened to hold it beside the
  numbers.
- **`aria-labelledby`** of the allocator's spread panel named a tab that
  the page leaves out when it has static targets alone. Fixed: a panel is a
  `tabpanel` only when both tabs are there.

## Check the pages

1. Run an example, `make run EXAMPLE=open-meteo PORT=9115`, with
   `web: {ui: {debug: edit}}` in its configuration, which turns the debug
   tools on.
2. Run axe-core on each page, in the light and the dark theme, at a desktop
   width (1440 px) and a phone width (390 px), with the tags `wcag2a`,
   `wcag2aa`, `wcag21a`, `wcag21aa`, `wcag22aa` and `best-practice`. Record the
   result under [axe-core audit](#axe-core-audit).
3. Push Tab on each page. Make sure that each stop shows the focus ring.
4. At a phone width, open and close the side menu with the keyboard.
