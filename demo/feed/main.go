// Command feed runs the fake backends of the demo (docs/DEMO.md): shops
// that answer JSON, nodes that answer Prometheus metrics, an inventory as
// CSV, a payment gateway's XML, a status page's HTML, warehouse telemetry
// in InfluxDB line protocol, a checkout log as NDJSON, a memcached-like
// session cache over TCP, the warehouses' machines over Modbus TCP, MQTT
// and OPC UA (industrial.go), the dispatch job's textfiles (fulfilment.go)
// and API (dispatch.go),
// the warehouses' queues in a Redis (redis.go), the shop's events in a Kafka
// cluster (kafka.go), the reports the shop's jobs
// upload to an S3 bucket (bucket.go),
// Google Cloud's metadata server and Cloud Monitoring API (googlecloud.go),
// an HTTP service discovery list, a Kubernetes API server with a few pods
// and Deployments, and an OTLP/HTTP receiver that takes everything and
// keeps nothing. All of it tells one story, from one clock (world.go),
// which the demo's Postgres and MySQL follow too (conf/init.sql,
// conf/init-mysql.sql); the MongoDB has the shop's catalogue
// (conf/init-mongo.js). Every server listens on 127.0.0.1 only. The demo records the
// exporters' pages while they scrape these backends; the deployed demo has
// none of them.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Ports of the fake backends.
const (
	targetsPort = 8190
	otlpPort    = 4318
	kubePort    = 8443
	cachePort   = 11211
	redisPort   = 56379
	bucketPort  = 9000
)

// node is a fake host that answers Prometheus metrics on its port.
type node struct {
	port int
	role string
	zone string
}

// nodes are what the HTTP service discovery lists.
var nodes = []node{
	{8191, "web", "a"}, {8192, "web", "b"}, {8193, "web", "a"}, {8194, "db", "b"},
}

// fileNodes are listed by the file service discovery (demo/conf/sd).
var fileNodes = []int{8195, 8196}

// pod is a pod of the fake cluster, whose metrics port is port. A sliced
// pod is behind a Service, so an EndpointSlice lists it; the others ask to
// be scraped through prometheus.io annotations.
type pod struct {
	port   int
	app    string
	sliced bool
}

var pods = []pod{
	{8197, "catalog", true}, {8198, "cart", true}, {8199, "mailer", false}, {8200, "indexer", false},
}

func main() {
	dir := flag.String("kube-dir", "", "the folder to write the fake cluster's CA certificate (ca.crt), token and namespace to, as a pod has them mounted")
	files := flag.String("files-dir", "", "the folder to write the dispatch job's textfiles to")
	flag.Parse()
	if *dir == "" || *files == "" {
		fmt.Fprintln(os.Stderr, "feed: -kube-dir and -files-dir are required")
		os.Exit(2)
	}
	if err := run(*dir, *files); err != nil {
		fmt.Fprintln(os.Stderr, "feed:", err)
		os.Exit(1)
	}
}

func run(dir, files string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	kubeTLS, token, err := writeServiceAccount(dir)
	if err != nil {
		return err
	}
	servers := []*http.Server{
		server(targetsPort, targets()),
		server(otlpPort, http.HandlerFunc(otlp)),
		server(bucketPort, bucket()),
	}
	kube := server(kubePort, kubeAPI(token))
	kube.TLSConfig = kubeTLS
	for _, n := range nodes {
		servers = append(servers, server(n.port, metrics(n.port)))
	}
	for _, p := range fileNodes {
		servers = append(servers, server(p, metrics(p)))
	}
	for _, p := range pods {
		servers = append(servers, server(p.port, metrics(p.port)))
	}
	listeners := map[int]func(net.Listener) error{cachePort: serveCache, redisPort: serveRedis, modbusPort: serveModbus, mqttPort: serveMQTT}
	for id := 1; id <= kafkaBrokers; id++ {
		listeners[kafkaPort+id-1] = serveKafka(id)
	}
	errs := make(chan error, len(servers)+len(listeners)+2)
	for port, serve := range listeners {
		l, err := listen(port)
		if err != nil {
			return err
		}
		defer l.Close()
		go func() { errs <- serve(l) }()
	}
	startPackingLines()
	stopFiles := make(chan struct{})
	defer close(stopFiles)
	go func() { errs <- writeDispatchFiles(files, stopFiles) }()
	for _, s := range servers {
		go func() { errs <- s.ListenAndServe() }()
	}
	go func() { errs <- kube.ListenAndServeTLS("", "") }()
	slog.Info("the demo feed is up", "targets", fmt.Sprintf("http://127.0.0.1:%d", targetsPort))
	select {
	case <-ctx.Done():
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	for _, s := range append(servers, kube) {
		_ = s.Close()
	}
	return nil
}

func server(port int, h http.Handler) *http.Server {
	return &http.Server{Addr: fmt.Sprintf("127.0.0.1:%d", port), Handler: h, ReadHeaderTimeout: 5 * time.Second}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// targets serves the shops, the inventory, the dispatch API, Google Cloud and the service
// discovery list.
func targets() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /shop/{region}/stats", shop)
	mux.HandleFunc("GET /inventory.csv", inventory)
	mux.HandleFunc("GET /payments/status.xml", payments)
	mux.HandleFunc("GET /status.html", statusPage)
	mux.HandleFunc("GET /telemetry/warehouses.influx", telemetry)
	mux.HandleFunc("GET /logs/checkout.ndjson", checkoutLog)
	dispatchAPI(mux)
	googleCloud(mux)
	mux.HandleFunc("GET /sd/nodes", func(w http.ResponseWriter, _ *http.Request) {
		groups := make([]map[string]any, 0, len(nodes))
		for _, n := range nodes {
			groups = append(groups, map[string]any{
				"targets": []string{fmt.Sprintf("127.0.0.1:%d", n.port)},
				"labels":  map[string]string{"role": n.role, "zone": n.zone},
			})
		}
		writeJSON(w, http.StatusOK, groups)
	})
	return mux
}

// otlp takes any OTLP/HTTP export and answers that all of it was taken.
func otlp(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 16<<20))
	if r.Header.Get("Content-Type") == "application/x-protobuf" {
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// The lists of the fake cluster's API server: the path, the API version and
// the kind of each.
var lists = map[string][3]string{
	"pods":           {"/api/v1/namespaces/shop/pods", "v1", "PodList"},
	"endpointslices": {"/apis/discovery.k8s.io/v1/namespaces/shop/endpointslices", "discovery.k8s.io/v1", "EndpointSliceList"},
	"deployments":    {"/apis/apps/v1/namespaces/shop/deployments", "apps/v1", "DeploymentList"},
}

// kubeAPI answers the three lists the demo asks for, behind the token.
func kubeAPI(token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			writeJSON(w, http.StatusUnauthorized, kubeStatus("Unauthorized", "Unauthorized", http.StatusUnauthorized))
			return
		}
		for kind, l := range lists {
			if l[0] == r.URL.Path {
				writeJSON(w, http.StatusOK, kubeList(kind, r.URL.Query().Get("labelSelector")))
				return
			}
		}
		writeJSON(w, http.StatusNotFound, kubeStatus("NotFound", "the fake cluster has no "+r.URL.Path, http.StatusNotFound))
	})
}

func kubeStatus(reason, message string, code int) map[string]any {
	return map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": reason, "message": message, "code": code}
}

func kubeList(kind, selector string) map[string]any {
	items := []map[string]any{}
	for _, p := range pods {
		labels := map[string]string{"app": p.app, "tier": "worker"}
		if p.sliced {
			labels["tier"] = "web"
		}
		if !matches(labels, selector) {
			continue
		}
		meta := map[string]any{"name": p.app + "-0", "namespace": "shop", "uid": fmt.Sprintf("00000000-0000-4000-8000-%012d", p.port), "labels": labels}
		switch kind {
		case "deployments":
			deployment := map[string]any{"name": p.app, "namespace": "shop", "labels": labels}
			// One replica each, as the fake cluster has one pod of each app.
			items = append(items, map[string]any{"metadata": deployment, "spec": map[string]any{"replicas": 1}, "status": map[string]any{"replicas": 1, "readyReplicas": 1, "availableReplicas": 1}})
		case "pods":
			items = append(items, podItem(p, meta))
		case "endpointslices":
			if p.sliced {
				items = append(items, sliceItem(p, labels))
			}
		}
	}
	return map[string]any{"kind": lists[kind][2], "apiVersion": lists[kind][1], "metadata": map[string]any{"resourceVersion": "1"}, "items": items}
}

// matches reports whether labels has every key=value of a label selector.
func matches(labels map[string]string, selector string) bool {
	for want := range strings.SplitSeq(selector, ",") {
		if want == "" {
			continue
		}
		k, v, _ := strings.Cut(want, "=")
		if labels[k] != strings.TrimPrefix(v, "=") {
			return false
		}
	}
	return true
}

func podItem(p pod, meta map[string]any) map[string]any {
	notes := map[string]string{}
	if !p.sliced {
		notes = map[string]string{"prometheus.io/scrape": "true", "prometheus.io/collector": "node_metrics", "prometheus.io/port": "metrics"}
	}
	meta["annotations"] = notes
	return map[string]any{
		"metadata": meta,
		"spec": map[string]any{"nodeName": "fake-node-1", "containers": []any{map[string]any{
			"name": p.app, "ports": []any{map[string]any{"name": "metrics", "containerPort": p.port, "protocol": "TCP"}},
		}}},
		"status": map[string]any{"phase": "Running", "podIP": "127.0.0.1", "podIPs": []any{map[string]string{"ip": "127.0.0.1"}},
			"conditions": []any{map[string]string{"type": "Ready", "status": "True"}}},
	}
}

func sliceItem(p pod, labels map[string]string) map[string]any {
	sliceLabels := map[string]string{"kubernetes.io/service-name": p.app}
	maps.Copy(sliceLabels, labels)
	return map[string]any{
		"metadata":    map[string]any{"name": p.app + "-fake1", "namespace": "shop", "labels": sliceLabels},
		"addressType": "IPv4",
		"ports":       []any{map[string]any{"name": "metrics", "port": p.port, "protocol": "TCP"}},
		"endpoints": []any{map[string]any{
			"addresses": []string{"127.0.0.1"}, "conditions": map[string]bool{"ready": true}, "nodeName": "fake-node-1",
			"targetRef": map[string]string{"kind": "Pod", "name": p.app + "-0", "namespace": "shop"},
		}},
	}
}

// writeServiceAccount makes the fake cluster's certificate and token, and
// writes the CA certificate, the token and the namespace to dir as a pod
// has them mounted. It returns the API server's TLS configuration.
func writeServiceAccount(dir string) (*tls.Config, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, "", err
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "fake-kubernetes"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(7 * 24 * time.Hour),
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, "", err
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", err
	}
	token := hex.EncodeToString(raw)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", err
	}
	files := map[string][]byte{
		"ca.crt":    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		"token":     []byte(token),
		"namespace": []byte("shop"),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return nil, "", err
		}
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, token, nil
}
