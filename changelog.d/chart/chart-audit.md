### What changed for you

- With the target allocator, a `replicaCount` or `autoscaling.maxReplicas`
  above `allocator.maxMembers` fails rendering. The allocator refused the pods
  beyond it, which ran without any targets.

### Fixed

- A `params` entry of a monitor whose name YAML reads as something else, such
  as `"010"` or `"no"`, keeps its name.
- `autoscaling.maxReplicas: null` fails rendering with a message, instead of
  being refused when it is applied.
- The notes warn about a `podDisruptionBudget.minAvailable` of
  `autoscaling.maxReplicas` or more, which blocks every node drain.
- An empty `targetAuth.secretKey`, or another key or file name of the
  credential, fails rendering with a message naming it.
