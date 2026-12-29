package filesource

import (
	"errors"
	"fmt"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"io"
	"io/fs"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// localfile, sshfile and s3file read files the same way: from the exporter's
// own filesystem, from a remote host's over SFTP, and from a bucket over the
// S3 API. Reads are confined to request.root and to regular files. A file is
// read again when it changes under the read, refused past the response limit
// or max_age, and presented to the pipeline as a response with no status.
// What they read from is a FileSource: an os.Root for localfile
// (rootSource), an SFTP session for sshfile, a bucket for s3file
// (internal/fetch/s3file/s3source.go). A directory is read by the same code too
// (directory.go).

// FileSource is a tree of files that every read is confined to. Names are
// relative to its root.
type FileSource interface {
	// Stat describes name, following a symbolic link that stays inside the
	// root.
	Stat(name string) (fs.FileInfo, error)
	// OpenFile opens name to be read, without waiting on a named pipe.
	OpenFile(name string) (SourceFile, error)
	// OpenDir opens the directory name to be listed.
	OpenDir(name string) (SourceDir, error)
}

// SourceFile is a file a FileSource opened.
type SourceFile interface {
	io.Reader
	Stat() (fs.FileInfo, error)
	Close() error
}

// SourceDir is a directory a FileSource opened, listed n entries at a time
// as os.File.ReadDir lists them.
type SourceDir interface {
	Stat() (fs.FileInfo, error)
	ReadDir(n int) ([]fs.DirEntry, error)
	Close() error
}

// ReadMethod is the http_method label of a file read, so a file's per-request
// series are told apart from the per-collector ones, which carry none.
const ReadMethod = "READ"

// ErrLeavesRoot is what a FileSource that does not confine names itself, as
// os.Root does, answers for a name that a symbolic link leads outside the
// root (sshfile's, internal/fetch/sshfile/sshsource.go).
var ErrLeavesRoot = errors.New("leads outside request.root through a symbolic link")

// AfterFileRead runs, when it is set, between reading a file and checking
// whether it changed meanwhile. Only tests set it, to change a file under a
// read or to hold one up.
var AfterFileRead = hook.New(func(string) {})

// localFileAttempts is how often a file that keeps changing under the read is
// tried before the scrape gives up on it.
const localFileAttempts = 2

// FileResponse presents a file read as a response: no status for rules
// (the status gauge reads 200), and Content-Type from the extension,
// Content-Length and Last-Modified.
func FileResponse(name string, body []byte, info fs.FileInfo, c *model.Collector) *fetch.HTTPResponse {
	headers := http.Header{}
	if contentType := fetch.LocalFileContentType(name); contentType != "" {
		headers.Set("Content-Type", contentType)
	}
	headers.Set("Content-Length", strconv.Itoa(len(body)))
	headers.Set("Last-Modified", info.ModTime().UTC().Format(http.TimeFormat))
	return &fetch.HTTPResponse{StatusCode: http.StatusOK, NoStatus: true, Headers: headers, Body: body, Collector: c.Name}
}

// ReadFile reads name in src, whose root is rootDir, as readLocalFile
// does: only a regular file, read again when its size or modification time
// moved while it was read.
func ReadFile(src FileSource, rootDir, name string, limit int64) ([]byte, fs.FileInfo, error) {
	full := filepath.Join(rootDir, name)
	for attempt := 1; ; attempt++ {
		before, err := src.Stat(name)
		if err != nil {
			return nil, nil, FileError(full, err)
		}
		if !before.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("%s is not a regular file (%s)", full, fileKind(before.Mode()))
		}
		body, after, err := ReadOpened(src, name, full, limit)
		if err != nil {
			return nil, nil, err
		}
		if after.Size() == before.Size() && after.ModTime().Equal(before.ModTime()) {
			return body, after, nil
		}
		if attempt == localFileAttempts {
			return nil, nil, fmt.Errorf("%s changed while it was read, %d times; write it to a temporary file in the same directory and rename it into place", full, localFileAttempts)
		}
	}
}

// ReadOpened opens name in src and reads it, refusing what is not a
// regular file once it is open, and a body past limit.
func ReadOpened(src FileSource, name, full string, limit int64) ([]byte, fs.FileInfo, error) {
	f, err := src.OpenFile(name)
	if err != nil {
		return nil, nil, FileError(full, err)
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return nil, nil, FileError(full, err)
	}
	if !opened.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file (%s)", full, fileKind(opened.Mode()))
	}
	// The file's size sets the length of the buffer to read it into, and
	// nothing more. A file that grew or shrank since is read to its end. A
	// file that gives no size, like those of /proc, is read as a body of
	// unknown length.
	body, err := fetch.ReadBody(f, limit, opened.Size())
	if err != nil {
		return nil, nil, FileError(full, err)
	}
	if int64(len(body)) > limit {
		return nil, nil, model.MarkError(fmt.Errorf("file %s: response size exceeds limit %d", full, limit), model.ErrLimitExceeded)
	}
	AfterFileRead.Get()(full)
	after, err := f.Stat()
	if err != nil {
		return nil, nil, FileError(full, err)
	}
	return body, after, nil
}

// FileError is the error of a read of the file full, in the words the
// file types share.
func FileError(full string, err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("file %s does not exist", full)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("file %s cannot be read by the exporter: permission denied", full)
	case strings.Contains(err.Error(), "escapes from parent"), errors.Is(err, ErrLeavesRoot):
		return fmt.Errorf("file %s leads outside request.root through a symbolic link", full)
	}
	return fmt.Errorf("reading %s: %w", full, err)
}

func fileKind(mode fs.FileMode) string {
	switch {
	case mode.IsDir():
		return "a directory"
	case mode&fs.ModeNamedPipe != 0:
		return "a named pipe"
	case mode&fs.ModeSocket != 0:
		return "a socket"
	case mode&fs.ModeDevice != 0:
		return "a device"
	}
	return "not a regular file"
}
