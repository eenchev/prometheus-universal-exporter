### New

- Up to 16 idle connections to one host are kept between scrapes, where it was
  8. A fan-out with a `concurrency` above 8, or several scrapes of one host at
  the same time, no longer makes some of its connections anew each time.
