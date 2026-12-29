package repository

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The released image carries its version and revision: the build stage has
// no git, and .dockerignore keeps .git out, so the revision is passed in.
func TestDockerfileSetsTheVersion(t *testing.T) {
	raw, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Skipf("no Dockerfile to check: %v", err)
	}
	for _, want := range []string{"ARG VERSION\n", "-X main.version=${VERSION}", "ARG REVISION\n", "-X main.revision=${REVISION}"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the Dockerfile is missing %q", want)
		}
	}
	release, err := os.ReadFile(".github/workflows/release.yml")
	if err == nil && !strings.Contains(string(release), "REVISION=${{ github.sha }}") {
		t.Error("the release workflow does not pass the image its revision")
	}
	ignore, err := os.ReadFile(".dockerignore")
	if err != nil || !strings.Contains(string(ignore), "\n.git\n") {
		t.Errorf(".dockerignore does not keep .git out of the build context: %v", err)
	}
}

// The image carries no BeautifulSoup and no pip, and its lxml is at or above
// 6.1.0, the first release without CVE-2026-41066.
func TestDockerfileImageContents(t *testing.T) {
	raw, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Skipf("no Dockerfile to check: %v", err)
	}
	dockerfile := string(raw)
	if strings.Contains(strings.ToLower(dockerfile), "beautifulsoup") {
		t.Error("the Dockerfile still installs BeautifulSoup")
	}
	if !strings.Contains(dockerfile, "pip uninstall -y pip") {
		t.Error("the Dockerfile no longer removes pip from the runtime image")
	}
	if !strings.Contains(dockerfile, "apt-get upgrade") {
		t.Error("the Dockerfile no longer applies Debian security updates at build time")
	}
	match := regexp.MustCompile(`(?m)^ARG LXML_VERSION=(\d+)\.(\d+)`).FindStringSubmatch(dockerfile)
	if match == nil {
		t.Fatal("the Dockerfile no longer pins LXML_VERSION")
	}
	// The final image starts empty and takes what the python stage chose, so
	// that no shell or tool of the base is in it, with dpkg's entries of the
	// packages, without which a scanner reports none of them.
	_, final, found := strings.Cut(dockerfile, "\nFROM scratch\n")
	if !found || !strings.Contains(final, "COPY --from=python /rootfs/ /") || strings.Contains(final, "\nFROM ") {
		t.Error("the final image is no longer FROM scratch with the python stage's /rootfs")
	}
	if regexp.MustCompile(`(?m)^(RUN|CMD|ENTRYPOINT|HEALTHCHECK CMD) [^\[]`).MatchString(final) {
		t.Error("the final image runs a command through a shell, which it does not have")
	}
	if !strings.Contains(dockerfile, "dpkg-query --status $packages > /rootfs/var/lib/dpkg/status") {
		t.Error("the image no longer lists its Debian packages for a scanner")
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	if major < 6 || major == 6 && minor < 1 {
		t.Errorf("LXML_VERSION %s.%s is older than 6.1.0, which fixes CVE-2026-41066", match[1], match[2])
	}
}

// The image names its user by number, and the chart runs the pod as the same
// user: Kubernetes can verify runAsNonRoot only for a numeric user, so an
// image whose USER is a name would not start under the chart's defaults.
func TestTheImageUserIsNumeric(t *testing.T) {
	raw, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Skipf("no Dockerfile to check: %v", err)
	}
	users := regexp.MustCompile(`(?m)^USER\s+(\S+)\s*$`).FindAllStringSubmatch(string(raw), -1)
	if len(users) == 0 {
		t.Fatal("the Dockerfile sets no USER, so the image runs as root")
	}
	last := users[len(users)-1][1]
	if !regexp.MustCompile(`^[1-9][0-9]*(:[0-9]+)?$`).MatchString(last) {
		t.Fatalf("the image's USER %q is not a non-zero number, which runAsNonRoot cannot verify", last)
	}
	uid, _, _ := strings.Cut(last, ":")
	values := readChartFile(t, "values.yaml")
	for _, key := range []string{"runAsUser", "runAsGroup", "fsGroup"} {
		if !strings.Contains(values, "\n  "+key+": "+uid+"\n") {
			t.Errorf("podSecurityContext.%s is not the image's user, %s", key, uid)
		}
	}
}

// The image checks its own health with the exporter's --healthcheck, since it
// has no curl or wget, in exec form, so no shell runs on every check, and at
// the listen address CMD gives.
func TestTheImageChecksItsHealthWithTheExporter(t *testing.T) {
	raw, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Skipf("no Dockerfile to check: %v", err)
	}
	dockerfile := string(raw)
	health := regexp.MustCompile(`(?m)^HEALTHCHECK (?:--\S+ )*CMD \["/bin/prometheus-universal-exporter", "--healthcheck", "(--web\.listen-address=[^"]+)"\]$`).FindStringSubmatch(dockerfile)
	if health == nil {
		t.Fatal("the Dockerfile has no HEALTHCHECK running /bin/prometheus-universal-exporter --healthcheck with a listen address")
	}
	cmd := regexp.MustCompile(`(?m)^CMD \[.*"(--web\.listen-address=[^"]+)".*\]$`).FindStringSubmatch(dockerfile)
	if cmd == nil || cmd[1] != health[1] {
		t.Errorf("the HEALTHCHECK asks %s, and CMD listens with %v", health[1], cmd)
	}
	if !strings.Contains(dockerfile, `ENTRYPOINT ["/bin/prometheus-universal-exporter"]`) {
		t.Error("the HEALTHCHECK runs /bin/prometheus-universal-exporter, which is no longer the entrypoint")
	}
}

// tools/request-type-tags.sh turns REQUEST_TYPES, SQL_DRIVERS and
// OPT_IN_REQUEST_TYPES into build tags for the Dockerfile and the Makefile.
func TestRequestTypeTagsScript(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	run := func(list string) (string, string, error) {
		cmd := exec.Command("sh", "tools/request-type-tags.sh", list)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return strings.TrimSpace(stdout.String()), stderr.String(), err
	}
	for list, want := range map[string]string{
		"":               "",
		"http":           "select_request_types,request_type_http",
		"http,http":      "select_request_types,request_type_http",
		" http , ":       "select_request_types,request_type_http",
		"http,http ":     "select_request_types,request_type_http",
		"localfile":      "select_request_types,request_type_localfile",
		"localfile,http": "select_request_types,request_type_localfile,request_type_http",
		"graphite":       "select_request_types,request_type_graphite",
		"grpc":           "select_request_types,request_type_grpc",
		"http,grpc":      "select_request_types,request_type_http,request_type_grpc",
	} {
		got, stderr, err := run(list)
		if err != nil || got != want {
			t.Errorf("%q: got %q err=%v %s, want %q", list, got, err, stderr, want)
		}
	}
	for _, list := range []string{"htp", "http,grpcc", "none", "test"} {
		if got, stderr, err := run(list); err == nil || !strings.Contains(stderr, "no request type") {
			t.Errorf("%q: got %q err=%v stderr=%q, want it refused", list, got, err, stderr)
		}
	}
	// A second list adds the sql type's opt-in drivers: to every type, or
	// to a build whose types include sql, snowflake with gosnowflake's
	// minicore_disabled, once. A default driver, one that does not exist and
	// drivers for a build without sql are refused.
	withDrivers := func(types, drivers string) (string, string, error) {
		cmd := exec.Command("sh", "tools/request-type-tags.sh", types, drivers)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return strings.TrimSpace(stdout.String()), stderr.String(), err
	}
	for lists, want := range map[[2]string]string{
		{"", ""}:                        "",
		{"", "oracle"}:                  "sql_driver_oracle",
		{"", "oracle,snowflake,oracle"}: "sql_driver_oracle,sql_driver_snowflake,minicore_disabled",
		{"", "snowflake,snowflake"}:     "sql_driver_snowflake,minicore_disabled",
		{"sql", "snowflake"}:            "select_request_types,request_type_sql,sql_driver_snowflake,minicore_disabled",
		{"sql", "vertica"}:              "select_request_types,request_type_sql,sql_driver_vertica",
		{"http,sql", "clickhouse"}:      "select_request_types,request_type_http,request_type_sql,sql_driver_clickhouse",
		{"http", ""}:                    "select_request_types,request_type_http",
	} {
		got, stderr, err := withDrivers(lists[0], lists[1])
		if err != nil || got != want {
			t.Errorf("%q: got %q err=%v %s, want %q", lists, got, err, stderr, want)
		}
	}
	for lists, want := range map[[2]string]string{
		{"", "mysql"}:      `the sql driver "mysql" is built in with the sql request type and needs no SQL_DRIVERS entry`,
		{"", "db2"}:        `no sql driver "db2"`,
		{"http", "oracle"}: `SQL drivers "oracle" need the sql request type, which the request types "http" leave out`,
	} {
		if got, stderr, err := withDrivers(lists[0], lists[1]); err == nil || !strings.Contains(stderr, want) {
			t.Errorf("%q: got %q err=%v stderr=%q, want %q", lists, got, err, stderr, want)
		}
	}
	// A third list adds the opt-in request types, which no build carries
	// unless asked: to the default build's types, or to those REQUEST_TYPES
	// lists, which may name one too. A type of every build, and one that
	// does not exist, are refused. The
	// script runs in a tree of its own with two, zzopt and zzother, beside
	// http and sql of every build and the snowflake and oracle drivers.
	fixture := t.TempDir()
	for name, content := range map[string]string{
		"tools/request-type-tags.sh":                read(t, "tools/request-type-tags.sh"),
		"internal/requesttypes/http.go":             "//go:build !select_request_types || request_type_http\n",
		"internal/requesttypes/sql.go":              "//go:build !select_request_types || request_type_sql\n",
		"internal/requesttypes/zzopt.go":            "//go:build request_type_zzopt\n",
		"internal/requesttypes/zzother.go":          "//go:build request_type_zzother\n",
		"internal/fetch/sql/sqldriver_oracle.go":    "//go:build sql_driver_oracle\n",
		"internal/fetch/sql/sqldriver_snowflake.go": "//go:build sql_driver_snowflake\n",
		"internal/fetch/sql/sqldriver_mysql.go":     "package sql\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(fixture, name)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fixture, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	withOptIn := func(types, drivers, optIn string) (string, string, error) {
		cmd := exec.Command("sh", "tools/request-type-tags.sh", types, drivers, optIn)
		cmd.Dir = fixture
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return strings.TrimSpace(stdout.String()), stderr.String(), err
	}
	for lists, want := range map[[3]string]string{
		{"", "", ""}:                     "",
		{"", "", "zzopt"}:                "request_type_zzopt",
		{"", "", "zzopt,zzopt"}:          "request_type_zzopt",
		{"http", "", "zzopt"}:            "select_request_types,request_type_http,request_type_zzopt",
		{"zzopt", "", ""}:                "select_request_types,request_type_zzopt",
		{"zzopt", "", "zzopt"}:           "select_request_types,request_type_zzopt",
		{"", "snowflake", "zzopt"}:       "sql_driver_snowflake,minicore_disabled,request_type_zzopt",
		{"sql,zzopt", "oracle", "zzopt"}: "select_request_types,request_type_sql,request_type_zzopt,sql_driver_oracle",
		{"", "", "zzopt,zzother"}:        "request_type_zzopt,request_type_zzother",
		{"http", "", "zzother,zzopt"}:    "select_request_types,request_type_http,request_type_zzother,request_type_zzopt",
	} {
		got, stderr, err := withOptIn(lists[0], lists[1], lists[2])
		if err != nil || got != want {
			t.Errorf("%q: got %q err=%v %s, want %q", lists, got, err, stderr, want)
		}
	}
	for optIn, want := range map[string]string{
		"http":  `the request type "http" is in every build and needs no OPT_IN_REQUEST_TYPES entry`,
		"zz":    `no opt-in request type "zz"`,
		"none":  `no opt-in request type "none"`,
		"zzopx": `no opt-in request type "zzopx"`,
	} {
		if got, stderr, err := withOptIn("", "", optIn); err == nil || !strings.Contains(stderr, want) {
			t.Errorf("%q: got %q err=%v stderr=%q, want %q", optIn, got, err, stderr, want)
		}
	}
	// In the tree, every type is of every build, so none is an opt-in one.
	for _, typ := range []string{"s3file", "redis", "tcp", "ldap", "sshexec", "icmp", "snmp"} {
		cmd := exec.Command("sh", "tools/request-type-tags.sh", "", "", typ)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err == nil || !strings.Contains(stderr.String(), `the request type "`+typ+`" is in every build`) {
			t.Errorf("OPT_IN_REQUEST_TYPES=%s: err=%v stderr=%q, want it refused as a type of every build", typ, err, stderr.String())
		}
	}
}

func TestDockerfileBuildsTheSelectedRequestTypes(t *testing.T) {
	raw, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Skipf("no Dockerfile to check: %v", err)
	}
	for _, want := range []string{"ARG REQUEST_TYPES\n", "ARG SQL_DRIVERS\n", "ARG OPT_IN_REQUEST_TYPES\n", `sh tools/request-type-tags.sh "${REQUEST_TYPES}" "${SQL_DRIVERS}" "${OPT_IN_REQUEST_TYPES}"`, `-tags "${tags}"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the Dockerfile is missing %q", want)
		}
	}
}

// The chart README says which Python the image's interpreter is, by its base
// image, so readers know what their scripts run on. The Dockerfile's
// PYTHON_VERSION is updated by a workflow, in a pull request that touches
// nothing else: this fails that pull request until the README says the same.
func TestChartReadmeNamesTheImagesPython(t *testing.T) {
	dockerfile, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Skipf("no Dockerfile to check: %v", err)
	}
	match := regexp.MustCompile(`(?m)^ARG PYTHON_VERSION=(3\.[0-9]+)$`).FindSubmatch(dockerfile)
	if match == nil {
		t.Fatal("the Dockerfile no longer pins PYTHON_VERSION as 3.MINOR")
	}
	if !bytes.Contains(dockerfile, []byte("\nFROM python:${PYTHON_VERSION}-slim AS python\n")) {
		t.Fatal("the image is no longer built on python:${PYTHON_VERSION}-slim, which the chart README names")
	}
	readme := readChartFile(t, "README.md")
	named := regexp.MustCompile("`python:([0-9][0-9.]*)-slim`").FindAllStringSubmatch(readme, -1)
	if len(named) == 0 {
		t.Fatal("the chart README no longer names the image's Python base; this test must not pass by finding nothing")
	}
	for _, name := range named {
		if name[1] != string(match[1]) {
			t.Errorf("the chart README names python:%s-slim, but the Dockerfile pins PYTHON_VERSION=%s", name[1], match[1])
		}
	}
}

// Every RUN after an ARG depends on the argument's value, so a build argument
// declared before the module download makes go mod download miss the layer
// cache whenever its value changes: REVISION changes with every commit. The
// build stage declares its arguments after the module download.
func TestDockerfileBuildArgumentsFollowTheModuleDownload(t *testing.T) {
	raw, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Skipf("no Dockerfile to check: %v", err)
	}
	inBuild, downloaded := false, false
	declared := map[string]bool{}
	for i, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		switch strings.ToUpper(fields[0]) {
		case "FROM":
			if inBuild {
				inBuild = false
				continue
			}
			inBuild = strings.EqualFold(fields[len(fields)-1], "build")
		case "ARG":
			if !inBuild || len(fields) < 2 {
				continue
			}
			name, _, _ := strings.Cut(fields[1], "=")
			declared[name] = true
			if !downloaded {
				t.Errorf("Dockerfile:%d: the build stage declares ARG %s before go mod download, which then depends on it", i+1, name)
			}
		case "RUN":
			if inBuild && strings.Contains(line, "go mod download") {
				downloaded = true
			}
		}
	}
	if !downloaded {
		t.Fatal("the Dockerfile's build stage no longer runs go mod download")
	}
	for _, name := range []string{"VERSION", "REVISION", "TARGETOS", "TARGETARCH"} {
		if !declared[name] {
			t.Errorf("the build stage no longer declares ARG %s", name)
		}
	}
}

// dockerignoreRule is a line of .dockerignore: a pattern, and whether it
// lets back in what it matches.
type dockerignoreRule struct {
	pattern string
	include bool
}

// inBuildContext says whether .dockerignore's rules keep file, a path from
// the repository's root, in the image's build context: the last rule that
// matches the file or a directory above it decides, as Docker reads the
// file. Only the forms .dockerignore writes are read: a path or a pattern of
// one path's segments, and **/ before one, which matches at any depth.
func inBuildContext(t *testing.T, rules []dockerignoreRule, file string) bool {
	t.Helper()
	segments := strings.Split(file, "/")
	matches := func(pattern string) bool {
		anyDepth := strings.HasPrefix(pattern, "**/")
		pattern = strings.TrimPrefix(pattern, "**/")
		if strings.Contains(pattern, "**") {
			t.Fatalf(".dockerignore: %q has a ** this test does not read; add the form here", pattern)
		}
		for end := 1; end <= len(segments); end++ {
			for start := 0; start < end; start++ {
				if start > 0 && !anyDepth {
					break
				}
				if ok, err := filepath.Match(pattern, strings.Join(segments[start:end], "/")); err != nil {
					t.Fatalf(".dockerignore: %q: %v", pattern, err)
				} else if ok {
					return true
				}
			}
		}
		return false
	}
	in := true
	for _, rule := range rules {
		if matches(rule.pattern) {
			in = rule.include
		}
	}
	return in
}

// The image's build context is the files its binaries are built from and no
// more: .dockerignore leaves everything out and lets those back in, so a
// change to the docs, the tests, the chart or the workflows leaves the
// context, and with it every layer of the image's build, as it was. Every
// file the two binaries are built from, whatever request types and sql
// drivers a build selects, is in it, with the embedded pages and the build
// tags' script; nothing else of the repository is, but third_party's module.
func TestTheImagesBuildContextIsTheSourcesItBuilds(t *testing.T) {
	raw, err := os.ReadFile(".dockerignore")
	if err != nil {
		t.Fatal(err)
	}
	var rules []dockerignoreRule
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		include := strings.HasPrefix(line, "!")
		rules = append(rules, dockerignoreRule{pattern: filepath.ToSlash(filepath.Clean(strings.TrimPrefix(line, "!"))), include: include})
	}
	listing, err := exec.Command("git", "ls-files", "-z").Output()
	if err != nil {
		t.Skipf("git ls-files: %v", err)
	}
	tracked := strings.Split(strings.TrimRight(string(listing), "\x00"), "\x00")

	// Every request type and sql driver, and the discovery rules, so the
	// packages only some builds have are listed too.
	tags := []string{"select_request_types", "discovery_rules"}
	types, _ := filepath.Glob("internal/requesttypes/*.go")
	for _, file := range types {
		if name := strings.TrimSuffix(filepath.Base(file), ".go"); name != "doc" {
			tags = append(tags, "request_type_"+name)
		}
	}
	drivers, _ := filepath.Glob("internal/fetch/sql/sqldriver_*.go")
	for _, file := range drivers {
		if name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(file), "sqldriver_"), ".go"); !strings.HasSuffix(name, "_test") {
			tags = append(tags, "sql_driver_"+name)
		}
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	needed := map[string]bool{"go.mod": true, "go.sum": true, "tools/request-type-tags.sh": true}
	for _, build := range [][]string{nil, {"-tags", strings.Join(tags, ",")}} {
		args := slices.Concat([]string{"list", "-deps", "-json"}, build, []string{".", "./cmd/pue-allocator"})
		cmd := exec.Command("go", args...) // #nosec G204 -- the test's own command
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		listed, err := cmd.Output()
		if err != nil {
			t.Fatalf("go %s: %v: %s", strings.Join(args, " "), err, stderr.String())
		}
		decoder := json.NewDecoder(bytes.NewReader(listed))
		for {
			var p listedPackage
			if err := decoder.Decode(&p); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Fatal(err)
			}
			dir, err := filepath.Rel(root, p.Dir)
			if p.Module == nil || err != nil || !filepath.IsLocal(dir) {
				continue
			}
			for _, name := range slices.Concat(p.GoFiles, p.CgoFiles, p.IgnoredGoFiles, p.EmbedFiles) {
				if !strings.HasSuffix(name, "_test.go") {
					needed[filepath.ToSlash(filepath.Join(dir, name))] = true
				}
			}
			if !p.Module.Main {
				needed[filepath.ToSlash(filepath.Join(dir, "go.mod"))] = true
			}
		}
	}
	if len(needed) < 300 {
		t.Fatalf("%d files found that the image is built from; the listing has stopped working", len(needed))
	}
	in := 0
	for _, file := range tracked {
		kept := inBuildContext(t, rules, file)
		switch {
		case needed[file] && !kept:
			t.Errorf("%s, which the image's binaries are built from, is left out of the build context", file)
		case kept && !needed[file] && !strings.HasPrefix(file, "third_party/"):
			t.Errorf("%s is in the image's build context, which the binaries are not built from, so a change to it would rebuild the image", file)
		}
		if kept {
			in++
		}
	}
	if in*2 > len(tracked) {
		t.Errorf("%d of the repository's %d files are in the build context", in, len(tracked))
	}
}

// Go's build cache is kept from one image build to the next, in a cache
// mount, so a commit recompiles the packages it changed and relinks; and the
// runtime stage installs Debian's updates in a layer of the python image's
// alone, before the libraries' versions are declared, so the update
// workflow's bump of a library reinstalls the libraries alone.
func TestTheImageBuildKeepsItsCaches(t *testing.T) {
	raw, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Skipf("no Dockerfile to check: %v", err)
	}
	// The instructions, each with its continuation lines.
	var instructions []string
	for line := range strings.SplitSeq(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if n := len(instructions); n > 0 && strings.HasSuffix(instructions[n-1], "\\") {
			instructions[n-1] = strings.TrimSuffix(instructions[n-1], "\\") + " " + trimmed
			continue
		}
		instructions = append(instructions, trimmed)
	}
	built, upgraded := false, -1
	for i, instruction := range instructions {
		switch {
		case strings.HasPrefix(instruction, "RUN ") && strings.Contains(instruction, "go build"):
			built = true
			if !strings.HasPrefix(instruction, "RUN --mount=type=cache,target=/root/.cache/go-build ") {
				t.Errorf("the go build does not keep Go's build cache in a cache mount: %.80s", instruction)
			}
		case strings.HasPrefix(instruction, "RUN ") && strings.Contains(instruction, "apt-get upgrade"):
			upgraded = i
			if strings.Contains(instruction, "pip install") || strings.Contains(instruction, "_VERSION") {
				t.Error("the RUN that installs Debian's updates also installs the Python libraries, so a library's update runs it again")
			}
		case strings.HasPrefix(instruction, "ARG ") && strings.HasSuffix(instruction, "_VERSION") && !strings.Contains(instruction, "="):
			if upgraded < 0 || i < upgraded {
				t.Errorf("%s is declared before the RUN that installs Debian's updates, which then depends on it", instruction)
			}
		}
	}
	if !built || upgraded < 0 {
		t.Fatalf("the Dockerfile no longer runs go build (%t) or apt-get upgrade (%t)", built, upgraded >= 0)
	}
}
