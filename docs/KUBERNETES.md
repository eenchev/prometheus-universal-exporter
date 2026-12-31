# Kubernetes objects

The `kubernetes` request type lists the Kubernetes objects of one resource,
built in or custom, and hands them to the transforms as a JSON document. Use
it for the metrics kube-state-metrics gives, and for those it cannot,
from configuration alone:

- how many replicas each Deployment wants and how many are available;
- a condition of a custom resource, such as whether each cert-manager
  Certificate is Ready, and when it expires;
- how many Pods are in each phase, how many Jobs failed, which nodes are
  cordoned;
- what each Pod uses of its node's ephemeral storage, CPU and memory, from
  the nodes' kubelets ([Kubelet statistics](#kubelet-statistics)), beside
  what its containers request, read with
  [`parse_quantity`](METRICS.md#value-parsing-helpers).

It needs no client library and no other program: the exporter lists the
objects over the API server's REST API with its pod's service account, as
the [target allocator](ALLOCATOR.md#discovering-targets) lists
EndpointSlices, with the same code.

## A collector

```yaml
collectors:
  - name: deployments
    request:
      type: kubernetes
      group: apps
      version: v1
      resource: deployments
      namespaces: [shop]
      label_selector: app.kubernetes.io/part-of=shop
    transform:
      type: jq
    metrics:
      - name: kube_deployment_spec_replicas
        description: The replicas each Deployment wants
        items: .items[]
        expression: .spec.replicas
        labels:
          - name: namespace
            expression: .metadata.namespace
          - name: deployment
            expression: .metadata.name
      - name: kube_deployment_status_replicas_available
        description: The replicas of each Deployment that are available
        items: .items[]
        expression: .status.availableReplicas // 0
        labels:
          - name: namespace
            expression: .metadata.namespace
          - name: deployment
            expression: .metadata.name
```

```text
/probe?collector=deployments
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `kubernetes`. |
| `resource` | — | **Required.** The plural name of the resource listed, as `kubectl api-resources` lists it: `pods`, `deployments`, `certificates`. Lower-case letters, digits and hyphens; a subresource, such as `pods/status`, is refused. The core group's `secrets` is refused but with `metadata_only`: see [Secrets](#secrets). |
| `group` | the core group | The resource's API group: `apps`, `batch`, `cert-manager.io`. Left out for the core group, of pods, services, nodes and namespaces, which has no name; `core` and `v1` are refused. |
| `version` | `v1` | The resource's API version: `v1`, `v1beta1`. |
| `namespaces` | the exporter's own | The namespaces listed, each at its own path, in the order written. Left out, the namespace of the exporter's pod, read from its service account. |
| `all_namespaces` | `false` | List the resource across the cluster: every namespace's objects, or a cluster-scoped resource's, such as `nodes`. Not with `namespaces`. |
| `label_selector` | none | A [label selector](https://kubernetes.io/docs/concepts/overview/working-with-objects/labels/#label-selectors) the API server filters by: `app=shop,tier!=cache`, `environment in (prod)`. |
| `field_selector` | none | A [field selector](https://kubernetes.io/docs/concepts/overview/working-with-objects/field-selectors/), of the fields the resource can be selected by: `status.phase=Running`, `spec.nodeName=node-1`. |
| `max_objects` | `10000` | The most objects a listing may hold; one more fails the scrape. |
| `limits.max_response_bytes` | `10MiB` | The most bytes of a page of the listing, and of the objects listed: see [Limits](#limits). |
| `api_server`, `tls`, `bearer_token_file` | the exporter's own cluster | Another cluster's API server: see [Outside the cluster](#outside-the-cluster). |
| `metadata_only` | `false` | List the objects' metadata alone: see [Metadata alone](#metadata-alone). |
| `kubelet` | none | `stats/summary`: ask each node's kubelet for what its pods use, of a listing of `nodes`: see [Kubelet statistics](#kubelet-statistics). |
| `kubelet_via_api_server`, `kubelet_ca_file` | the kubelets directly, verified against the API server's CA | How the kubelets are asked: see [Kubelet statistics](#kubelet-statistics). |

No other request key applies, and setting one (`path`, `headers`,
`allowed_targets`) is a startup error. The selectors are sent as written and
checked by the API server: one that it cannot read fails the scrape with its
message.

The decoder is `json`, whether `decoder.type` is left out or set to it. Any
other decoder, and a transform that does not read JSON (`regex`, `csv`,
`css`, `prometheus`), is refused when the configuration loads; use `jq`,
`yq` or `python`.

## No target

A `kubernetes` collector lists what its configuration names and takes no
`target`: a probe leaves it out, and a probe with one is answered `400`. So
whoever can reach `/probe` cannot have the exporter list anything its service
account may read beyond what the configuration names; a probe takes only
`timeout` and the `param_<name>` parameters of the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values). One collector is one listing,
of the namespaces it names, all of them at once, four at a time.

## The API server

The exporter lists the API server of the cluster that it runs in, as any
pod reaches it:

- at the address in `KUBERNETES_SERVICE_HOST` and `KUBERNETES_SERVICE_PORT`;
- with the token of its service account, read again at every scrape, so a
  rotated token is used;
- verifying the server's certificate against the cluster's CA.

The token and the CA come from
`/var/run/secrets/kubernetes.io/serviceaccount`. Outside a pod, without
`api_server`, every scrape fails, saying so.

The listing is the API's own: a `GET` of the resource's path,
`/api/v1/namespaces/<namespace>/pods` for the core group and
`/apis/<group>/<version>/namespaces/<namespace>/<resource>` for the others,
without the namespace for `all_namespaces`.

- **Pages.** The exporter asks for pages of 100 objects and follows each
  page's `continue` token to the last. A page larger than the response limit
  ([Limits](#limits)) is asked for again, with the same `continue` token and
  half as many objects, down to one, and the rest of the listing keeps the
  smaller size. The next scrape starts at 100 again.
- **Namespaces.** A collector's namespaces are listed at the same time, four
  at once, so a collector of many takes about as long as its slowest few,
  not as long as all of them added up. The document holds their objects in
  the order that `namespaces` names them. The first listing to fail ends the
  others and fails the scrape.
  A namespace that does not exist, a misspelt one included, is no failure: the
  API server lists no objects of it, as of an empty one.
- **Time.** The whole listing (every page of every namespace, every page
  asked for again, and with `kubelet` every kubelet's request) takes at most
  the probe's timeout. A listing with no deadline of its own, such as a
  static target's without one, gives up after 30 seconds.

Two answers of a busy API server are taken in stride:

- A page refused with `429 Too Many Requests` is asked for again, at most
  three times. The API server's
  [priority and fairness](https://kubernetes.io/docs/concepts/cluster-administration/flow-control/)
  answers that when it has no seat for the request. The exporter waits as
  long as `Retry-After` asks, or a second without it, and does not ask again
  when the wait would end after the scrape's deadline. Then the scrape
  fails, saying how many times the page was asked for again. A debug probe
  shows each wait after the request that it followed.
- A page whose `continue` token the API server no longer has is answered
  `410 Gone` with the reason `Expired`, because etcd compacted the version
  that the listing began at. The listing goes on with the token that the
  answer carries, for the rest of the listing as it is now. An answer
  without a token starts the listing over, once, with each object listed
  once. A second such answer fails the scrape: the objects change faster
  than they can be listed.

Every request names the exporter in its `User-Agent`:
`prometheus-universal-exporter/<version>`, with the version that
`--version` prints. The API server's audit log can therefore tell the
exporter apart from other clients of its service account, and a FlowSchema
can match it.

With [`otlp.traces.propagate`](OTLP.md#propagation-to-the-targets), each
page's request carries the probe's or the scrape's W3C `traceparent` and
`tracestate`, as an HTTP target's request does, under a span id of its own
that its span then has. An API server traced with `APIServerTracing` makes
its spans of the listing children of the exporter's. An exported trace shows
each request's DNS lookup, connection, TLS handshake and time to the first
byte as spans under the request's own
([Traces of slow requests](OTLP.md#traces-of-slow-requests)), separately for
each request even though the namespaces are listed at the same time. Each
request's span has its `http.response.status_code`, and one answered 400 or
more, or whose body broke off or was over the bound, is a failed request, in
the debug timeline as in its span. A page asked for again after a 429 is
its attempt, with `retry.attempt` and `http.request.resend_count`.

The request goes through the proxy the environment names, as every request
of the exporter does ([Proxies](REQUESTS-CONNECTIONS.md#proxies)). Where the pod has
`HTTPS_PROXY` set, put the API server in `NO_PROXY`: `kubernetes.default.svc`
and the address of `KUBERNETES_SERVICE_HOST`; and for a collector of the
kubelets asked directly, the nodes' addresses, such as their CIDR.

### Permissions

The exporter's service account needs `list` on what each collector lists, in
each namespace that it lists, or across the cluster for `all_namespaces`. It
needs nothing else, because a collector only lists. The exception is a
collector of the kubelets' statistics, which also needs `get` on
`nodes/stats` ([Kubelet statistics](#kubelet-statistics)). Without the
permission, every scrape fails, saying what the API server refused:

```text
listing deployments (apps/v1) in the namespace shop answered 403 Forbidden:
deployments.apps is forbidden: User "system:serviceaccount:monitoring:exporter"
cannot list resource "deployments" in API group "apps" in the namespace "shop";
the exporter's service account may not list them: grant it list on deployments
in group "apps", with the chart's kubernetesAccess.rules
```

That is the error the exporter's log and a debug probe's report show. What
the API server said names the service account and the namespaces, so a
probe's caller is told the listing, the status and the advice without it:
`listing deployments (apps/v1) in the namespace shop answered 403
Forbidden; what it said is in the exporter's log; the exporter's service
account may not list them: ...`. The API server's URL is withheld from the
caller as well: a request that could not reach it is answered `listing
deployments: the request to the API server failed; why is in the
exporter's log`. See
[What a failed probe's caller is told](FAILURES.md#what-a-failed-probes-caller-is-told).

The Helm chart grants it with `kubernetesAccess`. The rules name each
resource's `apiGroups` (`""` for the core group) and `resources`, and the
verb is always `list`. `kubelet` adds `get` on the kubelets' statistics
([Kubelet statistics](#kubelet-statistics)). The chart also mounts the pods'
token, which it does not do otherwise
([kubernetesAccess](../charts/prometheus-universal-exporter/README.md#kubernetes-collectors)):

```yaml
kubernetesAccess:
  enabled: true
  namespaces: [shop]
  rules:
    - apiGroups: [apps]
      resources: [deployments]
```

A collector with `all_namespaces`, or of a cluster-scoped resource such as
`nodes`, needs `clusterWide: true`, a ClusterRole in place of a Role in each
namespace.

### Outside the cluster

`api_server` names another API server, or the exporter's own cluster's when
the exporter runs outside it. It is an `https` URL, with a path when the
server is behind one (such as a proxy's), and with no user, query or
fragment. Its credentials are the request's own keys, and each file is read
at every scrape:

```yaml
    request:
      type: kubernetes
      api_server: https://k8s.example.com:6443
      tls:
        ca_file: /etc/exporter/k8s/ca.crt
      bearer_token_file: /etc/exporter/k8s/token
      resource: nodes
      all_namespaces: true
```

- `tls.ca_file` is the CA the server's certificate is verified against,
  beside the system's roots; `tls.server_name` the name verified, when the
  URL's host is not on the certificate.
- `bearer_token_file` is the token sent, or `tls.cert_file` and
  `tls.key_file` a client certificate; one of the two is required.
- `tls.insecure_skip_verify` is refused: the token reads the cluster, and is
  never sent to a server that is not verified.
- A collector with `api_server` has no namespace of its own and lists
  `namespaces`, or sets `all_namespaces`.

Without `api_server`, `tls`, even an empty block, and `bearer_token_file`
are refused: the
exporter's own cluster is reached with its pod's service account alone.
`--dry-run` reads the token and TLS files as a scrape would and warns of one
a scrape would fail on.

## The document

```json
{
  "kind": "Deployment",
  "api_version": "apps/v1",
  "count": 2,
  "items": [
    {
      "metadata": {"name": "cart", "namespace": "shop", "labels": {"app.kubernetes.io/part-of": "shop"}},
      "spec": {"replicas": 3},
      "status": {"replicas": 3, "availableReplicas": 2, "conditions": [{"type": "Available", "status": "True"}]}
    },
    {
      "metadata": {"name": "web", "namespace": "shop", "labels": {"app.kubernetes.io/part-of": "shop"}},
      "spec": {"replicas": 2},
      "status": {"replicas": 2}
    }
  ]
}
```

- `kind` is the objects' kind, the list's kind as the API server named it
  without `List`, and `api_version` their group and version.
- `count` is the number of objects, `items | length`.
- `items` are the objects in the order listed: namespace by namespace, in
  the order of `namespaces`, and within one as the API server orders them,
  by name. Each is as the API server sent it, but for its
  `metadata.managedFields`, which say which client set which field: often
  the largest part of an object, and of no use to a metric. The objects of
  a built-in resource carry no `kind` and `apiVersion` of their own in a
  list; those of a custom resource do.
- A field the API server leaves out is missing, not `0` or `null`: a
  Deployment with no available replica has no `availableReplicas`. Write
  `// 0` where a missing count means none.

## Metadata alone

`metadata_only: true` lists the objects' metadata and nothing else: the API
server answers a `PartialObjectMetadataList`, each object's name,
namespace, labels, annotations, owners and times, without its spec, its
status or its data. The pages are far smaller, which matters for objects
whose bulk is of no use to a metric, as a ConfigMap's data, and it is the
one way to list Secrets ([Secrets](#secrets)).

```yaml
  - name: configmaps
    request:
      type: kubernetes
      resource: configmaps
      all_namespaces: true
      metadata_only: true
    transform:
      type: jq
    metrics:
      - name: kube_configmap_created_timestamp_seconds
        items: .items[]
        expression: .metadata.creationTimestamp | fromdateiso8601
        labels:
          - name: namespace
            expression: .metadata.namespace
          - name: configmap
            expression: .metadata.name
```

The chart's values that grant it, `list` on ConfigMaps in every namespace:

```yaml
kubernetesAccess:
  enabled: true
  clusterWide: true
  rules:
    - apiGroups: [""]
      resources: [configmaps]
```

- The document's `kind` is `PartialObjectMetadata` and its `api_version`
  `meta.k8s.io/v1`, as the API server names the objects, whether there are
  any or not; each object has `metadata` alone.
- Beside the managed fields, each object loses the annotation
  `kubectl.kubernetes.io/last-applied-configuration`, which `kubectl apply`
  writes with the whole object it applied: a Secret's values among them.
- The pages are asked for with that media type alone. An answer that is not
  a `PartialObjectMetadataList`, such as one from a proxy in front of the API
  server that answers the objects whole, fails the scrape, and nothing of it
  reaches the transforms. An API server that cannot answer it says `406`.
- It needs the same `list` permission, and cannot be with `kubelet`.

## Secrets

A collector of the core group's `secrets` is refused when the configuration
loads unless it lists only their metadata, with `metadata_only: true`. Their
values would pass through the transforms, where an error, a debug report or
a label could show them, and a metrics exporter has no business reading
them. From their metadata, a metric of each Secret's existence, labels or
age:

```yaml
  - name: secrets
    request:
      type: kubernetes
      resource: secrets
      namespaces: [shop]
      metadata_only: true
    transform:
      type: jq
    metrics:
      - name: kube_secret_created_timestamp_seconds
        items: .items[]
        expression: .metadata.creationTimestamp | fromdateiso8601
        labels:
          - name: secret
            expression: .metadata.name
```

The chart's `kubernetesAccess.rules` still refuse to grant `secrets`: `list`
on them lets the account's token read their values, whatever the exporter
asks for. That grant is yours to make, knowing what it allows, with a Role of
your own or with `extraRules` and `allowBroadExtraRules`, which grants it as
written. Here it is in `shop` alone:

```yaml
kubernetesAccess:
  enabled: true
  namespaces: [shop]
  allowBroadExtraRules: true   # secrets of the core group, granted knowingly
  extraRules:
    - apiGroups: [""]
      resources: [secrets]
      verbs: [list]
```

A custom resource named `secrets` in another group is listed as any
other.

## Kubelet statistics

What a pod uses of its node (its ephemeral storage, the bytes that its
containers' writable layers, logs and `emptyDir` volumes take, its CPU and
memory, and its volumes) is in no object of the API. Each node's kubelet has
it, in its Summary API. `kubelet: stats/summary`, beside `resource: nodes`
and `all_namespaces: true`, lists the nodes and asks each one's kubelet for
its summary:

```yaml
  - name: ephemeral_storage
    request:
      type: kubernetes
      resource: nodes
      all_namespaces: true
      kubelet: stats/summary
    transform:
      type: jq
    metrics:
      - name: kube_pod_ephemeral_storage_used_bytes
        description: The bytes each pod uses of its node's ephemeral storage
        items: .items[].pods[] | select(."ephemeral-storage")
        expression: '."ephemeral-storage".usedBytes'
        labels:
          - name: namespace
            expression: .podRef.namespace
          - name: pod
            expression: .podRef.name
      - name: kube_node_fs_available_bytes
        items: .items[]
        expression: .node.fs.availableBytes
        labels:
          - name: node
            expression: .node.nodeName
      - name: kube_kubelet_summaries_failed
        description: The nodes whose kubelet answered no summary
        expression: .failed | length
```

The chart's values that grant it: `list` on nodes and `get` on their
kubelets' `nodes/stats`, cluster-wide, as nodes are of no namespace
([Permissions](#permissions) has the kubelets' port for a NetworkPolicy):

```yaml
kubernetesAccess:
  enabled: true
  clusterWide: true
  kubelet: stats       # proxy with kubelet_via_api_server
  rules:
    - apiGroups: [""]
      resources: [nodes]
```

and what each container requests, from the Pods, its quantity read by
[`parse_quantity`](METRICS.md#value-parsing-helpers):

```yaml
  - name: ephemeral_storage_requests
    request:
      type: kubernetes
      resource: pods
      all_namespaces: true
    transform:
      type: jq
    metrics:
      - name: kube_pod_container_ephemeral_storage_request_bytes
        items: '.items[] | {namespace: .metadata.namespace, pod: .metadata.name} as $pod | .spec.containers[] | select(.resources.requests["ephemeral-storage"]) | $pod + {container: .name, request: .resources.requests["ephemeral-storage"]}'
        expression: .request | parse_quantity
        labels:
          - name: namespace
            expression: .namespace
          - name: pod
            expression: .pod
          - name: container
            expression: .container
```

The document is the summaries, and the nodes that gave none:

```json
{
  "kind": "Summary",
  "api_version": "stats/v1alpha1",
  "count": 1,
  "items": [
    {
      "node": {"nodeName": "node-a", "fs": {"availableBytes": 81604378624, "capacityBytes": 105089261568, "usedBytes": 23484882944}},
      "pods": [
        {
          "podRef": {"name": "web-7c9d", "namespace": "shop"},
          "ephemeral-storage": {"availableBytes": 81604378624, "capacityBytes": 105089261568, "usedBytes": 1048576},
          "containers": [{"name": "app", "rootfs": {"usedBytes": 917504}, "logs": {"usedBytes": 131072}}],
          "volume": [{"name": "cache", "usedBytes": 0}]
        }
      ]
    }
  ],
  "failed": [{"node": "node-b", "error": "the kubelet answered 403 Forbidden"}]
}
```

- `items` are the summaries, each as its kubelet answered it, in the order
  the nodes were listed; `label_selector` and `field_selector` choose the
  nodes, `max_objects` bounds them.
- `failed` lists the nodes whose kubelet answered nothing, and why, in words
  that name no address: its status, that the request failed, that its Node
  has no address, that its answer is not JSON, or that its summary is larger
  than the response limit.
- One node that is down leaves the others' series. A kubelet that does not
  answer within a twentieth of the scrape's time, at most a second, no longer
  counts among the four asked at a time, so several nodes that are down do
  not hold up the rest. It is given up on when a tenth of the scrape's time is left before the
  deadline, at most a second before it. Its node is then among the failed
  with `the request to the kubelet failed: context deadline exceeded`. When
  no kubelet answers, the scrape fails as the first one did, saying what to
  do about it.
- Each summary is held to the response limit, and so are all of them
  together: a large cluster's need a `max_response_bytes` above 10 MiB, or
  a collector of each pool, chosen by `label_selector`.

Each kubelet is asked at its Node's address (`InternalIP` first, then
`Hostname` and `ExternalIP`) and on the port where the Node says its kubelet
serves, 10250 by default. Four kubelets are asked at a time, not counting
the slow ones above, with the token
that the nodes are listed with. The service account needs `list` on `nodes`
and `get` on `nodes/stats`, which the chart's
`kubernetesAccess.kubelet: stats` grants beside a rule of `nodes`, with
`clusterWide`:

```yaml
kubernetesAccess:
  enabled: true
  clusterWide: true
  kubelet: stats
  rules:
    - apiGroups: [""]
      resources: [nodes]
```

The kubelet's certificate is verified, because the token is sent to it. It
is verified against `kubelet_ca_file` or, without it, against the CA that
the API server is verified against (the cluster's, in its own cluster).

- That works where the kubelets' serving certificates are signed by the
  cluster's CA, as with `serverTLSBootstrap`, or by a CA that you give in
  `kubelet_ca_file`.
- Where each kubelet signs its own certificate, no CA verifies them, and
  every node fails, saying so. Then `kubelet_via_api_server: true` asks each
  kubelet through the API server's proxy of its node,
  `/api/v1/nodes/<name>/proxy/stats/summary`, which verifies the kubelets
  itself. That needs `get` on `nodes/proxy`
  (`kubernetesAccess.kubelet: proxy`), which lets its holder do everything
  that a kubelet does, including running commands in containers. Prefer
  `nodes/stats` where the certificates allow it.

With `networkPolicy.egress` rules, the direct way needs one for the
kubelets' port on the nodes' addresses.

## Limits

- `max_objects`, 10000 by default, bounds the objects of a listing, across
  its namespaces; one more fails the scrape as a limit exceeded. Narrow the
  listing with `namespaces`, `label_selector` or `field_selector` rather
  than raising it.
- The collector's response limit, `limits.max_response_bytes`, 10 MiB when it is not set, bounds two
  things: each page as the API server sends it, managed fields included,
  and the objects of the whole listing, without them.
- A page over the limit is not taken but asked for again with half as many
  objects. Large objects, such as custom resources with large specs,
  therefore make smaller pages instead of a failed scrape. Only a single
  object larger than the limit, or objects that add up to more than it,
  fail the scrape as an exceeded limit.
- A page holds at most 100 objects and never more than the limit, so the
  limit bounds what a scrape holds in memory, whatever the cluster's size.

## Examples

Every example lists from the exporter's own cluster; give each collector
`kubernetesAccess` rules for its resource.

Each Deployment's replicas, wanted and available, and whether all are:

```yaml
  - name: deployment_replicas
    request:
      type: kubernetes
      group: apps
      resource: deployments
      namespaces: [shop]
    transform:
      type: jq
    metrics:
      - name: kube_deployment_spec_replicas
        items: .items[]
        expression: .spec.replicas
        labels:
          - name: deployment
            expression: .metadata.name
      - name: kube_deployment_status_replicas_available
        items: .items[]
        expression: .status.availableReplicas // 0
        labels:
          - name: deployment
            expression: .metadata.name
      - name: kube_deployment_fully_available
        items: .items[]
        expression: if (.status.availableReplicas // 0) >= .spec.replicas then 1 else 0 end
        labels:
          - name: deployment
            expression: .metadata.name
```

Its grant, in `shop` alone:

```yaml
kubernetesAccess:
  enabled: true
  namespaces: [shop]
  rules:
    - apiGroups: [apps]
      resources: [deployments]
```

A condition of a custom resource as a gauge: whether each cert-manager
Certificate is Ready, and when it expires.

```yaml
  - name: certificates
    request:
      type: kubernetes
      group: cert-manager.io
      resource: certificates
      all_namespaces: true
    transform:
      type: jq
    metrics:
      - name: certmanager_certificate_ready
        items: .items[]
        expression: if any(.status.conditions[]?; .type == "Ready" and .status == "True") then 1 else 0 end
        labels:
          - name: namespace
            expression: .metadata.namespace
          - name: certificate
            expression: .metadata.name
      - name: certmanager_certificate_expiration_timestamp_seconds
        items: .items[] | select(.status.notAfter)
        expression: .status.notAfter | fromdateiso8601
        labels:
          - name: namespace
            expression: .metadata.namespace
          - name: certificate
            expression: .metadata.name
```

Its grant, in every namespace for `all_namespaces`:

```yaml
kubernetesAccess:
  enabled: true
  clusterWide: true
  rules:
    - apiGroups: [cert-manager.io]
      resources: [certificates]
```

How many Pods are in each phase, every phase a series even when no Pod is
in it:

```yaml
  - name: pod_phases
    request:
      type: kubernetes
      resource: pods
      all_namespaces: true
    transform:
      type: jq
    metrics:
      - name: kube_pods
        items: '[.items[].status.phase] as $phases | ["Pending", "Running", "Succeeded", "Failed", "Unknown"][] | . as $p | {phase: $p, count: ([$phases[] | select(. == $p)] | length)}'
        expression: .count
        labels:
          - name: phase
            expression: .phase
```

Its grant, `list` on Pods cluster-wide, which the ephemeral storage
requests above share:

```yaml
kubernetesAccess:
  enabled: true
  clusterWide: true
  rules:
    - apiGroups: [""]
      resources: [pods]
```

One release grants every collector it serves: its `rules` list each
resource once, `clusterWide` when any collector lists every namespace or
nodes, and `kubelet` when one asks the kubelets.

Each node's conditions — `Ready`, `DiskPressure`, `MemoryPressure`,
`PIDPressure` — and what it can give pods (`allocatable`) against what it
has (`capacity`), CPU, memory, ephemeral storage and pods, the quantities
read with `parse_quantity`:

```yaml
  - name: node_status
    request:
      type: kubernetes
      resource: nodes
      all_namespaces: true   # nodes are of no namespace
    transform:
      type: jq
    metrics:
      - name: kube_node_condition
        description: 1 when the node's condition is True
        items: '.items[] | .metadata.name as $node | .status.conditions[]? | {node: $node, condition: .type, status}'
        expression: 'if .status == "True" then 1 else 0 end'
        labels:
          - name: node
            expression: .node
          - name: condition
            expression: .condition
      - name: kube_node_allocatable
        description: What the node can give pods, in cores, bytes or pods
        items: '.items[] | .metadata.name as $node | .status.allocatable // {} | to_entries[] | {node: $node, resource: .key, value}'
        expression: '.value | parse_quantity'
        labels:
          - name: node
            expression: .node
          - name: resource
            expression: .resource
      - name: kube_node_capacity
        description: What the node has, in cores, bytes or pods
        items: '.items[] | .metadata.name as $node | .status.capacity // {} | to_entries[] | {node: $node, resource: .key, value}'
        expression: '.value | parse_quantity'
        labels:
          - name: node
            expression: .node
          - name: resource
            expression: .resource
```

Nodes are of no namespace, so their listing needs `clusterWide`:

```yaml
kubernetesAccess:
  enabled: true
  clusterWide: true
  rules:
    - apiGroups: [""]
      resources: [nodes]
```

A node under disk pressure evicts pods: alert on
`kube_node_condition{condition="DiskPressure"} == 1`, and on
`kube_node_allocatable{resource="ephemeral-storage"}` falling, which the
kubelet's eviction thresholds and image garbage take from capacity.

## Static targets

A [static target](STATIC-TARGETS.md) of a `kubernetes` collector lists on the
exporter's own timer, and names no `target`; it may set `timeout`:

```yaml
interval: 1m
targets:
  - name: shop_deployments
    collector: deployments
```

## Errors and self-metrics

A failed listing is reported in the `kubernetes` stage and follows
`error_handling.on_fetch_error`. The API server's refusals say what to do:
`401`, a token it does not take; `403`, a permission the service account
lacks ([Permissions](#permissions)); `404`, a resource it does not have, of
a misspelt name, group or version or of a custom resource whose definition
is not installed, or a cluster-scoped resource listed in a namespace, which
`all_namespaces` lists; `429`, how many times the page was asked for again;
`410`, a listing that expired again after it started over; `406`, an API
server that does not answer the metadata alone. Transforms see no status (`$status` is `null`,
Python's `response.status_code` `None`).

The per-request self-metrics label a listing `url="kubernetes:/apis/apps/v1/deployments"`,
the path of the listing across the cluster, or with `api_server` its URL
before the path, and `http_method="LIST"`; which namespaces are listed is the
collector's. A collector has no target to refuse, so no
`http_exporter_targets_refused_total` series.

A [debug probe](DEBUGGING.md#debug-probes) shows:

- each page's request: `GET` and its URL, with the `continue` token masked
  and the `limit` and the selectors shown, and the bearer token masked;
- the status that each page was answered with. A page over the response
  limit has its size and the limit after the status, followed by the same
  page's request with half the size; a page refused with `429` has the wait
  after it;
- with a kubelet collector, each kubelet's request after the pages of the
  nodes;
- and then the document.

## Specification

This is the `kubernetes` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `kubernetes` collector lists the objects of one resource of a Kubernetes
API server, built in or custom, or, with `kubelet`, asks the kubelet of
each node it lists for its Summary API, and hands them to the transforms as
a JSON document. The listing MUST be made over the API's REST interface with the
standard library alone, through `internal/kubeapi`, the code the target
allocator's Kubernetes discovery (§ 42.14d) lists EndpointSlices with. Its
keys:

| Key | Default | Rule |
| --- | --- | --- |
| `resource` | none | **Required.** A resource's plural name: lower-case letters, digits and `-`, at most 63 characters; one with `/`, a subresource, MUST be refused at load. |
| `group` | the core group | An API group's name, a lower-case DNS subdomain of at most 253 characters; `core` and `v1` MUST be refused at load, the core group being left out. |
| `version` | `v1` | Lower-case letters, digits and `-`, at most 63 characters. |
| `namespaces` | the exporter's own | Each a namespace's name; one listed twice MUST be refused at load. |
| `all_namespaces` | `false` | The listing across the cluster; with `namespaces` MUST be refused at load. |
| `label_selector`, `field_selector` | none | Sent as written; blanks alone MUST be refused at load. |
| `max_objects` | 10000 | Zero or more, `0` the default; negative MUST be refused at load. |
| `limits.max_response_bytes` | 10 MiB | As every type's response limit (§ 20). |
| `api_server` | the exporter's own cluster's | An `https` URL with a host, a path or not, and no user, query or fragment; anything else MUST be refused at load. |
| `tls`, `bearer_token_file` | none | Only with `api_server`, MUST be refused at load without it, a written `tls` block even when empty (`tls: {}`). With it, `bearer_token_file` or `tls.cert_file` and `tls.key_file` (both or neither) MUST be set, and `tls.insecure_skip_verify` true MUST be refused. |
| `metadata_only` | `false` | The objects' metadata alone; with `kubelet` MUST be refused at load. |
| `kubelet` | none | `stats/summary`, anything else MUST be refused at load; only with `resource: nodes` of the core group and `all_namespaces: true`, MUST be refused at load otherwise. |
| `kubelet_via_api_server` | `false` | Only with `kubelet`; with `kubelet_ca_file` MUST be refused at load. |
| `kubelet_ca_file` | the API server's CA | Only with `kubelet`, MUST be refused at load without it; read at every scrape, and by `--dry-run`, which warns of one a scrape would fail on. |

- The core group's `secrets` MUST be refused at load without
  `metadata_only: true`, by the exporter and by the schema (§ 24.3): their
  values would pass through the transforms.
- With `metadata_only`, every page MUST be asked for with `Accept:
  application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1` and no
  other media type, and a page whose `kind` is not
  `PartialObjectMetadataList` MUST fail the scrape without anything of it
  handed on, naming the kind it is; each object MUST keep its `kind`,
  `apiVersion` and `metadata` alone, whatever else the answer carried, and
  MUST lose its `metadata.managedFields` and the annotation
  `kubectl.kubernetes.io/last-applied-configuration`, its other annotations
  kept; the document's `kind` MUST be `PartialObjectMetadata` and its
  `api_version` `meta.k8s.io/v1`, whether it has objects or not.
- A collector MUST take no target: a probe with a `target` MUST be
  answered `400` before anything is listed, and a static target that names
  one MUST be refused at load; a probe without one is complete. A probe
  MUST take `timeout` and `param_<name>` parameters, and a static target's
  request block `timeout`; `allowed_targets` and `denied_targets` MUST be
  refused at load, there being no target to hold to them.
- Without `api_server`, the API server MUST be the one of the cluster the
  exporter runs in, at `https://` and the address in
  `KUBERNETES_SERVICE_HOST` and `KUBERNETES_SERVICE_PORT`, its certificate
  verified against `ca.crt` of the service account directory,
  `/var/run/secrets/kubernetes.io/serviceaccount`, and the directory's
  `token` sent as a bearer token; without those variables a scrape MUST
  fail saying the exporter does not run in a pod. With `api_server`, the
  server MUST be verified against `tls.ca_file` and the system's roots, and
  `bearer_token_file`'s token or the client certificate sent. The token
  and the TLS files MUST be read at every scrape, so a rotated one is used;
  `--dry-run` MUST read those of a collector with `api_server` as a scrape
  would and warn of one a scrape would fail on, without failing the check.
- Without `namespaces` and `all_namespaces`, the namespace listed MUST be
  the exporter's own, read from the service account directory's
  `namespace` at every scrape; with `api_server` the scrape MUST fail
  saying to list `namespaces`. The path listed MUST be
  `/api/<version>/namespaces/<namespace>/<resource>` for the core group and
  `/apis/<group>/<version>/namespaces/<namespace>/<resource>` for the
  others, without `/namespaces/<namespace>` for `all_namespaces`, one
  listing a namespace. The listings of a collector's namespaces MUST be
  made at once, at most four at a time, and the document MUST hold the
  objects in the order of `namespaces`; the first listing to fail MUST end
  the others and fail the scrape.
- Every request MUST carry the `User-Agent` `prometheus-universal-exporter/
  <version>`, the allocator's `pue-allocator/<version>`, the version as
  `--version` reports it.
- A page answered `429 Too Many Requests` MUST be asked for again after the
  wait its `Retry-After` asks for, in seconds or as an HTTP date, a second
  without one the exporter can read, at most three times, and not when the
  wait would end at or after the scrape's deadline; a debug report MUST
  show each wait on the request it followed. A page asked for with a
  `continue` token answered `410` with a Status of reason `Expired` MUST be
  asked for again with the Status's `metadata.continue` when it has one;
  without one the listing MUST start again from its first page once, the
  objects it had listed put away, so each is in the document once, and a
  second such answer MUST fail the scrape.
- A listing MUST ask for pages with `limit=100` and follow each page's
  `metadata.continue` to the last, sending `labelSelector` and
  `fieldSelector` as written when they are set. A page larger than the
  response limit MUST be read no further than one byte past it, MUST NOT
  be taken, counted towards `max_objects` or the objects' bytes, and MUST
  be asked for again with the same `continue` and half the limit, rounded
  down, down to `limit=1`; the rest of the listing MUST keep the smaller
  limit, and the next scrape MUST start at `limit=100` again. The whole
  listing, the pages asked for again included, MUST take at most the
  scrape's deadline, 30 seconds without one.
- The answer MUST be a JSON document of `kind`, the list's kind without
  its `List` suffix, `api_version`, `count` and `items`, the objects in the
  order listed, each as the API server sent it without its
  `metadata.managedFields`; a listing of no objects has `items` empty and,
  when the API server named no kind, the collector's group and version as
  `api_version`.
- More objects than `max_objects` MUST fail the scrape as a limit exceeded.
  A page of one object larger than the response limit MUST fail the scrape
  as a limit exceeded, saying a single object is larger than the limit and
  naming it in bytes; so MUST objects that come to more than it without
  their managed fields, and a document larger than it.
- A failed listing MUST be reported in the `kubernetes` stage. An API
  server's answer other than `200` MUST fail the scrape naming the
  resource, its group and version, the namespace or the cluster, the
  status and the Status object's message, and for `401` that the token is
  not taken, for `403` that the service account needs `list` on the
  resource and the chart's `kubernetesAccess.rules` that grant it, for
  `404` how to name a resource and that a cluster-scoped one is listed with
  `all_namespaces`, for `429` how many times the page was asked for again,
  for `410` that the listing expired again, and for `406` that the API
  server does not answer the metadata alone. The token MUST NOT appear in
  an error. The Status
  object's message, or the body that is none, MUST be the operator's alone
  (§ 19.4): a probe's caller MUST be answered the listing and the status,
  `; what it said is in the exporter's log`, and the advice. A page that is
  not a list MUST be answered to the caller without the API server's URL,
  and a request that failed, unanswered, as `listing <resource>: the
  request to the API server failed`, with `: context deadline exceeded` or
  `: context canceled` when the scrape's end ended it, and `; why is in the
  exporter's log`; the error MUST keep the URL and the network's words.
- The decoder MUST be `json`, as for `grpc`; another decoder, and a
  transform other than `jq`, `yq` and `python`, MUST be refused at load.
- A debug probe's request section MUST show each page's `GET` and URL, its
  query's values masked, its `Authorization` masked, and its status, a
  page asked for again included; a page larger than the response limit
  MUST show after its status its limit and the response limit. The
  per-request `url` label MUST be `kubernetes:` and the path of the listing
  across the cluster, or with `api_server` its URL before that path, and
  `http_method` MUST be `LIST`.
- With `kubelet`, after the nodes are listed, the kubelet of each MUST be
  asked, at most four at a time, with `GET` of `/stats/summary` and the
  listing's token: at `https://` and the Node's first address of type
  `InternalIP`, `Hostname` or `ExternalIP`, in that order, and
  `status.daemonEndpoints.kubeletEndpoint.Port`, 10250 when it names none,
  the kubelet's certificate verified against `kubelet_ca_file`, or the CA
  the API server is verified against without it, with the listing's
  client certificate if any; or, with `kubelet_via_api_server`, at the API
  server's `/api/v1/nodes/<name>/proxy/stats/summary` with the listing's
  client. Each answer MUST be at most the response limit and JSON, and all
  of them together at most the response limit, which past it MUST fail
  the scrape as a limit exceeded. The document MUST be of `kind`
  `Summary`, `api_version` `stats/v1alpha1`, `count`, `items`, each
  summary as its kubelet answered it in the order the nodes were listed,
  and `failed`, a `node` and an `error` for each node whose kubelet
  answered none, the error naming no address: `the kubelet answered
  <status>`, that the Node has no address, that the summary is larger than
  the response limit, that the answer is not JSON, or `the request to the
  kubelet failed`, with `: context deadline exceeded` when its time ran
  out. A kubelet that has not answered within a twentieth of the time there
  is for them all, at most a second, MUST no longer count among the four,
  for up to 60 such at once, and its request MUST go on. The kubelets'
  requests MUST end a tenth of the scrape's time left
  when they begin before its deadline, at most a second before, so that a
  kubelet that does not answer is among the failed and the others'
  summaries are answered; the scrape's own end before then MUST fail it,
  saying it ended while the kubelets were asked. A collector of nodes none
  of whose kubelets answered MUST
  fail the scrape with the first's failure, for `403` naming `nodes/stats`,
  or `nodes/proxy` with `kubelet_via_api_server`, and the chart's
  `kubernetesAccess.kubelet`, and for a certificate no CA signs
  `kubelet_ca_file` and `kubelet_via_api_server`; a probe's caller MUST be
  answered it without the kubelet's address. No node is a document with
  `items` and `failed` empty.
