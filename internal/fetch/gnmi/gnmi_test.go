package gnmi

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/grpctest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
)

// device is a stand-in gNMI server: it answers each Get with answer, and
// keeps the requests and the metadata it was sent.
type device struct {
	addr string
	// caFile is the certificate a TLS device presents, for a tls block.
	caFile string
	// compressor compresses the answers when it is set.
	compressor string
	mu         sync.Mutex
	requests   [][]byte
	md         metadata.MD
}

// startDevice starts a device answering with answer, over TLS when secure.
func startDevice(t *testing.T, secure bool, answer func(request []byte) ([]byte, error)) *device {
	t.Helper()
	d := &device{}
	options := []grpc.ServerOption{grpc.ForceServerCodecV2(rawCodec{}), grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
		method, _ := grpc.MethodFromServerStream(stream)
		if method != getMethod {
			return status.Error(codes.Unimplemented, "unknown method "+method)
		}
		var request []byte
		if err := stream.RecvMsg(&request); err != nil {
			return err
		}
		md, _ := metadata.FromIncomingContext(stream.Context())
		d.mu.Lock()
		d.requests, d.md = append(d.requests, request), md
		d.mu.Unlock()
		out, err := answer(request)
		if err != nil {
			return err
		}
		if d.compressor != "" {
			if err := grpc.SetSendCompressor(stream.Context(), d.compressor); err != nil {
				return err
			}
		}
		return stream.SendMsg(&out)
	})}
	if secure {
		cfg, caFile := testutil.StubTLS(t)
		d.caFile = caFile
		options = append(options, grpc.Creds(credentials.NewTLS(cfg)))
	}
	server := grpc.NewServer(options...)
	listener := grpctest.Listen(t)
	d.addr = listener.Addr().String()
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return d
}

// last is the last request the device was sent, and its metadata.
func (d *device) last(t *testing.T) ([]byte, metadata.MD) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.requests) == 0 {
		t.Fatal("the device was sent nothing")
	}
	return d.requests[len(d.requests)-1], d.md
}

// answered is an answer of the given messages, whatever was asked.
func answered(messages ...[]byte) func([]byte) ([]byte, error) {
	return func([]byte) ([]byte, error) { return response(messages...), nil }
}

// The encoders of the answers the tests send.

func message(fields ...[]byte) []byte {
	var b []byte
	for _, f := range fields {
		b = append(b, f...)
	}
	return b
}

func bytesField(num protowire.Number, data []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, num, protowire.BytesType), data)
}

func varintField(num protowire.Number, v uint64) []byte {
	return protowire.AppendVarint(protowire.AppendTag(nil, num, protowire.VarintType), v)
}

func fixed64Field(num protowire.Number, v uint64) []byte {
	return protowire.AppendFixed64(protowire.AppendTag(nil, num, protowire.Fixed64Type), v)
}

// path is the Path of a path written as a collector writes one.
func path(t *testing.T, text string) []byte {
	t.Helper()
	p, err := parsePath(text)
	if err != nil {
		t.Fatal(err)
	}
	return encodePath(p, "")
}

func response(notifications ...[]byte) []byte {
	var b []byte
	for _, n := range notifications {
		b = append(b, bytesField(1, n)...)
	}
	return b
}

func notificationOf(ts uint64, prefix []byte, updates ...[]byte) []byte {
	b := message(varintField(1, ts))
	if prefix != nil {
		b = append(b, bytesField(2, prefix)...)
	}
	for _, u := range updates {
		b = append(b, bytesField(4, u)...)
	}
	return b
}

func updateOf(p, typed []byte) []byte {
	return message(bytesField(1, p), bytesField(3, typed))
}

// collectorOf is a validated gnmi collector of r.
func collectorOf(t *testing.T, r GNMIConfig, common model.RequestConfig) *model.Collector {
	t.Helper()
	common.Type, common.Own = fetch.RequestTypeGNMI, r
	c := &model.Collector{Name: "router", Request: common}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	return c
}

// scrape scrapes target with c, returning the document and what was counted.
func scrape(t *testing.T, c *model.Collector, target string) (map[string]any, *fetch.TypeCounts, error) {
	t.Helper()
	counts := &fetch.TypeCounts{}
	ctx, cancel := context.WithTimeout(fetch.WithTypeCounts(context.Background(), counts), 5*time.Second)
	defer cancel()
	resp, err := fetch.FetchCollector(ctx, target, c, fetch.RequestOverrides{}, nil)
	if err != nil {
		return nil, counts, err
	}
	var doc map[string]any
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatal(err)
	}
	return doc, counts, nil
}

// A path is read as the gNMI path conventions write one: an origin before
// the first /, elements with their keys, \ escaping ] and \ in a key's
// value and / in a name, and * and ... as they are; it is written back with
// its keys in the order of their names. What is not a path is refused,
// saying why.
func TestAPathIsReadAsGNMIWritesOne(t *testing.T) {
	for text, want := range map[string]string{
		"/": "/",
		"/interfaces/interface[name=Ethernet1/1]/state/counters": "/interfaces/interface[name=Ethernet1/1]/state/counters",
		`/a/b[k=x\]y][j=\\]/c`: `/a/b[j=\\][k=x\]y]/c`,
		`/a\/b/c`:              `/a\/b/c`,
		"openconfig:/interfaces/interface[name=*]": "/interfaces/interface[name=*]",
		"/network-instances/...":                   "/network-instances/...",
	} {
		p, err := parsePath(text)
		if err != nil {
			t.Errorf("%q: %v", text, err)
			continue
		}
		if p.String() != want {
			t.Errorf("%q is written %q, want %q", text, p.String(), want)
		}
	}
	if p, _ := parsePath("openconfig:/interfaces"); p.origin != "openconfig" {
		t.Errorf("the origin is %q", p.origin)
	}
	if p, _ := parsePath("/a/b[name=x][id=7]"); !reflect.DeepEqual(p.elems[1].keys, map[string]string{"name": "x", "id": "7"}) {
		t.Errorf("the keys are %v", p.elems[1].keys)
	}
	for text, want := range map[string]string{
		"interfaces":         "does not begin with /",
		"":                   "is empty",
		"/a//b":              "no name",
		"/a/":                "ends with /",
		"/a[name]":           "no =",
		"/a[name=x":          "no ] to end it",
		"/a[name=x]b":        "after the keys",
		"/a[name=x][name=y]": "twice",
		"/a[=x]":             "a key named",
	} {
		if _, err := parsePath(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
}

// A Get sends the paths, the prefix and its target, the data type and the
// encoding asked, and the account as the metadata username and password,
// over plaintext only with allow_plaintext; the answer's typed values are leaves of the document, each with its
// path, name, keys and value, and the notification's time.
func TestAGetSendsThePathsAndReadsTypedValues(t *testing.T) {
	values := map[string][]byte{
		"/state/description":        bytesField(1, []byte("uplink")),
		"/state/mtu":                varintField(3, 9000),
		"/state/counters/in-errors": varintField(2, uint64(math.MaxUint64)), // -1 as an int64
		"/state/enabled":            varintField(4, 1),
		"/state/rate":               fixed64Field(14, math.Float64bits(2.5)),
		"/state/nan":                fixed64Field(14, math.Float64bits(math.NaN())),
		"/state/temperature":        bytesField(7, message(varintField(1, 4250), varintField(2, 2))),
		"/state/addresses":          bytesField(8, message(bytesField(1, bytesField(1, []byte("10.0.0.1"))), bytesField(1, varintField(3, 7)))),
		"/state/raw":                bytesField(13, []byte{1, 2, 3}),
		"/state/ascii":              bytesField(12, []byte("up 3d")),
		"/state/any":                bytesField(9, message(bytesField(1, []byte("type.googleapis.com/x.Y")), bytesField(2, []byte{9}))),
	}
	var updates [][]byte
	for p, v := range values {
		updates = append(updates, updateOf(path(t, p), v))
	}
	prefix := message(bytesField(2, []byte("openconfig")), bytesField(3, message(bytesField(1, []byte("interfaces")))), bytesField(3, message(bytesField(1, []byte("interface")), bytesField(2, message(bytesField(1, []byte("name")), bytesField(2, []byte("eth0")))))))
	d := startDevice(t, false, answered(notificationOf(1700000000000000000, prefix, updates...)))
	dir := t.TempDir()
	passwordFile := testutil.WriteIn(t, dir, "password", "secret\n")
	c := collectorOf(t, GNMIConfig{Paths: []string{"/interfaces/interface[name=eth0]/state", "/system/state"}, Prefix: "openconfig:/", GNMITarget: "leaf1", Encoding: "json", DataType: "state"},
		model.RequestConfig{Username: "monitor", PasswordFile: passwordFile})
	if _, _, err := scrape(t, c, d.addr); err == nil || !strings.Contains(err.Error(), "request.allow_plaintext") {
		t.Errorf("the password is sent over plaintext unasked: %v", err)
	}
	c.Request.AllowPlaintext = true
	doc, counts, err := scrape(t, c, d.addr)
	if err != nil {
		t.Fatal(err)
	}
	request, md := d.last(t)
	if got := md.Get("username"); len(got) != 1 || got[0] != "monitor" || md.Get("password")[0] != "secret" {
		t.Errorf("the metadata is %v", md)
	}
	var sentPaths []string
	var sentType, sentEncoding uint64
	var sentPrefix gnmiPath
	var sentTarget string
	if err := fields(request, func(num protowire.Number, _ protowire.Type, v uint64, data []byte) error {
		switch num {
		case 1:
			sentPrefix, sentTarget, _ = readPath(data)
		case 2:
			p, _, _ := readPath(data)
			sentPaths = append(sentPaths, p.String())
		case 3:
			sentType = v
		case 5:
			sentEncoding = v
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(sentPaths, " ") != "/interfaces/interface[name=eth0]/state /system/state" || sentType != 2 || sentEncoding != 0 || sentPrefix.origin != "openconfig" || sentTarget != "leaf1" {
		t.Errorf("sent paths %v, type %d, encoding %d, prefix %+v, target %q", sentPaths, sentType, sentEncoding, sentPrefix, sentTarget)
	}
	byPath := map[string]map[string]any{}
	for _, u := range doc["updates"].([]any) {
		u := u.(map[string]any)
		byPath[u["path"].(string)] = u
	}
	want := map[string]any{
		"description": "uplink", "mtu": float64(9000), "in-errors": float64(-1), "enabled": true, "rate": 2.5, "nan": "NaN",
		"temperature": 42.5, "addresses": []any{"10.0.0.1", float64(7)}, "raw": "AQID", "ascii": "up 3d",
		"any": map[string]any{"type_url": "type.googleapis.com/x.Y", "value": "CQ=="},
	}
	for p := range values {
		full := "/interfaces/interface[name=eth0]" + p
		u := byPath[full]
		if u == nil {
			t.Errorf("no update of %s in %v", full, doc)
			continue
		}
		name := p[strings.LastIndex(p, "/")+1:]
		if !reflect.DeepEqual(u["value"], want[name]) || u["name"] != name || u["origin"] != "openconfig" || u["timestamp"] != float64(1700000000000000000) || !reflect.DeepEqual(u["keys"], map[string]any{"name": "eth0"}) {
			t.Errorf("%s is %v, want the value %v", full, u, want[name])
		}
	}
	if doc["notifications"] != float64(1) || doc["timestamp"] != float64(1700000000000000000) {
		t.Errorf("the document is %v", doc)
	}
	if got := counts.Counted(); got[fetch.TypeCount{Suffix: "gets_total", Value: "OK"}] != 1 || got[fetch.TypeCount{Suffix: "updates_total"}] != uint64(len(values)) {
		t.Errorf("counted %v", got)
	}
}

// A json_ietf value is flattened into a leaf for each value under it: its
// members' modules dropped, a list's entries keyed by their scalar members,
// a leaf-list one leaf, and an integer json_ietf writes as a string kept as
// written. The deprecated Value is read too, and a delete is a leaf
// without a value.
func TestAJSONIETFValueIsFlattenedIntoLeaves(t *testing.T) {
	blob := `{"openconfig-interfaces:interface": [
	  {"name": "eth0", "state": {"counters": {"in-octets": "18446744073709551615", "out-octets": 12}, "oper-status": "UP"}},
	  {"name": "eth1", "subinterfaces": {"subinterface": [{"index": 0, "state": {"enabled": true}}]}}
	], "openconfig-interfaces:tags": ["a", "b"]}`
	legacy := message(bytesField(1, path(t, "/system/state/hostname")), bytesField(2, message(bytesField(1, []byte(`"leaf1"`)), varintField(2, 4))))
	deleted := message(varintField(1, 5), bytesField(5, path(t, "/interfaces/interface[name=eth9]")))
	d := startDevice(t, false, answered(notificationOf(7, nil, updateOf(path(t, "/interfaces"), bytesField(11, []byte(blob))), legacy), deleted))
	doc, _, err := scrape(t, collectorOf(t, GNMIConfig{Paths: []string{"/interfaces"}}, model.RequestConfig{}), d.addr)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, u := range doc["updates"].([]any) {
		u := u.(map[string]any)
		value, _ := json.Marshal(u["value"])
		keys, _ := json.Marshal(u["keys"])
		got = append(got, u["path"].(string)+" "+u["name"].(string)+" "+string(keys)+" = "+string(value))
	}
	want := []string{
		`/interfaces/interface[name=eth0]/state/counters/in-octets in-octets {"name":"eth0"} = "18446744073709551615"`,
		`/interfaces/interface[name=eth0]/state/counters/out-octets out-octets {"name":"eth0"} = 12`,
		`/interfaces/interface[name=eth0]/state/oper-status oper-status {"name":"eth0"} = "UP"`,
		`/interfaces/interface[name=eth1]/subinterfaces/subinterface[index=0]/state/enabled enabled {"index":"0","name":"eth1"} = true`,
		`/interfaces/tags tags {} = ["a","b"]`,
		`/system/state/hostname hostname {} = "leaf1"`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("updates\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	deletes := doc["deletes"].([]any)
	if len(deletes) != 1 || deletes[0].(map[string]any)["path"] != "/interfaces/interface[name=eth9]" || deletes[0].(map[string]any)["value"] != nil || doc["timestamp"] != float64(7) {
		t.Errorf("deletes %v, timestamp %v", deletes, doc["timestamp"])
	}
}

// A failed Get says what the device answered and what to do about it: an
// encoding or a Get it does not serve, the account, the paths; a deprecated
// error in the answer fails the scrape too, and so does an answer that is
// no GetResponse. The failure is counted by its code.
func TestAFailedGetSaysWhy(t *testing.T) {
	for _, c := range []struct {
		answer error
		body   []byte
		want   string
		code   string
	}{
		{answer: status.Error(codes.Unimplemented, "encoding JSON not supported"), want: "the device answered UNIMPLEMENTED: encoding JSON not supported; it serves no gNMI Get, or not in the encoding asked", code: "UNIMPLEMENTED"},
		{answer: status.Error(codes.Unauthenticated, "bad password"), want: "check request.username and password_file", code: "UNAUTHENTICATED"},
		{answer: status.Error(codes.NotFound, "no such path"), want: "check request.paths and prefix", code: "NOT_FOUND"},
		{answer: status.Error(codes.InvalidArgument, "Invalid data encoding"), want: "Invalid data encoding; check request.paths and prefix against the models the device serves, and that it serves request.encoding and data_type", code: "INVALID_ARGUMENT"},
		{answer: status.Error(codes.Internal, "boom"), want: "the device answered INTERNAL: boom", code: "INTERNAL"},
		{body: bytesField(2, message(varintField(1, 5), bytesField(2, []byte("denied")))), want: "the server answered with an error, code 5: denied", code: "OK"},
		{body: []byte{0xff}, want: "no gNMI GetResponse", code: "OK"},
	} {
		d := startDevice(t, false, func([]byte) ([]byte, error) { return c.body, c.answer })
		_, counts, err := scrape(t, collectorOf(t, GNMIConfig{Paths: []string{"/"}}, model.RequestConfig{}), d.addr)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v, want %q", err, c.want)
		}
		if refused := errors.Is(err, fetch.ErrCredentialRefused); refused != (c.code == "UNAUTHENTICATED") {
			t.Errorf("%v: a refused credential %t", err, refused)
		}
		if got := counts.Counted()[fetch.TypeCount{Suffix: "gets_total", Value: c.code}]; got != 1 {
			t.Errorf("%s: counted %v", c.want, counts.Counted())
		}
	}
}

// An answer over the response limit fails the scrape as over it, whether
// grpc-go refuses the message or the document made of it is over it.
func TestAnAnswerOverTheLimitIsRefused(t *testing.T) {
	big := updateOf(path(t, "/a"), bytesField(1, []byte(strings.Repeat("x", 4000))))
	d := startDevice(t, false, answered(notificationOf(1, nil, big)))
	c := collectorOf(t, GNMIConfig{Paths: []string{"/"}}, model.RequestConfig{})
	c.Limits.MaxResponseBytes = 1000
	_, _, err := scrape(t, c, d.addr)
	if err == nil || !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), "response limit of 1000") {
		t.Errorf("%v, want the limit's refusal", err)
	}
	// A message under the limit whose document is over it.
	many := notificationOf(1, nil)
	for range 40 {
		many = append(many, bytesField(4, updateOf(path(t, "/interfaces/interface[name=x]/state/counters/in"), varintField(3, 1)))...)
	}
	d = startDevice(t, false, answered(many))
	c.Limits.MaxResponseBytes = 3000
	_, _, err = scrape(t, c, d.addr)
	if err == nil || !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), "as JSON") {
		t.Errorf("%v, want the document's refusal", err)
	}
}

// An answer the device compressed with gzip is read, and held to the
// response limit at its size once decompressed.
func TestACompressedAnswerIsRead(t *testing.T) {
	d := startDevice(t, false, answered(notificationOf(1, nil, updateOf(path(t, "/a"), bytesField(1, []byte(strings.Repeat("x", 4000)))))))
	d.compressor = "gzip"
	c := collectorOf(t, GNMIConfig{Paths: []string{"/"}}, model.RequestConfig{})
	if doc, _, err := scrape(t, c, d.addr); err != nil || !strings.Contains(fmt.Sprint(doc), "xxxx") {
		t.Errorf("%v, %v", doc, err)
	}
	c.Limits.MaxResponseBytes = 1000
	if _, _, err := scrape(t, c, d.addr); !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), "response limit of 1000") {
		t.Errorf("%v, want the limit's refusal", err)
	}
}

// grpcs://, or a tls block, asks for TLS: the device's certificate is
// checked against the tls block's ca_file, and a device that does not
// speak TLS fails the scrape; grpc:// with a tls block is refused. A
// plaintext Get of a device that speaks TLS says it may want TLS.
func TestAGetOverTLS(t *testing.T) {
	d := startDevice(t, true, answered(notificationOf(1, nil, updateOf(path(t, "/a"), varintField(3, 1)))))
	c := collectorOf(t, GNMIConfig{Paths: []string{"/a"}}, model.RequestConfig{TLS: model.TLSConfig{CAFile: d.caFile}})
	if _, _, err := scrape(t, c, d.addr); err != nil {
		t.Fatal(err)
	}
	if _, _, err := scrape(t, collectorOf(t, GNMIConfig{Paths: []string{"/a"}}, model.RequestConfig{}), "grpcs://"+d.addr); err == nil {
		t.Error("a certificate no CA vouches for was taken")
	}
	plain := startDevice(t, false, answered())
	if _, _, err := scrape(t, c, plain.addr); err == nil || !strings.Contains(err.Error(), "first record does not look like a TLS handshake") {
		t.Errorf("a device without TLS was asked over TLS: %v", err)
	}
	_, _, err := scrape(t, collectorOf(t, GNMIConfig{Paths: []string{"/a"}}, model.RequestConfig{}), d.addr)
	if err == nil || !strings.Contains(err.Error(), "it may want TLS: use grpcs:// or a tls block") {
		t.Errorf("a plaintext Get of a device that speaks TLS: %v", err)
	}
	if err := (gnmiRequester{}).CheckTarget(c, "grpc://"+d.addr, false); err == nil || !strings.Contains(err.Error(), "plaintext") {
		t.Errorf("grpc:// with a tls block: %v", err)
	}
}

// A target is a device's address, port 9339 when left out, as discovery's
// sample address is one too; its label names the scheme and the method.
func TestAGNMITarget(t *testing.T) {
	c := collectorOf(t, GNMIConfig{Paths: []string{"/a"}}, model.RequestConfig{})
	for target, want := range map[string]string{
		"router1":               "grpc://router1:9339/gnmi.gNMI/Get",
		"192.0.2.1:9100":        "grpc://192.0.2.1:9100/gnmi.gNMI/Get",
		"grpcs://[2001:db8::1]": "grpcs://[2001:db8::1]:9339/gnmi.gNMI/Get",
		"grpc://router1:57400":  "grpc://router1:57400/gnmi.gNMI/Get",
	} {
		if label, err := (gnmiRequester{}).Label(target, c, fetch.RequestOverrides{}); err != nil || label != want {
			t.Errorf("%s: %q %v, want %q", target, label, err, want)
		}
	}
	for _, target := range []string{"https://router1", "router1/path", "user@router1", ""} {
		if err := (gnmiRequester{}).CheckTarget(c, target, false); err == nil {
			t.Errorf("%q was taken", target)
		}
	}
}

// A collector's keys are checked as it loads: the paths, the encoding, the
// data type, the account, each refusal naming the key.
func TestGNMIConfigurationRules(t *testing.T) {
	for _, c := range []struct {
		own    GNMIConfig
		common model.RequestConfig
		want   string
	}{
		{GNMIConfig{}, model.RequestConfig{}, "no request.paths"},
		{GNMIConfig{Paths: []string{"interfaces"}}, model.RequestConfig{}, "request.paths[0]"},
		{GNMIConfig{Paths: []string{"/a"}, Prefix: "a"}, model.RequestConfig{}, "request.prefix"},
		{GNMIConfig{Paths: []string{"/a"}, Encoding: "xml"}, model.RequestConfig{}, "request.encoding"},
		{GNMIConfig{Paths: []string{"/a"}, Encoding: "JSON_IETF"}, model.RequestConfig{}, "in lower case"},
		{GNMIConfig{Paths: []string{"/a"}, DataType: "running"}, model.RequestConfig{}, "request.data_type"},
		{GNMIConfig{Paths: []string{"/a"}}, model.RequestConfig{Username: "x"}, "username and password_file"},
		{GNMIConfig{Paths: []string{"/a"}, GNMITarget: "{{param_x}}"}, model.RequestConfig{}, "gnmi_target"},
	} {
		c.common.Type, c.common.Own = fetch.RequestTypeGNMI, c.own
		if err := fetch.ValidateRequest(&model.Collector{Name: "router", Request: c.common}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.own, err, c.want)
		}
	}
	if own := gnmiRequest(collectorOf(t, GNMIConfig{Paths: []string{"/a"}}, model.RequestConfig{})); own.Encoding != "json_ietf" || own.DataType != "all" {
		t.Errorf("the defaults are %+v", own)
	}
}

// A scrape's trace, a debug run's timeline and an exported trip's spans,
// shows the Get, the connection's phases at its start, its status code and
// how many notifications and updates it read; the trip's traceparent is
// sent to the device as metadata.
func TestAGNMIScrapesTraceShowsTheGet(t *testing.T) {
	d := startDevice(t, false, answered(notificationOf(1, nil, updateOf(path(t, "/a"), varintField(3, 1)), updateOf(path(t, "/b"), varintField(3, 2)))))
	c := collectorOf(t, GNMIConfig{Paths: []string{"/a", "/b"}}, model.RequestConfig{})
	requests := fetchtest.SpanTracedRequests(t, c, d.addr)
	if len(requests) != 1 {
		t.Fatalf("traced %+v", requests)
	}
	r := requests[0]
	if r.Method != http.MethodGet || r.URL != "grpc://"+d.addr+"/gnmi.gNMI/Get" || fetchtest.PhaseNames(t, r) != "connection.connect" {
		t.Errorf("traced %s %s [%s]", r.Method, r.URL, fetchtest.PhaseNames(t, r))
	}
	fetchtest.RequireFacts(t, "the Get", fetchtest.FactsOf(t, r), map[string]string{"rpc.grpc.status_code": "0", "gnmi.notifications": "1", "gnmi.updates": "2",
		"rpc.system": "grpc", "rpc.service": "gnmi.gNMI", "rpc.method": "Get"})
	// Under otlp.traces.propagate the trip's trace goes to the device.
	ctx, cancel := context.WithTimeout(fetch.WithTracePropagation(context.Background(), fetch.TracePropagation{TraceID: [16]byte{1}, State: "vendor=x"}), 5*time.Second)
	defer cancel()
	if _, err := fetch.FetchCollector(ctx, d.addr, c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, md := d.last(t); len(md.Get("traceparent")) != 1 || !strings.HasPrefix(md.Get("traceparent")[0], "00-01000000000000000000000000000000-") || md.Get("tracestate")[0] != "vendor=x" {
		t.Errorf("the trace sent is %v", md)
	}
}

// A device that cannot be reached fails the scrape at the connection, and
// the target policy refuses a target it does not allow before anything is
// sent.
func TestAnUnreachableOrRefusedDevice(t *testing.T) {
	// Not a closed listener's port, which another test's server can be
	// given before the scrape.
	addr := testutil.RefusingAddress(t)
	c := collectorOf(t, GNMIConfig{Paths: []string{"/a"}}, model.RequestConfig{})
	if _, _, err := scrape(t, c, addr); err == nil || !strings.Contains(err.Error(), "connecting to") {
		t.Errorf("%v, want a connection failure", err)
	}
	refused := collectorOf(t, GNMIConfig{Paths: []string{"/a"}}, model.RequestConfig{DeniedTargets: []string{"127.0.0.0/8"}})
	if _, _, err := scrape(t, refused, addr); !errors.Is(err, fetch.ErrTargetRefused) {
		t.Errorf("%v, want the policy's refusal", err)
	}
}

// schemeOf is the :scheme of the first request a client sends the listener,
// which it accepts once, over TLS when cfg is given, and answers no more.
func schemeOf(t *testing.T, listener net.Listener, cfg *tls.Config) <-chan string {
	t.Helper()
	scheme := make(chan string, 1)
	go func() {
		defer close(scheme)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if cfg != nil {
			cfg.NextProtos = []string{"h2"}
			conn = tls.Server(conn, cfg)
		}
		preface := make([]byte, len(http2.ClientPreface))
		if _, err := io.ReadFull(conn, preface); err != nil {
			return
		}
		framer := http2.NewFramer(conn, conn)
		if framer.WriteSettings() != nil {
			return
		}
		decoder := hpack.NewDecoder(4096, nil)
		for {
			frame, err := framer.ReadFrame()
			if err != nil {
				return
			}
			if headers, ok := frame.(*http2.HeadersFrame); ok {
				fields, _ := decoder.DecodeFull(headers.HeaderBlockFragment())
				for _, f := range fields {
					if f.Name == ":scheme" {
						scheme <- f.Value
						return
					}
				}
			}
		}
	}()
	return scheme
}

// A Get over a connection the scrape made TLS says the scheme https, as a
// server that checks the scheme wants, and over plaintext http.
func TestAGetSaysItsScheme(t *testing.T) {
	for _, secure := range []bool{true, false} {
		listener := grpctest.Listen(t)
		var cfg *tls.Config
		common := model.RequestConfig{}
		if secure {
			var caFile string
			cfg, caFile = testutil.StubTLS(t)
			common.TLS = model.TLSConfig{CAFile: caFile}
		}
		scheme := schemeOf(t, listener, cfg)
		c := collectorOf(t, GNMIConfig{Paths: []string{"/a"}}, common)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		go func() {
			_, _ = fetch.FetchCollector(ctx, listener.Addr().String(), c, fetch.RequestOverrides{}, nil)
			// One that never connected leaves nothing to wait for.
			_ = listener.Close()
		}()
		got := <-scheme
		cancel()
		if want := map[bool]string{true: "https", false: "http"}[secure]; got != want {
			t.Errorf("over TLS %v the Get says the scheme %q, want %q", secure, got, want)
		}
	}
}

// A json value nested deeper than a path may be fails the scrape rather
// than copying a path at every level of it.
func TestADeeplyNestedJSONValueIsRefused(t *testing.T) {
	blob := strings.Repeat(`{"a":`, maxDepth+10) + "1" + strings.Repeat("}", maxDepth+10)
	d := startDevice(t, false, answered(notificationOf(1, nil, updateOf(path(t, "/x"), bytesField(11, []byte(blob))))))
	if _, _, err := scrape(t, collectorOf(t, GNMIConfig{Paths: []string{"/x"}}, model.RequestConfig{}), d.addr); err == nil || !strings.Contains(err.Error(), "nests deeper than") {
		t.Errorf("a value %d deep: %v", maxDepth+10, err)
	}
}

// A list entry with no container, as the IETF models write one, is one leaf
// whose value is the entry: its members are not taken for its keys, and
// none is lost.
func TestAListEntryWithoutAContainerIsOneLeaf(t *testing.T) {
	blob := `{"ietf-interfaces:interface": [{"name": "eth0", "mtu": 1500}, {"name": "eth1", "mtu": 9000}]}`
	d := startDevice(t, false, answered(notificationOf(1, nil, updateOf(path(t, "/interfaces"), bytesField(11, []byte(blob))))))
	doc, _, err := scrape(t, collectorOf(t, GNMIConfig{Paths: []string{"/interfaces"}}, model.RequestConfig{}), d.addr)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, u := range doc["updates"].([]any) {
		u := u.(map[string]any)
		value, _ := json.Marshal(u["value"])
		keys, _ := json.Marshal(u["keys"])
		got = append(got, u["path"].(string)+" "+string(keys)+" = "+string(value))
	}
	want := []string{
		`/interfaces/interface {} = {"mtu":1500,"name":"eth0"}`,
		`/interfaces/interface {} = {"mtu":9000,"name":"eth1"}`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("updates\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A path String writes, its names and keys escaped, is read back as it was.
func TestAPathRoundTrips(t *testing.T) {
	p := gnmiPath{elems: []pathElem{{name: `a/b[c\d`, keys: map[string]string{"k": `v]w\x/y`}}, {name: "e"}}}
	back, err := parsePath(p.String())
	if err != nil || !reflect.DeepEqual(back, p) {
		t.Errorf("%s read back as %+v: %v", p, back, err)
	}
}

// An answer of more updates than a document holds is refused as it is
// read, before each of them, two bytes on the wire, is held as an update.
func TestAnAnswerOfTooManyUpdatesIsRefusedAsItIsRead(t *testing.T) {
	empty := bytesField(4, nil)
	n := make([]byte, 0, (maxLeaves+1)*len(empty))
	for range maxLeaves + 1 {
		n = append(n, empty...)
	}
	if got, err := getResponse(response(n)); !errors.Is(err, errTooManyLeaves) {
		t.Errorf("%d empty updates: %d notifications, %v", maxLeaves+1, len(got), err)
	}
	if _, err := getResponse(response(n[len(empty):])); err != nil {
		t.Errorf("%d empty updates: %v", maxLeaves, err)
	}
}

// The values TypedValue and the deprecated Value hold that the scrapes
// above send none of: a float, the infinities, a leaf-list of JSON values,
// a deprecated value in ASCII, BYTES or JSON without bytes, and a path of
// the deprecated string elements; a leaf-list nested past any device's is
// refused.
func TestTheRarerValuesAndPathsAreRead(t *testing.T) {
	fixed32 := func(num protowire.Number, v uint32) []byte {
		return protowire.AppendFixed32(protowire.AppendTag(nil, num, protowire.Fixed32Type), v)
	}
	for name, c := range map[string]struct {
		typed []byte
		want  any
	}{
		"a float":     {fixed32(6, math.Float32bits(1.5)), 1.5},
		"+Inf":        {fixed64Field(14, math.Float64bits(math.Inf(1))), "+Inf"},
		"-Inf":        {fixed32(6, math.Float32bits(float32(math.Inf(-1)))), "-Inf"},
		"a json list": {bytesField(8, message(bytesField(1, bytesField(11, []byte(`7`))), bytesField(1, bytesField(10, []byte(`"x"`))))), []any{json.Number("7"), "x"}},
	} {
		value, blob, err := typedValue(c.typed, 0)
		if err != nil || blob != nil || !reflect.DeepEqual(value, c.want) {
			t.Errorf("%s: %#v %q %v, want %#v", name, value, blob, err, c.want)
		}
	}
	nested := bytesField(1, varintField(3, 1))
	for range maxLeafListDepth + 1 {
		nested = bytesField(1, bytesField(8, nested))
	}
	if _, _, err := typedValue(nested[2:], 0); !errors.Is(err, errMalformed) {
		t.Errorf("a leaf-list nested %d deep: %v", maxLeafListDepth+1, err)
	}
	for encoding, want := range map[uint64]any{3: "up", 1: "dXA=", 2: "dXA="} {
		value, blob, err := legacyValue(message(bytesField(1, []byte("up")), varintField(2, encoding)))
		if err != nil || blob != nil || value != want {
			t.Errorf("the deprecated value of encoding %d: %v %q %v, want %v", encoding, value, blob, err, want)
		}
	}
	if value, blob, err := legacyValue(varintField(2, 4)); err != nil || value != nil || string(blob) != "null" {
		t.Errorf("a deprecated JSON value without bytes: %v %q %v", value, blob, err)
	}
	p, target, err := readPath(message(bytesField(1, []byte("system")), bytesField(1, []byte("state")), bytesField(4, []byte("leaf1"))))
	if err != nil || p.String() != "/system/state" || target != "leaf1" {
		t.Errorf("a path of string elements: %s %q %v", p, target, err)
	}
	if _, _, err := readPath([]byte{0x1a, 0x05, 0x01}); !errors.Is(err, errMalformed) {
		t.Errorf("a path cut short: %v", err)
	}
}
