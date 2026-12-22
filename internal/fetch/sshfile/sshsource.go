package sshfile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/filesource"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/sshclient"
)

// An sshfile read uses an SFTP session the way localfile uses an os.Root
// (internal/fetch/filesource/reads.go): sftpSource is the FileSource of request.root on the host.
//
// The operating system confines the names of an os.Root. An SFTP server
// confines nothing beyond what the account may read. So every name is
// resolved here before it is used: request.root once per read, then each
// name under it, component by component. Every symbolic link on the way is
// followed as the server would follow it, with Lstat and ReadLink. A name
// that resolves outside root is refused (ErrLeavesRoot). The server gets
// the resolved path, which has no links left to follow. A link changed
// between that check and the open is followed by the server. The exporter
// can then read whatever the account can, so the account should be unable
// to read anything else it must not.

// sshMaxLinks is how many symbolic links one name may lead through, as
// Linux's own limit, before it is refused as a loop.
const sshMaxLinks = 40

// sftpSource is request.root on a host, through an SFTP session.
type sftpSource struct {
	client *sftp.Client
	// conn is the connection client's session is on, which a directory is
	// listed on, on a session of its own (sftpLister).
	conn *ssh.Client
	// hostKeepsSessions is shared by the listings of conn
	// (sftpLister.hostKeepsSessions); nil gives each listing its own.
	hostKeepsSessions *atomic.Bool
	// root is request.root as configured, and resolved where its links
	// lead, which run sets.
	root, resolved string
	// open are the files the read has open, and listing the directories it
	// lists, which abandon closes.
	mu        sync.Mutex
	open      map[*sftp.File]bool
	listing   map[*sftpLister]bool
	abandoned bool
}

// run resolves root and then reads.
func (s *sftpSource) run(read func() error) error {
	resolved, err := s.walk("/", splitRemote(s.root))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("request.root %s does not exist", s.root)
		}
		return fmt.Errorf("resolving request.root %s: %w", s.root, err)
	}
	s.resolved = resolved
	return read()
}

// abandon closes the files the read has open, each separately, because a
// close waits for the server's answer. A directory being listed, or whose
// listing is being closed, is abandoned too. This ends its listing at
// once, whether or not the host answers, and waits for nothing.
func (s *sftpSource) abandon() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.abandoned = true
	for f := range s.open {
		go func() { _ = f.Close() }()
	}
	for l := range s.listing {
		l.abandon()
	}
}

// splitRemote is the components of a path on the host.
func splitRemote(p string) []string {
	return strings.Split(strings.Trim(p, "/"), "/")
}

// walk follows the components from start, a path with no link in it, the
// way the server would, and returns the path they lead to, with no link left
// in it.
func (s *sftpSource) walk(start string, components []string) (string, error) {
	current := start
	links := 0
	for len(components) > 0 {
		part := components[0]
		components = components[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			current = path.Dir(current)
			continue
		}
		next := path.Join(current, part)
		info, err := s.client.Lstat(next)
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			current = next
			continue
		}
		if links++; links > sshMaxLinks {
			return "", fmt.Errorf("%s leads through more than %d symbolic links", next, sshMaxLinks)
		}
		target, err := s.client.ReadLink(next)
		if err != nil {
			return "", err
		}
		// A Windows SFTP server would take a backslash for a separator,
		// which this walk, splitting on / alone, would not follow.
		if strings.Contains(target, `\`) {
			return "", fmt.Errorf("the symbolic link %s leads to %q, which has a backslash; a link with one is not followed", next, target)
		}
		if path.IsAbs(target) {
			current = "/"
		}
		components = append(splitRemote(target), components...)
	}
	return current, nil
}

// resolve is the path on the host of name, relative to root, refused when
// it leads outside root.
func (s *sftpSource) resolve(name string) (string, error) {
	p, err := s.walk(s.resolved, splitRemote(name))
	if err != nil {
		return "", err
	}
	if s.resolved != "/" && p != s.resolved && !strings.HasPrefix(p, s.resolved+"/") {
		return "", filesource.ErrLeavesRoot
	}
	return p, nil
}

func (s *sftpSource) Stat(name string) (fs.FileInfo, error) {
	p, err := s.resolve(name)
	if err != nil {
		return nil, err
	}
	return s.client.Stat(p)
}

func (s *sftpSource) OpenFile(name string) (filesource.SourceFile, error) {
	p, err := s.resolve(name)
	if err != nil {
		return nil, err
	}
	f, err := s.client.OpenFile(p, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.abandoned {
		go func() { _ = f.Close() }()
		return nil, errors.New("the read was abandoned")
	}
	if s.open == nil {
		s.open = map[*sftp.File]bool{}
	}
	s.open[f] = true
	return &sftpFile{File: f, src: s}, nil
}

func (s *sftpSource) OpenDir(name string) (filesource.SourceDir, error) {
	p, err := s.resolve(name)
	if err != nil {
		return nil, err
	}
	info, err := s.client.Stat(p)
	if err != nil {
		return nil, err
	}
	l := newSFTPLister(s.conn, p)
	if s.hostKeepsSessions != nil {
		l.hostKeepsSessions = s.hostKeepsSessions
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.abandoned {
		return nil, errors.New("the read was abandoned")
	}
	if s.listing == nil {
		s.listing = map[*sftpLister]bool{}
	}
	s.listing[l] = true
	return &sftpDir{lister: l, src: s, info: info}, nil
}

// sftpFile is a file a read has open, until it closes it.
type sftpFile struct {
	*sftp.File
	src *sftpSource
}

func (f *sftpFile) Close() error {
	f.src.mu.Lock()
	delete(f.src.open, f.File)
	f.src.mu.Unlock()
	return f.File.Close()
}

// sftpDir lists a directory on the host one batch at a time, as the
// directory read asks for entries (sftpLister). So the bound on the
// entries a scrape lists also bounds what is asked of the host and held in
// memory.
type sftpDir struct {
	lister *sftpLister
	src    *sftpSource
	info   fs.FileInfo
}

func (d *sftpDir) Stat() (fs.FileInfo, error) { return d.info, nil }

func (d *sftpDir) ReadDir(n int) ([]fs.DirEntry, error) { return d.lister.ReadDir(n) }

// Close closes the listing. It is forgotten only once closed, so that
// abandon still reaches a Close waiting for the host and ends that wait.
func (d *sftpDir) Close() error {
	err := d.lister.Close()
	d.src.mu.Lock()
	delete(d.src.listing, d.lister)
	d.src.mu.Unlock()
	return err
}

// sshConns are the connections of sshfile collectors, each with its SFTP
// session (internal/fetch/sshclient/conn.go).
var sshConns = sshclient.NewConnCache(fetch.RequestTypeSSHFile, startSFTP, "starting the SFTP session")

// startSFTP starts the SFTP session of an sshfile connection, once its
// handshake is done.
func startSFTP(ctx context.Context, key sshclient.ConnKey, client *ssh.Client) (io.Closer, error) {
	session, err := sftp.NewClient(client)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("starting the SFTP session on %s: %w", key.Address, ctx.Err())
		}
		return nil, fmt.Errorf("the host %s took the connection of user %q but did not start an SFTP session: %w; the account needs the sftp subsystem, which OpenSSH's Subsystem sftp line enables", key.Address, key.Username, err)
	}
	return &sftpConn{Client: session}, nil
}

// sftpConn is what an sshfile connection holds besides its SSH connection:
// its SFTP session, which is closed with it, and whether the host failed to
// close a listing's session on it in time. The connection's listings share
// that flag (sftpLister.hostKeepsSessions).
type sftpConn struct {
	*sftp.Client
	listingSessionsKept atomic.Bool
}

// connSFTP is what an sshfile connection holds beside its SSH connection.
func connSFTP(entry *sshclient.Conn) *sftpConn {
	return entry.Attached.(*sftpConn)
}

// connSFTPClient is the SFTP session of an sshfile connection.
func connSFTPClient(entry *sshclient.Conn) *sftp.Client {
	return connSFTP(entry).Client
}

// cacheSession runs read on a connection for key, with a FileSource of root on
// it, within ctx. If a read loses its connection, it is run once more on a
// new one while ctx lasts. shown is what a debug probe's request section
// shows of the read.
func cacheSession(c *sshclient.ConnCache, ctx context.Context, key sshclient.ConnKey, collector string, limit int, root, shown string, read func(*sftpSource) error) error {
	for attempt := 0; ; attempt++ {
		entry, reused, err := c.Get(ctx, key, collector, limit)
		sshclient.TraceSSH(ctx, filesource.ReadMethod, key, shown, nil, entry, reused, err)
		if err != nil {
			return err
		}
		src := &sftpSource{client: connSFTPClient(entry), conn: entry.Client, hostKeepsSessions: &connSFTP(entry).listingSessionsKept, root: root}
		done := make(chan error, 1)
		go func() {
			if hook := sshclient.BeforeRead.Load(); hook != nil {
				(*hook)()
			}
			done <- fetch.PanicToError(func() error { return src.run(func() error { return read(src) }) })
		}()
		select {
		case err = <-done:
			c.Release(entry)
		case <-ctx.Done():
			abandonRead(c, entry, src, done)
			err = fmt.Errorf("reading %s: %w", shown, ctx.Err())
			fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
			return err
		}
		if err != nil && attempt == 0 && ctx.Err() == nil && connLost(entry, err) {
			c.Drop(entry, "lost")
			fetch.TraceFailedOutcome(ctx, "the connection was lost: "+err.Error())
			continue
		}
		if err != nil {
			fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		} else {
			fetch.TraceOutcome(ctx, "read")
		}
		return err
	}
}

// cacheDirectory reads a directory on a connection for key as session reads a
// file, and hands answer what was read: all of it, or, when ctx ended
// first, the files read by then (AwaitDirectory).
func cacheDirectory(c *sshclient.ConnCache, ctx context.Context, key sshclient.ConnKey, collector string, limit int, root, shown string, read func(*sftpSource, *filesource.DirectoryProgress) error, answer func(*fetch.DirectoryRead)) error {
	for attempt := 0; ; attempt++ {
		entry, reused, err := c.Get(ctx, key, collector, limit)
		sshclient.TraceSSH(ctx, filesource.ReadMethod, key, shown, nil, entry, reused, err)
		if err != nil {
			return err
		}
		src := &sftpSource{client: connSFTPClient(entry), conn: entry.Client, hostKeepsSessions: &connSFTP(entry).listingSessionsKept, root: root}
		progress := &filesource.DirectoryProgress{}
		done := make(chan error, 1)
		go func() {
			done <- fetch.PanicToError(func() error { return src.run(func() error { return read(src, progress) }) })
		}()
		abandoned := false
		result, err := filesource.AwaitDirectory(ctx, root, progress, done, func() {
			abandoned = true
			abandonRead(c, entry, src, done)
		})
		if !abandoned {
			c.Release(entry)
			if err != nil && attempt == 0 && ctx.Err() == nil && connLost(entry, err) {
				c.Drop(entry, "lost")
				fetch.TraceFailedOutcome(ctx, "the connection was lost: "+err.Error())
				continue
			}
		}
		if err != nil {
			fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
			return err
		}
		fetch.TraceOutcome(ctx, fmt.Sprintf("read %d files", len(result.Files)))
		answer(result)
		return nil
	}
}

// abandonRead handles a scrape giving up on its read. The files the read has
// open are closed, and the read gets AbandonGrace to return. After that
// the connection is dropped. The connection is released when the read
// returns.
func abandonRead(c *sshclient.ConnCache, entry *sshclient.Conn, src *sftpSource, done <-chan error) {
	src.abandon()
	// The grace is started here, by the scrape, not by the goroutine that
	// outlives it, which would read AbandonGrace while a test sets it.
	grace := time.NewTimer(sshclient.AbandonGrace.Get())
	go func() {
		defer grace.Stop()
		// The read's error is the abandoned scrape's, which no one reads.
		select {
		case <-done: //nolint:errcheck // as above
		case <-grace.C:
			c.Drop(entry, "stalled")
			<-done //nolint:errcheck // as above
		}
		c.Release(entry)
	}()
}

// connLost says a read's error is its connection ending under it.
func connLost(entry *sshclient.Conn, err error) bool {
	return errors.Is(err, sftp.ErrSSHFxConnectionLost) || sshclient.Lost(entry, err)
}
