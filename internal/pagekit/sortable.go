package pagekit

// SortableScript defines sortable(content, tableID, filterID, noun). It makes
// the table tableID inside the element content sortable, filters its rows by
// the search box filterID, and returns the function that arranges the table
// again, for the page to call after it swaps new content in. It is text for a
// page's own script, inside the function that the script runs in, so it adds
// nothing to the page's global names.
//
// The table sorts by the column whose heading is clicked, and the other way
// at a second click. Numbers (a heading with data-sort="num") sort by each
// cell's data-value, and text sorts as it reads, with the numbers in it by
// their value (job2 before job10) and case ignored. A tie, and the order
// before any click, follow the rows' data-order.
//
// The rows are filtered as the box is typed in, matching, in any case, the
// text that each row carries in data-match, and the element with
// data-rows-of="<tableID>" says how many of the noun (plural) match.
//
// The headings are made into buttons here, and the table is marked sortable,
// with aria-sort on each heading. Without JavaScript they stay plain
// headings, since nothing would sort the table, and the filter's form stays
// hidden. The table is in the content, which a refresh replaces, so the
// chosen order and the typed text are kept here and put back on the new
// table, with the box keeping focus and its caret where it was.
var SortableScript = SortOrderScript + pageFile("sortable.js")

// SortOrderScript defines what every sortable table of the pages sorts and
// marks by: SortableScript's tables, whose rows are in the page, and the
// Collectors page's series tables, whose rows are drawn from an answer's data
// (only the first of them). It defines textOrder(x, y), which orders text as
// it reads, with the numbers in it by their value (job2 before job10) and
// case ignored, and markSorted(heads, sorted, down), which sets aria-sort on
// each heading of heads: ascending or descending on sorted, the heading
// sorted by (null for none), and none on the others, as SortableStyle marks
// them. It is text for a page's own script, as SortableScript is.
var SortOrderScript = pageFile("sort-order.js")

// SortableStyle styles a table that SortableScript made sortable, and its
// filter form, form.filter.table. Each heading is a quiet button in OTEL
// SwissKnife's look, whose mark is the select's chevron: a pair, up and down,
// for a column not sorted by, and one in the accent colour, up or down, for
// the one sorted by. The marks are SVG masks, not the characters ↕ ↑ ↓, which
// some phones draw as emoji, and all take the same room, so sorting moves no
// column. A number column (th.num) has the mark before its name, so the name
// ends where the column's numbers end.
var SortableStyle = pageFile("sortable.css")
