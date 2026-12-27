### Fixed

- A refresh of the status pages, by hand or every 30 seconds, leaves you where
  you were: the keyboard focus stays on the same tab, heading or link, a wide
  table stays scrolled sideways, and an opened chain stays open.
- On the Collectors page, a timeout below zero left a run at "Running…" for
  good; the default is used instead. Debug with no target, where the collector
  needs one, asks for it as Probe does, and a refused run no longer shows empty
  Stages and Debug report sections.
- The browser's tab and history name the collector opened on the Collectors
  page.
- A theme chosen in one tab applies to the other open tabs at once.
- Typing more than one letter in a dropdown finds the option that starts with
  them (`30` finds 30s, not 30m), and the command palette says when nothing
  matches.
- The Target Allocator's page no longer says that all discovery sources answer
  while some have not answered yet, and says "1 owned by each" instead of "1 to
  1 owned by each".
- Smaller fixes of the pages: the debug links look like links, the names in a
  row line up with its other cells, labels break less often, and a tooltip
  keeps the description a field has for screen readers.
