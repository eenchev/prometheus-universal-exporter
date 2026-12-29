package repository

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The decoder no longer pulls in the Prometheus client libraries; this keeps
// them from coming back unnoticed. The protobuf runtime they brought is back
// for the grpc request type alone, which the build tests below keep out of
// every build without it.
func TestGoModDoesNotNeedThePrometheusClientLibraries(t *testing.T) {
	raw, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for _, module := range []string{"github.com/prometheus/common", "github.com/prometheus/client_model", "github.com/munnerz/goautoneg"} {
		if strings.Contains(string(raw), module+" ") {
			t.Errorf("go.mod requires %s again; the prometheus decoder parses the text format itself (promparse.go)", module)
		}
	}
}

// usePythonPool swaps the shared Python worker pool for the length of a test,
// which is only safe while no test runs in parallel with another, in any
// package. The one exception is the tests of this package that render the
// chart, which requireHelm makes parallel: they wait for helm, and this
// package swaps no pool, which is checked here too.
func TestNoTestRunsInParallel(t *testing.T) {
	var files []string
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(path, "_test.go") {
			files = append(files, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	call := "t." + "Parallel("
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if file == filepath.Join("test", "repository", "chartrender_test.go") {
			if n := strings.Count(string(raw), call); n != 1 {
				t.Errorf("%s calls %s) %d times; requireHelm alone was meant to", file, call, n)
			}
			continue
		}
		if strings.Contains(string(raw), call) {
			t.Errorf("%s calls %s), but usePythonPool swaps the shared worker pool per test", file, call)
		}
		if swap := "Isolate" + "PythonWorkers"; strings.HasPrefix(file, filepath.Join("test", "repository")+string(filepath.Separator)) && strings.Contains(string(raw), swap) {
			t.Errorf("%s calls %s, which swaps the worker pool under the chart tests that run in parallel", file, swap)
		}
	}
}

// Only the tests give a Python script more time than its
// limits.script_timeout, and an interpreter another time to start in than
// the exporter's ten seconds: the exporter's own pool has no least time, so
// the limit a collector configures is the one its scripts run under, and its
// start timeout is the constant. Two more of the exporter's ten seconds are
// the same: only the tests give a TLS handshake with a target, or the headers
// of a request to the exporter, another time; and so are the twenty seconds
// of an attempt to connect to a grpc target. And only the tests have the
// ticks of the configuration watch reported to them: the exporter's own
// watch tells nobody of a tick. A call is looked for with and
// without the package or the value it is called on, so one from within the
// setter's own package counts too; the setter's declaration and a comment
// are no call.
func TestOnlyTestsGiveScriptsALeastTime(t *testing.T) {
	for _, setter := range []struct{ name, gives string }{
		{"SetLeastScriptTimeout", "gives every script of the pool more time than its limits.script_timeout"},
		{"SetStartTimeout", "gives every interpreter of the pool another time to start in than the exporter's"},
		{"SetTLSHandshakeTimeout", "gives every TLS handshake with a target another time than the exporter's"},
		{"SetGRPCConnectTimeout", "gives every attempt to connect to a grpc target another time than the exporter's"},
		{"SetReadHeaderTimeout", "gives the headers of a request to the exporter another time than the exporter's"},
		{"SetWatchTicked", "has every tick of the configuration watch reported"},
	} {
		call := setter.name + "("
		calls := 0
		err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for line := range strings.SplitSeq(string(raw), "\n") {
				line = strings.TrimSpace(line)
				declared := strings.HasPrefix(line, "func "+call) || strings.HasPrefix(line, "func (") && strings.Contains(line, ") "+call)
				if !strings.Contains(line, call) || strings.HasPrefix(line, "//") || declared {
					continue
				}
				calls++
				// fetchtest, which only tests import (testOnlyWithin), is
				// the tests' own.
				if !strings.HasSuffix(path, "_test.go") && filepath.ToSlash(filepath.Dir(path)) != "internal/fetch/fetchtest" {
					t.Errorf("%s calls %s), which %s; only the tests may", path, call, setter.gives)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if calls == 0 {
			t.Fatalf("no file calls %s): the test looks for a name that is gone", call)
		}
	}
}

// Only the tests hold the exporter in its --web.shutdown-delay: the wait is a
// variable of the main package (waitOutShutdownDelay), which a test of the
// shutdown replaces in the child process it runs the exporter in, so that the
// delay ends when the test has seen what it is about. The exporter itself
// declares it, as time.Sleep, and calls it, and nothing but a test sets it.
func TestOnlyTestsHoldTheShutdownDelay(t *testing.T) {
	const name = "waitOutShutdownDelay"
	declared, called, set := 0, 0, 0
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for line := range strings.SplitSeq(string(raw), "\n") {
			line = strings.TrimSpace(line)
			switch {
			case !strings.Contains(line, name), strings.HasPrefix(line, "//"):
			case strings.HasSuffix(path, "_test.go"):
				if strings.Contains(line, name+".Set(") {
					set++
				}
			case line == "var "+name+" = hook.New(time.Sleep)":
				declared++
			case strings.HasPrefix(line, name+".Get()("):
				called++
			default:
				t.Errorf("%s: %q: only a test may give the wait for --web.shutdown-delay another meaning than time.Sleep", path, line)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if declared != 1 || called != 1 || set == 0 {
		t.Fatalf("%s is declared %d times, called %d times and set by the tests %d times; want one declaration, one call and a test that sets it: the test looks for a name that is gone", name, declared, called, set)
	}
}

// internalLayers is the order of the internal packages: each may import only
// the ones before it (docs/SPECIFICATION-EXPORTER-DECODERS.md, section 7.1).
var internalLayers = []string{"hook", "allocapi", "model", "redact", "schemarule", "pagekit", "statusviews", "webguard", "kubeapi", "expr", "fetch", "requesttypes", "discovery", "decode", "transform", "config", "allocclient", "exporter", "allocator", "healthcheck", "oneshot"}

// testOnly are the internal packages only tests import: testutil, with the
// package within it, alloctest, that measures allocations, grpctest, the
// grpc request type's test server, sshtest, the sshfile request type's,
// sqltest, the sql request type's stand-in database, and kubetest, the
// stand-in Kubernetes API server of the kubernetes request type and of
// internal/kubeapi, redistest, the redis request type's stand-in server,
// ldaptest, the ldap request type's, kafkatest, the kafka request type's
// stand-in cluster, ipmitest, the ipmi request type's stand-in BMC,
// mongotest, the mongodb request type's stand-in server, jolokiatest, the
// jmx request type's stand-in agent, gcpmonitoringtest, the
// gcpmonitoring request type's stand-in API, and bacnettest, the bacnet
// request type's and the allocator's stand-in device.
var testOnly = map[string]bool{"bacnettest": true, "jolokiatest": true, "gcpmonitoringtest": true, "testutil": true, "grpctest": true, "sshtest": true, "sqltest": true, "kubetest": true, "redistest": true, "ldaptest": true, "kafkatest": true, "ipmitest": true, "mongotest": true}

// testOnlyWithin are the packages within another that only tests import:
// fetchtest, what the tests of the request types that are packages of their
// own share.
var testOnlyWithin = map[string]bool{"fetch/fetchtest": true}

// The internal packages stay layered, and the test-only ones stay out of the
// binary.
func TestInternalPackagesAreLayered(t *testing.T) {
	const prefix = "github.com/eenchev/prometheus-universal-exporter/internal/"
	rank := map[string]int{}
	for i, name := range internalLayers {
		rank[name] = i
	}
	dirs, err := os.ReadDir("internal")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		name := dir.Name()
		own, layered := rank[name]
		if !layered && !testOnly[name] {
			t.Errorf("internal/%s is not in internalLayers; add it where it belongs", name)
			continue
		}
		files, err := filepath.Glob(filepath.Join("internal", name, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		// A package within one is held to what holds for it.
		within, err := filepath.Glob(filepath.Join("internal", name, "*", "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range append(files, within...) {
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			test := strings.HasSuffix(file, "_test.go")
			for _, spec := range parsed.Imports {
				path, _ := strconv.Unquote(spec.Path.Value)
				imported, internal := strings.CutPrefix(path, prefix)
				if !internal {
					continue
				}
				if testOnlyWithin[imported] && !test {
					t.Errorf("%s imports internal/%s, which only tests may", file, imported)
				}
				imported, _, _ = strings.Cut(imported, "/")
				if testOnly[imported] {
					if !test {
						t.Errorf("%s imports internal/%s, which only tests may", file, imported)
					}
					continue
				}
				if testOnly[name] {
					if imported != "model" {
						t.Errorf("%s imports internal/%s; %s may import only internal/model, so every package's tests can use it", file, imported, name)
					}
					continue
				}
				// A package within one and the one it is within may
				// import each other, one way, as the compiler holds them
				// to: a request type's package within internal/fetch
				// builds on it, and internal/fetch builds on
				// internal/fetch/fastcgi. A test may know every request
				// type of its build.
				if imported == name || test && imported == "requesttypes" {
					continue
				}
				if rank[imported] >= own {
					t.Errorf("%s imports internal/%s, which comes after internal/%s in internalLayers", file, imported, name)
				}
			}
		}
	}
	for _, file := range []string{"main.go", "check.go", "cmd/pue-allocator/main.go"} {
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range parsed.Imports {
			for name := range testOnly {
				if strings.HasSuffix(spec.Path.Value, `/internal/`+name+`"`) || strings.Contains(spec.Path.Value, `/internal/`+name+`/`) {
					t.Errorf("%s imports internal/%s, which only tests may", file, name)
				}
			}
		}
	}
}
