# JMX

The `jmx` request type reads a JVM's MBeans through
[Jolokia](https://jolokia.org), the agent that serves JMX over HTTP as JSON.
It reads what [jmx_exporter](https://github.com/prometheus/jmx_exporter)
reads: the JVM's memory, threads and garbage collectors, and the MBeans of
what runs in it, such as Kafka, Cassandra, Tomcat or ActiveMQ. Nothing has
to run beside the JVM. It hands the transforms one of two answers:

- a JSON document of the MBeans, their attributes as Jolokia gives them, and
  each number among them as a sample, for jq, yq or Python rules;
- the samples as Prometheus text in jmx_exporter's names, for the
  `prometheus` decoder and transform: `java_lang_Memory_HeapMemoryUsage_used`,
  `kafka_server_BrokerTopicMetrics_Count{name="MessagesInPerSec"}`.

JMX's own remote connector, RMI, carries Java serialization, which the
exporter does not speak. The JVM therefore runs the Jolokia agent, or an
application that embeds it, such as ActiveMQ.

The type is opt-in: the default build and the published image leave it out
(see [Building with jmx](#building-with-jmx)).

## Building with jmx

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=jmx              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=jmx -t exporter:jmx .
go build -tags "$(sh tools/request-type-tags.sh '' '' jmx)" .
```

The build tag is `request_type_jmx`. A build without the type refuses a
configuration with a `jmx` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it. The type uses
only the standard library and adds no dependency. Its requests are `http`'s,
so a build of it alone carries what `http` needs to send them, but for
`request.login`, which it does not take.

## The agent

Start the JVM with Jolokia's JVM agent:

```sh
java -javaagent:/opt/jolokia/jolokia-agent-jvm-javaagent.jar=host=0.0.0.0,port=8778,user=monitor,password=secret \
     -jar app.jar
```

It serves `http://host:8778/jolokia/`. Without `user` and `password` it asks
for no login, so set them, or bind `host` to an address only the exporter
reaches. Jolokia's policy file can limit what the agent serves to reads.

## A collector

```yaml
collectors:
  - name: jvm
    request:
      type: jmx
      basic_auth:
        username_file: /etc/exporter/jolokia-user
        password_file: /etc/exporter/jolokia-password
      mbeans:
        - mbean: java.lang:type=Memory
          attributes: [HeapMemoryUsage, NonHeapMemoryUsage]
        - mbean: java.lang:type=Threading
          attributes: [ThreadCount, DaemonThreadCount]
        - mbean: java.lang:type=GarbageCollector,*
          attributes: [CollectionCount, CollectionTime]
    transform:
      type: jq
    metrics:
      - name: jvm_memory_used_bytes
        items: '.samples[] | select(.attribute | endswith("MemoryUsage")) | select(.path == ["used"])'
        expression: .value
        labels:
          - name: area
            expression: 'if .attribute == "HeapMemoryUsage" then "heap" else "nonheap" end'
      - name: jvm_threads
        items: '.samples[] | select(.attribute == "ThreadCount")'
        expression: .value
      - name: jvm_gc_collections_total
        type: counter
        items: '.samples[] | select(.attribute == "CollectionCount")'
        expression: .value
        labels:
          - name: gc
            expression: .properties.name
```

```sh
curl 'http://localhost:8080/probe?collector=jvm&target=http://app1:8778'
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `jmx`. |
| `mbeans` | every MBean | The MBeans read. Each entry's `mbean` is an ObjectName, `domain:key=value,...`, or a pattern: `*` and `?` in the domain, `*` in a value, or a property list that ends in `,*`, as `kafka.server:type=BrokerTopicMetrics,*`. Its `attributes` are the attributes read of each MBean it matches, every one when left out. At most 100 entries. A `*` or `?` that a backslash escapes in a quoted value, `name="a\*b"`, is itself. An MBean two entries match is read by the first, in whatever order they write its properties. |
| `format` | `document` | `document`, the JSON document below, or `jmx_exporter`, Prometheus text in [jmx_exporter's names](#jmx_exporters-names). |
| `path` | `/jolokia/` | Added to the target, as for [`http`](REQUESTS.md). An agent served elsewhere, such as ActiveMQ's at `/api/jolokia/`, sets it. |
| `basic_auth`, `bearer_token`, `bearer_token_file` | — | The agent's account, as for [`http`](AUTHENTICATION.md). |
| `headers`, `tls`, `retry`, `follow_redirects`, `enable_http2`, `new_connection`, `ip_family`, `rate_limit`, `proxy_url`, `proxy_basic_auth`, `proxy_resolve`, `allowed_targets`, `denied_targets` | — | As for `http`: the request is an `http` request. |

With `document`, the decoder is `json`, and the transform `jq`, `yq` or
`python`. With `jmx_exporter`, it is `prometheus`, which `decoder.type`
left out picks, and a transform that cannot read it, such as `jq` without a
`pre_script` or `xpath`, is refused when the configuration loads rather
than failing every scrape: use `prometheus` or `python`.

## What a scrape asks

A scrape is one POST of a bulk request to the target and `path`: Jolokia's
`version`, then a `read` of each entry of `mbeans`, with the attributes it
lists. Every read asks that an attribute that fails is answered with its
error rather than failing the read, that names keep their properties in
the order the MBean was registered with, which jmx_exporter's names
follow, that no stack trace comes back, and that an array or a map gives
at most 10,001 entries.

Jolokia refuses the whole bulk request for one name it cannot read, so
each `mbean` is checked when the configuration loads, as JMX reads an
ObjectName: a domain, a colon, and `*` or `key=value` properties
separated by commas, the last of which may be `*`; each key once and
without any of `,=:*?`; a value quoted, or without any of `,=:"`.

## The document

```json
{
  "agent": {"agent": "2.1.2", "protocol": "8.0", "info": {"product": "tomcat", "vendor": "Apache", "version": "10.1.30"}},
  "mbeans": [
    {"name": "java.lang:type=Memory", "domain": "java.lang",
     "properties": [{"key": "type", "value": "Memory"}],
     "attributes": {"HeapMemoryUsage": {"init": 98566144, "committed": 100663296, "max": 1566572544, "used": 4148440},
                    "NonHeapMemoryUsage": {"init": 7667712, "committed": 15138816, "max": -1, "used": 12917800}},
     "unread": []}
  ],
  "samples": [
    {"mbean": "java.lang:type=Memory", "domain": "java.lang", "properties": {"type": "Memory"},
     "attribute": "HeapMemoryUsage", "path": ["committed"], "value": 100663296}
  ],
  "errors": [],
  "unread_attributes": 0,
  "duration_seconds": 0.004
}
```

- `agent` is Jolokia's `version` answer, its configuration left out.
- `mbeans` lists each MBean read once, by name. `properties` are its key
  properties in the order of its name; a quoted value keeps its quotes.
  `attributes` are as Jolokia gives them: a CompositeData as an object, a
  TabularData as an object by its index, an array as an array. `unread`
  names the attributes the agent could not read, which `attributes` leaves
  out, and `unread_attributes` counts them over every MBean.
- `samples` are the numbers and booleans among the attributes, a boolean as
  1 or 0: an attribute's own value, with `path` `[]`, or one within it, by
  the keys `path` lists. Strings, arrays and `null` have none.
  `properties` is the MBean's, by key, which `labels_from: .properties` turns
  into labels.

## jmx_exporter's names

With `format: jmx_exporter`, the answer is the samples as Prometheus text,
named as jmx_exporter names them without rules:

- the name is the domain, the value of the MBean's first key property, the
  attribute and the keys within it, joined by `_`; every character but a
  letter, a digit, `:` and `_` is `_`, a run of `_` is one, and a name that
  begins with a digit begins with `_`;
- the labels are the MBean's other key properties, their names made safe
  the same way;
- each series is untyped, its help the MBean and the attribute.

```yaml
collectors:
  - name: kafka
    request:
      type: jmx
      format: jmx_exporter
      mbeans:
        - mbean: kafka.server:type=BrokerTopicMetrics,*
          attributes: [Count, OneMinuteRate]
        - mbean: java.lang:type=Memory
    transform:
      type: prometheus
      include: ['^kafka_server_', '^java_lang_Memory_HeapMemoryUsage_']
```

```text
kafka_server_BrokerTopicMetrics_Count{name="MessagesInPerSec"} 1500
java_lang_Memory_HeapMemoryUsage_used 4.14844e+06
```

The `prometheus` transform's `include`, `exclude` and `rename` choose and
rename the series ([Metrics](METRICS.md)); jmx_exporter's own rules are not
read. Its names differ from these where Jolokia's JSON says less than JMX
does:

- A TabularData, such as a garbage collector's `LastGcInfo`
  `memoryUsageAfterGc`, comes as an object by its index, so its index is a
  key of the name, `..._memoryUsageAfterGc_G1_Eden_Space_used`, where
  jmx_exporter makes it a label, `key="G1 Eden Space"`.
- jmx_exporter's own series, `jmx_scrape_duration_seconds` and
  `jmx_scrape_error`, are not written: the exporter's
  [self-metrics](SELF-METRICS.md) say how a scrape went.

The first property is the first in the order the MBean was registered with.
The JDK registers its garbage collectors name first,
`java.lang:name=G1 Young Generation,type=GarbageCollector`, so their series
are `java_lang_G1_Young_Generation_CollectionCount{type="GarbageCollector"}`,
as jmx_exporter's are on the same JDK.

[examples/jmx](../examples/jmx/config.yaml) has both: a JVM's memory,
threads and garbage collectors by jq rules, and every MBean in
jmx_exporter's names.

## The target

A probe's target is the agent's base URL, `http://host:8778` or
`https://host:8778`, as an [`http`](REQUESTS.md) target is, and `path` is
added to it. A target that is not an absolute URL is refused, a probe's
with `400` and a static target's when it loads. Logs and the per-request
self-metrics show the URL the request went to, credentials left out, and
`http_method="POST"`.

## Static targets

A [static target](STATIC-TARGETS.md) of a `jmx` collector names the
agent's base URL, and may set under its `request` what an `http` target
may but `method` and `body`: `path`, `timeout`, `insecure_skip_verify`,
`follow_redirects`, `enable_http2`, `new_connection`, `ip_family`, `retry`,
`headers`, `basic_auth`, `bearer_token`,
`bearer_token_file`, `rate_limit` and `tls`:

```yaml
interval: 1m
targets:
  - name: broker1
    collector: kafka
    target: http://broker1:8778
  - name: broker2
    collector: kafka
    target: https://broker2:8778
    request:
      tls:
        ca_file: /etc/exporter/broker2-ca.pem
```

## Limits

A scrape is bounded by these:

- **Its deadline:** the probe's `timeout`, or the scrape's own, as for
  `http`.
- **The response limit,** `limits.max_response_bytes`, on the agent's answer. Every MBean, the
  default, can be a large answer: name the MBeans and attributes a
  collector needs.
- **MBeans:** at most 10,000 in an answer; more fail the scrape, saying to
  narrow `mbeans`.
- **Depth:** a value is read for samples 16 objects deep at most, and the
  agent gives at most 10,001 entries of an array or a map.

## Errors and self-metrics

These fail the scrape in the `http` stage, which follows
`error_handling.on_fetch_error`:

- what fails an `http` request: an agent that cannot be reached, a status
  other than 2xx, such as `401` for a wrong account;
- an answer that is not Jolokia's: `the answer is not Jolokia's: invalid
  character '<' looking for beginning of value`;
- a bulk request the agent refused as a whole: `the agent refused the
  request with status 400: Invalid JSON request`;
- more MBeans than the limit.

A read the agent answers with an error does not fail the scrape: it is one
of the document's `errors`, and the other reads are kept:

```text
the agent answered the read of java.lang:type=Threading with status 403: java.lang.SecurityException : Reading attribute is forbidden for MBean java.lang:type=Threading
the agent answered the read of app:type=Cache with status 404: javax.management.InstanceNotFoundException : app:type=Cache
```

A pattern that matches no MBean reads none, and is no error: the MBeans of
a component that has not started yet are not missing.

An attribute that could not be read is left out of its MBean's. When the
entry named it in `attributes`, it is one of the `errors` too:

```text
the agent could not read Nope of java.lang:type=Threading: No such attribute: Nope (class javax.management.AttributeNotFoundException)
```

Jolokia 2.1 says just `Unsupported` for an attribute the JVM does not
support, such as the `UsageThreshold` of a memory pool that has none.

An entry that reads every attribute has no error for one that fails: many
MBeans have an attribute a JVM does not support, such as `java.lang:type=Runtime`'s
`BootClassPath`. The MBean's `unread` names it, and `unread_attributes`
counts every one, so a rule such as `.unread_attributes` tells a JVM whose
attributes stopped reading apart.

A [debug probe](DEBUGGING.md#debug-probes) shows the request as an `http`
request's, a POST to the target and `path`.

## Limitations

- **Jolokia only.** JMX over RMI, which `-Dcom.sun.management.jmxremote`
  opens, is not spoken: it carries Java serialization.
- **Reads only.** No attribute is written and no operation is run.
- **No jmx_exporter rules.** jmx_exporter's `rules`, patterns that rename
  and relabel each attribute, are not read; jq rules over the document, or
  the `prometheus` transform's `include`, `exclude` and `rename`, do that
  work.
- **No placeholders in `mbeans`.** The MBeans are read as written.

## Troubleshooting

- **`401`.** The agent asks for a login: set `basic_auth` to its
  `user` and `password`.
- **`403` among `errors`.** The agent's policy denies the MBean or the
  read.
- **A scrape past the response limit.** `mbeans` left out reads every
  MBean with every attribute; list the MBeans and the attributes needed.
- **No series of a garbage collector under jmx_exporter's name.** The JDK
  registers it name first; see [jmx_exporter's names](#jmx_exporters-names).

## Specification

This is the `jmx` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `jmx` collector POSTs one Jolokia bulk request to the probe's `target`
and `path` as an `http` request, and hands the transforms a JSON document
of the MBeans the agent read, or those MBeans' samples as Prometheus text.
It MUST need nothing outside Go's standard library and the module's own
packages, MUST be opt-in, built only under the tag `request_type_jmx`, and
MUST ask for nothing but `version` and `read`.

| Key | Default | Rule |
| --- | --- | --- |
| `mbeans` | `[{mbean: "*:*"}]` | 1 to 100 entries. Each `mbean` MUST be an ObjectName or a pattern as `javax.management.ObjectName` reads one, without a control character or a placeholder. `attributes`, when set, MUST be 1 to 1,000 names, none empty and none twice. |
| `format` | `document` | `document` or `jmx_exporter`. With `jmx_exporter`, a `decoder.type` other than `auto` or `prometheus` MUST be refused at load, and so MUST, with `auto`, a transform that does not read `prometheus` (SPECIFICATION-EXPORTER-DECODERS.md's table, a `jq` or `yq` transform with a `pre_script` exempt). |
| `path` | `/jolokia/` | As for `http`. |

- The connection's keys MUST be `http`'s, checked as `http` checks them:
  `path`, `headers`, `basic_auth`, `bearer_token`,
  `bearer_token_file`, `tls`, `retry`, `follow_redirects`, `enable_http2`, `new_connection`, `ip_family`,
  `allowed_targets`, `denied_targets`, `rate_limit`, `proxy_url`,
  `proxy_basic_auth` and `proxy_resolve`. Any other request key MUST be refused at load. A
  probe MUST take `path`, `timeout`, `insecure_skip_verify`,
  `follow_redirects`, `enable_http2`, `new_connection`, `ip_family`,
  `header_<name>` and `param_<name>`.
- The request MUST be a POST of a JSON array: `{"type": "version"}`, then
  for each entry `{"type": "read", "mbean": ..., "attribute": [...],
  "config": ...}`, `attribute` only when the entry lists attributes, and
  `config` asking `ignoreErrors`, `canonicalNaming: false`,
  `includeStackTrace: false`, `serializeException: false` and
  `maxCollectionSize: 10001`: Jolokia cuts the MBeans of a pattern at it
  without saying so, so it MUST be past the limit of MBeans below.
- An answer whose status is not 2xx MUST be left to fail as an `http`
  answer does. An answer that is not a JSON array of one
  response for each request MUST fail the scrape; one that is a single
  response with a status MUST fail it naming the status and the error.
- A response's status other than 200 MUST be among `errors`, naming the
  entry's `mbean`, the status and the error, except a 404 to an entry that
  is a pattern (it has a `*` or `?` no backslash escapes), which MUST read no MBean and be no
  error. A pattern's value MUST be read as attributes by MBean name, and a
  name's as that MBean's attributes; a value of another shape MUST fail the
  scrape. An MBean read by an entry MUST NOT be read again by a later one, its properties in the same order or not.
  An attribute whose value is a string beginning `ERROR: `, which
  `ignoreErrors` answers for one that failed, or is `Unsupported`, which
  Jolokia 2.1 answers for one the JVM does not support, MUST be left out,
  MUST be in its MBean's `unread`, and MUST be among `errors`, naming the
  attribute, the MBean and the message, when the entry lists it.
  More than 10,000 MBeans MUST fail the scrape.
- The document MUST be `agent` (the version response's value without
  `config`, `null` when it failed, which `errors` names), `mbeans` sorted by
  name (each `name`, `domain`, `properties` in its name's order as `key`
  and `value`, a quoted value with its quotes, `attributes` and `unread`,
  sorted), `samples`, `errors`, `unread_attributes`, their count over
  every MBean, and `duration_seconds`. Each sample MUST be a number,
  or a boolean as 1 or 0, found in an attribute's value through objects
  only, 16 deep at most, with `mbean`, `domain`, `properties` by key,
  `attribute`, `path` (the keys within the attribute, `[]` for its own
  value) and `value`, in the order of the MBeans, then of the attributes'
  names, then of the keys.
- With `format: jmx_exporter`, the answer MUST be Prometheus text of
  `Content-Type` `text/plain; version=0.0.4`: each sample a series named by
  the domain, the first property's value, the attribute and the path joined
  by `_`, made safe as jmx_exporter's `safeName` makes it, and labelled by
  the other properties, their names made safe, the first of two that are
  made the same kept; untyped, each family's series together, the
  families sorted, a series of a name and labels written before left out.
- With `format: document`, the decoder MUST be `json` and the transform
  `jq`, `yq` or `python`; another MUST be refused at load.
- A failure MUST be reported in the `http` stage, as an `http` request's.
