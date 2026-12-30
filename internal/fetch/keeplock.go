package fetch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
)

// A login with a keep file reads the file, asks its endpoint, and writes what
// was answered. Two things may come in between and lose a refresh token, which
// no later login gets back:
//
//   - Another exporter that shares the file on a volume does the same. Both
//     would send one refresh token, which an endpoint may take for stolen, or
//     the one that writes last would take the other's login out of the file. So
//     the login holds a lock beside the file, and so does each writing of it.
//   - The exporter stops after the endpoint has replaced the token and before
//     the new one is written. So the shutdown waits for such logins
//     (FinishKeptLogins).

// The wait between two tries of a lock another exporter holds.
const minLockWait, maxLockWait = 10 * time.Millisecond, 250 * time.Millisecond

// keepWriteWait bounds the wait for another exporter's writing of a keep file,
// which takes milliseconds; a test sets it.
var keepWriteWait = hook.New(5 * time.Second)

// tryLockFile locks f against every other process, and other opening of the
// file, until it is closed, and reports whether it did. An error is that of a
// system, or a file system, that has no such lock.
var tryLockFile = hook.New(func(*os.File) (bool, error) { return false, errors.ErrUnsupported })

// lockBeside takes the lock called name of the file path, waiting for it
// within ctx, and returns what lets go of it. The lock is one on a file beside
// path, which is there only while the lock is held or waited for. Where nothing
// can be locked, as in a directory that cannot be written or on a file system
// without locks, there is nothing to wait for, and no error: an error is ctx's,
// of a lock that another still holds.
func lockBeside(ctx context.Context, path, name string) (unlock func(), err error) {
	lock := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+"."+name+".lock")
	for wait := minLockWait; ; wait = min(max(2*wait, minLockWait), maxLockWait) {
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- beside the configuration's keep_file
		if err != nil {
			return func() {}, nil //nolint:nilerr // without a lock there is nothing to wait for
		}
		locked, err := tryLockFile.Get()(f)
		if err != nil {
			_ = os.Remove(lock)
			_ = f.Close()
			return func() {}, nil //nolint:nilerr // without a lock there is nothing to wait for
		}
		if locked {
			// The one who held it took the file away: a lock on what is no
			// longer there holds off nobody.
			if stillThere(f, lock) {
				return func() {
					_ = os.Remove(lock)
					_ = f.Close()
				}, nil
			}
			_ = f.Close()
			wait = 0
			continue
		}
		_ = f.Close()
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(wait):
		}
	}
}

// stillThere reports whether path names the file f is open on.
func stillThere(f *os.File, path string) bool {
	opened, err := f.Stat()
	if err != nil {
		return false
	}
	named, err := os.Stat(path)
	return err == nil && os.SameFile(opened, named)
}

// keptLogins counts the logins in progress that have a keep file.
var keptLogins keptLoginCount

type keptLoginCount struct {
	mu sync.Mutex
	n  int
	// closed says the exporter is shutting down, and none begins any more.
	closed bool
	// idle is closed when the last one ends while a shutdown waits.
	idle chan struct{}
}

// errShuttingDown is why no login with a keep file begins during a shutdown.
var errShuttingDown = errors.New("the exporter is shutting down, and begins no login whose keep_file it might not get to write")

// beginKept begins the login kept under key in the keep file path: it waits,
// within ctx, for another exporter's login of that key, and has the shutdown
// wait for this one, until done is called.
func beginKept(ctx context.Context, path, key string) (done func(), err error) {
	unlock, err := lockBeside(ctx, path, keepDigest(key)[:16])
	if err != nil {
		return nil, fmt.Errorf("waiting for another exporter that makes the same login, by the lock beside keep_file: %w", err)
	}
	c := &keptLogins
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		unlock()
		return nil, errShuttingDown
	}
	c.n++
	return func() {
		unlock()
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.n--; c.n == 0 && c.idle != nil {
			close(c.idle)
			c.idle = nil
		}
	}, nil
}

// reopen lets logins begin again after a shutdown, as in a test's process.
func (c *keptLoginCount) reopen() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = false
}

// FinishKeptLogins has no login with a keep file begin any more, and waits
// within ctx for those in progress, so that a refresh token an endpoint has
// replaced is written before the process ends. It returns how many are left.
func FinishKeptLogins(ctx context.Context) (left int) {
	c := &keptLogins
	c.mu.Lock()
	c.closed = true
	if c.n > 0 && c.idle == nil {
		c.idle = make(chan struct{})
	}
	idle := c.idle
	c.mu.Unlock()
	if idle != nil {
		select {
		case <-idle:
		case <-ctx.Done():
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}
