package exporter

import (
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"sync"
	"sync/atomic"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Every probe of a caching collector keys its cached result, and its
// in-flight trip, by the collector's definition (collectorFingerprint), so a
// reload retires what the old definition produced. Encoding the definition
// and hashing it on every probe cost more than the rest of the key. A
// configuration never changes once loaded (a reload publishes a new one), so
// each collector's fingerprint is worked out once per configuration, on first
// use, and remembered until the next configuration takes its place.
// For the configuration a reload is about to put in force, every fingerprint
// is worked out before it is in force (prepare), on the reload path. The
// first user of the configuration then finds them made: the following of the
// reload (reconcile.go), or a probe that comes before that is done. So does
// the schedule of the static targets when it next looks
// (statictargetschedule.go).

// fingerprintedHook, set by tests, is called whenever a collector's
// definition is encoded and hashed (collectorFingerprint). That is what
// following a reload costs (reconcile.go), so a test can count the times and
// see where they happen.
var fingerprintedHook = hook.New(func() {})

// fingerprintMemo remembers the fingerprints of one configuration's
// collectors, and those of the configuration a reload last prepared, which is
// the one that reload put in force. So it never holds more than the two,
// however many reloads there were. It holds those of a configuration no
// longer in force only while a probe that still read it was the last to ask
// (of).
type fingerprintMemo struct {
	current  atomic.Pointer[fingerprintGeneration]
	prepared atomic.Pointer[fingerprintGeneration]
}

// fingerprintGeneration is the fingerprints of one configuration, each worked
// out the first time it is asked for. whole says that all of them have been,
// because the configuration was prepared. places says where the configuration
// has each collector, by name (place). It is made once, under placed, and
// never changed, so whoever reads it finds it whole.
type fingerprintGeneration struct {
	config *model.Config
	once   []sync.Once
	values []string
	whole  atomic.Bool
	placed sync.Once
	places map[string]int
}

func newFingerprintGeneration(cfg *model.Config) *fingerprintGeneration {
	return &fingerprintGeneration{config: cfg, once: make([]sync.Once, len(cfg.Collectors)), values: make([]string, len(cfg.Collectors))}
}

// A probe, the scrape of a static target and the schedule of the static
// targets each have a collector's name and need the collector or its
// fingerprint. Going through the configuration's collectors for it costs as
// much as the configuration is large, at every probe and every scrape. For a
// look of the schedule after a reload, it costs that once for every collector
// with a static target: for 2,000 collectors with a target each, that was
// more than half the look. So each collector's place is kept by its name with
// the configuration's fingerprints, which live as long as the configuration
// and are shared by the same callers. The collectors are gone through once
// per configuration: when a reload prepares it (prepare), or, for the one the
// exporter started with, when a name is first asked for.

// collectorsScannedHook, set by tests, is called whenever the collectors of a
// configuration are gone through, to find one of them (placeByScan,
// fingerprintMemo.fingerprint) or to note where each is (makePlaces). It is
// called once per pass, not per collector, so a test can count the passes and
// see that there is one per configuration, not one per probe, scrape or
// static target.
var collectorsScannedHook = hook.New(func() {})

// collectorsScanned tells a test that the collectors of a configuration are
// about to be gone through.
func collectorsScanned() {
	collectorsScannedHook.Get()()
}

// placeByScan is the index of the first collector of cfg named name, found
// by going through them as model.CollectorByName does, and -1 when cfg has
// none of that name. It is what place answers without going through them.
func placeByScan(cfg *model.Config, name string) int {
	collectorsScanned()
	for i := range cfg.Collectors {
		if cfg.Collectors[i].Name == name {
			return i
		}
	}
	return -1
}

// place is the index of the configuration's collector named name, and false
// when it has none of that name. It is what placeByScan finds, read from
// places. The names of a loaded configuration are all different
// (config.Validate). If two collectors did share one, the first is the one
// named, as in a scan.
func (g *fingerprintGeneration) place(name string) (int, bool) {
	g.placed.Do(g.makePlaces)
	index, found := g.places[name]
	return index, found
}

// makePlaces goes through the configuration's collectors, once, and notes
// where each name is. From the last to the first: the first collector of a
// name is the one left under it.
func (g *fingerprintGeneration) makePlaces() {
	collectorsScanned()
	places := make(map[string]int, len(g.config.Collectors))
	for i := len(g.config.Collectors) - 1; i >= 0; i-- {
		places[g.config.Collectors[i].Name] = i
	}
	g.places = places
}

// fingerprint is collectorFingerprint(c), remembered when c is one of cfg's
// collectors. A collector that is not, such as a copy, is fingerprinted
// afresh. While the remembered fingerprints are cfg's, c is found by its name
// (place) and the collectors are not gone through. They are cfg's except for
// a probe that still holds the configuration from before a reload.
func (m *fingerprintMemo) fingerprint(cfg *model.Config, c *model.Collector) string {
	if generation := m.current.Load(); c != nil && generation != nil && generation.config == cfg {
		if index, found := generation.place(c.Name); found && &cfg.Collectors[index] == c {
			return generation.at(index)
		}
	}
	index := -1
	if cfg != nil {
		collectorsScanned()
		for i := range cfg.Collectors {
			if &cfg.Collectors[i] == c {
				index = i
				break
			}
		}
	}
	if index < 0 {
		return collectorFingerprint(c)
	}
	return m.of(cfg).at(index)
}

// prepare works out every fingerprint of cfg, a configuration that is about
// to be put in force and that nothing reads yet. It keeps them for of to find
// once cfg is in force. The probes of the configuration still in force keep
// the fingerprints they use: what is remembered for them is not replaced
// until something asks for those of cfg. For a configuration whose
// fingerprints are kept already, prepared or remembered, only those left are
// worked out, and none again. Each collector's place, by name, is noted with
// them (place), so no probe of cfg is the one to go through its collectors.
func (m *fingerprintMemo) prepare(cfg *model.Config) {
	generation := m.prepared.Load()
	if generation == nil || generation.config != cfg {
		if generation = m.current.Load(); generation == nil || generation.config != cfg {
			generation = newFingerprintGeneration(cfg)
		}
	}
	for i := range cfg.Collectors {
		generation.at(i)
	}
	generation.placed.Do(generation.makePlaces)
	generation.whole.Store(true)
	m.prepared.Store(generation)
}

// of is the fingerprints of cfg's collectors. They are those remembered, when
// they are cfg's. Otherwise they are those prepared for it, or, when none
// were, new ones with none worked out yet, remembered in their place. A
// caller that goes through all of a configuration's collectors, as the
// following of a reload does (reconcile.go), asks once and reads each by its
// index.
func (m *fingerprintMemo) of(cfg *model.Config) *fingerprintGeneration {
	generation := m.current.Load()
	if generation == nil || generation.config != cfg {
		fresh := m.prepared.Load()
		if fresh == nil || fresh.config != cfg {
			fresh = newFingerprintGeneration(cfg)
		}
		// Around a reload, probes still holding the previous configuration
		// and those holding the new one may trade the memo back and forth
		// until the previous ones finish; each still gets a right answer,
		// and those holding the new one the fingerprints prepared for it.
		if m.current.CompareAndSwap(generation, fresh) {
			generation = fresh
		} else if latest := m.current.Load(); latest != nil && latest.config == cfg {
			generation = latest
		} else {
			generation = fresh
		}
	}
	return generation
}

// at is the fingerprint of the configuration's collector at index, worked
// out the first time it is asked for.
func (g *fingerprintGeneration) at(index int) string {
	g.once[index].Do(func() { g.values[index] = collectorFingerprint(&g.config.Collectors[index]) })
	return g.values[index]
}

// keptFingerprint is the fingerprint of cfg's collector at index, for the
// configuration manager, which tells by it what a reload changed
// (config.Manager's SetFingerprint). It is asked for between the reload's
// preparing its configuration (prepareReload) and its putting it in force.
// It reads those prepared for the configuration the reload read, and those
// kept with the followed one, which the preparing worked out for every
// collector the new configuration still names. So it encodes no definition,
// except for a configuration that is neither, which only a manager reloading
// without the server following it has.
func (s *Server) keptFingerprint(cfg *model.Config, index int) string {
	if prepared := s.fingerprints.prepared.Load(); prepared != nil && prepared.config == cfg {
		return prepared.at(index)
	}
	if followed := s.followed.Load(); followed != nil && followed.config == cfg {
		return followed.fingerprint(index)
	}
	return collectorFingerprint(&cfg.Collectors[index])
}
