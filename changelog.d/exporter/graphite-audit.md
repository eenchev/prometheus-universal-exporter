### Fixed

- `graphite`: with `follow_redirects`, a `301` or `302`, such as one from
  `http` to `https`, lost the expressions of a collector whose expressions are
  too long for a URL, and the probe failed. The form is now posted again, to
  the hosts a `307` is followed to.
- `graphite`: an expression with an escaped character in a path, such as
  `disk.o\'neil.used`, was refused at startup.
- `graphite` decoder: a tagged series with a quote or a bracket in its name,
  such as `mem.o'neil;env=prod`, had its tags left in `path` and `segments`.
- `graphite` decoder: with a Graphite that gives no tags, such as graphite-web
  before 1.1, one series that `alias()` named with a `;`, such as
  `CPU; load`, failed the whole scrape. With one that gives empty tags, the
  tags in a series' name were lost.
- `graphite` decoder: a tag called `name` on a carbon line replaced the
  series' name.
- `graphite` decoder: `value: avg` was infinite when the points' sum was too
  large for a float, and `max_age` left out a point whose time was too far off
  for the clock, though it was in the future.
- `graphite`: a static target's blank `from` or `until` was sent as it is
  instead of using the collector's.
