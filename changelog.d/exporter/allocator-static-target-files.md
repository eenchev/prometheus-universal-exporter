### Fixed

- Target Allocator:
  - A static target whose `name` is written empty has the same name on every
    replica as in the whole file. Each replica named it by its place in its own
    share, so two replicas could have different targets of one name.
  - `targets`, `discovered_targets` and `observers` that a top-level merge key
    (`<<`) brings into the static target file are read as those written out.
    The allocator refused such a file.
- An exporter whose cache directory could not take a bundle no longer reports
  that failure after the allocator goes back to the bundle in force, and puts
  that bundle's files back if they were not.
