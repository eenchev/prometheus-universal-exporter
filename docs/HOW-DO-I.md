# How do I…

Find your task and follow the link. Each link goes to the part of the reference
that covers it, usually with an example to copy. New here? Start with
[Getting started](GETTING-STARTED.md).

## Read data

| I want to… | Read |
| --- | --- |
| Turn a JSON API into metrics | [Getting started](GETTING-STARTED.md), then [Metrics per item](METRICS.md#metrics-per-item) |
| Know which request type fits my source | [Which request type?](CONFIGURATION.md#which-request-type) |
| Read YAML, XML, CSV, HTML, logfmt, TOML, INI or plain text | [Collectors](CONFIGURATION.md#collectors), and for CSV [Reading CSV](DECODERS.md#reading-csv-what-to-expect) |
| Pass through, filter or rename metrics a service already exposes in Prometheus format | a `prometheus` transform with no `metrics` rules, and its `include`, `exclude` and `rename`, in [Collector-wide labels](METRICS.md#collector-wide-labels) |
| Make one series per item of a list | [Metrics per item](METRICS.md#metrics-per-item) |
| Turn a status text such as `"healthy"` into a number | [Turning a status into metrics](METRICS.md#turning-a-status-into-metrics) and [Mapping text to values](METRICS.md#mapping-text-to-values-and-scaling-them) |
| Use a date or a time as the value | [Reading a date or a time as the value](METRICS.md#reading-a-date-or-a-time-as-the-value) |
| Do something no expression can | [Python](PYTHON.md) |
| Read server-sent events or a watch API, whose answer never ends | [Answers that never end](REQUESTS.md#answers-that-never-end) |
| Read a paged API | [Pagination](REQUESTS-PAGINATION.md#pagination) |
| Send a value from one answer in a second request, or ask for each entry of a list | [Chained requests](REQUESTS-PAGINATION.md#chained-requests) |
| Send a second request only when the first answer asks for it | [A step made on a condition](REQUESTS-PAGINATION.md#a-step-made-on-a-condition) |
| Read a file on this host | [Local files](LOCALFILE.md) |
| Read a file on another host | [Files over SSH](SSHFILE.md) |
| Run a command on another host and read its output | [Commands over SSH](SSHEXEC.md) |
| Read objects in S3, MinIO or another store with its API | [Objects in S3](S3FILE.md) |
| Run a SQL query | [Databases over SQL](SQL.md) |
| Read Redis or Valkey | [Redis and Valkey](REDIS.md) |
| Ask a service that speaks a line protocol over TCP or UDP | [Text protocols over TCP](TCP.md) |
| Search an LDAP directory | [LDAP directories](LDAP.md) |
| Call a gRPC method | [gRPC](GRPC.md) |
| Read an HTTP answer that is a protobuf message | [Protobuf responses](DECODERS.md#protobuf-responses) |
| Read an AWS API, such as an SQS queue's depth or a CloudWatch statistic | [Signing requests for AWS](AUTHENTICATION.md#signing-requests-for-aws) |
| Call an API that wants each request signed with a secret | [Signing requests](AUTHENTICATION.md#signing-requests) |
| Read a Google API with a service account, or the GitHub API as an App | [A service account's key](AUTHENTICATION.md#a-service-accounts-key) |
| Read InfluxDB line protocol, as Telegraf writes it to a file | [InfluxDB line protocol](DECODERS.md#influxdb-line-protocol) |
| Query InfluxDB with InfluxQL or Flux | [Querying InfluxDB](DECODERS.md#querying-influxdb) |
| Check that a SIP server or PBX answers | [SIP](SIP.md), in a build with the opt-in type |
| Read how deep a RabbitMQ queue is when its management API is closed | [AMQP](AMQP.md), in a build with the opt-in type |
| Watch a NATS server, and a JetStream consumer's lag | [NATS](NATS.md), in a build with the opt-in type |
| Watch a Kafka cluster and its consumer groups' lag, as kafka_exporter does | [Kafka](KAFKA.md), in a build with the opt-in type |
| Alert on how many seconds a Kafka consumer group is behind | [Kafka: lag in seconds](KAFKA.md#lag-in-seconds) |
| Read a Kafka cluster too large for one exporter | [Kafka: shards](KAFKA.md#shards), spread by the Target Allocator |
| Read an Amazon MSK cluster that takes IAM logins | [Kafka: Amazon MSK with IAM](KAFKA.md#amazon-msk-with-iam) |
| Read a server's hardware sensors, power draw and event log from its BMC, as ipmi_exporter does | [IPMI](IPMI.md), in a build with the opt-in type |
| Watch a MongoDB server, its replica set and its databases' sizes, as mongodb_exporter does | [MongoDB](MONGODB.md), in a build with the opt-in type |
| Read a JVM's MBeans, such as Kafka's or Tomcat's, as jmx_exporter does | [JMX](JMX.md), through Jolokia, in a build with the opt-in type |
| Deploy an opt-in type with the Helm chart | [Opt-in collectors](../charts/prometheus-universal-exporter/README.md#opt-in-collectors) |
| Remember something from one scrape to the next in a script | [State between runs](PYTHON.md#state-between-runs) |
| Read series from Graphite | [Graphite](GRAPHITE.md) |
| Read Kubernetes objects | [Kubernetes objects](KUBERNETES.md) |
| Read an SNMP agent | [SNMP agents](SNMP.md) |
| Read a router's or switch's interface counters and state over gNMI | [gNMI](GNMI.md), in a build with the opt-in type |
| Read registers of a PLC, an inverter or a meter | [Modbus](MODBUS.md), in a build with the opt-in type |
| Read what devices publish to an MQTT broker | [MQTT](MQTT.md), in a build with the opt-in type |
| Read a message from a WebSocket | [WebSocket](WEBSOCKET.md), in a build with the opt-in type |
| Read a file from an FTP server | [Files over FTP](FTP.md), in a build with the opt-in type |

## Check that something works

| I want to… | Read |
| --- | --- |
| Check that a website is up, as blackbox_exporter does | [Uptime probes](REQUESTS-RETRIES.md#uptime-probes) |
| Check a TLS certificate's expiry | [TLS certificates](TLSCERT.md) |
| Check that a port is open | [Checking that a port is open](TCP.md#checking-that-a-port-is-open) |
| Ping a host | [Ping over ICMP](ICMP.md) |
| Check a DNS name | [DNS](DNS.md) |
| Check a clock against an NTP server | [NTP](NTP.md) |
| Watch chronyd's offset, sources and stratum, as chrony_exporter does | [chrony](CHRONY.md), in a build with the opt-in type |
| Check that a mail server takes a login, or a recipient, without sending | [SMTP](SMTP.md), in a build with the opt-in type |
| Check that a RADIUS server answers, or that a login through it works | [RADIUS](RADIUS.md), in a build with the opt-in type |
| Know when a domain's registration expires | [WHOIS](WHOIS.md), in a build with the opt-in type |

## Ask the right way

| I want to… | Read |
| --- | --- |
| Use one collector for many tenants, places or IDs | [Path parameters](REQUESTS-PATH-PARAMETERS.md#path-parameters) |
| Put today's or yesterday's date in a request | [Dates and times](REQUESTS-PATH-PARAMETERS.md#dates-and-times) |
| Ask only for what happened since the last scrape | [Since the last success](REQUESTS-PATH-PARAMETERS.md#since-the-last-success) |
| Send a username and password, or a token from a file | [Reaching the target](AUTHENTICATION.md#reaching-the-target) |
| Read a password or a token from Vault, Google Secret Manager or AWS Secrets Manager, not from a file | [Secret stores](AUTHENTICATION.md#secret-stores) |
| Log in with a JSON request for a token | [A JSON login](AUTHENTICATION.md#a-json-login) |
| Log in with OAuth 2.0 | [OAuth 2.0 client credentials](AUTHENTICATION.md#oauth-20-client-credentials) and [A user's refresh token](AUTHENTICATION.md#a-users-refresh-token) |
| Get a refresh token by signing in in a browser | [Signing in in a browser](AUTHENTICATION.md#signing-in-in-a-browser) |
| Keep a refresh token that the service replaces at each login | [Rotated refresh tokens](AUTHENTICATION.md#rotated-refresh-tokens) |
| Log in to a site that needs several requests | [A login of several steps](AUTHENTICATION.md#a-login-of-several-steps) |
| Use a client certificate or my own CA | [TLS](REQUESTS-PAGINATION.md#tls) |
| Go through a proxy | [Proxies](REQUESTS-CONNECTIONS.md#proxies) |
| Retry, or take a status other than 2xx | [Retries](REQUESTS-RETRIES.md#retries) and [Accepting other statuses](REQUESTS-RETRIES.md#accepting-other-statuses) |
| Keep a connection open between scrapes, instead of logging in at each | [Kept connections](REQUESTS-CONNECTIONS.md#kept-connections) |
| Stay under an API's rate limit | [Rate limiting](REQUESTS-PAGINATION.md#rate-limiting) and [Response caching](RUNNING.md#response-caching) |
| Keep serving the last good result while a source is down | [Serving the last good result](RUNNING.md#serving-the-last-good-result-when-the-target-fails) |
| Keep many scrapes at once from running out of files or memory | [The most connections at once](REQUESTS-CONNECTIONS.md#the-most-connections-at-once) and [Limiting concurrent probes](RUNNING.md#limiting-concurrent-probes) |
| Stop the exporter reaching hosts it should not | [Restricting targets](REQUESTS-CONNECTIONS.md#restricting-targets) |

## Run it

| I want to… | Read |
| --- | --- |
| Have Prometheus scrape through the exporter | [Getting started](GETTING-STARTED.md#4-point-prometheus-at-it) |
| Have the exporter scrape a fixed list on its own | [Static targets](STATIC-TARGETS.md) |
| Have the exporter scrape the targets that DNS records, a file_sd file, a URL, Kubernetes or a network scan list, without the allocator | [Discovering targets](STATIC-TARGETS.md#discovering-targets) |
| Deploy on Kubernetes | [Install with Helm](../README.md#install-with-helm), the [chart README](../charts/prometheus-universal-exporter/README.md) and [Prometheus Operator](PROMETHEUS-OPERATOR.md) |
| Spread targets over several replicas | [Target allocator](ALLOCATOR.md) |
| Change the configuration without a restart | [Watching the configuration](RUNNING.md#watching-the-configuration) and [Reloading on demand](RUNNING.md#reloading-on-demand) |
| Switch the web pages or the debug tools on for a while in production | [Switching the pages on and off](ENDPOINTS.md#switching-the-pages-on-and-off) |
| Check a configuration in CI before deploying it | [Dry run](DEBUGGING.md#dry-run) |
| Get editor completion and checks for the configuration | [Editor support](CONFIGURATION.md#editor-support) |
| Split the configuration over several files | [Collector files](CONFIGURATION-FILES.md#collector-files) |
| Send metrics, logs and traces over OTLP | [OTLP](OTLP.md) |

## Find out what is wrong

| I want to… | Read |
| --- | --- |
| Write a metric by pressing the value in an answer | [Pick values](DEBUGGING.md#debugging-on-the-collectors-page) |
| Try a collector on a live target from the browser | [Debugging collectors](DEBUGGING.md#debugging-collectors) |
| See why a probe failed | [When a stage of the probe fails](FAILURES.md#when-a-stage-of-the-probe-fails) and [Logging](LOGGING.md) |
| See how each static target is doing | [Status page](STATIC-TARGETS.md#status-page) |
| See how the static targets of every exporter are doing, on one page | [Scrape results](ALLOCATOR-RESULTS.md#scrape-results) |
| Find the target and the exporter a metric comes from | [Who reads a metric](ALLOCATOR-RESULTS.md#who-reads-a-metric) |
| Watch the exporter itself | [Self-metrics](SELF-METRICS.md) |
| Check my metric names follow Prometheus conventions | [Metric lint](DEBUGGING.md#metric-lint) |
