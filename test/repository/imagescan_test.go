package repository

import (
	"slices"
	"testing"
)

// The whole image is scanned for known vulnerabilities, its Debian and
// Python packages as well as its Go modules (.github/actions/image-scan),
// with one policy and three strictnesses (docs/RELEASING.md, Vulnerability
// scanning of the image): CI's image job reports and fails nothing, the
// release fails on a fixable critical vulnerability before anything is
// pushed, and the weekly scan of the published image fails on one too.
func TestTheImageIsScannedWhereThePolicySays(t *testing.T) {
	scans := func(path, job string) []map[string]any {
		t.Helper()
		var found []map[string]any
		for _, step := range workflowDocumentSteps(t, path, job) {
			if step["uses"] == "./.github/actions/image-scan" {
				found = append(found, step)
			}
		}
		if len(found) != 1 {
			t.Fatalf("%s's job %s scans the image %d times, not once", path, job, len(found))
		}
		return found
	}
	for _, c := range []struct{ path, job, enforce string }{
		{".github/workflows/ci.yml", "image", "false"},
		{".github/workflows/release.yml", "release", "true"},
		{".github/workflows/image-scan.yml", "scan", "true"},
	} {
		step := scans(c.path, c.job)[0]
		with, _ := step["with"].(map[string]any)
		if with["enforce"] != c.enforce {
			t.Errorf("%s's scan has enforce %v, not %q", c.path, with["enforce"], c.enforce)
		}
		if with["image"] == nil || with["image"] == "" {
			t.Errorf("%s's scan names no image", c.path)
		}
	}
	// The release scans before it pushes: a scan after the push would
	// fail with the image already out.
	release := workflowDocumentSteps(t, ".github/workflows/release.yml", "release")
	scan := slices.IndexFunc(release, func(step map[string]any) bool { return step["uses"] == "./.github/actions/image-scan" })
	push := slices.IndexFunc(release, func(step map[string]any) bool { return step["name"] == "Push container image" })
	if push < 0 || scan > push {
		t.Error("release.yml scans the image after it pushes it, or never pushes")
	}
	// The weekly scan runs on a schedule: an advisory is published against
	// an image that has not changed.
	on, _ := workflowDocument(t, ".github/workflows/image-scan.yml")["on"].(map[string]any)
	if _, ok := on["schedule"]; !ok {
		t.Error("image-scan.yml no longer runs on a schedule")
	}
}

// workflowDocumentSteps returns a job's steps as the workflow writes them,
// a local action's step as the one step that uses it.
func workflowDocumentSteps(t *testing.T, path, job string) []map[string]any {
	t.Helper()
	jobs, _ := workflowDocument(t, path)["jobs"].(map[string]any)
	definition, _ := jobs[job].(map[string]any)
	raw, _ := definition["steps"].([]any)
	var steps []map[string]any
	for _, step := range raw {
		if step, ok := step.(map[string]any); ok {
			steps = append(steps, step)
		}
	}
	return steps
}
