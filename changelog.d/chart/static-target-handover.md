### What changed for you

- With the target allocator, a stopping exporter pod now keeps serving for
  longer, 45 seconds with the defaults, so that a rollout costs no probe and
  no static target scrape. `server.shutdownDelay` is empty by default and
  worked out from `allocator.scrapeConfig.refreshInterval` and
  `staticTargets.monitor.interval`; without the allocator it is still `5s`.
  An empty value used to leave the flag out: use `0s` for no delay
  ([Shutting down](charts/prometheus-universal-exporter/README.md#shutting-down)).
- The allocator's static targets are read by a `PodMonitor` instead of a
  `ServiceMonitor`, which changes the `job` label that Prometheus adds. Your
  Prometheus's `podMonitorSelector` must select it, or set
  `staticTargets.monitor.type: service`.

### Fixed

- With the target allocator, Prometheus kept probing a stopping exporter pod
  after it was gone, until it next asked the allocator for the targets, and
  recorded failed probes in every rollout.
