### What changed for you

- A target that asks for plaintext with `mqtt://`, `ws://`, `nats://`,
  `amqp://`, `mongodb://`, `kafka://` or `ftp://` is refused when its
  collector, or the static target itself, has a `tls` block. It went out in
  the clear, the password with it, and the block was ignored. Use the scheme
  with TLS or leave the scheme out; for plaintext, take the `tls` block out.
- The error for a duplicate series says more after the metric's name: its
  labels, or `without labels`. Change an alert that matches the whole text.

### New

- The Status pages of the exporter and of the Target Allocator warn when two
  or more exporters, or two or more allocators, send OTLP under the same
  identity, so that their series overwrite each other. They name the others
  and the setting to change. Exporters without an allocator do not know of
  each other, so they cannot warn.
- On an exporter with an allocator, the Collectors page lists the static
  targets that other exporters scrape in a small table, which updates in
  place as targets move.
- `duplicate metric series` names the labels of the series, so the rule or
  the row that made it twice can be found. The answer to a probe has the
  labels' names, and the exporter's log their values too.

### Fixed

- `jq` and `yq` expressions that compare long lists, as `.a - .b`, `contains`
  and `index` do, stop when the probe's time is spent. They ran on for
  minutes and held a core.
- `reduce` in `jq` and `yq` no longer copies its whole result at every step
  when it adds to an object or a list, as `. + {($x): 1}` and `.[$x] += 1`
  do, nor does `INDEX`. An object of 5,000 keys took more than a second; one
  of 100,000 now takes about a tenth of one.
- `css` selectors with `:nth-child`, `:nth-last-child` and their `of-type`
  forms no longer count all rows for each row. A table of 40,000 rows did not
  finish in 30 seconds and now takes milliseconds.
- Stored results of static targets share their label sets. A target with
  node_exporter's kind of metrics takes about half the memory.
- With `--config.expand-env`, an environment variable with a control
  character in a block value (`|` or `>`) made the whole file unreadable. The
  error now names the variable, never its value, and says to quote it.
- The two tables of "Probe targets routed" on an allocator member's page line
  up, and read as blocks on a phone.
