### Fixed

- Target Allocator: an instance that comes to lead just after its start takes
  the discovered targets from whichever other instance holds them. It asked
  only the one of the lowest address, which may have just started too or not
  answer. With a discovery source down at that moment, it then served bundles
  without the source's targets until the source answered.
