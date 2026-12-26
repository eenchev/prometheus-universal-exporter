### What changed for you

- `server.probeMaxConcurrent` is now `64` and `server.pythonMaxWorkers` `24`,
  where both were unlimited: a burst of large answers or of Python scripts
  could have a pod of the default 512Mi killed for its memory. A probe past 64
  trips at once is answered `503`, and a script past 24 waits for a worker.
  Raise both with `resources.limits.memory`, and `server.pythonMaxWorkers` when
  there are more than 24 Python collectors; `0` removes a limit
  ([Limiting concurrent probes](docs/RUNNING.md#limiting-concurrent-probes)).
