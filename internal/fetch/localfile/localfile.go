package localfile

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/filesource"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/schemarule"
)

// The localfile request type reads a file from the exporter's own filesystem:
// a metrics file a batch job leaves behind, a status file an appliance
// writes, a textfile collector directory shared with node_exporter.
//
//	request:
//	  type: localfile
//	  root: /var/lib/metrics      # required: the only directory it may read
//	  path: app.prom              # optional: the file, relative to root
//	  max_age: 10m                # optional: refuse a file older than this
//
// The file is root/target/path. A probe or a static target may name the
// file, or a directory under root, as its target, or leave target out when
// request.path names the file. Everything after the read — decoding,
// transforms, limits, caching, coalescing — is shared with http.
//
// It follows what node_exporter's textfile collector learned:
//
//   - One directory, chosen by the operator. Every read is confined to root
//     with os.Root, so neither ".." nor a symbolic link can reach outside it,
//     whatever a probe asks for. root "/" is refused: name the narrowest
//     directory that holds the files.
//   - Only regular files. A directory, device, socket or named pipe is
//     refused before it is opened, and it is opened non-blocking, so a pipe
//     swapped in can never hang a scrape.
//   - No torn reads. A file that changes while it is read — a writer that
//     rewrites it in place — is read again, and refused if it changes again.
//     Writers should write a temporary file in the same directory and rename
//     it into place, which is atomic.
//   - Staleness is visible. A file whose writer has stopped keeps its last
//     values forever. max_age turns that into a failed scrape, and the
//     modification time reaches transforms as the Last-Modified header.
//   - Bounded. The read stops at the collector's response limit, and a probe
//     returns when its timeout or context ends even if the filesystem hangs.
//     The reads left running on a hung filesystem are capped per collector.
//     Reads whose probe is still waiting for them are not counted, so probes
//     of a healthy filesystem are never refused for being many.

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name:         fetch.RequestTypeLocalFile,
		Counters:     []fetch.TypeCounter{{Suffix: "files_read_total", Help: "Files this collector read, of a directory each one read."}, {Suffix: "bytes_read_total", Help: "Bytes of the files this collector read."}},
		Fields:       []string{"root", "path", "max_age", "files", "max_files", "max_total_bytes"},
		Overrides:    []string{"path", "timeout", fetch.PathParamPrefix},
		TargetFields: []string{"path", "timeout"},
		Requester:    localFileRequester{},
		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			return fetch.UnusedParamsIn(c, unused, fmt.Sprintf("its request.path (%q) or its label values", c.Request.Path))
		},
		// root, written with something other than "" (SchemaWrittenKey).
		SchemaRule:     func() map[string]any { return schemarule.WrittenKey("root") },
		OptionalTarget: true,
		FileExtensions: true,
		TargetHint:     localFileTargetHint,
		AnswerHint:     "Paste the file's content",
		Stage:          "file",
		CheckOverride:  filesource.CheckOverride("every file of a directory", "; name a directory with the target instead"),
	})
}

// localFileRequester is the localfile request type's Requester.
type localFileRequester struct{}

// Validate checks a localfile collector's request and fills in its defaults.
func (localFileRequester) Validate(c *model.Collector) error {
	return validateLocalFileRequest(c)
}

// Fetch performs one request of a localfile collector.
func (localFileRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, forwarded http.Header) (*fetch.HTTPResponse, error) {
	return fetchLocalFile(ctx, target, c, overrides, forwarded)
}

// CheckTarget checks a localfile collector's target.
func (localFileRequester) CheckTarget(c *model.Collector, target string, _ bool) error {
	_, err := localFileTargetDir(c, target)
	return err
}

// Label is the url label of a localfile request.
func (localFileRequester) Label(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	return localFileLabel(target, c, overrides)
}

// Method is the http_method label of a localfile request.
func (localFileRequester) Method(*model.Collector, fetch.RequestOverrides) string {
	return filesource.ReadMethod
}

// Display renders a localfile target for logs and labels.
func (localFileRequester) Display(target string) string { return target }

func validateLocalFileRequest(x *model.Collector) error {
	if err := fetch.ValidateFileRequest(x, fetch.RequestTypeLocalFile, true); err != nil {
		return err
	}
	return filesource.ValidateDirectory(x)
}

// localFileTargetHint is what the Collectors page says of
// a target: the file under root. When the collector reads a directory or
// request.path names the file, it is the directory under root it is read
// in. The target may be left out (OptionalTarget), and the pages say so.
func localFileTargetHint(c *model.Collector) (string, string) {
	switch {
	case filesource.ReadsDirectory(c):
		return "Directory", "a directory under its root"
	case c.Request.Path != "":
		return "Directory", "a directory under its root that holds " + c.Request.Path
	}
	return "File", "a file under its root, such as app.prom"
}

// localFileTargetDir turns a target into a path relative to root. A target
// may be relative to root, an absolute path inside it, or a file:// URL of
// one; it may be empty. A URL's path is percent-decoded, as a URL is read
// everywhere else: file:///srv/a%20b.prom is the file "a b.prom". The two
// plain forms are paths, not URLs, and are taken as written.
func localFileTargetDir(c *model.Collector, target string) (string, error) {
	target = strings.TrimSpace(target)
	if scheme, rest, ok := strings.Cut(target, "://"); ok && strings.EqualFold(scheme, "file") {
		if !strings.HasPrefix(rest, "/") {
			return "", fmt.Errorf("target %q is not a file:// URL of an absolute path", target)
		}
		decoded, err := url.PathUnescape(rest)
		if err != nil {
			return "", fmt.Errorf("target %q is not a valid file:// URL: %w; write a %% that is part of a file's name as %%25", target, err)
		}
		target = decoded
	}
	if target == "" {
		return "", nil
	}
	if strings.ContainsRune(target, 0) {
		return "", errors.New("target must not contain a NUL byte")
	}
	if filepath.IsAbs(target) || strings.HasPrefix(target, "/") {
		rel, err := filepath.Rel(c.Request.Root, filepath.Clean(target))
		if err != nil || !filepath.IsLocal(rel) && rel != "." {
			return "", fmt.Errorf("target %q is outside request.root %q", target, c.Request.Root)
		}
		if rel == "." {
			return "", nil
		}
		return rel, nil
	}
	if !filepath.IsLocal(filepath.Clean(target)) {
		return "", fmt.Errorf("target %q leads outside request.root %q", target, c.Request.Root)
	}
	return filepath.Clean(target), nil
}

// resolveLocalFile is the file a scrape reads, relative to root. With bind
// false, path parameters stay as their placeholders, for the url label.
func resolveLocalFile(target string, c *model.Collector, overrides fetch.RequestOverrides, bind bool) (string, error) {
	dir, err := localFileTargetDir(c, target)
	if err != nil {
		return "", err
	}
	return fetch.FileUnderRoot(dir, c, overrides, bind, "no file to read: set request.path, or give the probe a target naming a file under request.root")
}

// localFileLabel is the url label of a file read: its file:// URL, escaped as
// a URL is (PathURL), with path parameters as their placeholders.
func localFileLabel(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	if filesource.ReadsDirectory(c) {
		dir, err := localFileTargetDir(c, target)
		if err != nil {
			return "", err
		}
		return fetch.PathURL("file", "", filepath.ToSlash(filepath.Join(c.Request.Root, dir))+"/"), nil
	}
	file, err := resolveLocalFile(target, c, overrides, false)
	if err != nil {
		return "", err
	}
	return fetch.PathURL("file", "", filepath.ToSlash(filepath.Join(c.Request.Root, file))), nil
}

// localFileMaxAbandonedReads is how many reads of one collector may be left
// running by probes that have given up on them. A read cannot be cancelled,
// so on a filesystem that has stopped answering, every probe would leave one
// behind. Identical probes share a read (exporter/probeflight.go), so
// reaching the cap takes different files. A read whose probe is still
// waiting for it is not counted: however many probes read a healthy
// filesystem at once, none is refused. So the reads left behind can pass the
// cap by the probes that were waiting when the filesystem stopped. Their
// number is bounded by limits.max_concurrent_probes, and no read is started
// after that.
const localFileMaxAbandonedReads = 4

// abandonedReads counts, per collector, the reads still running whose probe
// has given up on them.
type abandonedReads struct {
	mu    sync.Mutex
	count map[string]int
}

var localFileReads = &abandonedReads{count: map[string]int{}}

// startedRead is one read as abandonedReads follows it, under its lock.
type startedRead struct {
	reads               *abandonedReads
	collector           string
	abandoned, returned bool
}

// start admits a read of a collector, or refuses it at once when the
// collector already has the cap of abandoned reads that have not returned.
// The probe calls abandon when it stops waiting for the read, and the read
// calls done when it returns, whichever happens first.
func (a *abandonedReads) start(collector string) (*startedRead, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if n := a.count[collector]; n >= localFileMaxAbandonedReads {
		return nil, fmt.Errorf("collector %q already has %d file reads that have not returned; the filesystem under request.root is not answering, so no further read is started until one does", collector, n)
	}
	return &startedRead{reads: a, collector: collector}, nil
}

// abandon counts the read as left behind, unless it has returned already.
func (r *startedRead) abandon() {
	r.reads.mu.Lock()
	defer r.reads.mu.Unlock()
	if r.returned || r.abandoned {
		return
	}
	r.abandoned = true
	r.reads.count[r.collector]++
}

// done records that the read returned, which frees its place when its probe
// had abandoned it.
func (r *startedRead) done() {
	r.reads.mu.Lock()
	defer r.reads.mu.Unlock()
	if r.returned {
		return
	}
	r.returned = true
	if r.abandoned {
		r.reads.count[r.collector]--
		if r.reads.count[r.collector] == 0 {
			delete(r.reads.count, r.collector)
		}
	}
}

type localFileRead struct {
	body []byte
	info fs.FileInfo
	err  error
}

func fetchLocalFile(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	if filesource.ReadsDirectory(c) {
		return fetchLocalDirectory(ctx, target, c, overrides)
	}
	start := time.Now()
	file, err := resolveLocalFile(target, c, overrides, true)
	if err != nil {
		return nil, err
	}
	if overrides.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, overrides.Timeout)
		defer cancel()
	}
	full := filepath.Join(c.Request.Root, file)
	// The read is a request of the trace, as an sshfile or s3file
	// collector's is, though it goes to no network.
	fetch.TraceRequest(ctx, filesource.ReadMethod, fetch.PathURL("file", "", filepath.ToSlash(full)), nil, "", false)
	fail := func(err error) (*fetch.HTTPResponse, error) {
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return nil, err
	}
	// A read cannot be cancelled, and a hung network filesystem would hold it
	// for good; the scrape stops waiting when its context ends, but the read
	// goes on. The reads left behind this way are capped per collector, so a
	// stuck filesystem costs a few goroutines rather than one per scrape.
	started, err := localFileReads.start(c.Name)
	if err != nil {
		return fail(err)
	}
	done := make(chan localFileRead, 1)
	go func() {
		defer started.done()
		var read localFileRead
		read.err = fetch.PanicToError(func() (err error) {
			read.body, read.info, err = readLocalFile(c.Request.Root, file, fetch.ResponseLimit(c))
			return err
		})
		done <- read
	}()
	var read localFileRead
	select {
	case <-ctx.Done():
		started.abandon()
		return fail(fmt.Errorf("reading %s: %w", full, ctx.Err()))
	case read = <-done:
	}
	if read.err != nil {
		return fail(read.err)
	}
	fetch.TraceOutcome(ctx, "read")
	fetch.TraceFacts(ctx, fetch.IntFact("localfile.files", 1), fetch.IntFact("localfile.bytes", len(read.body)))
	filesource.CountRead(ctx, "files_read_total", 1, len(read.body))
	if err := fetch.CheckMaxAge(c, full, read.info.ModTime()); err != nil {
		return nil, err
	}
	resp := filesource.FileResponse(file, read.body, read.info, c)
	resp.Target, resp.Duration = target, time.Since(start)
	return resp, nil
}

// readLocalFile reads root/name, confined to root, and only a regular file. A
// file whose size or modification time moved while it was read is read again.
func readLocalFile(rootDir, name string, limit int64) ([]byte, fs.FileInfo, error) {
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, nil, fmt.Errorf("opening request.root: %w", err)
	}
	defer func() { _ = root.Close() }()
	return readRootFile(root, rootDir, name, limit)
}

// readRootFile reads name in an opened root, as readLocalFile does.
func readRootFile(root *os.Root, rootDir, name string, limit int64) ([]byte, fs.FileInfo, error) {
	return filesource.ReadFile(rootSource{root}, rootDir, name, limit)
}

// rootSource reads files from an opened root on the exporter's own
// filesystem, which the operating system confines every name to.
type rootSource struct{ root *os.Root }

func (s rootSource) Stat(name string) (fs.FileInfo, error) { return s.root.Stat(name) }

func (s rootSource) OpenFile(name string) (filesource.SourceFile, error) {
	// Non-blocking, so a named pipe swapped in after the check of its kind
	// (ReadFile) cannot hold the open; for a regular file the flag
	// changes nothing.
	f, err := s.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (s rootSource) OpenDir(name string) (filesource.SourceDir, error) {
	d, err := s.root.Open(name)
	if err != nil {
		return nil, err
	}
	return d, nil
}

// fetchLocalDirectory reads the directory a probe of a collector with
// request.files names (internal/fetch/filesource/directory.go).
func fetchLocalDirectory(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides) (*fetch.HTTPResponse, error) {
	start := time.Now()
	dir, err := localFileTargetDir(c, target)
	if err != nil {
		return nil, err
	}
	if overrides.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, overrides.Timeout)
		defer cancel()
	}
	full := filepath.Join(c.Request.Root, dir)
	fetch.TraceRequest(ctx, filesource.ReadMethod, fetch.PathURL("file", "", filepath.ToSlash(full)+"/"), nil, "", false)
	fail := func(err error) (*fetch.HTTPResponse, error) {
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return nil, err
	}
	// As for one file, the reading goes on in its own goroutine, and a read the
	// probe stops waiting for is one of the collector's abandoned reads until
	// the filesystem answers.
	started, err := localFileReads.start(c.Name)
	if err != nil {
		return fail(err)
	}
	progress := &filesource.DirectoryProgress{}
	done := make(chan error, 1)
	go func() {
		defer started.done()
		done <- fetch.PanicToError(func() error { return readLocalDirectory(c, dir, progress) })
	}()
	read, err := filesource.AwaitDirectory(ctx, full, progress, done, started.abandon)
	if err != nil {
		return fail(err)
	}
	fetch.TraceOutcome(ctx, fmt.Sprintf("read %d files", len(read.Files)))
	fetch.TraceFacts(ctx, fetch.IntFact("localfile.files", filesource.FilesRead(read)), fetch.IntFact("localfile.bytes", int(read.Bytes)))
	filesource.CountRead(ctx, "files_read_total", filesource.FilesRead(read), int(read.Bytes))
	for i := range read.Files {
		if f := read.Files[i].Response; f != nil {
			f.Target = target
		}
	}
	return &fetch.HTTPResponse{StatusCode: 200, NoStatus: true, Target: target, Collector: c.Name, Duration: time.Since(start), Directory: read}, nil
}

// readLocalDirectory reads the matching files of root/dir into progress
// (ReadDirectory), confined to root by the operating system.
func readLocalDirectory(c *model.Collector, dir string, progress *filesource.DirectoryProgress) error {
	root, err := os.OpenRoot(c.Request.Root)
	if err != nil {
		return fmt.Errorf("opening request.root: %w", err)
	}
	defer func() { _ = root.Close() }()
	return filesource.ReadDirectory(rootSource{root}, c, dir, progress)
}
