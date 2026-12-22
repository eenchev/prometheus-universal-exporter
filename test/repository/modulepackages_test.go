package repository

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// modulePackages are the lines `go list` gives for ./..., with args before
// the pattern (such as -f and a template), but for the packages under a
// directory whose name begins with zz_: a throwaway folder in a checkout,
// as .gitignore has it, which no test of the repository's should fail on.
func modulePackages(t *testing.T, args ...string) []string {
	t.Helper()
	out, err := exec.Command("go", append(append([]string{"list"}, args...), "./...")...).Output()
	if err != nil {
		t.Fatalf("go list %v ./...: %v", args, err)
	}
	var lines []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if line != "" && !strings.Contains(line, "/zz_") {
			lines = append(lines, line)
		}
	}
	return lines
}

// A throwaway folder, zz_ and anything, is passed over by the tests that
// list the module's packages, by the sides of CI, by git and by the lint, so a checkout with
// one passes the repository's checks: a package in it, documented nowhere
// and not gofmt-ed, is in what go list finds and not in modulePackages.
func TestAThrowawayFolderIsPassedOver(t *testing.T) {
	dir, err := os.MkdirTemp(".", "zz_throwaway")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte("package  p\nfunc  F( ) {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(dir)
	all, err := exec.Command("go", "list", "./...").Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(all), "/"+name) {
		t.Fatalf("go list does not find %s, so the case is not the one meant:\n%s", name, all)
	}
	for _, pkg := range modulePackages(t) {
		if strings.Contains(pkg, "/"+name) {
			t.Errorf("modulePackages has %s", pkg)
		}
	}
	for _, side := range ciSides {
		for _, pkg := range ciSidePackages(t, side) {
			if strings.Contains(pkg, "/"+name) {
				t.Errorf("tools/ci-packages.sh puts %s on the %s side", pkg, side)
			}
		}
	}
	gitignore := read(t, ".gitignore")
	lint := read(t, ".golangci.yml")
	if !strings.Contains(gitignore, "\nzz_*/\n") || strings.Count(lint, "      - (^|/)zz_\n") != 2 {
		t.Errorf(".gitignore or .golangci.yml no longer passes over zz_ folders, for both the linters and the formatters")
	}
}
