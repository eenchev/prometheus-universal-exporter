### What changed for you

- `/debug/run`, for a script that posts runs:
  - `report` never holds the run's series, also when a line of them is over
    8 KiB: the whole report is `report` followed by `series` whenever
    `report_series` is true.
  - An answer in `steps` for a step the chain does not have, or for a
    collector without a chain, is refused with `400`. It was ignored.

### Fixed

- The Collectors page's debug tools:
  - A collector whose request needs a probe parameter, such as
    `{{param_tenant}}`, can be run on a pasted response, which makes no
    request. Parameters can be filled in for a pasted response too, for the
    labels and expressions that read them.
  - A playground copied from a collector can add a parameter that its labels
    or expressions read, or take one out, and still be run on a target. Both
    were refused.
  - The answer of a run with tens of thousands of series is bounded. Its
    OTLP tab shows the first 2000 data points and says how many there are,
    where 60,000 series took 56 MB, and the report no longer repeats series
    with a line over 8 KiB.
  - *Edit a copy* leaves out a `value_map_file`, with a comment in its place,
    and says beforehand that a copy with `response.protobuf`'s files is
    refused. Such a copy failed with no word of why.
  - A parameter row left empty is not sent by *Debug*, as it is not by
    *Probe*, and is not in what *Copy as* gives. An empty `ip_family` failed
    the run.
  - *Copy as* works without a target for a collector that can do without one,
    such as `localfile`.
  - *Probe* pressed while a debug run is in progress no longer has its status
    replaced by the run's, nor its *Cancel* disabled.
  - A result is marked stale also when another collector is opened from the
    list, or when an input changed while the run was in progress.
  - A collector opened again after a configuration reload shows its new YAML,
    and *Edit a copy* copies that. It showed the YAML read first until the
    page was loaded again.
  - A static target's scrape is given the target's interval to answer. The
    page gave up after its own timeout plus 5 seconds.
