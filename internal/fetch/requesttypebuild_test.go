package fetch

import (
	"go/build"
	"go/build/constraint"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Request types are chosen at build time. A default build carries every type
// but the opt-in ones; -tags select_request_types,request_type_<name>,...
// carries only the named ones. Each type lives in requesttype_<name>.go, or
// is a package of its own that internal/requesttypes/<name>.go imports
// (typeFile), behind `//go:build !select_request_types ||
// request_type_<name>`, an opt-in type behind `//go:build
// request_type_<name>` alone, and requesttype_none.go fails a selective
// build that names no type at all.

const requestTypeGuardFile = "requesttype_none.go"

// typeFile is the file of a request type whose constraint decides whether a
// build has it: internal/requesttypes/<name>.go.
func typeFile(name string) string {
	return filepath.Join("..", "requesttypes", name+".go")
}

// requestTypeFiles returns the type name of every
// internal/requesttypes/<name>.go.
func requestTypeFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "requesttypes", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, file := range files {
		base := filepath.Base(file)
		if strings.HasSuffix(file, "_test.go") || base == "doc.go" {
			continue
		}
		names = append(names, strings.TrimSuffix(base, ".go"))
	}
	sort.Strings(names)
	return names
}

func buildConstraint(t *testing.T, file string) string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if constraint.IsGoBuild(line) {
			return line
		}
	}
	t.Fatalf("%s has no //go:build line", file)
	return ""
}

// selectionConstraint is the constraint a type's file, and its own tests'
// file, carries: an opt-in type's names its tag alone, so a default build
// leaves it out.
func selectionConstraint(name string) string {
	if slices.Contains(optInRequestTypes, name) {
		return "//go:build request_type_" + name
	}
	return "//go:build !select_request_types || request_type_" + name
}

// Every type's file carries exactly the constraint that makes the scheme work,
// and KnownRequestTypes names exactly the types that have a file. The
// opt-in types are among them.
func TestEveryRequestTypeFileHasItsSelectionConstraint(t *testing.T) {
	names := requestTypeFiles(t)
	known := append([]string(nil), KnownRequestTypes...)
	sort.Strings(known)
	if !reflect.DeepEqual(names, known) {
		t.Fatalf("request type files %v, but knownRequestTypes is %v", names, known)
	}
	for _, name := range optInRequestTypes {
		if !slices.Contains(KnownRequestTypes, name) {
			t.Errorf("the opt-in type %s is not in knownRequestTypes", name)
		}
	}
	for _, name := range names {
		file := typeFile(name)
		if got, want := buildConstraint(t, file), selectionConstraint(name); got != want {
			t.Errorf("%s: constraint %q, want %q", file, got, want)
		}
	}
	// http, internal/fetch's own type, registers from requesttype_http.go,
	// under the constraint its file of internal/requesttypes carries.
	if got, want := buildConstraint(t, "requesttype_http.go"), selectionConstraint(RequestTypeHTTP); got != want {
		t.Errorf("requesttype_http.go: constraint %q, want %q", got, want)
	}
}

// The guard must exclude itself as soon as any one type is selected, so its
// constraint names every type.
func TestTheGuardNamesEveryRequestType(t *testing.T) {
	var want strings.Builder
	want.WriteString("//go:build select_request_types")

	for _, name := range requestTypeFiles(t) {
		want.WriteString(" && !request_type_")
		want.WriteString(name)
	}

	if got := buildConstraint(t, requestTypeGuardFile); got != want.String() {
		t.Fatalf("%s: constraint %q, want %q", requestTypeGuardFile, got, want.String())
	}
}

// Which files each tag set compiles, evaluated with the Go toolchain's own
// constraint rules.
func TestBuildTagsSelectTheRequestTypeFiles(t *testing.T) {
	included := func(tags ...string) map[string]bool {
		ctx := build.Default
		ctx.BuildTags = tags
		// Keyed by the type's name, and the guard by its file's.
		files := map[string]string{requestTypeGuardFile: requestTypeGuardFile}
		for _, name := range KnownRequestTypes {
			files[name] = typeFile(name)
		}
		out := map[string]bool{}
		for key, file := range files {
			ok, err := ctx.MatchFile(filepath.Dir(file), filepath.Base(file))
			if err != nil {
				t.Fatal(err)
			}
			out[key] = ok
		}
		return out
	}
	all := included()
	for _, name := range KnownRequestTypes {
		if got, want := all[name], !slices.Contains(optInRequestTypes, name); got != want {
			t.Errorf("a default build compiles %s: %v, want %v (an opt-in type is left out)", name, got, want)
		}
	}
	// An opt-in type's tag adds it to a default build, and to a selective
	// one, as any type's does.
	for _, name := range optInRequestTypes {
		withIt := included("request_type_" + name)
		if !withIt[name] || !withIt[RequestTypeHTTP] || withIt[requestTypeGuardFile] {
			t.Errorf("-tags request_type_%s compiles %v", name, withIt)
		}
		alone := included("select_request_types", "request_type_"+name)
		if !alone[name] || alone[RequestTypeHTTP] || alone[requestTypeGuardFile] {
			t.Errorf("-tags select_request_types,request_type_%s compiles %v", name, alone)
		}
	}
	if all[requestTypeGuardFile] {
		t.Error("a default build compiles the guard, so it cannot build")
	}
	onlyHTTP := included("select_request_types", "request_type_http")
	if !onlyHTTP[RequestTypeHTTP] || onlyHTTP[RequestTypeLocalFile] || onlyHTTP[requestTypeGuardFile] {
		t.Errorf("-tags select_request_types,request_type_http compiles %v", onlyHTTP)
	}
	onlyFiles := included("select_request_types", "request_type_localfile")
	if !onlyFiles[RequestTypeLocalFile] || onlyFiles[RequestTypeHTTP] || onlyFiles[requestTypeGuardFile] {
		t.Errorf("-tags select_request_types,request_type_localfile compiles %v", onlyFiles)
	}
	onlyGraphite := included("select_request_types", "request_type_graphite")
	if !onlyGraphite[RequestTypeGraphite] || onlyGraphite[RequestTypeHTTP] || onlyGraphite[RequestTypeLocalFile] || onlyGraphite[requestTypeGuardFile] {
		t.Errorf("-tags select_request_types,request_type_graphite compiles %v", onlyGraphite)
	}
	none := included("select_request_types")
	if !none[requestTypeGuardFile] || none[RequestTypeHTTP] {
		t.Errorf("-tags select_request_types alone compiles %v; it should compile only the guard", none)
	}
}

// A type's own tests are compiled only with the type, so every single-type
// selection vets with its tests, as CI does.
func TestRequestTypeTestFilesCarryTheirTypesConstraint(t *testing.T) {
	for _, name := range requestTypeFiles(t) {
		file := "requesttype_" + name + "_test.go"
		if _, err := os.Stat(file); err != nil {
			continue
		}
		if got, want := buildConstraint(t, file), selectionConstraint(name); got != want {
			t.Errorf("%s: constraint %q, want %q", file, got, want)
		}
	}
}

// The message for a missing request.type shows a type to write, and it is one
// this build carries: http where the build has it, and otherwise the first of
// its own, so following the message never ends at "this build of the exporter
// does not include it".
func TestAMissingRequestTypeIsToldATypeThisBuildHas(t *testing.T) {
	want := BuiltRequestTypes()[0]
	if RequestTypes[RequestTypeHTTP] != nil {
		want = RequestTypeHTTP
	}
	err := ValidateRequest(&model.Collector{Name: "untyped"})
	if err == nil || !strings.Contains(err.Error(), "(add `type: "+want+"` to its request block)") {
		t.Fatalf("err=%v, want it to show type: %s", err, want)
	}
	for _, name := range KnownRequestTypes {
		if RequestTypes[name] == nil && strings.Contains(err.Error(), "`type: "+name+"`") {
			t.Errorf("the message shows %s, which this build does not include: %v", name, err)
		}
	}
}

// A collector of a type left out of the build is told the build does not
// include it and how to build one that does: an opt-in type, which the
// default build and the image leave out, by OPT_IN_REQUEST_TYPES and its
// tag, and any other type by the default build, which includes every
// type, and its tag. The tree has no opt-in type now, so one is named for
// the test alone.
func TestATypeLeftOutOfTheBuildIsToldHowToBuildWithIt(t *testing.T) {
	err := unbuiltTypeError(&model.Collector{Name: "c", Request: model.RequestConfig{Type: "zzoptin"}}, []string{"zzoptin"})
	for _, want := range []string{`collector "c" uses request.type "zzoptin", which this build of the exporter does not include`, "zzoptin is an opt-in type, which the default build and the published image leave out", "OPT_IN_REQUEST_TYPES=zzoptin", "request_type_zzoptin"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("an opt-in type: %v, want %q", err, want)
		}
	}
	for _, name := range KnownRequestTypes {
		if RequestTypes[name] != nil {
			continue
		}
		// Each type left out, taken for one of the default build.
		err := unbuiltTypeError(&model.Collector{Name: "c", Request: model.RequestConfig{Type: name}}, nil)
		for _, want := range []string{"which this build of the exporter does not include", "the default build includes every type", "request_type_" + name} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v, want %q", name, err, want)
			}
		}
		if err != nil && strings.Contains(err.Error(), "opt-in") {
			t.Errorf("%s, of the default build, is told it is opt-in: %v", name, err)
		}
	}
}

// The tests of every request type that is a package of its own run as
// internal/fetch's do, with its bounds on a TLS handshake and on connecting
// to a grpc target (fetchtest.Main), so a test that is not about the bound
// does not fail by the exporter's own on a busy machine.
func TestEveryTypePackagesTestsRunWithFetchsBounds(t *testing.T) {
	for _, name := range requestTypeFiles(t) {
		if name == RequestTypeHTTP {
			continue
		}
		file := filepath.Join("..", "fetch", name, "main_test.go")
		raw, err := os.ReadFile(file)
		if err != nil || !strings.Contains(string(raw), "os.Exit(fetchtest.Main(m))") {
			t.Errorf("%s: %v; the package's TestMain is to run os.Exit(fetchtest.Main(m))", file, err)
		}
	}
}
