//go:build !select_request_types || request_type_http

package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"gopkg.in/yaml.v3"
)

// What the manager does for an exporter in allocator mode
// (allocatormode.go): starting with nothing in force, a static target file
// that may be absent, checking a bundle where it was written, and replacing
// the files in force under the reload lock.

// A manager made to await its configuration holds an empty one, reports no
// reload status, and stays awaiting through a reload that is refused, here
// for files not there yet; the first reload that puts a configuration in
// force ends it. A manager made with a configuration never awaits.
func TestAnAwaitingManagerHoldsAnEmptyConfigurationUntilOneIsPutInForce(t *testing.T) {
	dir := t.TempDir()
	configPath, targetsPath := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "static-targets.yaml")
	m := NewAwaitingManager(configPath, testutil.QuietLogger(t))
	m.SetTargets(targetsPath, nil)
	m.AllowAbsentTargets()
	if cfg := m.Get(); !m.Awaiting() || cfg == nil || len(cfg.Collectors) != 0 || m.StaticTargets() != nil || len(m.ReloadMetrics()) != 0 {
		t.Fatalf("awaiting=%v config=%v targets=%v metrics=%v", m.Awaiting(), cfg, m.StaticTargets(), m.ReloadMetrics())
	}
	if err := m.Reload(ReloadTriggerSignal); err == nil || !m.Awaiting() {
		t.Fatalf("a reload without files: %v, awaiting=%v", err, m.Awaiting())
	}
	testutil.WriteIn(t, dir, "config.yaml", oneCollector)
	if err := m.Reload("allocator"); err != nil {
		t.Fatal(err)
	}
	if m.Awaiting() || len(m.Get().Collectors) != 1 || len(m.StaticTargets()) != 0 {
		t.Fatalf("after the first reload: awaiting=%v collectors=%d targets=%d", m.Awaiting(), len(m.Get().Collectors), len(m.StaticTargets()))
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if NewManager(cfg, configPath, testutil.QuietLogger(t)).Awaiting() {
		t.Error("a manager made with a configuration awaits")
	}
}

// With AllowAbsentTargets, a static target file that is gone is a file
// without targets: the reload puts none in force where it would otherwise be
// refused, and the file back puts its targets in force again.
func TestAnAbsentTargetFileIsNoTargetsWhenAllowed(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		p := newPair(t, oneCollector, oneTarget)
		if allowed {
			p.manager.AllowAbsentTargets()
		}
		if err := os.Remove(p.targetsAt); err != nil {
			t.Fatal(err)
		}
		err := p.manager.Reload("allocator")
		if !allowed {
			if err == nil || len(p.manager.StaticTargets()) != 1 {
				t.Fatalf("not allowed: %v, %d targets in force", err, len(p.manager.StaticTargets()))
			}
			continue
		}
		if err != nil || p.manager.StaticTargetFile() == nil || len(p.manager.StaticTargets()) != 0 {
			t.Fatalf("allowed: %v, %d targets in force", err, len(p.manager.StaticTargets()))
		}
		p.write(t, p.targetsAt, oneTarget)
		if err := p.manager.Reload("allocator"); err != nil || len(p.manager.StaticTargets()) != 1 {
			t.Fatalf("the file back: %v, %d targets in force", err, len(p.manager.StaticTargets()))
		}
	}
}

// CheckReplacement refuses what the reload would refuse of the files, the
// configuration on its own or the pair together, and lets an absent target
// file through; it puts nothing in force and records nothing.
func TestCheckReplacementChecksThePairWithoutPuttingItInForce(t *testing.T) {
	p := newPair(t, oneCollector, oneTarget)
	staged := t.TempDir()
	write := func(name, body string) string { return testutil.WriteIn(t, staged, name, body) }
	before, file := p.manager.InForce()
	metrics := len(p.manager.ReloadMetrics())
	if err := p.manager.CheckReplacement(write("config.yaml", twoCollectors), write("targets.yaml", twoTargets)); err != nil {
		t.Fatalf("a good pair: %v", err)
	}
	if err := p.manager.CheckReplacement(filepath.Join(staged, "config.yaml"), filepath.Join(staged, "absent.yaml")); err != nil {
		t.Fatalf("without a target file: %v", err)
	}
	if err := p.manager.CheckReplacement(write("bad.yaml", "collectors: []\n"), filepath.Join(staged, "absent.yaml")); err == nil {
		t.Fatal("a configuration without collectors was let through")
	}
	err := p.manager.CheckReplacement(write("one.yaml", oneCollector), filepath.Join(staged, "targets.yaml"))
	if err == nil || !strings.Contains(err.Error(), "static target file "+filepath.Join(staged, "targets.yaml")) || !strings.Contains(err.Error(), `unknown collector "b"`) {
		t.Fatalf("targets naming a collector the configuration lacks: %v", err)
	}
	if err := p.manager.CheckReplacement(filepath.Join(staged, "one.yaml"), write("empty.yaml", "interval: 1m\ntargets: []\n")); err == nil {
		t.Fatal("a target file without targets was let through")
	}
	if after, afterFile := p.manager.InForce(); after != before || afterFile != file || len(p.manager.ReloadMetrics()) != metrics {
		t.Fatal("the check changed what is in force or the reload status")
	}
	if s, f := p.reloads(reloadFileConfig); s != 0 || f != 0 {
		t.Fatalf("the check was counted as a reload: %d %d", s, f)
	}
}

// ReloadReplacing replaces the files under the reload lock, so no reload
// reads them half replaced, and reloads what it put in place. When the
// reload is refused the files are restored and reloaded, the pair in force
// is again the old one, and the refusal is returned; when the replacement
// fails, nothing is reloaded.
func TestReloadReplacingReplacesTheFilesUnderTheReloadLock(t *testing.T) {
	p := newPair(t, oneCollector, oneTarget)
	var lockedDuringReplace bool
	err := p.manager.ReloadReplacing("allocator", "", func() (func() error, error) {
		lockedDuringReplace = !p.manager.reloadMu.TryLock()
		if !lockedDuringReplace {
			p.manager.reloadMu.Unlock()
		}
		p.write(t, p.configPath, twoCollectors)
		p.write(t, p.targetsAt, twoTargets)
		return nil, nil
	})
	if err != nil || !lockedDuringReplace {
		t.Fatalf("replace: %v, under the lock: %v", err, lockedDuringReplace)
	}
	if len(p.manager.Get().Collectors) != 2 || len(p.manager.StaticTargets()) != 2 {
		t.Fatal("the files put in place were not reloaded")
	}
	var restored bool
	err = p.manager.ReloadReplacing("allocator", "", func() (func() error, error) {
		p.write(t, p.configPath, oneCollector)
		return func() error {
			restored = true
			p.write(t, p.configPath, twoCollectors)
			return nil
		}, nil
	})
	if err == nil || !restored || !strings.Contains(err.Error(), `unknown collector "b"`) {
		t.Fatalf("a refused replacement: %v, restored: %v", err, restored)
	}
	if cfg, f := p.manager.InForce(); len(cfg.Collectors) != 2 || len(f.Targets) != 2 {
		t.Fatalf("after the restore: %d collectors, %d targets", len(cfg.Collectors), len(f.Targets))
	}
	before, _ := p.manager.InForce()
	failed := errors.New("the disk is full")
	if err := p.manager.ReloadReplacing("allocator", "", func() (func() error, error) { return nil, failed }); !errors.Is(err, failed) {
		t.Fatalf("a failed replacement: %v", err)
	}
	if after, _ := p.manager.InForce(); after != before {
		t.Fatal("a failed replacement reloaded")
	}
	if names := collectorNames(p.manager.Get()); !slices.Equal(names, []string{"a", "b"}) {
		t.Fatalf("collectors %v", names)
	}
}

// The generation ReloadReplacing is given is stored with the configuration
// it puts in force: those told of the reload, while it has not returned, find
// it named already. A refused replacement never names its generation, not
// even while a static target file it reads again is put in force alone, and
// the restored files are reloaded with theirs; a reload of the files in
// place, as SIGHUP makes, keeps it.
func TestReloadReplacingPutsTheGenerationInForceWithTheConfiguration(t *testing.T) {
	p := newPair(t, oneCollector, oneTarget)
	p.manager.SetGeneration("g1")
	if got := p.manager.Generation(); got != "g1" {
		t.Fatalf("the generation started with: %q", got)
	}
	var told []string
	p.manager.OnInstall(func() {
		told = append(told, fmt.Sprintf("%s:%d", p.manager.Generation(), len(p.manager.Get().Collectors)))
	})
	if err := p.manager.ReloadReplacing("allocator", "g2", func() (func() error, error) {
		p.write(t, p.configPath, twoCollectors)
		p.write(t, p.targetsAt, twoTargets)
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(told, []string{"g2:2"}) || p.manager.Generation() != "g2" {
		t.Fatalf("put in force: told %v, generation %q", told, p.manager.Generation())
	}
	told = nil
	err := p.manager.ReloadReplacing("allocator", "g3", func() (func() error, error) {
		p.write(t, p.configPath, oneCollector)
		return func() error {
			p.write(t, p.configPath, twoCollectors)
			return nil
		}, nil
	})
	if err == nil || len(told) == 0 || slices.ContainsFunc(told, func(s string) bool { return s != "g2:2" }) || p.manager.Generation() != "g2" {
		t.Fatalf("refused: %v, told %v, generation %q", err, told, p.manager.Generation())
	}
	if err := p.manager.Reload(ReloadTriggerSignal); err != nil || p.manager.Generation() != "g2" {
		t.Fatalf("reloaded in place: %v, generation %q", err, p.manager.Generation())
	}
}

func collectorNames(c *model.Config) []string {
	var out []string
	for i := range c.Collectors {
		out = append(out, c.Collectors[i].Name)
	}
	return out
}

// An exporter that starts with the bundle in its cache directory sets the
// generation and then the static targets (startManager): installing the
// targets keeps the generation, so the pages and
// http_exporter_allocator_generation_info name the bundle in force.
func TestSettingTheTargetsKeepsTheGeneration(t *testing.T) {
	m := NewManager(&model.Config{}, filepath.Join(t.TempDir(), "config.yaml"), testutil.QuietLogger(t))
	m.SetGeneration("g1")
	m.SetTargets(filepath.Join(t.TempDir(), "static-targets.yaml"), &model.StaticTargetFile{})
	if got := m.Generation(); got != "g1" {
		t.Errorf("generation after SetTargets: %q, want g1", got)
	}
}

// The reload of a bundle that was checked takes the static targets the check
// loaded, and does not read them a second time. One whose file changed in
// between, and any reload after it, reads the file.
func TestAReloadTakesTheStaticTargetsItsCheckLoaded(t *testing.T) {
	p := newPair(t, oneCollector, oneTarget)
	read := 0
	refuseNotScalarKeys.Set(func(document *yaml.Node) error {
		for _, entry := range model.MappingEntries(document.Content[0]) {
			if entry.Key.Value == "targets" {
				read++
			}
		}
		return notScalarKeys(document)
	})
	t.Cleanup(func() { refuseNotScalarKeys.Set(notScalarKeys) })
	staged := t.TempDir()
	for _, c := range []struct {
		name, inPlace string
		reads         int
	}{
		{"the file checked", twoTargets, 1},
		{"another file", oneTarget, 2},
	} {
		config, targets := testutil.WriteIn(t, staged, "config.yaml", twoCollectors), testutil.WriteIn(t, staged, "targets.yaml", twoTargets)
		read = 0
		if err := p.manager.CheckReplacement(config, targets); err != nil {
			t.Fatal(err)
		}
		if err := p.manager.ReloadReplacing("allocator", "g", func() (func() error, error) {
			p.write(t, p.configPath, twoCollectors)
			p.write(t, p.targetsAt, c.inPlace)
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
		if read != c.reads {
			t.Errorf("%s: the static targets were read %d times, want %d", c.name, read, c.reads)
		}
		want, err := LoadStaticTargets(p.targetsAt)
		if err == nil {
			err = ValidateStaticTargets(want)
		}
		if err != nil || !reflect.DeepEqual(p.manager.StaticTargetFile(), want) {
			t.Errorf("%s: %+v in force, want %+v, %v", c.name, p.manager.StaticTargetFile(), want, err)
		}
		read = 0
		if err := p.manager.Reload("allocator"); err != nil || read != 1 {
			t.Errorf("%s: the reload after it read the static targets %d times, %v", c.name, read, err)
		}
	}
}
