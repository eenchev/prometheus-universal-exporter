### Fixed

- Pick values on the Collectors page:
  - CSV with a line break in a quoted cell is known as CSV, and its columns can
    be picked. A label keeps the blanks around its text in *Gives*, as it does
    in a run.
  - In HTML read with CSS selectors, a value whose place is told by an
    attribute with a space in it, such as `title="CPU load"`, can be picked;
    pressing it did nothing.
  - A value beside a no-break space, in text, HTML or XML, gives its series. The
    rule written matched nothing.
  - A value under a `<dt>` with line breaks around its text gives its series.
  - A date that does not exist, such as `2026-02-30`, and a number past a
    64-bit float's range are taken as text, as the exporter cannot read them.
  - Of a list whose entries nothing tells apart, such as `[0.5, 0.6]`, the value
    picked is offered alone, instead of series that clash.
  - Down, Up, Home and End stay among the rows shown of a long table; past
    them, the focus was lost.
  - A collector written in braces is refused with the reason, instead of being
    made into YAML that does not load.
