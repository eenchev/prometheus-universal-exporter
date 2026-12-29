package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/transform"
	"gopkg.in/yaml.v3"
)

// The configuration is reloaded when the watch sees a file change
// (reloadChanged), on SIGHUP, and on POST /-/reload when the lifecycle API is
// enabled (Reload). Every reload goes through apply under reloadMu, so two
// triggers at once never interleave, and each is logged with what triggered
// it.
const (
	reloadTriggerWatch  = "watch"
	ReloadTriggerSignal = "sighup"
	ReloadTriggerHTTP   = "http"
)

// The configuration and the static target file are checked against each
// other: a target names a collector, and one exported over OTLP needs OTLP
// on. So a change that spans both, such as removing a collector and the
// target that uses it, is only valid as a whole. apply therefore reads the
// files it reloads together and installs them together when they agree. A
// file refused only because the other file, as in force, disagrees with it
// waits. When the other file changes, the watch reads it again together with
// that file, although its own modification time has been seen. Without this,
// a change written to both files, in either order or at once, left the
// configuration refused until it was touched again.

// reloadChanged reloads what the watch finds changed. It is one tick of the
// watch: whatever changed since the last tick, there is one reload. It
// reloads:
//   - the configuration, when the file or one of its collector files
//     changed, or a descriptor file of the configuration in force, or, after
//     a refused reload, a file it names or one of those imports;
//   - the static target file, when it changed, or, after a refused reload, a
//     file its check opens, or together with the configuration when a
//     descriptor file in force changed and the target file is checked
//     against descriptor files (targetsFollowDescriptors);
//   - with either, the other file when it waits for it.
//
// A target file that waits for the configuration is read again when the
// configuration changes (configChanged), not when a descriptor file of the
// configuration in force does. The configuration read for that file is the
// one that refused it, and a descriptor file opened by the target file's own
// check is among the files it is retried for (targetsChanged).
func (m *Manager) reloadChanged() {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	configChanged, descriptorsChanged, targetsChanged := m.configChanged(), m.descriptors.changed(), m.targetsChanged()
	doConfig := configChanged || descriptorsChanged || targetsChanged && m.configWaits
	doTargets := targetsChanged || configChanged && m.targetsWaits || descriptorsChanged && m.targetsFollowDescriptors()
	// A file refused because a file it reads could not be read is read again
	// at every tick, even if nothing changed. So is the other file when it
	// waits for that one. When read only for that reason, it is quiet: the
	// same refusal again is neither logged nor counted.
	m.configQuiet = !doConfig && (m.configUnread || m.configWaits && m.targetsUnread && !doTargets)
	m.targetsQuiet = !doTargets && (m.targetsUnread || m.targetsWaits && m.configUnread && !doConfig)
	defer func() { m.configQuiet, m.targetsQuiet = false, false }()
	doConfig, doTargets = doConfig || m.configQuiet, doTargets || m.targetsQuiet
	if !doConfig && !doTargets {
		return
	}
	_ = m.apply(reloadTriggerWatch, doConfig, doTargets)
}

// configChanged reports whether the configuration changed since it was last
// read: the file, one of its collector files, or, while the last read
// configuration is refused, a file it names or one of those imports. The
// descriptor files of the configuration in force, which the watch also
// reloads for, are checked separately (descriptors). Unlike these, they do
// not make a target file that waits for the configuration be read again
// (reloadChanged).
func (m *Manager) configChanged() bool {
	st, err := os.Stat(m.path)
	if err != nil {
		return false
	}
	// A collector file edited, added or removed is a change too, even if the
	// configuration file itself is untouched. So, while the last read
	// configuration is refused, is a file it names (retryFiles) or a
	// descriptor file it was checked against, as that file was before the
	// refused load read it (loading). The files are only stamped: a tick that
	// finds them unchanged reads and logs nothing.
	return !st.ModTime().Equal(m.lastMod) || st.Size() != m.lastSize || st.Mode() != m.lastMode || collectorFilesStamp(m.path, m.watchedFiles) != m.collectorFiles ||
		len(m.retryFiles) > 0 && filesStamp(m.retryFiles) != m.retryStamp || m.loading.changed()
}

// targetsFollowDescriptors reports whether the static target file in force
// is read again with the configuration when any descriptor file of the
// configuration in force changed. That is so when one of its targets sets a
// request.message for a collector that names descriptor files, which the
// message is checked against (targetsChecked). The tick then reads the
// target file with the configuration, so a message the new descriptors
// refuse is reported for the target file, on its own line, and not only as
// what the configuration disagrees with. Which descriptor file changed is not
// checked: there is one stamp for all of them, so a target file with such a
// target is also read for a file of a collector none of its targets uses, and
// is then found unchanged. A target file whose last reload was refused is not
// the one in force, and is read again only for what it was refused for
// (targetsChanged, targetsWaits).
func (m *Manager) targetsFollowDescriptors() bool {
	c, f := m.InForce()
	return m.targetPath != "" && f != nil &&
		!slices.Contains(m.Reloads.Rejected(), ReloadFileStaticTargets) && len(targetsNamedFiles(f, c)) > 0
}

// targetsChanged reports whether the static target file changed since it was
// last read or, while the last read file is refused, whether a file its check
// opened changed (targetsRetryFiles). As for the configuration, a tick that
// finds them unchanged logs nothing.
func (m *Manager) targetsChanged() bool {
	if m.targetPath == "" {
		return false
	}
	st, err := os.Stat(m.targetPath)
	return err == nil && (!st.ModTime().Equal(m.targetsLastMod) || st.Size() != m.targetsLastSize || st.Mode() != m.targetsLastMode ||
		len(m.targetsRetryFiles) > 0 && filesStamp(m.targetsRetryFiles) != m.targetsRetryStamp)
}

// Reload reloads the configuration, and the static target file when there
// is one, now, whether or not they changed, and returns why either was
// rejected. A rejected file leaves the previous one in force.
func (m *Manager) Reload(trigger string) error {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	return m.apply(trigger, true, m.targetPath != "")
}

// apply reads the configuration when doConfig and the static target file when
// doTargets, and installs what is valid. reloadMu is held.
func (m *Manager) apply(trigger string, doConfig, doTargets bool) error {
	var errs []error
	var cfg *model.Config
	var targets *model.StaticTargetFile
	if doConfig {
		c, err := m.loadConfig()
		if err != nil {
			errs = append(errs, m.rejectConfig(trigger, err, false))
		}
		cfg = c
	}
	if doTargets {
		f, err := m.loadTargets()
		if err != nil {
			errs = append(errs, m.rejectTargets(trigger, err, false))
		}
		targets = f
	}
	if cfg == nil && targets == nil {
		return errors.Join(errs...)
	}
	// Together: each read file with the other as read, or as in force. The
	// checks only read the pair in force, which the scrapes are reading.
	pairConfig, pairTargets := m.InForce()
	if cfg != nil {
		pairConfig = cfg
	}
	if targets != nil {
		// The targets its discovered_targets make of what their sources last
		// found are put in force with it.
		targets = m.discovered(targets, pairConfig)
		pairTargets = targets
		// The files the checks below open for the file just read are stamped
		// before they are read, as the configuration's are, and kept if it is
		// refused. One of them back in place is then a change. With the watch
		// on, the same goes for the files those import, read here to learn
		// which they are (stampDescriptors). One that changes after the checks
		// read it, and before the file is refused, is then a change too.
		// The configuration in force is the one read with it when no other
		// was read, and is then looked through once.
		inForce := m.Get()
		if inForce == pairConfig {
			inForce = nil
		}
		m.targetsRetryChecked = targetsChecked(targets, pairConfig, inForce)
		m.targetsRetryFiles = namedFiles(m.targetsRetryChecked)
		m.targetsRetryStamp = filesStamp(m.targetsRetryFiles)
		if m.WatchEnabled() {
			m.targetsRetryFiles, m.targetsRetryStamp, _ = retryImported(m.targetsRetryFiles, m.targetsRetryStamp, m.targetsRetryChecked)
		}
	}
	// A pair asked about again below is not checked again: its verdict is
	// the one it got (pairVerdicts).
	var verdicts pairVerdicts
	if verdicts.agree(pairTargets, pairConfig) == nil {
		m.install(trigger, cfg, targets)
		return errors.Join(errs...)
	}
	// They disagree. When both were read, one may still go alone, with the
	// other in force; what is left is refused, and waits for the other file.
	if cfg != nil && verdicts.agree(m.StaticTargetFile(), cfg) == nil {
		m.install(trigger, cfg, nil)
		cfg = nil
	}
	if targets != nil && verdicts.agree(targets, m.Get()) == nil {
		m.install(trigger, nil, targets)
		targets = nil
	}
	if cfg != nil {
		errs = append(errs, m.rejectConfig(trigger, verdicts.agree(m.StaticTargetFile(), cfg), true))
	}
	if targets != nil {
		errs = append(errs, m.rejectTargets(trigger, verdicts.agree(targets, m.Get()), true))
	}
	return errors.Join(errs...)
}

// pairVerdicts are the verdicts of the checks one reload made, each of a
// static target file against a configuration, identified by the two values
// themselves. A reload asks about up to three pairs, some up to three times:
// the pair it read; a file it read with the other in force, which is the
// pair it read again once the other went in force alone; and the pair a
// refused file is refused for, to say why. Each check costs microseconds per
// target, under the reload lock. A pair asked about again gets the very same
// error it got. They are kept for one reload only: the next reads new files
// and checks what is in force again.
type pairVerdicts []pairVerdict

type pairVerdict struct {
	targets *model.StaticTargetFile
	config  *model.Config
	err     error
}

// agree is agree(f, c), checked the first time the pair is asked about.
func (v *pairVerdicts) agree(f *model.StaticTargetFile, c *model.Config) error {
	for _, seen := range *v {
		if seen.targets == f && seen.config == c {
			return seen.err
		}
	}
	err := agree(f, c)
	*v = append(*v, pairVerdict{targets: f, config: c, err: err})
	return err
}

// agree checks a static target file against a configuration; no file agrees
// with every configuration.
func agree(f *model.StaticTargetFile, c *model.Config) error {
	if f == nil {
		return nil
	}
	return ValidateStaticTargetsAgainst(f, c)
}

// watchCollectorFiles makes entries the collector files the watch stamps.
func (m *Manager) watchCollectorFiles(entries []string) {
	m.watchedFiles = entries
	m.collectorFiles = collectorFilesStamp(m.path, entries)
}

// listedCollectorFiles is the collector_files a configuration file lists,
// read without the rest of it, which may be what is wrong with it.
func listedCollectorFiles(path string, opts []LoadOption) ([]string, bool) {
	b, err := readDocument(path, opts)
	if err != nil {
		return nil, false
	}
	var listed struct {
		CollectorFiles []string `yaml:"collector_files"`
	}
	if yaml.Unmarshal(b, &listed) != nil {
		return nil, false
	}
	return listed.CollectorFiles, true
}

// loadConfig reads and checks the configuration on its own. reloadMu is held.
func (m *Manager) loadConfig() (*model.Config, error) {
	if st, err := os.Stat(m.path); err == nil {
		m.lastMod, m.lastSize, m.lastMode = st.ModTime(), st.Size(), st.Mode()
	}
	// The collector files watched from now are the ones this file lists,
	// read on its own, so a refused file that added one is read again
	// when that one is fixed; a file that cannot say keeps the old list.
	entries := m.Get().CollectorFiles
	if listed, ok := listedCollectorFiles(m.path, m.loadOptions()); ok {
		entries = listed
	}
	m.watchCollectorFiles(entries)
	// The files the configuration names are stamped before the load opens
	// them, as the configuration file is, so one replaced while it was read
	// is a change for the next tick. These are the files of the configuration
	// in force, and with them those of the one being read as soon as it says
	// which. The descriptor files of the configuration in force are stamped
	// again with them. If this load is refused they stay the watched ones, and
	// a tick reloads for them when they change again, not at every tick for
	// the change just read. The descriptor files of the configuration being
	// read are stamped only with the watch on (loading): without it no tick
	// compares them, and no file is read to learn what it imports.
	inForce := namedFiles(m.Get())
	m.retryFiles, m.retryStamp = inForce, filesStamp(inForce)
	m.retryConfigs, m.retryImports = []*model.Config{m.Get()}, false
	m.descriptors.stamp, m.loading = filesStamp(m.descriptors.files), stampedFiles{}
	c, err := load(m.path, m.loadOptions(), func(candidate *model.Config) {
		m.retryFiles = namedFiles(m.Get(), candidate)
		m.retryStamp = filesStamp(m.retryFiles)
		m.retryConfigs = []*model.Config{m.Get(), candidate}
		if m.WatchEnabled() {
			m.loading = stampDescriptors(candidate)
		}
	})
	if err != nil {
		return nil, err
	}
	if err := ValidatePythonScripts(m.pythonPath, c); err != nil {
		return nil, err
	}
	return c, nil
}

// loadTargets reads and checks the static target file on its own. reloadMu is
// held.
func (m *Manager) loadTargets() (*model.StaticTargetFile, error) {
	if st, err := os.Stat(m.targetPath); err == nil {
		m.targetsLastMod, m.targetsLastSize, m.targetsLastMode = st.ModTime(), st.Size(), st.Mode()
	}
	// Reading the file on its own opens no other: one refused here is read
	// again when it changes, and for nothing else.
	m.targetsRetryFiles, m.targetsRetryStamp, m.targetsRetryChecked = nil, "", nil
	if m.absentTargets && targetsAbsent(m.targetPath) {
		return &model.StaticTargetFile{}, nil
	}
	document, err := readDocument(m.targetPath, m.staticTargetsLoadOptions())
	if err != nil {
		return nil, err
	}
	if checked := m.checkedTargets; checked != nil && bytes.Equal(document, checked.document) {
		m.checkedTargets = nil
		return checked.file, nil
	}
	return validStaticTargets(m.targetPath, document)
}

// install puts c and f in force in one step; either may be nil to keep the
// one in force. No reader sees this reload's configuration with the last
// reload's targets, or the reverse, which could name a collector the other
// no longer has. The callbacks registered with OnPrepare run first, and
// nothing comes between their preparing and the values going in force. What
// follows from each is done once both are in force, and then the callbacks
// registered with OnInstall are told. reloadMu is held.
func (m *Manager) install(trigger string, c *model.Config, f *model.StaticTargetFile) {
	before := *m.current.Load()
	pair := before
	if c != nil {
		pair.config = c
	}
	if f != nil {
		pair.targets = f
	}
	// The generation is the configuration's: a static target file put in
	// force alone leaves it as it was.
	if c != nil {
		pair.generation = m.generation
	}
	for _, prepare := range m.prepared {
		prepare(pair.config, pair.targets)
	}
	// What each file changed is worked out against what was in force before
	// it, and before it is in force, with the fingerprints just prepared
	// (reloadchanges.go).
	var configChanged, targetsChanged string
	var changed []ReloadChangeList
	if c != nil {
		lists := collectorChanges(before.config, c, m.fingerprint)
		settings := settingChanges(before.config, c)
		configChanged = joinReloadChanges(reloadChanges("collectors", lists), reloadChanges("settings", settings))
		changed = append(changed, reloadChangeLists("collectors", lists)...)
		changed = append(changed, reloadChangeLists("settings", settings)...)
	}
	if f != nil {
		lists := targetChanges(before.targets, f)
		settings := targetSettingChanges(before.targets, f)
		targetsChanged = joinReloadChanges(reloadChanges("static targets", lists), reloadChanges("static target settings", settings))
		changed = append(changed, reloadChangeLists("static targets", lists)...)
		changed = append(changed, reloadChangeLists("static target settings", settings)...)
	}
	m.current.Store(&pair)
	if c != nil {
		m.awaiting.Store(false)
		m.installedConfig(trigger, c, configChanged)
	}
	if f != nil {
		m.installedTargets(trigger, f, targetsChanged)
		m.syncDiscovery(f)
		m.noteRules(m.takePending(f))
	}
	if trigger != discoveryTrigger {
		m.lastReload.Store(&ReloadSummary{At: time.Now(), Changes: joinReloadChanges(configChanged, targetsChanged), Lists: changed})
	}
	for _, told := range m.installed {
		told()
	}
}

// installedConfig records and logs that c was put in force, with changes,
// the collectors it added, removed and changed, and lets what is kept for a
// configuration follow it. reloadMu is held.
func (m *Manager) installedConfig(trigger string, c *model.Config, changes string) {
	m.configWaits, m.configUnread, m.configRefusal = false, false, ""
	// Once in force, the configuration is not read again for a certificate
	// or credential file it names: whatever uses one reads it again itself.
	// It is read again for its descriptor files, which it is checked
	// against: they are watched from now on as they were before this load
	// read them.
	m.retryFiles, m.retryStamp, m.retryConfigs, m.retryImports = nil, "", nil, false
	m.descriptors, m.loading = m.loading, stampedFiles{}
	m.Reloads.record(reloadFileConfig, true)
	// Interpreters of scripts this reload removed or changed are stopped now
	// rather than after the idle timeout.
	transform.PythonWorkers().Retain(transform.PythonWorkerKeys(m.pythonPath, c))
	// The new configuration may list other collector files than loadConfig
	// took them to be; only then are they stamped again, since stamping them
	// now would make a change written while they were read part of what was.
	if !slices.Equal(m.watchedFiles, c.CollectorFiles) {
		m.watchCollectorFiles(c.CollectorFiles)
	}
	LogNotices(m.logger, m.path, c)
	m.logger.Info("configuration reloaded", "trigger", trigger, "collectors", len(c.Collectors), "collector_files", len(c.LoadedCollectorFiles), "changes", changes)
}

// installedTargets records and logs that f was put in force, with changes,
// the static targets it added, removed and changed. reloadMu is held.
func (m *Manager) installedTargets(trigger string, f *model.StaticTargetFile, changes string) {
	if trigger == discoveryTrigger {
		m.logger.Info("discovered static targets changed", "targets", len(f.Targets), "discovered", len(f.Targets)-f.Written, "changes", changes)
		return
	}
	m.targetsWaits, m.targetsUnread, m.targetsRefusal = false, false, ""
	m.targetsRetryFiles, m.targetsRetryStamp, m.targetsRetryChecked = nil, "", nil
	m.Reloads.record(ReloadFileStaticTargets, true)
	m.logger.Info("static targets reloaded", "trigger", trigger, "targets", len(f.Targets), "changes", changes)
}

// rejectConfig refuses a configuration, which stays as it was. waits says it
// was refused only by the static target file in force, and is read again
// when that file changes. A refusal because a file could not be read is
// retried at every tick (configUnread). A retry that gets the same text as
// the last refusal (configQuiet) is not a new refusal, and is neither logged
// nor counted. So the log line and the failed-reload count report each
// distinct refusal once, as they do when a tick finds nothing changed and
// reads nothing. reloadMu is held.
func (m *Manager) rejectConfig(trigger string, err error, waits bool) error {
	m.configWaits = waits
	same := model.SameFailureText(err)
	quiet := m.configQuiet && same == m.configRefusal
	m.configUnread, m.configRefusal = !waits && unreadable(err), same
	// With the watch on, the descriptor files of the configuration that was
	// read, named and imported, were stamped before it was validated, and
	// stay watched in that state (loading). If they were stamped again now, a
	// file fixed since the load read it would be stamped as fixed, and the
	// refused configuration would never be read again. Only the imports of
	// the configuration in force, which this load need not have read, are
	// looked at here.
	configs := m.retryConfigs
	if m.WatchEnabled() {
		configs = configs[:1]
	}
	m.retryFiles, m.retryStamp, m.retryImports = retryImported(m.retryFiles, m.retryStamp, configs...)
	m.retryImports = m.retryImports || m.loading.imports
	// The file is named, as a collector file's error names its own: a YAML
	// error's line number means nothing without it. Problems that are all
	// in one collector file are logged against that file.
	attrs := []any{"trigger", trigger, "file", problemFile(err, m.path), "error", err}
	var stamped []string
	if len(m.retryFiles) > 0 {
		stamped = append(stamped, "a file it names")
	}
	if m.retryImports {
		stamped = append(stamped, "a file one of those imports")
	}
	attrs = m.retriedWhen(attrs, "the configuration", stamped, "the static target file", waits, m.configUnread)
	if !quiet {
		m.logger.Error("configuration reload rejected", attrs...)
		m.Reloads.record(reloadFileConfig, false)
	}
	return fmt.Errorf("configuration %s: %w", m.path, err)
}

// rejectTargets is rejectConfig for the static target file.
func (m *Manager) rejectTargets(trigger string, err error, waits bool) error {
	m.targetsWaits = waits
	same := model.SameFailureText(err)
	quiet := m.targetsQuiet && same == m.targetsRefusal
	m.targetsUnread, m.targetsRefusal = !waits && unreadable(err), same
	// The files its check opens are those the collectors name and those
	// that these import, which with the watch on were stamped before the
	// check read them (apply).
	if !m.WatchEnabled() {
		m.targetsRetryFiles, m.targetsRetryStamp, _ = retryImported(m.targetsRetryFiles, m.targetsRetryStamp, m.targetsRetryChecked)
	}
	attrs := []any{"trigger", trigger, "file", m.targetPath, "error", err}
	var stamped []string
	if len(m.targetsRetryFiles) > 0 {
		stamped = append(stamped, "a file its check opens")
	}
	attrs = m.retriedWhen(attrs, "the static target file", stamped, "the configuration", waits, m.targetsUnread)
	if !quiet {
		m.logger.Error("static target reload rejected", attrs...)
		m.Reloads.record(ReloadFileStaticTargets, false)
	}
	return fmt.Errorf("static target file %s: %w", m.targetPath, err)
}

// retryImported adds to the files stamped for a refused file, and to their
// stamp, the files that the .proto files among them import, as found by the
// load or check that refused it (importedFiles). So a file refused because
// an imported file was missing or did not compile is retried when that file
// appears or changes. imports says there are such files. When one of them
// changed after it was read, the stamp matches no files, and the next tick
// reads the refused file again.
func retryImported(files []string, stamp string, configs ...*model.Config) (all []string, stamped string, imports bool) {
	imported, importedStamp, settled := importedFiles(files, configs...)
	if len(imported) == 0 {
		return files, stamp, false
	}
	all = append(slices.Clip(files), imported...)
	if !settled {
		return all, "", true
	}
	return all, stamp + importedStamp, true
}

// retriedWhen adds retried_when to a refused file's log line: what makes the
// watch read the file again. That is the file itself changing (for the
// configuration, including its collector files), each kind of file stamped
// for it while it is refused (retryFiles, targetsRetryFiles) when there are
// any, and the other file when this one waits for it. Each is named only
// when it applies, so the line never suggests that one change alone helps,
// nor promises a retry for a file nothing watches. A file refused because a
// file it reads could not be read (unread) is also read again at every tick
// until it can be, and the line says so after the changes. Without the
// watch nothing is read again until a reload is requested, and the line
// says nothing.
func (m *Manager) retriedWhen(attrs []any, file string, stamped []string, other string, waits, unread bool) []any {
	if !m.WatchEnabled() {
		return attrs
	}
	whens := append([]string{file}, stamped...)
	if waits {
		whens = append(whens, other)
	}
	when := model.Choices(whens) + " changes"
	if unread {
		when += ", and at every tick while a file it reads cannot be read"
	}
	return append(attrs, "retried_when", when)
}
