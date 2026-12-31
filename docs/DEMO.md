# Demo

The demo shows the web pages of the exporter and the Target Allocator with
synthetic data, at <https://pue.interesting.services>. Visitors can open
every page of a Target Allocator leader, its follower and two exporters,
probe each collector and run its debug tools. The demo cannot change anything, and it makes no
request to anything outside itself.

The demo runs on Cloudflare Workers, on the free plan.

## How the demo works

The demo is a recording. It has no backend.

```text
  CI (demo.yml)                                   Cloudflare
  ┌──────────────────────────────────────┐        ┌───────────────────────────┐
  │ fake backends (demo/feed), databases │        │ Worker (demo/src)         │
  │   ▲                                  │ deploy │   demo page, top bar,     │
  │ 2 allocators + 2 exporters (conf)    │ ─────► │   recorded pages with     │
  │   ▲                                  │        │   their times moved to now│
  │ recorder (demo/record/record.ts)     │        │ recorded files (dist/snap)│
  └──────────────────────────────────────┘        └───────────────────────────┘
```

1. CI builds the exporter and the Target Allocator of the commit
   (`demo/build.sh`), with the opt-in `mongodb`, `modbus`, `mqtt`,
   `opcua`, `gcpmonitoring` and `kafka` request types and the `discovery_rules` feature, and starts them
   (`demo/start.sh`): two allocator instances, peers, and two exporters,
   members `exporter-1` and `exporter-2`, with OTLP export of metrics, logs
   and traces on: the slow and the failed scrapes' traces, and one in ten of
   the others, so that both exporters have some. The allocator on
   127.0.0.1:8090 leads, being the lower address, and asks the discovery
   sources; the one on 127.0.0.2:8090 follows, taking what the leader found
   from its snapshot. The exporters reach them as `pue-allocator`, a name
   `demo/start.sh` adds to `/etc/hosts` with both addresses, as a headless
   Service would have, so both instances get every heartbeat and serve the
   same bundles.
   Both allocator instances read `demo/conf/allocator-self-metrics.yaml`
   (`--self-metrics.file`), which sends their own metrics to the
   fake OTLP collector, as the exporters send theirs, so their
   *Self-metrics* show an export. Everything listens on the loopback
   addresses of the runner, 127.0.0.1 and, for the follower, 127.0.0.2.
2. The exporters scrape fake backends (`demo/feed`), each through a
   collector that shows a kind of parsing or a protocol
   ([The collectors](#the-collectors)). Service containers have the rest: a
   Postgres with the orders and job queues of `demo/conf/init.sql`, a MySQL
   with the fulfilment of `demo/conf/init-mysql.sql` and a MongoDB with the
   catalogue of `demo/conf/init-mongo.js`. The allocator finds targets in static targets,
   file service discovery, HTTP service discovery, Kubernetes EndpointSlices
   and annotated pods, and shares them between the two exporters. The values
   move in waves, so the pages change.
3. The recorder waits until the pages have scrapes to show. Then it opens
   the exporters' pages in a headless browser (the runner's Chrome, so
   there is no browser download) and clicks what only reads or calculates:
   **Probe** and **Debug** of each collector, **Run** of the playground and of
   every static target of each collector on the Collectors page, with
   **(Re)use a persistent connection** off and on, and each metric type of
   `READ_TYPES` (`demo/src/frame.ts`) alone, where they are offered, and the
   OTLP endpoint tests. With [**Pick values**](DEBUGGING.md), it makes a
   metric of each value of the playground's example, in each format the page
   offers, and of the answers of `shop_json`, `inventory_csv`, `payments_xml`,
   `status_html` and `pg_jobs`, one at a time, and runs the collector with it. It also compares the
   answers that the Worker works out for other picks with the exporter's own
   (`demo/record/compare.ts`), and fails where they differ. A visitor can then run any static target on the
   Collectors page and see its series in each tab, **Table**, **Text** and
   **OTLP**: the recorded answer of that run, as nothing is sent. It records each request the pages send and its answer.
   A run without an answer, or an answer that could not be read, fails the
   recording.
4. The recorder follows every link of the four instances' pages, those that
   the Collectors page's script adds for other exporters' static targets
   among them, and gets each page 12 times, one time each 5 seconds (a frame). A page that
   refreshes itself also gets its fragment (`?format=fragment`), which its
   script asks for. It also gets what a discovery rule's **Explain** answers
   for each endpoint in `EXPLAIN_ENDPOINTS` (`demo/src/frame.ts`), what *Identify
   metric source* answers for each of `READ_METRICS`, and a
   probe job's rows with their source labels. It replaces the times in the answers with tokens
   relative to the moment of each answer, and the instances' addresses with
   the demo's paths (`demo/src/snapshot.ts`). A time is replaced in every
   form it is written in: ISO 8601, also without its separators, an HTTP
   date, and Unix seconds (an integer, with a fraction or in exponent form),
   milliseconds, microseconds and nanoseconds. The Worker moves all the times of an answer by the same
   whole seconds, so they agree with one another: a run's response, its
   series in the Table and the Text tab, its OTLP points and its trace.
5. The recorder writes the answers and `snap/manifest.json`: the request
   keys and the answer files of each key.
6. CI checks the recording (`demo/record/check.ts`) and deploys the Worker
   and the files with `wrangler deploy`.

The demo uses the pages of the instances without changes. The `demo/`
folder has only the demo parts.

## The collectors

The collectors are in `demo/conf/config.yaml`, their targets in
`demo/conf/static-targets.yaml`.

| Collector | Source | What it shows |
|---|---|---|
| `shop_json` | Each region's shop statistics, JSON | jq with items, a funnel by step, durations (`"42ms"`) and a time read with `parse_duration` and `parse_time`. One answers after a second, so its scrapes become traces. |
| `shop_json_flaky` | The us shop through a route that is down 20 seconds of every minute | The same rules, with `cache.stale_if_error`: a failed scrape, a trace of its own, serves the last good result marked `http_exporter_result_stale 1`, so the target keeps its series. |
| `inventory_csv` | The warehouses' stock, CSV | Derived series: free stock (`difference`) and stock by region (`sum` by labels). |
| `payments_xml` | A payment gateway's status, XML with namespaces | XPath with `count()` and `sum()`, a `value_map` for states, a time format, a derived decline ratio. |
| `status_html` | A public status page, HTML | CSS selectors over table rows, a `value_map` and a `scale`. |
| `warehouse_telemetry` | Warehouse sensors, InfluxDB line protocol | Measurements, tags and typed fields selected with jq. |
| `checkout_log` | An API's access log, NDJSON | A histogram of request durations by route, and counts grouped by route and status. |
| `session_cache` | A memcached-like `stats` answer, TCP | Regex over `STAT` lines, derived hit and memory ratios. |
| `stock_forecast` | The shop statistics again | A Python script with state: orders a second over the last ten minutes of scrapes, and the hours each product's stock lasts at that pace. |
| `node_metrics` | Nodes found by discovery, Prometheus text | Metrics passed through, with a histogram. |
| `pg_jobs`, `pg_orders` | Postgres | SQL with arguments, counters by region and country. |
| `mysql_fulfilment`, `mysql_carriers` | MySQL | Each warehouse's orders, packed and shipped parcels and backlogs, computed in views from the shop's clock; parcels by carrier with the warehouse as an argument. |
| `catalog_mongodb` | MongoDB, its own wire protocol | The server's status, the catalogue's collections and their documents, index use and the time spent on each collection. |
| `dispatch_textfile` | The dispatch job's textfiles, local files | A file a warehouse, named by the static target, read as Prometheus text with `max_age`, as node_exporter's textfile collector does. |
| `dispatch_directory` | The same textfiles, as a directory | Every file that matches `*.prom` read in one scrape and labelled `file`, with each file's time and whether it could be read. |
| `dispatch_api` | The dispatch job's API, JSON | A chain of [requests](REQUESTS-PAGINATION.md#chained-requests): the last run's id, the list of its manifests, then a fan-out, one request a warehouse, read together with `answer: all`. The allocator's *Chained collectors* page and a debug run draw the chain. |
| `carrier_handovers` | The same API, a region's parcels by carrier | A shorter chain with the region as a parameter: the region's last run, then its handover, the answer. With two chained collectors a dropdown chooses the one drawn. |
| `redis_server` | The Redis that the warehouses queue parcels in | `INFO`'s sections read with jq, the keys of each database and a derived memory ratio. |
| `dispatch_queue_redis` | The same Redis, a queue a warehouse | Read-only commands with the warehouse as a parameter: a list's length, and a hash whose text values become counters. Its [connection is kept](REQUESTS-CONNECTIONS.md#kept-connections) between scrapes, so its static targets offer **(Re)use a persistent connection**, and the output says which connection the run used. |
| `shop_kafka` | The shop's events on a Kafka cluster of three brokers | A single static target, the first broker, from which the scrape finds the others. Topics, offsets and consumer groups, with kafka_exporter's names for the series it has too, and each group's lag in messages and, from the messages' own times (`lag_timestamps`), in seconds. |
| `stock_counts_s3` | An S3 bucket's prefix, a JSON object a warehouse | Every object under the prefix read in one scrape and labelled `file`, with `max_age`, from a store other than AWS. |
| `backup_s3` | One object of the same bucket | The report of an hourly backup, refused when it is over two hours old, its checksum `required`. |
| `cold_room_modbus` | A Modbus TCP gateway, a unit a warehouse | Floats in two registers, a meter's 32-bit counter with its registers swapped, a set point in tenths, a coil and a discrete input. |
| `dock_sensors_mqtt` | An MQTT broker's retained messages | A topic filter with the warehouse as a parameter, JSON payloads and bare numbers. |
| `packing_line_opcua` | An OPC UA server on each packing line | Nodes read by ID: a double, an int, a bool, a string and an array. |
| `gcp_monitoring` | A fake Google Cloud Monitoring API, the project `shop-prod` | The whole project in [three shards](GCPMONITORING.md#shards), spread over the two exporters, in stackdriver_exporter's names: Pub/Sub backlogs, GKE containers and the load balancers' requests and latency histogram. One log-based metric was never made, so its shard is `partial`, which the allocator's *Static target results* and *Identify metric source* show. The token comes from a fake metadata server, and the leading allocator has the GCP Cloud Monitoring page. |
| `gcp_load_balancer` | The same project | Requests a second and the 95th percentile of latency, aligned and summed in Cloud Monitoring, and read with jq. |
| `k8s_deployments` | The fake Kubernetes API | The Deployments of the `shop` namespace. |

### The data agrees with itself

The fake backends, Postgres and MySQL compute their values from one clock
that starts on 2026-12-01 (`demo/feed/world.go`, `world_seconds()` in
`init.sql`, the `world` view in `init-mysql.sql`), so the sources tell one
story:

- A region's orders are the sum of its countries' orders, in the shop's
  JSON and in Postgres alike, and its revenue is orders times its basket.
  Every split of a counter into shares, here and below, gives parts that add
  up to it and never go down (`split` in `demo/feed/fulfilment.go`, and the
  same in both SQL files): a part that did would be a counter's reset.
- A shop's stock of a product is the sum of the quantities in its region's
  warehouses in the inventory CSV. The warehouses count their stock every
  five minutes, and both serve the last count.
- The payment gateway's transactions are shares of all regions' orders,
  split as the countries are, so they add up to the orders, and its
  declines a share of those.
- When the `wallet` provider is degraded on the gateway, it is degraded on
  the status page too, and the checkout log's payments are slower and fail
  more often.
- The cache's hits grow with the orders, and each Deployment's replicas
  match its pods.
- A region's orders are split between its warehouses (Sofia 40% and Berlin
  60% of eu's). A warehouse packs its orders ten minutes after they were
  placed and a dispatch job, every five minutes, hands those placed an hour
  before it ran to the carriers (`demo/feed/fulfilment.go`). So in MySQL a
  region's warehouses add up to the shop's orders, a packing line's parcels
  over OPC UA are its warehouse's packed orders in MySQL, and a warehouse's
  carriers add up to its shipped orders, in MySQL, in its dispatch
  textfile and in the dispatch API alike, whose handover of a region adds up
  its warehouses' manifests. Every answer of the API is about
  the run its path names, so the requests of one chain agree even when the
  next run begins between them (`demo/feed/dispatch.go`).
- A warehouse's queue in Redis is as long as the parcels that MySQL says
  wait to be shipped, and what was pushed and popped are its packed and
  shipped orders (`demo/feed/redis.go`).
- On Kafka, a warehouse's partition of the `orders` topic has an event for
  each of its orders, and of `parcels` for each it packed, and a provider's
  partition of `payments` one for each transaction. The `packing-lines`
  group's lag is the orders that MySQL says wait to be packed, about ten
  minutes of them, and the `dispatch-job` group's is the parcels in the Redis
  queues. The `reports` job reads up to the last full hour
  (`demo/feed/kafka.go`).
- The stock counts in the S3 bucket are the inventory CSV's quantities,
  uploaded when they were counted, and the orders in the backup's report are
  those that the shop had taken when the backup began, on the hour
  (`demo/feed/bucket.go`).
- A warehouse's cold room temperature and humidity and its power draw over
  Modbus are its InfluxDB telemetry's, and its energy meter's counter grows
  at that power. The docks the MQTT door sensors say are open are the
  telemetry's open docks.
- On Google Cloud, a warehouse's Pub/Sub subscription holds the orders that
  MySQL says wait to be packed, the load balancers take twelve requests for
  each visit the shop counts, with more 5xx while `wallet` is degraded, their
  latency is the shop's own and 15 ms more, and the GKE containers are the
  fake cluster's pods, whose CPU time grows at the CPU use of the pods' own
  metrics. Cloud Monitoring has a point a minute, a minute late
  (`demo/feed/googlecloud.go`).
- The MongoDB catalogue has the shop's three products, its three regions
  and its four warehouses.

Each static target is scraped at its own moment of the 15-second interval,
so two of them can be up to 15 seconds apart. The values that two sources
share move slowly, over a quarter of an hour or more (the stock in steps of
five minutes), so in those seconds they change by little or not at all;
a region's orders, of which it takes one every 15 to 40 seconds, can
differ by one.

## Requests to the outside

Nothing in the demo can reach outside the runner or the Worker:

- Every collector may reach only 127.0.0.0/8: `defaults.request.allowed_targets`
  in `demo/conf/config.yaml`.
- The recorder and the check abort every browser request that is not to the
  instances or the local check server, and fail when there was one.
- The Worker makes no request (its tests check that it never calls `fetch`),
  and the pages' Content-Security-Policy allows connections to the demo's
  own origin only.

## The Worker

Every request goes to the Worker (`demo/src/handler.ts`).

| Request | Answer |
|---|---|
| `/` | The demo's page: the demo bar ("Shows a recording of synthetic data. Changes are not possible here."), a top bar that switches between **Target Allocator Leader**, **Target Allocator Follower**, **Exporter 1** and **Exporter 2**, and the page of the instance chosen, embedded below. The address's fragment names that page, such as `#/exporter-1/collectors`, so a link or a reload opens it again. Each instance keeps the last page opened in it. |
| `/allocator/...`, `/allocator-follower/...`, `/exporter-1/...`, `/exporter-2/...` that is in the recording | The recorded answer of the frame that plays now, with its times moved to now, so the data looks live. The frames play in a loop of 60 seconds. `?refresh=` does not pick the recording: the Worker writes the asked interval into the page's Auto-refresh choice, and the page's script refreshes by it. An HTML page gets the frame script (`demo/src/frame.ts`). |
| A `GET` that is not in the recording | 404, with a page that says so. |
| A `POST`, `PUT` or `DELETE` that is not in the recording | 403 with the header `X-Demo-Refused`. The page shows the notice "Not available in the demo" for 5 seconds. A probe or a run that the visitor changed is such a request, but for a run of what they picked in the playground (below). |
| A body over 64 KiB | 413. |
| Other methods | 405. |

The frame script fills the target of each probe form with the one the
recording probed, so **Probe** shows a recorded answer at once. In a discovery
rule's **Explain** form a list of the endpoints the recording explained takes
the place of the box, and in **Identify metric source** a list of the few
metrics it looked up, of different request types, with a yellow note under
them that the rest are not available in the demo; an allocator's own page
takes any. A **Search all** shows the notice and leaves the page as it is. On
the Collectors page **Edit a copy** opens no copy: a click on it only shows
the notice. The playground opens on **Pick values**. Picking works in the
page alone for JSON and text, so any value of them can be picked, and the playground runs
whatever is picked from JSON: every item or one, any labels, a name or type of the
visitor's own, several metrics, and an answer the visitor changed. There are
too many such runs to record, so the Worker works out the answer by itself
(`demo/src/picked.ts`, and `demo/src/pickedotlp.ts` for the **OTLP** tab). It knows the YAML and the jq that **Pick values**
writes; a run with anything else shows the notice. Its lint advice covers a
counter's or a gauge's `_total`, capital letters, a colon, the type in a name and a missing
help text, not the units in a name a visitor writes. In a copy of
`shop_json`, `inventory_csv`, `payments_xml`, `status_html` or `pg_jobs`, and
with the example in another **Format**, the runs are recorded: each metric that
is offered, one at a time, and all of them picked and added at once with **Add
metrics**; with the example also each with one of its labels or its **Every**
or **Only** turned the other way. It refuses forms that would post, and it opens the links that leave the demo, such as
the documentation, in a new tab.

## Security and cost

- The demo has no backend, no storage and no secrets. A visitor can only get
  the recorded files, through the Worker.
- The data is synthetic. The fake backends, the Kubernetes API server and
  the databases run only in CI, during the recording, on 127.0.0.1 of the runner.
  The deployed demo has only the recorded answers.
- The demo's page may embed the instances' pages, and nothing may embed the
  demo: `X-Frame-Options` and `frame-ancestors`. Every answer has a strict
  Content-Security-Policy (the pages' own, with the frame script of the
  demo's origin), HSTS, `nosniff`, `no-referrer` and the cross-origin
  isolation headers. The Worker removes `Set-Cookie`.
- The Cloudflare account is on the Workers free plan, which cannot charge.
  It has a limit of 100,000 Worker requests a day; past it, the demo stops
  answering until the next day. A rate limiting rule of the zone (Security,
  Security rules, "Demo request flood guard") blocks for 10 seconds an IP
  that sends more than 100 requests in 10 seconds, so one visitor cannot use
  the day's requests.

## Deploy

### One-time setup

1. In the Cloudflare dashboard, create an API token from the template
   **Edit Cloudflare Workers**, with **Account resources** set to the
   account and **Zone resources** to the zone of the demo's domain.
2. Add the token and the account ID as secrets of the GitHub repository:

   ```bash
   gh secret set CLOUDFLARE_API_TOKEN
   gh secret set CLOUDFLARE_ACCOUNT_ID
   ```

The Worker's name, the domain and the route are in `demo/wrangler.jsonc`.
The first deploy makes the DNS record and the certificate of the custom
domain.

### Deploy a new recording

Push a tag `demo-*`, or start the `demo` workflow by hand:

```bash
git tag demo-2026-12-20 && git push origin demo-2026-12-20
```

The workflow records the tagged commit, or the branch of a manual run, and
deploys it. A deploy makes a new version of the Worker. Cloudflare moves all
traffic to it at one time, so there is no downtime.

A pull request that changes `demo/`, or the web pages the demo records
(`internal/*/pages/`), records a short demo, checks it and builds the Worker. It does not deploy.

## Run the demo on your computer

The start script puts the fake cluster's service account where Kubernetes
mounts it, `/var/run/secrets/kubernetes.io/serviceaccount`, which takes
`sudo`, and adds two lines for `pue-allocator` to `/etc/hosts`, once. The
follower listens on 127.0.0.2, which Linux answers on; on macOS, run it in
a Linux container or VM. Postgres must answer
on 127.0.0.1:55432 with `demo/conf/init.sql` loaded, MySQL on
127.0.0.1:53306 with `demo/conf/init-mysql.sql` and MongoDB on
127.0.0.1:57017 with `demo/conf/init-mongo.js`. The dispatch job's
textfiles go to `/tmp/pue-demo-files`.

```bash
docker run -d --name pue-demo-postgres -p 127.0.0.1:55432:5432 \
  -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=app \
  -v "$PWD/demo/conf/init.sql:/docker-entrypoint-initdb.d/init.sql:ro" postgres:17-alpine
docker run -d --name pue-demo-mysql -p 127.0.0.1:53306:3306 \
  -e MYSQL_ALLOW_EMPTY_PASSWORD=yes -e MYSQL_DATABASE=fulfilment mysql:8.4
docker run -d --name pue-demo-mongodb -p 127.0.0.1:57017:27017 mongo:8
# Once they answer:
docker exec -i pue-demo-mysql mysql -uroot fulfilment < demo/conf/init-mysql.sql
docker exec -i pue-demo-mongodb mongosh --quiet < demo/conf/init-mongo.js
BIN=/tmp/pue-demo-bin sh demo/build.sh
BIN=/tmp/pue-demo-bin sh demo/start.sh
cd demo && PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm ci
WARMUP_S=20 FRAMES=3 npm run record
SERVE=1 npm run check
```

Then open <http://127.0.0.1:8788>. `npm run check` without `SERVE=1` checks
the recording instead: it opens every recorded page and fails when one asks
for an answer that is not recorded, shows the demo notice without a click,
or has a script error. It also clicks **Probe** and **Debug** of each
collector and **Run** of each static target on both exporters, checks that
every link is recorded, that **Edit a copy** opens no copy, builds a metric of each
value with **Pick values** at a desktop's and a phone's size, uses the forms
that open a page, and extends the status pages' long tables and chooses each
chained collector at both sizes. It fails when the
demo refuses one that it offers. With `SHOTS=<folder>`, it also takes screenshots at a
desktop's and a phone's size.

## Change the demo

- Data: `demo/feed` (the fake backends), `demo/conf` (the collectors,
  targets, discovery and probe jobs), `demo/conf/init.sql`,
  `demo/conf/init-mysql.sql` and `demo/conf/init-mongo.js`. The rates,
  shares and delays of the world are in `demo/feed/world.go` and
  `fulfilment.go`, and again in the two SQL files: change them in all
  three.
- What the recorder clicks: `demo/record/record.ts`. Add a click only when
  it does not change anything. The probe targets are `PROBE_TARGETS` in
  `demo/src/frame.ts`.
- The demo's page and its top bar: `demo/src/shell.ts`.

Run the Worker's tests with `npm test` in `demo/` (coverage at least 80%).
