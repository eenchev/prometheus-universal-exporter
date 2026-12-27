package config

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Manager holds the configuration in force and the static target file,
// and reloads them: when the watch finds a file changed, on SIGHUP and on
// POST /-/reload. A rejected reload leaves the previous configuration in
// force.
type Manager struct {
	// current is the configuration and the static target file in force,
	// one value, so a reload puts both in force at once (inForce).
	current atomic.Pointer[inForce]
	path    string
	logger  *slog.Logger
	// lastMod, lastSize and lastMode are the configuration file's
	// modification time, size and mode when it was last read. A change to any
	// of them counts as a change. So a file replaced by one with an older time
	// (as cp -p and rsync -t leave it) is read too, and so is a file whose
	// permissions changed, which may have made it readable again, or
	// unreadable.
	lastMod  time.Time
	lastSize int64
	lastMode fs.FileMode
	// collectorFiles is the stamp of the collector files the configuration
	// read when last loaded (collectorFilesStamp). watchedFiles are the
	// collector_files entries the stamp was taken from: those of the file
	// last read, even when it was refused, so the watch sees a fix to a
	// collector file it added.
	collectorFiles string
	watchedFiles   []string
	// retryFiles are the files that the last read configuration names and
	// that loading it opens (namedFiles), together with those of the
	// configuration in force. retryStamp is their state just before they were
	// read (filesStamp). They are kept while that configuration is refused, so
	// a change to one of them is a change the watch sees. A reload refused
	// because a certificate was being replaced is then retried once it is in
	// place, although the configuration itself is unchanged. While it is
	// refused, the files its .proto files import are watched too.
	// retryConfigs are the configurations the files were taken from: the one
	// in force, then the one read. retryImports says there are such files.
	// With the watch on, those of the configuration read were stamped before
	// it was validated (loading), and those of the one in force join
	// retryFiles (retryImported). Without the watch, when nothing compares a
	// stamp, those of both join, as they did before the descriptor files in
	// force were watched.
	retryFiles     []string
	retryStamp     string
	retryConfigs   []*model.Config
	retryImports   bool
	targetPath     string
	targetsLastMod time.Time
	// targetsLastSize and targetsLastMode are lastSize and lastMode for the
	// static target file.
	targetsLastSize int64
	targetsLastMode fs.FileMode
	pythonPath      string
	watchInterval   time.Duration
	expandEnv       bool
	// expandStaticTargetsEnv is expandEnv for the static target file.
	expandStaticTargetsEnv bool
	// exporterInstance is the name the configuration was first read with
	// for otlp.exporter_instance (WithExporterInstanceName).
	exporterInstance string
	// targetsRetryFiles and targetsRetryStamp are retryFiles and retryStamp
	// for the static target file. They hold the files opened by checking the
	// last read file against the configuration (targetsNamedFiles) and, with
	// the watch on, the files those import, each as it was before the check
	// read it. They are kept while that file is refused. targetsRetryChecked
	// are the collectors they were taken from (targetsChecked). Without the
	// watch, the imported files join them when the file is refused.
	targetsRetryFiles   []string
	targetsRetryStamp   string
	targetsRetryChecked *model.Config
	// descriptors are the descriptor files of the configuration in force:
	// the request.protoset_file and request.proto_files of its grpc
	// collectors and the files those .proto files import. Their state is the
	// one just before the load that last read the configuration read them
	// (stampDescriptors). Unlike retryFiles, they are kept while the
	// configuration is in force. The configuration is checked against them,
	// so a change to one is a change the watch reloads for. The reload then
	// finds, at the tick and not at the probes that then fail, a descriptor
	// that no longer has the collector's method or takes its message.
	// loading are the descriptor files of the configuration loadConfig last
	// read, stamped before it was validated. They become descriptors when it
	// is put in force. While it is refused they stay watched as they are, so
	// a file that the refused load read, and that changed at any time since,
	// makes the configuration be read again. Both are empty without the
	// watch: nothing would compare the stamps, so none is taken, and no
	// descriptor file is read to learn what it imports. descriptorsStamped
	// says descriptors were taken for the configuration in force, at startup
	// (UseStamp) or when the watch was turned on (SetWatchInterval).
	descriptors, loading stampedFiles
	descriptorsStamped   bool
	// configWaits and targetsWaits say that file's last reload was refused
	// only because the other file, as in force, disagrees with it, so a
	// change to the other file reads it again (apply).
	configWaits, targetsWaits bool
	// configUnread and targetsUnread say that file's last reload was refused
	// because a file it reads could not be read (readError). While so, the
	// watch reads it again at every tick: the file may have become readable
	// without any change its stamps hold, through its owner, an ACL or a
	// directory's permissions (reloadChanged). configRefusal and
	// targetsRefusal are the text by which the last refusal of that file is
	// recognised (model.SameFailureText), "" once the file is in force.
	// configQuiet and targetsQuiet say the current reload reads that file
	// only to retry it, so a refusal with the same text as the last is
	// neither logged nor counted again (rejectConfig).
	configUnread, targetsUnread   bool
	configRefusal, targetsRefusal string
	configQuiet, targetsQuiet     bool
	// reloads records how loading each file has gone, for the self-metrics.
	Reloads *reloadStatus
	// reloadMu serializes reloads, whatever triggers them.
	reloadMu sync.Mutex
	// installed are told of every reload that put something in force
	// (OnInstall), under reloadMu.
	installed []func()
	// prepared are given what every reload is about to put in force
	// (OnPrepare), under reloadMu.
	prepared []func(*model.Config, *model.StaticTargetFile)
	// awaiting says nothing has been put in force yet: the manager of an
	// exporter in allocator mode that started without a bundle
	// (NewAwaitingManager) holds an empty configuration until its first
	// reload puts one in force (allocatormode.go).
	awaiting atomic.Bool
	// absentTargets says a static target file that does not exist is one
	// without targets rather than a file that cannot be read
	// (AllowAbsentTargets).
	absentTargets bool
	// generation is the generation of the allocator's bundle that the files
	// at the manager's paths are. It is "" outside allocator mode or for no
	// bundle. What a reload puts in force carries it (install). It changes
	// with the files, under reloadMu (ReloadReplacing, SetGeneration).
	generation string
	// checkedTargets is the static target file CheckReplacement last found
	// good, for the reload that puts it in place (keepChecked), under
	// reloadMu; nil otherwise.
	checkedTargets *checkedTargets
	// discovery is the discovery sources of the static target file's
	// discovered_targets (staticdiscoveryrun.go).
	discovery staticDiscovery
	// lastReload is what the last reload that put something in force
	// changed (reloadchanges.go), nil until one has.
	lastReload atomic.Pointer[ReloadSummary]
	// fingerprint tells a collector's definitions apart for the summary
	// (SetFingerprint), nil for their YAML encodings.
	fingerprint func(*model.Config, int) string
}

// inForce is the configuration and the static target file in force. The two
// are checked against each other (a target names a collector and fills its
// placeholders), so they are published as one value that is never changed
// once stored. A reader that needs both takes them in one read
// (Manager.InForce). So it never sees the configuration of one reload with
// the targets of another, as it could when each was stored separately.
// targets is nil without a static target file.
type inForce struct {
	config  *model.Config
	targets *model.StaticTargetFile
	// generation is the generation of the allocator's bundle the two were
	// read from, "" for none (Manager.Generation). It is stored with them, so
	// the reported generation in force never names one whose configuration is
	// not, or no longer, in force.
	generation string
}

// MaxWatchInterval is the longest --config.watch-interval, of the exporter and
// of the allocator. A longer one is taken for a mistake, such as a missing
// unit's worth of zeros.
const MaxWatchInterval = 24 * time.Hour

// ValidateWatchInterval checks --config.watch-interval.
func ValidateWatchInterval(interval time.Duration) error {
	if interval < 0 || interval > MaxWatchInterval {
		return fmt.Errorf("--config.watch-interval must be from 0 to 24h, got %s; 0 does not watch the files", interval)
	}
	return nil
}

// NewManager returns a manager holding c, which was read from path.
func NewManager(c *model.Config, path string, l *slog.Logger) *Manager {
	m := &Manager{path: path, logger: l, Reloads: newReloadStatus()}
	m.current.Store(&inForce{config: c})
	if c != nil {
		m.Reloads.loaded(reloadFileConfig)
	}
	if c != nil {
		m.watchCollectorFiles(c.CollectorFiles)
	}
	// The file as read at startup is not a change for the first watch tick.
	// Its descriptor files are stamped when the watch is turned on
	// (SetWatchInterval), and not at all without it.
	if st, err := os.Stat(path); err == nil && c != nil {
		m.lastMod, m.lastSize, m.lastMode = st.ModTime(), st.Size(), st.Mode()
	}
	return m
}

// Stamp is what the watch compares files against to detect a change: their
// modification times, sizes and modes, and the collector files a
// configuration lists. It is taken before the files are read, so a change
// written while they were being read is seen by the next watch tick instead
// of becoming part of what was read.
type Stamp struct {
	mod            time.Time
	size           int64
	mode           fs.FileMode
	found          bool
	entries        []string
	collectorFiles string
	// descriptors are the descriptor files of the configuration read with
	// the stamp (LoadStamped), nil when none was.
	descriptors *stampedFiles
}

// TakeStamp stamps the file at path as it is now. For a configuration file,
// listsCollectorFiles, it stamps the collector files it lists too.
func TakeStamp(path string, listsCollectorFiles bool, opts ...LoadOption) Stamp {
	var s Stamp
	if st, err := os.Stat(path); err == nil {
		s.mod, s.size, s.mode, s.found = st.ModTime(), st.Size(), st.Mode(), true
	}
	if listsCollectorFiles {
		if listed, ok := listedCollectorFiles(path, opts); ok {
			s.entries = listed
			s.collectorFiles = collectorFilesStamp(path, listed)
		}
	}
	return s
}

// LoadStamped is Load for the configuration an exporter starts with when the
// watch is on. It adds to s (taken by TakeStamp before the file was read) the
// state of the configuration's descriptor files before validation read them
// (stampDescriptors). Only the file's own collectors and those of its
// collector files say which these are. A stamp of a file that could not be
// read has none. An exporter without the watch reads its configuration with
// Load: stamping the descriptor files reads them to learn what they import,
// for a stamp that no tick would ever compare.
func LoadStamped(path string, s *Stamp, opts ...LoadOption) (*model.Config, error) {
	return load(path, opts, func(c *model.Config) {
		descriptors := stampDescriptors(c)
		s.descriptors = &descriptors
	})
}

// UseStamp makes s, taken before the configuration in force was read, what
// the watch compares the configuration, its collector files and, when it was
// read with the stamp (LoadStamped), its descriptor files against.
func (m *Manager) UseStamp(s Stamp) {
	if s.found {
		m.lastMod, m.lastSize, m.lastMode = s.mod, s.size, s.mode
	}
	if s.entries != nil {
		m.watchedFiles, m.collectorFiles = s.entries, s.collectorFiles
	}
	if s.descriptors != nil {
		m.descriptors, m.descriptorsStamped = *s.descriptors, true
	}
}

// UseTargetsStamp is UseStamp for the static target file.
func (m *Manager) UseTargetsStamp(s Stamp) {
	if s.found {
		m.targetsLastMod, m.targetsLastSize, m.targetsLastMode = s.mod, s.size, s.mode
	}
}

// Get returns the configuration in force.
func (m *Manager) Get() *model.Config { return m.current.Load().config }

// InForce returns the configuration and the static target file in force
// (nil without one), as one reload left them. A caller that uses
// both, such as a static target scrape, reads them here once instead of
// separately, where a reload could happen between the two reads.
func (m *Manager) InForce() (*model.Config, *model.StaticTargetFile) {
	pair := m.current.Load()
	return pair.config, pair.targets
}

// OnInstall registers told to be called whenever a reload has put a
// configuration, a static target file or both in force. It is called once
// they are in force, before the reload returns or another begins, so what is
// kept elsewhere for a configuration follows it then, not when it is next
// used. told must not reload.
func (m *Manager) OnInstall(told func()) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	m.installed = append(m.installed, told)
}

// OnPrepare registers prepare to be called whenever a reload is about to put
// a configuration, a static target file or both in force: after they have
// been read and checked, and before they are in force. It gets the two as
// InForce will return them, including the one the reload leaves unchanged,
// and nil without a static target file. While it runs, Get and InForce still
// return what was in force, without waiting. So costly work that depends only
// on the configuration is done on the reload path, before anything can ask
// for it, and not by the first user of the configuration. The reload puts it
// in force later by as long as prepare takes. What prepare is given always
// goes in force when it returns, and the callbacks registered with OnInstall
// are then told. A refused reload prepares nothing. prepare is called under
// the lock that serializes reloads, as told is: it must not reload, nor
// register here or with OnInstall.
func (m *Manager) OnPrepare(prepare func(*model.Config, *model.StaticTargetFile)) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	m.prepared = append(m.prepared, prepare)
}

// SetWatchInterval enables the configuration watch and sets how often the
// files are re-stated. A non-positive interval leaves the watch disabled, which
// is the default: configuration is then read at startup and when a reload is
// asked for. Changes are detected by modification time rather than by
// filesystem events, because Kubernetes republishes a mounted ConfigMap by
// swapping the `..data` symlink atomically: that replaces the inode a
// file-level event watch is attached to, so such a watch stops firing after
// the first change.
//
// Turning the watch on stamps the descriptor files of the configuration in
// force as they are now, unless startup stamped them before reading them
// (UseStamp, as the exporter does). The first tick then reloads nothing that
// has not changed since. A manager whose watch stays off stamps none.
func (m *Manager) SetWatchInterval(interval time.Duration) {
	m.watchInterval = interval
	if m.WatchEnabled() && !m.descriptorsStamped {
		m.descriptors, m.descriptorsStamped = stampDescriptors(m.Get()), true
	}
}

// WatchEnabled reports whether ReloadLoop will do anything.
func (m *Manager) WatchEnabled() bool { return m.watchInterval > 0 }

// WatchInterval is how often an enabled watch re-stats the files, which is what
// bounds how stale a running configuration can be.
func (m *Manager) WatchInterval() time.Duration { return m.watchInterval }

// SetEnvExpansion records that the configuration was read with ${NAME}
// expansion, so a reload reads it the same way. A reload that quietly stopped
// expanding would replace a working configuration with one full of literal
// references.
func (m *Manager) SetEnvExpansion(expand bool) { m.expandEnv = expand }

// SetExporterInstanceName records the name the configuration was read with
// for otlp.exporter_instance (WithExporterInstanceName), so every reload, and
// in allocator mode every bundle, names the replica alike.
func (m *Manager) SetExporterInstanceName(name string) { m.exporterInstance = name }

// SetStaticTargetsEnvExpansion is SetEnvExpansion for the static target file.
func (m *Manager) SetStaticTargetsEnvExpansion(expand bool) { m.expandStaticTargetsEnv = expand }

// loadOptions returns the options the configuration was first read with.
func (m *Manager) loadOptions() []LoadOption {
	var options []LoadOption
	if m.expandEnv {
		options = append(options, WithEnvExpansion())
	}
	if m.exporterInstance != "" {
		options = append(options, WithExporterInstanceName(m.exporterInstance))
	}
	return options
}

// staticTargetsLoadOptions returns the options the static target file was
// first read with.
func (m *Manager) staticTargetsLoadOptions() []LoadOption {
	if m.expandStaticTargetsEnv {
		return []LoadOption{WithStaticTargetsEnvExpansion()}
	}
	return nil
}

// SetPythonPath records the interpreter used to check collector Python
// scripts, so a reloaded configuration is held to the same contract as the one
// the exporter started with.
func (m *Manager) SetPythonPath(path string) { m.pythonPath = path }

// SetTargets installs the static target document and the file it was read
// from. An empty path leaves the feature disabled.
func (m *Manager) SetTargets(path string, f *model.StaticTargetFile) {
	m.targetPath = path
	if f != nil {
		pair := *m.current.Load()
		pair.targets = f
		m.current.Store(&pair)
		m.syncDiscovery(f)
	}
	if path != "" && f != nil {
		m.Reloads.loaded(ReloadFileStaticTargets)
	}
	if path != "" {
		if st, err := os.Stat(path); err == nil {
			m.targetsLastMod, m.targetsLastSize, m.targetsLastMode = st.ModTime(), st.Size(), st.Mode()
		}
	}
}

// StaticTargets returns the static targets currently in force.
func (m *Manager) StaticTargets() []model.StaticTarget {
	f := m.current.Load().targets
	if f == nil {
		return nil
	}
	return f.Targets
}

// StaticTargetFile returns the static target file in force, nil without one.
// A reload that changes the targets stores a new file, so the pointer tells a
// reader whether the targets changed since it last looked.
func (m *Manager) StaticTargetFile() *model.StaticTargetFile { return m.current.Load().targets }

// StaticTargetConcurrency is how many static targets are scraped at once, as
// the file in force says.
func (m *Manager) StaticTargetConcurrency() int {
	return m.current.Load().targets.ScrapeConcurrency()
}

// ReloadLoop watches the configuration files when the watch is enabled and
// returns immediately when it is not, so the opt-in costs nothing.
func (m *Manager) ReloadLoop(ctx context.Context) {
	if !m.WatchEnabled() {
		return
	}
	ticker := time.NewTicker(m.watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.reloadChanged()
			if watchTicked != nil {
				watchTicked()
			}
		}
	}
}

// watchTicked, when set, is called after every tick of a watch
// (SetWatchTicked).
var watchTicked func()

// SetWatchTicked registers ticked to be called by the watch loop after every
// tick, whatever the tick found, for managers whose loop starts from now on.
// It is called once the tick has reloaded what it found changed and logged
// it. It is for tests. A tick that finds nothing changed reads and logs
// nothing. So a test of an exporter in a child process that must show a tick
// reloaded nothing has nothing of the exporter's to wait for, and no fixed
// wait is long enough on a busy machine. It waits for the tick itself.
func SetWatchTicked(ticked func()) { watchTicked = ticked }
