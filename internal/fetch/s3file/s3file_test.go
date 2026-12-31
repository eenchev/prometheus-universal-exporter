package s3file

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/filesource"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// fakeS3 answers the three calls of the S3 API an s3file read makes —
// HeadObject, GetObject and ListObjectsV2 — with path-style addressing, from
// objects in memory. It does not check signatures; it keeps each request's
// Authorization header, so a test can see which credentials and region
// signed it.
type fakeS3 struct {
	server *httptest.Server
	mu     sync.Mutex
	// buckets holds each bucket's objects by key.
	buckets map[string]map[string]*fakeObject
	// requests are the requests made, as "HEAD key", "GET key" and "LIST
	// prefix"; auth their Authorization headers.
	requests []string
	auth     []string
	// page is the most entries one listing answers, whatever it asks for.
	page int
	// denied is a bucket every request to which is answered 403, and
	// unavailable one every request to which is answered 503 SlowDown,
	// counted in unavailableRequests.
	denied              string
	unavailable         string
	unavailableRequests int
	// elsewhere is a bucket of the region eu-west-1.
	elsewhere string
	// tokens, when set, is what a listing that is cut says of the next page,
	// in place of its NextContinuationToken.
	tokens func(token string) string
	// afterList, when set, runs after each listing is answered.
	afterList func()
	// hold, when set, is waited on before a GetObject is answered.
	hold chan struct{}
}

type fakeObject struct {
	body     string
	modified time.Time
	etag     string
	// crc32 is the CRC32 checksum the store keeps of the object, base64,
	// as x-amz-checksum-crc32 sends it, and composite says it is of parts.
	crc32     string
	composite bool
	// encoding is the Content-Encoding it is stored with, and archived says
	// it is in an archive storage class: a GetObject is refused.
	encoding string
	archived bool
}

func newFakeS3(t *testing.T) *fakeS3 {
	t.Helper()
	f := &fakeS3{buckets: map[string]map[string]*fakeObject{}, page: 1000}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	// The SDK's default chain is the environment's and the shared files':
	// a test has its own, and asks no metadata service.
	for key, value := range map[string]string{
		"AWS_CONFIG_FILE": filepath.Join(t.TempDir(), "none"), "AWS_SHARED_CREDENTIALS_FILE": filepath.Join(t.TempDir(), "none"),
		"AWS_EC2_METADATA_DISABLED": "true", "AWS_ACCESS_KEY_ID": "", "AWS_SECRET_ACCESS_KEY": "", "AWS_SESSION_TOKEN": "",
		"AWS_REGION": "", "AWS_DEFAULT_REGION": "", "AWS_PROFILE": "", "AWS_WEB_IDENTITY_TOKEN_FILE": "", "AWS_ENDPOINT_URL": "", "AWS_ENDPOINT_URL_S3": "",
	} {
		t.Setenv(key, value)
	}
	t.Cleanup(func() { s3Clients.follow(nil, nil) })
	return f
}

// put stores an object, last modified at modified.
func (f *fakeS3) put(bucket, key, body string, modified time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.buckets[bucket] == nil {
		f.buckets[bucket] = map[string]*fakeObject{}
	}
	f.buckets[bucket][key] = &fakeObject{body: body, modified: modified.UTC().Truncate(time.Second), etag: fmt.Sprintf(`"%x"`, len(body)*7919+modified.Second())}
}

// made returns the requests made so far.
func (f *fakeS3) made() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func (f *fakeS3) serve(w http.ResponseWriter, r *http.Request) {
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	f.mu.Lock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	objects, exists := f.buckets[bucket]
	denied := bucket == f.denied
	unavailable := bucket == f.unavailable
	elsewhere := bucket == f.elsewhere
	if unavailable {
		f.unavailableRequests++
	}
	f.mu.Unlock()
	if denied {
		s3ErrorAnswer(w, r, http.StatusForbidden, "AccessDenied")
		return
	}
	if unavailable {
		s3ErrorAnswer(w, r, http.StatusServiceUnavailable, "SlowDown")
		return
	}
	if elsewhere {
		w.Header().Set("X-Amz-Bucket-Region", "eu-west-1")
		s3ErrorAnswer(w, r, http.StatusBadRequest, "AuthorizationHeaderMalformed")
		return
	}
	if !exists {
		s3ErrorAnswer(w, r, http.StatusNotFound, "NoSuchBucket")
		return
	}
	if key == "" && r.URL.Query().Get("list-type") == "2" {
		f.list(w, r, bucket, objects)
		return
	}
	if key == "" && r.Method == http.MethodHead {
		return
	}
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+key)
	object := objects[key]
	var o fakeObject
	if object != nil {
		o = *object
	}
	hold := f.hold
	f.mu.Unlock()
	if object == nil {
		s3ErrorAnswer(w, r, http.StatusNotFound, "NoSuchKey")
		return
	}
	if hold != nil && r.Method == http.MethodGet {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	if o.archived && r.Method == http.MethodGet {
		s3ErrorAnswer(w, r, http.StatusForbidden, "InvalidObjectState")
		return
	}
	if o.encoding != "" {
		w.Header().Set("Content-Encoding", o.encoding)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(o.body)))
	w.Header().Set("Last-Modified", o.modified.Format(http.TimeFormat))
	w.Header().Set("ETag", o.etag)
	if o.crc32 != "" && r.Header.Get("x-amz-checksum-mode") == "ENABLED" {
		w.Header().Set("x-amz-checksum-crc32", o.crc32)
		if o.composite {
			w.Header().Set("x-amz-checksum-type", "COMPOSITE")
		}
	}
	if r.Method == http.MethodGet {
		_, _ = w.Write([]byte(o.body))
	}
}

func s3ErrorAnswer(w http.ResponseWriter, r *http.Request, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		message := code
		if code == "AccessDenied" {
			// As S3 says it: the principal, and with it the account.
			message = "User: arn:aws:iam::123456789012:user/exporter is not authorized to perform: s3:GetObject"
		}
		_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message></Error>`, code, message)
	}
}

type fakeListResult struct {
	XMLName               xml.Name `xml:"ListBucketResult"`
	Name                  string   `xml:"Name"`
	Prefix                string   `xml:"Prefix"`
	KeyCount              int      `xml:"KeyCount"`
	MaxKeys               int      `xml:"MaxKeys"`
	IsTruncated           bool     `xml:"IsTruncated"`
	NextContinuationToken string   `xml:"NextContinuationToken,omitempty"`
	Contents              []struct {
		Key          string `xml:"Key"`
		LastModified string `xml:"LastModified"`
		ETag         string `xml:"ETag"`
		Size         int    `xml:"Size"`
	} `xml:"Contents"`
	CommonPrefixes []struct {
		Prefix string `xml:"Prefix"`
	} `xml:"CommonPrefixes"`
}

// list answers a ListObjectsV2 with the delimiter /, as S3 does: the
// objects directly under the prefix and the common prefixes below it, in
// key order, a page at a time, the continuation token being where the next
// page starts.
func (f *fakeS3) list(w http.ResponseWriter, r *http.Request, bucket string, objects map[string]*fakeObject) {
	q := r.URL.Query()
	prefix := q.Get("prefix")
	maxKeys, _ := strconv.Atoi(q.Get("max-keys"))
	start, _ := strconv.Atoi(q.Get("continuation-token"))
	f.mu.Lock()
	f.requests = append(f.requests, "LIST "+prefix)
	page := min(maxKeys, f.page)
	type item struct {
		key    string
		object *fakeObject
	}
	seen := map[string]bool{}
	var items []item
	for key, object := range objects {
		rest, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		if dir, _, nested := strings.Cut(rest, "/"); nested && q.Get("delimiter") == "/" {
			if !seen[dir] {
				seen[dir] = true
				items = append(items, item{key: prefix + dir + "/"})
			}
			continue
		}
		o := *object
		items = append(items, item{key: key, object: &o})
	}
	after, tokens := f.afterList, f.tokens
	f.mu.Unlock()
	sort.Slice(items, func(i, j int) bool { return items[i].key < items[j].key })
	result := fakeListResult{Name: bucket, Prefix: prefix, MaxKeys: maxKeys}
	end := min(start+page, len(items))
	for _, it := range items[min(start, len(items)):end] {
		if it.object == nil {
			result.CommonPrefixes = append(result.CommonPrefixes, struct {
				Prefix string `xml:"Prefix"`
			}{it.key})
			continue
		}
		result.Contents = append(result.Contents, struct {
			Key          string `xml:"Key"`
			LastModified string `xml:"LastModified"`
			ETag         string `xml:"ETag"`
			Size         int    `xml:"Size"`
		}{it.key, it.object.modified.Format("2006-01-02T15:04:05.000Z"), it.object.etag, len(it.object.body)})
	}
	result.KeyCount = len(result.Contents) + len(result.CommonPrefixes)
	if end < len(items) {
		result.IsTruncated, result.NextContinuationToken = true, strconv.Itoa(end)
		if tokens != nil {
			result.NextContinuationToken = tokens(result.NextContinuationToken)
		}
	}
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(result)
	if after != nil {
		after()
	}
}

// s3Credentials writes static credential files and returns the request
// keys that name them.
func s3Credentials(t *testing.T, id string) func(*model.RequestConfig) {
	t.Helper()
	dir := t.TempDir()
	idFile := testutil.WriteIn(t, dir, "id", id+"\n")
	secretFile := testutil.WriteIn(t, dir, "secret", "s3cret\n")
	return func(r *model.RequestConfig) {
		testutil.EditOwn(r, func(o *S3FileConfig) { o.AccessKeyIDFile, o.SecretAccessKeyFile = idFile, secretFile })
	}
}

// collector is a validated s3file collector of the fake store reading
// path under /exports/app with static credentials, changed by change
// first.
func (f *fakeS3) collector(t *testing.T, name, path string, change ...func(*model.RequestConfig)) *model.Collector {
	t.Helper()
	c := model.Collector{
		Name:          name,
		Request:       model.RequestConfig{Type: fetch.RequestTypeS3File, Root: "/exports/app", Path: path, Own: S3FileConfig{Endpoint: f.server.URL, PathStyle: true, Region: "eu-west-1"}},
		Transform:     model.TransformConfig{Type: "prometheus"},
		ErrorHandling: model.ErrorHandling{OnFetchError: "fail", OnDecodeError: "fail", OnTransformError: "fail"},
	}
	s3Credentials(t, "AKIDTEST")(&c.Request)
	for _, fn := range change {
		fn(&c.Request)
	}
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	return &c
}

// An object is read as a file is: its body is the response's, with no
// status, and its size, modification time and entity tag are the
// Content-Length, Last-Modified and ETag headers transforms see. The request
// is path-style, to the configured endpoint, and signed with the access key
// of the credential files for the configured region.
func TestS3FileReadsAnObjectAsAFile(t *testing.T) {
	f := newFakeS3(t)
	modified := time.Date(2026, 10, 1, 12, 30, 0, 0, time.UTC)
	f.put("metrics", "exports/app/status.prom", "up 1\n", modified)
	c := f.collector(t, "objects", "status.prom", s3Credentials(t, "AKIDFROMFILE"))
	resp, err := fetch.FetchCollector(context.Background(), "s3://metrics", c, fetch.RequestOverrides{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Body) != "up 1\n" || !resp.NoStatus || resp.Target != "s3://metrics" {
		t.Fatalf("body %q, no status %v, target %q", resp.Body, resp.NoStatus, resp.Target)
	}
	f.mu.Lock()
	etag := f.buckets["metrics"]["exports/app/status.prom"].etag
	auth := slices.Clone(f.auth)
	f.mu.Unlock()
	for header, want := range map[string]string{"Content-Length": "5", "Last-Modified": modified.Format(http.TimeFormat), "ETag": etag, "Content-Type": "text/plain; version=0.0.4"} {
		if got := resp.Headers.Get(header); got != want {
			t.Errorf("%s: %q, want %q", header, got, want)
		}
	}
	if got := f.made(); !slices.Equal(got, []string{"HEAD exports/app/status.prom", "GET exports/app/status.prom"}) {
		t.Errorf("requests %v, want a HeadObject and a GetObject of the key", got)
	}
	for _, a := range auth {
		if !strings.Contains(a, "Credential=AKIDFROMFILE/") || !strings.Contains(a, "/eu-west-1/s3/aws4_request") {
			t.Errorf("Authorization %q, want SigV4 with the file's access key for eu-west-1", a)
		}
	}
	if label, err := fetch.RequestLabelFor("metrics", c, fetch.RequestOverrides{}); err != nil || label != "s3://metrics/exports/app/status.prom" {
		t.Errorf("url label %q, %v", label, err)
	}
	if fetch.RequestMethodFor(c, fetch.RequestOverrides{}) != "READ" || fetch.FetchStage(c) != "s3" {
		t.Errorf("method %q, stage %q", fetch.RequestMethodFor(c, fetch.RequestOverrides{}), fetch.FetchStage(c))
	}
}

// The credential files are read at every request, so a rotated key is used
// by the next scrape, with the client and its connections kept.
func TestS3FileReadsItsCredentialFilesAtEveryRequest(t *testing.T) {
	f := newFakeS3(t)
	f.put("metrics", "exports/app/a.prom", "a 1\n", time.Now())
	c := f.collector(t, "rotated", "a.prom", s3Credentials(t, "AKIDFIRST"))
	if _, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s3FileRequest(c).AccessKeyIDFile, []byte("AKIDSECOND\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	auth := slices.Clone(f.auth)
	f.mu.Unlock()
	if len(auth) != 4 || !strings.Contains(auth[1], "Credential=AKIDFIRST/") || !strings.Contains(auth[3], "Credential=AKIDSECOND/") {
		t.Fatalf("Authorization headers %q, want the first key and then the rotated one", auth)
	}
	if err := os.WriteFile(s3FileRequest(c).AccessKeyIDFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "request.access_key_id_file "+s3FileRequest(c).AccessKeyIDFile+" is empty") {
		t.Fatalf("err=%v, want the empty key file named", err)
	}
	if warnings := fetch.FileWarnings(c, nil); len(warnings) != 1 || !strings.Contains(warnings[0], "is empty") {
		t.Errorf("--dry-run warnings %q, want the empty key file", warnings)
	}
}

// Without credential files, the SDK's default chain finds the credentials:
// here the environment's, with the region the environment names when the
// collector sets none.
func TestS3FileTakesTheSDKsDefaultCredentialsAndRegion(t *testing.T) {
	f := newFakeS3(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDFROMENV")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "envsecret")
	t.Setenv("AWS_REGION", "ap-south-2")
	f.put("metrics", "exports/app/a.prom", "a 1\n", time.Now())
	c := f.collector(t, "chain", "a.prom", func(r *model.RequestConfig) {
		testutil.EditOwn(r, func(o *S3FileConfig) { o.Region, o.AccessKeyIDFile, o.SecretAccessKeyFile = "", "", "" })
	})
	if _, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	auth := f.auth[0]
	f.mu.Unlock()
	if !strings.Contains(auth, "Credential=AKIDFROMENV/") || !strings.Contains(auth, "/ap-south-2/s3/") {
		t.Fatalf("Authorization %q, want the environment's key and region", auth)
	}
	if fetch.FileWarnings(c, nil) != nil {
		t.Error("--dry-run warns of a collector without credential files")
	}
}

// With request.files, the objects directly under the prefix whose names
// match are read as a localfile collector reads a directory's files, each on
// its own and with its modification time. A key below a further / is in a
// subdirectory, and the key of the prefix itself a console's folder
// marker: neither is a file. The listing is paged, and describes every
// object it lists, so no object is asked a HeadObject.
func TestS3FileReadsTheMatchingObjectsUnderAPrefix(t *testing.T) {
	f := newFakeS3(t)
	f.page = 2
	modified := time.Date(2026, 9, 30, 8, 0, 0, 0, time.UTC)
	for _, key := range []string{"exports/app/", "exports/app/a.prom", "exports/app/b.prom", "exports/app/notes.txt", "exports/app/old/c.prom", "exports/app/z.prom", "exports/other.prom"} {
		f.put("metrics", key, strings.TrimSuffix(filepath.Base(key), ".prom")+" 1\n", modified)
	}
	c := f.collector(t, "textfiles", "", func(r *model.RequestConfig) { r.Files = []string{"*.prom"} })
	resp, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	read := resp.Directory
	if read == nil {
		t.Fatal("no directory read")
	}
	var names []string
	for _, file := range read.Files {
		if file.Err != nil {
			t.Errorf("%s: %v", file.Name, file.Err)
			continue
		}
		names = append(names, file.Name)
		if want := strings.TrimSuffix(file.Name, ".prom") + " 1\n"; string(file.Response.Body) != want || !file.ModTime.Equal(modified) || file.Response.Target != "metrics" {
			t.Errorf("%s: body %q, modified %v, target %q", file.Name, file.Response.Body, file.ModTime, file.Response.Target)
		}
	}
	if !slices.Equal(names, []string{"a.prom", "b.prom", "z.prom"}) || read.Matched != 3 {
		t.Errorf("read %v (matched %d), want a.prom, b.prom and z.prom", names, read.Matched)
	}
	var lists, heads int
	for _, request := range f.made() {
		switch {
		case request == "LIST exports/app/":
			lists++
		case strings.HasPrefix(request, "HEAD "):
			heads++
		}
	}
	if lists != 3 || heads != 0 {
		t.Errorf("requests %v: %d listings of exports/app/, %d HeadObjects; want the six entries in pages of two and no HeadObject", f.made(), lists, heads)
	}
	if label, err := fetch.RequestLabelFor("s3://metrics", c, fetch.RequestOverrides{}); err != nil || label != "s3://metrics/exports/app/" {
		t.Errorf("url label %q, %v", label, err)
	}
	if err := fetch.CheckOverrideParams(c, map[string][]string{"path": {"a.prom"}}); err == nil {
		t.Error("a collector reading a prefix took a path parameter")
	}
}

// An object replaced between the listing and its read is read again,
// described by its own answers rather than the listing's: the read
// succeeds with the new object.
func TestS3FileReadsAgainAnObjectReplacedSinceTheListing(t *testing.T) {
	f := newFakeS3(t)
	f.put("metrics", "exports/app/a.prom", "a 1\n", time.Now().Add(-time.Hour))
	f.afterList = func() { f.put("metrics", "exports/app/a.prom", "a 22\n", time.Now()) }
	c := f.collector(t, "replaced", "", func(r *model.RequestConfig) { r.Files = []string{"*.prom"} })
	resp, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if files := resp.Directory.Files; len(files) != 1 || files[0].Err != nil || string(files[0].Response.Body) != "a 22\n" {
		t.Fatalf("files %+v, want the replaced object read", files)
	}
	if got := f.made(); !slices.Equal(got, []string{"LIST exports/app/", "GET exports/app/a.prom", "HEAD exports/app/a.prom", "GET exports/app/a.prom"}) {
		t.Errorf("requests %v, want the object read again after a HeadObject", got)
	}
}

// A missing object, a missing bucket and a bucket the credentials may not
// read each fail the scrape saying so, naming the key and the bucket.
func TestS3FileFailuresNameTheObjectAndTheBucket(t *testing.T) {
	f := newFakeS3(t)
	f.put("metrics", "exports/app/a.prom", "a 1\n", time.Now())
	f.put("locked", "exports/app/a.prom", "a 1\n", time.Now())
	f.denied = "locked"
	for _, tc := range []struct{ target, path, want string }{
		{"metrics", "gone.prom", "file /exports/app/gone.prom does not exist (in s3://metrics)"},
		{"nowhere", "a.prom", "the bucket does not exist"},
		{"locked", "a.prom", "access denied (403): the credentials need s3:GetObject on the object"},
	} {
		c := f.collector(t, "failing", tc.path)
		_, err := fetch.FetchCollector(context.Background(), tc.target, c, fetch.RequestOverrides{}, nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "(in s3://"+tc.target+")") {
			t.Errorf("%s/%s: err=%v, want %q and the bucket", tc.target, tc.path, err, tc.want)
		}
		if refused := errors.Is(err, fetch.ErrCredentialRefused); refused != (tc.target == "locked") {
			t.Errorf("%s/%s: a refused credential %t: %v", tc.target, tc.path, refused, err)
		}
	}
}

// An archived object is refused with a 403 that is not about the
// credentials, and a bucket of another region with an answer that names it
// in a header alone when it has no body: each failure says so.
func TestS3FileNamesAnArchivedObjectAndABucketsRegion(t *testing.T) {
	f := newFakeS3(t)
	f.put("metrics", "exports/app/ice.prom", "a 1\n", time.Now())
	f.buckets["metrics"]["exports/app/ice.prom"].archived = true
	f.elsewhere = "abroad"
	for target, want := range map[string]string{
		"metrics": "the object is archived, in a storage class such as GLACIER, and cannot be read until it is restored",
		"abroad":  "the bucket is in the region eu-west-1 and the request was signed for us-east-1; set request.region to eu-west-1",
	} {
		_, err := fetch.FetchCollector(context.Background(), target, f.collector(t, "failing", "ice.prom", func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *S3FileConfig) { o.Region = "us-east-1" })
		}), fetch.RequestOverrides{}, nil)
		if err == nil || !strings.Contains(model.CallerText(err), want) || errors.Is(err, fetch.ErrCredentialRefused) || strings.Contains(err.Error(), "credentials need") {
			t.Errorf("%s: %v, want %q", target, err, want)
		}
	}
}

// An object stored with the Content-Encoding gzip is read decompressed, its
// checksum, of what is stored, checked and the response limit applied to what
// it holds. One that says gzip and is not is read as it is, as is one that
// says nothing.
func TestS3FileDecompressesAnObjectStoredWithGzip(t *testing.T) {
	f := newFakeS3(t)
	zip := func(body string) string {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_, _ = w.Write([]byte(body))
		_ = w.Close()
		return b.String()
	}
	good, large := zip("up 1\n"), zip(strings.Repeat("# filler\n", 1000))
	for name, o := range map[string]struct{ body, encoding, sum string }{
		"good": {good, "gzip", crc32Of(good)}, "chunked": {good, "aws-chunked,GZIP", ""}, "bad": {good, "gzip", crc32Of("other")},
		"plain": {"up 1\n", "gzip", ""}, "empty": {"", "gzip", ""}, "raw": {good, "", ""}, "cut": {good[:len(good)-4], "gzip", ""}, "large": {large, "gzip", ""},
	} {
		f.put("metrics", "exports/app/"+name+".prom", o.body, time.Now())
		stored := f.buckets["metrics"]["exports/app/"+name+".prom"]
		stored.encoding, stored.crc32 = o.encoding, o.sum
	}
	for name, want := range map[string]struct{ body, fails string }{
		"good": {body: "up 1\n"}, "chunked": {body: "up 1\n"}, "plain": {body: "up 1\n"}, "empty": {}, "raw": {body: good},
		"bad": {fails: "checksum did not match"}, "cut": {fails: "unexpected EOF"}, "large": {fails: "response size exceeds limit 2000"},
	} {
		c := f.collector(t, "zipped", name+".prom")
		c.Limits.MaxResponseBytes = 2000
		resp, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{}, nil)
		if want.fails != "" {
			if err == nil || !strings.Contains(err.Error(), want.fails) {
				t.Errorf("%s: %v, want %q", name, err, want.fails)
			}
			continue
		}
		if err != nil || string(resp.Body) != want.body {
			t.Errorf("%s: %v, %+v", name, err, resp)
		}
	}
}

// Each request is sent once: a 503 SlowDown, which the SDK's own retryer
// would try three times, fails the read at the first answer, and the next
// scrape tries again.
func TestS3FileSendsEachRequestOnce(t *testing.T) {
	f := newFakeS3(t)
	f.put("busy", "exports/app/a.prom", "a 1\n", time.Now())
	f.unavailable = "busy"
	c := f.collector(t, "busy", "a.prom")
	if _, err := fetch.FetchCollector(context.Background(), "busy", c, fetch.RequestOverrides{}, nil); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("%v, want the 503", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unavailableRequests != 1 {
		t.Fatalf("%d requests, want 1", f.unavailableRequests)
	}
}

// The response limit and max_age hold for an object as for a file.
func TestS3FileHoldsAnObjectToTheResponseLimitAndMaxAge(t *testing.T) {
	f := newFakeS3(t)
	f.put("metrics", "exports/app/big.prom", strings.Repeat("x", 2048), time.Now())
	f.put("metrics", "exports/app/stale.prom", "a 1\n", time.Now().Add(-3*time.Hour))
	c := f.collector(t, "limited", "big.prom", func(r *model.RequestConfig) {
		r.MaxAge = model.Duration(time.Hour)
	})
	c.Limits.MaxResponseBytes = 1024
	if _, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{}, nil); !errors.Is(err, model.ErrLimitExceeded) {
		t.Errorf("an object over the limit: err=%v, want ErrLimitExceeded", err)
	}
	_, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{Path: "stale.prom", PathSet: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "longer than request.max_age 1h0m0s") {
		t.Errorf("a stale object: err=%v, want it refused for its age", err)
	}
}

// A path parameter names the object as it names a file, held to localfile's
// rules.
func TestS3FilePathParametersNameTheObject(t *testing.T) {
	f := newFakeS3(t)
	f.put("metrics", "exports/app/nightly.json", `{"ok":1}`, time.Now())
	c := f.collector(t, "jobs", "{{param_job}}.json")
	resp, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{Params: map[string]string{"param_job": "nightly"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Body) != `{"ok":1}` {
		t.Fatalf("body %q", resp.Body)
	}
	if _, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{Params: map[string]string{"param_job": "../x"}}, nil); err == nil {
		t.Error("a path parameter with / in it was taken")
	}
	if label, _ := fetch.RequestLabelFor("metrics", c, fetch.RequestOverrides{}); label != "s3://metrics/exports/app/{{param_job}}.json" {
		t.Errorf("url label %q, want the placeholder kept", label)
	}
}

// The probe's deadline holds for a store that does not answer.
func TestS3FileReturnsAtTheProbesDeadline(t *testing.T) {
	f := newFakeS3(t)
	f.put("metrics", "exports/app/a.prom", "a 1\n", time.Now())
	f.hold = make(chan struct{})
	defer close(f.hold)
	c := f.collector(t, "slow", "a.prom")
	start := time.Now()
	_, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{Timeout: 200 * time.Millisecond}, nil)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
		t.Fatalf("err=%v after %s, want the deadline", err, time.Since(start))
	}
}

// A target is a bucket, written as it is or as s3://bucket, and nothing
// else: a key, a query, another scheme or a name no bucket has is refused.
func TestS3FileTargetIsABucket(t *testing.T) {
	c := &model.Collector{Name: "t", Request: model.RequestConfig{Type: fetch.RequestTypeS3File, Root: "/"}}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ target, bucket string }{{"metrics", "metrics"}, {"s3://metrics", "metrics"}, {" s3://my.bucket-1/ ", "my.bucket-1"}} {
		if got, err := parseS3Target(tc.target); err != nil || got != tc.bucket {
			t.Errorf("%q: bucket %q, %v; want %q", tc.target, got, err, tc.bucket)
		}
		if err := fetch.CheckTarget(c, tc.target, false); err != nil {
			t.Errorf("%q refused: %v", tc.target, err)
		}
	}
	for _, target := range []string{"s3://metrics/key.prom", "metrics?x=1", "https://metrics", "Metrics", "ab", "a..b", "-ab", "user@metrics"} {
		if err := fetch.CheckTarget(c, target, false); err == nil {
			t.Errorf("%q taken as a bucket", target)
		}
		if fetch.DisplayTarget(c, target) != "<invalid target>" {
			t.Errorf("%q shown as %q", target, fetch.DisplayTarget(c, target))
		}
	}
	if err := fetch.CheckTarget(c, "", false); !errors.Is(err, fetch.ErrMissingTarget) {
		t.Errorf("no target: %v, want it required", err)
	}
}

// allowed_targets and denied_targets name buckets, and a bucket they refuse
// is refused before anything is sent; an address in them names no bucket
// and is refused at load.
func TestS3FileTargetListsNameBuckets(t *testing.T) {
	f := newFakeS3(t)
	f.put("metrics-prod", "exports/app/a.prom", "a 1\n", time.Now())
	c := f.collector(t, "listed", "a.prom", func(r *model.RequestConfig) {
		r.AllowedTargets = []string{"metrics-*"}
		r.DeniedTargets = []string{"metrics-secret"}
	})
	if _, err := fetch.FetchCollector(context.Background(), "metrics-prod", c, fetch.RequestOverrides{}, nil); err != nil {
		t.Errorf("an allowed bucket: %v", err)
	}
	for _, bucket := range []string{"metrics-secret", "other"} {
		before := len(f.made())
		if _, err := fetch.FetchCollector(context.Background(), bucket, c, fetch.RequestOverrides{}, nil); !errors.Is(err, fetch.ErrTargetRefused) {
			t.Errorf("%s: err=%v, want it refused", bucket, err)
		}
		if len(f.made()) != before {
			t.Errorf("%s: a request was sent for a refused bucket", bucket)
		}
	}
	fetchtest.RequireRefusalTraced(t, c, "metrics-secret", filesource.ReadMethod, "s3://metrics-secret/exports/app/a.prom")
	bad := model.Collector{Name: "nets", Request: model.RequestConfig{Type: fetch.RequestTypeS3File, Root: "/", AllowedTargets: []string{"10.0.0.0/8"}}}
	if err := fetch.ValidateRequest(&bad); err == nil || !strings.Contains(err.Error(), "name buckets") {
		t.Errorf("an address in allowed_targets: %v", err)
	}
}

// The keys of an s3file collector are held to their rules at load.
func TestS3FileValidation(t *testing.T) {
	valid := model.RequestConfig{Type: fetch.RequestTypeS3File, Root: "/exports", Path: "a.prom"}
	for _, tc := range []struct {
		name   string
		change func(*model.RequestConfig)
		want   string
	}{
		{"no root", func(r *model.RequestConfig) { r.Root = "" }, "request.root is required"},
		{"relative root", func(r *model.RequestConfig) { r.Root = "exports" }, "must be an absolute path"},
		{"path above root", func(r *model.RequestConfig) { r.Path = "../a.prom" }, "leads outside request.root"},
		{"region", func(r *model.RequestConfig) { testutil.EditOwn(r, func(o *S3FileConfig) { o.Region = "eu west" }) }, "is not a region"},
		{"endpoint scheme", func(r *model.RequestConfig) { testutil.EditOwn(r, func(o *S3FileConfig) { o.Endpoint = "minio:9000" }) }, "is not an http:// or https:// URL"},
		{"endpoint path", func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *S3FileConfig) { o.Endpoint = "https://minio.example/bucket" })
		}, "has a user, a path, a query or a fragment"},
		{"half a key", func(r *model.RequestConfig) { testutil.EditOwn(r, func(o *S3FileConfig) { o.AccessKeyIDFile = "/id" }) }, "without the other"},
		{"token alone", func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *S3FileConfig) { o.SessionTokenFile = "/token" })
		}, "the token is the temporary access key's"},
		{"blank file", func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *S3FileConfig) { o.AccessKeyIDFile, o.SecretAccessKeyFile = " ", "/s" })
		}, "written with blanks alone"},
		{"placeholder", func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *S3FileConfig) { o.AccessKeyIDFile, o.SecretAccessKeyFile = "/{{param_x}}", "/s" })
		}, "has a placeholder"},
		{"another type's key", func(r *model.RequestConfig) { r.Username = "metrics" }, "request.username, which does not apply"},
		{"path and files", func(r *model.RequestConfig) { r.Files = []string{"*.prom"} }, "sets both request.path and request.files"},
	} {
		c := model.Collector{Name: "v", Request: valid}
		tc.change(&c.Request)
		if err := fetch.ValidateRequest(&c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v, want %q", tc.name, err, tc.want)
		}
	}
	for _, change := range []func(*model.RequestConfig){
		func(r *model.RequestConfig) { r.Root = "/" },
		func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *S3FileConfig) { o.Endpoint, o.PathStyle, o.Region = "http://127.0.0.1:9000/", true, "auto" })
		},
		func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *S3FileConfig) {
				o.AccessKeyIDFile, o.SecretAccessKeyFile, o.SessionTokenFile = "/id", "/s", "/t"
			})
		},
	} {
		c := model.Collector{Name: "v", Request: valid}
		change(&c.Request)
		if err := fetch.ValidateRequest(&c); err != nil {
			t.Errorf("%+v refused: %v", c.Request, err)
		}
	}
}

// A static target may set path and timeout, and its path is held to the
// rules of a file's.
func TestS3FileStaticTargetRequest(t *testing.T) {
	c := &model.Collector{Name: "st", Request: model.RequestConfig{Type: fetch.RequestTypeS3File, Root: "/exports"}}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	ok := &model.StaticTarget{Name: "a", Request: model.TargetRequestConfig{Path: "a.prom", PathSet: true}}
	if err := fetch.CheckTargetRequest(ok, c); err != nil {
		t.Errorf("a path: %v", err)
	}
	above := &model.StaticTarget{Name: "b", Request: model.TargetRequestConfig{Path: "../a.prom", PathSet: true}}
	if err := fetch.CheckTargetRequest(above, c); err == nil || !strings.Contains(err.Error(), "leads outside request.root") {
		t.Errorf("a path above root: %v", err)
	}
}

// A reload that leaves no collector with a client's settings drops the
// client; one that keeps them keeps it.
func TestS3FileClientsFollowTheConfiguration(t *testing.T) {
	f := newFakeS3(t)
	f.put("metrics", "exports/app/a.prom", "a 1\n", time.Now())
	c := f.collector(t, "followed", "a.prom")
	if _, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		s3Clients.mu.Lock()
		defer s3Clients.mu.Unlock()
		return len(s3Clients.clients)
	}
	fetch.FollowConfiguration([]model.Collector{*c}, nil)
	if count() != 1 {
		t.Fatalf("%d clients kept for the collector in force, want 1", count())
	}
	other := *c
	testutil.EditOwn(&other.Request, func(o *S3FileConfig) { o.Region = "us-west-2" })
	fetch.FollowConfiguration([]model.Collector{other}, nil)
	if count() != 0 {
		t.Fatalf("%d clients kept after the reload, want none", count())
	}
}

// What the store said is the operator's: S3's AccessDenied names the
// principal the request was made as, and with it the account. A probe's
// caller is told the operation, the status and the store's code, and the
// advice; the error, which the log shows, has the message. Without
// credentials the SDK's chain says which sources it tried, which the
// caller is not told either.
func TestS3FilesCallerIsToldTheStoresCodeAndNotItsMessage(t *testing.T) {
	f := newFakeS3(t)
	f.put("metrics", "exports/app/a.prom", "a 1\n", time.Now())
	f.put("locked", "exports/app/a.prom", "a 1\n", time.Now())
	f.denied = "locked"
	directory := func(r *model.RequestConfig) { r.Files = []string{"*.prom"} }
	for _, tc := range []struct {
		target, path string
		change       []func(*model.RequestConfig)
		told         string
	}{
		// A listing's answer has a body, with the message.
		{"locked", "", []func(*model.RequestConfig){directory}, "access denied (403): the credentials need s3:GetObject on the object, and s3:ListBucket on the bucket for a missing object to be told apart and for a directory to be listed: operation error S3: ListObjectsV2, the store answered 403 AccessDenied; its message is in the exporter's log"},
		// A HeadObject's has none: the SDK names the status.
		{"locked", "a.prom", nil, "operation error S3: HeadObject, the store answered 403 Forbidden; its message is in the exporter's log"},
		{"nowhere", "a.prom", nil, "the bucket does not exist: operation error S3: HeadBucket, the store answered 404 NotFound; its message is in the exporter's log"},
	} {
		_, err := fetch.FetchCollector(context.Background(), tc.target, f.collector(t, "failing", tc.path, tc.change...), fetch.RequestOverrides{}, nil)
		if err == nil || tc.path == "" && !strings.Contains(err.Error(), "arn:aws:iam::123456789012") {
			t.Fatalf("%s: err=%v, want the store's message in the error", tc.target, err)
		}
		if told := model.CallerText(err); !strings.Contains(told, tc.told) || strings.Contains(told, "123456789012") {
			t.Errorf("%s: the caller is told %q, want %q in it", tc.target, told, tc.told)
		}
	}

	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "none"))
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "none"))
	c := f.collector(t, "chain", "a.prom", func(r *model.RequestConfig) {
		testutil.EditOwn(r, func(o *S3FileConfig) { o.AccessKeyIDFile, o.SecretAccessKeyFile = "", "" })
	})
	_, err := fetch.FetchCollector(context.Background(), "metrics", c, fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "get identity") {
		t.Fatalf("no credentials: err=%v, want the SDK's words", err)
	}
	if told := model.CallerText(err); !strings.Contains(told, "operation error S3: HeadObject, the AWS SDK found no credentials it could use; which it tried is in the exporter's log") || strings.Contains(told, "get identity") {
		t.Errorf("no credentials: the caller is told %q", told)
	}
}

// An object's url label, which a debug report's request line shows, is its
// s3:// URL with the key escaped as a URL's path is: a space is %20.
func TestAnS3FileLabelIsAnEscapedURL(t *testing.T) {
	f := newFakeS3(t)
	c := f.collector(t, "spaced", "my app.prom", s3Credentials(t, "AKIDFROMFILE"))
	if label, err := fetch.RequestLabelFor("metrics", c, fetch.RequestOverrides{}); err != nil || label != "s3://metrics/exports/app/my%20app.prom" {
		t.Errorf("url label %q, %v", label, err)
	}
}

// A read's span tells how many objects it read and how many bytes they
// were, an object's and a prefix's alike; never a key. Each call of the API
// the read makes is a request of the trace, to the store's endpoint.
func TestAnS3FileReadsSpanTellsItsFacts(t *testing.T) {
	f := newFakeS3(t)
	modified := time.Date(2026, 9, 30, 8, 0, 0, 0, time.UTC)
	f.put("metrics", "exports/app/a.prom", "a 1\n", modified)
	f.put("metrics", "exports/app/b.prom", "b 22\n", modified)
	for _, tc := range []struct {
		c    *model.Collector
		want map[string]string
	}{
		{f.collector(t, "object", "a.prom"), map[string]string{"s3file.objects": "1", "s3file.bytes": "4"}},
		{f.collector(t, "prefix", "", func(r *model.RequestConfig) { r.Files = []string{"*.prom"} }), map[string]string{"s3file.objects": "2", "s3file.bytes": "9"}},
	} {
		ctx, trace := fetch.WithSpanTrace(context.Background())
		if _, err := fetch.FetchCollector(ctx, "metrics", tc.c, fetch.RequestOverrides{}, nil); err != nil {
			t.Fatal(err)
		}
		requests := trace.Requests()
		if len(requests) < 2 || requests[0].Method != "READ" {
			t.Fatalf("%s: traced %+v, want the READ first", tc.c.Name, requests)
		}
		fetchtest.RequireFacts(t, tc.c.Name, fetchtest.FactsOf(t, requests[0]), tc.want)
		// Each call of the API is a request of its own, to the store's
		// endpoint, with its status, within the read.
		for _, r := range requests[1:] {
			if (r.Method != http.MethodGet && r.Method != http.MethodHead) || !strings.HasPrefix(r.URL, f.server.URL+"/metrics") || r.Status != http.StatusOK || r.Failed {
				t.Errorf("%s: a call traced as %+v", tc.c.Name, r)
			}
			if r.Start().Before(requests[0].Start()) || r.Start().Add(r.Duration).After(requests[0].Start().Add(requests[0].Duration)) {
				t.Errorf("%s: the call %s %s lies outside the read", tc.c.Name, r.Method, r.URL)
			}
		}
	}
}

// crc32Of is the CRC32 checksum of body as S3 sends it, base64.
func crc32Of(body string) string {
	sum := crc32.ChecksumIEEE([]byte(body))
	return base64.StdEncoding.EncodeToString([]byte{byte(sum >> 24), byte(sum >> 16), byte(sum >> 8), byte(sum)})
}

// An object's checksum is checked as it is read, by default: an object the
// store's checksum matches is read, and one it does not fails the read; an
// object without a checksum is read. checksums off reads the mismatched one;
// checksums required fails an object without a checksum, or with one of its
// parts alone, and reads one with a checksum of it whole.
func TestS3FileChecksAnObjectsChecksum(t *testing.T) {
	f := newFakeS3(t)
	modified := time.Date(2026, 10, 1, 12, 30, 0, 0, time.UTC)
	put := func(key, body, sum string, composite bool) {
		f.put("metrics", "exports/app/"+key, body, modified)
		f.mu.Lock()
		f.buckets["metrics"]["exports/app/"+key].crc32 = sum
		f.buckets["metrics"]["exports/app/"+key].composite = composite
		f.mu.Unlock()
	}
	put("good.prom", "up 1\n", crc32Of("up 1\n"), false)
	put("bad.prom", "up 1\n", crc32Of("up 0\n"), false)
	put("none.prom", "up 1\n", "", false)
	put("parts.prom", "up 1\n", crc32Of("up 1\n")+"-2", true)
	// A store that says no type of its checksums still marks the parts'.
	put("untyped.prom", "up 1\n", crc32Of("up 1\n")+"-2", false)
	read := func(path, checksums string) error {
		c := f.collector(t, "objects", path, func(r *model.RequestConfig) { testutil.EditOwn(r, func(o *S3FileConfig) { o.Checksums = checksums }) })
		_, err := fetch.FetchCollector(context.Background(), "s3://metrics", c, fetch.RequestOverrides{}, nil)
		return err
	}
	for _, tc := range []struct {
		path, checksums string
		fails           string
	}{
		{"good.prom", "", ""},
		{"bad.prom", "", "checksum did not match"},
		{"none.prom", "", ""},
		{"bad.prom", "when_present", "checksum did not match"},
		{"bad.prom", "off", ""},
		{"none.prom", "required", "sent no checksum of the whole object"},
		{"parts.prom", "required", "sent no checksum of the whole object"},
		{"untyped.prom", "required", "sent no checksum of the whole object"},
		{"untyped.prom", "", ""},
		{"good.prom", "required", ""},
	} {
		err := read(tc.path, tc.checksums)
		if (tc.fails == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.fails) {
			t.Errorf("%s with checksums %q: %v, want %q", tc.path, tc.checksums, err, tc.fails)
		}
	}
	c := &model.Collector{Name: "objects", Request: model.RequestConfig{Type: fetch.RequestTypeS3File, Root: "/r", Path: "a", Own: S3FileConfig{Checksums: "md5"}}}
	if err := fetch.ValidateRequest(c); err == nil || !strings.Contains(err.Error(), "request.checksums") {
		t.Errorf("checksums md5: %v", err)
	}
}

// A store other than AWS lists an object's modification time with its
// fraction of a second, which the object's own answers leave out: it is the
// same object, read once.
func TestS3FileReadsAnObjectListedWithAFractionOnce(t *testing.T) {
	f := newFakeS3(t)
	f.put("metrics", "exports/app/a.prom", "a 1\n", time.Now().Add(-time.Hour))
	f.buckets["metrics"]["exports/app/a.prom"].modified = time.Date(2026, 10, 1, 12, 30, 0, 123e6, time.UTC)
	c := f.collector(t, "fraction", "", func(r *model.RequestConfig) { r.Files = []string{"*.prom"} })
	resp, err := fetch.FetchCollector(context.Background(), "S3://metrics", c, fetch.RequestOverrides{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if files := resp.Directory.Files; len(files) != 1 || files[0].Err != nil {
		t.Fatalf("files %+v", files)
	}
	if got := f.made(); !slices.Equal(got, []string{"LIST exports/app/", "GET exports/app/a.prom"}) {
		t.Errorf("requests %v, want the object read once", got)
	}
}

// A request's Accept-Encoding is sent, so that no gzip is asked for, and is
// not among the headers it signs: Google Cloud Storage rewrites it before it
// checks the signature.
func TestS3FileDoesNotSignAcceptEncoding(t *testing.T) {
	f := newFakeS3(t)
	f.put("metrics", "exports/app/a.prom", "a 1\n", time.Now())
	var sent []string
	serve := f.server.Config.Handler
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		sent = append(sent, r.Method+" "+r.Header.Get("Accept-Encoding"))
		f.mu.Unlock()
		serve.ServeHTTP(w, r)
	})
	if _, err := fetch.FetchCollector(context.Background(), "metrics", f.collector(t, "unsigned", "a.prom"), fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(sent, []string{"HEAD identity", "GET identity"}) {
		t.Errorf("sent %v", sent)
	}
	for _, auth := range f.auth {
		if !strings.Contains(auth, "SignedHeaders=") || strings.Contains(auth, "accept-encoding") {
			t.Errorf("signed %q", auth)
		}
	}
}

// A store that says more objects follow, but not how to ask for them, or
// gives the token it was just sent, fails the read: the objects after the
// page would otherwise be missing, or the page's read again, without a word.
func TestAnS3ListingCutWithoutANextPageFails(t *testing.T) {
	for name, tokens := range map[string]func(string) string{
		"no token":             func(string) string { return "" },
		"the same token again": func(string) string { return "1" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeS3(t)
			f.page, f.tokens = 1, tokens
			for _, name := range []string{"a", "b", "c"} {
				f.put("metrics", "exports/app/"+name+".prom", name+" 1\n", time.Now().Add(-time.Minute))
			}
			c := f.collector(t, "s3", "", func(r *model.RequestConfig) { r.Files = []string{"*.prom"} })
			_, err := fetch.FetchCollector(t.Context(), "metrics", c, fetch.RequestOverrides{}, nil)
			if err == nil || !strings.Contains(err.Error(), "the store says that more objects under \"exports/app/\" follow") {
				t.Fatalf("err=%v", err)
			}
		})
	}
}
