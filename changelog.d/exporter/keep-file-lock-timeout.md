### Fixed

- An exporter that waits more than 5 seconds for another one's write of a
  shared `keep_file` leaves the file as it is and logs a warning. Before, it
  wrote the file without the lock, and either could drop the other's login
  from it.
