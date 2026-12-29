package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/allocclient"
	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/exporter"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Allocator mode: with --allocator.url, the exporter takes its configuration
// from the target allocator (cmd/pue-allocator) instead of from files of its
// own. The allocator serves each replica a bundle: the configuration with its
// collector files, and the replica's share of the static targets. The
// exporter writes it into --allocator.cache-dir and loads it there with the
// same loader and manager as mounted files (internal/allocclient). A restart
// resumes from the cache directory, and a replica that has no bundle yet
// serves its endpoints, not ready, until the first one arrives.

// allocatorFlags are the allocator mode's flags as given.
type allocatorFlags struct {
	url, cacheDir, member, advertise, tokenFile string
	capacity                                    float64
}

// allocatorMode is allocator mode as the flags set it up.
type allocatorMode struct {
	url, cacheDir, member, advertise, tokenFile string
	capacity                                    float64
	// staticTargetsPath is --web.static-targets-path, which the heartbeats
	// say, for the allocator's page to link this replica's pages.
	staticTargetsPath string
	// otlpIdentity is what the configuration in force sends its OTLP export
	// as, which the heartbeats say.
	otlpIdentity func() string
	// results is how the static targets' last scrapes went, which the
	// heartbeats say.
	results func() *allocapi.TargetResults
	// views are the parts of the exporter's views, which the allocator's
	// leader asks for.
	views func() map[string]any
}

// configFile and staticTargetsFile are the files of the bundle in the cache
// directory, which the manager reads.
func (a *allocatorMode) configFile() string { return filepath.Join(a.cacheDir, allocapi.ConfigFile) }
func (a *allocatorMode) staticTargetsFile() string {
	return filepath.Join(a.cacheDir, allocapi.StaticTargetsFile)
}

// awaitingSentence is what /probe answers before the first bundle.
func (a *allocatorMode) awaitingSentence() string {
	return "no configuration yet: waiting for the allocator at " + a.url
}

// fileFlags are the flags that name the exporter's own configuration files,
// which allocator mode leaves to the allocator.
var fileFlags = []string{"config.file", "static-targets.file"}

// allocatorOnlyFlags are the flags read only in allocator mode.
var allocatorOnlyFlags = []string{"allocator.cache-dir", "allocator.member", "allocator.advertise", "allocator.token-file", "allocator.capacity"}

// setUp checks the allocator mode's flags and works out their defaults; it
// returns nil without --allocator.url. Allocator mode is refused together with
// an explicitly given flag that names a configuration file, and the allocator
// mode flags are refused without --allocator.url: either would silently go
// unread.
func (f allocatorFlags) setUp(flags *flag.FlagSet, listenAddress string) (*allocatorMode, error) {
	given := map[string]bool{}
	flags.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	if f.url == "" {
		for _, name := range allocatorOnlyFlags {
			if given[name] {
				return nil, fmt.Errorf("--%s is only read in allocator mode; give --allocator.url too, or leave it out", name)
			}
		}
		return nil, nil
	}
	for _, name := range fileFlags {
		if given[name] {
			return nil, fmt.Errorf("--allocator.url and --%s cannot be given together: in allocator mode the configuration and the static targets come from the allocator; leave out --%s", name, name)
		}
	}
	if _, err := allocclient.ParseURL(f.url); err != nil {
		return nil, err
	}
	if f.cacheDir == "" {
		return nil, errors.New("--allocator.url needs --allocator.cache-dir, the directory the bundle from the allocator is kept in")
	}
	// The allocator takes a heartbeat's capacity outside the bounds as the
	// nearest one, so a bad one cannot claim every target; one given here
	// is refused, so a typo does not go unsaid.
	if c := f.capacity * 1000; !(f.capacity >= allocapi.MinCapacity && f.capacity <= allocapi.MaxCapacity) || math.Abs(c-math.Round(c)) > 1e-6 {
		return nil, fmt.Errorf("--allocator.capacity must be from 0.1 to 100 with at most three decimals, got %s", strconv.FormatFloat(f.capacity, 'g', -1, 64))
	}
	a := &allocatorMode{url: f.url, cacheDir: f.cacheDir, member: f.member, advertise: f.advertise, tokenFile: f.tokenFile, capacity: f.capacity}
	if a.member == "" {
		host, err := os.Hostname()
		if err != nil || host == "" {
			return nil, errors.New("the host name is unknown; set --allocator.member")
		}
		a.member = host
	}
	if a.advertise == "" {
		advertise, err := defaultAdvertise(listenAddress)
		if err != nil {
			return nil, err
		}
		a.advertise = advertise
	} else {
		a.advertise = bracketedAdvertise(a.advertise)
		// The allocator refuses a heartbeat whose address is none Prometheus
		// can send a probe to, so the flag is checked as it checks it.
		if !allocapi.ValidAddress(a.advertise) {
			return nil, fmt.Errorf("--allocator.advertise %q must be host:port, the address Prometheus sends this exporter's probes to: a host name or an IP address, without a scheme, and a port from 1 to 65535", f.advertise)
		}
	}
	return a, nil
}

// bracketedAdvertise puts an IPv6 address in --allocator.advertise that was
// written without brackets, such as fd00::12:8080, in brackets:
// [fd00::12]:8080. The flag always holds a port, so what is before the last
// colon is the address. A pod's IP comes from the downward API without
// brackets, and a Deployment that writes $(POD_IP):8080 cannot know whether
// it will be an IPv6 address.
func bracketedAdvertise(advertise string) string {
	last := strings.LastIndexByte(advertise, ':')
	if last <= 0 || strings.HasPrefix(advertise, "[") {
		return advertise
	}
	host := advertise[:last]
	if addr, err := netip.ParseAddr(host); err != nil || !addr.Is6() {
		return advertise
	}
	return net.JoinHostPort(host, advertise[last+1:])
}

// interfaceAddrs lists the host's addresses; a variable for the tests.
var interfaceAddrs = hook.New(net.InterfaceAddrs)

// defaultAdvertise is --allocator.advertise left out: the listen address's
// host when it is one address that is not a loopback one, or else the
// host's first address that is not, IPv4 before IPv6, with the listen port.
func defaultAdvertise(listenAddress string) (string, error) {
	host, port, err := net.SplitHostPort(listenAddress)
	if err != nil {
		return "", err
	}
	if ip := net.ParseIP(host); ip != nil && !ip.IsLoopback() && !ip.IsUnspecified() {
		return net.JoinHostPort(host, port), nil
	}
	addrs, err := interfaceAddrs.Get()()
	if err != nil {
		return "", fmt.Errorf("listing the host's addresses for --allocator.advertise: %w", err)
	}
	var v6 string
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok || ipNet.IP.IsLoopback() || ipNet.IP.IsLinkLocalUnicast() || ipNet.IP.IsUnspecified() {
			continue
		}
		if ipNet.IP.To4() != nil {
			return net.JoinHostPort(ipNet.IP.String(), port), nil
		}
		if v6 == "" {
			v6 = ipNet.IP.String()
		}
	}
	if v6 != "" {
		return net.JoinHostPort(v6, port), nil
	}
	return "", errors.New("the host has no address other than a loopback one; set --allocator.advertise")
}

// checkFiles returns the files that --dry-run checks in allocator mode: the
// bundle in the cache directory, which a restart would start with, and its
// static targets when it has any. A config.yaml there that is not a bundle
// installed by the client is not checked but fails, since a start would
// ignore it. Nothing in the cache directory is changed.
func (a *allocatorMode) checkFiles() (configFile, staticTargetsFile string, configErr error) {
	if allocclient.CachedGeneration(a.cacheDir) == "" {
		if exists(a.configFile()) {
			configErr = fmt.Errorf("%s is not a bundle the allocator client installed, which a start ignores", a.configFile())
		}
		return a.configFile(), "", configErr
	}
	if exists(a.staticTargetsFile()) {
		staticTargetsFile = a.staticTargetsFile()
	}
	return a.configFile(), staticTargetsFile, nil
}

// startManager makes the manager for allocator mode. The cache directory is
// tidied first (allocclient.Tidy): only a bundle that the client installed is
// used at startup, and anything else there, such as a config.yaml put there
// by hand, is removed. With a bundle that loads, the manager starts with it
// and its generation is returned. With none, or one that does not load, the
// manager waits for the first bundle from the allocator
// (config.NewAwaitingManager).
func (a *allocatorMode) startManager(logger *slog.Logger, pythonPath string, loadOptions, staticTargetsLoadOptions []config.LoadOption, watch bool) (*config.Manager, string) {
	configFile, targetsFile := a.configFile(), a.staticTargetsFile()
	if err := os.MkdirAll(a.cacheDir, 0o700); err != nil {
		logger.Warn("the allocator's cache directory cannot be made; bundles cannot be kept until it can", "cache_dir", a.cacheDir, "error", err.Error())
	}
	generation := allocclient.Tidy(a.cacheDir, logger)
	var manager *config.Manager
	if generation == "" {
		manager = config.NewAwaitingManager(configFile, logger)
		manager.SetTargets(targetsFile, nil)
	} else if conf, targets, stamp, err := loadCached(configFile, targetsFile, pythonPath, loadOptions, staticTargetsLoadOptions, watch); err == nil {
		config.LogNotices(logger, configFile, conf)
		manager = config.NewManager(conf, configFile, logger)
		manager.SetGeneration(generation)
		manager.UseStamp(stamp)
		manager.SetTargets(targetsFile, targets)
		logger.Info("starting with the bundle in the allocator's cache directory", "cache_dir", a.cacheDir, "generation", generation)
	} else {
		logger.Warn("the bundle in the allocator's cache directory does not load; waiting for the allocator", "cache_dir", a.cacheDir, "generation", generation, "error", err.Error())
		generation = ""
		manager = config.NewAwaitingManager(configFile, logger)
		manager.SetTargets(targetsFile, nil)
	}
	manager.AllowAbsentTargets()
	return manager, generation
}

// loadCached loads the bundle in the cache directory as startup loads files:
// the configuration, and the static targets when there are any.
func loadCached(configFile, targetsFile, pythonPath string, loadOptions, staticTargetsLoadOptions []config.LoadOption, watch bool) (*model.Config, *model.StaticTargetFile, config.Stamp, error) {
	if _, err := os.Stat(configFile); err != nil {
		return nil, nil, config.Stamp{}, err
	}
	configStamp := config.TakeStamp(configFile, true, loadOptions...)
	load := config.Load
	if watch {
		load = func(path string, opts ...config.LoadOption) (*model.Config, error) {
			return config.LoadStamped(path, &configStamp, opts...)
		}
	}
	conf, err := load(configFile, loadOptions...)
	if err == nil {
		err = config.ValidatePythonScripts(pythonPath, conf)
	}
	if err != nil {
		return nil, nil, configStamp, fmt.Errorf("configuration %s: %w", configFile, noNotExist(err))
	}
	if !exists(targetsFile) {
		return conf, nil, configStamp, nil
	}
	targets, err := config.LoadStaticTargets(targetsFile, staticTargetsLoadOptions...)
	if err == nil {
		err = config.ValidateStaticTargets(targets)
	}
	if err == nil {
		err = config.ValidateStaticTargetsAgainst(targets, conf)
	}
	if err != nil {
		return nil, nil, configStamp, fmt.Errorf("static target file %s: %w", targetsFile, noNotExist(err))
	}
	return conf, targets, configStamp, nil
}

// exists reports whether there is a file at path.
func exists(path string) bool {
	_, err := os.Stat(path) // #nosec G703 -- a file of --allocator.cache-dir, which the command line names
	return err == nil
}

// noNotExist keeps a missing file a configuration names from reading as a
// cache directory without a bundle.
func noNotExist(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return errors.New(err.Error())
	}
	return err
}

// unboundedProbesCheck is the manager as the allocator client uses it. When a
// bundle puts the first configuration in force, it logs the warning of
// unbounded probes that startup, which had no configuration, left out.
type unboundedProbesCheck struct {
	*config.Manager
	limit  int
	logger *slog.Logger
}

// ReloadReplacing is the manager's (allocclient.Reloader).
func (c unboundedProbesCheck) ReloadReplacing(trigger, generation string, replace func() (restore func() error, err error)) error {
	awaiting := c.Awaiting()
	err := c.Manager.ReloadReplacing(trigger, generation, replace)
	if awaiting && !c.Awaiting() {
		warnOfUnboundedProbes(c.limit, c.Manager, c.logger)
	}
	return err
}

// newClient makes the allocator client, which runClient runs.
func (a *allocatorMode) newClient(manager allocclient.Reloader, generation string, logger *slog.Logger) (*allocclient.Client, error) {
	return allocclient.New(allocclient.Options{
		URL: a.url, CacheDir: a.cacheDir, Member: a.member, Advertise: a.advertise, TokenFile: a.tokenFile, Capacity: a.capacity,
		Version:           exporter.BuildVersion().Version,
		StaticTargetsPath: a.staticTargetsPath,
		Manager:           manager, Logger: logger, Generation: generation,
		RateShare: fetch.SetRateShare, OTLPIdentity: a.otlpIdentity, Results: a.results, Views: a.views,
	})
}

// newAllocatorClient makes the allocator client of an exporter in allocator
// mode, nil outside it, and tells server of it.
func newAllocatorClient(o *options, manager *config.Manager, server *exporter.Server, generation string, logger *slog.Logger) (*allocclient.Client, error) {
	if o.alloc == nil {
		return nil, nil
	}
	o.alloc.staticTargetsPath = o.staticTargetsEndpoint
	o.alloc.otlpIdentity = func() string { return manager.Get().OTLP.Identity() }
	o.alloc.results = server.StaticResults
	o.alloc.views = server.ViewParts
	client, err := o.alloc.newClient(unboundedProbesCheck{Manager: manager, limit: o.maxConcurrent, logger: logger}, generation, logger)
	if err != nil {
		return nil, err
	}
	server.SetAllocatorStatus(allocatorStatus(client, o.alloc.url, o.alloc.member))
	server.SetStaticTargetOwners(client.Member(), client.Owners)
	return client, nil
}

// runClient runs the allocator client until stop, which returns once the
// client's Run has: a bundle being written then is put in force or refused,
// not cut short. stop may be called more than once.
func runClient(client *allocclient.Client) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		client.Run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

// allocatorStatus is the source of the allocator self-metrics: how client
// keeps up with the allocator. The generation in force is the manager's.
func allocatorStatus(client *allocclient.Client, allocatorURL, member string) func() exporter.AllocatorStatus {
	return func() exporter.AllocatorStatus {
		st := client.Status()
		var shared exporter.OTLPShared
		if s := st.OTLPShared; s != nil {
			shared = exporter.OTLPShared{Others: s.Others, Names: s.Names}
		}
		return exporter.AllocatorStatus{OTLPShared: shared, LastSync: st.LastSync, SyncErrors: st.SyncErrors, Refused: st.Refused,
			URL: allocatorURL, Member: member, Generation: st.Generation, InForceAt: st.InForceAt, MissingRequestTypes: st.MissingRequestTypes,
			RequiredVersion: st.RequiredVersion, ReloadError: st.ReloadError}
	}
}

// shutdownHeartbeatTimeout bounds the heartbeat that tells the allocator the
// exporter is shutting down, sent before --web.shutdown-delay begins.
const shutdownHeartbeatTimeout = 2 * time.Second
