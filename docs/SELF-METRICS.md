# Exporter self-metrics

Exporter self-health metrics are served at `/self-metrics` by default, and
at that one path only.

- Change the path with `--web.self-metrics-path`, for example
  `--web.self-metrics-path=/metrics` for the conventional path. A path that
  another endpoint uses, such as `/probe`, is refused at startup.
- Like `/probe`, it answers `GET` and `HEAD`, and any other method with
  `405` and `Allow: GET, HEAD`.
- Like `/probe`, it answers in OpenMetrics when the scraper asks for it, and
  in the text format otherwise (see [OpenMetrics](RUNNING.md#openmetrics)).
- Unlike `/probe`, it answers in Prometheus's protobuf format to a scraper
  that asks for that first (see [Native histograms](#native-histograms)).

The Helm chart's self-metrics monitor, `<fullname>-self`, scrapes the
exporter itself, separately from the target-probing monitors of `monitors`.
It is configured by the `selfMetrics` block: `enabled`, `type: service` (a
ServiceMonitor) or `type: pod` (a PodMonitor), `path`, `interval`,
`scrapeTimeout`, `labels`, `annotations`, and Prometheus Operator
`relabelings` and `metricRelabelings` (see the
[chart README](../charts/prometheus-universal-exporter/README.md#4-configure-prometheus)).

The [Grafana dashboards](../dashboards/README.md) in `dashboards/` show
these families, a row per [group](#groups), with a dashboard of each request
type's own and one of the [target allocator](#target-allocator)'s.

## Groups

The families are published in groups, which `web.self_metrics.groups`
switches on and off, on the self-metrics path and over OTLP alike. A group
left out keeps its default: those an operator alerts on are on, the details
and what costs many series are off.

```yaml
web:
  self_metrics:
    groups:
      details: true          # the last scrape's status code, size and duration
      runtime: false         # no go_ and process_ series
      integrations:
        allocator: false
      types:
        sql: false           # no sql_ families
```

| Group | Default | Families |
| --- | --- | --- |
| `core` | always | `scrapes_total`, `scrape_success_total`, `probe_duration_seconds`, `collector_config_valid`, `build_info`, the [configuration reloads](#configuration-reloads) and the [static target counts](#static-targets). It has no switch: `core: false` is refused. |
| `errors` | on | Where probes fail: `parse_errors_total`, `transform_errors_total`, `script_errors_total`, `missing_keys_total`, `rule_failures_total`, `series_limit_exceeded_total`, `expression_memory_exceeded_total`, `invalid_utf8_total`, `targets_refused_total`, `decoder_series_left_out_total`, `decoder_lines_skipped_total`. |
| `capacity` | on | `probes_in_flight`, `probes_rejected_total`, `probes_rejected_exporter_limit_total`, `probes_coalesced_total`, `trips_in_flight`, `trips_max_concurrent`, `connections_open`, `connections_max`, the [queues](#queues) and the [autoscaling](#autoscaling) counters. |
| `features` | on | The [response cache](RUNNING.md#response-caching), retries and the retry budget, `failure_backoff`, rate limits, logins, pagination, [chains](#chained-requests) and Python `transform.state`. A collector has the families of a feature only while it uses it: one without a cache has no `cache_` series. Retries are a collector's whose type retries. |
| `types` | each on | A request type's own families, such as `sql_connections`, `gcpmonitoring_calls_total` and the [request types' own counters](#request-types-own-counters), by the type's name: `types: {sql: false}`. A name that is no request type is refused, and so is a type switched on that the build leaves out, such as `kafka: true` in the default build, whose families it could never publish: the error says how to build with it. |
| `integrations` | each on | `otlp`: the [OTLP export status](#otlp-export-status). `allocator`: the [target allocator](#target-allocator). `discovery`: the [discovered static targets](#discovered-static-targets). `secret_stores`: the [secret stores](#secret-stores). `debug`: the [debug runs](#debug-runs). Each is there only while its integration is in use. In allocator mode `discovery` is off whatever the configuration says: the allocator asks the sources and publishes what they found, so no source is counted twice. |
| `runtime` | on | The [resource metrics](#resource-metrics), `go_` and `process_`. |
| `details` | off | The last scrape's `scrape_duration_seconds`, `scrape_http_status_code`, `scrape_grpc_status_code` and `scrape_response_bytes`; `decode_success_total`, `metrics_emitted_total`, `script_duration_seconds` and `sql_rows`. A gauge of the last scrape misses what happened between two reads of the self-metrics; `probe_duration_seconds` has every probe. |
| `python` | off | The [Python workers](#python-workers) of each collector and of the pool. |
| `histograms` | off | The [scrape-time histograms](#scrape-time-histograms) and the chain steps' `chain_step_duration_seconds`. |
| `answers` | off | The [answer sizes](#answer-sizes) and the [gzip level](#answer-compression). |
| `per_request` | off | Every per-collector family again per request, the [per-request self-metrics](#per-request-self-metrics). |

## Collector metrics

Every collector has these series, labelled `collector`, from the moment it is
configured, each as its [group](#groups) says:

| Metric | Type | Meaning |
| --- | --- | --- |
| `http_exporter_scrapes_total` | counter | Probes served, cache hits included, and static target scrapes, each counted when it ends, together with its success: one in progress is in `http_exporter_probes_in_flight` alone. |
| `http_exporter_scrape_success_total` | counter | Probes that completed without a fatal error. A probe that `error_handling` carried on past a failed stage is one, unless its collector sets [`report_failures`](FAILURES.md#reporting-failed-probes-as-metrics), which answers and counts it as a failure. |
| `http_exporter_scrape_duration_seconds` | gauge | Duration of the most recent probe. |
| `http_exporter_probe_duration_seconds` | histogram | Labelled `collector` and `kind`: how long each probe (`kind="probe"`) and each static target scrape (`kind="static"`) took, to its answer being ready. See [Probe durations](#probe-durations). |
| `http_exporter_scrape_http_status_code` | gauge | Status of the most recent response; `0` when none arrived, `200` after a file read, an answer of a type that has no status of its own, such as `ntp`, `radius` or `whois`, or a gRPC call answered `OK` or with a code of its `accept_codes`; `304` when the target answered a [revalidation](RUNNING.md#revalidating-expired-responses) with Not Modified. |
| `http_exporter_scrape_grpc_status_code` | gauge | [`grpc`](GRPC.md#self-metrics) collectors only: the gRPC status code of the most recent call, `0` for `OK`, `14` for `UNAVAILABLE`; `-1` before the first call, or when a scrape made none, as when the message did not fit. An exporter without `grpc` collectors has no such series. |
| `http_exporter_scrape_response_bytes` | gauge | Size of the most recent response body; `0` after a `304`, whose kept body was not downloaded again. |
| `http_exporter_decode_success_total` | counter | Responses decoded. |
| `http_exporter_parse_errors_total` | counter | Responses the decoder could not parse. |
| `http_exporter_transform_errors_total` | counter | Failed transforms. A transform cut off because every probe waiting for its trip went away, or by a shutdown, is not one. |
| `http_exporter_missing_keys_total` | counter | Values the response did not contain: a jq or yq value, a CSV column, a regex that matched no text, an XPath or CSS selector that matched no nodes, `items` that selected nothing, a required label. Counted when a transform fails for it, and for each series a metric rule carried on without under `error_mode` `log` or `ignore`. |
| `http_exporter_script_errors_total` | counter | Python script failures. |
| `http_exporter_script_duration_seconds` | gauge | How long the Python of the most recent probe that ran any took — pre-script and python transform together, as `limits.script_timeout` measures each: the script's own run, not counting starting an interpreter or handing it the response. |
| `http_exporter_python_states`, `http_exporter_python_state_bytes` | gauge | Collectors with [`transform.state`](PYTHON.md#state-between-runs) only: the states the exporter keeps of the collector's scripts, one for each script, target and set of probe parameters that left one, and their bytes as JSON together. |
| `http_exporter_python_states_dropped_total` | counter | Collectors with `transform.state` only: the states of the collector's scripts dropped to keep the states of every collector within 4,096, two more for each static target, and 64 MiB, those used longest ago first, since the collector's counters began. Each cost a script what it remembered; one that rises says the collector keeps state for more targets, or more in each, than fits. |
| `http_exporter_metrics_emitted_total` | counter | Metrics produced, across scrapes. |
| `http_exporter_invalid_utf8_total` | counter | Label values and help texts that were not valid UTF-8, whose invalid bytes were replaced with `�`. See [Character encodings](DECODERS.md#character-encodings). |
| `http_exporter_decoder_series_left_out_total` | counter | Series the [`graphite` decoder](GRAPHITE.md#the-series-document) left out before the metric rules saw them: with no point that has a value, older than `decoder.graphite.max_age`, or answered twice. `0` for other decoders. |
| `http_exporter_decoder_lines_skipped_total` | counter | Lines a decoder left out and read on: carbon lines the `graphite` decoder could not read, under [`decoder.graphite.invalid_lines: skip`](GRAPHITE.md#carbon-lines-from-a-file), and sample lines the `prometheus` decoder found to be [no part of their histogram or summary family](CONFIGURATION.md#collectors), such as Micrometer's `x{quantile="0.95"}` under `# TYPE x histogram`. |
| `http_exporter_pages_fetched_total` | counter | `http` collectors with [`request.pagination`](REQUESTS-PAGINATION.md#pagination) only: the pages its pagination fetched, the first page of each trip included, in trips that ended with an answer — merged, or a page whose status failed the trip. Divided by `http_exporter_scrapes_total` less the cache hits, the pages a trip takes. |
| `http_exporter_pagination_max_pages_reached_total` | counter | `http` collectors only: the trips that stopped at `request.pagination.max_pages` with another page to come, answered with the pages they fetched, whose series then describe part of what the target holds. Each is logged at warn level, once and then sparingly while it repeats. |
| `http_exporter_logins_total` | counter | `http` and `graphite` collectors with [`request.login`](AUTHENTICATION.md#logging-in-to-a-target), theirs or a static target's, only: the logins its login, or a static target's own, made for a token — the first, each made again before the token expired, and each after the target refused a token with `401`, or a status of `relogin_on` — but not those of a debug run, nor a token a `steps` login read from its `keep_file`, which is no login. A token kept answers the probes between them, so the rate is far below that of the scrapes; one near it is a token not kept, its lifetime too short or the target refusing it. |
| `http_exporter_login_failures_total` | counter | `http` and `graphite` collectors only: those logins that failed. A scrape that needed the token failed in the `login` stage, unless the token kept had not expired and was used instead. |
| `http_exporter_login_refreshes_total` | counter | `http` and `graphite` collectors with `request.login` only, `0` for one without a [`steps` login's `refresh_steps`](AUTHENTICATION.md#refreshing-with-values-kept): those logins, of `http_exporter_logins_total`, that `refresh_steps` made with the values kept, in place of the whole `steps`. Logins less refreshes are the sign-ins a site sees. |
| `http_exporter_rate_limit_waits_total` | counter | `http`, `graphite`, `jmx` and `gcpmonitoring` collectors with [`request.rate_limit`](REQUESTS-PAGINATION.md#rate-limiting), theirs or a static target's, only: the requests its rate limit, or a static target's own, made wait for their turn before they were sent — each attempt, page, redirect and login request counted — but not those of a debug run's. By collector alone, never by target or origin. A rate near that of the requests sent is a limit the collector's probes keep reaching. |
| `http_exporter_rate_limit_refused_total` | counter | `http`, `graphite`, `jmx` and `gcpmonitoring` collectors only: the requests its rate limit refused before they were sent, their turn coming at or past their deadline; each failed its scrape. |
| `http_exporter_series_limit_exceeded_total` | counter | Scrapes rejected by a size or series limit. |
| `http_exporter_expression_memory_exceeded_total` | counter | Those of them stopped at [`limits.max_expression_memory`](RUNNING.md#memory), for what a jq or yq expression of the transform, the pagination or the login held. One that rises is a collector whose expressions build too much at once, or whose limit is too low for its answers. |
| `http_exporter_cache_hits_total`, `http_exporter_cache_misses_total` | counter | Collectors with a [response cache](RUNNING.md#response-caching) only: its lookups: a probe answered from the cache is a hit, including one that found it filled while it waited to start; a probe that went to the target is a miss. A probe that [shared](#shared-probes) another's trip is neither, and is counted in `http_exporter_probes_coalesced_total`; nor is one that [`max_concurrent_probes`](RUNNING.md#limiting-concurrent-probes) or `--probe.max-concurrent` turned away, which is counted only as rejected, in `http_exporter_probes_rejected_total` or `http_exporter_probes_rejected_exporter_limit_total`. A probe that [`failure_backoff`](FAILURES.md#backing-off-from-failing-targets) kept from the target is counted in `http_exporter_backoff_skipped_total`, and one whose caller left the trip it shared before it ended in none of these, so hits, misses, coalesced and rejected probes may add up to fewer than `http_exporter_scrapes_total`. |
| `http_exporter_cache_entries` | gauge | Entries the collector's cache holds, stale ones kept for `stale_if_error` included, and expired ones kept to be [revalidated](RUNNING.md#revalidating-expired-responses). |
| `http_exporter_cache_stale_served_total` | counter | Failed trips answered with the last good result under [`stale_if_error`](RUNNING.md#serving-the-last-good-result-when-the-target-fails), probes and static target scrapes alike. |
| `http_exporter_cache_revalidations_total` | counter | `http` and `graphite` collectors only, labelled `collector` and `result`, each series from zero: the trips that [revalidated](RUNNING.md#revalidating-expired-responses) an expired cached response with `If-None-Match` or `If-Modified-Since`, with `result="not_modified"` when the target answered `304` and the kept body was decoded and transformed again, and `result="modified"` when it sent a new response the collector accepted. A conditional request whose answer failed the trip counts in neither. By collector alone: the per-request series have none. Divided by the cache misses, the share of trips a validator spared the download of. |
| `http_exporter_retries_total` | counter | Collectors of the types with [`request.retry`](REQUESTS-RETRIES.md#retries) only, labelled `collector` and `reason`, each series from zero: the retries sent, by why — `status` (an answer, or a gRPC status code, the collector retries), `timeout` (an attempt that ran out of its `attempt_timeout` or of the connection's time), `connection` (a connection that could not be made or broke), `protocol` (an HTTP/2 connection closed for a protocol error) and `dns` (a host name the resolver could not look up for now). A retry the probe's deadline could not hold, or the retry budget refused, is not made, and not counted. One that rises against a flat `http_exporter_scrape_success_total` is a target whose retries do not help. |
| `http_exporter_retries_refused_total` | counter | The same collectors, labelled `collector`, from zero: the retries their [retry budget](REQUESTS-RETRIES.md#retries) refused, each request ending with what its last attempt got. One that rises is a collector most of whose targets fail at once. |
| `http_exporter_backoff_skipped_total` | counter | Collectors with [`failure_backoff`](FAILURES.md#backing-off-from-failing-targets) only: the probes and static target scrapes that failed at once without contacting their target, because the collector was backing off from it after its consecutive failed scrapes. Each failed as its fetch would have, so it counts as a failure, and in `http_exporter_cache_stale_served_total` when the last good result answered it. Per request too in the per-request series; a debug run is never counted. |
| `http_exporter_targets_backing_off` | gauge | Collectors with `failure_backoff` only: the targets the collector is keeping its probes and scrapes from now, within their wait or with the one scrape after it in progress. A target is told apart as the response cache tells probes apart, so probes of one address with different parameters are as many targets. |
| `http_exporter_probes_coalesced_total` | counter | Probes that [shared a request](#shared-probes). |
| `http_exporter_probes_in_flight` | gauge | Trips to the collector's targets in progress, which [`max_concurrent_probes`](RUNNING.md#limiting-concurrent-probes) bounds. |
| `http_exporter_probes_rejected_total` | counter | Probes answered `503`, and static target scrapes that found no slot in time, because the collector was at [`max_concurrent_probes`](RUNNING.md#limiting-concurrent-probes). |
| `http_exporter_probes_rejected_exporter_limit_total` | counter | The same, because the exporter as a whole was at [`--probe.max-concurrent`](RUNNING.md#limiting-concurrent-probes): the collector had room, the process did not. |
| `http_exporter_targets_refused_total` | counter | `http`, `graphite`, `grpc`, `sshfile`, `sql`, `dns`, `tlscert`, `ntp`, `icmp`, `s3file`, `redis`, `tcp`, `ldap`, `sshexec`, `snmp`, `smtp`, `modbus`, `mqtt`, `websocket`, `ftp`, `imap`, `pop3`, `radius`, `whois`, `sip`, `amqp`, `nats`, `kafka`, `ipmi`, `mongodb`, `jmx`, `modbusrtu`, `bacnet`, `opcua`, `solarmanv5`, `chrony` and `gnmi` collectors only: probes and static target scrapes whose target, or a redirect's, [`allowed_targets` or `denied_targets`](REQUESTS-CONNECTIONS.md#restricting-targets) refused, an `s3file` collector's being buckets; a probe is answered `403`. A `localfile` collector, with no target to refuse, has no series. |
| `http_exporter_sshfile_connections` | gauge | [`sshfile`](SSHFILE.md#persistent-connections) collectors only: the SSH connections the collector's scrapes use that are open now. A connection collectors with the same host and settings share counts for each of them. |
| `http_exporter_sshfile_connects_total` | counter | [`sshfile`](SSHFILE.md#persistent-connections) collectors only: the SSH connections the collector's scrapes made — the first to each host, and each made again after one broke, was closed idle, by keepalives or at the collector's `max_open_connections`, or had a credential or known_hosts file change. A counter that keeps rising while scrapes succeed is a connection that does not last. |
| `http_exporter_sshfile_limit_waits_total`, `http_exporter_sshfile_limit_failures_total` | counter | [`sshfile`](SSHFILE.md#persistent-connections) collectors only, `0` for one without `max_open_connections`: the scrapes that waited for room at the collector's `max_open_connections`, and those that failed there, every connection it may open held by a read or being made for a scrape waiting for it when their deadline came. Failures rising mean a limit too low for the hosts read, or reads too slow for the scrape's timeout. |
| `http_exporter_sshexec_connections`, `http_exporter_sshexec_connects_total`, `http_exporter_sshexec_limit_waits_total`, `http_exporter_sshexec_limit_failures_total` | gauge, counter, counter, counter | [`sshexec`](SSHEXEC.md#errors-and-self-metrics) collectors only: the same as the four `http_exporter_sshfile_*` families above, of the connections an `sshexec` collector keeps to run its commands, which it shares with no `sshfile` collector. |
| `http_exporter_gcpmonitoring_calls_total`, `http_exporter_gcpmonitoring_series_returned_total` | counter | [`gcpmonitoring`](GCPMONITORING.md#errors-and-self-metrics) collectors only, in a build with the type: the calls the collector made to Cloud Monitoring's API, each page of a listing or a read counted, and the time series its reads returned, the unit Google bills a read by. `rate(http_exporter_gcpmonitoring_series_returned_total[1h]) * 3600 * 24 * 30 / 1e6` is a month's millions, to multiply by the price a million the billing account pays. |
| `http_exporter_gcpmonitoring_refused_calls_total` | counter | `gcpmonitoring` collectors only: the calls Cloud Monitoring's API answered with another status than `200`, such as `403` for a type the account may not read or `429`. |
| `http_exporter_gcpmonitoring_failed_reads_total` | counter | `gcpmonitoring` collectors only: the listings, reads and PromQL queries that failed, came back incomplete, or were not made since a `429` or the deadline cut the scrape short. Such a scrape succeeds with what was read, so a rate above 0 says that series are missing. |
| `http_exporter_gcpmonitoring_duplicate_series_total`, `http_exporter_gcpmonitoring_dropped_series_total` | counter | `gcpmonitoring` collectors only: the series the API returned twice in one read, of which the newest point was kept, or that two PromQL queries returned, of which the first was, and the series left out, of a STRING or MONEY value or with no point, one that is another series under `stackdriver_exporter`'s names, or of a query, whose name, labels or value the answer cannot carry. |
| `http_exporter_mqtt_connections`, `http_exporter_mqtt_connects_total` | gauge, counter | [`mqtt`](MQTT.md#between-scrapes) collectors only, in a build with the type: the connections to brokers the collector keeps open with `keep_connection`, and those it has made to keep. A counter that keeps rising is a connection that does not last: a broker that closes it, or another client with the same `client_id`. |
| `http_exporter_amqp_connections`, `http_exporter_amqp_connects_total` | gauge, counter | [`amqp`](AMQP.md) collectors only, in a build with the type: the connections the collector keeps open with [`keep_connection`](REQUESTS-CONNECTIONS.md#kept-connections), and those it has made to keep; `0` without it. |
| `http_exporter_gnmi_connections`, `http_exporter_gnmi_connects_total` | gauge, counter | [`gnmi`](GNMI.md) collectors only, in a build with the type: the connections the collector keeps open with [`keep_connection`](REQUESTS-CONNECTIONS.md#kept-connections), and those it has made to keep; `0` without it. |
| `http_exporter_ldap_connections`, `http_exporter_ldap_connects_total` | gauge, counter | [`ldap`](LDAP.md) collectors only: the connections the collector keeps open with [`keep_connection`](REQUESTS-CONNECTIONS.md#kept-connections), and those it has made to keep; `0` without it. |
| `http_exporter_mongodb_connections`, `http_exporter_mongodb_connects_total` | gauge, counter | [`mongodb`](MONGODB.md) collectors only, in a build with the type: the connections the collector keeps open with [`keep_connection`](REQUESTS-CONNECTIONS.md#kept-connections), and those it has made to keep; `0` without it. |
| `http_exporter_nats_connections`, `http_exporter_nats_connects_total` | gauge, counter | [`nats`](NATS.md) collectors only, in a build with the type: the connections the collector keeps open with [`keep_connection`](REQUESTS-CONNECTIONS.md#kept-connections), and those it has made to keep; `0` without it. |
| `http_exporter_opcua_connections`, `http_exporter_opcua_connects_total` | gauge, counter | [`opcua`](OPCUA.md) collectors only, in a build with the type: the connections the collector keeps open with [`keep_connection`](REQUESTS-CONNECTIONS.md#kept-connections), and those it has made to keep; `0` without it. |
| `http_exporter_redis_connections`, `http_exporter_redis_connects_total` | gauge, counter | [`redis`](REDIS.md) collectors only: the connections the collector keeps open with [`keep_connection`](REQUESTS-CONNECTIONS.md#kept-connections), and those it has made to keep; `0` without it. |
| `http_exporter_kafka_connections` | gauge | [`kafka`](KAFKA.md) collectors only, in a build with the type: the connections to brokers the collector keeps open with [`keep_connection`](REQUESTS-CONNECTIONS.md#kept-connections); `0` without it. Those it made are among `http_exporter_kafka_broker_connects_total`. |
| `http_exporter_kafka_limit_waits_total`, `http_exporter_kafka_limit_failures_total`, `http_exporter_amqp_limit_waits_total`, `http_exporter_amqp_limit_failures_total`, `http_exporter_gnmi_limit_waits_total`, `http_exporter_gnmi_limit_failures_total`, `http_exporter_ldap_limit_waits_total`, `http_exporter_ldap_limit_failures_total`, `http_exporter_mongodb_limit_waits_total`, `http_exporter_mongodb_limit_failures_total`, `http_exporter_nats_limit_waits_total`, `http_exporter_nats_limit_failures_total`, `http_exporter_opcua_limit_waits_total`, `http_exporter_opcua_limit_failures_total`, `http_exporter_redis_limit_waits_total`, `http_exporter_redis_limit_failures_total` | counter | Collectors of the type only, `0` without [`connections.max_per_target`](REQUESTS-CONNECTIONS.md#kept-connections): the scrapes that waited for a connection at the limit, and those that failed there, none having been free before their deadline. Failures rising mean a limit too low for how many scrapes reach a target at once, or scrapes too slow for their timeout. |
| `http_exporter_sql_connections`, `http_exporter_sql_idle_connections` | gauge | [`sql`](SQL.md#connections) collectors only: the database connections the collector's pools have open now, in use or idle, and those of them idle, across its targets. |
| `http_exporter_sql_targets` | gauge | [`sql`](SQL.md#connections) collectors only: the targets the collector has connections open to, which `connections.max_targets` bounds: each server or Snowflake account once, whatever databases and accounts it reached there, and a static target whose `connections` give it settings of its own once more. |
| `http_exporter_sql_connects_total` | counter | [`sql`](SQL.md#connections) collectors only: the connections the collector's pools made — the first to each target, and each made again after one broke, was closed idle or at `max_lifetime`, or its pool was closed. A counter that keeps rising while scrapes succeed is a connection that does not last. |
| `http_exporter_sql_keepalive_failures_total` | counter | [`sql`](SQL.md#connections) collectors only, `0` with `keepalive.check: tcp`: the pings of an idle connection that failed, and the idle connections found broken as they were taken to be pinged. |
| `http_exporter_sql_limit_waits_total`, `http_exporter_sql_limit_failures_total` | counter | [`sql`](SQL.md#connections) collectors only: the scrapes that waited for a connection at `connections.max_per_target`, and those that failed there, or at `max_targets` with every target in use. |
| `http_exporter_sql_rows` | gauge | [`sql`](SQL.md#the-rows) collectors only: the rows the collector's last successful statement returned, whichever target it ran on; `0` before one has. |
| `http_exporter_collector_config_valid` | gauge | `1` for every loaded collector. A rejected reload keeps the previous collectors at `1`; it shows in `http_exporter_config_last_reload_successful`. |
| `http_exporter_trips_in_flight` | gauge | Without a `collector` label: trips to targets in progress, probes and static target scrapes of every collector together, which `--probe.max-concurrent` bounds. A fair signal for scaling out on. |
| `http_exporter_trips_max_concurrent` | gauge | Without a `collector` label: `--probe.max-concurrent`, `0` for no limit. |
| `http_exporter_connections_open` | gauge | Without a `collector` label: connections to targets open or being made, of every request type together, idle ones included, which `http_exporter_connections_max` bounds. One being made to a name counts as two, for the lookup and the addresses tried. |
| `http_exporter_connections_max` | gauge | Without a `collector` label: the most connections to targets the exporter has at once, [half of the files it may open](REQUESTS-CONNECTIONS.md#the-most-connections-at-once); `0` where the system does not say how many that is, for no limit. |
| `http_exporter_answer_bytes_total` | counter | Without a `collector` label, labelled `endpoint`: `probe`, `self_metrics` or `static_targets`, each series from zero whether or not its endpoint has answered: the bytes of that endpoint's answers as the exporter wrote them, before [compression](ENDPOINTS.md). See [Answer sizes](#answer-sizes). |
| `http_exporter_answer_sent_bytes_total` | counter | Without a `collector` label, labelled `endpoint` as above: the bytes of those answers written on to the client, after compression; the same as `http_exporter_answer_bytes_total` for an answer sent uncompressed. |
| `http_exporter_rule_failures_total` | counter | Labelled `collector` and `metric`: the series a metric rule could not produce and the probe carried on without, under `error_mode` `log` or `ignore`. Every rule with a name has its series from zero, a [`python` rule](PYTHON.md#what-a-rule-of-a-python-collector-is-for) too, whose series stays `0` since it makes no series to fail; a `prometheus` rule without a name has none: no series is exported with an empty `metric`, and what such a rule did not find moves only `http_exporter_missing_keys_total`. A [derived entry](METRICS.md#derived-series) has its series too, under its name, counting the scrapes whose series of an operand were a histogram or a summary. Rules that export one metric name share its series, which counts the failures of all of them, while the [log](LOGGING.md) tells them apart. A rule under `fail` fails the probe instead, counted in `http_exporter_transform_errors_total`. |

A failure rate, for example:

```promql
1 - rate(http_exporter_scrape_success_total[5m]) / rate(http_exporter_scrapes_total[5m])
```

Which of the error counters a failure raises depends on what failed, not on
the words in its message: a script error that happens to say "missing" is a
script error, not a missing key.

- A collector that a reload removes stops being reported, here and over
  OTLP, so Prometheus marks its series stale. One added again later under
  the same name starts from zero. A probe or scrape of the removed collector
  that began before the reload, however far it had come by then, is not
  counted for it. The series of its [Python workers](#python-workers)
  follow the same rule.
- A collector that a reload changes keeps its counters, but its cached
  results are dropped, because they belong to the old definition. A probe
  or scrape that began before the reload caches nothing under the name of a
  collector that the reload removed or changed, so
  `http_exporter_cache_entries` counts only the results of the collector as
  it is now.

Every counter ends in `_total` and nothing else does. The self-metrics path
and OTLP are built from the same definitions, so a family has the same type,
help and value in both.

## Request types' own counters

Each request type counts what its requests did in families of its own,
`http_exporter_<type>_<what>`, counters labelled `collector`, a series of
each label value for each collector of the type from zero. They are in the
type's [group](#groups), `types.<type>`, on by default, and a type the build
leaves out has none. A trip counts in them where it counts in the other
families: a debug run counts in none. They count what went over the wire,
each attempt of a retried scrape's, and a scrape that fails, runs out of
time or is cancelled keeps what it counted before.

| Type | Metric | Meaning |
| --- | --- | --- |
| `amqp` | `http_exporter_amqp_queues_asked_total` | Queues this collector asked the broker about. |
| `amqp` | `http_exporter_amqp_queue_errors_total` | Those of them the broker refused to answer about, or did not in time, but for a queue it does not have: a queue not the account's, or one whose node is down. |
| `bacnet` | `http_exporter_bacnet_requests_total` | ReadPropertyMultiple requests this collector sent, each sent again counted. |
| `bacnet` | `http_exporter_bacnet_resends_total` | Those of them sent again, the one before unanswered within 3 seconds. |
| `bacnet` | `http_exporter_bacnet_point_errors_total` | Points a device answered with an error, such as unknown-object. |
| `chrony` | `http_exporter_chrony_requests_total` | Commands this collector sent to chronyd, each sent again counted. |
| `chrony` | `http_exporter_chrony_resends_total` | Those of them sent again, the one before unanswered within a second. |
| `dns` | `http_exporter_dns_responses_total` | Questions this collector asked, by the response code of their answer, other for a code it does not name, none for one that got no answer. By `rcode`: `NOERROR`, `FORMERR`, `SERVFAIL`, `NXDOMAIN`, `NOTIMP`, `REFUSED`, `YXDOMAIN`, `YXRRSET`, `NXRRSET`, `NOTAUTH`, `NOTZONE`, `other`, `none`. |
| `dns` | `http_exporter_dns_tcp_fallbacks_total` | Answers that came truncated over UDP, which the question was asked again over TCP for. |
| `ftp` | `http_exporter_ftp_files_read_total` | Files this collector downloaded whole. |
| `ftp` | `http_exporter_ftp_bytes_read_total` | Bytes of the files this collector downloaded. |
| `gcpmonitoring` | `http_exporter_gcpmonitoring_responses_total` | Answers to this collector's HTTP requests, each attempt and redirect counted, by the class of their status: 2xx, 3xx, 4xx or 5xx, or none for a request that got no answer. By `class`: `2xx`, `3xx`, `4xx`, `5xx`, `none`. |
| `gnmi` | `http_exporter_gnmi_gets_total` | Get calls this collector made, by the gRPC status code they ended with, such as OK or UNAUTHENTICATED. By `code`: `OK`, `CANCELLED`, `UNKNOWN`, `INVALID_ARGUMENT`, `DEADLINE_EXCEEDED`, `NOT_FOUND`, `ALREADY_EXISTS`, `PERMISSION_DENIED`, `RESOURCE_EXHAUSTED`, `FAILED_PRECONDITION`, `ABORTED`, `OUT_OF_RANGE`, `UNIMPLEMENTED`, `INTERNAL`, `UNAVAILABLE`, `DATA_LOSS`, `UNAUTHENTICATED`. |
| `gnmi` | `http_exporter_gnmi_updates_total` | Leaves the answers to them held, once flattened. |
| `graphite` | `http_exporter_graphite_responses_total` | Answers to this collector's HTTP requests, each attempt and redirect counted, by the class of their status: 2xx, 3xx, 4xx or 5xx, or none for a request that got no answer. By `class`: `2xx`, `3xx`, `4xx`, `5xx`, `none`. |
| `grpc` | `http_exporter_grpc_calls_total` | Calls this collector made, each attempt counted, by the gRPC status code they ended with, such as OK or UNAVAILABLE. By `code`: `OK`, `CANCELLED`, `UNKNOWN`, `INVALID_ARGUMENT`, `DEADLINE_EXCEEDED`, `NOT_FOUND`, `ALREADY_EXISTS`, `PERMISSION_DENIED`, `RESOURCE_EXHAUSTED`, `FAILED_PRECONDITION`, `ABORTED`, `OUT_OF_RANGE`, `UNIMPLEMENTED`, `INTERNAL`, `UNAVAILABLE`, `DATA_LOSS`, `UNAUTHENTICATED`. |
| `http` | `http_exporter_http_responses_total` | Answers to this collector's HTTP requests, each attempt and redirect counted, by the class of their status: 2xx, 3xx, 4xx or 5xx, or none for a request that got no answer. By `class`: `2xx`, `3xx`, `4xx`, `5xx`, `none`. |
| `http` | `http_exporter_http_redirects_followed_total` | Redirects this collector's requests followed, each hop counted. |
| `icmp` | `http_exporter_icmp_packets_sent_total` | Echo requests this collector sent. |
| `icmp` | `http_exporter_icmp_packets_received_total` | Echo replies this collector received to them. |
| `imap` | `http_exporter_imap_commands_total` | Commands this collector sent, its login's included. |
| `imap` | `http_exporter_imap_refused_total` | Those of them the server answered NO or BAD. |
| `ipmi` | `http_exporter_ipmi_sensor_read_errors_total` | Sensors whose reading the BMC failed to give this collector, each in its document's errors. |
| `ipmi` | `http_exporter_ipmi_session_failures_total` | Sessions this collector could not open with the BMC, which failed their scrape. |
| `jmx` | `http_exporter_jmx_responses_total` | Answers to this collector's HTTP requests, each attempt and redirect counted, by the class of their status: 2xx, 3xx, 4xx or 5xx, or none for a request that got no answer. By `class`: `2xx`, `3xx`, `4xx`, `5xx`, `none`. |
| `jmx` | `http_exporter_jmx_mbeans_read_total` | MBeans the agent answered for this collector's reads. |
| `jmx` | `http_exporter_jmx_unread_attributes_total` | Attributes of those MBeans the agent could not read, left out of the document. |
| `kafka` | `http_exporter_kafka_broker_connects_total` | Connections this collector made to brokers, the bootstrap broker's and each broker it asked. |
| `kafka` | `http_exporter_kafka_requests_total` | Requests this collector sent to brokers, its login's included. |
| `kubernetes` | `http_exporter_kubernetes_responses_total` | Answers to this collector's HTTP requests, each attempt and redirect counted, by the class of their status: 2xx, 3xx, 4xx or 5xx, or none for a request that got no answer. By `class`: `2xx`, `3xx`, `4xx`, `5xx`, `none`. |
| `kubernetes` | `http_exporter_kubernetes_throttled_total` | Requests of this collector the API server answered 429 Too Many Requests, its priority and fairness throttling them; each was asked again after the wait its Retry-After asked. |
| `ldap` | `http_exporter_ldap_searches_total` | Searches this collector sent, each page of a paged search counted. |
| `ldap` | `http_exporter_ldap_entries_total` | Entries those searches returned. |
| `ldap` | `http_exporter_ldap_result_errors_total` | Operations of this collector, binds, StartTLS and searches, that the server answered with a result code other than success. |
| `localfile` | `http_exporter_localfile_files_read_total` | Files this collector read, of a directory each one read. |
| `localfile` | `http_exporter_localfile_bytes_read_total` | Bytes of the files this collector read. |
| `modbus` | `http_exporter_modbus_reads_total` | Reads this collector sent to its devices. |
| `modbus` | `http_exporter_modbus_exceptions_total` | Those of them a device answered with an exception. |
| `modbusrtu` | `http_exporter_modbusrtu_reads_total` | Reads this collector sent to its devices. |
| `modbusrtu` | `http_exporter_modbusrtu_exceptions_total` | Those of them a device answered with an exception. |
| `modbusrtu` | `http_exporter_modbusrtu_crc_errors_total` | Answers whose CRC did not match, a sign of noise or a wrong line setting. |
| `mongodb` | `http_exporter_mongodb_commands_total` | Commands this collector sent, its login's included. |
| `mongodb` | `http_exporter_mongodb_command_errors_total` | Those of them answered with an error, or that got no answer. |
| `mqtt` | `http_exporter_mqtt_messages_total` | Messages this collector's answers held, each scrape's counted. |
| `nats` | `http_exporter_nats_jetstream_requests_total` | Requests this collector sent to the JetStream API, of the account, its streams and its consumers. |
| `ntp` | `http_exporter_ntp_samples_total` | Requests this collector sent to its servers, each sample counted. |
| `ntp` | `http_exporter_ntp_unanswered_total` | Those of them no reply came to within their time. |
| `opcua` | `http_exporter_opcua_requests_total` | Requests this collector sent to its servers: each Hello, channel, session and Read, and GetEndpoints before a secured channel. |
| `opcua` | `http_exporter_opcua_bad_values_total` | Nodes whose value a server answered with a bad status, such as BadNodeIdUnknown. |
| `pop3` | `http_exporter_pop3_commands_total` | Commands this collector sent, its login's included, each answer to a challenge counted. |
| `pop3` | `http_exporter_pop3_refused_total` | Those of them the server answered -ERR. |
| `radius` | `http_exporter_radius_replies_total` | Replies this collector's requests got, by their code. By `reply`: `access-accept`, `access-reject`, `access-challenge`, `accounting-response`. |
| `radius` | `http_exporter_radius_resends_total` | Requests this collector sent again before a reply came. |
| `redis` | `http_exporter_redis_commands_total` | Commands this collector sent, logins and the Sentinel's included. |
| `redis` | `http_exporter_redis_command_errors_total` | Those of them answered with an error reply, or that got no reply. |
| `s3file` | `http_exporter_s3file_objects_read_total` | Objects this collector read from its bucket, of a prefix each one read. |
| `s3file` | `http_exporter_s3file_bytes_read_total` | Bytes of the objects this collector read. |
| `sip` | `http_exporter_sip_responses_total` | Final responses this collector's requests got, by the class of their status, none for a request that got no response. By `class`: `2xx`, `3xx`, `4xx`, `5xx`, `6xx`, `none`. |
| `sip` | `http_exporter_sip_resends_total` | Requests this collector sent again over UDP before a response came. |
| `smtp` | `http_exporter_smtp_commands_total` | Commands this collector sent, its login's included. |
| `smtp` | `http_exporter_smtp_refused_total` | Those of them the server answered with a 4xx or 5xx reply. |
| `snmp` | `http_exporter_snmp_requests_total` | Requests this collector sent to its agents, each one sent again counted. |
| `snmp` | `http_exporter_snmp_resends_total` | Those of them sent again, the one before unanswered within resend_interval. |
| `snmp` | `http_exporter_snmp_varbinds_total` | Variable bindings the agents answered this collector's requests with. |
| `solarmanv5` | `http_exporter_solarmanv5_reads_total` | Reads this collector sent through its loggers. |
| `solarmanv5` | `http_exporter_solarmanv5_exceptions_total` | Those of them a device answered with an exception. |
| `solarmanv5` | `http_exporter_solarmanv5_no_answers_total` | Those of them a logger answered without the device's answer, as when nothing answers as the unit on its RS-485 port. |
| `tcp` | `http_exporter_tcp_greeting_mismatches_total` | Greetings that did not match this collector's request.greeting, which failed their scrape. |
| `tcp` | `http_exporter_tcp_closed_before_answer_total` | Connections the server closed before this collector's whole answer came: before request.terminator or request.answer_bytes. |
| `tlscert` | `http_exporter_tlscert_unverified_total` | Handshakes of this collector whose certificate chain did not verify, which the document tells and the collector may accept. |
| `tlscert` | `http_exporter_tlscert_ocsp_stapled_total` | Handshakes of this collector in which the server stapled an OCSP response. |
| `websocket` | `http_exporter_websocket_messages_total` | Messages this collector read from its endpoints. |
| `whois` | `http_exporter_whois_referrals_followed_total` | Questions this collector asked of the root server for a top-level domain's WHOIS server; one it asked within the day is answered from memory and not counted. |

`http_exporter_<type>_responses_total` counts every answer, a redirect's
included, so its `3xx` is not a failure; a rising share of `5xx` or `none`
is:

```promql
sum by (collector) (rate(http_exporter_http_responses_total{class=~"5xx|none"}[5m]))
  / sum by (collector) (rate(http_exporter_http_responses_total[5m])) > 0.1
```

## Chained requests

An `http` collector with [`request.then`](REQUESTS-PAGINATION.md#chained-requests)
has four more families, labelled `collector` and `step`: the step's name,
or `first` for the collector's own request. A collector has at most 13
steps, so the series stay few; the URLs of a fan-out never become label
values. The collector's own series keep describing the trip, through its
response: under `answer: last`, `http_exporter_scrape_http_status_code`
and `http_exporter_scrape_response_bytes` are the last step's status and
size; under `answer: all`, the first request's status and the size of the
document.

| Metric | Type | Meaning |
| --- | --- | --- |
| `http_exporter_chain_requests_total` | counter | The requests each step sent, each fan-out item and retry counted, in trips that reached the step. |
| `http_exporter_chain_step_failures_total` | counter | The trips that failed at the step, and under `on_item_error: skip` the fan-out items that failed. |
| `http_exporter_chain_items` | gauge | A fan-out step only: the entries its last fan-out had, before `max_items` cut them. |
| `http_exporter_chain_items_cut_total` | counter | A fan-out step only: the fan-outs that `max_items` cut. Each is logged at warn level, once and then sparingly while it repeats. |

The [histograms group](#groups) adds
`http_exporter_chain_step_duration_seconds`, a histogram of each step's
duration, its fan-out items together, by `collector` and `step`. A debug run
counts in none of them.

## Probe durations

`http_exporter_scrape_duration_seconds` only holds the last probe's
duration, so a slow probe between two scrapes of the self-metrics is lost.
Every collector also has a histogram of all of them, in the core group:

```text
http_exporter_probe_duration_seconds_bucket{collector="app_json",kind="probe",le="0.005"} 0
http_exporter_probe_duration_seconds_bucket{collector="app_json",kind="probe",le="0.01"} 3
...
http_exporter_probe_duration_seconds_bucket{collector="app_json",kind="probe",le="+Inf"} 42
http_exporter_probe_duration_seconds_sum{collector="app_json",kind="probe"} 0.61
http_exporter_probe_duration_seconds_count{collector="app_json",kind="probe"} 42
```

A probe is observed as the gauge measures it: from its arrival until its
answer is ready, before the answer is written. Every probe of
`http_exporter_scrapes_total` that was not a static target's is observed,
including those answered from the response cache or by
[sharing another probe's request](#shared-probes).

A probe of a collector with
[`report_failures`](FAILURES.md#reporting-failed-probes-as-metrics)
answers the same duration as `http_exporter_probe_elapsed_seconds`, a gauge
of its own answer, not of this endpoint. Its failure is counted here as any
probe's is. So is a probe of it that `error_handling` carried on past a
failed stage, which does not count as a success in
`http_exporter_scrape_success_total`, although it does for a collector
without the key. The histogram therefore says how long the exporter took to
answer, which is what a `scrape_timeout` is set against:

```promql
histogram_quantile(0.99,
  sum by (collector, le) (rate(http_exporter_probe_duration_seconds_bucket{kind="probe"}[5m])))
  > 8
```

A static target's scrapes are observed separately, under `kind="static"`,
from the scrape's start until its result is ready. They run on the static
target file's schedule, not Prometheus', and a quantile of both would
describe neither. A collector has its `kind="static"` series only while a
static target of the file in force names it. It has its `kind="probe"`
series from the moment it is configured, empty until its first probe. The
histogram is never labelled by target, which a probe names: a series for
every address asked for would have no bound.

The buckets are those of the
[scrape-time histogram](#scrape-time-histograms): 5 ms, 10 ms, 25 ms,
50 ms, 100 ms, 250 ms, 500 ms, 1 s, 2.5 s, 5 s, 10 s, 30 s and 60 s, from a
fast local endpoint to the longest scrape that a Prometheus timeout allows.
The protobuf answer has the same [native buckets](#native-histograms) and
the same [exemplars](#exemplars). A debug run is never observed. Each series
counts from the same time as its collector's counters
([Created timestamps](#created-timestamps)).

## Build information

<!-- request-types: default -->
```text
http_exporter_build_info{goversion="go1.26.0",request_types="dns,graphite,grpc,http,icmp,kubernetes,ldap,localfile,ntp,redis,s3file,snmp,sql,sshexec,sshfile,tcp,tlscert",revision="4c1f2e9…",sql_drivers="mysql,postgres,sqlserver",version="v1.4.0"} 1
```
<!-- /request-types -->

As every Prometheus exporter does, one series with value `1` carries the
build as labels:

- the version;
- the git revision, with `-modified` when built from a changed checkout. For
  a build without git, such as the image's, it is the one that
  `-ldflags "-X main.revision=<commit>"` sets, which the image's `REVISION`
  build argument passes and the release workflow sets to the tag's commit;
  otherwise it is `unknown`;
- the Go version;
- the [request types](CONFIGURATION.md#request-types) built in;
- the `sql` type's [database drivers](SQL.md#building-with-more-drivers), a
  label left out in a build without the type.

`--version` prints the same. The version is the one that a release build
sets with `-ldflags "-X main.version=1.4.0"`, otherwise the module version
that Go stamps, or `(devel)` for a local build. Join it onto other series to
see which build produced them:

```promql
up * on (instance) group_left (version) http_exporter_build_info
```

## Static targets

| Family | Type | Meaning |
| --- | --- | --- |
| `http_exporter_static_targets` | gauge | [Static targets](STATIC-TARGETS.md) in force: those the static target file writes and those its `discovered_targets` found; 0 without one. |
| `http_exporter_static_targets_exported_via_otlp` | gauge | Those of them with `export_via_otlp`, also delivered over OTLP. |

A static target's scrapes are counted in its collector's families above, as
probes are, and the time they take in
`http_exporter_static_targets_scrape_seconds_total` ([Autoscaling](#autoscaling)). Each target's own health, `http_exporter_target_up` and
`http_exporter_target_scrape_duration_seconds`, and whether its last scrape
read all it was to, are served with its results on
the [static targets endpoint](STATIC-TARGETS.md#the-static-targets-endpoint),
not here.

## Discovered static targets

The sources of the static target file's `discovered_targets`
([Discovering targets](STATIC-TARGETS.md#discovering-targets)),
by `entry`, the entry's name, and `source`, the source's:

| Family | Type | Meaning |
| --- | --- | --- |
| `http_exporter_discovery_targets` | gauge | Targets the source's last answer gave. |
| `http_exporter_discovery_refreshes_total` | counter | Lookups of the source, by `result`: `success` or `failure`. |
| `http_exporter_discovery_last_success_timestamp_seconds` | gauge | When the source last answered, in seconds since the Unix epoch; `0` for one that never has. |

A source that keeps failing keeps its last answer's targets in force. Alert
on one that has not answered for a while:

```promql
time() - http_exporter_discovery_last_success_timestamp_seconds > 600
```

In a build with the [discovery rules](DISCOVERY-RULES.md), the static
target file's observers and rules have families of their own:
`http_exporter_observer_endpoints`, `http_exporter_observer_refreshes_total`
and `http_exporter_observer_last_success_timestamp_seconds`, by `observer`,
and `http_exporter_rule_endpoints_matched`, `http_exporter_rule_targets`,
`http_exporter_rule_endpoints_skipped` and `http_exporter_rule_errors_total`,
by `rule` ([Metrics](DISCOVERY-RULES.md#metrics)).

## Rate limits per host

| Family | Type | Meaning |
| --- | --- | --- |
| `http_exporter_host_rate_limit_waits_total` | counter | Labelled `rule`, the `name` of an entry of [`rate_limits`](REQUESTS-PAGINATION.md#rate-limits-per-host): the `http`, `graphite`, `jmx` and `gcpmonitoring` requests of every collector together — each attempt, page, redirect and login request counted — that waited for their turn under the entry before they were sent, but not those of a debug run's. |
| `http_exporter_host_rate_limit_refused_total` | counter | Labelled `rule`: the requests the entry refused before they were sent, their turn coming at or past their deadline; each failed its scrape. |

An entry's bucket is the exporter's, shared by every collector, so the
families have no `collector` label: which collectors used the turns up shows
in their own scrapes' failures and durations. Every entry in force has its
two series from zero, so a rate works from the start; an entry a reload
removes has none, and one a reload changes keeps its counts. A request that
waited under its collector's own `request.rate_limit` as well is counted in
both its collector's `http_exporter_rate_limit_waits_total` and here. They
are exported over [OTLP](OTLP.md) as every other self-metric.

## Secret stores

| Family | Type | Meaning |
| --- | --- | --- |
| `http_exporter_secret_store_requests_total` | counter | Labelled `store`, the `name` of an entry of [`secret_stores`](AUTHENTICATION.md#secret-stores): the requests made to the store for a secret, which are the reads its cache did not answer. |
| `http_exporter_secret_store_failures_total` | counter | Labelled `store`: the requests that failed, the store unreachable, refusing the exporter, or without the secret. |
| `http_exporter_secret_store_stale_reads_total` | counter | Labelled `store`: the credentials read from a secret older than `cache_ttl` because the store could not be asked again, or did not answer within a second. An increase says the store is down or slow and scrapes run on what was read before, for `max_stale` at most. |
| `http_exporter_secret_store_secrets` | gauge | Labelled `store`: the secrets the store keeps in memory now, those it has read and a credential may still be read from, within `cache_ttl` and `max_stale` of the reading. |
| `http_exporter_secret_store_bytes` | gauge | Labelled `store`: about how many bytes of memory the secrets the store holds take, those no longer of use and not yet dropped included. Sum it over the stores for what all of them take. |

A store is the exporter's, read by any collector, so the families have no
`collector` label: a scrape that failed for a credential it could not read
shows in its own collector's failures. Every entry of `secret_stores` in
force has its series from zero; one a reload removes has none, and one it
changes keeps its counts and reads its secrets again. A rate of
`http_exporter_secret_store_failures_total` says a store is failing now,
and of `http_exporter_secret_store_stale_reads_total` that scrapes are
running on what was read before, which `max_stale` ends:

```promql
rate(http_exporter_secret_store_stale_reads_total[5m]) > 0
```

## Configuration reloads

A reload that is rejected — an invalid file, a duplicate collector name, a
pre-script that stops producing `data` — leaves the last valid configuration
running and logs why, once. These series keep saying so, under the names
Prometheus uses for its own configuration:

```text
http_exporter_config_last_reload_successful{file="config"} 0
http_exporter_config_last_reload_success_timestamp_seconds{file="config"} 1.7901e+09
http_exporter_config_reloads_total{file="config",result="success"} 4
http_exporter_config_reloads_total{file="config",result="failure"} 1
```

`file="config"` is the configuration with its
[collector files](CONFIGURATION-FILES.md#collector-files); `file="static_targets"`
is the [static target file](STATIC-TARGETS.md), reported only when there is
one.

- Loading at startup counts as a success. The counter counts the reloads
  after it, whatever triggered them: the watch, `SIGHUP` or
  [`POST /-/reload`](RUNNING.md#reloading-on-demand).
- With the watch on, a change to a
  [descriptor file](RUNNING.md#descriptor-files) of a grpc collector
  is a reload too, although no configuration file changed. A descriptor file
  that no longer has the collector's method, or no longer takes its
  message, turns the series to `0` at the next tick.
- A file rejected because it could not be read is tried at every tick until
  it can be
  ([Watching the configuration](RUNNING.md#watching-the-configuration)).
  A try that fails in the same way as the last one is not counted again.

Alert on a change that did not take:

```promql
http_exporter_config_last_reload_successful == 0
```

## OTLP export status

With [OTLP export](OTLP.md) enabled, these say how it is going. They are
exported over OTLP too, so the backend hears about failed exports from the
next one that gets through, and are scraped from the self-metrics path whatever
happens to OTLP:

| Metric | Type | Meaning |
| --- | --- | --- |
| `http_exporter_otlp_exports_total{result}` | counter | Exports, by `result`: `success` or `failure`. An export is one delivery of everything pending, however many requests it is sent in (`otlp.batch_max_size`, `otlp.batch_max_bytes`); a retried export that got through is one success, and one of which the endpoint refused a request is a failure. |
| `http_exporter_otlp_export_retries_total` | counter | Attempts repeated after a network error, `429`, `502`, `503` or `504`. |
| `http_exporter_otlp_points_sent_total` | counter | Data points the endpoint accepted: those of the requests it took, less those it rejected in a `partialSuccess`. |
| `http_exporter_otlp_points_dropped_total` | counter | Data points given up on: refused by the endpoint with an answer that is not retried, rejected by an export the endpoint accepted (its `partialSuccess`), the oldest waiting past `otlp.max_pending_points`, or those of the last export before exiting when it failed. Data points of an earlier export that ran out of retries are kept for the next and not counted until then. |
| `http_exporter_otlp_export_duration_seconds` | gauge | Duration of the most recent export, all its requests and retries included. |
| `http_exporter_otlp_last_export_success_timestamp_seconds` | gauge | Unix time of the last export that got through; `0` before the first. |

```promql
rate(http_exporter_otlp_exports_total{result="failure"}[15m]) > 0
```

With [`otlp.logs`](OTLP.md#the-exporters-own-log) on as well, these say how
the export of the exporter's own log is going; they are absent while it is
off:

| Metric | Type | Meaning |
| --- | --- | --- |
| `http_exporter_otlp_log_exports_total{result}` | counter | Log exports, by `result`: `success` or `failure`. An export is one delivery of the records waiting, however many requests it is sent in; an interval with no record waiting makes none. One of which the endpoint refused a request, or that ran out of retries, is a failure. |
| `http_exporter_otlp_log_records_sent_total` | counter | Log records the endpoint accepted: those of the requests it took, less those it rejected in a `partialSuccess`. |
| `http_exporter_otlp_log_records_dropped_total` | counter | Log records given up on: a line that found `otlp.logs.max_pending_records` waiting, or the oldest past it after a failed export; records of a request the endpoint refused with an answer that is not retried, or rejected in a `partialSuccess`; and those of the last export before exiting when it failed. Records of an export that ran out of retries are kept for the next and not counted until then. |

```promql
# The exporter's own log is being lost.
rate(http_exporter_otlp_log_records_dropped_total[15m]) > 0
```

With [`otlp.traces`](OTLP.md#traces-of-slow-requests) on as well, these say
how the export of the traces of slow and failed probes and scrapes is going;
they are absent while it is off:

| Metric | Type | Meaning |
| --- | --- | --- |
| `http_exporter_otlp_trace_exports_total{result}` | counter | Trace exports, by `result`: `success` or `failure`. An export is one delivery of the spans waiting, however many requests it is sent in; an interval with no span waiting makes none. One of which the endpoint refused a request, or that ran out of retries, is a failure. |
| `http_exporter_otlp_spans_sent_total` | counter | Spans the endpoint accepted: those of the requests it took, less those it rejected in a `partialSuccess`. |
| `http_exporter_otlp_spans_dropped_total` | counter | Spans given up on: those of a trace that found no room for all of its spans under `otlp.traces.max_pending_spans`, dropped whole, or the oldest past it after a failed export; spans of a request the endpoint refused with an answer that is not retried, or rejected in a `partialSuccess`; and those of the last export before exiting when it failed. Spans of an export that ran out of retries are kept for the next and not counted until then. |
| `http_exporter_otlp_traces_kept_total{reason}` | counter | Whole traces, not spans, the rules of `otlp.traces` kept and `otlp.traces.max_per_second` let through to the queue, by the rule that kept them, as `sampling.reason` names it: `slow`, `error`, `parent` or `ratio` ([Which traces are exported](OTLP.md#which-traces-are-exported)). A trace kept that then finds no room in the queue is counted here and as `queue` below. |
| `http_exporter_otlp_traces_dropped_total{reason}` | counter | Whole traces dropped, by `reason`: `not_sampled`, kept by no rule; `rate`, kept and over `otlp.traces.max_per_second`; `queue`, kept and with no room under `otlp.traces.max_pending_spans`, when queued or the oldest when a failed export put its spans back. Their spans are in `http_exporter_otlp_spans_dropped_total` too where they were queued, `not_sampled` and `rate` traces never were. |

```promql
# Traces of slow probes are being lost.
rate(http_exporter_otlp_spans_dropped_total[15m]) > 0
# The rate cap is dropping traces the rules kept.
rate(http_exporter_otlp_traces_dropped_total{reason="rate"}[15m]) > 0
```

## Target allocator

An exporter in [allocator mode](CONFIGURATION-FILES.md#configuration-from-the-target-allocator)
says how it keeps up with the allocator; one outside it has none of these:

| Metric | Type | Meaning |
| --- | --- | --- |
| `http_exporter_allocator_generation_info{generation}` | gauge | `1`, with the generation of the bundle whose configuration is in force, named from the moment that configuration answers probes; absent before the first. |
| `http_exporter_allocator_last_sync_timestamp_seconds` | gauge | Unix time the exporter last heard from the allocator which bundle is its own, unchanged or new; `0` before the first. |
| `http_exporter_allocator_sync_errors_total{stage}` | counter | Failed exchanges with the allocator, by `stage`: `heartbeat` (one per instance of the allocator that did not take it), `fetch` (the bundle request), `write` (into the cache directory) or `views` (what the leader's [chained collectors' and Google Cloud's pages](ALLOCATOR-RESULTS.md#chained-collectors-and-google-cloud) show of this exporter), each from zero. |
| `http_exporter_allocator_bundle_refused_total` | counter | Bundles the exporter would not load; the bundle in force stays. |
| `http_exporter_allocator_missing_request_type{request_type}` | gauge | `1` for each request type of the allocator's collectors this build lacks, which keeps the exporter out of the members ([ALLOCATOR.md](ALLOCATOR.md#members-and-allocation)); absent while it lacks none. An exporter kept out before it has ever had a bundle answers `503` on the self-metrics path, so it shows in the allocator's `pue_allocator_members_missing_request_types` alone. |
| `http_exporter_allocator_required_version{version}` | gauge | `1`, with the allocator's version, while the allocator keeps this exporter, of another version, out of the members under `--members.same-version` ([ALLOCATOR.md](ALLOCATOR.md#exporters-of-another-version)); absent otherwise. |

The allocator's own metrics, `pue_allocator_*` with its `go_` and
`process_` series, come in groups of their own, which its
`--self-metrics.file` switches ([ALLOCATOR.md](ALLOCATOR.md#metrics)).

The reloads of the bundle's files are counted in the
[configuration reload](#configuration-reloads) series too; an exporter that
started without a bundle has none of those until the first is in force.

```promql
increase(http_exporter_allocator_bundle_refused_total[15m]) > 0
http_exporter_allocator_missing_request_type == 1
http_exporter_allocator_required_version == 1
time() - http_exporter_allocator_last_sync_timestamp_seconds > 120
```

## Autoscaling

Two counters say how busy a replica is, so that a HorizontalPodAutoscaler
can scale the exporter on them instead of on CPU. Each is one series for the
whole exporter, with no `collector` or target label, so it costs the same
however many targets there are. Both are there from the start at `0`,
whether or not the exporter has static targets or is probed:

| Metric | Type | Meaning |
| --- | --- | --- |
| `http_exporter_static_targets_scrape_seconds_total` | counter | Seconds spent on static target scrapes, each from its start to its end, waiting for a slot under `max_concurrent_probes` or `--probe.max-concurrent` included, a scrape answered from the cache or a reload made another target's too; not one the shutdown cut short. |
| `http_exporter_probes_seconds_total` | counter | Seconds spent serving probes, each from its start to its answer being ready, the probes counted in `http_exporter_scrapes_total`: a cache hit, a probe that [shared](#shared-probes) another's trip and one a limit turned away too; not a refused request, such as one with no collector, nor a [debug probe](DEBUGGING.md#debug-probes). |

Each scrape or probe adds the time that it took when it ends: the time that
its collector's `http_exporter_scrape_duration_seconds` reports. Their rate
is seconds of work per second, which is the average number of static target
scrapes and probes in progress over the window. A gauge such as
`http_exporter_trips_in_flight` only samples that at the moment it is
scraped. Added up, they are the load of one replica:

```promql
sum by (pod) (rate(http_exporter_static_targets_scrape_seconds_total[2m]))
  + sum by (pod) (rate(http_exporter_probes_seconds_total[2m]))
```

A value of 3 means three scrapes or probes in progress on average. Probes
spread over the replicas through the Service, and with the
[target allocator](ALLOCATOR.md) so do static targets, each replica scraping
its share, so adding replicas brings each one's load down. Without the
allocator, every replica scrapes every static target, and its static target
load does not fall as replicas are added, so the chart refuses to autoscale
one (see the
[chart README](../charts/prometheus-universal-exporter/README.md#autoscaling)).

In allocator mode `http_exporter_static_targets` is the replica's share of
the static targets, those it keeps draining included, and the allocator's
`pue_allocator_targets{kind="static"}` and
`pue_allocator_targets_per_member{kind="static"}` are the count across
replicas and its average per member ([Metrics](ALLOCATOR.md#metrics)). Only
the allocator's leader reports them, and a follower does not
([Leader-only metrics](ALLOCATOR.md#leader-only-metrics)), so there is one
series of each. A query takes their `max` all the same: it reads on as one
series across a change of leader, when the series move to another pod.

### Pods metrics from prometheus-adapter

A HorizontalPodAutoscaler reads a Pods metric from the custom metrics API,
which [prometheus-adapter](https://github.com/kubernetes-sigs/prometheus-adapter)
serves from Prometheus. Prometheus must scrape the self-metrics of every pod,
with `namespace` and `pod` labels, as the chart's self-metrics monitor does.
These rules, in the prometheus-adapter chart's `rules.custom`, serve the load
above as `http_exporter_busy` and the static targets of each pod as
`http_exporter_static_targets`, the names the exporter chart's
`autoscaling.busyMetric` and `autoscaling.staticTargetsMetric` default to:

```yaml
rules:
  custom:
    - seriesQuery: 'http_exporter_probes_seconds_total{namespace!="",pod!=""}'
      resources:
        overrides:
          namespace: {resource: namespace}
          pod: {resource: pod}
      name:
        matches: "^.*$"
        as: http_exporter_busy
      metricsQuery: |
        sum by (<<.GroupBy>>) (rate(http_exporter_static_targets_scrape_seconds_total{<<.LabelMatchers>>}[2m]))
          + sum by (<<.GroupBy>>) (rate(http_exporter_probes_seconds_total{<<.LabelMatchers>>}[2m]))
    - seriesQuery: 'http_exporter_static_targets{namespace!="",pod!=""}'
      resources:
        overrides:
          namespace: {resource: namespace}
          pod: {resource: pod}
      name:
        matches: "^.*$"
        as: http_exporter_static_targets
      metricsQuery: sum by (<<.GroupBy>>) (<<.Series>>{<<.LabelMatchers>>})
```

The window, `2m`, should hold at least four scrapes of the self-metrics, so
that a missed scrape does not leave a rate without two samples. Then the
exporter chart scales on them:

```yaml
allocator:
  enabled: true            # the chart autoscales only with the allocator
autoscaling:
  enabled: true
  minReplicas: 2
  maxReplicas: 10
  targetCPUUtilizationPercentage: null
  # Three probes and static target scrapes in progress per pod on average.
  targetBusy: 3
  # 200 static targets per pod.
  targetStaticTargetsPerPod: 200
```

The autoscaler runs as many pods as bring the average of each metric down to
its target, the most that any metric asks for: with 1,000 static targets and
`targetStaticTargetsPerPod: 200`, five. Keep `targetBusy` well below
`server.probeMaxConcurrent`, 64 by default, since a pod at its limit turns
probes away rather than getting busier. A new pod reports no static targets
until the allocator's member list has taken it in, after `--members.settle`, which
lowers the average meanwhile; Kubernetes' default scale-down stabilization
window, five minutes, outlasts that, and a shorter one in
`behavior.scaleDown` should too.

The allocator's own count can be an External metric instead, which does not
depend on the replicas having caught up with the allocator. This rule, in the
prometheus-adapter chart's `rules.external`, serves it as
`allocator_static_targets`, one series per namespace however many
allocator instances report it, since it takes their `max`:

```yaml
rules:
  external:
    - seriesQuery: 'pue_allocator_targets{namespace!=""}'
      resources:
        overrides:
          namespace: {resource: namespace}
      name:
        matches: "^.*$"
        as: allocator_static_targets
      metricsQuery: max by (<<.GroupBy>>) (<<.Series>>{<<.LabelMatchers>>,kind="static"})
```

Put it under `autoscaling.metrics` with `target.type: AverageValue`, which
the autoscaler divides by the replica count itself. With several releases in
a namespace, its `selector` picks the release's allocator by its `service`
label, which the matchers then carry:

```yaml
autoscaling:
  metrics:
    - type: External
      external:
        metric:
          name: allocator_static_targets
          selector:
            matchLabels:
              service: exporter-prometheus-universal-exporter-allocator
        target:
          type: AverageValue
          averageValue: "200"
```

### KEDA

[KEDA](https://keda.sh) queries Prometheus itself, without an adapter. The
chart renders its ScaledObject with `autoscaling.type: keda`, from the same
`targetBusy` and `targetStaticTargetsPerPod`
([Scaling with KEDA](../charts/prometheus-universal-exporter/README.md#scaling-with-keda)):

```yaml
allocator:
  enabled: true
autoscaling:
  enabled: true
  type: keda
  minReplicas: 2
  maxReplicas: 10
  targetCPUUtilizationPercentage: null
  targetBusy: 3
  targetStaticTargetsPerPod: 200
  keda:
    prometheusAddress: http://prometheus-operated.monitoring.svc:9090
```

For an exporter that the chart does not run, these are the two triggers. The
first query is the load of every pod together, which the autoscaler divides
by the `threshold` to find the replica count. The second takes the `max` of
the allocator instances' series: KEDA wants one value, and fails on a query
that answers one series per instance. `ignoreNullValues: "false"` keeps the
replica count when Prometheus has no answer, which KEDA otherwise reads as
`0`.

```yaml
apiVersion: keda.sh/v1alpha1
kind: ScaledObject
metadata:
  name: exporter
  namespace: monitoring
spec:
  scaleTargetRef:
    name: exporter
  minReplicaCount: 2
  maxReplicaCount: 10
  triggers:
    - type: prometheus
      metadata:
        serverAddress: http://prometheus-operated.monitoring.svc:9090
        query: |
          sum(rate(http_exporter_static_targets_scrape_seconds_total{namespace="monitoring",pod=~"exporter-[a-z0-9]+-[a-z0-9]{5}"}[2m]))
            + sum(rate(http_exporter_probes_seconds_total{namespace="monitoring",pod=~"exporter-[a-z0-9]+-[a-z0-9]{5}"}[2m]))
        threshold: "3"
        ignoreNullValues: "false"
    - type: prometheus
      metadata:
        serverAddress: http://prometheus-operated.monitoring.svc:9090
        query: |
          max(pue_allocator_targets{kind="static",namespace="monitoring",service="exporter-allocator"})
        threshold: "200"
        ignoreNullValues: "false"
```

## Shared probes

`http_exporter_probes_coalesced_total{collector="..."}` counts the probes
that were answered by sharing an identical probe already in flight, instead
of going to the target themselves (see
[Identical probes share one request](RUNNING.md#identical-probes-share-one-request)).
With several Prometheus replicas, it is normal for it to be roughly
`(replicas - 1) / replicas` of `http_exporter_scrapes_total`.

The trip to the target itself (its status, bytes, decode and transform
counters) is counted once. It belongs to none of the probes sharing it: in
the [per-request series](#per-request-self-metrics), it is
counted on the request whichever probe started it, even when that probe's
caller went away and the trip answered the others.

## Debug runs

| Family | Type | Meaning |
| --- | --- | --- |
| `http_exporter_debug_runs_total` | counter | Runs of the [debugging](DEBUGGING.md#debugging-collectors) engine, by `kind` — `probe` for `/probe?...&debug=true`, `static` for `/static-targets?debug=<name>`, `page` for the [Collectors page](DEBUGGING.md#debugging-on-the-collectors-page) — and `result`: `success` (the trip went through whole), `failure` (it ran, or was taken and could not run — a trip slot or the page's 4 runs taken — and did not go through whole: a stage failed or carried on) or `invalid` (it was refused before it ran: a wrong parameter, collector, target name or run, or a source the level does not allow). Present only with `web.ui.debug` at `edit` or `full`, with the kinds the level serves: `page` alone at `edit`, all three at `full`. |

A debug probe that `web.ui.debug` does not allow, or whose `debug` value is not
a boolean, is not counted: it is no run. A run counts in nothing else here,
in no collector's families, but for the [Python worker
series](#python-workers) of a configured collector's script. A run that
fetches a target holds a trip slot of the collector it fetches through while
it runs, as a [debug probe](DEBUGGING.md#debug-probes) does, which
`http_exporter_probes_in_flight` and `http_exporter_trips_in_flight` show.

## Answer sizes

The answers of `/probe`, the self-metrics path and the static targets path are
gzipped for a client that accepts it, at `--web.gzip-level`
([Endpoints](ENDPOINTS.md)). Two counters, labelled `endpoint`, add up their
bytes, before and after compression, in the `answers` [group](#groups), off by default:

```text
http_exporter_answer_bytes_total{endpoint="probe"} 1.2741984e+07
http_exporter_answer_bytes_total{endpoint="self_metrics"} 7.15392e+06
http_exporter_answer_bytes_total{endpoint="static_targets"} 0
http_exporter_answer_sent_bytes_total{endpoint="probe"} 1.402386e+06
http_exporter_answer_sent_bytes_total{endpoint="self_metrics"} 913408
http_exporter_answer_sent_bytes_total{endpoint="static_targets"} 0
```

Every answer is counted, an error or a refusal as much as an exposition, and
what is counted is what was written: when a client goes away in the middle
of an answer, the bytes written until then.

- An answer sent uncompressed adds the same to both counters. That is an
  answer at `--web.gzip-level=0`, to a client that does not accept gzip, to
  a `HEAD` (whose body `net/http` then leaves out), or with a `204` or
  `304`.
- A compressed answer adds gzip's own header and trailer to the bytes sent,
  so one with a status and no body adds a few bytes sent and none written.
- An answer is counted when it is done, so the self-metrics show the bytes
  of their own answers from the next one on.
- Counting costs an answer no allocation: the writer that counts an
  uncompressed answer is reused from one answer to the next, and a
  compressed answer is counted in the writer that compresses it.
- All three series of each counter are there from the start, at `0`, even
  without static targets, so a rate can be taken from the first scrape.

What compression saves, by endpoint:

```promql
1 - rate(http_exporter_answer_sent_bytes_total[5m]) / rate(http_exporter_answer_bytes_total[5m])
```

The level they were compressed at is published with them
([answer compression](#answer-compression)).

## Resource metrics

The exporter publishes the familiar `go_` and `process_` series describing its
own CPU and memory, under the names every Go dashboard already uses. They are
on by default, the `runtime` [group](#groups); this switches them off:

```yaml
web:
  self_metrics:
    groups:
      runtime: false
```

```text
go_goroutines 7
go_threads 8
go_info{version="go1.27.0"} 1
go_memstats_heap_inuse_bytes 1.589248e+06
go_memstats_alloc_bytes_total 767904
go_gc_duration_seconds{quantile="0.5"} 0.000412
go_gc_duration_seconds_sum 0.0021
go_gc_duration_seconds_count 3
go_cpu_classes_user_cpu_seconds_total 0.27687507
process_cpu_seconds_total 0.31
process_resident_memory_bytes 1.3389824e+07
process_open_fds 8
```

The names, types and help texts match what `prometheus/client_golang`
publishes, so an existing dashboard or alert works unchanged; that is the
whole point of the prefix. The numbers come from the standard library
instead of from a client library: this exporter renders its own exposition
and keeps no registry, so pulling one in to gather these would add a
dependency and an adapter for nothing.

Reading them never stops the world. The memory statistics come from
`runtime/metrics`, all in one read per scrape, and the collection pauses from
`runtime/debug.ReadGCStats`. Neither pauses the program the way
`runtime.ReadMemStats` does, which is why these were off by default while the
exporter used it.

### What you get

| Series | Type | Source |
| --- | --- | --- |
| `go_info` | gauge | `runtime.Version()`, as the `version` label |
| `go_goroutines` | gauge | `runtime.NumGoroutine()` |
| `go_threads` | gauge | the `threadcreate` profile |
| `go_sched_gomaxprocs_threads` | gauge | `runtime.GOMAXPROCS(0)` |
| `go_memstats_alloc_bytes` | gauge | `/memory/classes/heap/objects:bytes` |
| `go_memstats_alloc_bytes_total` | counter | `/gc/heap/allocs:bytes` |
| `go_memstats_sys_bytes` | gauge | `/memory/classes/total:bytes` |
| `go_memstats_mallocs_total` | counter | `/gc/heap/allocs:objects` + `/gc/heap/tiny/allocs:objects` |
| `go_memstats_frees_total` | counter | `/gc/heap/frees:objects` + `/gc/heap/tiny/allocs:objects` |
| `go_memstats_heap_alloc_bytes` | gauge | `/memory/classes/heap/objects:bytes` |
| `go_memstats_heap_sys_bytes` | gauge | heap `objects` + `unused` + `free` + `released` |
| `go_memstats_heap_idle_bytes` | gauge | heap `free` + `released` |
| `go_memstats_heap_inuse_bytes` | gauge | heap `objects` + `unused` |
| `go_memstats_heap_released_bytes` | gauge | `/memory/classes/heap/released:bytes` |
| `go_memstats_heap_objects` | gauge | `/gc/heap/objects:objects` |
| `go_memstats_stack_inuse_bytes` | gauge | `/memory/classes/heap/stacks:bytes` |
| `go_memstats_stack_sys_bytes` | gauge | `/memory/classes/heap/stacks:bytes` + `/memory/classes/os-stacks:bytes` |
| `go_memstats_gc_sys_bytes` | gauge | `/memory/classes/metadata/other:bytes` |
| `go_memstats_other_sys_bytes` | gauge | `/memory/classes/other:bytes` |
| `go_memstats_next_gc_bytes` | gauge | `/gc/heap/goal:bytes` |
| `go_memstats_last_gc_time_seconds` | gauge | `ReadGCStats`, 0 before the first collection |
| `go_gc_duration_seconds` | summary | `ReadGCStats`: the quantiles 0, 0.25, 0.5, 0.75 and 1 of the last 256 pauses, the total pause as `_sum` and the number of collections as `_count` |
| `go_cpu_classes_total_cpu_seconds_total` | counter | `/cpu/classes/total:cpu-seconds` |
| `go_cpu_classes_user_cpu_seconds_total` | counter | `/cpu/classes/user:cpu-seconds` |
| `go_cpu_classes_idle_cpu_seconds_total` | counter | `/cpu/classes/idle:cpu-seconds` |
| `go_cpu_classes_gc_total_cpu_seconds_total` | counter | `/cpu/classes/gc/total:cpu-seconds` |
| `go_cpu_classes_scavenge_total_cpu_seconds_total` | counter | `/cpu/classes/scavenge/total:cpu-seconds` |
| `process_cpu_seconds_total` | counter | `/proc/self/stat`, user and system time |
| `process_virtual_memory_bytes` | gauge | `/proc/self/stat` |
| `process_resident_memory_bytes` | gauge | `/proc/self/stat` |
| `process_open_fds` | gauge | the entries of `/proc/self/fd` |
| `process_start_time_seconds` | gauge | `/proc/self/stat` and the boot time in `/proc/stat` |

The `go_memstats_*` values are worked out from the `runtime/metrics` memory
classes the way client_golang's Go collector does for Go 1.17 and later, so
they agree with what a client_golang program would publish.

- Mallocs and frees both count the tiny allocations, as `runtime.MemStats`
  does, so that their difference stays the number of live objects.
- `go_memstats_gc_sys_bytes` is the garbage collector's metadata other than
  the span and cache structures.
- `go_memstats_other_sys_bytes` is the runtime's other allocations without
  the profiling buckets.

client_golang counts those separately, as `go_memstats_mspan_*`,
`go_memstats_mcache_*` and `go_memstats_buck_hash_sys_bytes`, which this
exporter does not publish.

The `runtime/metrics` sources are asked for by name. A Go release that
renames or drops one makes every series built from it disappear, instead of
publishing a zero or a sum with a part missing, so what you see is what the
runtime that the binary was built with actually offers.

The `go_` series are published on every platform the exporter builds for. The
`process_*` series are the operating system's view, read from `/proc`. They
appear on Linux — where the container runs — and are simply absent elsewhere.
They are deliberately not synthesised from runtime numbers on other platforms:
`process_cpu_seconds_total` is real CPU time the process consumed, while
`go_cpu_classes_total_cpu_seconds_total` is GOMAXPROCS multiplied by wall time
and includes idle. Publishing one under the other's name would be wrong in a way
that only shows up when somebody trusts the graph.

Like every group, this is configuration rather than a flag, so a reload turns
it on and off.

## Per-request self-metrics

By default the exporter's own metrics are per collector. The `per_request`
[group](#groups) republishes every one of them broken down by the request
that produced it, labelled with `collector`, `http_method` and `url`:

```yaml
web:
  self_metrics:
    groups:
      per_request: true
```

```text
http_exporter_scrapes_total{collector="app_json"} 2
http_exporter_scrapes_total{collector="app_json",http_method="GET",url="http://api.example:8080/api/status"} 1
http_exporter_scrape_http_status_code{collector="app_json",http_method="GET",url="http://api.example:8080/api/status"} 200
http_exporter_scrape_duration_seconds{collector="app_json",http_method="GET",url="http://api.example:8080/api/status"} 0.0142
http_exporter_request_last_scrape_timestamp_seconds{collector="app_json",http_method="GET",url="http://api.example:8080/api/status"} 1.7896896e+09
```

The per-collector series stay exactly as they were, so dashboards built on them
keep working; the labelled series are published alongside. Both shapes share a
metric name, so constrain the label when you query one of them:

```promql
http_exporter_scrapes_total{http_method=""}   # per collector
http_exporter_scrapes_total{http_method!=""}  # per request
```

Everything in the self-metric set is republished except
`http_exporter_cache_entries`, which counts what a collector's response cache
holds and belongs to no single request, and
`http_exporter_targets_backing_off`, which counts the collector's targets. `http_exporter_request_last_scrape_timestamp_seconds`
is the one series that exists only per request: the per-collector view has
no timestamp of its own. Status codes carry `0` when the request failed before a
response arrived, so a transport failure is distinguishable from an HTTP error.

The two views are raised through the same code path, so a counter is never
raised on one and not on the other; a test checks that. A collector's total
is the sum of its tracked requests' counts and of what started no tracked
request:

- a probe that the collector's `allowed_targets` or `denied_targets`
  refused;
- a probe whose caller went away before it was answered;
- a trip to the target cancelled because every probe waiting for it had
  gone;
- a probe past the limit below.

A request that has since expired also takes its share with it.

A trip that [identical probes share](#shared-probes) is counted on the
request when it ends, not with the probe that happened to start it. When
that probe's caller goes away and the trip goes on to answer the others,
everything that the trip counted (the cache miss, the target's status and
bytes, the decode, transform and error counters, the series emitted, the
time of the scrape) is on the request that those probes are counted on,
once. The request's counters then differ from the collector's only by the
probe that left, in `http_exporter_scrapes_total`. A request already tracked
when a probe arrives counts that probe and its trip, whatever becomes of
them; only a request not tracked yet waits for a trip to end with an answer.

Static targets are recorded the same way, and because their requests are
fully described by the target file they are listed from startup with zero
counters and a zero timestamp, before their first collection. A `/probe` request
cannot be listed in advance — its URL comes from the probe's own `target`
parameter — so it appears the first time that probe is served. Until then the
exporter reports an empty set rather than nothing at all:

```text
http_exporter_request_series_tracked 0
http_exporter_request_series_capped 0
```

A response served from the collector response cache is not a scrape: no request
reaches the target, so the last-scrape timestamp and status keep describing the
scrape that filled the cache. The cache hit itself is counted, on the collector
and on the request alike.

The `url` label carries only the scheme, host and path. Userinfo credentials
and the whole query string are dropped, because `request.query` or a probe
parameter can carry a token or a tenant identifier, and a metric label is
stored by Prometheus and handed to anything federating from it. The label is
built from the same resolution that the real request uses, so it can never
describe a different URL from the one fetched, with one deliberate
exception: a [path parameter](REQUESTS-PATH-PARAMETERS.md#path-parameters) appears as its
placeholder, `/api/{{param_tenant}}/status`, instead of its value. That is
for the same reason that the query string is dropped, and because one series
per tenant would be unbounded.

A [`localfile`](LOCALFILE.md#errors-and-self-metrics) collector's reads carry
the file's `file://` URL, with placeholders kept the same way, and
`http_method="READ"`. The path in it is escaped as a URL's is, as it is for
the `sshfile`, `s3file` and `sql` URLs below: a space in a file's name is
`%20`, and a `?` or a `#` in it stays part of the path, as `%3F` and `%23`.

An [`sshfile`](SSHFILE.md#errors-and-self-metrics) collector's reads carry
`sftp://host:port/` and the file's path on the host, placeholders kept the
same way, and `http_method="READ"`.

A [`sql`](SQL.md#errors-and-self-metrics) collector's statements carry
`driver://host:port/` and the database, placeholders kept the same way, and
`http_method="QUERY"`; the statement and the bound values are left out, as a
query string is.

A [`grpc`](GRPC.md#self-metrics) collector's calls carry
`grpc://host:port/package.Service/Method`, `grpcs://` over TLS, and
`http_method="POST"`, which is what gRPC sends over HTTP/2; the message and
metadata are left out, as a query string is.

A [`redis`](REDIS.md#errors-and-self-metrics) collector's scrapes carry
`redis://host:port/db` (`rediss://` over TLS), and `http_method="INFO"` when
the scrape sends INFO alone, `http_method="COMMANDS"` when it sends the
collector's commands alone, and `http_method="INFO+COMMANDS"` when it sends
the INFOs of `info_sections` and the commands. The commands and their
arguments are left out, as a query string is.

A [`tcp`](TCP.md#errors-and-self-metrics) collector's scrapes carry
`tcp://host:port`, `tls://` over TLS, and `http_method="SEND"` when the
collector writes `send`, `http_method="READ"` when it only reads; what it
sends is left out, as a query string is.

An [`ldap`](LDAP.md#errors-and-self-metrics) collector's scrapes carry
`ldap://host:port`, `ldaps://` for TLS from the start, and
`http_method="SEARCH"`; the searches' bases and filters are left out, as a
query string is.

A request URL is an unbounded label value, and each combination carries a
whole metric family, so tracking is capped at 1000 collector/URL/method
combinations.

- Requests already tracked keep updating past the limit; only new
  combinations are refused.
- A probe refused by the collector's `allowed_targets` or `denied_targets`
  does not take a slot, so probing forbidden targets cannot crowd out
  legitimate ones. Nor does a probe whose caller went away before it was
  answered, or a trip cancelled because every probe waiting for it had gone:
  neither got the verdict.
- A combination that nothing has probed or scraped for an hour is dropped
  and its slot freed. The configured static targets' combinations stay, and
  leave when a reload removes the target or changes its URL.

The truncation is visible, not silent:

```text
http_exporter_request_series_capped 1
```

It reads `0` normally, so you can alert on `== 1` without testing for an absent
series, and `http_exporter_request_series_tracked` reports how many combinations
are in use against that limit. Because verbosity is configuration rather than a
flag, a reload turns it on and off; turning it off drops the labelled series
instead of leaving stale ones exposed.

## Queues

The `capacity` [group](#groups) also publishes how much is waiting for a
slot, without a `collector` label:

| Metric | Meaning |
|---|---|
| `http_exporter_trips_waiting` | Static target scrapes waiting for a trip slot, because their collector is at `max_concurrent_probes` or the exporter at `--probe.max-concurrent`. A probe never waits: at either limit it is answered `503` at once and counted in `http_exporter_probes_rejected_total`. |
| `http_exporter_python_pool_runs_waiting` | Script runs waiting for a Python worker under `--python.max-workers`; `0` without the limit. |
| `http_exporter_connections_waiting` | Connections to targets waiting to be made, because `http_exporter_connections_max` are open. |
| `http_exporter_connection_wait_failures_total` | A counter: the connections not made, because none of those open was free in time. |
| `http_exporter_response_memory_bytes` | About how much memory the answers of the trips in progress take, of at most `http_exporter_response_memory_max_bytes` ([Memory](RUNNING.md#memory)). |
| `http_exporter_response_memory_waiting` | Requests, answers and decodings that wait for room in that memory. |
| `http_exporter_response_memory_wait_failures_total` | A counter: the waits that ended without, because no other trip gave enough back in time. |

Every collector has a `max_concurrent_probes`, 32 unless it sets another
([more for many static targets](STATIC-TARGETS.md#scraping)), so
static target scrapes can wait even without `--probe.max-concurrent`. A queue
that stays above zero says a limit is lower than the load, before scrapes
start being skipped for it:

```promql
min_over_time(http_exporter_trips_waiting[10m]) > 0
```

A rising `http_exporter_connection_wait_failures_total` says the exporter may
open too few files for its load ([the most connections at
once](REQUESTS-CONNECTIONS.md#the-most-connections-at-once)). A rising
`http_exporter_response_memory_wait_failures_total` says it has too little
memory for the answers it reads at once ([Memory](RUNNING.md#memory)).

## Answer compression

The `answers` [group](#groups) also publishes `--web.gzip-level`, without a
label, next to the [answer sizes](#answer-sizes) it explains:

| Metric | Meaning |
|---|---|
| `http_exporter_answer_gzip_level` | The gzip level of the answers of `/probe`, the self-metrics path and the static targets path: `1`, the fastest, to `9`, the smallest, or `0` for answers sent uncompressed whatever the client accepts. |

## Scrape-time histograms

The `histograms` [group](#groups) publishes, per collector, a histogram of how long each trip to
the target took, from sending the request to having validated metrics, where
[`http_exporter_probe_duration_seconds`](#probe-durations) has every probe:

```text
http_exporter_collector_scrape_duration_seconds_bucket{collector="app_json",le="0.005"} 0
http_exporter_collector_scrape_duration_seconds_bucket{collector="app_json",le="0.01"} 3
...
http_exporter_collector_scrape_duration_seconds_bucket{collector="app_json",le="+Inf"} 42
http_exporter_collector_scrape_duration_seconds_sum{collector="app_json"} 0.61
http_exporter_collector_scrape_duration_seconds_count{collector="app_json"} 42
```

It describes the target and the collector's processing, which is what "this
collector's target got slow" alerts need:

```promql
histogram_quantile(0.95,
  sum by (collector, le) (rate(http_exporter_collector_scrape_duration_seconds_bucket[5m])))
  > 2
```

The buckets are fixed: 5 ms, 10 ms, 25 ms, 50 ms, 100 ms, 250 ms, 500 ms,
1 s, 2.5 s, 5 s, 10 s, 30 s and 60 s. Only trips to the target are observed:
a probe answered from the response cache, or by
[sharing another probe's request](#shared-probes), made no trip and is not
counted. The histogram therefore describes the target and the collector's
processing, not how quickly the exporter could answer, which the probe
histogram says. Static targets are observed like probes. Every configured
collector has a histogram, empty until its first trip, and the durations are
only recorded while the histograms group is on.

### Native histograms

This section and the next cover both histograms, the
[probe histogram](#probe-durations) and the scrape-time one. Their fixed
buckets can only say that a scrape took between 2.5 and 5 seconds, so the
same durations are also kept in exponential buckets. Prometheus calls these
a native histogram and OpenTelemetry an exponential histogram: buckets that
are powers of a base, each a few percent wider than the one before, placed
wherever the durations fall. A collector's histogram starts as finely as
OpenTelemetry's SDKs start, and halves its resolution whenever it would need
more than 160 buckets, so durations from 5 ms to a minute settle at eight
buckets per doubling, each 9% wider than the last.

Prometheus can only read a native histogram from its protobuf format: the
text format has no way to write one, and OpenMetrics 2.0, which will, is
still a draft. So the self-metrics endpoint answers in protobuf a Prometheus
that asks for it first, as Prometheus does when it scrapes native histograms
(`scrape_native_histograms: true`, or the `native-histograms` feature flag of
earlier versions):

```yaml
web:
  self_metrics:
    native_histograms: true   # the default
```

Each histogram is then written with both kinds of buckets, as Prometheus' Go
client writes one with a bucket factor:

- the classic buckets above, which a Prometheus that also scrapes classic
  histograms (`always_scrape_classic_histograms`) keeps;
- the native ones, at schema 3 (a bucket factor of 1.09) or coarser while
  the durations need it, with a zero bucket for durations of 0.

Prometheus' `native_histogram_min_bucket_factor` lowers the resolution
further, if you want fewer buckets per series:

```promql
histogram_quantile(0.95, sum by (collector) (rate(http_exporter_probe_duration_seconds{kind="probe"}[5m])))
```

Every other family is the same in protobuf as in the text format. Any other
scraper (one that asks for the text format or OpenMetrics, gives it the same
quality as protobuf, or does not ask) gets the text formats, with
no trace of the native buckets, and so does everyone with
`native_histograms: false`. Only the self-metrics answer protobuf: `/probe`
and the static targets pass on targets' histograms, which have classic
buckets alone. The [OTLP export](OTLP.md#exponential-histograms) can send the
same buckets as exponential histograms.

### Exemplars

With the [trace export](OTLP.md#traces-of-slow-requests) on, each bucket of
both histograms has an exemplar: the latest probe or scrape observed in it
(for the scrape-time histogram, the latest trip) whose trace was exported.
The exemplar has that trace's id and the probe's or the scrape's own span
id, the duration, and when it was observed. A trace is decided at the end of
its probe, and an observation is the bucket's exemplar from then on; a
bucket whose observations' traces were all dropped has none. From a slow
bucket, a dashboard goes straight to the trace of a slow probe
([Linking metrics, logs and traces](OTLP.md#linking-metrics-logs-and-traces)).

Only a format that carries exemplars has them. OpenMetrics writes one after
its bucket's count:

```text
http_exporter_probe_duration_seconds_bucket{collector="app_json",kind="probe",le="0.1"} 40 # {trace_id="4bf92f3577b34da6a3ce929d0e0e4736",span_id="00f067aa0ba902b7"} 0.067 1793646517.204
```

protobuf on its classic bucket — the `+Inf` bucket's on a `+Inf` bucket
written for it, as Prometheus' Go client does, where protobuf otherwise
leaves that bucket to the count — and, the same ones, among the native
histogram's exemplars, which Prometheus stores with
`--enable-feature=exemplar-storage`; the OTLP export on the histogram's and
the exponential histogram's points. The Prometheus text format has no
exemplars, and is written as before. No other self-metric has any: the
durations of one probe, `http_exporter_scrape_duration_seconds` and
`http_exporter_target_scrape_duration_seconds`, are gauges, which
OpenMetrics gives no exemplars. A target's series have the exemplars an
OpenMetrics target wrote on its counters and its histograms' buckets.

## Python workers

For every collector with a Python transform or pre-script, the `python`
[group](#groups) publishes
the state of its [Python workers](PYTHON.md#how-scripts-run):

| Metric | Labels | Meaning |
|---|---|---|
| `http_exporter_python_workers` | `state`: `starting`, `idle`, `busy` | Workers of the collector now in each state. |
| `http_exporter_python_worker_starts_total` | | Workers started. |
| `http_exporter_python_worker_start_failures_total` | | Workers that failed to start: Python missing, a library that does not import, an interpreter not ready within its ten seconds. |
| `http_exporter_python_worker_stops_total` | `reason` | Workers stopped, and why (below). |
| `http_exporter_python_runs_total` | `outcome` | Script runs, and how they ended (below). |

A worker stops for one of these reasons:

- `timeout`: the script overran `limits.script_timeout` and the worker was
  killed;
- `deadline`: the probe's or scrape's deadline ended the script before
  `limits.script_timeout` did, and the worker was killed;
- `crash`: the interpreter died, during a run or while it sat idle;
- `output_limit`: it answered with more than `limits.max_output_bytes`;
- `cancelled`: the scrape was abandoned mid-run;
- `retired`: it reached 1,000 runs;
- `surplus`: `--python.max-idle-workers` of its script (one by default) were
  already idle when its run ended;
- `idle`: unused for longer than `--python.idle-timeout`, two minutes by
  default;
- `reload`: a reload changed or removed its script, or removed its
  collector;
- `evicted`: it was idle when another script needed a worker under
  `--python.max-workers`.

`retired`, `surplus`, `idle` and `reload` are routine. The first five each
cost the next scrape a fresh interpreter, and many `evicted` stops say that
the limit is too low for the scripts in use.

A run ends with one of these results:

- `ok`;
- `script_error`: the script raised or called `fail(...)`, with a message of
  any length, or left `data` or `metrics` that the worker does not write,
  such as a list that holds itself, or strings and keys that are longer
  together than `limits.max_output_bytes`. The worker carries on;
- `timeout`: it overran `limits.script_timeout`;
- `deadline`: the probe's or scrape's deadline ended it first, or ran out
  while the response was handed to the worker (the time to raise is the
  probe's, not `script_timeout`);
- `output_limit`: it wrote an answer longer than `limits.max_output_bytes`,
  and the worker was stopped;
- `failed`: the worker could not be reached, or its answer was unreadable.

A worker found dead when it was taken from the pool is replaced before the
run, and that does not count as a failed run.

```promql
# a collector whose script keeps timing out
increase(http_exporter_python_runs_total{outcome="timeout"}[15m]) > 0
# workers that cannot start at all
increase(http_exporter_python_worker_start_failures_total[5m]) > 0
```

Every label is from a fixed set, and a collector without Python has none of
these series. The counters are kept whether or not the python group is on, so
turning it on through a reload shows what was counted before. They count
what the workers did, whoever asked: the scripts of a
[debug probe](DEBUGGING.md#debug-probes), or of a configured collector
run on the [Collectors page](DEBUGGING.md#debugging-on-the-collectors-page), run in the
collector's workers and are counted here, although they are counted in no
other self-metric but `http_exporter_debug_runs_total`.

They belong to the collector, and follow a reload as its
[other counters](#collector-metrics) do.

- A reload that removes the collector drops them: the series are gone, here
  and over OTLP, and a collector added again under the name starts every one
  of them from zero, with workers of its own.
- A script of the removed collector that is still under way then (waiting
  for a worker, running, or ending), and the stop of its worker, for the
  `reload` or for anything else, are counted under no collector's name,
  whether or not the collector is back by then. They are counted for
  [the pool](#the-python-execution-pool) alone.
- A worker belongs to the collector that started it for as long as it lives.
  A worker of the removed collector is stopped for the `reload`: at once
  when it is idle, and when its script ends when it is busy, even where the
  probe began before the reload and its script after it. It is never handed
  to the collector added again, even though the script is the same. A script
  of the removed collector that is still to run starts a worker of its own
  instead of taking one of the collector that is back.
- The workers that a collector has started, less those stopped under its
  name, are therefore always the ones that its `idle` and `busy` series
  show.
- A collector whose definition a reload changed keeps its counters, the
  `reload` stop of the worker of a changed script among them. An unchanged
  collector keeps everything, its idle workers too.

### The Python execution pool

The same five families are also published for the pool as a whole, with a
`python_pool` name and no `collector` label:

```text
http_exporter_python_pool_workers{state="starting"} 0
http_exporter_python_pool_workers{state="idle"} 3
http_exporter_python_pool_workers{state="busy"} 1
http_exporter_python_pool_worker_starts_total 12
http_exporter_python_pool_worker_start_failures_total 0
http_exporter_python_pool_worker_stops_total{reason="timeout"} 2
...
http_exporter_python_pool_runs_total{outcome="ok"} 4381
...
```

These are always there with the python group, even when no collector uses Python,
so a dashboard or alert on the pool works on every exporter without knowing
which collectors run scripts; on an exporter without Python collectors they
read zero. They sum every collector that the pool has served, including
collectors that a reload has since removed and what the scripts and workers
of such a collector did after the reload, so the counters never go
backwards. They have their own names, instead of being an unlabelled series
of the per-collector families, so `sum(http_exporter_python_runs_total)`
never counts a run twice.

```promql
# workers are not being reused: more than one start per ten runs
rate(http_exporter_python_pool_worker_starts_total[15m])
  / sum without (outcome) (rate(http_exporter_python_pool_runs_total[15m])) > 0.1
# Python cannot start at all
increase(http_exporter_python_pool_worker_start_failures_total[5m]) > 0
```

## Created timestamps

A counter says how much, not since when. After a restart, or when a
collector is removed and added again, a counter starts from zero. A scraper
that sees `5` and then `3` knows that it started again, but one that sees `5`
and then `7` cannot tell a counter that grew by 2 from one that started again
and counted 7. OpenMetrics has a sample for that, `_created`: the Unix time
since which a counter, a histogram or a summary series has been counting.
The exporter knows it for its own series, and writes it when asked to:

```yaml
web:
  self_metrics:
    created_timestamps: true
```

```text
# TYPE http_exporter_scrapes counter
http_exporter_scrapes_total{collector="app_json"} 2
http_exporter_scrapes_created{collector="app_json"} 1759491000.12
# TYPE http_exporter_collector_scrape_duration_seconds histogram
http_exporter_collector_scrape_duration_seconds_bucket{collector="app_json",le="0.005"} 0
...
http_exporter_collector_scrape_duration_seconds_sum{collector="app_json"} 0.25
http_exporter_collector_scrape_duration_seconds_count{collector="app_json"} 2
http_exporter_collector_scrape_duration_seconds_created{collector="app_json"} 1759491000.12
```

The sample follows its series, in the series' family and with its labels,
and only in an [OpenMetrics](RUNNING.md#openmetrics) answer of the
self-metrics endpoint. The text format has no such sample and is unchanged,
and so are the answers of `/probe` and the static targets endpoint, whose
series come from targets that do not say when they started. Like the other
self-metrics settings, it is configuration, so a reload turns it on and off.

It is off by default, as it is in Prometheus' own Go client
(`EnableOpenMetricsTextCreatedSamples`), because of what Prometheus does with
the samples:

- Without its created-timestamp feature, Prometheus stores every `_created`
  line as a series of its own, `http_exporter_scrapes_created{...}`, with the
  time as its value. That is one more series for each counter, histogram and
  summary series, which with the [per-request series](#per-request-self-metrics)
  self-metrics is some twenty per tracked request.
- With `--enable-feature=created-timestamp-zero-ingestion`, a Prometheus
  that reads created timestamps from the OpenMetrics text format takes the
  time as the start of the series instead. It writes a sample of `0` at that
  time before the series' first value, so `rate()` and `increase()` count a
  new series from zero and notice one that started again, and it stores no
  `_created` series. Check that your Prometheus version does this for
  OpenMetrics text before turning the setting on for it. Early versions of
  the feature read created timestamps only from the protobuf format, which
  the self-metrics endpoint writes for a Prometheus that asks for it
  ([native histograms](#native-histograms)), with each counter's,
  histogram's and summary's creation time in its `created_timestamp`, under
  the same setting.

The time is when the series began to count:

| Series | Created |
| --- | --- |
| The [collector metrics](#collector-metrics), `http_exporter_rule_failures_total`, the [scrape-time histogram](#scrape-time-histograms) and the [Python worker](#python-workers) counters of a collector the exporter started with | The exporter's start. |
| The [rate limits per host](#rate-limits-per-host) and the [secret stores](#secret-stores) of an entry the exporter started with | The exporter's start. |
| The same, of an entry a reload added, or removed and brought back | When the reload put it in force. |
| The same, of a collector a reload added, or removed and brought back | When the collector's counters were made, from zero: at the first probe or the first read of the self-metrics after the reload. |
| The [per-request](#per-request-self-metrics) counters | When the first probe of the request began — of several first probes at once, the one that ended first — or when a static target's request was registered. A request dropped — not asked for within the hour, removed with its collector or static target, or with the per-request group switched off — and asked for again counts from zero, since a later time than it showed before. |
| `http_exporter_config_reloads_total`, `http_exporter_discovery_refreshes_total`, the [OTLP](#otlp-export-status) counters, the counters of the [Python execution pool](#the-python-execution-pool), and the `go_` and `process_` counters and `go_gc_duration_seconds` | The exporter's start. The pool's counters keep what a collector counted when a reload removes it, so they do not start again. |

The exporter's start is the start of its process, the same time that
`process_start_time_seconds` reports (where the platform does not say, the
moment the exporter was loaded), and it is the same at every scrape. A series
that goes on counting across a reload keeps its time, and no series' time
changes while the series is shown. A slow probe that began before a
request's time and ends after it adds its counts to the request's series and
leaves the time alone. When such a probe is the one that brings a dropped
request back, the request counts from when the probe ended, which is later
than the time that it showed before, not from when the probe began.

One counter has no `_created` sample: `go_memstats_alloc_bytes_total`. Its
OpenMetrics family would be named `go_memstats_alloc_bytes`, which is the
gauge beside it, so in OpenMetrics it is written as an `unknown` family (see
[OpenMetrics](RUNNING.md#openmetrics)), and those have none.

Over [OTLP](OTLP.md) the same time is the start time of the series' points,
whatever this setting says: OTLP has a field for it, so it costs no series.
