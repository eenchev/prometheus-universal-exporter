package repository

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A workflow that installs an older Go than go.mod requires fails on the first
// `go` command with "go.mod requires go >= X", and nothing in the repository
// points at the cause: the go directive is raised by a dependency bump, in a
// pull request that never touches a workflow. This test ties the two together,
// so the mismatch is caught by `go test ./...` rather than by a red build after
// a dependency update lands.
//
// The jobs set up the Go the image is built with, the Dockerfile's
// GO_VERSION (.github/actions/image-go), which
// TestDockerfileGoVersionSatisfiesTheModule checks; the Dockerfile update
// resolves the newest versions under `stable`. An explicit version is still
// allowed, provided it satisfies go.mod.

var (
	goDirective   = regexp.MustCompile(`(?m)^go[ \t]+([0-9]+(?:\.[0-9]+){0,2})[ \t]*$`)
	workflowGoVer = regexp.MustCompile(`(?m)^[ \t]*go-version:[ \t]*['"]?([^'"\s]+)['"]?[ \t]*$`)
)

// parseGoVersion reads a dotted Go version. The trailing `.x` setup-go accepts
// is dropped rather than rejected: `1.25.x` constrains the same minor as 1.25.
func parseGoVersion(raw string) ([]int, bool) {
	raw = strings.TrimSuffix(raw, ".x")
	if raw == "" {
		return nil, false
	}
	var parsed []int
	for _, part := range strings.Split(raw, ".") {
		number, err := strconv.Atoi(part)
		if err != nil {
			return nil, false
		}
		parsed = append(parsed, number)
	}
	return parsed, true
}

// atLeast reports whether have satisfies want, padding the shorter with zeros
// so 1.25 counts as satisfying 1.25.0.
func atLeast(have, want []int) bool {
	for i := 0; i < len(have) || i < len(want); i++ {
		x, y := 0, 0
		if i < len(have) {
			x = have[i]
		}
		if i < len(want) {
			y = want[i]
		}
		if x != y {
			return x > y
		}
	}
	return true
}

func moduleGoVersion(t *testing.T) ([]int, string) {
	t.Helper()
	raw, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	match := goDirective.FindSubmatch(raw)
	if match == nil {
		t.Fatal("go.mod has no go directive")
	}
	required, ok := parseGoVersion(string(match[1]))
	if !ok {
		t.Fatalf("go.mod declares an unparseable go directive %q", match[1])
	}
	return required, string(match[1])
}

func TestWorkflowsInstallAGoThatSatisfiesTheModule(t *testing.T) {
	required, declared := moduleGoVersion(t)
	found := 0
	for _, path := range workflowAndActionPaths(t) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range workflowGoVer.FindAllStringSubmatch(string(raw), -1) {
			found++
			requested := match[1]
			// setup-go resolves this to the newest stable release, which
			// always satisfies the module.
			if requested == "stable" {
				continue
			}
			// The image's Go, the Dockerfile's GO_VERSION, which
			// TestDockerfileGoVersionSatisfiesTheModule checks, and
			// TestJobsSetUpTheImagesGo checks the wiring.
			if requested == "${{" && path == imageGoAction {
				continue
			}
			version, ok := parseGoVersion(requested)
			if !ok {
				t.Errorf("%s: go-version %q is neither `stable` nor a version number", filepath.Base(path), requested)
				continue
			}
			if !atLeast(version, required) {
				t.Errorf("%s: go-version %q is older than the go %s that go.mod requires; the build fails before it starts",
					filepath.Base(path), requested, declared)
			}
		}
	}
	if found == 0 {
		t.Fatal("no workflow requests a Go version; this test must not silently pass if the key is renamed")
	}
}

// The comparison is the part worth testing directly: the repository check above
// only exercises whichever versions happen to be committed today.
func TestGoVersionComparison(t *testing.T) {
	tests := []struct {
		have, want string
		satisfied  bool
	}{
		{"1.25", "1.25.0", true},
		{"1.25.x", "1.25.0", true},
		{"1.27", "1.25.0", true},
		{"1.25.3", "1.25.0", true},
		{"1.23", "1.25.0", false},
		{"1.23.x", "1.25.0", false},
		{"1.24.9", "1.25.0", false},
		{"2.0", "1.25.0", true},
		{"1.25.0", "1.25", true},
	}
	for _, test := range tests {
		t.Run(test.have+"_vs_"+test.want, func(t *testing.T) {
			have, ok := parseGoVersion(test.have)
			if !ok {
				t.Fatalf("cannot parse %q", test.have)
			}
			want, ok := parseGoVersion(test.want)
			if !ok {
				t.Fatalf("cannot parse %q", test.want)
			}
			if got := atLeast(have, want); got != test.satisfied {
				t.Fatalf("atLeast(%s, %s)=%v, want %v", test.have, test.want, got, test.satisfied)
			}
		})
	}
	for _, bad := range []string{"stable", "oldstable", "", "1.x.3", "tip"} {
		if _, ok := parseGoVersion(bad); ok {
			t.Errorf("%q should not parse as a version number", bad)
		}
	}
}

// The Dockerfile builds the released image, so it must satisfy the module too.
// It pins a two-component version deliberately: that tag already picks up patch
// rebuilds, and tools/depupdate keeps it moving within the major.
func TestDockerfileGoVersionSatisfiesTheModule(t *testing.T) {
	raw, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Skipf("no Dockerfile to check: %v", err)
	}
	match := regexp.MustCompile(`(?m)^ARG[ \t]+GO_VERSION=([^\s#]+)`).FindSubmatch(raw)
	if match == nil {
		t.Fatal("the Dockerfile no longer pins GO_VERSION")
	}
	pinned, ok := parseGoVersion(string(match[1]))
	if !ok {
		t.Fatalf("GO_VERSION=%q is not a version number", match[1])
	}
	required, declared := moduleGoVersion(t)
	if !atLeast(pinned, required) {
		t.Fatalf("the image builds with Go %s but go.mod requires go %s", match[1], declared)
	}
}

// imageGoAction sets up the Go the image is built with, and
// goResolvingWorkflow is the one workflow that sets up another: the
// Dockerfile update, which resolves the newest versions under `stable`
// before it sets up the image's new Go to run the suite.
const (
	imageGoAction       = ".github/actions/image-go/action.yml"
	goResolvingWorkflow = ".github/workflows/update-docker-deps.yml"
)

// The jobs build, test, lint and check for vulnerabilities with the Go the
// image is built with, read from the Dockerfile, at its newest patch
// release: under a floating `stable` a new Go broke main between two
// commits that changed nothing, and what CI tested was not what shipped.
// go-version-file would install go.mod's go directive, the minimum the code
// needs, not a release anyone should ship: 1.25.0 lacks every
// standard-library security fix since. So every setup-go is
// .github/actions/image-go's, but the Dockerfile update's resolving one.
func TestJobsSetUpTheImagesGo(t *testing.T) {
	raw, err := os.ReadFile(imageGoAction)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"sed -n 's/^ARG GO_VERSION=//p' Dockerfile",
		"go-version: ${{ steps.go.outputs.version }}",
		"check-latest: true",
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s no longer contains %q", imageGoAction, want)
		}
	}
	for _, path := range workflowAndActionPaths(t) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "go-version-file:") {
			t.Errorf("%s installs Go from go-version-file, which pins go.mod's minimum rather than a current release", filepath.Base(path))
		}
		if path == imageGoAction || path == goResolvingWorkflow {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "- uses: actions/setup-go@") || strings.HasPrefix(trimmed, "uses: actions/setup-go@") {
				t.Errorf("%s sets up Go itself rather than the image's (uses: ./.github/actions/image-go)", path)
				break
			}
		}
	}
	for _, path := range []string{".github/workflows/release.yml", ".github/workflows/govulncheck.yml", goResolvingWorkflow} {
		found := false
		for _, steps := range workflowSteps(t, path) {
			for _, step := range steps {
				if uses, _ := step["uses"].(string); strings.HasPrefix(uses, "actions/setup-go@") {
					with, _ := step["with"].(map[string]any)
					found = found || with["go-version"] == "${{ steps.go.outputs.version }}"
				}
			}
		}
		if !found {
			t.Errorf("%s does not set up the image's Go", path)
		}
	}
}

// The Python worker's sandbox depends on what the standard library imports,
// which changes between releases: from 3.12 zoneinfo needs threading. Every
// workflow that runs the test suite — CI, the exporter release, and the
// Dockerfile update that tests the new pins before proposing them — tests the
// Python the image ships, read from the Dockerfile, with its pinned libraries,
// so a test that passes there passes in the image. One running `make ci`
// installs gopls first, since `make ci` runs gopls check and fails without it.
func TestWorkflowsRunTheSuiteWithTheImagesPythonAndTheirTools(t *testing.T) {
	runsSuite := regexp.MustCompile(`(?m)^\s*(go test |make ci\b)`)
	checked := map[string]bool{}
	for _, path := range workflowPaths(t) {
		name := filepath.Base(path)
		for job, steps := range workflowSteps(t, path) {
			for index, step := range steps {
				run, _ := step["run"].(string)
				if !runsSuite.MatchString(run) {
					continue
				}
				checked[name] = true
				before := steps[:index]
				for what, found := range map[string]bool{
					"reads PYTHON_VERSION from the Dockerfile in a step with id python": hasStep(before, func(s map[string]any) bool {
						r, _ := s["run"].(string)
						return s["id"] == "python" && strings.Contains(r, "sed -n 's/^ARG PYTHON_VERSION=//p' Dockerfile")
					}),
					"sets that Python up": hasStep(before, func(s map[string]any) bool {
						uses, _ := s["uses"].(string)
						with, _ := s["with"].(map[string]any)
						return strings.HasPrefix(uses, "actions/setup-python@") && with["python-version"] == "${{ steps.python.outputs.version }}"
					}),
					// A setup-python Python has no PyYAML, which
					// check-manifests.py needs, nor the libraries the Python
					// tests use.
					"installs the Dockerfile's lxml, PyYAML and python-dateutil": hasStep(before, func(s map[string]any) bool {
						r, _ := s["run"].(string)
						return strings.Contains(r, `"lxml==$(arg LXML_VERSION)"`) && strings.Contains(r, `"PyYAML==$(arg PYYAML_VERSION)"`) && strings.Contains(r, `"python-dateutil==$(arg PYTHON_DATEUTIL_VERSION)"`)
					}),
					// The strict OpenMetrics parser the suite runs its
					// answers through is no part of the image, and without
					// it those tests are skipped unless the job says it is
					// required.
					"installs the modules only the tests use (pip install -r " + pythonTestRequirements + ")": hasStep(before, func(s map[string]any) bool {
						r, _ := s["run"].(string)
						return strings.Contains(r, "pip install") && strings.Contains(r, "-r "+pythonTestRequirements)
					}),
				} {
					if !found {
						t.Errorf("%s job %q runs the suite (%s) but no step before it %s", name, job, strings.TrimSpace(run), what)
					}
				}
				if workflowJobEnv(t, path, job)[strictParserEnv] == "" {
					t.Errorf("%s job %q runs the suite (%s) without %s in its env, so the tests of the strict reference parser are skipped, not failed, when the module is missing", name, job, strings.TrimSpace(run), strictParserEnv)
				}
				if strings.Contains(run, "make ci") && !hasStep(before, func(s map[string]any) bool {
					r, _ := s["run"].(string)
					return strings.Contains(r, "gopls-install") && strings.Contains(r, "lint-install")
				}) {
					t.Errorf("%s job %q runs make ci, which runs golangci-lint and gopls check, without installing both first (make lint-install gopls-install)", name, job)
				}
			}
		}
	}
	for _, name := range []string{"ci.yml", "release.yml", "update-docker-deps.yml"} {
		if !checked[name] {
			t.Errorf("%s no longer runs the test suite", name)
		}
	}
	dockerfile, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^ARG PYTHON_VERSION=3\.[0-9]+$`).Match(dockerfile) {
		t.Error("the Dockerfile no longer pins PYTHON_VERSION as 3.MINOR, which the workflows read")
	}
}

// workflowSteps returns each job's steps of the workflow at path, in order.
func workflowSteps(t *testing.T, path string) map[string][]map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Jobs map[string]struct {
			Steps []map[string]any `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	steps := map[string][]map[string]any{}
	for name, job := range document.Jobs {
		steps[name] = inlineLocalActions(t, job.Steps)
	}
	return steps
}

// inlineLocalActions puts the steps of each action of this repository a
// step uses (uses: ./.github/actions/...) in its place, so that what a job
// runs is read the same whether a step of its own or an action's runs it.
// Each takes the calling step's if, which runs or skips the action whole.
func inlineLocalActions(t *testing.T, steps []map[string]any) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, step := range steps {
		uses, _ := step["uses"].(string)
		if !strings.HasPrefix(uses, "./") {
			out = append(out, step)
			continue
		}
		raw, err := os.ReadFile(filepath.Join(uses, "action.yml"))
		if err != nil {
			t.Fatal(err)
		}
		var action struct {
			Runs struct {
				Using string           `yaml:"using"`
				Steps []map[string]any `yaml:"steps"`
			} `yaml:"runs"`
		}
		if err := yaml.Unmarshal(raw, &action); err != nil {
			t.Fatal(err)
		}
		if action.Runs.Using != "composite" || len(action.Runs.Steps) == 0 {
			t.Fatalf("%s is no composite action with steps", uses)
		}
		for _, inner := range action.Runs.Steps {
			if condition, ok := step["if"]; ok {
				if _, own := inner["if"]; !own {
					inner["if"] = condition
				}
			}
		}
		// An action may use another of this repository's, as go-job
		// uses image-go.
		out = append(out, inlineLocalActions(t, action.Runs.Steps)...)
	}
	return out
}

// pythonTestRequirements pins the Python modules the tests use and the image
// does not ship, and strictParserEnv is the variable that makes the tests of
// the strict reference parser fail where the module is missing
// (internal/exporter/openmetricsstrict_test.go).
const (
	pythonTestRequirements = "test/python/requirements.txt"
	strictParserEnv        = "STRICT_OPENMETRICS_PARSER"
)

// workflowJobEnv returns the environment a job's steps run with: the
// workflow's env with the job's over it.
func workflowJobEnv(t *testing.T, path, job string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Env  map[string]string `yaml:"env"`
		Jobs map[string]struct {
			Env map[string]string `yaml:"env"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	maps.Copy(env, document.Env)
	maps.Copy(env, document.Jobs[job].Env)
	return env
}

// The modules the tests alone use are pinned to one version each, so a run
// today and a run next month check the answers with the same parser;
// Dependabot proposes the new versions, and CI runs the suite when the file
// changes. The variable the workflows set is the one the test reads.
func TestThePythonModulesOfTheTestsArePinnedAndKeptCurrent(t *testing.T) {
	raw, err := os.ReadFile(pythonTestRequirements)
	if err != nil {
		t.Fatal(err)
	}
	pinned := regexp.MustCompile(`^[A-Za-z0-9._-]+==[0-9][0-9A-Za-z.]*$`)
	modules := 0
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		modules++
		if !pinned.MatchString(line) {
			t.Errorf("%s: %q is not a module pinned to one version, name==version", pythonTestRequirements, line)
		}
	}
	if !regexp.MustCompile(`(?m)^prometheus-client==`).Match(raw) || modules == 0 {
		t.Errorf("%s no longer pins prometheus-client, whose strict OpenMetrics parser the suite runs", pythonTestRequirements)
	}

	dependabot, err := os.ReadFile(".github/dependabot.yml")
	if err != nil {
		t.Fatal(err)
	}
	var updates struct {
		Updates []struct {
			Ecosystem string `yaml:"package-ecosystem"`
			Directory string `yaml:"directory"`
		} `yaml:"updates"`
	}
	if err := yaml.Unmarshal(dependabot, &updates); err != nil {
		t.Fatal(err)
	}
	directory := "/" + filepath.ToSlash(filepath.Dir(pythonTestRequirements))
	if !slices.ContainsFunc(updates.Updates, func(u struct {
		Ecosystem string `yaml:"package-ecosystem"`
		Directory string `yaml:"directory"`
	}) bool {
		return u.Ecosystem == "pip" && u.Directory == directory
	}) {
		t.Errorf(".github/dependabot.yml has no pip update for %s, so the pinned modules are never proposed newer", directory)
	}

	if !slices.Contains(ciFilters(t)["go"], filepath.ToSlash(filepath.Dir(pythonTestRequirements))+"/**") {
		t.Errorf("CI's go filter does not name %s/**, so a new version of a module is merged without the suite having run with it", filepath.Dir(pythonTestRequirements))
	}

	test, err := os.ReadFile("internal/exporter/openmetricsstrict_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(test), `const strictParserEnv = "`+strictParserEnv+`"`) || !strings.Contains(string(test), pythonTestRequirements) {
		t.Errorf("internal/exporter/openmetricsstrict_test.go no longer reads %s or no longer names %s, which the workflows set and install", strictParserEnv, pythonTestRequirements)
	}
}

func hasStep(steps []map[string]any, match func(map[string]any) bool) bool {
	return slices.ContainsFunc(steps, match)
}

// The linter version is pinned twice: in the Makefile for `make lint` and in
// the CI workflow for the action. They have to agree, or a clean local run
// stops meaning a clean CI run — which is the whole promise `make lint` makes.
func TestTheLinterVersionIsPinnedConsistently(t *testing.T) {
	makefile, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^GOLANGCI_LINT_VERSION[ \t]*:?=[ \t]*(\S+)`).FindSubmatch(makefile)
	if match == nil {
		t.Fatal("the Makefile no longer pins GOLANGCI_LINT_VERSION")
	}
	pinned := string(match[1])

	workflow, err := os.ReadFile(".github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	// The version input of each golangci-lint action, whose steps are the
	// only places CI names a linter version: the lint job's and the one of
	// each request type's job.
	steps := regexp.MustCompile(`golangci/golangci-lint-action@[^\s]+`).FindAll(workflow, -1)
	actions := regexp.MustCompile(`golangci/golangci-lint-action@[^\s]+(?:[ \t]+#.*)?\s+with:\s+version:[ \t]*(\S+)`).FindAllSubmatch(workflow, -1)
	if len(actions) == 0 {
		t.Fatal("ci.yml no longer pins a golangci-lint version")
	}
	if len(actions) != len(steps) {
		t.Errorf("ci.yml uses the golangci-lint action %d times and names its version first in %d of them", len(steps), len(actions))
	}
	for _, action := range actions {
		if got := string(action[1]); got != pinned {
			t.Errorf("ci.yml lints with %s but the Makefile installs %s; a clean `make lint` would not mean a clean CI run", got, pinned)
		}
	}
}

// Pinning the version is only half of it: `make lint` has to refuse a
// different installed release, since another release enables different checks
// and passes locally what CI fails. And the pre-commit hook has to run it, so
// such a commit is refused before it is made.
func TestLocalLintRunsOnlyWithThePinnedVersion(t *testing.T) {
	makefile, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	text := string(makefile)
	for _, want := range []string{
		"\nlint: lint-version\n",
		"golangci-lint version --short",
		"want='$(GOLANGCI_LINT_VERSION)'",
		"\nprecommit: fmt-check lint gopls-check vet\n",
		"\ngopls-check: gopls-version\n",
		"go install golang.org/x/tools/gopls@$(GOPLS_VERSION)",
		"git config core.hooksPath .githooks",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the Makefile no longer contains %q", want)
		}
	}

	info, err := os.Stat(".githooks/pre-commit")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Error(".githooks/pre-commit is not executable, so git would skip it")
	}
	hook, err := os.ReadFile(".githooks/pre-commit")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(hook), "#!/bin/sh\n") || !strings.Contains(string(hook), "make --no-print-directory precommit") {
		t.Errorf(".githooks/pre-commit no longer runs make precommit:\n%s", hook)
	}
}

// What an editor shows comes from gopls, and some of its analyzers exist
// nowhere else, so CI runs gopls check at the Makefile's pinned version,
// which it installs first: three times at most, since a download the
// module proxy broke off failed the job for nothing the change did.
func TestCIRunsGoplsCheck(t *testing.T) {
	makefile, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^GOPLS_VERSION[ \t]*:?=[ \t]*v[0-9]+\.[0-9]+\.[0-9]+$`).Match(makefile) {
		t.Error("the Makefile no longer pins GOPLS_VERSION")
	}
	workflow, err := os.ReadFile(".github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	// The install is tried again when the module proxy breaks it off, and
	// the check is run once, after it.
	install, check := strings.Index(string(workflow), "if make gopls-install; then break; fi"), strings.Index(string(workflow), "\n          make gopls-check\n")
	if install < 0 || check < install {
		t.Error("ci.yml no longer installs gopls, trying again when the download fails, and then runs gopls check")
	}
}

// helm is pinned in the Makefile for `make helm-test`, and every workflow that
// installs it installs that version: releases word errors and render
// details differently, so a chart check that passes with one can fail with
// another, as helm 3.16 and 3.22 did on the schema's messages.
func TestTheHelmVersionIsPinnedConsistently(t *testing.T) {
	makefile, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^HELM_VERSION[ \t]*:?=[ \t]*(v[0-9]+\.[0-9]+\.[0-9]+)$`).FindSubmatch(makefile)
	if match == nil {
		t.Fatal("the Makefile no longer pins HELM_VERSION")
	}
	pinned := string(match[1])
	for _, want := range []string{
		"\nhelm-test: helm-version\n",
		// The version is stamped into the build as helm's releases do it, or
		// the installed helm would report only its release line.
		`go install -ldflags "-X helm.sh/helm/v4/internal/version.version=$(HELM_VERSION)" helm.sh/helm/v4/cmd/helm@$(HELM_VERSION)`,
	} {
		if !strings.Contains(string(makefile), want) {
			t.Errorf("the Makefile no longer contains %q", want)
		}
	}
	setup := regexp.MustCompile(`azure/setup-helm@[^\s]+(?:[ \t]+#.*)?(?:\s+with:\s+version:[ \t]*(\S+))?`)
	found := 0
	for _, path := range workflowAndActionPaths(t) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range setup.FindAllSubmatch(raw, -1) {
			found++
			if got := string(m[1]); got != pinned {
				t.Errorf("%s installs helm %q, but the Makefile pins %s", filepath.Base(path), got, pinned)
			}
		}
	}
	if found == 0 {
		t.Fatal("no workflow installs helm; this test must not pass by finding nothing")
	}
}

// govulncheck is pinned twice too: in the Makefile for `make vulncheck` and in
// its workflow. A local run should report what CI reports.
func TestTheVulnerabilityCheckerVersionIsPinnedConsistently(t *testing.T) {
	makefile, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^GOVULNCHECK_VERSION[ \t]*:?=[ \t]*(\S+)`).FindSubmatch(makefile)
	if match == nil {
		t.Fatal("the Makefile no longer pins GOVULNCHECK_VERSION")
	}
	pinned := string(match[1])

	workflow, err := os.ReadFile(".github/workflows/govulncheck.yml")
	if err != nil {
		t.Fatal(err)
	}
	installs := regexp.MustCompile(`golang\.org/x/vuln/cmd/govulncheck@(\S+)`).FindAllSubmatch(workflow, -1)
	if len(installs) == 0 {
		t.Fatal("govulncheck.yml no longer installs a pinned govulncheck")
	}
	for _, install := range installs {
		if got := string(install[1]); got != pinned {
			t.Fatalf("govulncheck.yml installs govulncheck %s but the Makefile runs %s", got, pinned)
		}
	}
}

// The vulnerability check scans what ships and what the workflows run: every
// command of the module, with all it imports. `./...` also took in the
// packages only tests use, so an advisory for the gRPC server, which the
// exporter never is and only the tests' stand-in starts, was reported
// against the exporter. The Makefile and the workflow name the same
// packages, no command is left out of them, and what is left out is the
// list below and nothing else: a package added to the module is either
// scanned or put on that list by someone who decided so.
func TestTheVulnerabilityCheckScansWhatShips(t *testing.T) {
	makefile, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^VULNCHECK_PACKAGES[ \t]*:?=[ \t]*(.+)$`).FindSubmatch(makefile)
	if match == nil {
		t.Fatal("the Makefile no longer names VULNCHECK_PACKAGES")
	}
	patterns := strings.Fields(string(match[1]))
	if !regexp.MustCompile(`(?m)^\tgo run golang\.org/x/vuln/cmd/govulncheck@\$\(GOVULNCHECK_VERSION\) \$\(VULNCHECK_PACKAGES\)$`).Match(makefile) {
		t.Error("`make vulncheck` no longer runs govulncheck over $(VULNCHECK_PACKAGES)")
	}

	workflow, err := os.ReadFile(".github/workflows/govulncheck.yml")
	if err != nil {
		t.Fatal(err)
	}
	run := regexp.MustCompile(`(?m)^\s*govulncheck ([^>\n]*?)\s*>`).FindSubmatch(workflow)
	if run == nil {
		t.Fatal("govulncheck.yml no longer runs govulncheck with its output kept")
	}
	if got := strings.Fields(string(run[1])); !slices.Equal(got, patterns) {
		t.Errorf("govulncheck.yml scans %v and `make vulncheck` scans %v; a local run should report what CI reports", got, patterns)
	}
	if slices.Contains(patterns, "./...") {
		t.Errorf("the vulnerability check scans ./..., which takes in the packages only tests use")
	}

	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command")
	}
	list := func(args ...string) []string {
		t.Helper()
		out, err := exec.Command("go", append([]string{"list"}, args...)...).Output()
		if err != nil {
			t.Fatalf("go list %v: %v", args, err)
		}
		return strings.Fields(string(out))
	}
	const module = "github.com/eenchev/prometheus-universal-exporter"
	scanned := map[string]bool{}
	for _, pkg := range list(append([]string{"-deps"}, patterns...)...) {
		scanned[pkg] = true
	}
	for _, line := range modulePackages(t, "-f", "{{.Name}} {{.ImportPath}}") {
		name, pkg, _ := strings.Cut(line, " ")
		if name == "main" && !scanned[pkg] {
			t.Errorf("%s is a command of the module and the vulnerability check does not scan it; add it to VULNCHECK_PACKAGES and to govulncheck.yml", pkg)
		}
	}
	// What only tests use, each with why it is no part of what ships.
	leftOut := map[string]string{
		module + "/internal/grpctest":           "the stand-in gRPC server of the grpc tests",
		module + "/internal/ipmitest":           "the stand-in BMC of the ipmi tests",
		module + "/internal/bacnettest":         "the stand-in BACnet device of the bacnet and allocator tests",
		module + "/internal/jolokiatest":        "the stand-in Jolokia agent of the jmx tests",
		module + "/internal/gcpmonitoringtest":  "the stand-in Cloud Monitoring API of the gcpmonitoring tests",
		module + "/internal/kafkatest":          "the stand-in Kafka cluster of the kafka tests",
		module + "/internal/kubetest":           "the stand-in Kubernetes API server of the kubernetes and kubeapi tests",
		module + "/internal/ldaptest":           "the stand-in LDAP server of the ldap tests",
		module + "/internal/mongotest":          "the stand-in MongoDB server of the mongodb tests",
		module + "/internal/redistest":          "the stand-in Redis server of the redis tests",
		module + "/internal/sqltest":            "the stand-in database of the sql tests",
		module + "/internal/sshtest":            "the stand-in SSH and SFTP server of the sshfile tests",
		module + "/internal/testutil":           "helpers of the tests",
		module + "/internal/testutil/alloctest": "the tests' measure of allocations",
		module + "/internal/testutil/tier":      "the tests' two tiers, the quick one leaving the slow tests out",
		module + "/test/repository":             "the repository's own tests, a package of tests only",
	}
	for _, pkg := range modulePackages(t) {
		_, listed := leftOut[pkg]
		switch {
		case !scanned[pkg] && !listed:
			t.Errorf("%s is neither scanned by the vulnerability check nor on the list of packages only tests use; if it ships, a scanned package must import it, and if it does not, put it on the list with the reason", pkg)
		case scanned[pkg] && listed:
			t.Errorf("%s is on the list of packages only tests use (%s), but a scanned package imports it, so it ships", pkg, leftOut[pkg])
		}
		delete(leftOut, pkg)
	}
	for pkg := range leftOut {
		t.Errorf("%s is on the list of packages only tests use and is no package of the module any more", pkg)
	}
}
