package main

// The shop runs on Google Cloud, in the project shop-prod: this file is its
// metadata server's token endpoint and its Cloud Monitoring API, as far as
// the demo's gcpmonitoring collectors ask them. What it answers is the
// world's: each region's load balancer takes the requests of the visits the
// shop counts, with more 5xx while the wallet provider is degraded; each
// warehouse's Pub/Sub subscription holds the orders it has yet to pack; and
// the containers are the fake cluster's pods, their CPU time the sum of the
// CPU use the pods' own metrics give.

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	gcpProject = "shop-prod"
	// gcpSample is how often, in seconds, each metric has a point, and
	// gcpDelay how late Cloud Monitoring has it.
	gcpSample = 60
	gcpDelay  = 60
	// requestsPerVisit are the requests a visit makes of the load balancer.
	requestsPerVisit = 12
)

// gcpSeries is a time series: its labels, and its value at a point, t
// seconds of the world, as the API writes one.
type gcpSeries struct {
	metric, resource map[string]string
	value            func(t float64) map[string]any
}

// gcpMetric is a metric type, with its series, and those of a read with
// the one aligner the demo asks of it.
type gcpMetric struct {
	name, kind, valueType, unit, resource, description string
	series                                             func() []gcpSeries
	aligner                                            string
	aligned                                            func() []gcpSeries
}

var gcpMetrics = []gcpMetric{
	{
		name: "loadbalancing.googleapis.com/https/request_count", kind: "DELTA", valueType: "INT64", unit: "1", resource: "https_lb_rule",
		description: "The number of requests served by HTTP/S load balancer.",
		series:      func() []gcpSeries { return requestSeries(requestCount) },
		aligner:     "ALIGN_RATE",
		aligned: func() []gcpSeries {
			return requestSeries(func(r region, i int, class string, t float64) map[string]any {
				return map[string]any{"doubleValue": requestRate(r, i, t) * classShare(class, t)}
			})
		},
	},
	{
		name: "loadbalancing.googleapis.com/https/total_latencies", kind: "DELTA", valueType: "DISTRIBUTION", unit: "ms", resource: "https_lb_rule",
		description: "A distribution of the latency calculated from when the request was received by the proxy until the proxy got ACK from client on last response byte.",
		series:      func() []gcpSeries { return ruleSeries(latencies) },
		aligner:     "ALIGN_PERCENTILE_95",
		aligned: func() []gcpSeries {
			return ruleSeries(func(_ region, i int, t float64) map[string]any {
				return map[string]any{"doubleValue": latencyMean(i, t) * math.Log(20)}
			})
		},
	},
	{
		name: "pubsub.googleapis.com/subscription/num_undelivered_messages", kind: "GAUGE", valueType: "INT64", unit: "1", resource: "pubsub_subscription",
		description: "Number of unacknowledged messages (a.k.a. backlog messages) in a subscription.",
		series: func() []gcpSeries {
			return queueSeries(func(w string, t float64) int {
				f := fulfilmentAt(w, t)
				return f.ordered - f.packed
			})
		},
	},
	{
		name: "pubsub.googleapis.com/subscription/oldest_unacked_message_age", kind: "GAUGE", valueType: "INT64", unit: "s", resource: "pubsub_subscription",
		description: "Age (in seconds) of the oldest unacknowledged message (a.k.a. backlog message) in a subscription.",
		series: func() []gcpSeries {
			return queueSeries(func(w string, t float64) int {
				// The region's first order not packed yet.
				r, _ := regionNamed(warehouseRegion(w))
				return int(t - float64(ordersAt(r, t-packDelay)+1)/r.rate)
			})
		},
	},
	{
		name: "kubernetes.io/container/cpu/core_usage_time", kind: "CUMULATIVE", valueType: "DOUBLE", unit: "s{CPU}", resource: "k8s_container",
		description: "Cumulative CPU usage on all cores used by the container in seconds.",
		series: func() []gcpSeries {
			return podSeries(func(p pod, t float64) map[string]any { return map[string]any{"doubleValue": podCPUSeconds(p.port, t)} })
		},
	},
	{
		name: "kubernetes.io/container/restart_count", kind: "CUMULATIVE", valueType: "INT64", unit: "1", resource: "k8s_container",
		description: "Number of times the container has restarted.",
		series: func() []gcpSeries {
			return podSeries(func(pod, float64) map[string]any { return map[string]any{"int64Value": "0"} })
		},
	},
}

// requestRate is the requests a second of a region's load balancer: those
// of the visits the shop counts.
func requestRate(r region, i int, t float64) float64 {
	return float64(activeUsersAt(r, i, t)*visitsPerUser*requestsPerVisit) / 3600
}

var responseClasses = []string{"200", "300", "400", "500"}

// classShare is the share of the requests answered with a class of status.
func classShare(class string, t float64) float64 {
	failed := 0.002
	if providerStateAt(providers[1], t) == "degraded" {
		failed = 0.012
	}
	switch class {
	case "300":
		return 0.05
	case "400":
		return 0.02
	case "500":
		return failed
	}
	return 1 - 0.05 - 0.02 - failed
}

// requestCount is the requests of a class in the minute that ends at t.
func requestCount(r region, i int, class string, t float64) map[string]any {
	total := int(requestRate(r, i, t) * gcpSample)
	n := split(total, []string{"300", "400", "500", "200"}, func(c string) float64 { return classShare(c, t) })
	return map[string]any{"int64Value": strconv.Itoa(n[class])}
}

// latencyMean is the mean latency of a load balancer, in ms. The latencies
// fall off exponentially, so their 95th percentile is ln 20 times it.
func latencyMean(i int, t float64) float64 { return 65 + 15*waveAt(t, 1800, float64(i)+1) }

// latencies is the distribution of the latencies of the requests in the
// minute that ends at t, in buckets that double from 8 ms.
func latencies(r region, i int, t float64) map[string]any {
	const finite, scale = 9, 8.0
	total := int(requestRate(r, i, t) * gcpSample)
	mean := latencyMean(i, t)
	counts := make([]string, 0, finite+2)
	below := 0
	for b := range finite + 1 {
		n := int(math.Round(float64(total) * (1 - math.Exp(-scale*math.Pow(2, float64(b))/mean))))
		counts = append(counts, strconv.Itoa(n-below))
		below = n
	}
	counts = append(counts, strconv.Itoa(total-below))
	return map[string]any{"distributionValue": map[string]any{
		"count": strconv.Itoa(total), "mean": mean,
		"bucketOptions": map[string]any{"exponentialBuckets": map[string]any{"numFiniteBuckets": finite, "growthFactor": 2, "scale": scale}},
		"bucketCounts":  counts,
	}}
}

// ruleSeries is a series for each region's forwarding rule.
func ruleSeries(value func(r region, i int, t float64) map[string]any) []gcpSeries {
	out := make([]gcpSeries, 0, len(regions))
	for i, r := range regions {
		out = append(out, gcpSeries{resource: map[string]string{"forwarding_rule_name": "shop-" + r.name, "url_map_name": "shop"}, value: func(t float64) map[string]any { return value(r, i, t) }})
	}
	return out
}

// requestSeries is a series for each forwarding rule and class of status.
func requestSeries(value func(r region, i int, class string, t float64) map[string]any) []gcpSeries {
	var out []gcpSeries
	for _, class := range responseClasses {
		for _, s := range ruleSeries(func(r region, i int, t float64) map[string]any { return value(r, i, class, t) }) {
			s.metric = map[string]string{"response_code_class": class}
			out = append(out, s)
		}
	}
	return out
}

// queueSeries is a series for each warehouse's subscription to the orders
// it packs.
func queueSeries(value func(w string, t float64) int) []gcpSeries {
	out := make([]gcpSeries, 0, len(warehouses))
	for _, w := range warehouses {
		out = append(out, gcpSeries{resource: map[string]string{"subscription_id": "pack-" + w}, value: func(t float64) map[string]any {
			return map[string]any{"int64Value": strconv.Itoa(value(w, t))}
		}})
	}
	return out
}

// podSeries is a series for each pod's container.
func podSeries(value func(p pod, t float64) map[string]any) []gcpSeries {
	out := make([]gcpSeries, 0, len(pods))
	for _, p := range pods {
		out = append(out, gcpSeries{resource: map[string]string{
			"location": "europe-west3", "cluster_name": "shop", "namespace_name": "shop", "pod_name": p.app + "-0", "container_name": p.app,
		}, value: func(t float64) map[string]any { return value(p, t) }})
	}
	return out
}

// podCPUSeconds is the CPU time a pod used by t: the sum, since the world
// began, of the CPU in use that its own metrics give (podCPU).
func podCPUSeconds(port int, t float64) float64 {
	w := 2 * math.Pi / podCPUPeriod
	return 0.5*t - 0.4/w*(math.Cos(w*t+float64(port))-math.Cos(float64(port)))
}

// googleCloud adds the metadata server's token endpoint and the API to mux.
func googleCloud(mux *http.ServeMux) {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw) // never fails
	token := hex.EncodeToString(raw)
	mux.HandleFunc("GET /computeMetadata/v1/instance/service-accounts/default/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata-Flavor") != "Google" {
			http.Error(w, "Missing Metadata-Flavor:Google header.", http.StatusForbidden)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"access_token": token, "expires_in": 3599, "token_type": "Bearer"})
	})
	api := func(answer http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Header.Get("Authorization") != "Bearer "+token:
				googleRefuses(w, http.StatusUnauthorized, "UNAUTHENTICATED", "Request had invalid authentication credentials.")
			case r.PathValue("project") != gcpProject:
				googleRefuses(w, http.StatusForbidden, "PERMISSION_DENIED", "The fake Google Cloud has the project "+gcpProject+" alone.")
			default:
				answer(w, r)
			}
		}
	}
	mux.HandleFunc("GET /v3/projects/{project}/metricDescriptors", api(gcpDescriptors))
	mux.HandleFunc("GET /v3/projects/{project}/timeSeries", api(gcpTimeSeries))
}

func googleRefuses(w http.ResponseWriter, code int, status, message string) {
	writeJSON(w, code, map[string]any{"error": map[string]any{"code": code, "status": status, "message": message}})
}

var (
	gcpPrefixIs = regexp.MustCompile(`^metric\.type = starts_with\("([^"]*)"\)$`)
	gcpTypeIs   = regexp.MustCompile(`^metric\.type = "([^"]*)"( AND project = "` + gcpProject + `")?$`)
)

// gcpDescriptors answers metricDescriptors.list by the start of a type.
func gcpDescriptors(w http.ResponseWriter, r *http.Request) {
	m := gcpPrefixIs.FindStringSubmatch(r.URL.Query().Get("filter"))
	if m == nil {
		googleRefuses(w, http.StatusBadRequest, "INVALID_ARGUMENT", "The fake Cloud Monitoring lists by metric.type = starts_with(...) alone.")
		return
	}
	found := []map[string]any{}
	for _, d := range gcpMetrics {
		if strings.HasPrefix(d.name, m[1]) {
			found = append(found, map[string]any{
				"name": "projects/" + gcpProject + "/metricDescriptors/" + d.name, "type": d.name, "metricKind": d.kind, "valueType": d.valueType, "unit": d.unit, "description": d.description,
				"metadata":               map[string]string{"samplePeriod": fmt.Sprintf("%ds", gcpSample), "ingestDelay": fmt.Sprintf("%ds", gcpDelay)},
				"monitoredResourceTypes": []string{d.resource},
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"metricDescriptors": found})
}

// gcpTimeSeries answers timeSeries.list of one type: its points, one a
// minute, within the window asked, the newest first.
func gcpTimeSeries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m := gcpTypeIs.FindStringSubmatch(q.Get("filter"))
	start, errStart := time.Parse(time.RFC3339, q.Get("interval.startTime"))
	end, errEnd := time.Parse(time.RFC3339, q.Get("interval.endTime"))
	if m == nil || errStart != nil || errEnd != nil || end.Sub(start) > time.Hour {
		googleRefuses(w, http.StatusBadRequest, "INVALID_ARGUMENT", "The fake Cloud Monitoring reads one metric.type over an hour at most.")
		return
	}
	for _, d := range gcpMetrics {
		if d.name != m[1] {
			continue
		}
		kind, valueType, unit, series := d.kind, d.valueType, d.unit, d.series
		if aligner := q.Get("aggregation.perSeriesAligner"); aligner != "" {
			if aligner != d.aligner {
				googleRefuses(w, http.StatusBadRequest, "INVALID_ARGUMENT", "The fake Cloud Monitoring does not align "+d.name+" with "+aligner+".")
				return
			}
			kind, valueType, series = "GAUGE", "DOUBLE", d.aligned
			if aligner == "ALIGN_RATE" {
				unit = "1/s"
			}
		}
		out := []map[string]any{}
		for _, s := range series() {
			points := []map[string]any{}
			for at := end.Truncate(gcpSample * time.Second); at.After(start); at = at.Add(-gcpSample * time.Second) {
				interval := map[string]string{"startTime": at.Format(time.RFC3339), "endTime": at.Format(time.RFC3339)}
				switch kind {
				case "DELTA":
					interval["startTime"] = at.Add(-gcpSample * time.Second).Format(time.RFC3339)
				case "CUMULATIVE":
					interval["startTime"] = epoch0.Format(time.RFC3339)
				}
				points = append(points, map[string]any{"interval": interval, "value": s.value(at.Sub(epoch0).Seconds())})
			}
			if len(points) == 0 {
				continue
			}
			s.resource["project_id"] = gcpProject
			out = append(out, map[string]any{
				"metric": map[string]any{"type": d.name, "labels": s.metric}, "resource": map[string]any{"type": d.resource, "labels": s.resource},
				"metricKind": kind, "valueType": valueType, "unit": unit, "points": points,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"timeSeries": out, "unit": unit})
		return
	}
	googleRefuses(w, http.StatusNotFound, "NOT_FOUND", "Cannot find metric(s) that match type = \""+m[1]+"\".")
}
