package jmx

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/jolokiatest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// jmxCollector is a validated jmx collector, edited by edit first.
func jmxCollector(t *testing.T, edit func(*model.Collector, *JMXConfig)) *model.Collector {
	t.Helper()
	c, own := &model.Collector{Name: "jvm", Request: model.RequestConfig{Type: fetch.RequestTypeJMX}}, JMXConfig{}
	if edit != nil {
		edit(c, &own)
	}
	c.Request.Own = own
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	return c
}

// jmxFetch scrapes target with c.
func jmxFetch(t *testing.T, c *model.Collector, target string) (*fetch.HTTPResponse, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return fetch.FetchCollector(ctx, target, c, fetch.RequestOverrides{}, nil)
}

// jmxDoc scrapes target with c and reads the answer's document.
func jmxDoc(t *testing.T, c *model.Collector, target string) (jmxDocument, error) {
	t.Helper()
	resp, err := jmxFetch(t, c, target)
	if err != nil {
		return jmxDocument{}, err
	}
	var doc jmxDocument
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("%v in %s", err, resp.Body)
	}
	return doc, nil
}

// jvmAgent is a stand-in agent with a JVM's MBeans: its memory, two
// garbage collectors, named name first as the JDK registers them, its
// threads, a Kafka broker's topic metrics, and an application's MBean
// whose name has a quoted value with a comma in it, registered with its
// properties out of their alphabetical order.
func jvmAgent(t *testing.T) *jolokiatest.Agent {
	t.Helper()
	agent := jolokiatest.Start(t)
	agent.Edit(func(a *jolokiatest.Agent) {
		a.MBeans = map[string]map[string]any{
			"java.lang:type=Memory": {
				"HeapMemoryUsage": map[string]any{"init": 100, "used": 4148440, "committed": 100663296, "max": 1566572544},
				"Verbose":         false,
				"ObjectName":      map[string]any{"objectName": "java.lang:type=Memory"},
			},
			"java.lang:type=Runtime":                                     {"Uptime": 5000, "BootClassPath": "ERROR: java.lang.UnsupportedOperationException : boot class path mechanism is not supported (class java.lang.UnsupportedOperationException)"},
			"java.lang:name=G1 Young Generation,type=GarbageCollector":   {"CollectionCount": 12, "CollectionTime": 40, "Valid": true, "MemoryPoolNames": []any{"G1 Eden Space"}},
			"java.lang:name=G1 Old Generation,type=GarbageCollector":     {"CollectionCount": 0, "CollectionTime": 0, "Valid": true},
			"kafka.server:type=BrokerTopicMetrics,name=MessagesInPerSec": {"Count": 1500, "OneMinuteRate": 2.5},
			"kafka.server:type=BrokerTopicMetrics,name=BytesInPerSec":    {"Count": 90000, "OneMinuteRate": 150.25},
			"java.lang:type=Threading":                                   {"ThreadCount": 21, "DaemonThreadCount": 17},
			`com.example:type=Demo,name="a,b",zone=eu`:                   {"Requests": 42, "Healthy": true, "Name": "x", "Usage": map[string]any{"used": 10, "max": 20}},
		}
	})
	return agent
}

// A scrape POSTs one bulk request to the agent's /jolokia/: its version,
// then a read of each entry of request.mbeans, with the attributes an entry
// lists, every read asking names in the order they were registered in, no
// failing attribute to fail it, and no stack trace. The document has the
// agent's version without its configuration, each MBean read once, by
// name, with its domain and its properties in its name's order, its
// attributes as the agent gave them, and each number or boolean among them
// as a sample, with the keys it was found under; strings and arrays have
// none.
func TestAJMXScrapeReadsTheMBeans(t *testing.T) {
	agent := jvmAgent(t)
	c := jmxCollector(t, func(_ *model.Collector, own *JMXConfig) {
		own.MBeans = []JMXMBean{
			{MBean: "java.lang:type=Memory", Attributes: []string{"HeapMemoryUsage", "Verbose"}},
			{MBean: "java.lang:type=GarbageCollector,*"},
			{MBean: "kafka.server:type=BrokerTopicMetrics,name=MessagesInPerSec", Attributes: []string{"Count"}},
			{MBean: "java.lang:*"},
			{MBean: "com.example:type=Demo,*"},
		}
	})
	doc, err := jmxDoc(t, c, agent.URL)
	if err != nil {
		t.Fatal(err)
	}
	asked := agent.Asked()
	if len(asked) != 1 || len(asked[0]) != 6 || asked[0][0]["type"] != "version" || asked[0][1]["mbean"] != "java.lang:type=Memory" || !reflect.DeepEqual(asked[0][1]["attribute"], []any{"HeapMemoryUsage", "Verbose"}) || asked[0][2]["attribute"] != nil {
		t.Fatalf("asked %v", asked)
	}
	if config, _ := asked[0][4]["config"].(map[string]any); config["canonicalNaming"] != false || config["ignoreErrors"] != true || config["includeStackTrace"] != false {
		t.Errorf("config %v", config)
	}
	if doc.Agent["agent"] != "2.1.2" || doc.Agent["config"] != nil || len(doc.Errors) != 0 {
		t.Errorf("agent %v, errors %q", doc.Agent, doc.Errors)
	}
	var names []string
	for _, m := range doc.MBeans {
		names = append(names, m.Name)
	}
	if want := []string{
		`com.example:type=Demo,name="a,b",zone=eu`,
		"java.lang:name=G1 Old Generation,type=GarbageCollector", "java.lang:name=G1 Young Generation,type=GarbageCollector",
		"java.lang:type=Memory", "java.lang:type=Runtime", "java.lang:type=Threading",
		"kafka.server:type=BrokerTopicMetrics,name=MessagesInPerSec",
	}; !reflect.DeepEqual(names, want) {
		t.Fatalf("mbeans %q", names)
	}
	demo, memory := doc.MBeans[0], doc.MBeans[3]
	if demo.Domain != "com.example" || !reflect.DeepEqual(demo.Properties, []jmxProperty{{"type", "Demo"}, {"name", `"a,b"`}, {"zone", "eu"}}) {
		t.Errorf("demo %+v", demo)
	}
	// The runtime's BootClassPath could not be read: no error, as the
	// pattern named no attribute, but unread and counted.
	if runtime := doc.MBeans[4]; runtime.Attributes["BootClassPath"] != nil || !reflect.DeepEqual(runtime.Unread, []string{"BootClassPath"}) || doc.UnreadAttributes != 1 || memory.Unread == nil || len(memory.Unread) != 0 {
		t.Errorf("runtime %+v, memory's unread %v, unread attributes %d", runtime, memory.Unread, doc.UnreadAttributes)
	}
	// The first entry read the memory's two attributes, and the pattern
	// after it read it no more.
	if len(memory.Attributes) != 2 || memory.Attributes["Verbose"] != false {
		t.Errorf("memory %+v", memory)
	}
	samples := map[string]float64{}
	for _, s := range doc.Samples {
		samples[s.MBean+" "+strings.Join(append([]string{s.Attribute}, s.Path...), ".")] = s.Value
	}
	for key, want := range map[string]float64{
		"java.lang:type=Memory HeapMemoryUsage.used":                               4148440,
		"java.lang:type=Memory Verbose":                                            0,
		"java.lang:name=G1 Young Generation,type=GarbageCollector CollectionCount": 12,
		"java.lang:name=G1 Young Generation,type=GarbageCollector Valid":           1,
		"kafka.server:type=BrokerTopicMetrics,name=MessagesInPerSec Count":         1500,
		`com.example:type=Demo,name="a,b",zone=eu Usage.max`:                       20,
	} {
		if got, ok := samples[key]; !ok || got != want {
			t.Errorf("%s: %v, %v", key, got, ok)
		}
	}
	for key := range samples {
		if strings.Contains(key, "MemoryPoolNames") || strings.Contains(key, " Name") || strings.Contains(key, "ObjectName") {
			t.Errorf("a sample of a string or an array: %s", key)
		}
	}
	if s := doc.Samples[0]; s.Domain != "com.example" || s.Properties["zone"] != "eu" || s.Path == nil {
		t.Errorf("first sample %+v", s)
	}
}

// With request.format jmx_exporter, the answer is the samples as
// Prometheus text, named as jmx_exporter names them without rules: the
// domain, the first property's value, the attribute and the keys within
// it, made safe, labelled with the other properties; untyped, each family
// together.
func TestAJMXScrapeWritesJMXExportersNames(t *testing.T) {
	agent := jvmAgent(t)
	c := jmxCollector(t, func(c *model.Collector, _ *JMXConfig) { c.Request.Format = formatJMXExporter })
	resp, err := jmxFetch(t, c, agent.URL)
	if err != nil {
		t.Fatal(err)
	}
	body := string(resp.Body)
	if ct := resp.Headers.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
		t.Errorf("Content-Type %q", ct)
	}
	for _, want := range []string{
		"# TYPE java_lang_Memory_HeapMemoryUsage_used untyped\njava_lang_Memory_HeapMemoryUsage_used 4.14844e+06\n",
		"java_lang_Memory_Verbose 0\n",
		"java_lang_G1_Young_Generation_CollectionCount{type=\"GarbageCollector\"} 12\n",
		"# TYPE kafka_server_BrokerTopicMetrics_Count untyped\n" +
			"kafka_server_BrokerTopicMetrics_Count{name=\"BytesInPerSec\"} 90000\n" +
			"kafka_server_BrokerTopicMetrics_Count{name=\"MessagesInPerSec\"} 1500\n",
		"kafka_server_BrokerTopicMetrics_OneMinuteRate{name=\"BytesInPerSec\"} 150.25\n",
		"java_lang_Threading_ThreadCount 21\n",
		`com_example_Demo_Usage_used{name="\"a,b\"",zone="eu"} 10` + "\n",
		"# HELP com_example_Demo_Healthy com.example:type=Demo,name=\"a,b\",zone=eu Healthy\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in\n%s", want, body)
		}
	}
}

// A read the agent refuses, or of an MBean that is not registered, is
// among the document's errors and the other reads are kept, and so is an
// attribute an entry names that could not be read; a pattern that matches
// no MBean reads none, and is no error. A wrong account is
// answered with the agent's status, which fails the scrape as an http
// request's does; an answer that is not Jolokia's fails it.
func TestAJMXScrapeFailsAsItShould(t *testing.T) {
	agent := jvmAgent(t)
	agent.Edit(func(a *jolokiatest.Agent) { a.Refuse["java.lang:type=Threading"] = 403 })
	c := jmxCollector(t, func(_ *model.Collector, own *JMXConfig) {
		own.MBeans = []JMXMBean{
			{MBean: "java.lang:type=Threading"}, {MBean: "java.lang:type=Memory", Attributes: []string{"Verbose", "Nope"}},
			{MBean: "java.lang:type=Runtime"}, {MBean: "nope:*"}, {MBean: "nope:type=X"},
		}
	})
	doc, err := jmxDoc(t, c, agent.URL)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{
		"the agent answered the read of java.lang:type=Threading with status 403: java.lang.SecurityException : Reading attribute is forbidden for MBean java.lang:type=Threading",
		"the agent could not read Nope of java.lang:type=Memory: No such attribute: Nope (class javax.management.AttributeNotFoundException)",
		"the agent answered the read of nope:type=X with status 404: javax.management.InstanceNotFoundException : nope:type=X",
	}; !reflect.DeepEqual(doc.Errors, want) || len(doc.MBeans) != 2 {
		t.Fatalf("errors %q, mbeans %+v", doc.Errors, doc.MBeans)
	}
	// An attribute that fails is left out, of an entry that named it or
	// not; the entry that read every attribute says nothing of it.
	if memory, runtime := doc.MBeans[0].Attributes, doc.MBeans[1].Attributes; len(memory) != 1 || len(runtime) != 1 || runtime["Uptime"] != 5000.0 {
		t.Errorf("attributes %v and %v", memory, runtime)
	}

	agent.Edit(func(a *jolokiatest.Agent) { a.Username, a.Password = "monitor", "s3cret" })
	if resp, err := jmxFetch(t, c, agent.URL); err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without the account: %+v, %v", resp, err)
	}
	withAccount := jmxCollector(t, func(c *model.Collector, _ *JMXConfig) {
		c.Request.BasicAuth = &model.BasicAuth{UsernameFile: testutil.WriteFile(t, "username", "monitor\n"), PasswordFile: testutil.WriteFile(t, "password", "s3cret\n")}
	})
	if doc, err := jmxDoc(t, withAccount, agent.URL); err != nil || len(doc.MBeans) != 8 {
		t.Errorf("with the account: %+v, %v", doc, err)
	}

	for answer, want := range map[string]string{
		"<html>not here</html>": "the answer is not Jolokia's",
		`{"status":400,"error_type":"java.lang.IllegalArgumentException","error":"Invalid JSON request"}`: "the agent refused the request with status 400: Invalid JSON request",
		`[{"status":200,"value":{}}]`: "the agent answered 1 of the 2 requests sent, which is not Jolokia's protocol",
	} {
		other := jolokiatest.Start(t)
		other.Edit(func(a *jolokiatest.Agent) { a.Answer = answer })
		if _, err := jmxFetch(t, jmxCollector(t, nil), other.URL); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", answer, err, want)
		}
	}
}

// A jmx collector reads every MBean when request.mbeans is left out, as
// a document, from /jolokia/; an entry is an ObjectName or a pattern, its
// attributes each named once; and a jmx_exporter collector is not decoded
// as JSON.
func TestAJMXCollectorIsValidated(t *testing.T) {
	c := jmxCollector(t, nil)
	if own := jmxRequest(c); !reflect.DeepEqual(own.MBeans, []JMXMBean{{MBean: "*:*"}}) || c.Request.Format != formatDocument || c.Request.Path != "/jolokia/" {
		t.Errorf("defaults %+v, path %q", own, c.Request.Path)
	}
	for _, x := range []struct {
		edit func(*model.Collector, *JMXConfig)
		want string
	}{
		{func(_ *model.Collector, own *JMXConfig) { own.MBeans = []JMXMBean{} }, "request.mbeans is empty"},
		{func(_ *model.Collector, own *JMXConfig) { own.MBeans = []JMXMBean{{MBean: "java.lang"}} }, `request.mbeans[0].mbean "java.lang" is no ObjectName: it has no colon`},
		{func(_ *model.Collector, own *JMXConfig) { own.MBeans = []JMXMBean{{MBean: "app:name={{param_app}}"}} }, "request.mbeans[0].mbean has a placeholder"},
		{func(_ *model.Collector, own *JMXConfig) {
			own.MBeans = []JMXMBean{{MBean: "a:b=c", Attributes: []string{}}}
		}, "request.mbeans[0].attributes is empty"},
		{func(_ *model.Collector, own *JMXConfig) {
			own.MBeans = []JMXMBean{{MBean: "a:b=c", Attributes: []string{"X", "X"}}}
		}, "request.mbeans[0].attributes lists X twice"},
		{func(c *model.Collector, _ *JMXConfig) { c.Request.Format = "prometheus" }, `request.format is "prometheus"`},
		{func(c *model.Collector, _ *JMXConfig) { c.Request.Format, c.Decoder.Type = formatJMXExporter, "json" }, "request.format jmx_exporter answers Prometheus text"},
	} {
		col, own := &model.Collector{Name: "jvm", Request: model.RequestConfig{Type: fetch.RequestTypeJMX}}, JMXConfig{}
		x.edit(col, &own)
		col.Request.Own = own
		if err := fetch.ValidateRequest(col); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%v, want %q", err, x.want)
		}
	}
	many := make([]JMXMBean, jmxMaxEntries+1)
	for i := range many {
		many[i] = JMXMBean{MBean: fmt.Sprintf("a:n=%d", i)}
	}
	col := &model.Collector{Name: "jvm", Request: model.RequestConfig{Type: fetch.RequestTypeJMX, Own: JMXConfig{MBeans: many}}}
	if err := fetch.ValidateRequest(col); err == nil || !strings.Contains(err.Error(), "has 101 entries, more than 100") {
		t.Errorf("101 entries: %v", err)
	}
}

// An ObjectName reads into its domain and its properties in its own order,
// a quoted value whole; one Jolokia could not read is refused at load,
// since it would fail the whole bulk request; a name is made safe as
// jmx_exporter makes it.
func TestObjectNamesAndSafeNames(t *testing.T) {
	for name, want := range map[string]string{
		"*:*": "", "java.lang:type=*": "", "kafka.server:type=BrokerTopicMetrics,*": "", `app:name="a,\"b\"",zone=eu`: "", "a:b=": "",
		"a:":          "it has no properties",
		"a:b":         `its property "b" has no =`,
		"a:b=1,b=2":   "it has the key b twice",
		`a:name="x`:   "the value of name is a quote that is never closed",
		`a:name="x"y`: "the value of name has text after its closing quote",
		"a:b=x:y":     `the value of b has one of =:"; quote it`,
		"a:b=c,":      "it ends with a comma",
		"a:*=c":       `its property key "*" is empty or has one of ,=:*?`,
		"a:b=c\nd":    "it has a control character",
	} {
		if got := checkObjectName(name); got != want {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
	domain, properties := parseObjectName(`kafka.server:type=BrokerTopicMetrics,name="a,\"b\"",topic=orders`)
	if domain != "kafka.server" || !reflect.DeepEqual(properties, []jmxProperty{{"type", "BrokerTopicMetrics"}, {"name", `"a,\"b\""`}, {"topic", "orders"}}) {
		t.Errorf("%q %q", domain, properties)
	}
	for in, want := range map[string]string{
		"java.lang_Memory_HeapMemoryUsage_used": "java_lang_Memory_HeapMemoryUsage_used",
		"a..b__c-d":                             "a_b_c_d",
		"2xx:count":                             "_2xx:count",
		"Ünicode":                               "_nicode",
	} {
		if got := safeName(in); got != want {
			t.Errorf("safeName(%q) = %q, want %q", in, got, want)
		}
	}
}

// Two series of the same name are told apart by their labels whatever
// their values hold, as a value that reads like the labels of the other:
// app:type=T,a=x] [b y and app:type=T,a=x,b=y are two series. A series
// named and labelled as one before it is left out.
func TestJMXExporterSeriesAreKeptApartByTheirLabels(t *testing.T) {
	sample := func(name string) jmxSample {
		domain, properties := parseObjectName(name)
		return jmxSample{MBean: name, Domain: domain, Attribute: "Count", Path: []string{}, Value: 1, ordered: properties}
	}
	body := string(jmxExposition(&jmxDocument{Samples: []jmxSample{
		sample("app:type=T,a=x] [b y"), sample("app:type=T,a=x,b=y"), sample("app:type=T,a-b=1"), sample("app:type=T,a_b=1"),
	}}))
	for _, want := range []string{`app_T_Count{a="x] [b y"} 1`, `app_T_Count{a="x",b="y"} 1`, `app_T_Count{a_b="1"} 1`} {
		if strings.Count(body, want+"\n") != 1 {
			t.Errorf("not once %q in\n%s", want, body)
		}
	}
}

// Jolokia 2.1 answers "Unsupported" for an attribute the JVM does not
// support, where it writes ERROR: and a message for any other that failed:
// it is unread too, not a string the attribute has.
func TestAnAttributeJolokiaSaysIsUnsupportedIsUnread(t *testing.T) {
	agent := jvmAgent(t)
	const pool = "java.lang:name=G1 Eden Space,type=MemoryPool"
	agent.Edit(func(a *jolokiatest.Agent) {
		a.MBeans[pool] = map[string]any{"UsageThreshold": "Unsupported", "CollectionUsageThreshold": 0}
	})
	c := jmxCollector(t, func(_ *model.Collector, own *JMXConfig) {
		own.MBeans = []JMXMBean{{MBean: pool, Attributes: []string{"UsageThreshold", "CollectionUsageThreshold"}}}
	})
	doc, err := jmxDoc(t, c, agent.URL)
	if err != nil {
		t.Fatal(err)
	}
	if doc.UnreadAttributes != 1 || len(doc.MBeans) != 1 || !reflect.DeepEqual(doc.MBeans[0].Unread, []string{"UsageThreshold"}) || len(doc.MBeans[0].Attributes) != 1 {
		t.Errorf("mbeans %+v, %d unread", doc.MBeans, doc.UnreadAttributes)
	}
	if want := []string{"the agent could not read UsageThreshold of " + pool + ": Unsupported"}; !reflect.DeepEqual(doc.Errors, want) {
		t.Errorf("errors %q, want %q", doc.Errors, want)
	}
}

// Jolokia cuts the MBeans a pattern matches at maxCollectionSize without
// saying so: more than a thousand are all read, and more than a scrape
// reads fail it rather than being left out.
func TestAPatternOfManyMBeansIsReadWhole(t *testing.T) {
	agent := jolokiatest.Start(t)
	add := func(n int) {
		agent.Edit(func(a *jolokiatest.Agent) {
			for i := range n {
				a.MBeans[fmt.Sprintf("app:type=T,id=%d", i)] = map[string]any{"X": i}
			}
		})
	}
	add(1500)
	c := jmxCollector(t, func(_ *model.Collector, own *JMXConfig) { own.MBeans = []JMXMBean{{MBean: "app:*"}} })
	if doc, err := jmxDoc(t, c, agent.URL); err != nil || len(doc.MBeans) != 1500 || len(doc.Errors) != 0 {
		t.Fatalf("%v, %d MBeans, errors %q", err, len(doc.MBeans), doc.Errors)
	}
	add(jmxMaxMBeans + 5)
	if _, err := jmxFetch(t, c, agent.URL); err == nil || !strings.Contains(err.Error(), "more than 10000 MBeans") {
		t.Errorf("past the limit: %v", err)
	}
}

// A * or ? that a backslash escapes in a quoted value stands for itself:
// the name is one MBean's, not a pattern. Two entries that write one
// MBean's properties in another order name the same one, read once.
func TestJMXNamesThatAreNoPatternAndNamesInAnotherOrder(t *testing.T) {
	agent := jolokiatest.Start(t)
	const starred = `app:type=Pool,name="a\*b\?"`
	agent.Edit(func(a *jolokiatest.Agent) {
		a.MBeans[starred] = map[string]any{"X": 1}
		a.MBeans["app:type=T,name=x"] = map[string]any{"X": 2}
		a.MBeans["app:name=x,type=T"] = map[string]any{"X": 2}
	})
	doc, err := jmxDoc(t, jmxCollector(t, func(_ *model.Collector, own *JMXConfig) {
		own.MBeans = []JMXMBean{{MBean: starred}, {MBean: "app:type=T,name=x"}, {MBean: "app:name=x,type=T"}}
	}), agent.URL)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Samples) != 2 || doc.MBeans[0].Name != starred || doc.MBeans[1].Name != "app:type=T,name=x" || len(doc.Errors) != 0 {
		t.Errorf("samples %+v, errors %q", doc.Samples, doc.Errors)
	}
	for name, want := range map[string]bool{"*:*": true, "a:b=c?": true, `a:b="x*"`: true, `a:b="x\\*"`: true, starred: false, "a:b=c": false} {
		if got := isPattern(name); got != want {
			t.Errorf("isPattern(%s) = %t", name, got)
		}
	}
}
