// Package fastcgi is the FastCGI client of the http request type's
// request.fastcgi: a RoundTripper that sends an HTTP request as a FastCGI
// responder's request and reads the application's CGI response as an HTTP
// response (the FastCGI Specification, 1.0; RFC 3875). It needs nothing of
// internal/fetch, which registers it on the transports of the collectors
// that set request.fastcgi (internal/fetch/fastcgi.go).
package fastcgi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/textproto"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// NoHTTPS refuses a FastCGI collector's https request, which only
// a redirect makes, its target being http:// (the http request type's
// CheckTarget).
type NoHTTPS struct{}

// RoundTrip refuses req.
func (NoHTTPS) RoundTrip(req *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("the FastCGI application redirected to an https:// URL, of host %s; request.fastcgi speaks FastCGI alone, never HTTPS, so the redirect is not followed", req.URL.Host)
}

// Transport sends the http requests of the http.Transport it is
// registered on as FastCGI requests, each on a connection of its own that
// Dial makes.
type Transport struct {
	// DocumentRoot is the directory the script's file is named in:
	// SCRIPT_FILENAME is it and the URL's path, or the path alone when it
	// is "".
	DocumentRoot string
	// Params are sent beside the parameters made of the request, each in
	// place of one of the same name.
	Params map[string]string
	// Dial makes the connection a request is sent on.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
}

// The types of the FastCGI records the client writes and reads (the
// FastCGI Specification, 1.0, section 8).
const (
	typeBeginRequest = 1
	TypeEndRequest   = 3
	TypeParams       = 4
	TypeStdin        = 5
	TypeStdout       = 6
	TypeStderr       = 7
)

// HeaderStderr is the header of an answer that holds the first bytes the
// application wrote to its stderr, such as PHP-FPM's "Primary script
// unknown".
const HeaderStderr = "X-Fastcgi-Stderr"

const (
	version         = 1
	roleResponder   = 1
	requestID       = 1
	maxContent      = 65535
	stderrKept      = 4 << 10
	defaultPort     = "80"
	maxCGIHeaders   = 1 << 20
	requestComplete = 0
)

// RoundTrip sends req as a FastCGI request and answers the application's
// CGI response as an HTTP response, whose body reads the rest of its
// output as it comes; closing the body closes the connection.
func (f *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	address := req.URL.Host
	if req.URL.Port() == "" {
		address = net.JoinHostPort(req.URL.Hostname(), defaultPort)
	}
	conn, err := f.Dial(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	closeAll := func() {
		stop()
		_ = conn.Close()
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	var body []byte
	if req.Body != nil {
		body, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			closeAll()
			return nil, err
		}
	}
	w := bufio.NewWriter(conn)
	writeRecord(w, typeBeginRequest, []byte{0, roleResponder, 0, 0, 0, 0, 0, 0})
	var params bytes.Buffer
	for _, p := range paramsOf(req, f.DocumentRoot, f.Params, len(body), conn.LocalAddr(), conn.RemoteAddr()) {
		writePair(&params, p[0], p[1])
	}
	writeStream(w, TypeParams, params.Bytes())
	writeStream(w, TypeStdin, body)
	if err := w.Flush(); err != nil {
		closeAll()
		return nil, withContextError(ctx, fmt.Errorf("sending the FastCGI request to %s: %w", address, err))
	}
	out := &stdoutReader{r: bufio.NewReader(conn)}
	reader := bufio.NewReader(io.LimitReader(out, maxCGIHeaders))
	header, err := textproto.NewReader(reader).ReadMIMEHeader()
	if err != nil {
		closeAll()
		if out.err != nil {
			err = out.err
		}
		return nil, withContextError(ctx, fmt.Errorf("reading the FastCGI application's answer from %s: %w", address, err))
	}
	resp := &http.Response{
		StatusCode: http.StatusOK, Status: "200 OK", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header(header), Request: req, ContentLength: -1,
	}
	if status := header.Get("Status"); status != "" {
		code, _, _ := strings.Cut(strings.TrimSpace(status), " ")
		n, err := strconv.Atoi(code)
		if err != nil || n < 100 || n > 599 {
			closeAll()
			return nil, fmt.Errorf("the FastCGI application at %s answered the Status %q, which is no HTTP status", address, status)
		}
		resp.StatusCode, resp.Status = n, strings.TrimSpace(status)
		resp.Header.Del("Status")
	} else if header.Get("Location") != "" {
		// An answer of a Location without a Status is a redirect
		// (RFC 3875, 6.2.3), which a web server sends on as a 302.
		resp.StatusCode, resp.Status = http.StatusFound, "302 Found"
	}
	// What the application wrote to its stderr before its headers, as
	// PHP-FPM writes "Primary script unknown" before its 404.
	if len(out.stderr) > 0 {
		resp.Header.Set(HeaderStderr, strings.TrimSpace(strings.ToValidUTF8(strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return ' '
			}
			return r
		}, string(out.stderr)), "\uFFFD")))
	}
	// The rest of the headers' reader, then whatever else comes, as one
	// body that the headers' bound no longer holds.
	resp.Body = &answerBody{r: io.MultiReader(reader, out), ctx: ctx, close: closeAll}
	return resp, nil
}

// paramsOf are the parameters of req's FastCGI request, in the order
// they are sent:
//   - the CGI meta-variables RFC 3875 names, made from the request;
//   - the request's headers as HTTP_ ones, except Content-Type and
//     Content-Length, which are CONTENT_TYPE and CONTENT_LENGTH;
//   - params, each in place of one with the same name.
func paramsOf(req *http.Request, documentRoot string, params map[string]string, length int, local, remote net.Addr) [][2]string {
	// The path decoded, as CGI's SCRIPT_NAME is (RFC 3875, 4.1.13): the
	// script's file is named by it, not by its escapes.
	script := req.URL.Path
	if script == "" {
		script = "/"
	}
	port := req.URL.Port()
	if port == "" {
		port = defaultPort
	}
	host, _, _ := net.SplitHostPort(local.String())
	if host == "" {
		host = "127.0.0.1"
	}
	serverAddr, _, _ := net.SplitHostPort(remote.String())
	values := map[string]string{
		"GATEWAY_INTERFACE": "CGI/1.1",
		"SERVER_SOFTWARE":   "prometheus-universal-exporter",
		"SERVER_PROTOCOL":   "HTTP/1.1",
		"REQUEST_METHOD":    req.Method,
		"REQUEST_SCHEME":    "http",
		"REQUEST_URI":       req.URL.RequestURI(),
		"SCRIPT_NAME":       script,
		// Dots in the path stay below the root: a probe names its target.
		"SCRIPT_FILENAME": path.Join(documentRoot, path.Clean("/"+script)),
		"DOCUMENT_URI":    script,
		"DOCUMENT_ROOT":   documentRoot,
		"QUERY_STRING":    req.URL.RawQuery,
		"SERVER_NAME":     req.URL.Hostname(),
		"SERVER_PORT":     port,
		"SERVER_ADDR":     serverAddr,
		"REMOTE_ADDR":     host,
	}
	if documentRoot == "" {
		values["SCRIPT_FILENAME"] = script
	}
	if length > 0 {
		values["CONTENT_LENGTH"] = strconv.Itoa(length)
	}
	if t := req.Header.Get("Content-Type"); t != "" {
		values["CONTENT_TYPE"] = t
	}
	if req.Host != "" {
		values["HTTP_HOST"] = req.Host
	} else {
		values["HTTP_HOST"] = req.URL.Host
	}
	for name, vals := range req.Header {
		switch textproto.CanonicalMIMEHeaderKey(name) {
		case "Content-Type", "Content-Length", "Proxy":
			// Proxy is no header for an application to read as one: an
			// HTTP_PROXY parameter is a proxy setting to many (httpoxy).
			continue
		}
		values["HTTP_"+strings.ToUpper(strings.ReplaceAll(name, "-", "_"))] = strings.Join(vals, ", ")
	}
	maps.Copy(values, params)
	names := slices.Sorted(maps.Keys(values))
	out := make([][2]string, 0, len(names))
	for _, name := range names {
		out = append(out, [2]string{name, values[name]})
	}
	return out
}

// writeRecord writes one record of the request.
func writeRecord(w *bufio.Writer, kind byte, content []byte) {
	padding := (8 - len(content)%8) % 8
	header := []byte{version, kind, 0, requestID, byte(len(content) >> 8), byte(len(content)), byte(padding), 0} //nolint:gosec // G115: content is at most maxContent bytes, padding below 8
	_, _ = w.Write(header)
	_, _ = w.Write(content)
	_, _ = w.Write(make([]byte, padding))
}

// writeStream writes a stream's content in records of at most
// maxContent bytes, and the empty record that ends it.
func writeStream(w *bufio.Writer, kind byte, content []byte) {
	for len(content) > 0 {
		n := min(len(content), maxContent)
		writeRecord(w, kind, content[:n])
		content = content[n:]
	}
	writeRecord(w, kind, nil)
}

// writePair writes a name-value pair of FCGI_PARAMS: each length in one
// byte below 128 and in four, its high bit set, from 128.
func writePair(b *bytes.Buffer, name, value string) {
	for _, n := range []int{len(name), len(value)} {
		if n < 128 {
			b.WriteByte(byte(n)) //nolint:gosec // G115: below 128
		} else {
			_ = binary.Write(b, binary.BigEndian, uint32(n)|1<<31) //nolint:gosec // G115: a name or value of the request, far below 2^31 bytes
		}
	}
	b.WriteString(name)
	b.WriteString(value)
}

// stdoutReader reads the content of the application's FCGI_STDOUT
// records, keeping the first stderrKept bytes of its FCGI_STDERR, until
// its FCGI_END_REQUEST, after which it reads io.EOF.
type stdoutReader struct {
	r       *bufio.Reader
	left    int
	padding int
	done    bool
	err     error
	stderr  []byte
}

// Read reads the output's next bytes.
func (o *stdoutReader) Read(p []byte) (int, error) {
	for o.left == 0 {
		if o.done {
			return 0, io.EOF
		}
		if o.err != nil {
			return 0, o.err
		}
		if _, err := o.r.Discard(o.padding); err != nil {
			o.err = o.ended(err)
			return 0, o.err
		}
		var header [8]byte
		if _, err := io.ReadFull(o.r, header[:]); err != nil {
			o.err = o.ended(err)
			return 0, o.err
		}
		if header[0] != version {
			o.err = fmt.Errorf("the answer is no FastCGI record, version %d; is the target a FastCGI application's port?", header[0])
			return 0, o.err
		}
		length := int(binary.BigEndian.Uint16(header[4:6]))
		o.padding = int(header[6])
		switch header[1] {
		case TypeStdout:
			o.left = length
		case TypeStderr:
			content := make([]byte, length)
			if _, err := io.ReadFull(o.r, content); err != nil {
				o.err = o.ended(err)
				return 0, o.err
			}
			o.stderr = append(o.stderr, content[:min(len(content), stderrKept-len(o.stderr))]...)
		case TypeEndRequest:
			content := make([]byte, length)
			if _, err := io.ReadFull(o.r, content); err != nil {
				o.err = o.ended(err)
				return 0, o.err
			}
			if len(content) >= 5 && content[4] != requestComplete {
				o.err = fmt.Errorf("the FastCGI application did not complete the request: its status is %d (1 cannot multiplex, 2 overloaded, 3 unknown role)", content[4])
				return 0, o.err
			}
			o.done = true
		default:
			if _, err := o.r.Discard(length); err != nil {
				o.err = o.ended(err)
				return 0, o.err
			}
		}
	}
	n := min(len(p), o.left)
	n, err := o.r.Read(p[:n])
	o.left -= n
	if err != nil {
		o.err = o.ended(err)
		if n == 0 {
			return 0, o.err
		}
	}
	return n, nil
}

// ended is what a read that failed says: an end of the connection before
// the end of the request is the application closing it with no answer.
func (o *stdoutReader) ended(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("the FastCGI application closed the connection before it ended the request")
	}
	return err
}

// answerBody is a FastCGI answer's body, which closes the connection when it
// is closed.
type answerBody struct {
	r     io.Reader
	ctx   context.Context
	close func()
	once  sync.Once
}

// Read reads the body. A read that fails because the request's context
// ended, which closes the connection, says that it did.
func (b *answerBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = withContextError(b.ctx, err)
	}
	return n, err
}

// Close closes the connection.
func (b *answerBody) Close() error {
	b.once.Do(b.close)
	return nil
}

// withContextError is err, or the context's error with err when the request
// was cancelled or its deadline passed, which is what the read saw.
func withContextError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
		return fmt.Errorf("%w (%w)", ctxErr, err)
	}
	return err
}
