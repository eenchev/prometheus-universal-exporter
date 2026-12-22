package opcua

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/opcuawire"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

func machine(t *testing.T, configure func(*opcuawire.StandIn)) *opcuawire.StandIn {
	t.Helper()
	return opcuawire.NewStandIn(t, func(s *opcuawire.StandIn) {
		s.Values = map[string]any{"ns=2;s=Spindle/Speed": 1200.5, "ns=2;s=Running": true, "ns=2;s=Phases": []float64{230, 231}}
		if configure != nil {
			configure(s)
		}
	})
}

func opcuaCollector(t *testing.T, own OPCUAConfig, request func(*model.RequestConfig)) *model.Collector {
	t.Helper()
	c := &model.Collector{Name: "mill", Request: model.RequestConfig{Type: fetch.RequestTypeOPCUA, Own: own}}
	if request != nil {
		request(&c.Request)
	}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	return c
}

var millNodes = []OPCUANode{{Name: "speed", NodeID: "ns=2;s=Spindle/Speed"}, {Name: "running", NodeID: "ns=2;s=Running"}, {Name: "phases", NodeID: "ns=2;s=Phases"}}

func scrape(t *testing.T, c *model.Collector, target string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(fetch.WithTypeCounts(context.Background(), &fetch.TypeCounts{}), 10*time.Second)
	defer cancel()
	resp, err := fetch.FetchCollector(ctx, target, c, fetch.RequestOverrides{}, nil)
	if err != nil {
		return "", err
	}
	var doc map[string]any
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(doc)
	return string(out), nil
}

// writePEM writes der as a PEM file of kind in dir.
func writePEM(t *testing.T, dir, name, kind string, der []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Anonymously, over a channel of policy None, a scrape reads every node's
// value under its name; when the server has none of the nodes, the scrape
// fails, naming the first.
func TestAnOPCUAScrapeOfPolicyNone(t *testing.T) {
	s := machine(t, nil)
	c := opcuaCollector(t, OPCUAConfig{Nodes: millNodes}, nil)
	doc, err := scrape(t, c, s.Addr)
	if err != nil || doc != `{"errors":[],"phases":[230,231],"running":true,"speed":1200.5}` {
		t.Fatalf("%s %v", doc, err)
	}
	missing := opcuaCollector(t, OPCUAConfig{Nodes: []OPCUANode{{Name: "x", NodeID: "ns=2;s=Nope"}}}, nil)
	if _, err := scrape(t, missing, "opc.tcp://"+s.Addr); err == nil || err.Error() != "node x (ns=2;s=Nope): the server answered BadNodeIdUnknown" {
		t.Errorf("a node it has not: %v", err)
	}
}

// A node the server answers with a bad status, and one whose value is a
// structure, are null and named among the errors, and the other nodes'
// values are kept.
func TestAnOPCUAScrapeKeepsTheGoodValues(t *testing.T) {
	s := machine(t, nil)
	c := opcuaCollector(t, OPCUAConfig{Nodes: []OPCUANode{{Name: "gone", NodeID: "ns=2;s=Nope"}, millNodes[0], millNodes[1]}}, nil)
	doc, err := scrape(t, c, s.Addr)
	if err != nil || doc != `{"errors":["node gone (ns=2;s=Nope): the server answered BadNodeIdUnknown"],"gone":null,"running":true,"speed":1200.5}` {
		t.Errorf("%s %v", doc, err)
	}
}

// Over Basic256Sha256 a scrape signs with the exporter's certificate,
// trusts the server's by ca_file, and logs in with a user name; a server
// whose certificate ca_file does not name is refused before anything is
// sent to it of the session.
func TestAnOPCUAScrapeOfBasic256Sha256(t *testing.T) {
	s := machine(t, func(s *opcuawire.StandIn) {
		s.Secure, s.NoAnonymous, s.User, s.Password = true, true, "monitor", "s3cret"
	})
	dir := t.TempDir()
	key, cert, err := opcuawire.SelfSigned("urn:exporter:test")
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile := writePEM(t, dir, "client.crt", "CERTIFICATE", cert), writePEM(t, dir, "client.key", "PRIVATE KEY", keyDER)
	serverFile := writePEM(t, dir, "server.crt", "CERTIFICATE", s.Certificate)
	password := filepath.Join(dir, "password")
	if err := os.WriteFile(password, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"Sign", "SignAndEncrypt"} {
		c := opcuaCollector(t, OPCUAConfig{SecurityPolicy: "Basic256Sha256", SecurityMode: mode, Nodes: millNodes}, func(r *model.RequestConfig) {
			r.TLS = model.TLSConfig{CertFile: certFile, KeyFile: keyFile, CAFile: serverFile}
			r.Username, r.PasswordFile = "monitor", password
		})
		if doc, err := scrape(t, c, s.Addr); err != nil || doc != `{"errors":[],"phases":[230,231],"running":true,"speed":1200.5}` {
			t.Errorf("%s: %s %v", mode, doc, err)
		}
	}
	untrusting := opcuaCollector(t, OPCUAConfig{SecurityPolicy: "Basic256Sha256", Nodes: millNodes}, func(r *model.RequestConfig) {
		r.TLS = model.TLSConfig{CertFile: certFile, KeyFile: keyFile, CAFile: certFile}
		r.Username, r.PasswordFile = "monitor", password
	})
	before := s.Sessions()
	if _, err := scrape(t, untrusting, s.Addr); err == nil || !strings.Contains(err.Error(), "is not trusted") {
		t.Errorf("an untrusted server: %v", err)
	}
	if s.Sessions() != before {
		t.Error("a session was made with an untrusted server")
	}
}

// What a collector and a target may be.
func TestOPCUAConfigurationRules(t *testing.T) {
	for name, tc := range map[string]struct {
		own     OPCUAConfig
		request func(*model.RequestConfig)
	}{
		"no node":                   {OPCUAConfig{}, nil},
		"a bad node ID":             {OPCUAConfig{Nodes: []OPCUANode{{Name: "a", NodeID: "Temperature"}}}, nil},
		"a name twice":              {OPCUAConfig{Nodes: []OPCUANode{{Name: "a", NodeID: "i=1"}, {Name: "a", NodeID: "i=2"}}}, nil},
		"a node named errors":       {OPCUAConfig{Nodes: []OPCUANode{{Name: "errors", NodeID: "i=1"}}}, nil},
		"an unknown policy":         {OPCUAConfig{SecurityPolicy: "Basic128Rsa15", Nodes: millNodes}, nil},
		"a mode without a policy":   {OPCUAConfig{SecurityMode: "Sign", Nodes: millNodes}, nil},
		"a policy without its cert": {OPCUAConfig{SecurityPolicy: "Basic256Sha256", Nodes: millNodes}, nil},
		"a user without password":   {OPCUAConfig{Nodes: millNodes}, func(r *model.RequestConfig) { r.Username = "monitor" }},
		"a cert with policy None":   {OPCUAConfig{Nodes: millNodes}, func(r *model.RequestConfig) { r.TLS = model.TLSConfig{CertFile: "c", KeyFile: "k"} }},
	} {
		c := &model.Collector{Name: "o", Request: model.RequestConfig{Type: fetch.RequestTypeOPCUA, Own: tc.own}}
		if tc.request != nil {
			tc.request(&c.Request)
		}
		if err := fetch.ValidateRequest(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c := opcuaCollector(t, OPCUAConfig{Nodes: millNodes}, nil)
	for target, refused := range map[string]bool{"plc": false, "plc:4841": false, "opc.tcp://plc:4840/UA/Server": false, "http://plc": true, "opc.tcp://plc/x?y": true} {
		if err := fetch.CheckTarget(c, target, false); (err != nil) != refused {
			t.Errorf("target %q: %v", target, err)
		}
	}
	if label, _ := (opcuaRequester{}).Label("opc.tcp://PLC:4840/UA/Server", c, fetch.RequestOverrides{}); label != "opc.tcp://plc:4840/UA/Server" {
		t.Errorf("label %q", label)
	}
}

// A secured scrape fails saying why: a server with no endpoint of its
// policy says what it offers, a password the server refuses says what to
// check, and a password file gone since the configuration loaded is named;
// insecure_skip_verify trusts the server's certificate without ca_file.
func TestASecuredOPCUAScrapeFailsSayingWhy(t *testing.T) {
	dir := t.TempDir()
	key, cert, err := opcuawire.SelfSigned("urn:exporter:test")
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile := writePEM(t, dir, "client.crt", "CERTIFICATE", cert), writePEM(t, dir, "client.key", "PRIVATE KEY", keyDER)
	password := filepath.Join(dir, "password")
	if err := os.WriteFile(password, []byte("wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secured := func(s *opcuawire.StandIn) *model.Collector {
		return opcuaCollector(t, OPCUAConfig{SecurityPolicy: "Basic256Sha256", Nodes: millNodes}, func(r *model.RequestConfig) {
			r.TLS = model.TLSConfig{CertFile: certFile, KeyFile: keyFile, CAFile: writePEM(t, dir, "server.crt", "CERTIFICATE", s.Certificate)}
			r.Username, r.PasswordFile = "monitor", password
		})
	}

	plain := machine(t, nil)
	if _, err := scrape(t, secured(plain), plain.Addr); err == nil || !strings.Contains(err.Error(), "the server has no endpoint of security Basic256Sha256 SignAndEncrypt; it offers None") {
		t.Errorf("a server without the policy: %v", err)
	}

	s := machine(t, func(s *opcuawire.StandIn) {
		s.Secure, s.NoAnonymous, s.User, s.Password = true, true, "monitor", "s3cret"
	})
	c := secured(s)
	if _, err := scrape(t, c, s.Addr); err == nil || !strings.Contains(err.Error(), "check request.username and password_file") {
		t.Errorf("a password refused: %v", err)
	}
	if err := os.WriteFile(password, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.Request.TLS.CAFile, c.Request.TLS.InsecureSkipVerify = "", true
	if doc, err := scrape(t, c, s.Addr); err != nil || doc != `{"errors":[],"phases":[230,231],"running":true,"speed":1200.5}` {
		t.Errorf("insecure_skip_verify: %s %v", doc, err)
	}
	if err := os.Remove(password); err != nil {
		t.Fatal(err)
	}
	if _, err := scrape(t, c, s.Addr); err == nil || !strings.Contains(err.Error(), "reading request.password_file") {
		t.Errorf("a password file gone: %v", err)
	}
}

// A connection not made is a request not sent of the trace, so a debug
// run's timeline and an exported trace show why the scrape failed, and so is
// a server the target lists refuse.
func TestAnOPCUAConnectionNotMadeIsTraced(t *testing.T) {
	addr := testutil.FreeTCPAddress(t)
	c := opcuaCollector(t, OPCUAConfig{Nodes: millNodes}, nil)
	ctx, trace := fetch.WithRequestTrace(context.Background())
	if _, err := fetch.FetchCollector(ctx, addr, c, fetch.RequestOverrides{}, nil); err == nil {
		t.Fatal("a scrape of no server was answered")
	}
	if requests := trace.Requests(); len(requests) != 1 || requests[0].Method != http.MethodConnect || requests[0].URL != "opc.tcp://"+addr || !requests[0].Failed || !strings.Contains(requests[0].Outcome, "connecting to "+addr) {
		t.Errorf("traced %+v", requests)
	}
	denied := opcuaCollector(t, OPCUAConfig{Nodes: millNodes}, func(r *model.RequestConfig) { r.DeniedTargets = []string{"127.0.0.0/8"} })
	fetchtest.RequireRefusalTraced(t, denied, addr, http.MethodConnect, "opcua://"+addr)
}
