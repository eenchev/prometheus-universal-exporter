### What changed for you

- *Gives* in *Pick values* shows the series in the metrics format, with their
  `# HELP` and `# TYPE` lines and `{}` after the name of one without labels.

### New

- *Pick values* in the Collectors page's playground reads more than JSON:
  YAML, NDJSON, logfmt, INI and TOML as a tree, CSV and the rows of a query as
  a table, XML and HTML as their elements, and other text as its lines. Press
  a value and the page writes the jq path, the column, the XPath expression,
  the CSS selector or the regular expression that reads it. Paste an answer,
  and the page finds its format and sets the decoder and the transform
  ([Debugging on the Collectors page](docs/DEBUGGING.md#debugging-on-the-collectors-page)).
