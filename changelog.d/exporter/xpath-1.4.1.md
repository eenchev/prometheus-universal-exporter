### Fixed

- `xpath` rules and labels follow a newer XPath engine (antchfx/xpath 1.4.1):
  - `last()` counts the nodes of its own step, for each element the step
    starts at, after another condition (`//b/a[@x][last()]`, which gave the
    last one of the whole document alone) and on every axis (`@*[last()]` and
    `ancestor::*[last()]` gave nothing).
  - `string()`, `number()`, `name()` and the other functions that take one
    node of several take the first in the document: `name(ancestor::*)` is the
    outermost element's name, where it was the nearest one's.
