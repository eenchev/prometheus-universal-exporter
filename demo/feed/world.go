package main

// The demo's world: one shop that sells three products in three regions,
// from four warehouses, paid through three payment providers. Every fake
// backend reads it at the moment it answers, from one clock, so what the
// collectors scrape agrees: a region's orders in the shop's JSON are its
// countries' orders in Postgres (conf/init.sql computes them from the same
// clock and rates), the shop's stock is the sum of its warehouses' in the
// inventory CSV, the payment providers' transactions add up to the orders,
// and the status page shows the provider the gateway calls degraded as
// degraded.

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"
)

// epoch0 is when the demo's world began; conf/init.sql has the same.
var epoch0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// worldSeconds is the time since epoch0, in seconds.
func worldSeconds() float64 { return time.Since(epoch0).Seconds() }

// wave is a value that moves between 0 and 1 with the given period in
// seconds, shifted by phase, so the demo's charts and numbers change.
func wave(period, phase float64) float64 { return waveAt(worldSeconds(), period, phase) }

// waveAt is wave at t seconds of the world.
func waveAt(t, period, phase float64) float64 {
	return 0.5 + 0.5*math.Sin(2*math.Pi*t/period+phase)
}

type country struct {
	code  string
	share float64
}

type region struct {
	name     string
	currency string
	// rate is the orders a second, basket the average order's value.
	rate, basket float64
	users        float64
	countries    []country
	warehouses   []string
}

// regions are the shop's; conf/init.sql has the same rates, baskets and
// shares.
var regions = []region{
	{"eu", "EUR", 0.06, 118.40, 420, []country{{"BG", 0.2}, {"DE", 0.5}, {"FR", 0.3}}, []string{"sofia", "berlin"}},
	{"us", "USD", 0.035, 142.10, 260, []country{{"US", 1}}, []string{"newark"}},
	{"apac", "SGD", 0.025, 97.30, 180, []country{{"JP", 0.6}, {"SG", 0.4}}, []string{"singapore"}},
}

func regionNamed(name string) (region, bool) {
	for _, r := range regions {
		if r.name == name {
			return r, true
		}
	}
	return region{}, false
}

type product struct {
	name, sku string
	price     float64
}

var products = []product{{"lamp", "LMP-01", 49}, {"chair", "CHR-02", 129}, {"desk", "DSK-03", 349}}

var warehouses = []string{"sofia", "berlin", "newark", "singapore"}

func warehouseRegion(w string) string {
	for _, r := range regions {
		if slices.Contains(r.warehouses, w) {
			return r.name
		}
	}
	return ""
}

func index(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

// orders is a region's orders since epoch0.
func orders(r region) int { return ordersAt(r, worldSeconds()) }

// countryOrders splits a region's orders between its countries, as
// conf/init.sql does.
func countryOrders(r region) map[string]int {
	codes, shares := make([]string, len(r.countries)), map[string]float64{}
	for i, c := range r.countries {
		codes[i], shares[c.code] = c.code, c.share
	}
	return split(orders(r), codes, func(c string) float64 { return shares[c] })
}

func allOrders() int { return allOrdersAt(worldSeconds()) }

// allOrdersAt is allOrders at t seconds of the world.
func allOrdersAt(t float64) int {
	n := 0
	for _, r := range regions {
		n += ordersAt(r, t)
	}
	return n
}

// stockCount is how often, in seconds, the warehouses count their stock.
// The shop's JSON and the inventory CSV both serve the last count, so two
// scrapes of them seconds apart agree unless a count fell between them.
const stockCount = 300

// quantity is what a warehouse held of a product at its last stock count.
func quantity(w string, p int) int {
	i := float64(index(warehouses, w))
	at := math.Floor(worldSeconds()/stockCount) * stockCount
	period := 3600 + float64(p)*600
	return int(40 + 360*(0.5+0.5*math.Sin(2*math.Pi*at/period+i*1.7+float64(p))))
}

// activeUsers are a region's users on the site now, its index in regions
// shifting its wave. The wave is slow, half an hour, so the session cache,
// scraped seconds after the shop, counts nearly the same users.
func activeUsers(r region, i int) int { return activeUsersAt(r, i, worldSeconds()) }

// activeUsersAt is activeUsers at t seconds of the world.
func activeUsersAt(r region, i int, t float64) int {
	return int(r.users * (0.7 + 0.6*waveAt(t, 1800, float64(i))))
}

// visitsPerUser are the visits of an hour for each user on the site now.
const visitsPerUser = 14

// provider is a payment provider, with its share of the payments.
type provider struct {
	id    string
	share float64
	phase float64
}

var providers = []provider{{"cardpay", 0.62, 0}, {"wallet", 0.27, 2}, {"bankwire", 0.11, 4}}

// providerState is operational, or degraded for a while now and then: the
// wallet for about five minutes of each quarter of an hour, the others for
// under two minutes. The gateway's XML and the status page, scraped seconds
// apart, then disagree only for those seconds after a change.
func providerState(p provider) string { return providerStateAt(p, worldSeconds()) }

// providerStateAt is providerState at t seconds of the world.
func providerStateAt(p provider, t float64) string {
	limit := 0.97
	if p.id == "wallet" {
		limit = 0.7
	}
	if waveAt(t, 900, p.phase) > limit {
		return "degraded"
	}
	return "operational"
}

func providerLatencyMs(p provider) int {
	ms := 90 + 60*wave(53, p.phase)
	if providerState(p) == "degraded" {
		ms *= 6
	}
	return int(ms)
}

func shop(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("region")
	switch name {
	case "flaky":
		// Answers as us does, but for 20 seconds of every minute, when it
		// is down: about one scrape in three fails.
		if int(worldSeconds()/20)%3 == 0 {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "fake outage, back within 20 s"})
			return
		}
		name = "us"
	case "slow":
		// Answers as eu does, after about a second, so its scrapes are
		// exported as traces.
		time.Sleep(time.Duration(900+int(300*wave(7, 0))) * time.Millisecond)
		name = "eu"
	}
	reg, ok := regionNamed(name)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no region " + name})
		return
	}
	phase := float64(index([]string{"eu", "us", "apac"}, name))
	users := activeUsers(reg, int(phase))
	visits := users * visitsPerUser
	carts := int(float64(visits) * (0.18 + 0.04*wave(1200, phase)))
	checkouts := int(float64(carts) * (0.42 + 0.08*wave(1500, phase)))
	stock := make([]map[string]any, 0, len(products))
	for j, p := range products {
		count := 0
		for _, h := range reg.warehouses {
			count += quantity(h, j)
		}
		stock = append(stock, map[string]any{"product": p.name, "sku": p.sku, "count": count})
	}
	countries := []map[string]any{}
	split := countryOrders(reg)
	for _, c := range reg.countries {
		countries = append(countries, map[string]any{"code": c.code, "orders": split[c.code]})
	}
	n := orders(reg)
	writeJSON(w, http.StatusOK, map[string]any{
		"region":       name,
		"currency":     reg.currency,
		"updated_at":   time.Now().UTC().Format(time.RFC3339),
		"orders":       n,
		"revenue":      math.Round(float64(n)*reg.basket*100) / 100,
		"active_users": users,
		"funnel":       map[string]int{"visits": visits, "carts": carts, "checkouts": checkouts},
		"latency":      map[string]string{"p50": shopLatency(int(phase), 0.5), "p95": shopLatency(int(phase), 0.95)},
		"stock":        stock,
		"countries":    countries,
	})
}

// edgeLatency is what the load balancer adds to the shop's latency, in ms.
const edgeLatency = 15

// shopLatency is a quantile of the shop's response time in a region, its
// index in regions: what the region's load balancer measures (latencyMean)
// less the way through it.
func shopLatency(i int, quantile float64) string {
	return fmt.Sprintf("%dms", int(-latencyMean(i, worldSeconds())*math.Log(1-quantile))-edgeLatency)
}

func inventory(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/csv")
	var b strings.Builder
	b.WriteString("warehouse,region,sku,product,quantity,reserved\n")
	for _, h := range warehouses {
		for j, p := range products {
			q := quantity(h, j)
			fmt.Fprintf(&b, "%s,%s,%s,%s,%d,%d\n", h, warehouseRegion(h), p.sku, p.name, q, q/10)
		}
	}
	_, _ = io.WriteString(w, b.String())
}

// podCPUPeriod is the period of the CPU use a node or a pod gives, in
// seconds.
const podCPUPeriod = 45

// metrics serves a fake node's or pod's Prometheus metrics, with a
// histogram of its requests' durations whose count is its requests.
func metrics(port int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		t := worldSeconds()
		p := float64(port)
		ok := int(t * float64(port%7+1) / 10)
		failed := int(t / 2000)
		fmt.Fprintf(w, `# HELP fake_node_cpu_ratio CPU in use.
# TYPE fake_node_cpu_ratio gauge
fake_node_cpu_ratio %.3f
# HELP fake_node_requests_total Requests served.
# TYPE fake_node_requests_total counter
fake_node_requests_total{code="200"} %d
fake_node_requests_total{code="500"} %d
# HELP fake_node_memory_bytes Memory in use.
# TYPE fake_node_memory_bytes gauge
fake_node_memory_bytes %d
# HELP fake_node_request_duration_seconds How long requests took.
# TYPE fake_node_request_duration_seconds histogram
`, 0.1+0.8*wave(podCPUPeriod, p), ok, failed, int(2e8+4e8*wave(120, p)))
		total := ok + failed
		for _, b := range []struct {
			le    string
			share float64
		}{{"0.025", 0.31}, {"0.05", 0.58}, {"0.1", 0.79}, {"0.25", 0.93}, {"0.5", 0.98}, {"1", 0.995}} {
			fmt.Fprintf(w, "fake_node_request_duration_seconds_bucket{le=%q} %d\n", b.le, int(float64(total)*b.share))
		}
		fmt.Fprintf(w, "fake_node_request_duration_seconds_bucket{le=\"+Inf\"} %d\nfake_node_request_duration_seconds_sum %.3f\nfake_node_request_duration_seconds_count %d\n",
			total, float64(total)*0.061, total)
	})
}

// providerPayments is how many payments each provider took at t seconds of the
// world: the orders split as the countries and warehouses are, so that they
// add up to the orders exactly.
func providerPayments(t float64) map[string]int {
	ids := make([]string, len(providers))
	shares := map[string]float64{}
	for i, p := range providers {
		ids[i], shares[p.id] = p.id, p.share
	}
	return split(allOrdersAt(t), ids, func(id string) float64 { return shares[id] })
}

// payments answers the gateway's status as XML in two namespaces: each
// provider's state, its share of the orders as transactions, its declines
// and its latency.
func payments(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/xml")
	var b strings.Builder
	fmt.Fprintf(&b, `<?xml version="1.0" encoding="UTF-8"?>
<gw:gateway xmlns:gw="urn:demo:payments:gateway" xmlns:p="urn:demo:payments:provider" generated="%s">
  <gw:providers>
`, time.Now().UTC().Format(time.RFC3339))
	byProvider := providerPayments(worldSeconds())
	for _, p := range providers {
		tx := byProvider[p.id]
		fmt.Fprintf(&b, `    <p:provider id="%s" state="%s">
      <p:transactions>%d</p:transactions>
      <p:declines>%d</p:declines>
      <p:latency unit="ms">%d</p:latency>
    </p:provider>
`, p.id, providerState(p), tx, tx/40, providerLatencyMs(p))
	}
	b.WriteString("  </gw:providers>\n</gw:gateway>\n")
	_, _ = io.WriteString(w, b.String())
}

// statusPage answers the shop's public status page, as HTML for people:
// the components, the payment providers among them as the gateway reports
// them, with their uptime over 30 days. The uptimes are ones that a hundredth
// of prints short: 99.93 would show as 0.9993000000000001.
func statusPage(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	type row struct{ name, state, uptime string }
	rows := []row{{"Storefront", "operational", "99.98"}, {"Search", "operational", "99.95"}, {"Checkout", "operational", "99.97"}}
	for _, p := range providers {
		rows = append(rows, row{"Payments: " + p.id, providerState(p), map[string]string{"cardpay": "99.98", "wallet": "99.71", "bankwire": "99.92"}[p.id]})
	}
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>Shop status</title></head>
<body>
<h1>Shop status</h1>
<table id="components">
<tr><th>Component</th><th>Status</th><th>Uptime, 30 days</th></tr>
`)
	for _, r := range rows {
		fmt.Fprintf(&b, "<tr class=\"component\"><td class=\"name\">%s</td><td class=\"status\">%s</td><td class=\"uptime\"><span class=\"value\">%s</span>%%</td></tr>\n", r.name, r.state, r.uptime)
	}
	fmt.Fprintf(&b, "</table>\n<p>Updated <time datetime=%q>just now</time>.</p>\n</body></html>\n", time.Now().UTC().Format(time.RFC3339))
	_, _ = io.WriteString(w, b.String())
}

// telemetry answers the warehouses' sensors in InfluxDB line protocol, as
// Telegraf would write them: the climate of each zone, the loading docks
// and the power draw.
func telemetry(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	ns := time.Now().UnixNano()
	var b strings.Builder
	for i, h := range warehouses {
		f := float64(i)
		reg := warehouseRegion(h)
		fmt.Fprintf(&b, "climate,warehouse=%s,region=%s,zone=cold temperature=%.2f,humidity=%.1f %d\n", h, reg, coldTemperature(i), coldHumidity(i), ns)
		fmt.Fprintf(&b, "climate,warehouse=%s,region=%s,zone=dry temperature=%.2f,humidity=%.1f %d\n", h, reg, 18+4*wave(170, f+1), 35+8*wave(190, f+1), ns)
		fmt.Fprintf(&b, "docks,warehouse=%s,region=%s open=%di,total=6i %d\n", h, reg, docksOpen(i), ns)
		fmt.Fprintf(&b, "power,warehouse=%s,region=%s draw_kw=%.1f,on_battery=%t %d\n", h, reg, powerDraw(i), false, ns)
	}
	_, _ = io.WriteString(w, b.String())
}

// checkoutLog answers the checkout API's last minute of requests as NDJSON,
// the same for ten seconds at a time. A degraded payment provider makes
// payments slower and failing more often.
func checkoutLog(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	now := time.Now().UTC().Truncate(10 * time.Second)
	seed := uint64(max(now.Unix(), 0))    // #nosec G115 -- a time after 1970
	rng := rand.New(rand.NewPCG(seed, 7)) // #nosec G404 -- fake data
	slow := providerState(providers[1]) == "degraded"
	routes := []string{"/api/cart", "/api/cart", "/api/cart", "/api/checkout", "/api/checkout", "/api/pay"}
	var b strings.Builder
	for i := range 60 {
		route := routes[rng.IntN(len(routes))]
		ms := 15 + rng.ExpFloat64()*35
		status := 200
		switch route {
		case "/api/checkout":
			ms += 40
			status = 201
		case "/api/pay":
			ms += 120
			if slow {
				ms *= 5
			}
			switch x := rng.Float64(); {
			case x < 0.06 || slow && x < 0.2:
				status = 502
			case x < 0.12:
				status = 402
			}
		}
		at := now.Add(-time.Duration(60-i) * time.Second)
		fmt.Fprintf(&b, `{"ts":%q,"method":"POST","route":%q,"status":%d,"duration":"%dms","bytes":%d}`+"\n",
			at.Format(time.RFC3339), route, status, int(ms), 200+rng.IntN(1800))
	}
	_, _ = io.WriteString(w, b.String())
}

// serveCache answers memcached's "stats" over TCP, as the shop's session
// cache: its items are the active users' sessions, and its hits grow with
// the orders.
func serveCache(l net.Listener) error {
	return accept(l, func(conn net.Conn) {
		r := bufio.NewReader(conn)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			switch strings.TrimSpace(line) {
			case "stats":
				_, _ = io.WriteString(conn, cacheStats())
			case "quit":
				return
			default:
				_, _ = io.WriteString(conn, "ERROR\r\n")
			}
		}
	})
}

func cacheStats() string {
	t := worldSeconds()
	n := allOrders()
	sessions := 0
	for i, r := range regions {
		sessions += activeUsers(r, i)
	}
	stats := [][2]any{
		{"uptime", int(t)}, {"curr_connections", 12 + sessions/40}, {"total_connections", int(t / 3)},
		{"curr_items", sessions}, {"bytes", sessions * 2300}, {"limit_maxbytes", 64 << 20},
		{"cmd_get", n*43 + n/7}, {"cmd_set", n * 9}, {"cmd_flush", 0}, {"cmd_touch", n * 2},
		{"get_hits", n * 43}, {"get_misses", n / 7}, {"evictions", n / 900},
		{"bytes_read", n * 9 * 2300}, {"bytes_written", n * 43 * 2300},
	}
	var b strings.Builder
	for _, s := range stats {
		fmt.Fprintf(&b, "STAT %s %d\r\n", s[0], s[1])
	}
	b.WriteString("END\r\n")
	return b.String()
}
