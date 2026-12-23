### What changed for you

- `pue_allocator_weight_label_fallbacks_total` is in the Target Allocator's
  self-metric group `allocation`, as its docs say; it was switched on and off
  with `discovery`.

### Fixed

- The [Grafana dashboards](dashboards/README.md):
  - *All* no longer takes in what a variable does not list: the resource
    panels showed every program in the same Prometheus, and a request type's
    dashboard the probes of every type's collectors.
  - The Target Allocator's *Instance* lists its followers, not only the
    leader, and its rows are its self-metric groups.
  - The links between the exporter's and the allocator's dashboards no longer
    carry a job and instance the other one does not have.
  - The numbers of collectors and static targets no longer turn red at 80.
  - *Kept out of the members* shows the exporters of another version too.
  - Panels of the time since something show nothing before it first happens,
    not 56 years.
  - Values of different units in one panel have an axis each, observers have
    a panel for each, shares end at 100%, and the request types' byte counts
    are in bytes per second.
  - *Builds* shows the sql drivers, the chain panels have descriptions, and
    discovery lookups are told apart by entry, or by kind and owner.
