### What changed for you

- `autoscaling.enabled: true` without `allocator.enabled: true` now fails
  rendering, with `type: hpa` and with `type: keda`. Without the target
  allocator every pod scrapes every static target, so each pod the autoscaler
  added repeated the work instead of sharing it. Enable the allocator, or turn
  autoscaling off and set `replicaCount`
  ([Autoscaling needs the allocator](charts/prometheus-universal-exporter/README.md#autoscaling-needs-the-allocator)).
