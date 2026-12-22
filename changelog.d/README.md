# Changelog files

A pull request that changes what someone running the exporter or installing
the chart sees adds a file of its own here, and leaves `CHANGELOG.md` alone,
so that pull requests do not conflict:

- `exporter/<name>.md` for the exporter;
- `chart/<name>.md` for the Helm chart. A pull request that changes both adds
  one in each.

`<name>` is the pull request's branch or subject, such as `metric-lint`. The
file holds the subsections it has lines for, in this order:

```markdown
### What changed for you

- What an upgrade makes someone do or notice: a key or value renamed or
  removed, a default changed, a metric renamed.

### New

- Something new, with a link written as from the repository's root
  ([Metric lint](docs/DEBUGGING.md#metric-lint)).

### Fixed

- Something fixed.
```

Lines are written for users. A refactor, a test or a CI change adds no file.
A fix to something not yet released changes the file that announces it.

`python3 tools/changelog.py check` checks the files, as CI does. A release
combines them into its section of `CHANGELOG.md` and deletes them
([Releases](../docs/RELEASING.md#release-notes)).
