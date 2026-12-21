package repository

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The chart README names the oldest helm the chart supports, and CI checks
// the chart with it beside the pinned one (tools/helm-minimum.py): the
// Makefile's HELM_MINIMUM_VERSION is that helm, the README names its release
// line, and ci.yml's test job installs and runs it under the chart steps'
// condition, so a prerequisite the README states is one CI tests.
func TestTheChartsMinimumHelmIsTheOneCITests(t *testing.T) {
	makefile, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^HELM_MINIMUM_VERSION[ \t]*:?=[ \t]*v([0-9]+)\.([0-9]+)\.[0-9]+$`).FindSubmatch(makefile)
	if match == nil {
		t.Fatal("the Makefile no longer pins HELM_MINIMUM_VERSION as vMAJOR.MINOR.PATCH")
	}
	line := string(match[1]) + "." + string(match[2])
	for _, want := range []string{
		`go install -ldflags "-X helm.sh/helm/v` + string(match[1]) + `/internal/version.version=$(HELM_MINIMUM_VERSION)" helm.sh/helm/v` + string(match[1]) + `/cmd/helm@$(HELM_MINIMUM_VERSION)`,
		"\nhelm-test-minimum: helm-version helm-minimum-install\n\tpython3 tools/helm-minimum.py $(CURDIR)/bin/helm-minimum/helm\n",
	} {
		if !strings.Contains(string(makefile), want) {
			t.Errorf("the Makefile no longer contains %q", want)
		}
	}
	readme, err := os.ReadFile(chartDir + "README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "* Helm "+line+" or later") {
		t.Errorf("the chart README's prerequisites do not name Helm %s or later, the minimum the Makefile pins and CI tests", line)
	}
	steps := workflowSteps(t, ".github/workflows/ci.yml")["test"]
	index := stepIndex(steps, "make helm-test-minimum")
	if index < 0 {
		t.Fatal("ci.yml's job test no longer checks the chart with the minimum helm (make helm-test-minimum)")
	}
	if steps[index]["if"] != chartStepCondition {
		t.Errorf("ci.yml checks the chart with the minimum helm under %v, not the chart steps' condition %q", steps[index]["if"], chartStepCondition)
	}
}
