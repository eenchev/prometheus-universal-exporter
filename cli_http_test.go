//go:build !select_request_types || request_type_http

package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

func (r checkRun) has(check string) bool {
	for _, result := range r.report.Checks {
		if result.Check == check {
			return true
		}
	}
	return false
}

// Only the steps that apply are reported: no targets check without a targets
// file, and no watch check without --config.watch.
func TestCheckReportsOnlyTheStepsThatApply(t *testing.T) {
	out := runCheckCLI(t, "--config.file="+testutil.WriteFile(t, "config.yaml", testutil.MinimalConfig))
	if out.code != 0 {
		t.Fatalf("exit=%d\n%s", out.code, out.stdout)
	}
	if out.has("static_targets") || out.has("config_watch") {
		t.Fatalf("unexpected steps:\n%s", out.stdout)
	}
	if scripts := out.result(t, "python_scripts").Details["scripts"]; scripts != float64(0) {
		t.Fatalf("scripts=%v, want 0 for a configuration without Python", scripts)
	}
}

func TestCheckFailsAnInvalidConfiguration(t *testing.T) {
	broken := strings.Replace(testutil.MinimalConfig, "expression:", "error_mode: panic\n        expression:", 1)
	out := runCheckCLI(t, "--config.file="+testutil.WriteFile(t, "config.yaml", broken))
	if out.code != 1 || out.report.Status != checkFailed {
		t.Fatalf("exit=%d status=%s", out.code, out.report.Status)
	}
	conf := out.result(t, "config")
	if conf.Status != checkFailed || len(conf.Errors) != 1 || !strings.Contains(conf.Errors[0], "error_mode") {
		t.Fatalf("config=%+v", conf)
	}
	// The scripts cannot be read from a configuration that did not load, and
	// the report says so rather than leaving the step out.
	if python := out.result(t, "python_scripts"); python.Status != checkSkipped || python.Reason == "" {
		t.Fatalf("python_scripts=%+v, want skipped with a reason", python)
	}
}

// --dry-run lists every mistake of a configuration as an error of its own.
func TestCheckListsEveryConfigurationMistake(t *testing.T) {
	broken := strings.Replace(testutil.MinimalConfig, "expression: 'value=(\\d+)'", "expression: 'value=\\d+'\n      - name: bad-name\n        expression: 'x=(\\d+)'", 1)
	out := runCheckCLI(t, "--config.file="+testutil.WriteFile(t, "config.yaml", broken))
	conf := out.result(t, "config")
	if out.code != 1 || len(conf.Errors) != 2 || !strings.Contains(conf.Errors[0], "has no capture group") || !strings.Contains(conf.Errors[1], `metric "bad-name"`) {
		t.Fatalf("exit=%d config=%+v", out.code, conf)
	}
}

// --dry-run refuses a rule whose literal name is longer than
// limits.max_metric_name_length, as startup does, where it passed and every
// scrape failed; the same rule at the limit passes.
func TestCheckRefusesARuleNameOverTheMetricNameLimit(t *testing.T) {
	for length, code := range map[int]int{201: 1, 200: 0} {
		name := strings.Repeat("m", length)
		conf := strings.Replace(testutil.MinimalConfig, "name: demo_value", "name: "+name, 1)
		if conf == testutil.MinimalConfig {
			t.Fatal("the minimal configuration has no rule named demo_value")
		}
		out := runCheckCLI(t, "--config.file="+testutil.WriteFile(t, "config.yaml", conf))
		if out.code != code {
			t.Fatalf("a %d-byte name: exit=%d, want %d\n%s", length, out.code, code, out.stdout)
		}
		if code == 0 {
			continue
		}
		if errs := out.result(t, "config").Errors; len(errs) != 1 || !strings.Contains(errs[0], fmt.Sprintf("metric %q is 201 bytes, longer than limits.max_metric_name_length 200", name)) {
			t.Fatalf("a %d-byte name: errors %q", length, errs)
		}
	}
}

// The Python check reports each faulty script on its own line, not one blob.
func TestCheckListsEveryPythonFault(t *testing.T) {
	conf := testutil.MinimalConfig + `  - name: first
    request:
      type: http
    transform:
      type: jq
      pre_script: |
        result = 1
    metrics:
      - name: first_value
        expression: .value
  - name: second
    request:
      type: http
    transform:
      type: jq
      pre_script: |
        result = 2
    metrics:
      - name: second_value
        expression: .value
`
	out := runCheckCLI(t, "--config.file="+testutil.WriteFile(t, "config.yaml", conf))
	python := out.result(t, "python_scripts")
	if out.code != 1 || python.Status != checkFailed || len(python.Errors) != 2 {
		t.Fatalf("exit=%d python=%+v", out.code, python)
	}
	for i, collector := range []string{"first", "second"} {
		if !strings.Contains(python.Errors[i], collector) {
			t.Errorf("error %d %q should name collector %q", i, python.Errors[i], collector)
		}
	}
}

// A Python fault of a collector that a collector file defines names that
// file, in the check's error and in what startup logs before it exits: it
// named the collector alone, under the configuration that only lists the file.
func TestStartupAndDryRunNameTheCollectorFileOfAPythonFault(t *testing.T) {
	dir := t.TempDir()
	file := testutil.WriteIn(t, dir, "collectors.d/scripted.yaml", `collectors:
  - name: scripted
    request:
      type: http
    transform:
      type: jq
      pre_script: |
        result = 1
    metrics:
      - name: scripted_value
        expression: .value
`)
	conf := testutil.WriteIn(t, dir, "config.yaml", "collector_files: ['collectors.d/*.yaml']\n"+testutil.MinimalConfig)
	want := "collector file " + file + ": collector scripted pre_script must produce its result in a variable named 'data'"
	check := runCheckCLI(t, "--config.file="+conf)
	python := check.result(t, "python_scripts")
	if check.code != 1 || python.Status != checkFailed || len(python.Errors) != 1 || !strings.HasPrefix(python.Errors[0], want) {
		t.Fatalf("--dry-run exit=%d python=%+v, want the error %q", check.code, python, want)
	}
	start := runCLI(t, "--config.file="+conf)
	if start.code != 1 || len(start.logs) == 0 {
		t.Fatalf("startup exit=%d stderr=%s", start.code, start.stderr)
	}
	if last := start.logs[len(start.logs)-1]; last["msg"] != "invalid startup configuration; exiting" || !strings.HasPrefix(fmt.Sprint(last["error"]), want) {
		t.Fatalf("startup logged %v, want the error %q", last, want)
	}
}

// With --config.watch the report has a config_watch entry with the interval;
// a non-positive one is a command-line error before the check
// (TestANonPositiveWatchIntervalIsACommandLineError).
func TestCheckValidatesTheWatchFlags(t *testing.T) {
	conf := "--config.file=" + testutil.WriteFile(t, "config.yaml", testutil.MinimalConfig)
	good := runCheckCLI(t, conf, "--config.watch", "--config.watch-interval=90s")
	if good.code != 0 || good.result(t, "config_watch").Details["interval"] != "1m30s" {
		t.Fatalf("exit=%d\n%s", good.code, good.stdout)
	}
	// Without the watch the interval is never read, at startup or here.
	if unused := runCheckCLI(t, conf, "--config.watch-interval=0s"); unused.code != 0 || unused.has("config_watch") {
		t.Fatalf("exit=%d\n%s", unused.code, unused.stdout)
	}
}

// --config.expand-env changes what is loaded, so it changes the verdict: a
// check run where the variables are not set fails, as startup would.
func TestCheckHonoursEnvironmentExpansion(t *testing.T) {
	conf := "--config.file=" + testutil.WriteFile(t, "config.yaml", strings.Replace(testutil.MinimalConfig, "path: /status", "path: ${CHECK_DEMO_PATH}", 1))
	if literal := runCheckCLI(t, conf); literal.code != 0 {
		t.Fatalf("without the flag the reference is literal text: exit=%d\n%s", literal.code, literal.stdout)
	}
	os.Unsetenv("CHECK_DEMO_PATH")
	missing := runCheckCLI(t, conf, "--config.expand-env")
	if missing.code != 1 || !strings.Contains(missing.result(t, "config").Errors[0], "CHECK_DEMO_PATH") {
		t.Fatalf("exit=%d\n%s", missing.code, missing.stdout)
	}
	t.Setenv("CHECK_DEMO_PATH", "/status")
	if set := runCheckCLI(t, conf, "--config.expand-env"); set.code != 0 || set.result(t, "config").Details["config_expand_env"] != true {
		t.Fatalf("exit=%d\n%s", set.code, set.stdout)
	}
}

// The static target file has its own flag, --static-targets.expand-env, and
// --config.expand-env does not reach it: each file is expanded only when its
// own flag says so.
func TestCheckExpandsTheStaticTargetFileByItsOwnFlag(t *testing.T) {
	conf := "--config.file=" + testutil.WriteFile(t, "config.yaml", strings.Replace(testutil.MinimalConfig, "path: /status", "path: ${CHECK_DEMO_PATH}", 1))
	targets := "--static-targets-file=" + testutil.WriteFile(t, "targets.yaml", "interval: 1m\ntargets:\n  - name: one\n    collector: demo\n    target: ${CHECK_DEMO_TARGET}\n")
	t.Setenv("CHECK_DEMO_PATH", "/status")
	t.Setenv("CHECK_DEMO_TARGET", "http://api.example:8080")

	// The configuration's flag leaves the target a literal reference, which
	// is not an absolute URL.
	configOnly := runCheckCLI(t, conf, targets, "--config.expand-env")
	if configOnly.code != 1 || configOnly.result(t, "config").Details["config_expand_env"] != true || configOnly.result(t, "static_targets").Status != checkFailed {
		t.Fatalf("--config.expand-env alone: exit=%d\n%s", configOnly.code, configOnly.stdout)
	}
	// The file's own flag expands it, and leaves the configuration literal.
	targetsOnly := runCheckCLI(t, conf, targets, "--static-targets.expand-env")
	if targetsOnly.code != 0 || targetsOnly.result(t, "static_targets").Details["static_targets_expand_env"] != true || targetsOnly.result(t, "config").Details["config_expand_env"] != false {
		t.Fatalf("--static-targets.expand-env alone: exit=%d\n%s", targetsOnly.code, targetsOnly.stdout)
	}
	if both := runCheckCLI(t, conf, targets, "--config.expand-env", "--static-targets.expand-env"); both.code != 0 {
		t.Fatalf("both flags: exit=%d\n%s", both.code, both.stdout)
	}
	// A variable the file needs and the environment lacks is named, with
	// the file's own flag.
	os.Unsetenv("CHECK_DEMO_TARGET")
	missing := runCheckCLI(t, conf, targets, "--static-targets.expand-env")
	if missing.code != 1 || !strings.Contains(missing.result(t, "static_targets").Errors[0], `"CHECK_DEMO_TARGET" not set; --static-targets.expand-env requires`) {
		t.Fatalf("exit=%d\n%s", missing.code, missing.stdout)
	}
}

// An argument that is not a flag is a command-line error, at a start and at a
// --dry-run alike. The flag package stops reading at one and leaves the flags
// after it unread, so "--config.watch true --static-targets-file=..." would
// otherwise start an exporter without its static targets, and without a word.
func TestAnArgumentThatIsNotAFlagIsACommandLineError(t *testing.T) {
	conf := "--config.file=" + testutil.WriteFile(t, "config.yaml", testutil.MinimalConfig)
	// A start that got past its command line would end on this file, with
	// status 1, rather than serve.
	missing := "--config.file=/nonexistent/config.yaml"
	for argument, args := range map[string][]string{
		"true":         {missing, "--config.watch", "true", "--static-targets-file=/nonexistent/targets.yaml"},
		"false":        {"--dry-run", conf, "--config.expand-env", "false"},
		"targets.yaml": {"--dry-run", conf, "targets.yaml"},
		"":             {missing, ""},
	} {
		out := runCLI(t, args...)
		want := fmt.Sprintf("unexpected argument %q; flags take --name=value", argument)
		if out.code != 2 || out.stdout != "" || len(out.logs) != 1 || out.logs[0]["error"] != want || out.logs[0]["msg"] != "invalid command line; exiting" {
			t.Errorf("%q: exit=%d stdout=%q logs=%v, want status 2 and the one error %q", args, out.code, out.stdout, out.logs, want)
		}
	}
	// A flag that takes a value still takes it from the next argument.
	if out := runCheckCLI(t, "--config.file", testutil.WriteFile(t, "config.yaml", testutil.MinimalConfig), "--log.level", "debug"); out.code != 0 {
		t.Fatalf("exit=%d\n%s", out.code, out.stderr)
	}
}

// Startup and --dry-run both refuse a duplicate across files, and the dry run
// reports which collector files it read.
func TestStartupAndDryRunRefuseDuplicateCollectors(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteIn(t, dir, "a.yaml", testutil.CollectorsDocument("demo"))
	duplicate := testutil.WriteIn(t, dir, "duplicate.yaml", "collector_files: [a.yaml]\n"+testutil.CollectorsDocument("demo"))
	check := runCheckCLI(t, "--config.file="+duplicate)
	if check.code != 1 || !strings.Contains(strings.Join(check.result(t, "config").Errors, "\n"), `duplicate collector "demo"`) {
		t.Fatalf("exit=%d\n%s", check.code, check.stdout)
	}
	if start := runCLI(t, "--config.file="+duplicate); start.code != 1 || !strings.Contains(start.stderr, `duplicate collector \"demo\"`) {
		t.Fatalf("startup exit=%d stderr=%s", start.code, start.stderr)
	}

	fine := testutil.WriteIn(t, dir, "fine.yaml", "collector_files: [a.yaml]\n"+testutil.CollectorsDocument("own"))
	check = runCheckCLI(t, "--config.file="+fine)
	details := check.result(t, "config").Details
	if check.code != 0 || !reflect.DeepEqual(details["collectors"], []any{"own", "demo"}) || !reflect.DeepEqual(details["collector_files"], []any{filepath.Join(dir, "a.yaml")}) {
		t.Fatalf("exit=%d\n%s", check.code, check.stdout)
	}
}

// --dry-run reports an invalid prefix as a failed configuration, as startup
// would refuse it.
func TestDryRunReportsAnInvalidMetricsPrefix(t *testing.T) {
	path := testutil.WriteFile(t, "config.yaml", `collectors:
  - name: prefixed
    metrics_prefix: grafana_
    request:
      type: http
    transform:
      type: regex
    metrics:
      - name: demo_value
        description: A value
        type: gauge
        error_mode: log
        expression: 'value=(\d+)'
`)
	out := runCheckCLI(t, "--config.file="+path)
	if out.code != 1 || out.report.Status != "failed" {
		t.Fatalf("exit=%d status=%s", out.code, out.report.Status)
	}
	result := out.result(t, "config")
	if result.Status != checkFailed || len(result.Errors) != 1 || !strings.Contains(result.Errors[0], `invalid metrics_prefix "grafana_"`) {
		t.Fatalf("config check=%+v", result)
	}
}

// --dry-run takes a size written as a whole number with an exponent, as
// startup does and as the schema an editor checks the file against does:
// max_response_bytes: 1e6 is a megabyte, where the check once failed a file
// the editor showed as valid. A number that is no whole number of bytes
// still fails it, at its line.
func TestDryRunTakesASizeWrittenWithAnExponent(t *testing.T) {
	sized := func(size string) string {
		return testutil.WriteFile(t, "config.yaml", "collectors:\n  - name: sized\n    request:\n      type: http\n      max_response_bytes: "+size+"\n    transform: {type: regex}\n    limits: {max_output_bytes: "+size+"}\n    metrics:\n      - name: v\n        expression: 'v=(\\d+)'\n")
	}
	for _, size := range []string{"1e6", "1000000.0", "2.5e6"} {
		out := runCheckCLI(t, "--config.file="+sized(size))
		if result := out.result(t, "config"); out.code != 0 || out.report.Status != checkOK || result.Status != checkOK || len(result.Errors) != 0 {
			t.Errorf("sizes written %s: exit=%d config=%+v", size, out.code, result)
		}
	}
	out := runCheckCLI(t, "--config.file="+sized("1e-1"))
	result := out.result(t, "config")
	if out.code != 1 || result.Status != checkFailed || len(result.Errors) != 1 || !strings.Contains(result.Errors[0], `line 5: size "1e-1" is not a number of bytes or a number with a unit such as 512KiB, 10MB or 1.5GiB; line 7: size "1e-1" is not`) {
		t.Fatalf("sizes written 1e-1: exit=%d config=%+v", out.code, result)
	}
}

// --dry-run refuses an output limit under the least, which no answer of a
// transform's script fits, as startup does, with the collector, the key, the
// least and the default in its report, where the check once passed a
// configuration whose every scrape then failed; the least itself, 38 bytes,
// passes.
func TestDryRunReportsAnOutputLimitUnderTheLeast(t *testing.T) {
	limited := func(size string) string {
		return testutil.WriteFile(t, "config.yaml", "collectors:\n  - name: scripted\n    request: {type: http}\n    transform: {type: python, script: \"metric('m', 1)\"}\n    limits: {max_output_bytes: "+size+"}\n")
	}
	for _, size := range []string{"26", "37", "20B"} {
		out := runCheckCLI(t, "--config.file="+limited(size))
		result := out.result(t, "config")
		if want := `collector "scripted" limits.max_output_bytes is ` + strings.TrimSuffix(size, "B") + `, and a Python script that emits no metric answers in 38 bytes, so no transform's script could answer within it; set at least 38, or leave it out, or 0, for the default, 1MiB`; out.code != 1 || out.report.Status != checkFailed || result.Status != checkFailed || len(result.Errors) != 1 || result.Errors[0] != want {
			t.Errorf("max_output_bytes: %s: exit=%d config=%+v, want %s", size, out.code, result, want)
		}
	}
	out := runCheckCLI(t, "--config.file="+limited("38"))
	if result := out.result(t, "config"); out.code != 0 || out.report.Status != checkOK || result.Status != checkOK || len(result.Errors) != 0 {
		t.Errorf("max_output_bytes: 38: exit=%d config=%+v", out.code, result)
	}
}

// --dry-run refuses a label value with a {{param_...}} placeholder that the
// "*" entry of a value_map of its rule's name maps to a text longer than
// limits.max_label_value_length, as startup does, where the check once
// passed a configuration whose every probe giving a value the map does not
// list then failed its scrape; with truncate: true on the label it passes.
func TestDryRunRefusesATemplatedLabelMappedTooLongByAnyValue(t *testing.T) {
	mapped := func(label string) string {
		return testutil.WriteFile(t, "config.yaml", "collectors:\n  - name: tenants\n    request: {type: http}\n    limits: {max_label_value_length: 8}\n    transform: {type: jq}\n    metrics:\n      - name: m\n        expression: .x\n        labels:\n          - {name: tenant, value: \"{{param_tenant}}\""+label+"}\n      - name: m\n        expression: .y\n        labels:\n          - {name: tenant, expression: .t, value_map: {\"*\": overlongvalue}}\n")
	}
	out := runCheckCLI(t, "--config.file="+mapped(""))
	result := out.result(t, "config")
	if want := `collector "tenants" metric "m" label "tenant" value holds {{param_...}} placeholders, and the value_map of the metric's name maps every value it does not list, by its "*" entry, to 13 bytes, longer than limits.max_label_value_length 8, so every series of a probe that gives a value not listed would fail validation; shorten the "*" entry or take it out, set truncate: true on the label, or raise the limit`; out.code != 1 || result.Status != checkFailed || len(result.Errors) != 1 || !strings.HasSuffix(result.Errors[0], want) {
		t.Errorf("exit=%d config=%+v, want the error %q", out.code, result, want)
	}
	out = runCheckCLI(t, "--config.file="+mapped(", truncate: true"))
	if result := out.result(t, "config"); out.code != 0 || out.report.Status != checkOK || result.Status != checkOK || len(result.Errors) != 0 {
		t.Errorf("with truncate: true: exit=%d config=%+v", out.code, result)
	}
}

// --dry-run reports an expression that does not compile, because it loads the
// configuration the way startup does.
func TestDryRunReportsAnExpressionThatDoesNotCompile(t *testing.T) {
	path := testutil.WriteFile(t, "config.yaml", `collectors:
  - name: html
    request:
      type: http
    transform:
      type: css
    metrics:
      - name: value
        description: A value
        type: gauge
        expression: 'td:nth-child('
`)
	out := runCheckCLI(t, "--config.file="+path)
	result := out.result(t, "config")
	if out.code != 1 || result.Status != checkFailed || !strings.Contains(strings.Join(result.Errors, " "), `CSS selector "td:nth-child("`) {
		t.Fatalf("exit=%d config=%+v", out.code, result)
	}
}

// The dry-run report and the log carry the deprecations, and the check still
// passes: a deprecated spelling works until it is removed.
// A collector leaving its decoder to each response still passes, and is
// reported and logged so the operator can pin it.
func TestDryRunWarnsOfAnUnsetDecoder(t *testing.T) {
	path := testutil.WriteFile(t, "config.yaml", `collectors:
  - name: undecided
    request:
      type: http
    transform:
      type: jq
    metrics:
      - name: value
        expression: .value
`)
	out := runCheckCLI(t, "--config.file="+path)
	result := out.result(t, "config")
	warnings, _ := result.Details["warnings"].([]any)
	if out.code != 0 || result.Status != checkOK || len(warnings) != 1 || !strings.Contains(warnings[0].(string), `collector "undecided" sets no decoder.type`) {
		t.Fatalf("exit=%d config=%+v", out.code, result)
	}
	logged := false
	for _, record := range out.logs {
		if record["msg"] == "configuration warning" && strings.Contains(record["warning"].(string), "undecided") {
			logged = true
		}
	}
	if !logged {
		t.Fatalf("no warning in the log:\n%s", out.stderr)
	}
}

// Startup reads the static target file with its own flag, as --dry-run does:
// the configuration's flag leaves a reference in it literal, and the file's
// own flag expands it, refusing to start without the variable.
func TestStartupExpandsTheStaticTargetFileByItsOwnFlag(t *testing.T) {
	conf := "--config.file=" + testutil.WriteFile(t, "config.yaml", testutil.MinimalConfig)
	targets := "--static-targets-file=" + testutil.WriteFile(t, "targets.yaml", "interval: 1m\ntargets:\n  - name: one\n    collector: demo\n    target: ${STARTUP_DEMO_TARGET}\n")
	os.Unsetenv("STARTUP_DEMO_TARGET")
	for flag, want := range map[string]string{
		"--config.expand-env":         "must have an absolute target URL",
		"--static-targets.expand-env": `STARTUP_DEMO_TARGET\" not set; --static-targets.expand-env requires`,
	} {
		out := runCLI(t, conf, targets, flag, "--web.listen-address=127.0.0.1:0")
		if out.code != 1 || !strings.Contains(out.stderr, "invalid static target configuration") || !strings.Contains(out.stderr, want) {
			t.Errorf("%s: exit=%d, want 1 with %q:\n%s", flag, out.code, want, out.stderr)
		}
	}
}

// --log.level takes debug, info, warn or error, in any case. Anything else is
// a malformed command line, refused before --dry-run or startup, rather than
// quietly logging at info.
func TestTheLogLevelIsChecked(t *testing.T) {
	conf := "--config.file=" + testutil.WriteFile(t, "config.yaml", testutil.MinimalConfig)
	for _, level := range []string{"debgu", "warning", "", "trace"} {
		for _, args := range [][]string{{conf, "--log.level=" + level}, {"--dry-run", conf, "--log.level=" + level}} {
			out := runCLI(t, args...)
			if out.code != 2 || !strings.Contains(out.stderr, `is not a level; use debug, info, warn or error`) {
				t.Errorf("%v: exit=%d, want 2 naming the levels:\n%s", args, out.code, out.stderr)
			}
		}
	}
	for _, level := range []string{"debug", "INFO", "Warn", "error"} {
		if out := runCheckCLI(t, conf, "--log.level="+level); out.code != 0 {
			t.Errorf("--log.level=%s: exit=%d\n%s", level, out.code, out.stderr)
		}
	}
	// WARN is warn: the check's info lines are not logged, its warnings are.
	quiet := runCheckCLI(t, conf, "--log.level=WARN")
	if strings.Contains(quiet.stderr, `"level":"INFO"`) {
		t.Errorf("--log.level=WARN logged at info:\n%s", quiet.stderr)
	}
}

// --dry-run lists what each collector's request lets through, as it will be
// applied: its target lists and the statuses it decodes, normalised.
func TestDryRunReportsRequestPolicies(t *testing.T) {
	config := testutil.WriteIn(t, t.TempDir(), "config.yaml", `collectors:
  - name: guarded
    request:
      type: http
      allowed_targets: ["*.example.com"]
      denied_targets: [169.254.169.254]
      accept_status: ["2XX", 503]
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
  - name: open
    request: {type: http}
    transform: {type: regex}
    metrics: [{name: w, expression: 'w=(\d+)'}]
`)
	check := runCheckCLI(t, "--config.file="+config)
	policies, _ := check.result(t, "config").Details["request_policies"].(map[string]any)
	guarded, _ := policies["guarded"].(map[string]any)
	// A collector that sets none of them is listed with how it connects
	// alone.
	if check.code != 0 || len(policies) != 2 || !reflect.DeepEqual(policies["open"], map[string]any{"proxy": "environment"}) || !reflect.DeepEqual(guarded["accept_status"], []any{"2xx", "503"}) || !reflect.DeepEqual(guarded["denied_targets"], []any{"169.254.169.254"}) {
		t.Fatalf("exit=%d\n%s", check.code, check.stdout)
	}
}

// --dry-run lists, for each collector that took any, the keys it took from
// the defaults block of its file, in the order the block has them; the
// values themselves are the collector's, as request_policies shows them.
func TestDryRunReportsTheKeysTakenFromDefaults(t *testing.T) {
	config := testutil.WriteIn(t, t.TempDir(), "config.yaml", `defaults:
  request: {allowed_targets: ["*.example.com"]}
  limits: {max_metrics: 50}
collectors:
  - name: plain
    request: {type: http}
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
  - name: own
    request: {type: http, allowed_targets: [example.org]}
    limits: {max_metrics: 60}
    transform: {type: regex}
    metrics: [{name: w, expression: 'w=(\d+)'}]
`)
	check := runCheckCLI(t, "--config.file="+config)
	details := check.result(t, "config").Details
	taken, _ := details["collector_defaults"].(map[string]any)
	policies, _ := details["request_policies"].(map[string]any)
	plain, _ := policies["plain"].(map[string]any)
	if check.code != 0 || !reflect.DeepEqual(taken, map[string]any{"plain": []any{"request.allowed_targets", "limits.max_metrics"}}) || !reflect.DeepEqual(plain["allowed_targets"], []any{"*.example.com"}) {
		t.Fatalf("exit=%d\n%s", check.code, check.stdout)
	}
}

// --dry-run lists a collector's request.retry.statuses as retry_statuses,
// normalized, an empty list as [], and none for a collector that leaves it
// out, whose default set is no policy of its own; and it refuses an entry
// accept_status accepts whole, as startup does.
func TestDryRunReportsRetryStatuses(t *testing.T) {
	config := testutil.WriteFile(t, "config.yaml", `collectors:
  - name: starting
    request:
      type: http
      retry: {attempts: 2, statuses: [404, "5XX", 4.29e2]}
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
  - name: connections_only
    request:
      type: http
      retry: {attempts: 2, statuses: []}
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
  - name: default
    request:
      type: http
      retry: {attempts: 2}
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
`)
	check := runCheckCLI(t, "--config.file="+config)
	policies, _ := check.result(t, "config").Details["request_policies"].(map[string]any)
	starting, _ := policies["starting"].(map[string]any)
	connectionsOnly, _ := policies["connections_only"].(map[string]any)
	if check.code != 0 || !reflect.DeepEqual(policies["default"], map[string]any{"proxy": "environment"}) || !reflect.DeepEqual(starting["retry_statuses"], []any{"404", "5xx", "429"}) || !reflect.DeepEqual(connectionsOnly["retry_statuses"], []any{}) {
		t.Fatalf("exit=%d\n%s", check.code, check.stdout)
	}
	refused := testutil.WriteFile(t, "refused.yaml", "collectors:\n  - name: health\n    request:\n      type: http\n      accept_status: [2xx, 503]\n      retry: {attempts: 1, statuses: [503]}\n    transform: {type: regex}\n    metrics: [{name: v, expression: 'v=(\\d+)'}]\n")
	out := runCheckCLI(t, "--config.file="+refused)
	if result := out.result(t, "config"); out.code != 1 || len(result.Errors) != 1 || !strings.Contains(result.Errors[0], `collector "health" request.retry.statuses entry "503" is never retried: request.accept_status accepts it`) {
		t.Fatalf("exit=%d config=%+v", out.code, result)
	}
}

// --dry-run lists how each http and graphite collector connects: the Unix
// socket it sends its requests over, with no proxy beside it, or the proxy
// in force, its own proxy_url, the one its file's defaults give it, direct,
// or environment for one that names none and follows HTTP_PROXY,
// HTTPS_PROXY and NO_PROXY; and the files its proxy's credentials are read
// from, never what they hold, nor what the environment's proxy is. A
// collector of a type that takes no proxy is listed with none.
func TestDryRunReportsHowACollectorConnects(t *testing.T) {
	dir := t.TempDir()
	username, password := testutil.WriteIn(t, dir, "proxy-user", "proxy-user-secret"), testutil.WriteIn(t, dir, "proxy-password", "proxy-password-secret")
	t.Setenv("HTTPS_PROXY", "http://env-user:env-secret@env-proxy.example:3128")
	config := testutil.WriteIn(t, dir, "config.yaml", `collectors:
  - name: docker
    request: {type: http, unix_socket: /var/run/docker.sock}
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
  - name: proxied
    request:
      type: http
      proxy_url: http://proxy.example:3128
      proxy_basic_auth_file: {username: `+username+`, password: `+password+`}
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
  - name: direct
    request: {type: http, proxy_url: direct}
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
  - name: environment
    request: {type: http}
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
  - name: by_name
    request: {type: http, proxy_resolve: proxy}
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
collector_files: [`+testutil.WriteIn(t, dir, "defaulted.yaml", `defaults:
  request: {proxy_url: socks5://defaults-proxy.example:1080, proxy_resolve: exporter}
collectors:
  - name: defaulted
    request: {type: http}
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
`)+`]
`)
	check := runCheckCLI(t, "--config.file="+config)
	policies, _ := check.result(t, "config").Details["request_policies"].(map[string]any)
	want := map[string]any{
		"docker":      map[string]any{"unix_socket": "/var/run/docker.sock"},
		"proxied":     map[string]any{"proxy": "http://proxy.example:3128", "proxy_basic_auth_file": map[string]any{"username": username, "password": password}},
		"direct":      map[string]any{"proxy": "direct"},
		"environment": map[string]any{"proxy": "environment"},
		"by_name":     map[string]any{"proxy": "environment", "proxy_resolve": "proxy"},
		"defaulted":   map[string]any{"proxy": "socks5://defaults-proxy.example:1080", "proxy_resolve": "exporter"},
	}
	if check.code != 0 || !reflect.DeepEqual(policies, want) {
		t.Fatalf("exit=%d, request_policies %v, want %v\n%s", check.code, policies, want, check.stdout)
	}
	for _, secret := range []string{"proxy-user-secret", "proxy-password-secret", "env-secret", "env-user", "env-proxy"} {
		if strings.Contains(check.stdout, secret) {
			t.Errorf("the report shows %q:\n%s", secret, check.stdout)
		}
	}
}

// --dry-run lists a collector's request.retry.retry_after as retry_after,
// and nothing for a collector that leaves it off, which reads no
// Retry-After.
func TestDryRunReportsRetryAfter(t *testing.T) {
	config := testutil.WriteFile(t, "config.yaml", `collectors:
  - name: limited
    request:
      type: http
      retry: {attempts: 2, retry_after: true}
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
  - name: plain
    request:
      type: http
      retry: {attempts: 2, retry_after: false}
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
`)
	check := runCheckCLI(t, "--config.file="+config)
	policies, _ := check.result(t, "config").Details["request_policies"].(map[string]any)
	limited, _ := policies["limited"].(map[string]any)
	if check.code != 0 || !reflect.DeepEqual(policies["plain"], map[string]any{"proxy": "environment"}) || limited["retry_after"] != true {
		t.Fatalf("exit=%d\n%s", check.code, check.stdout)
	}
}

// --dry-run lists a collector's request.rate_limit as it will be applied,
// its burst filled in, and refuses one startup refuses, as startup words it.
func TestDryRunReportsTheRateLimit(t *testing.T) {
	limited := func(limit string) string {
		return testutil.WriteFile(t, "config.yaml", "collectors:\n  - name: legacy\n    request:\n      type: http\n      rate_limit: "+limit+"\n    transform: {type: regex}\n    metrics: [{name: v, expression: 'v=(\\d+)'}]\n")
	}
	check := runCheckCLI(t, "--config.file="+limited("{requests_per_second: 0.5}"))
	policies, _ := check.result(t, "config").Details["request_policies"].(map[string]any)
	policy, _ := policies["legacy"].(map[string]any)
	if want := map[string]any{"requests_per_second": 0.5, "burst": float64(1)}; check.code != 0 || !reflect.DeepEqual(policy["rate_limit"], want) {
		t.Fatalf("exit=%d\n%s", check.code, check.stdout)
	}
	out := runCheckCLI(t, "--config.file="+limited("{requests_per_second: 2, burst: 0}"))
	if result := out.result(t, "config"); out.code != 1 || len(result.Errors) != 1 || !strings.Contains(result.Errors[0], `collector "legacy" request.rate_limit.burst is 0`) {
		t.Fatalf("exit=%d config=%+v", out.code, result)
	}
}

// --dry-run lists a collector's request.pagination as it will be applied,
// its defaults filled in, max_pages among them, and refuses one startup
// refuses, as startup words it.
func TestDryRunReportsPagination(t *testing.T) {
	paged := func(pagination string) string {
		return testutil.WriteFile(t, "config.yaml", "collectors:\n  - name: paged\n    request:\n      type: http\n      pagination: "+pagination+"\n    transform: {type: jq}\n    metrics: [{name: v, expression: length}]\n")
	}
	check := runCheckCLI(t, "--config.file="+paged("{type: page, param: p, items: .}"))
	policies, _ := check.result(t, "config").Details["request_policies"].(map[string]any)
	policy, _ := policies["paged"].(map[string]any)
	if want := map[string]any{"type": "page", "param": "p", "items": ".", "start": float64(1), "max_pages": float64(10)}; check.code != 0 || !reflect.DeepEqual(policy["pagination"], want) {
		t.Fatalf("exit=%d\n%s", check.code, check.stdout)
	}
	out := runCheckCLI(t, "--config.file="+paged("{type: page, items: .}"))
	if result := out.result(t, "config"); out.code != 1 || len(result.Errors) != 1 || !strings.Contains(result.Errors[0], `collector "paged" request.pagination.param is required with type page`) {
		t.Fatalf("exit=%d config=%+v", out.code, result)
	}
}

// --dry-run lists a collector's request.login as it will be applied, its
// header and prefix filled in, the files its secrets are read from and
// never what they hold, and a field whose name reads as a credential's
// without its value; a missing secret file is a warning, and a login
// startup refuses fails the check, as startup words it.
func TestDryRunReportsALogin(t *testing.T) {
	password := testutil.WriteFile(t, "password", "dry-run-secret")
	logging := func(login string) string {
		return testutil.WriteFile(t, "config.yaml", "collectors:\n  - name: api\n    request:\n      type: http\n      login: "+login+"\n    transform: {type: regex}\n    metrics: [{name: v, expression: 'v=(\\d+)'}]\n")
	}
	check := runCheckCLI(t, "--config.file="+logging("{type: json, url: /login, token: .t, fields: {tenant: acme, api_key: inline-key}, field_files: {password: "+password+", user: /nonexistent/user}}"))
	policies, _ := check.result(t, "config").Details["request_policies"].(map[string]any)
	policy, _ := policies["api"].(map[string]any)
	want := map[string]any{"type": "json", "url": "/login", "token": ".t", "header": "Authorization", "prefix": "Bearer ",
		"fields": map[string]any{"tenant": "acme", "api_key": "<redacted>"}, "field_files": map[string]any{"password": password, "user": "/nonexistent/user"}}
	if check.code != 0 || !reflect.DeepEqual(policy["login"], want) {
		t.Fatalf("exit=%d, login %v\n%s", check.code, policy["login"], check.stdout)
	}
	if strings.Contains(check.stdout, "dry-run-secret") || strings.Contains(check.stdout, "inline-key") {
		t.Errorf("the report holds a secret:\n%s", check.stdout)
	}
	if warnings, _ := check.result(t, "config").Details["warnings"].([]any); len(warnings) != 1 || !strings.Contains(fmt.Sprint(warnings[0]), `collector "api" request.login.field_files.user`) {
		t.Errorf("warnings %v, want the missing user file", warnings)
	}
	out := runCheckCLI(t, "--config.file="+logging("{type: json, url: /login, field_files: {password: "+password+"}}"))
	if result := out.result(t, "config"); out.code != 1 || len(result.Errors) != 1 || !strings.Contains(result.Errors[0], `collector "api" request.login sets 0 of token, token_header and token_cookie`) {
		t.Fatalf("exit=%d config=%+v", out.code, result)
	}
}

// --dry-run lists a steps login with its values and what each step sends
// masked as a json login's fields are, an OAuth 1.0a secret written in a
// step withheld and one named as a value shown, as the name it is; a
// keep_file whose directory is not there is a warning.
func TestDryRunReportsAStepsLogin(t *testing.T) {
	password := testutil.WriteFile(t, "password", "dry-run-secret")
	config := testutil.WriteFile(t, "config.yaml", `collectors:
  - name: api
    request:
      type: http
      login:
        type: steps
        values: {user: me, api_key: inline-key}
        secret_files: {password: `+password+`}
        steps:
          - url: https://sso.example/signin
            headers: {X-Api-Key: header-key, User-Agent: probe}
            form: {user: "{{login.user}}", password: "{{login.password}}"}
            oauth1: {consumer_key: ck, consumer_secret: written-secret}
            extract: {ticket: {regex: 't=(\w+)'}}
          - url: https://sso.example/token
            oauth1: {consumer_key: ck, consumer_secret: "{{login.password}}"}
            extract: {tok: {json: .t}}
        token: tok
        keep_file: /nonexistent-dir/keep.json
    transform: {type: regex}
    metrics: [{name: v, expression: 'v=(\d+)'}]
`)
	check := runCheckCLI(t, "--config.file="+config)
	for _, secret := range []string{"dry-run-secret", "inline-key", "header-key", "written-secret"} {
		if strings.Contains(check.stdout, secret) {
			t.Errorf("the report holds %s:\n%s", secret, check.stdout)
		}
	}
	policies, _ := check.result(t, "config").Details["request_policies"].(map[string]any)
	login, _ := policies["api"].(map[string]any)["login"].(map[string]any)
	steps, _ := login["steps"].([]any)
	if check.code != 0 || len(steps) != 2 || !reflect.DeepEqual(login["values"], map[string]any{"user": "me", "api_key": "<redacted>"}) {
		t.Fatalf("exit=%d, login %v", check.code, login)
	}
	first, _ := steps[0].(map[string]any)
	second, _ := steps[1].(map[string]any)
	if !reflect.DeepEqual(first["form"], map[string]any{"user": "{{login.user}}", "password": "<redacted>"}) ||
		!reflect.DeepEqual(first["headers"], map[string]any{"X-Api-Key": "<redacted>", "User-Agent": "probe"}) ||
		first["oauth1"].(map[string]any)["consumer_secret"] != "<redacted>" ||
		second["oauth1"].(map[string]any)["consumer_secret"] != "{{login.password}}" {
		t.Fatalf("steps %v", steps)
	}
	if warnings, _ := check.result(t, "config").Details["warnings"].([]any); len(warnings) != 1 || !strings.Contains(fmt.Sprint(warnings[0]), `collector "api" request.login.keep_file /nonexistent-dir/keep.json`) {
		t.Errorf("warnings %v, want the keep_file's missing directory", warnings)
	}
}

// --dry-run takes a status of request.accept_status written as a number with
// a point, an exponent or in hex, as startup does and as the schema an editor
// checks the file against does, and lists it as the status it is; a number
// that is no status still fails it, naming the collector and the entry.
func TestDryRunTakesAStatusWrittenAsANumberOfAnySpelling(t *testing.T) {
	accepting := func(list string) string {
		return testutil.WriteFile(t, "config.yaml", "collectors:\n  - name: tolerant\n    request:\n      type: http\n      accept_status: ["+list+"]\n    transform: {type: regex}\n    metrics: [{name: v, expression: 'v=(\\d+)'}]\n")
	}
	check := runCheckCLI(t, "--config.file="+accepting("503.0, 4.04e2, 0x1F4, 2xx"))
	policies, _ := check.result(t, "config").Details["request_policies"].(map[string]any)
	tolerant, _ := policies["tolerant"].(map[string]any)
	if check.code != 0 || !reflect.DeepEqual(tolerant["accept_status"], []any{"503", "404", "500", "2xx"}) {
		t.Fatalf("exit=%d\n%s", check.code, check.stdout)
	}
	out := runCheckCLI(t, "--config.file="+accepting("503.5"))
	if result := out.result(t, "config"); out.code != 1 || result.Status != checkFailed || len(result.Errors) != 1 || !strings.Contains(result.Errors[0], `collector "tolerant" request.accept_status entry "503.5" is not an HTTP status from 100 to 599 written with its three digits, such as 503, or a class such as 2xx`) {
		t.Fatalf("accept_status: [503.5]: exit=%d config=%+v", out.code, result)
	}
}

// --dry-run and startup refuse alike a label whose expression is nothing but
// blanks, beside a value and without one: a csv collector with such a label
// passed the dry run and started, and read the column of that name where the
// label was meant to be the constant. The report names the collector, the
// metric and the label of each, as an error of its own.
func TestDryRunReportsALabelExpressionOfBlanks(t *testing.T) {
	config := testutil.WriteFile(t, "config.yaml", `collectors:
  - name: racks
    request:
      type: http
    transform:
      type: csv
    metrics:
      - name: cpu
        expression: cpu
        labels:
          - name: site
            value: x
            expression: "  "
      - name: memory
        expression: memory
        labels:
          - name: zone
            expression: " "
`)
	check := runCheckCLI(t, "--config.file="+config)
	result := check.result(t, "config")
	if check.code != 1 || result.Status != checkFailed || len(result.Errors) != 2 ||
		!strings.HasSuffix(result.Errors[0], `collector "racks" metric "cpu" label "site" expression "  " is nothing but blanks; write the expression that reads the label from the response, or leave expression out and set value for a constant`) ||
		!strings.HasSuffix(result.Errors[1], `collector "racks" metric "memory" label "zone" expression " " is nothing but blanks; write the expression that reads the label from the response, or leave expression out and set value for a constant`) {
		t.Fatalf("exit=%d config=%+v", check.code, result)
	}
	if start := runCLI(t, "--config.file="+config); start.code != 1 || !strings.Contains(start.stderr, `label \"site\" expression \"  \" is nothing but blanks`) {
		t.Fatalf("startup exit=%d\n%s", start.code, start.stderr)
	}
}

// --web.debug takes off, edit or full, in any case, and nothing else, which
// is a command-line error before --dry-run.
func TestTheDebugLevelIsACommandLineChoice(t *testing.T) {
	for _, level := range []string{"off", "edit", "full", "FULL"} {
		out := runCLI(t, "--dry-run", "--config.file=configs/config.example.yaml", "--web.debug="+level)
		if out.code == 2 || strings.Contains(out.stderr, "web.debug") {
			t.Errorf("--web.debug=%s: exit=%d stderr=%s", level, out.code, out.stderr)
		}
	}
	for _, args := range [][]string{{"--web.debug=on"}, {"--dry-run", "--config.file=configs/config.example.yaml", "--web.debug=true"}, {"--web.debug="}} {
		out := runCLI(t, args...)
		if out.code != 2 || !strings.Contains(out.stderr, "is not a level; use off, edit or full") || out.stdout != "" {
			t.Errorf("%v: exit=%d stderr=%s stdout=%s", args, out.code, out.stderr, out.stdout)
		}
	}
}

// The level is the server's: off serves no debug tools, edit serves them
// and refuses a debug probe, and full serves both.
func TestTheDebugLevelReachesTheServer(t *testing.T) {
	get := func(p *exporterProcess, path string) int {
		resp, err := http.Get("http://" + p.address + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	for level, want := range map[string][2]int{
		"":     {http.StatusNotFound, http.StatusForbidden},
		"edit": {http.StatusMethodNotAllowed, http.StatusForbidden},
		"full": {http.StatusMethodNotAllowed, http.StatusBadRequest},
	} {
		var args []string
		if level != "" {
			args = append(args, "--web.debug="+level)
		}
		p := startHeldExporter(t, args...)
		// A debug probe of a collector that does not exist is refused 400
		// when debug probes are served, and 403 when they are not.
		if page, probe := get(p, "/debug/run"), get(p, "/probe?collector=nobody&debug=true"); page != want[0] || probe != want[1] {
			t.Errorf("--web.debug=%s: the debug tools %d, the debug probe %d, want %v", level, page, probe, want)
		}
		_ = p.cmd.Process.Kill()
	}
}

// --web.debug.dangerous is a command-line error below --web.debug=full, at
// a start and with --dry-run alike; at full the exporter starts and warns,
// at warn, of what it lets the Collectors page's playground do.
func TestTheDangerousDebugModeNeedsFullAndIsWarnedOf(t *testing.T) {
	for _, args := range [][]string{
		{"--web.debug.dangerous"},
		{"--web.debug=edit", "--web.debug.dangerous"},
		{"--dry-run", "--config.file=configs/config.example.yaml", "--web.debug=edit", "--web.debug.dangerous=true"},
	} {
		out := runCLI(t, args...)
		if out.code != 2 || !strings.Contains(out.stderr, "--web.debug.dangerous needs --web.debug=full") || out.stdout != "" {
			t.Errorf("%v: exit=%d stderr=%s stdout=%s", args, out.code, out.stderr, out.stdout)
		}
	}
	p := startHeldExporter(t, "--web.debug=full", "--web.debug.dangerous")
	defer func() { _ = p.cmd.Process.Kill() }()
	resp, err := http.Get("http://" + p.address + "/collectors")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	warned := false
	for _, line := range strings.Split(p.logs.String(), "\n") {
		if strings.Contains(line, `"level":"WARN"`) && strings.Contains(line, `"msg":"--web.debug.dangerous is on: the Collectors page's playground runs Python and reads the server's files with the exporter's permissions`) {
			warned = true
		}
	}
	if !warned || resp.StatusCode != http.StatusOK {
		t.Errorf("/collectors %d; the exporter did not warn of dangerous mode:\n%s", resp.StatusCode, p.logs.String())
	}
}

// --dry-run lists a chain as it will be made: each request in order, its
// defaults filled in, with the values it reads and those it sends; and
// refuses one startup refuses, as startup words it.
func TestDryRunReportsAChain(t *testing.T) {
	chained := func(then string) string {
		return testutil.WriteFile(t, "config.yaml", "collectors:\n  - name: chained\n    request:\n      type: http\n      path: /api/json\n      extract: {jobs: {json: '[.jobs[].name]'}}\n      then: "+then+"\n    answer: all\n    transform: {type: jq}\n    metrics: [{name: v, expression: length}]\n")
	}
	check := runCheckCLI(t, "--config.file="+chained("[{name: last_build, for_each: jobs, path: '/job/{{each}}', forwarded_headers: false}]"))
	policies, _ := check.result(t, "config").Details["request_policies"].(map[string]any)
	policy, _ := policies["chained"].(map[string]any)
	want := map[string]any{"answer": "all", "steps": []any{
		map[string]any{"name": "first", "method": "GET", "path": "/api/json", "reads": []any{"jobs"}},
		map[string]any{"name": "last_build", "method": "GET", "path": "/job/{{each}}", "for_each": "jobs", "concurrency": float64(4), "max_items": float64(100), "on_item_error": "fail", "forwarded_headers": false, "sends": []any{"jobs"}},
	}}
	if check.code != 0 || !reflect.DeepEqual(policy["chain"], want) {
		t.Fatalf("exit=%d\n%s", check.code, check.stdout)
	}
	out := runCheckCLI(t, "--config.file="+chained("[{name: last_build, path: '/job/{{each}}'}]"))
	if result := out.result(t, "config"); out.code != 1 || len(result.Errors) != 1 || !strings.Contains(result.Errors[0], "sends {{each}}, which only a fan-out step has") {
		t.Fatalf("exit=%d config=%+v", out.code, result)
	}
}

// A dry run of a static target file of discovered_targets names its
// entries, each checked at a sample address, beside the targets it writes;
// an entry its collector refuses fails the check.
func TestCheckNamesTheDiscoveredTargetsEntries(t *testing.T) {
	conf := "--config.file=" + testutil.WriteFile(t, "config.yaml", testutil.MinimalConfig)
	entries := "interval: 1m\ndiscovered_targets:\n  - name: node\n    collector: demo\n    target_template: http://{{address}}/m\n    discovery:\n      - dns_sd: {names: [_m._tcp.a.test]}\n"
	run := runCheckCLI(t, conf, "--static-targets-file="+testutil.WriteFile(t, "targets.yaml", entries))
	details := run.result(t, "static_targets").Details
	if run.code != 0 || fmt.Sprint(details["discovered_targets"]) != "[node]" || fmt.Sprint(details["targets"]) != "[]" {
		t.Fatalf("exit=%d\n%s", run.code, run.stdout)
	}
	bare := strings.Replace(entries, "    target_template: http://{{address}}/m\n", "", 1)
	if run := runCheckCLI(t, conf, "--static-targets-file="+testutil.WriteFile(t, "targets.yaml", bare)); run.code != 1 || !strings.Contains(strings.Join(run.result(t, "static_targets").Errors, " "), "checked with the address 192.0.2.1:9100") {
		t.Fatalf("an entry the collector refuses: exit=%d\n%s", run.code, run.stdout)
	}
}
