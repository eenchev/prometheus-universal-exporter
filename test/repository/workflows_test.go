package repository

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

// GitHub refuses to create a run for a workflow file it cannot parse, and a
// rejected file produces no jobs at all. No CI step can therefore catch the
// mistake in the commit that introduces it: the checker would live in the same
// file GitHub is refusing to read. This test is the local guard, so `go test
// ./...` fails before a broken workflow reaches GitHub.
//
// Decoding into a map makes gopkg.in/yaml.v3 report duplicate mapping keys,
// which a permissive parser accepts silently by keeping the last value. That is
// the failure this test exists for: an editing mistake that leaves a second
// `if:` on a step reads as valid YAML to a lenient parser and as a broken
// workflow to GitHub.

// stepKeys is the set of step fields used by this repository's workflows. An
// unknown key is usually a typo, which GitHub reports only at run time.
var stepKeys = map[string]bool{
	"name": true, "id": true, "if": true, "uses": true, "run": true,
	"with": true, "env": true, "shell": true, "working-directory": true,
	"continue-on-error": true, "timeout-minutes": true,
}

func workflowPaths(t *testing.T) []string {
	t.Helper()
	var paths []string
	for _, pattern := range []string{".github/workflows/*.yml", ".github/workflows/*.yaml"} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, matches...)
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		t.Fatal("no workflow files found; this test must not silently pass if they move")
	}
	return paths
}

// workflowAndActionPaths are workflowPaths and the actions of this
// repository's own, whose steps run as steps of the jobs that use them.
func workflowAndActionPaths(t *testing.T) []string {
	t.Helper()
	actions, err := filepath.Glob(".github/actions/*/action.yml")
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) == 0 {
		t.Fatal("no action of the repository's own found; this test must not silently pass if they move")
	}
	return append(workflowPaths(t), actions...)
}

func TestWorkflowFilesHaveNoDuplicateKeys(t *testing.T) {
	for _, path := range workflowAndActionPaths(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			// A duplicate mapping key makes the whole file invalid to GitHub.
			var document map[string]any
			if err := yaml.Unmarshal(raw, &document); err != nil {
				t.Fatalf("%s is not a workflow GitHub can parse: %v", path, err)
			}
			if len(document) == 0 {
				t.Fatalf("%s decoded to an empty document", path)
			}
		})
	}
}

func TestWorkflowStepsAreWellFormed(t *testing.T) {
	for _, path := range workflowPaths(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var document struct {
				On   any `yaml:"on"`
				Jobs map[string]struct {
					Steps []map[string]any `yaml:"steps"`
				} `yaml:"jobs"`
			}
			if err := yaml.Unmarshal(raw, &document); err != nil {
				t.Fatal(err)
			}
			if document.On == nil {
				t.Fatalf("%s has no trigger", path)
			}
			if len(document.Jobs) == 0 {
				t.Fatalf("%s defines no jobs", path)
			}
			for jobName, job := range document.Jobs {
				if len(job.Steps) == 0 {
					t.Errorf("job %q has no steps", jobName)
				}
				for index, step := range job.Steps {
					_, hasRun := step["run"]
					_, hasUses := step["uses"]
					label, _ := step["name"].(string)
					if label == "" {
						label = "step"
					}
					switch {
					case hasRun && hasUses:
						t.Errorf("%s job %q step %d (%s) sets both run and uses", path, jobName, index, label)
					case !hasRun && !hasUses:
						t.Errorf("%s job %q step %d (%s) sets neither run nor uses", path, jobName, index, label)
					}
					for key := range step {
						if !stepKeys[key] {
							t.Errorf("%s job %q step %d (%s) has unknown key %q", path, jobName, index, label, key)
						}
					}
				}
			}
		})
	}
}

// The release workflows are triggered on every tag under their namespace, not
// only well-formed ones, so that a malformed release tag fails loudly instead
// of matching no workflow and looking like it released. Narrowing either
// trigger back to the strict pattern would silently restore that hole, so the
// breadth is pinned here alongside the format each workflow accepts.

type releaseTagCase struct {
	workflow string
	prefix   string
	valid    []string
	invalid  []string
}

var releaseTagCases = []releaseTagCase{
	{
		workflow: ".github/workflows/release.yml",
		prefix:   "exporter",
		valid: []string{
			"exporter/prometheus-universal-exporter-v1.0.0",
			"exporter/prometheus-universal-exporter-v0.0.1",
			"exporter/prometheus-universal-exporter-v12.34.56",
		},
		invalid: []string{
			"exporter/prometheus-universal-exporter-1.0.0",      // missing the v
			"exporter/prometheus-universal-exporter-v1.0",       // not MAJOR.MINOR.PATCH
			"exporter/prometheus-universal-exporter-v1.0.0-rc1", // pre-release suffix
			"exporter/prometheus-universal-exporter-vX.Y.Z",
			"exporter/something-else-v1.0.0",
			"exporter",
			"exporterv1.0.0",
			"chart/prometheus-universal-exporter-1.0.0",
		},
	},
	{
		workflow: ".github/workflows/release-chart.yml",
		prefix:   "chart",
		valid: []string{
			"chart/prometheus-universal-exporter-0.2.0",
			"chart/prometheus-universal-exporter-1.2.3",
			"chart/prometheus-universal-exporter-10.0.0",
		},
		invalid: []string{
			"chart/prometheus-universal-exporter-v0.2.0", // the chart version carries no v
			"chart/prometheus-universal-exporter-0.2",
			"chart/prometheus-universal-exporter-0.2.0-rc1",
			"chart/something-else-1.2.3",
			"chart",
			"chart0.2.0",
			"exporter/prometheus-universal-exporter-v1.0.0",
		},
	},
}

func workflowDocument(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := yaml.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	return document
}

// tagPatterns returns the push tag filters of a workflow.
func tagPatterns(t *testing.T, document map[string]any) []string {
	t.Helper()
	triggers, ok := document["on"].(map[string]any)
	if !ok {
		t.Fatalf("workflow trigger is %T, want a mapping", document["on"])
	}
	push, ok := triggers["push"].(map[string]any)
	if !ok {
		t.Fatalf("workflow has no push trigger: %v", triggers)
	}
	raw, ok := push["tags"].([]any)
	if !ok {
		t.Fatalf("push trigger has no tag filters: %v", push)
	}
	patterns := make([]string, 0, len(raw))
	for _, value := range raw {
		patterns = append(patterns, value.(string))
	}
	return patterns
}

func TestReleaseWorkflowsTriggerOnEveryNamespacedTag(t *testing.T) {
	for _, test := range releaseTagCases {
		t.Run(test.prefix, func(t *testing.T) {
			patterns := tagPatterns(t, workflowDocument(t, test.workflow))
			// "prefix/**" catches namespaced tags and "prefix*" catches the
			// unnamespaced ones, because a filter's * never matches a slash.
			for _, want := range []string{test.prefix + "/**", test.prefix + "*"} {
				if !slices.Contains(patterns, want) {
					t.Fatalf("%s must trigger on %q so a malformed tag still fails; patterns=%v", test.workflow, want, patterns)
				}
			}
		})
	}
}

// validationPattern extracts the expression the workflow validates its tag
// with, so the test checks the shipped rule rather than a copy of it.
func validationPattern(t *testing.T, path string) *regexp.Regexp {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	matches := regexp.MustCompile(`grep -Eq '([^']+)'`).FindSubmatch(raw)
	if matches == nil {
		t.Fatalf("%s has no tag validation expression", path)
	}
	return regexp.MustCompile(string(matches[1]))
}

func TestReleaseWorkflowsRejectMalformedNamespacedTags(t *testing.T) {
	for _, test := range releaseTagCases {
		t.Run(test.prefix, func(t *testing.T) {
			pattern := validationPattern(t, test.workflow)
			for _, tag := range test.valid {
				if !pattern.MatchString(tag) {
					t.Errorf("%s rejects valid tag %q", test.workflow, tag)
				}
			}
			for _, tag := range test.invalid {
				if pattern.MatchString(tag) {
					t.Errorf("%s accepts malformed tag %q", test.workflow, tag)
				}
			}
		})
	}
}

// The chart release refuses a tag that disagrees with Chart.yaml, so the
// committed version has to be releasable in the first place.
func TestChartVersionIsReleasable(t *testing.T) {
	raw, err := os.ReadFile("charts/prometheus-universal-exporter/Chart.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var chart struct {
		Name       string `yaml:"name"`
		Version    string `yaml:"version"`
		AppVersion string `yaml:"appVersion"`
	}
	if err := yaml.Unmarshal(raw, &chart); err != nil {
		t.Fatal(err)
	}
	semver := regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	if !semver.MatchString(chart.Version) {
		t.Errorf("Chart.yaml version %q is not MAJOR.MINOR.PATCH", chart.Version)
	}
	if !semver.MatchString(chart.AppVersion) {
		t.Errorf("Chart.yaml appVersion %q is not MAJOR.MINOR.PATCH", chart.AppVersion)
	}
	tag := "chart/" + chart.Name + "-" + chart.Version
	if pattern := validationPattern(t, ".github/workflows/release-chart.yml"); !pattern.MatchString(tag) {
		t.Errorf("the tag %q implied by Chart.yaml would be rejected by the chart release workflow", tag)
	}
}

// The vulnerability check is for reference: a newly published advisory must
// not turn a pull request red. The step that runs govulncheck therefore reads
// its exit status instead of letting `bash -e` act on it, and nothing in the
// step exits non-zero on its own.
func TestTheVulnerabilityCheckNeverFails(t *testing.T) {
	raw, err := os.ReadFile(".github/workflows/govulncheck.yml")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Jobs map[string]struct {
			Steps []struct {
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	var check string
	for _, job := range document.Jobs {
		for _, step := range job.Steps {
			if regexp.MustCompile(`(?m)^\s*govulncheck `).MatchString(step.Run) {
				check = step.Run
			}
		}
	}
	if check == "" {
		t.Fatal("govulncheck.yml no longer has a step that runs govulncheck")
	}
	if !regexp.MustCompile(`(?m)^\s*set \+e\s*$`).MatchString(check) {
		t.Error("the govulncheck step does not turn off exit-on-error before running it, so a finding would fail the job")
	}
	if regexp.MustCompile(`\bexit\b`).MatchString(check) {
		t.Error("the govulncheck step calls exit, which could fail the job")
	}
	if !strings.Contains(check, "GITHUB_STEP_SUMMARY") {
		t.Error("the govulncheck step does not write its findings to the run summary, where they are meant to be read")
	}
}

// requestTypesInTheTree names every request type of the tree
// (requestTypeFiles), sorted.
func requestTypesInTheTree(t *testing.T) []string {
	t.Helper()
	return slices.Sorted(maps.Keys(requestTypeFiles(t)))
}

// requestTypeLoop is a loop over every request type of the tree, as the
// Makefile writes it: the types are what tools/request-type-tags.sh --list prints
// (TestTheRequestTypesOfTheTreeAreListed), read before the loop, so that a
// listing that fails ends the recipe.
const requestTypeLoop = `set -e; types="$(sh tools/request-type-tags.sh --list)"; for type in $types; do`

// The names tools/request-type-tags.sh --list prints are those of every
// internal/requesttypes/<name>.go, and "all" as its opt-in types builds what
// naming each of them does.
func TestTheRequestTypesOfTheTreeAreListed(t *testing.T) {
	output := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("sh", append([]string{"tools/request-type-tags.sh"}, args...)...).Output()
		if err != nil {
			t.Fatalf("tools/request-type-tags.sh %q: %v", args, err)
		}
		return string(out)
	}
	if listed, types := strings.Fields(output("--list")), requestTypesInTheTree(t); !slices.Equal(listed, types) {
		t.Errorf("--list prints %v, but the tree has %v", listed, types)
	}
	if all, named := output("", "", "all"), output("", "", strings.Join(optInRequestTypes(t), ",")); all != named {
		t.Errorf("all opt-in types are built with the tags %s, want %s", all, named)
	}
}

// CI vets and builds each request type on its own, in the job of the matrix
// over every type that tests each (TestCIAndMakeTestEveryRequestTypeOnItsOwn
// keeps the matrix whole), under the go filter, so no build of one type is
// left to a loop in one job, which took most of test's time; and
// `make build-request-types` runs the same commands in a loop over every
// internal/requesttypes/<name>.go.
func TestCIBuildsEveryRequestTypeOnItsOwn(t *testing.T) {
	const tags, vet, build = `tags="$(sh tools/request-type-tags.sh "$type")"`, `go vet -tags "$tags" ./...`, `go build -tags "$tags" ./...`
	ci := read(t, ".github/workflows/ci.yml")
	if strings.Contains(ci, "for type in ") {
		t.Error("ci.yml builds the request types one after another in a loop, not each in its job of the request types' matrix")
	}
	var buildJob string
	for name, steps := range workflowSteps(t, ".github/workflows/ci.yml") {
		index := stepIndex(steps, tags, vet, build)
		if index < 0 {
			continue
		}
		buildJob = name
		step := steps[index]
		if env, _ := step["env"].(map[string]any); env["type"] != "${{ matrix.type }}" {
			t.Errorf("ci.yml's job %s vets and builds with type %v in its env, not ${{ matrix.type }}", name, env["type"])
		}
		if condition := step["if"]; condition != sideCondition("go") {
			t.Errorf("ci.yml vets and builds each request type under the condition %q, not %q", condition, sideCondition("go"))
		}
		if testing := stepIndex(steps, `go test -count=1 -tags "$tags" $packages`); testing < 0 {
			t.Errorf("ci.yml vets and builds each request type in the job %s, which does not test them; the request types' matrix was meant", name)
		}
	}
	if buildJob == "" {
		t.Fatalf("no job of ci.yml runs %s and %s after %s", vet, build, tags)
	}
	_, recipes := makefileRules(t)
	if !strings.Contains(strings.ReplaceAll(recipes["build-request-types"], "$$", "$"), requestTypeLoop) {
		t.Fatal("make build-request-types has no loop over the request types")
	}
	for _, want := range []string{tags, vet, build} {
		if !strings.Contains(recipes["build-request-types"], want) {
			t.Errorf("make build-request-types does not run %s, as ci.yml does", want)
		}
	}
}

// A build with one request type is one the exporter ships, so CI runs the
// exporter's tests with each, in a job of a matrix over every type in the
// tree that lets each type finish when another fails, the type handed to the
// step as $type, the packages those of the exporter's side a build with the
// type compiles, under the condition of the exporter's filter; and
// `make test-request-types`, which `make ci` includes, runs the same command
// over every package and the same types: a test that needs a type its build
// lacks fails there, not in somebody's single-type build.
func TestCIAndMakeTestEveryRequestTypeOnItsOwn(t *testing.T) {
	const tags, packages, command = `tags="$(sh tools/request-type-tags.sh "$type")"`, `packages="$(sh tools/ci-packages.sh exporter "$tags")"`, `go test -count=1 -tags "$tags" $packages`
	var job string
	for name, steps := range workflowSteps(t, ".github/workflows/ci.yml") {
		index := stepIndex(steps, tags, packages, command)
		if index < 0 {
			continue
		}
		if job != "" {
			t.Fatalf("ci.yml tests each request type in the jobs %s and %s, where one job of a matrix over the types was meant", job, name)
		}
		job = name
		step := steps[index]
		if run, _ := step["run"].(string); strings.Contains(run, "for type in ") {
			t.Errorf("ci.yml's job %s tests the request types one after another in a loop, not each in a job of a matrix", name)
		}
		if env, _ := step["env"].(map[string]any); env["type"] != "${{ matrix.type }}" {
			t.Errorf("ci.yml's job %s runs %s with type %v in its env, not ${{ matrix.type }}", name, command, env["type"])
		}
		if condition := step["if"]; condition != sideCondition("exporter") {
			t.Errorf("ci.yml tests each request type under the condition %q, not %q", condition, sideCondition("exporter"))
		}
	}
	if job == "" {
		t.Fatalf("ci.yml has no step that runs %s after %s for a request type", command, packages)
	}
	definition, _ := workflowDocument(t, ".github/workflows/ci.yml")["jobs"].(map[string]any)[job].(map[string]any)
	strategy, _ := definition["strategy"].(map[string]any)
	if strategy["fail-fast"] != false {
		t.Errorf("ci.yml's job %s has fail-fast %v, so one type's failure cancels the others' runs; set it to false", job, strategy["fail-fast"])
	}
	matrix, _ := strategy["matrix"].(map[string]any)
	values, _ := matrix["type"].([]any)
	var matrixTypes []string
	for _, value := range values {
		name, _ := value.(string)
		matrixTypes = append(matrixTypes, name)
	}
	sort.Strings(matrixTypes)
	if types := requestTypesInTheTree(t); !slices.Equal(matrixTypes, types) {
		t.Errorf("ci.yml's job %s tests the request types %v, but the tree has %v", job, matrixTypes, types)
	}
	if len(matrix) != 1 {
		t.Errorf("ci.yml's job %s has the matrix %v; its one dimension is type", job, matrix)
	}
	makefile := read(t, "Makefile")
	target := regexp.MustCompile(`(?m)^test-request-types:\n((?:\t.*\n)+)`).FindStringSubmatch(makefile)
	if target == nil {
		t.Fatal("the Makefile has no test-request-types target")
	}
	recipe := strings.ReplaceAll(target[1], "$$", "$")
	for _, want := range []string{tags, everyPackage(command)} {
		if !strings.Contains(recipe, want) {
			t.Errorf("make test-request-types does not run %s, as ci.yml does:\n%s", want, recipe)
		}
	}
	if !strings.Contains(recipe, requestTypeLoop) {
		t.Fatalf("make test-request-types has no loop over the request types:\n%s", recipe)
	}
	if !regexp.MustCompile(`(?m)^ci:.*\btest-request-types\b`).MatchString(makefile) {
		t.Error("make ci does not include test-request-types")
	}
}

// The lint job lints builds that carry every request type, where a helper
// a build of one type leaves unused - one in an untagged file only another
// type's tests call - is used, so twice such a helper reached main. So the
// request types' matrix lints each type's build on its own too: a step reads
// the tags tools/request-type-tags.sh prints for the job's type, under the
// go filter, and the golangci-lint action, pinned and at the version as the
// lint job's, lints with them after it, under the same condition; and
// `make lint-request-types`, which `make ci` includes, lints the same
// builds in a loop naming every type of the tree.
func TestCIAndMakeLintEveryRequestTypeOnItsOwn(t *testing.T) {
	const tags, output = `tags="$(sh tools/request-type-tags.sh "$type")"`, `echo "tags=$tags" >> "$GITHUB_OUTPUT"`
	all := workflowSteps(t, ".github/workflows/ci.yml")
	var action string
	for _, step := range all["lint"] {
		if uses, _ := step["uses"].(string); strings.HasPrefix(uses, "golangci/golangci-lint-action@") {
			action = uses
			break
		}
	}
	if action == "" {
		t.Fatal("ci.yml's job lint no longer uses the golangci-lint action")
	}
	version := regexp.MustCompile(`(?m)^GOLANGCI_LINT_VERSION := (\S+)$`).FindStringSubmatch(read(t, "Makefile"))
	if version == nil {
		t.Fatal("the Makefile no longer pins GOLANGCI_LINT_VERSION")
	}
	jobs, _ := workflowDocument(t, ".github/workflows/ci.yml")["jobs"].(map[string]any)
	matrixJobs := 0
	for name, raw := range jobs {
		definition, _ := raw.(map[string]any)
		strategy, _ := definition["strategy"].(map[string]any)
		matrix, _ := strategy["matrix"].(map[string]any)
		if _, ok := matrix["type"]; !ok {
			continue
		}
		matrixJobs++
		steps := all[name]
		at := stepIndex(steps, tags, output)
		if at < 0 {
			t.Errorf("ci.yml's job %s does not read the tags of its type with %s and %s", name, tags, output)
			continue
		}
		step := steps[at]
		if env, _ := step["env"].(map[string]any); env["type"] != "${{ matrix.type }}" {
			t.Errorf("ci.yml's job %s reads the tags of the type %v, not ${{ matrix.type }}", name, env["type"])
		}
		if step["if"] != sideCondition("go") {
			t.Errorf("ci.yml's job %s reads the tags of its type under the condition %v, not %q", name, step["if"], sideCondition("go"))
		}
		id, _ := step["id"].(string)
		want := "--enable-only unused --build-tags ${{ steps." + id + ".outputs.tags }}"
		linted := false
		for _, lint := range steps[at+1:] {
			if lint["uses"] != action {
				continue
			}
			with, _ := lint["with"].(map[string]any)
			if with["args"] != want {
				continue
			}
			linted = true
			if with["version"] != version[1] {
				t.Errorf("ci.yml's job %s lints its type with golangci-lint %v, but the Makefile pins %s", name, with["version"], version[1])
			}
			if lint["if"] != sideCondition("go") {
				t.Errorf("ci.yml's job %s lints its type under the condition %v, not %q", name, lint["if"], sideCondition("go"))
			}
		}
		if id == "" || !linted {
			t.Errorf("ci.yml's job %s has no step after the one reading its type's tags that uses %s with the args %s", name, action, want)
		}
	}
	if matrixJobs != 1 {
		t.Errorf("ci.yml has %d jobs of a matrix over the request types; one was meant", matrixJobs)
	}
	prerequisites, recipes := makefileRules(t)
	recipe := recipes["lint-request-types"]
	for _, want := range []string{tags, `golangci-lint run --enable-only unused --build-tags "$tags"`} {
		if !strings.Contains(recipe, want) {
			t.Errorf("make lint-request-types does not run %s:\n%s", want, recipe)
		}
	}
	if !slices.Contains(prerequisites["lint-request-types"], "lint-version") {
		t.Error("make lint-request-types does not check the golangci-lint version first (lint-version)")
	}
	if !strings.Contains(recipe, requestTypeLoop) {
		t.Fatalf("make lint-request-types has no loop over the request types:\n%s", recipe)
	}
	if !slices.Contains(prerequisites["ci"], "lint-request-types") {
		t.Error("make ci does not include lint-request-types")
	}
}

// goTestSkip is the -skip of a go test command, with the space before it.
var goTestSkip = regexp.MustCompile(` -skip '[^']*'`)

// scaffoldTest is the test that runs make new-request-type on a copy of the
// tree and builds and tests the copy (newrequesttype_test.go).
const scaffoldTest = "TestANewRequestTypeIsWiredByTheScaffold"

// goTestSelection reads a go test command's -run or -skip pattern, quoted
// as ci.yml and the Makefile write it, and the packages after it.
var goTestSelection = regexp.MustCompile(`^go test (?:.* )?-(run|skip) '([^']+)' (.+)$`)

// The scaffold test builds a copy of the tree with two new request types,
// two minutes on a warm build cache and four on a cold one, and made the
// job test, which ran it with the repository's checks, one of CI's longest.
// So the job test's step skips it and a job of its own, scaffold, runs it
// alone, under the scaffold output
// (TestTheScaffoldRunsWhenWhatItTouchesChanges), and `make ci` does the same through
// `make test` and `make test-scaffold`. A test skipped where the suite runs
// is a test nobody runs unless another step runs it: every test a go
// command of ci.yml, or of a target make ci reaches, skips with -skip is run
// by another command there with -run, by the same pattern over the same
// packages (or over ./..., as make runs them), under the condition of the
// skipping step (the scaffold test under the scaffold output), and each
// pattern names a test of the tree.
func TestTheScaffoldTestRunsInAJobOfItsOwn(t *testing.T) {
	all := workflowSteps(t, ".github/workflows/ci.yml")
	type command struct{ where, kind, pattern, packages, condition string }
	var commands []command
	for job, steps := range all {
		for _, step := range steps {
			run, _ := step["run"].(string)
			condition, _ := step["if"].(string)
			for line := range strings.SplitSeq(run, "\n") {
				if match := goTestSelection.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
					commands = append(commands, command{"ci.yml's job " + job, match[1], match[2], match[3], condition})
				}
			}
		}
	}
	prerequisites, recipes := makefileRules(t)
	reached, queue := map[string]bool{}, []string{"ci"}
	for len(queue) > 0 {
		target := queue[0]
		queue = queue[1:]
		if !reached[target] {
			reached[target] = true
			queue = append(queue, prerequisites[target]...)
		}
	}
	for target := range reached {
		for line := range strings.SplitSeq(recipes[target], "\n") {
			if match := goTestSelection.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
				commands = append(commands, command{"make " + target, match[1], match[2], match[3], ""})
			}
		}
	}
	tests := testFunctionsOfTheTree(t)
	skipped := 0
	for _, skip := range commands {
		if skip.kind != "skip" {
			continue
		}
		skipped++
		if !slices.ContainsFunc(commands, func(run command) bool {
			return run.kind == "run" && run.pattern == skip.pattern && strings.HasPrefix(run.where, strings.Fields(skip.where)[0]) &&
				(run.condition == skip.condition || run.pattern == "^"+scaffoldTest+"$" && run.condition == sideCondition("scaffold")) && (run.packages == skip.packages || everyPackage("go test "+run.packages) == "go test "+skip.packages)
		}) {
			t.Errorf("%s skips %s over %s, which no other command of it runs with -run %s", skip.where, skip.pattern, skip.packages, skip.pattern)
		}
		if name := strings.TrimSuffix(strings.TrimPrefix(skip.pattern, "^"), "$"); !slices.Contains(tests, name) {
			t.Errorf("%s skips %s, which names no test of the tree", skip.where, skip.pattern)
		}
	}
	// The job test's step and make test skip the scaffold test.
	if skipped < 2 {
		t.Errorf("only %d go commands with -skip were read from ci.yml and the Makefile; the job test and make test were meant to skip the scaffold test", skipped)
	}
	want := "'^" + scaffoldTest + "$'"
	for _, step := range all["test"] {
		if run, _ := step["run"].(string); strings.Contains(run, "./test/repository/") && !strings.Contains(run, "-skip "+want) {
			t.Errorf("ci.yml's job test runs %q, which runs the scaffold test; the job scaffold runs it", run)
		}
	}
	scaffold := all["scaffold"]
	if len(scaffold) == 0 || scaffold[len(scaffold)-1]["run"] != "go test -run "+want+" ./test/repository/" || scaffold[len(scaffold)-1]["if"] != sideCondition("scaffold") {
		t.Errorf("ci.yml's job scaffold does not end in a step running go test -run %s ./test/repository/ under the scaffold output", want)
	}
	if !reached["test-scaffold"] || strings.TrimSpace(recipes["test-scaffold"]) != "go test -run "+want+" ./test/repository/" {
		t.Errorf("make ci does not reach a target test-scaffold running go test -run %s ./test/repository/", want)
	}
}

// testTopLevel reads the name of a top-level test function.
var testTopLevel = regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]*)\(t \*testing\.T\) \{$`)

// testFunctionsOfTheTree lists the top-level test functions of the module's
// _test.go files, vendored modules left out.
func testFunctionsOfTheTree(t *testing.T) []string {
	t.Helper()
	var tests []string
	err := filepath.WalkDir(".", func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && path != "." && (path == "vendor" || strings.HasPrefix(entry.Name(), ".")) {
			return filepath.SkipDir
		}
		if !entry.IsDir() && strings.HasSuffix(path, "_test.go") {
			for _, match := range testTopLevel.FindAllStringSubmatch(read(t, path), -1) {
				tests = append(tests, match[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tests
}

// makeRule is a rule of the Makefile: a target, its prerequisites after the
// colon, and no assignment (:=).
var makeRule = regexp.MustCompile(`(?m)^([A-Za-z0-9_.-]+):([^=\n][^\n]*)?$`)

// makefileRules reads the Makefile's rules: each target's prerequisites and
// recipe, the recipe with make's $$ read as the shell's $.
func makefileRules(t *testing.T) (prerequisites map[string][]string, recipes map[string]string) {
	t.Helper()
	prerequisites, recipes = map[string][]string{}, map[string]string{}
	lines := strings.Split(read(t, "Makefile"), "\n")
	for i, line := range lines {
		match := makeRule.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		prerequisites[match[1]] = strings.Fields(match[2])
		var recipe strings.Builder
		for _, next := range lines[i+1:] {
			if !strings.HasPrefix(next, "\t") {
				break
			}
			recipe.WriteString(strings.ReplaceAll(next, "$$", "$"))
			recipe.WriteString("\n")
		}
		recipes[match[1]] = recipe.String()
	}
	if len(recipes) == 0 {
		t.Fatal("no rule of the Makefile was read")
	}
	return prerequisites, recipes
}

// `make ci` is meant to be what CI runs, and had drifted from it: CI vets and
// builds each request type on its own, which make ci did not, and ci was no
// .PHONY target, so a file named ci would have stopped it running. Every go
// command a step of ci.yml's test job runs, and every make target one runs
// beside the installing ones, has to be run by a target `make ci` reaches,
// and every target of the Makefile is .PHONY, since none makes a file of
// its name. go mod download is the one exception: it fills the module cache
// before CI's steps, which each go command make runs does for itself. Every
// job of ci.yml is read, not only test: the race run, each request type's
// tests and the allocator's are jobs of their own. CI tests each side's
// packages, $packages, and test/repository apart; make runs the same command
// over ./..., every package, which the sides and test/repository make up, or
// the very command, as test-scaffold runs the job scaffold's. The -skip of
// make test's go test ./..., the scaffold test's, is read past: it leaves
// out only a test test-scaffold runs (TestTheScaffoldTestRunsInAJobOfItsOwn).
func TestMakeCIRunsTheGoCommandsOfTheCIWorkflow(t *testing.T) {
	prerequisites, recipes := makefileRules(t)
	reached, queue := map[string]bool{}, []string{"ci"}
	for len(queue) > 0 {
		target := queue[0]
		queue = queue[1:]
		if reached[target] {
			continue
		}
		if _, ok := recipes[target]; !ok {
			t.Fatalf("make ci reaches %s, which the Makefile has no rule for", target)
		}
		reached[target] = true
		queue = append(queue, prerequisites[target]...)
	}
	var run strings.Builder
	for target := range reached {
		run.WriteString(recipes[target])
	}
	makeCI := run.String()
	makeCIUnskipped := goTestSkip.ReplaceAllString(makeCI, "")
	commands := 0
	var steps []map[string]any
	for _, job := range workflowSteps(t, ".github/workflows/ci.yml") {
		steps = append(steps, job...)
	}
	for _, step := range steps {
		script, _ := step["run"].(string)
		for line := range strings.SplitSeq(script, "\n") {
			// The race suite runs RACE_COUNT times, twice but on a pull
			// request, and make ci twice.
			line = strings.Replace(strings.TrimSpace(line), `"$RACE_COUNT"`, "2", 1)
			switch {
			case line == "go mod download":
			case strings.HasPrefix(line, "go "), strings.HasPrefix(line, "for type in "), strings.HasPrefix(line, `tags="$(sh tools/request-type-tags.sh`):
				commands++
				if !strings.Contains(makeCI, line) && !strings.Contains(makeCI, everyPackage(line)) && !strings.Contains(makeCIUnskipped, everyPackage(line)) {
					t.Errorf("ci.yml runs %s, which no target make ci reaches runs (as it is or as %s)", line, everyPackage(line))
				}
			case strings.HasPrefix(line, "make "):
				for _, target := range strings.Fields(line)[1:] {
					if !strings.HasSuffix(target, "-install") && !reached[target] {
						t.Errorf("ci.yml runs make %s, which make ci does not reach", target)
					}
				}
			}
		}
	}
	// What ci.yml runs today: the suite, raced, vetted and built with every
	// type and with each on its own, each type's tests and the allocator's.
	if commands < 8 {
		t.Errorf("only %d go commands were read from ci.yml; the reader has stopped finding them", commands)
	}
	phony := regexp.MustCompile(`(?m)^\.PHONY:(.*)$`).FindAllStringSubmatch(read(t, "Makefile"), -1)
	declared := map[string]bool{}
	for _, match := range phony {
		for target := range strings.FieldsSeq(match[1]) {
			declared[target] = true
		}
	}
	for target := range recipes {
		if !strings.HasPrefix(target, ".") && !declared[target] {
			t.Errorf("the Makefile's %s target is not .PHONY; a file of that name would stop it running", target)
		}
	}
}

// `make build` compiled every package and kept nothing, while the docs gave
// it as the way to build the exporter with only some request types. It
// builds the main package into bin/, under the name the image gives the
// binary, with the tags of REQUEST_TYPES, SQL_DRIVERS,
// OPT_IN_REQUEST_TYPES and DISCOVERY_RULES, and the docs that
// give it say where the binary lands. The target allocator, cmd/pue-allocator,
// is built beside it with the same tags, and the image carries both.
func TestMakeBuildKeepsTheExportersBinary(t *testing.T) {
	_, recipes := makefileRules(t)
	const command = `tags="$(sh tools/request-type-tags.sh '$(REQUEST_TYPES)' '$(SQL_DRIVERS)' '$(OPT_IN_REQUEST_TYPES)' '$(if $(DISCOVERY_RULES),discovery_rules)')" && go build -tags "$tags" -o bin/$(APP) . && go build -tags "$tags" -o bin/$(ALLOCATOR) ./cmd/$(ALLOCATOR)`
	// The first line builds; the second warns of an old binary in the root.
	if got, _, _ := strings.Cut(recipes["build"], "\n"); strings.TrimSpace(got) != command {
		t.Errorf("make build runs %q, want %q", got, command)
	}
	app := regexp.MustCompile(`(?m)^APP := (\S+)$`).FindStringSubmatch(read(t, "Makefile"))
	if app == nil {
		t.Fatal("the Makefile no longer names APP")
	}
	dockerfile := read(t, "Dockerfile")
	if want := "-o /out/" + app[1] + " ."; !strings.Contains(dockerfile, want) {
		t.Errorf("the Dockerfile does not build %q, the binary make build names", want)
	}
	allocator := regexp.MustCompile(`(?m)^ALLOCATOR := (\S+)$`).FindStringSubmatch(read(t, "Makefile"))
	if allocator == nil {
		t.Fatal("the Makefile no longer names ALLOCATOR")
	}
	if _, err := os.Stat(filepath.Join("cmd", allocator[1], "main.go")); err != nil {
		t.Errorf("the Makefile's ALLOCATOR %s is no command under cmd/: %v", allocator[1], err)
	}
	for _, want := range []string{
		"-o /out/" + allocator[1] + " ./cmd/" + allocator[1] + "\n",
		"COPY --from=build /out/" + allocator[1] + " /bin/" + allocator[1] + "\n",
	} {
		if !strings.Contains(dockerfile, want) {
			t.Errorf("the Dockerfile does not have %q: the image carries the allocator beside the exporter", strings.TrimSpace(want))
		}
	}
	if !strings.Contains(read(t, "docs/ALLOCATOR.md"), "bin/"+allocator[1]) {
		t.Errorf("docs/ALLOCATOR.md does not say make build leaves the allocator in bin/%s", allocator[1])
	}
	for _, doc := range []string{"docs/CONFIGURATION.md", "docs/DEVELOPMENT.md", "docs/GRPC.md"} {
		text := docText(t, doc)
		if !strings.Contains(text, "make build") {
			t.Errorf("%s no longer gives make build", doc)
		}
		if !strings.Contains(text, "bin/"+app[1]) {
			t.Errorf("%s gives make build without saying the binary lands in bin/%s", doc, app[1])
		}
	}
}

// The suite runs twice and shuffled under the race detector, once on a pull
// request, whose two race jobs were the longest of its run, and twice still
// on a push to main or of a tag, which is the run a release waits for
// (RACE_COUNT). Under the detector a package
// takes several times what it takes without: go test's own limit of ten
// minutes a package, meant for one plain run, was what a slow machine would
// have failed on before any test did. So the command carries a limit of its
// own, at least twice go test's. CI runs it by the same command over the
// packages tools/ci-packages.sh lists, in one step for the allocator's side
// and in two for the exporter's, whose race run was one of CI's two longest
// jobs: one of internal/exporter alone (exporter-core) and one of the rest
// of the side (exporter-rest), which together list every package of the
// side once. Each runs under the condition of its side's filter, and `make
// test` runs that very command over every package, so that what passes here
// is what passes there.
func TestCIAndMakeRunTheRaceSuiteWithALimitOfItsOwn(t *testing.T) {
	pattern := regexp.MustCompile(`^go test -race -count="\$RACE_COUNT" -shuffle=on -timeout (\S+) \$packages$`)
	if count, want := workflowEnv(t, ".github/workflows/ci.yml")["RACE_COUNT"], "${{ github.event_name == 'pull_request' && '1' || '2' }}"; count != want {
		t.Errorf("ci.yml's RACE_COUNT is %q, not %q: once on a pull request, twice on a push", count, want)
	}
	side := regexp.MustCompile(`^packages="\$\(sh tools/ci-packages\.sh (\S+)\)"$`)
	var steps []map[string]any
	for _, job := range workflowSteps(t, ".github/workflows/ci.yml") {
		steps = append(steps, job...)
	}
	var command string
	sides := map[string]int{}
	for _, step := range steps {
		run, _ := step["run"].(string)
		if !strings.Contains(run, "-race") {
			continue
		}
		lines := strings.Split(strings.TrimSpace(run), "\n")
		for i := range lines {
			lines[i] = strings.TrimSpace(lines[i])
		}
		name := ""
		if match := side.FindStringSubmatch(lines[0]); len(lines) == 2 && match != nil {
			name = match[1]
		}
		if name == "" {
			t.Errorf("ci.yml runs the race detector with %q, not after %s naming the side's packages", strings.TrimSpace(run), side)
			continue
		}
		sides[name]++
		if command != "" && lines[1] != command {
			t.Errorf("ci.yml runs the race detector with %q and with %q; the sides were meant to run one command", command, lines[1])
		}
		command = lines[1]
		// A part of a side, exporter-core, runs under its side's filter.
		output, _, _ := strings.Cut(name, "-")
		if condition := step["if"]; condition != sideCondition(output) {
			t.Errorf("ci.yml runs %q for %s under the condition %q, not %q", command, name, condition, sideCondition(output))
		}
	}
	if !reflect.DeepEqual(sides, map[string]int{"allocator": 1, "exporter-core": 1, "exporter-rest": 1}) {
		t.Errorf("ci.yml runs the race detector for the package lists %v; one step for the allocator and one each for exporter-core and exporter-rest were meant", sides)
	}
	core, rest := ciSidePackages(t, "exporter-core"), ciSidePackages(t, "exporter-rest")
	module := regexp.MustCompile(`(?m)^module (\S+)$`).FindStringSubmatch(read(t, "go.mod"))
	if module == nil {
		t.Fatal("go.mod names no module")
	}
	if want := []string{module[1] + "/internal/exporter"}; !slices.Equal(core, want) {
		t.Errorf("tools/ci-packages.sh exporter-core lists %v, not internal/exporter alone (%v)", core, want)
	}
	parts := slices.Sorted(slices.Values(slices.Concat(core, rest)))
	if exporter := slices.Sorted(slices.Values(ciSidePackages(t, "exporter"))); !slices.Equal(parts, exporter) {
		t.Errorf("tools/ci-packages.sh lists %v for exporter-core and exporter-rest together, not the exporter's side %v once each", parts, exporter)
	}
	match := pattern.FindStringSubmatch(command)
	if match == nil {
		t.Fatalf("ci.yml runs the race detector with %q, not RACE_COUNT times, shuffled and with a limit of its own (%s)", command, pattern)
	}
	limit, err := time.ParseDuration(match[1])
	if err != nil {
		t.Fatalf("ci.yml gives the race suite the limit %q: %v", match[1], err)
	}
	// go test stops a package after ten minutes unless told otherwise.
	if limit < 20*time.Minute {
		t.Errorf("ci.yml gives a package %s under the race detector; twice go test's own ten minutes is the least", limit)
	}
	target := regexp.MustCompile(`(?m)^test:\n((?:\t.*\n)+)`).FindStringSubmatch(read(t, "Makefile"))
	if target == nil {
		t.Fatal("the Makefile has no test target")
	}
	var raced []string
	for line := range strings.SplitSeq(target[1], "\n") {
		if line = strings.TrimSpace(line); strings.Contains(line, "-race") && !strings.HasPrefix(line, "@#") {
			raced = append(raced, line)
		}
	}
	// make test runs it twice, as a push does.
	twice := everyPackage(strings.Replace(command, `"$RACE_COUNT"`, "2", 1))
	if len(raced) != 1 || raced[0] != twice {
		t.Errorf("make test runs the race detector with %q, but ci.yml with %q", raced, twice)
	}
}

// workflowEnv is the env block of a workflow, the variables every job has.
func workflowEnv(t *testing.T, path string) map[string]string {
	t.Helper()
	var document struct {
		Env map[string]string `yaml:"env"`
	}
	if err := yaml.Unmarshal([]byte(read(t, path)), &document); err != nil {
		t.Fatal(err)
	}
	return document.Env
}

// A push to a pull request's branch ends the run of the push before it: the
// runs of one pull request are one group, and a new one cancels the one in
// progress. A run a push to main or of a tag started is a group of its own,
// by its run id, and is not cancelled: the release workflows wait for those
// (tools/ci-passed.py), and a group shared by a branch's pushes would cancel
// the one waiting whenever a third came.
func TestCIEndsAPullRequestsSupersededRunAndNoPushs(t *testing.T) {
	var document struct {
		Concurrency struct {
			Group  string `yaml:"group"`
			Cancel string `yaml:"cancel-in-progress"`
		} `yaml:"concurrency"`
	}
	if err := yaml.Unmarshal([]byte(read(t, ".github/workflows/ci.yml")), &document); err != nil {
		t.Fatal(err)
	}
	if want := "ci-${{ github.event_name == 'pull_request' && format('pr-{0}', github.event.pull_request.number) || github.run_id }}"; document.Concurrency.Group != want {
		t.Errorf("ci.yml's concurrency group is %q, not %q", document.Concurrency.Group, want)
	}
	if want := "${{ github.event_name == 'pull_request' }}"; document.Concurrency.Cancel != want {
		t.Errorf("ci.yml cancels a run in progress when %q, not when %q", document.Concurrency.Cancel, want)
	}
	for _, workflow := range []string{".github/workflows/release.yml", ".github/workflows/release-chart.yml"} {
		if strings.Contains(read(t, workflow), "cancel-in-progress") {
			t.Errorf("%s cancels runs in progress; a release is never ended by another", workflow)
		}
	}
}

// buildCacheSaveCondition is the condition of the step that saves the build
// cache: under the go filter, as the setup that restores it, and only in a
// run of a push to main, so that a pull request's runs read main's cache and
// never crowd it out (.github/actions/go-job).
var buildCacheSaveCondition = sideCondition("go") + " && github.event_name == 'push'"

// isBuildCacheSave reports whether a step saves the build cache, which it
// does only under buildCacheSaveCondition.
func isBuildCacheSave(step map[string]any) bool {
	uses, _ := step["uses"].(string)
	return strings.HasPrefix(uses, "actions/cache/save@") && step["if"] == buildCacheSaveCondition
}

// The Go jobs share the build cache of the last push to main, and the race
// jobs, which build everything with -race, keep one each: so test, race and
// race-rest save it as their last step, by the key the setup named, and only
// in a run of a push to main. The setup restores it before the modules are
// downloaded, keeps setup-go's own cache, which the first job to miss it
// saves with whatever little it built, off, and has every test run again
// rather than answer from the cache.
func TestTheGoJobsShareTheBuildCacheOfMain(t *testing.T) {
	all := workflowSteps(t, ".github/workflows/ci.yml")
	for _, job := range []string{"test", "race", "race-rest"} {
		steps := all[job]
		if len(steps) == 0 || !isBuildCacheSave(steps[len(steps)-1]) {
			t.Errorf("ci.yml's job %s does not save the build cache under %q as its last step", job, buildCacheSaveCondition)
			continue
		}
		with, _ := steps[len(steps)-1]["with"].(map[string]any)
		if with["key"] != "${{ env.GO_BUILD_CACHE_KEY }}" {
			t.Errorf("ci.yml's job %s saves the build cache under the key %v, not the setup's GO_BUILD_CACHE_KEY", job, with["key"])
		}
	}
	for name, steps := range all {
		for _, step := range steps {
			if uses, _ := step["uses"].(string); strings.HasPrefix(uses, "actions/cache/save@") && !isBuildCacheSave(step) {
				t.Errorf("ci.yml's job %s saves a cache under the condition %v, not %q", name, step["if"], buildCacheSaveCondition)
			}
		}
	}
	setup := read(t, ciGoJobAction)
	restore, download := strings.Index(setup, "uses: actions/cache/restore@"), strings.Index(setup, "go mod download")
	if restore < 0 || download < 0 || restore > download {
		t.Errorf("%s does not restore the build cache before it downloads the modules", ciGoJobAction)
	}
	for _, want := range []string{"cache: 'false'", `GO_BUILD_CACHE_KEY=${prefix}${SHA}`, "race | race-rest) kind=\"$JOB\" ;;", `echo "GOFLAGS=-count=1" >> "$GITHUB_ENV"`} {
		if !strings.Contains(setup, want) {
			t.Errorf("%s no longer contains %q", ciGoJobAction, want)
		}
	}
}

// sideCondition is the condition of the steps that run when the named output
// of ci.yml's changed-path filter is true.
func sideCondition(output string) string {
	return "steps.filter.outputs." + output + " == 'true'"
}

// everyPackage is a go command of ci.yml as make runs it: over ./..., every
// package, where CI names a side's packages or test/repository.
func everyPackage(command string) string {
	for _, packages := range []string{" $packages", " ./test/repository/"} {
		if before, ok := strings.CutSuffix(command, packages); ok {
			return before + " ./..."
		}
	}
	return command
}

// The race run, each request type's tests and the allocator's run in jobs of
// their own, beside test, and each starts with the setup steps of test
// written out again: checkout, the changed-path filter, Go, the image's
// Python with its libraries and the modules only the tests use, and go mod
// download, helm's setup alone left out. A copy that drifts from test's —
// another filter, another Go or Python, a missing module — would have one
// job run what the others do not, so every other job's steps before its last
// must be test's setup steps, the same, in their order; its env and machine
// are test's; each of its own steps has the condition of one output of the
// filter whose files the setup's own condition, the go output's, covers
// (cisides_test.go keeps that so, and TestTheScaffoldRunsWhenWhatItTouchesChanges
// for the scaffold's); and no job of ci.yml has a job-level
// `if`, which would leave a matrix job reported as skipped under a name no
// check requires. A job that runs no Go and no Python, as the image's build
// does, whose Dockerfile brings both, starts with the setup's steps up to
// checkout and the filter whose outputs its steps read, and
// nothing of the rest: its machine is test's, and the environment, which
// is for the Go tests, is not required of it. A job that sets up Go or
// Python, or runs either in any shape (setsUpGoOrPython), has the whole
// setup.
func TestTheGoJobsOfCIStartWithTheSetupOfTest(t *testing.T) {
	const path = ".github/workflows/ci.yml"
	jobs, _ := workflowDocument(t, path)["jobs"].(map[string]any)
	for _, problem := range goJobSetupProblems(workflowSteps(t, path), jobs) {
		t.Error(problem)
	}
}

// goJobSetupProblems is what TestTheGoJobsOfCIStartWithTheSetupOfTest finds
// wrong with ci.yml's jobs, given each job's steps and definition.
func goJobSetupProblems(all map[string][]map[string]any, jobs map[string]any) []string {
	var problems []string
	report := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	test := all["test"]
	download := stepIndex(test, "go mod download")
	if download < 0 {
		return []string{"ci.yml's job test no longer runs go mod download, where its setup steps end"}
	}
	var setup []map[string]any
	for _, step := range test[:download+1] {
		if step["if"] != chartStepCondition {
			setup = append(setup, step)
		}
	}
	if len(setup) < 8 {
		return []string{fmt.Sprintf("only %d setup steps were read from ci.yml's job test; the reader has stopped finding them", len(setup))}
	}
	common := slices.IndexFunc(setup, func(step map[string]any) bool { return step["id"] == "filter" }) + 1
	if common < 2 {
		return []string{"ci.yml's job test has no changed-path filter after its checkout, where the setup a job without Go needs ends"}
	}
	testJob, _ := jobs["test"].(map[string]any)
	others := 0
	for _, name := range slices.Sorted(maps.Keys(jobs)) {
		definition, _ := jobs[name].(map[string]any)
		if _, ok := definition["if"]; ok {
			report("ci.yml's job %s has a job-level `if`; gate its steps with `if: steps.filter.outputs.go == 'true'` instead", name)
		}
		if name == "test" {
			continue
		}
		others++
		steps := all[name]
		want := setup
		if len(steps) > common && !slices.ContainsFunc(steps[common:], setsUpGoOrPython) {
			want = setup[:common]
		}
		if len(steps) <= len(want) {
			report("ci.yml's job %s has %d steps, not test's %d setup steps and its own after them", name, len(steps), len(want))
			continue
		}
		for index, step := range want {
			if !reflect.DeepEqual(steps[index], step) {
				report("ci.yml's job %s has step %d\n%s\nwhere test's setup has\n%s", name, index+1, yamlText(steps[index]), yamlText(step))
			}
		}
		for _, step := range steps[len(want):] {
			if isBuildCacheSave(step) {
				continue
			}
			if condition := step["if"]; !slices.Contains([]any{sideCondition("go"), sideCondition("exporter"), sideCondition("allocator"), sideCondition("scaffold")}, condition) {
				report("ci.yml's job %s runs a step under the condition %v, not that of the go, exporter, allocator or scaffold filter:\n%s", name, condition, yamlText(step))
			}
		}
		keys := []string{"env", "runs-on"}
		if len(want) == common {
			keys = keys[1:]
		}
		for _, key := range keys {
			if !reflect.DeepEqual(definition[key], testJob[key]) {
				report("ci.yml's job %s has the %s %v, but test has %v", name, key, definition[key], testJob[key])
			}
		}
	}
	// The linters, the builds, the image, the two race jobs, the request
	// types' matrix and the allocator's job.
	if others < 7 {
		report("ci.yml has %d jobs beside test; the linters, the builds, the image, the two race runs, the request types' tests and the allocator's tests were meant to have one each", others)
	}
	return problems
}

// A step of the image's job that runs Go or Python in any of the shapes
// ci.yml's run scripts take — after a variable's assignment, after && or in
// $(…), through a script of tools/ that runs go — makes the job need test's
// whole setup, and the job without it fails the check; the image's job as
// it is, which runs only docker, passes it.
func TestAJobThatRunsGoInAnyShapeNeedsTheWholeSetup(t *testing.T) {
	const path = ".github/workflows/ci.yml"
	jobs, _ := workflowDocument(t, path)["jobs"].(map[string]any)
	all := workflowSteps(t, path)
	if problems := goJobSetupProblems(all, jobs); len(problems) != 0 {
		t.Fatalf("ci.yml as it is fails the check: %v", problems)
	}
	image := all["image"]
	for _, run := range []string{
		`tags="$(sh tools/request-type-tags.sh http)" && go vet -tags "$tags" ./...`,
		`CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build ./...`,
		`packages="$(sh tools/ci-packages.sh exporter)"`,
		`echo "$(go env GOVERSION)"`,
		"docker run --rm prometheus-universal-exporter:ci --version; python3 tools/ci-passed.py",
		"ls | pip install -r test/python/requirements.txt",
		"true || make lint",
		"version=`/usr/local/go/bin/go version`",
		"set -eu\ngofmt -l .",
	} {
		mutated := maps.Clone(all)
		mutated["image"] = append(slices.Clone(image), map[string]any{"name": "Runs Go", "if": sideCondition("go"), "run": run})
		if !slices.ContainsFunc(goJobSetupProblems(mutated, jobs), func(problem string) bool { return strings.Contains(problem, "job image ") }) {
			t.Errorf("the image's job passes the check with a step running %q and no setup of Go or Python", run)
		}
	}
}

// goOrPythonWords are the words of a run script that run Go or Python, or
// the tools that need them.
var goOrPythonWords = []string{"go", "gofmt", "gopls", "golangci-lint", "govulncheck", "python", "python3", "pip", "pip3", "make"}

// setsUpGoOrPython reports whether a step sets up Go or Python, or runs
// either, which a job does only after test's whole setup.
//
// A run script is not parsed as a shell would: its commands hide behind
// assignments (CGO_ENABLED=0 go build), &&, ;, pipes, $(…) and backticks,
// and behind the scripts of tools/, which run go (ci-packages.sh runs go
// list) or python3. So a step counts as running Go or Python when any word
// of its script, split at every character that cannot be part of a command's
// name, is one of goOrPythonWords or ends in .py, or when the script names
// anything under tools/. A comment or an argument that happens to be such a
// word errs the safe way: the job is held to the whole setup.
func setsUpGoOrPython(step map[string]any) bool {
	uses, _ := step["uses"].(string)
	for _, action := range []string{"actions/setup-go@", "actions/setup-python@", "golangci/golangci-lint-action@"} {
		if strings.HasPrefix(uses, action) {
			return true
		}
	}
	run, _ := step["run"].(string)
	if strings.Contains(run, "tools/") {
		return true
	}
	words := strings.FieldsFunc(run, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_.+-", r)
	})
	return slices.ContainsFunc(words, func(word string) bool {
		return slices.Contains(goOrPythonWords, word) || strings.HasSuffix(word, ".py")
	})
}

// test ran every check one after another and took a quarter of an hour, the
// longest job by far: the linters and the builds need nothing test does, so
// they run in the jobs lint, gopls, build and build-opt-in beside it, and test keeps the
// repository's checks, the exporter's tests and the chart steps. A linter or
// a build added back to test would make it the longest job again.
func TestTheTestJobLeavesTheLintersAndBuildsToJobsOfTheirOwn(t *testing.T) {
	all := workflowSteps(t, ".github/workflows/ci.yml")
	for _, c := range []struct{ job, what, fragment string }{
		{"lint", "checks the formatting", "gofmt -l"},
		{"lint", "runs golangci-lint", "golangci/golangci-lint-action"},
		{"gopls", "runs gopls", "gopls-check"},
		{"build", "vets the code", "go vet ./..."},
		{"build", "builds the code", "go build ./..."},
		{"build", "builds for darwin", "GOOS=darwin"},
		{"image", "builds the image", "docker/build-push-action"},
		{"build", "builds with the opt-in sql drivers", "request-type-tags.sh '' oracle"},
		{"build-opt-in", "builds with the opt-in request types", "request-type-tags.sh '' '' "},
	} {
		if workflowStepWith(all["test"], c.fragment) {
			t.Errorf("ci.yml's job test %s (%q); that belongs to the job %s", c.what, c.fragment, c.job)
		}
		if !workflowStepWith(all[c.job], c.fragment) {
			t.Errorf("ci.yml's job %s no longer %s (%q)", c.job, c.what, c.fragment)
		}
	}
}

// workflowStepWith reports whether a step runs, or uses, fragment.
func workflowStepWith(steps []map[string]any, fragment string) bool {
	for _, step := range steps {
		run, _ := step["run"].(string)
		uses, _ := step["uses"].(string)
		if strings.Contains(run, fragment) || strings.Contains(uses, fragment) {
			return true
		}
	}
	return false
}

// stepIndex returns the index of the first step whose run script contains
// every fragment, or -1.
func stepIndex(steps []map[string]any, fragments ...string) int {
	for index, step := range steps {
		run, _ := step["run"].(string)
		found := true
		for _, fragment := range fragments {
			if !strings.Contains(run, fragment) {
				found = false
				break
			}
		}
		if found {
			return index
		}
	}
	return -1
}

// A chart version deploys its appVersion's image by default, and the exporter
// is released on its own tags, so the chart release checks that image exists
// before it pushes anything: a chart published ahead of its image gives every
// install an ImagePullBackOff. The chart is signed by the digest helm pushed,
// never by its tag, which could be moved to other content before the signing
// step resolves it.
func TestTheChartReleaseChecksItsImageAndSignsTheDigest(t *testing.T) {
	steps := workflowSteps(t, ".github/workflows/release-chart.yml")["release-chart"]
	inspect := stepIndex(steps, "appVersion", "docker buildx imagetools inspect", "ghcr.io/${GITHUB_REPOSITORY_OWNER}/prometheus-universal-exporter:${app_version}", "release the exporter")
	push := stepIndex(steps, "helm push")
	if inspect < 0 {
		t.Fatal("release-chart.yml does not check that the chart's default image, at its appVersion, exists")
	}
	if push < 0 || inspect > push {
		t.Error("release-chart.yml checks the chart's image after helm push, or never pushes")
	}
	if push >= 0 {
		if steps[push]["id"] != "push" || stepIndex(steps, "helm push", `echo "digest=$digest" >> "$GITHUB_OUTPUT"`) != push {
			t.Error("the helm push step does not publish the pushed digest as steps.push.outputs.digest")
		}
	}
	for _, command := range []string{"cosign sign", "cosign verify"} {
		index := stepIndex(steps, command)
		if index < 0 {
			t.Errorf("release-chart.yml no longer runs %s", command)
			continue
		}
		run := steps[index]["run"].(string)
		env, _ := steps[index]["env"].(map[string]any)
		if !strings.Contains(run, "prometheus-universal-exporter@${DIGEST}") || env["DIGEST"] != "${{ steps.push.outputs.digest }}" {
			t.Errorf("%s does not name the chart by the digest helm pushed:\n%s", command, run)
		}
		if strings.Contains(run, ":${VERSION}") {
			t.Errorf("%s names the chart by its tag:\n%s", command, run)
		}
	}
}

// The exporter release publishes a SHA-256 checksum of every archive beside
// them, so a download can be checked with sha256sum -c.
func TestTheExporterReleasePublishesChecksums(t *testing.T) {
	steps := workflowSteps(t, ".github/workflows/release.yml")["release"]
	build := stepIndex(steps, "tar -czf", `sha256sum *.tar.gz > "prometheus-universal-exporter-${VERSION}-sha256sums.txt"`)
	if build < 0 {
		t.Fatal("release.yml does not write the archives' checksums where it builds them")
	}
	upload := stepIndex(steps, "gh release create", "dist/*.tar.gz", `"dist/prometheus-universal-exporter-${VERSION}-sha256sums.txt"`)
	if upload < 0 || upload < build {
		t.Error("release.yml does not publish the checksums file with the archives")
	}
}

// The module proxy now and then breaks off a download ("stream error: ...
// INTERNAL_ERROR"), which failed a CI job for nothing the change did. Every
// step of the workflows that downloads the modules tries three times,
// waiting between tries, and fails after the last.
func TestEveryModuleDownloadOfTheWorkflowsIsTriedAgain(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(".github", "workflows", "*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows: %v", err)
	}
	downloads := 0
	for _, file := range files {
		for job, steps := range workflowSteps(t, file) {
			for _, step := range steps {
				script, _ := step["run"].(string)
				if !strings.Contains(script, "go mod download") {
					continue
				}
				downloads++
				for _, want := range []string{"for attempt in 1 2 3; do", "if go mod download; then exit 0; fi", "sleep ", "exit 1"} {
					if !strings.Contains(script, want) {
						t.Errorf("%s job %s downloads the modules without trying again (no %q):\n%s", filepath.Base(file), job, want, script)
					}
				}
			}
		}
	}
	if downloads < 9 {
		t.Errorf("only %d module downloads were found in the workflows; the reader has stopped finding them", downloads)
	}
}
