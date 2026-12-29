### New

- `autoscaling.type: keda` renders a KEDA ScaledObject instead of the
  HorizontalPodAutoscaler. It scales the exporters on the same targets, the
  static targets per pod under the target allocator among them, and queries
  Prometheus itself, so no metrics adapter is needed
  ([Scaling with KEDA](charts/prometheus-universal-exporter/README.md#scaling-with-keda)).
- The notes after an install warn when autoscaling reads metrics for which the
  release renders no monitor.
