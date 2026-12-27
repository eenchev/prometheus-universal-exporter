### Fixed

- Pick values on the Collectors page:
  - In a list whose entries are not all alike, such as numbers or `null` between
    objects, or objects that lack what the others have, the rule written reads
    the entries that have the value. jq failed on the first that had not, and
    the run gave no series at all.
  - A YAML or TOML answer with an infinity or NaN in it can be picked from. One
    such value kept the page from showing any. `NaN` and `Inf` are now offered
    as the numbers they are to the exporter, in every format.
  - An entry whose label would be a list or an object is counted as one that
    gives no series, as in a run.
- The playground finds the names of a chain's steps also where a dash has more
  than one space after it, or a line of its own, and takes no other list's
  names for them.
- Target Allocator: a box dragged in the diagram while the page refreshes stays
  under the pointer. It jumped to a corner.
