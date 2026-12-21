package sshfile

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/filesource"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/sshclient"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The sshfile request type is localfile for another machine. It reads a
// file, or a directory of files, from a remote host over SFTP, and decodes,
// transforms and checks it exactly as localfile does a local file.
//
//	request:
//	  type: sshfile
//	  root: /var/lib/node_exporter/textfile_collector  # required, on the host
//	  path: backup.prom                                # or files: ["*.prom"]
//	  username: metrics                                # required
//	  private_key_file: /etc/exporter/ssh/id_ed25519   # and/or password_file
//	  known_hosts_file: /etc/exporter/ssh/known_hosts  # required
//
// The probe's target is the host, host:port or ssh://host:port, with port
// 22 when it is left out. Everything the read shares with localfile is the
// same code (internal/fetch/filesource/reads.go, internal/fetch/filesource/directory.go), over an SFTP session
// instead of an os.Root (sshsource.go). That covers the path rules, regular
// files only, a file read again when it changes during the read, max_age,
// the response limit and the directory rules.
//
//   - The host's key is always verified against known_hosts_file. There is
//     no option to skip it.
//   - The connection to a host is kept and shared by every scrape that
//     reaches it with the same account and settings. Keepalives find a dead
//     one, and it is closed when nothing has used it for idle_timeout
//     (internal/fetch/sshclient/conn.go).
//   - A read is confined to root twice. First lexically, as localfile's
//     names are. Then on the server: the exporter follows every symbolic
//     link on the way and refuses a path that leads outside root. The
//     server resolves the path again when the file is opened, so a link
//     swapped in between the check and the open is resolved by the server.
//     The account the exporter reads as should therefore be unable to read
//     anything it must not.
//
// This file, internal/fetch/sshclient/conn.go and sshsource.go are the only files that import
// golang.org/x/crypto and github.com/pkg/sftp. All are behind this type's
// build constraint, so a build without the type does not link them.

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name: fetch.RequestTypeSSHFile,
		Fields: []string{
			"retry", "root", "path", "files", "max_files", "max_total_bytes", "max_age", "max_response_bytes",
			"username", "private_key_file", "password_file",
			"passphrase_file", "known_hosts_file", "keepalive_interval", "keepalive_count_max", "idle_timeout", "max_open_connections",
			"allowed_targets", "denied_targets",
		},
		RetriesConnecting: true,
		Overrides:         []string{"path", "timeout", fetch.PathParamPrefix},
		TargetFields: []string{
			"retry", "path", "timeout",
			"username", "private_key_file", "passphrase_file", "password_file",
		},
		Requester:      sshFileRequester{},
		FileExtensions: true,
		TargetHint:     sshclient.TargetHint,
		AnswerHint:     "Paste the file's content",
		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			return fetch.UnusedParamsIn(c, unused, fmt.Sprintf("its request.path (%q) or its label values", c.Request.Path))
		},
		SchemaRule:         sshFileSchemaRule,
		CheckTargetRequest: checkSSHFileTargetRequest,
		Stage:              "ssh",
		CheckOverride:      filesource.CheckOverride("every file of request.root", ""),
		CheckPath:          checkSSHPath,
		CheckFiles:         sshclient.CheckFiles,
		Follow:             sshConns.Follow,
		CloseConnections:   sshConns.CloseAll,
		Connections:        sshConns.CollectorConnections,
		ConnectionLimit:    sshConns.LimitCounts,
		Families: []string{
			"http_exporter_sshfile_connections", "http_exporter_sshfile_connects_total",
			"http_exporter_sshfile_limit_waits_total", "http_exporter_sshfile_limit_failures_total",
		},
	})
}

// sshFileRequester is the sshfile request type's Requester.
type sshFileRequester struct{}

// Validate checks an sshfile collector's request and fills in its defaults.
func (sshFileRequester) Validate(c *model.Collector) error {
	return validateSSHFileRequest(c)
}

// Fetch performs one request of an sshfile collector.
func (sshFileRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, forwarded http.Header) (*fetch.HTTPResponse, error) {
	return fetchSSHFile(ctx, target, c, overrides, forwarded)
}

// CheckTarget checks an sshfile collector's target.
func (sshFileRequester) CheckTarget(_ *model.Collector, target string, _ bool) error {
	_, err := sshclient.ParseTarget(fetch.RequestTypeSSHFile, target)
	return err
}

// Label is the url label of an sshfile request.
func (sshFileRequester) Label(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	return sshFileLabel(target, c, overrides)
}

// Method is the http_method label of an sshfile request.
func (sshFileRequester) Method(*model.Collector, fetch.RequestOverrides) string {
	return filesource.ReadMethod
}

// Display renders an sshfile target for logs and labels.
func (sshFileRequester) Display(target string) string {
	return sshclient.Display(fetch.RequestTypeSSHFile, target)
}

func validateSSHFileRequest(x *model.Collector) error {
	if err := fetch.ValidateFileRequest(x, fetch.RequestTypeSSHFile, false); err != nil {
		return err
	}
	if err := filesource.ValidateDirectory(x); err != nil {
		return err
	}
	r := &x.Request
	if err := checkSSHPath("request.root", r.Root); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	if err := checkSSHPath("request.path", r.Path); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	return sshclient.ValidateConnection(x, "the file is read as")
}

// checkSSHPath refuses a backslash in request.root, or in a path under it.
// The exporter does the lexical check of a path, and for it \ is a
// character of a name. A Windows SFTP server would take it as a separator,
// so ..\.. would leave root. what names the key or the probe parameter.
func checkSSHPath(what, name string) error {
	if strings.Contains(name, `\`) {
		return fmt.Errorf("%s %q has a backslash; a path on the host is written with / alone, and a backslash, which a Windows SFTP server reads as a separator, is refused", what, name)
	}
	return nil
}

// checkSSHFileTargetRequest checks what a static target's request block
// sets for an sshfile collector: its path, as a probe's path parameter is
// checked; and its account and credential keys (CheckTargetAccount).
func checkSSHFileTargetRequest(c *model.Collector, t *model.StaticTarget) error {
	r := &t.Request
	if r.PathSet {
		if err := fetch.CheckLocalFileName("request.path", r.Path); err != nil {
			return err
		}
		if err := checkSSHPath("request.path", r.Path); err != nil {
			return err
		}
	}
	return sshclient.CheckTargetAccount(c, t)
}

// sshFileLabel is the url label of a read: sftp://host:port/ and the file's
// path on the host, escaped as a URL's is (PathURL), with path parameters as their placeholders, or the
// directory's, ending in /, for a collector reading one.
func sshFileLabel(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	address, err := sshclient.ParseTarget(fetch.RequestTypeSSHFile, target)
	if err != nil {
		return "", err
	}
	if filesource.ReadsDirectory(c) {
		return fetch.PathURL("sftp", address.HostPort, sshDirectory(c.Request.Root)), nil
	}
	file, err := fetch.FileUnderRoot("", c, overrides, false, sshNoFile)
	if err != nil {
		return "", err
	}
	return fetch.PathURL("sftp", address.HostPort, path.Join(c.Request.Root, file)), nil
}

// sshNoFile is the error of a read that names no file.
const sshNoFile = "no file to read: set request.path, or give the probe a path parameter naming a file under request.root"

// fetchSSHFile reads a scrape's file, or directory, from the target host.
func fetchSSHFile(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	address, err := sshclient.ParseTarget(fetch.RequestTypeSSHFile, target)
	if err != nil {
		return nil, err
	}
	file := ""
	if !filesource.ReadsDirectory(c) {
		if file, err = fetch.FileUnderRoot("", c, overrides, true, sshNoFile); err != nil {
			return nil, err
		}
		if err := checkSSHPath("file", file); err != nil {
			return nil, err
		}
	}
	if overrides.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, overrides.Timeout)
		defer cancel()
	}
	settings := sshclient.SettingsOf(c, overrides)
	// The host's name now; the address each connection is made to when it
	// is made, as an http request's connections are checked.
	if settings.Policy != nil {
		if _, err := settings.Policy.Check(ctx, address.Host, false); err != nil {
			fetch.TraceRefused(ctx, "ssh://"+address.HostPort, err)
			return nil, err
		}
	}
	key := sshclient.ConnKey{Address: address.HostPort, Host: address.Host, Settings: settings}
	if filesource.ReadsDirectory(c) {
		read, err := readSSHDirectory(ctx, key, c, target)
		if err != nil {
			return nil, err
		}
		return &fetch.HTTPResponse{StatusCode: http.StatusOK, NoStatus: true, Target: target, Collector: c.Name, Duration: time.Since(start), Directory: read}, nil
	}
	full := path.Join(c.Request.Root, file)
	var read struct {
		body []byte
		info fs.FileInfo
	}
	err = cacheSession(sshConns, ctx, key, c.Name, c.Request.MaxOpenConnections, c.Request.Root, fetch.PathURL("sftp", address.HostPort, full), func(src *sftpSource) error {
		var err error
		read.body, read.info, err = filesource.ReadFile(src, c.Request.Root, file, fetch.ResponseLimit(c))
		return err
	})
	if err != nil {
		return nil, sshclient.OnHost(err, address.HostPort)
	}
	// The last request recorded is the read that went through.
	fetch.TraceFacts(ctx, fetch.IntFact("sshfile.files", 1), fetch.IntFact("sshfile.bytes", len(read.body)))
	if err := fetch.CheckMaxAge(c, full, read.info.ModTime()); err != nil {
		return nil, sshclient.OnHost(err, address.HostPort)
	}
	resp := filesource.FileResponse(file, read.body, read.info, c)
	resp.Target, resp.Duration = target, time.Since(start)
	return resp, nil
}

// readSSHDirectory reads the matching files of request.root on the host, as
// a localfile collector reads a directory: what was read when the deadline
// came is answered, and the files not read fail alone.
func readSSHDirectory(ctx context.Context, key sshclient.ConnKey, c *model.Collector, target string) (*fetch.DirectoryRead, error) {
	var read *fetch.DirectoryRead
	err := cacheDirectory(sshConns, ctx, key, c.Name, c.Request.MaxOpenConnections, c.Request.Root, fetch.PathURL("sftp", key.Address, sshDirectory(c.Request.Root)), func(src *sftpSource, progress *filesource.DirectoryProgress) error {
		return filesource.ReadDirectory(src, c, "", progress)
	}, func(r *fetch.DirectoryRead) { read = r })
	if err != nil {
		return nil, sshclient.OnHost(err, key.Address)
	}
	fetch.TraceFacts(ctx, fetch.IntFact("sshfile.files", filesource.FilesRead(read)), fetch.IntFact("sshfile.bytes", int(read.Bytes)))
	for i := range read.Files {
		if f := read.Files[i].Response; f != nil {
			f.Target = target
		}
	}
	return read, nil
}

// sshDirectory is root as a directory's URL path, ending in /: root / is
// written once.
func sshDirectory(root string) string {
	return strings.TrimSuffix(root, "/") + "/"
}

// sshFileSchemaRule is what an sshfile collector's request requires, as the
// exporter does (validateSSHFileRequest): root, too, written with something
// other than "".
func sshFileSchemaRule() map[string]any {
	rule := sshclient.SchemaRule("root")
	rule["properties"].(map[string]any)["root"] = fetch.SchemaWrittenKey("root")["properties"].(map[string]any)["root"]
	return rule
}
