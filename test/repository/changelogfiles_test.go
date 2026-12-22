package repository

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Each pull request writes its changelog lines to a file of its own under
// changelog.d, and a release combines them into CHANGELOG.md and deletes them
// with tools/changelog.py. These tests hold the repository's files to what the
// tool can combine, and the tool to what it writes, deletes and refuses.

// changelogRun runs tools/changelog.py in a directory and returns its output
// and whether it succeeded.
func changelogRun(t *testing.T, dir string, args ...string) (string, bool) {
	t.Helper()
	tool, err := filepath.Abs(changelogTool)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", append([]string{tool}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

// changelogTree writes files into a new directory, beside a changelog of one
// release of each component and a chart that deploys exporter 1.1.0.
func changelogTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	all := map[string]string{
		changelogPath:           "# Changelog\n\nintro\n\n## chart 1.0.0\n\n### What changed for you\n\n- Deploys exporter 1.0.0: read it.\n\n## exporter 1.0.0\n\n### What changed for you\n\n- old\n",
		"changelog.d/README.md": "# Changelog files\n",
		"charts/prometheus-universal-exporter/Chart.yaml": "version: 1.1.0\nappVersion: \"1.1.0\"\n",
	}
	maps.Copy(all, files)
	for name, text := range all {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestTheChangelogFilesCanBeCombined(t *testing.T) {
	if out, ok := changelogRun(t, ".", "check"); !ok {
		t.Error(out)
	}
}

// A release writes its component's files into its section, deletes them and
// leaves the other component's; run again, it adds what was merged since.
func TestAReleaseCombinesAndDeletesItsChangelogFiles(t *testing.T) {
	dir := changelogTree(t, map[string]string{
		"changelog.d/exporter/b.md": "### New\n\n- b new\n  on two lines\n\n### Fixed\n\n- b fixed\n",
		"changelog.d/exporter/a.md": "### Fixed\n\n- a fixed:\n  - nested\n",
		"changelog.d/chart/c.md":    "### What changed for you\n\n- c changed\n",
	})
	run := func(want bool, args ...string) {
		t.Helper()
		if out, ok := changelogRun(t, dir, args...); ok != want {
			t.Fatalf("%q: succeeded %t, want %t: %s", args, ok, want, out)
		}
	}
	holds := func(want string) {
		t.Helper()
		text, err := os.ReadFile(filepath.Join(dir, changelogPath))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(text), want) {
			t.Fatalf("the changelog is\n%s\nwant it to begin with\n%s", text, want)
		}
		if problems := changelogProblems(string(text)); len(problems) > 0 {
			t.Fatalf("the changelog is refused: %q", problems)
		}
	}
	const intro = "# Changelog\n\nintro\n\n"
	const fixed = "### Fixed\n\n- a fixed:\n  - nested\n- b fixed\n"

	run(false, "combined", "exporter")
	run(true, "release", "exporter", "1.1.0")
	holds(intro + "## exporter 1.1.0\n\n### What changed for you\n\n- Nothing; you can upgrade without changes.\n\n### New\n\n- b new\n  on two lines\n\n" + fixed + "\n## chart 1.0.0\n")
	run(true, "combined", "exporter")
	run(false, "combined", "chart")

	run(true, "release", "chart", "1.1.0")
	chart := "## chart 1.1.0\n\n### What changed for you\n\n- Deploys exporter 1.1.0: read its `### What changed for you` before\n  upgrading.\n- c changed\n\n"
	holds(intro + chart + "## exporter 1.1.0\n")
	run(true, "combined", "chart")
	if left, _ := filepath.Glob(filepath.Join(dir, "changelog.d", "*", "*")); len(left) > 0 {
		t.Errorf("the releases left %q", left)
	}

	late := filepath.Join(dir, "changelog.d", "exporter", "late.md")
	if err := os.WriteFile(late, []byte("### What changed for you\n\n- late\n\n### Fixed\n\n- late fixed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(true, "release", "exporter", "1.1.0")
	holds(intro + chart + "## exporter 1.1.0\n\n### What changed for you\n\n- late\n\n### New\n\n- b new\n  on two lines\n\n" + fixed + "- late fixed\n\n## chart 1.0.0\n")
	run(true, "combined", "exporter")

	// A chart whose exporter an earlier one deployed does not say so again.
	run(true, "release", "chart", "1.1.1")
	holds(intro + "## chart 1.1.1\n\n### What changed for you\n\n- Nothing; you can upgrade without changes.\n\n" + chart)
	run(false, "release", "exporter", "1.0.9")
}

// A file a release could not combine is refused, and a release that meets one
// changes nothing.
func TestTheChangelogFilesCheckRefusesWhatCannotBeCombined(t *testing.T) {
	for name, file := range map[string]struct{ path, text string }{
		"outside a component":  {"changelog.d/a.md", "### New\n\n- a\n"},
		"another component":    {"changelog.d/allocator/a.md", "### New\n\n- a\n"},
		"another extension":    {"changelog.d/exporter/a.txt", "### New\n\n- a\n"},
		"empty":                {"changelog.d/exporter/a.md", ""},
		"no subsection":        {"changelog.d/exporter/a.md", "- a\n"},
		"another subsection":   {"changelog.d/exporter/a.md", "### Security\n\n- a\n"},
		"a release's heading":  {"changelog.d/exporter/a.md", "## Unreleased\n\n### New\n\n- a\n"},
		"out of order":         {"changelog.d/exporter/a.md", "### Fixed\n\n- a\n\n### New\n\n- b\n"},
		"a subsection twice":   {"changelog.d/exporter/a.md", "### New\n\n- a\n\n### New\n\n- b\n"},
		"an empty subsection":  {"changelog.d/exporter/a.md", "### New\n\n### Fixed\n\n- a\n"},
		"text outside a list":  {"changelog.d/exporter/a.md", "### New\n\ntext\n"},
		"a merge's marker":     {"changelog.d/exporter/a.md", "### New\n\n- a\n=======\n"},
		"nothing, written out": {"changelog.d/chart/a.md", "### What changed for you\n\n- Nothing; you can upgrade without changes.\n"},
	} {
		dir := changelogTree(t, map[string]string{file.path: file.text})
		before := read(t, filepath.Join(dir, changelogPath))
		for _, args := range [][]string{{"check"}, {"release", "exporter", "1.1.0"}} {
			if out, ok := changelogRun(t, dir, args...); ok || !strings.Contains(out, file.path) && !strings.Contains(out, filepath.Dir(file.path)+":") {
				t.Errorf("%s: %q succeeded %t and said %q, want it refused by its path or its directory's", name, args, ok, out)
			}
		}
		if read(t, filepath.Join(dir, changelogPath)) != before {
			t.Errorf("%s: the refused release changed the changelog", name)
		}
		if _, err := os.Stat(filepath.Join(dir, file.path)); err != nil {
			t.Errorf("%s: the refused release deleted the file: %v", name, err)
		}
	}
}
