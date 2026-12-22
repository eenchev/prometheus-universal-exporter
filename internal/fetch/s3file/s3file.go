package s3file

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/filesource"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The s3file request type is localfile for an object store. It reads an
// object, or every matching object under a prefix, from a bucket of Amazon
// S3 or of a store that speaks its API (MinIO, Ceph's RADOS Gateway,
// Cloudflare R2, Google Cloud Storage's XML API). It decodes, transforms
// and checks it exactly as localfile does a file.
//
//	request:
//	  type: s3file
//	  root: /exports/app               # required: the key prefix, as a directory
//	  path: status.json                # or files: ["*.prom"]
//	  region: eu-west-1                # optional: the SDK's, else us-east-1
//	  endpoint: https://minio.example  # optional: a store other than AWS
//	  path_style: true                 # optional: the bucket in the URL's path
//
// The probe's target is the bucket, written bucket or s3://bucket.
// Everything the read shares with localfile is the same code
// (internal/fetch/filesource/reads.go, internal/fetch/filesource/directory.go), over the S3 API instead of an
// os.Root (s3source.go). This covers the path rules, a file read again
// when it changes during the read, max_age, the response limit and the
// directory rules.
//
//   - Credentials come from the AWS SDK's default chain (the environment, a
//     web identity token (IRSA), the shared files, the container's or the
//     instance's role), unless access_key_id_file and
//     secret_access_key_file name static ones. Like every other credential
//     file, those are read at every request.
//   - A request is signed with SigV4 for the region and sent once. The
//     SDK's retries are switched off, since file reads retry nothing, and
//     the next scrape tries again.
//   - allowed_targets and denied_targets name buckets, by name or glob,
//     since a target is a bucket. The store reached is the configuration's.
//
// The type is in the default build. It is the only type that imports the
// AWS SDK. A build of select_request_types without request_type_s3file
// links none of the SDK's S3 client.

// S3FileConfig is an s3file collector's own request keys: the region
// requests are signed for, the URL of an S3-compatible store instead of
// AWS's, whether the bucket is named in the URL's path rather than its
// host, and the static credential files, read at each request. Without
// those files, the AWS SDK's default chain finds credentials.
type S3FileConfig struct {
	Region              string `yaml:"region,omitempty"`
	Endpoint            string `yaml:"endpoint,omitempty"`
	PathStyle           bool   `yaml:"path_style,omitempty"`
	AccessKeyIDFile     string `yaml:"access_key_id_file,omitempty"`
	SecretAccessKeyFile string `yaml:"secret_access_key_file,omitempty"`
	SessionTokenFile    string `yaml:"session_token_file,omitempty"`
	// Checksums is how the checksums the store keeps of an object are
	// checked as it is read: when_present, the default, required or off.
	Checksums string `yaml:"checksums,omitempty"`
}

// The values of request.checksums.
const (
	s3ChecksumsWhenPresent = "when_present"
	s3ChecksumsRequired    = "required"
	s3ChecksumsOff         = "off"
)

// s3FileRequest is an s3file collector's own request keys: the zero
// S3FileConfig of a collector built in code whose request has not been
// validated, which sets them (ValidateRequest).
func s3FileRequest(c *model.Collector) S3FileConfig {
	own, _ := c.Request.Own.(S3FileConfig)
	return own
}

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name:     fetch.RequestTypeS3File,
		Counters: []fetch.TypeCounter{{Suffix: "objects_read_total", Help: "Objects this collector read from its bucket, of a prefix each one read."}, {Suffix: "bytes_read_total", Help: "Bytes of the objects this collector read."}},
		Fields: []string{
			"root", "path", "files", "max_files", "max_total_bytes", "max_age", "max_response_bytes",
			"allowed_targets", "denied_targets",
		},
		Config:         S3FileConfig{},
		KeyRules:       s3FileKeyRules,
		Overrides:      []string{"path", "timeout", fetch.PathParamPrefix},
		TargetFields:   []string{"path", "timeout"},
		Requester:      s3FileRequester{},
		FileExtensions: true,
		TargetHint:     func(*model.Collector) (string, string) { return "Bucket", "the bucket, or s3://bucket" },
		AnswerHint:     "Paste the object's content",
		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			return fetch.UnusedParamsIn(c, unused, fmt.Sprintf("its request.path (%q) or its label values", c.Request.Path))
		},
		SchemaRule: s3FileSchemaRule,
		CheckTargetRequest: func(_ *model.Collector, t *model.StaticTarget) error {
			if t.Request.PathSet {
				return fetch.CheckLocalFileName("request.path", t.Request.Path)
			}
			return nil
		},
		Stage:         "s3",
		CheckOverride: filesource.CheckOverride("every object under request.root", ""),
		CheckFiles:    checkS3Files,
		Follow:        s3Clients.follow,
	})
}

// s3FileRequester is the s3file request type's Requester.
type s3FileRequester struct{}

// Validate checks an s3file collector's request and fills in its defaults.
func (s3FileRequester) Validate(c *model.Collector) error {
	return validateS3FileRequest(c)
}

// Fetch performs one request of an s3file collector.
func (s3FileRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, forwarded http.Header) (*fetch.HTTPResponse, error) {
	return fetchS3File(ctx, target, c, overrides, forwarded)
}

// CheckTarget checks an s3file collector's target.
func (s3FileRequester) CheckTarget(_ *model.Collector, target string, _ bool) error {
	_, err := parseS3Target(target)
	return err
}

// Label is the url label of an s3file request.
func (s3FileRequester) Label(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	return s3FileLabel(target, c, overrides)
}

// Method is the http_method label of an s3file request.
func (s3FileRequester) Method(*model.Collector, fetch.RequestOverrides) string {
	return filesource.ReadMethod
}

// Display renders an s3file target for logs and labels.
func (s3FileRequester) Display(target string) string {
	return s3Display(target)
}

// s3DefaultRegion is the region of a collector that sets none, when the
// SDK's chain finds none either: AWS's first, and what MinIO and most other
// stores take when they are given any.
const s3DefaultRegion = "us-east-1"

// s3RegionPattern is what a region is written with: AWS's are lower-case
// words joined by hyphens, and other stores name theirs as they like —
// Ceph's "default", R2's "auto".
var s3RegionPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// s3BucketPattern is a bucket name as S3 has them: 3 to 63 lower-case
// letters, digits, dots and hyphens, starting and ending with a letter or a
// digit. Every store that speaks the API takes no more than that.
var s3BucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

func validateS3FileRequest(x *model.Collector) error {
	if err := fetch.ValidateFileRequest(x, fetch.RequestTypeS3File, false); err != nil {
		return err
	}
	if err := filesource.ValidateDirectory(x); err != nil {
		return err
	}
	r := &x.Request
	own := s3FileRequest(x)
	if own.Region != "" && !s3RegionPattern.MatchString(own.Region) {
		return fmt.Errorf("collector %q request.region %q is not a region; write it as the store names it, such as eu-west-1, with letters, digits, - and _ alone", x.Name, own.Region)
	}
	if own.Endpoint != "" {
		if err := checkS3Endpoint(own.Endpoint); err != nil {
			return fmt.Errorf("collector %q request.endpoint %w", x.Name, err)
		}
	}
	if err := checkS3CredentialKeys(own.AccessKeyIDFile, own.SecretAccessKeyFile, own.SessionTokenFile); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	switch own.Checksums {
	case "", s3ChecksumsWhenPresent, s3ChecksumsRequired, s3ChecksumsOff:
	default:
		return fmt.Errorf("collector %q request.checksums is %q; want when_present, the default, which checks the checksum the store keeps of an object when it has one, required, which fails a read of an object without one, or off", x.Name, own.Checksums)
	}
	policy, err := fetch.CompileTargetPolicy(r.AllowedTargets, r.DeniedTargets)
	if err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	if len(policy.AllowNets)+len(policy.DenyNets) > 0 {
		return fmt.Errorf("collector %q request.allowed_targets and request.denied_targets of an s3file collector name buckets, by name or by a glob such as metrics-*; an address or a network names none, since the store a request reaches is request.endpoint's", x.Name)
	}
	return nil
}

// checkS3Endpoint holds request.endpoint to what the SDK sends requests to:
// an http or https URL of a host, with a port or not, and nothing after
// it, since the bucket and the key are the SDK's to add.
func checkS3Endpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%q is not a URL: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%q is not an http:// or https:// URL", raw)
	}
	if u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("%q names no host", raw)
	}
	if u.User != nil || strings.TrimSuffix(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return fmt.Errorf("%q has a user, a path, a query or a fragment; it is the store's scheme, host and port alone, such as https://minio.example.com:9000, the bucket being the target and the key request.root and request.path", raw)
	}
	return nil
}

// checkS3CredentialKeys checks the static credential files against their
// rules: both halves of the access key together, a session token only
// with them, none written with blanks alone, and no placeholder in any,
// since a credential file is named literally.
func checkS3CredentialKeys(accessKeyIDFile, secretAccessKeyFile, sessionTokenFile string) error {
	keys := []struct{ name, value string }{{"request.access_key_id_file", accessKeyIDFile}, {"request.secret_access_key_file", secretAccessKeyFile}, {"request.session_token_file", sessionTokenFile}}
	for _, key := range keys {
		if key.value != "" && strings.TrimSpace(key.value) == "" {
			return fmt.Errorf("%s is written with blanks alone; name the file, or leave the key out", key.name)
		}
		if strings.Contains(key.value, "{{") {
			return fmt.Errorf("%s %q has a placeholder; a credential file is named as it is, so it takes none", key.name, key.value)
		}
	}
	if (accessKeyIDFile == "") != (secretAccessKeyFile == "") {
		return errors.New("sets one of request.access_key_id_file and request.secret_access_key_file without the other; a static access key is the two together, and without either the AWS SDK's default chain finds the credentials")
	}
	if sessionTokenFile != "" && accessKeyIDFile == "" {
		return errors.New("sets request.session_token_file without request.access_key_id_file and request.secret_access_key_file; the token is the temporary access key's")
	}
	return nil
}

// parseS3Target reads a target: a bucket, written as it is or as
// s3://bucket. Nothing may come with it: the key is request.root and
// request.path.
func parseS3Target(raw string) (string, error) {
	bucket := strings.TrimSpace(raw)
	if scheme, rest, found := strings.Cut(bucket, "://"); found && strings.EqualFold(scheme, "s3") {
		bucket = strings.TrimSuffix(rest, "/")
	} else if found {
		return "", fmt.Errorf("target %q has a scheme other than s3://; an s3file target is the bucket, as bucket or s3://bucket", raw)
	}
	if strings.ContainsAny(bucket, "/?#@") {
		return "", fmt.Errorf("target %q has a key, a query or a user in it; an s3file target is the bucket alone, as bucket or s3://bucket: the key is request.root and request.path", raw)
	}
	if !s3BucketPattern.MatchString(bucket) || strings.Contains(bucket, "..") {
		return "", fmt.Errorf("target %q is not a bucket name: 3 to 63 lower-case letters, digits, dots and hyphens, starting and ending with a letter or a digit", raw)
	}
	return bucket, nil
}

// s3Display renders a target for logs and labels: as written, since an
// s3file target holds no credentials, when it is one at all.
func s3Display(target string) string {
	if _, err := parseS3Target(target); err != nil {
		return "<invalid target>"
	}
	return strings.TrimSpace(target)
}

// s3URL is the s3:// URL of a key in a bucket, the key escaped as a URL's
// path is (PathURL).
func s3URL(bucket, key string) string {
	return fetch.PathURL("s3", bucket, "/"+key)
}

// s3NoFile is the error of a read that names no file.
const s3NoFile = "no object to read: set request.path, or give the probe a path parameter naming one under request.root"

// s3FileLabel is the url label of a read: the object's s3:// URL, with path
// parameters as their placeholders, or the prefix's, ending in /, for a
// collector reading a directory.
func s3FileLabel(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	bucket, err := parseS3Target(target)
	if err != nil {
		return "", err
	}
	if filesource.ReadsDirectory(c) {
		return s3URL(bucket, s3Prefix(c.Request.Root)), nil
	}
	file, err := fetch.FileUnderRoot("", c, overrides, false, s3NoFile)
	if err != nil {
		return "", err
	}
	return s3URL(bucket, s3Prefix(c.Request.Root)+file), nil
}

// checkBucket applies the collector's allowed_targets and denied_targets to
// a bucket, as names: the lists hold no address (validateS3FileRequest).
// The cloud metadata addresses the other types refuse by default are not
// checked. The host a request reaches is the configured endpoint, or
// AWS's, and never one a probe names.
func checkBucket(policy *fetch.TargetPolicy, bucket string) error {
	if policy == nil {
		return nil
	}
	allowed, err := policy.CheckName(bucket)
	if err != nil {
		return err
	}
	if !allowed && len(policy.AllowNames) > 0 {
		return &fetch.TargetRefusedError{Host: bucket, Reason: "it is not in request.allowed_targets"}
	}
	return nil
}

// fetchS3File reads a scrape's object, or directory, from the target bucket.
func fetchS3File(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	bucket, err := parseS3Target(target)
	if err != nil {
		return nil, err
	}
	file := ""
	if !filesource.ReadsDirectory(c) {
		if file, err = fetch.FileUnderRoot("", c, overrides, true, s3NoFile); err != nil {
			return nil, err
		}
	}
	if overrides.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, overrides.Timeout)
		defer cancel()
	}
	src := &s3Source{ctx: ctx, bucket: bucket, prefix: s3Prefix(c.Request.Root), required: s3FileRequest(c).Checksums == s3ChecksumsRequired}
	// The read is a request of the trace from the making of its client on,
	// the credentials found with it; each call of the API it makes, to the
	// store's endpoint, is a request of its own, with its connection's
	// phases and its status (s3TracedHTTP).
	key := src.prefix
	if !filesource.ReadsDirectory(c) {
		key = src.key(file)
	}
	traced := fetch.TraceRequestAt(ctx, filesource.ReadMethod, s3URL(bucket, key), nil, "", false)
	fail := func(err error) (*fetch.HTTPResponse, error) {
		traced.Outcome("error: "+err.Error(), true)
		return nil, err
	}
	if err := checkBucket(fetch.PolicyOf(c), bucket); err != nil {
		return fail(err)
	}
	client, err := s3Clients.client(ctx, s3SettingsOf(c))
	if err != nil {
		return fail(err)
	}
	src.client = client
	if filesource.ReadsDirectory(c) {
		progress := &filesource.DirectoryProgress{}
		done := make(chan error, 1)
		go func() {
			done <- fetch.PanicToError(func() error { return filesource.ReadDirectory(src, c, "", progress) })
		}()
		read, err := filesource.AwaitDirectory(ctx, c.Request.Root, progress, done, func() {})
		if err != nil {
			return fail(onBucket(err, bucket))
		}
		traced.Outcome(fmt.Sprintf("read %d files", len(read.Files)), false)
		traced.Facts(fetch.IntFact("s3file.objects", filesource.FilesRead(read)), fetch.IntFact("s3file.bytes", int(read.Bytes)))
		filesource.CountRead(ctx, "objects_read_total", filesource.FilesRead(read), int(read.Bytes))
		for i := range read.Files {
			if f := read.Files[i].Response; f != nil {
				f.Target = target
			}
		}
		return &fetch.HTTPResponse{StatusCode: http.StatusOK, NoStatus: true, Target: target, Collector: c.Name, Duration: time.Since(start), Directory: read}, nil
	}
	body, info, err := filesource.ReadFile(src, c.Request.Root, file, fetch.ResponseLimit(c))
	if err != nil {
		return fail(onBucket(err, bucket))
	}
	traced.Outcome("read", false)
	traced.Facts(fetch.IntFact("s3file.objects", 1), fetch.IntFact("s3file.bytes", len(body)))
	filesource.CountRead(ctx, "objects_read_total", 1, len(body))
	if err := fetch.CheckMaxAge(c, path.Join(c.Request.Root, file), info.ModTime()); err != nil {
		return nil, onBucket(err, bucket)
	}
	resp := filesource.FileResponse(file, body, info, c)
	// The entity tag tells one version of an object from another, which a
	// transform may want where the modification time is too coarse.
	if object, ok := info.(s3Info); ok && object.etag != "" {
		resp.Headers.Set("ETag", object.etag)
	}
	resp.Target, resp.Duration = target, time.Since(start)
	return resp, nil
}

// onBucket names the bucket in a failed read's error, which names the key
// alone, as a file's path.
func onBucket(err error, bucket string) error {
	return fmt.Errorf("%w (in s3://%s)", err, bucket)
}

// s3Settings are what a client of the S3 API depends on. Scrapes with the
// same settings share one, and with it the credentials the SDK's chain
// found and keeps until they expire.
type s3Settings struct {
	region, endpoint                                       string
	pathStyle                                              bool
	accessKeyIDFile, secretAccessKeyFile, sessionTokenFile string
	// checksumsOff turns the checking of checksums off; required is the
	// source's to check (s3Source.required).
	checksumsOff bool
}

func s3SettingsOf(c *model.Collector) s3Settings {
	r := s3FileRequest(c)
	return s3Settings{
		region: r.Region, endpoint: r.Endpoint, pathStyle: r.PathStyle,
		accessKeyIDFile: r.AccessKeyIDFile, secretAccessKeyFile: r.SecretAccessKeyFile, sessionTokenFile: r.SessionTokenFile,
		checksumsOff: r.Checksums == s3ChecksumsOff,
	}
}

// s3ClientCache holds a client for each settings a collector in force has.
type s3ClientCache struct {
	mu      sync.Mutex
	clients map[s3Settings]*s3.Client
}

var s3Clients = &s3ClientCache{clients: map[s3Settings]*s3.Client{}}

// Client is the client of settings, made when there is none.
func (cache *s3ClientCache) client(ctx context.Context, settings s3Settings) (*s3.Client, error) {
	cache.mu.Lock()
	client := cache.clients[settings]
	cache.mu.Unlock()
	if client != nil {
		return client, nil
	}
	var options []func(*config.LoadOptions) error
	if settings.region != "" {
		options = append(options, config.WithRegion(settings.region))
	}
	cfg, err := config.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return nil, fmt.Errorf("loading the AWS SDK's configuration: %w", err)
	}
	if cfg.Region == "" {
		cfg.Region = s3DefaultRegion
	}
	client = s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.HTTPClient = s3TracedHTTP{next: o.HTTPClient}
		if settings.endpoint != "" {
			o.BaseEndpoint = aws.String(settings.endpoint)
		}
		o.UsePathStyle = settings.pathStyle
		o.Retryer = aws.NopRetryer{}
		// The SDK checks a checksum the store sends with an object, asking
		// for it, unless checksums is off; it would also write to stderr,
		// by itself, of each object sent without one, which is no failure.
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenSupported
		if settings.checksumsOff {
			o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
		}
		o.DisableLogOutputChecksumValidationSkipped = true
		o.APIOptions = append(o.APIOptions, s3UnsignedAcceptEncoding)
		if settings.accessKeyIDFile != "" {
			// Set on the client rather than given to the configuration,
			// which would keep what it first read for good: the files are
			// read at every request, so a rotated key is used at once.
			o.Credentials = s3FileCredentials{settings.accessKeyIDFile, settings.secretAccessKeyFile, settings.sessionTokenFile}
		}
	})
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if made := cache.clients[settings]; made != nil {
		return made, nil
	}
	cache.clients[settings] = client
	return client, nil
}

// s3UnsignedAcceptEncoding leaves a request's Accept-Encoding out of its
// signature, which it need not be in: the header is taken off before the
// request is signed and put back after. Google Cloud Storage's front end
// rewrites the header before the signature is checked, so a request that
// signs it, as the SDK's do, is answered 403 SignatureDoesNotMatch.
func s3UnsignedAcceptEncoding(stack *middleware.Stack) error {
	const header = "Accept-Encoding"
	type held struct{}
	take := middleware.FinalizeMiddlewareFunc("HoldAcceptEncoding", func(ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler) (middleware.FinalizeOutput, middleware.Metadata, error) {
		if req, ok := in.Request.(*smithyhttp.Request); ok {
			ctx = context.WithValue(ctx, held{}, req.Header.Get(header))
			req.Header.Del(header)
		}
		return next.HandleFinalize(ctx, in)
	})
	restore := middleware.FinalizeMiddlewareFunc("RestoreAcceptEncoding", func(ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler) (middleware.FinalizeOutput, middleware.Metadata, error) {
		if value, _ := ctx.Value(held{}).(string); value != "" {
			if req, ok := in.Request.(*smithyhttp.Request); ok {
				req.Header.Set(header, value)
			}
		}
		return next.HandleFinalize(ctx, in)
	})
	if err := stack.Finalize.Insert(take, "Signing", middleware.Before); err != nil {
		return err
	}
	return stack.Finalize.Insert(restore, "Signing", middleware.After)
}

// follow drops the clients of settings no collector in force has any more.
func (cache *s3ClientCache) follow(collectors []model.Collector, _ []model.StaticTarget) {
	var inForce []s3Settings
	for i := range collectors {
		if collectors[i].Request.Type == fetch.RequestTypeS3File {
			inForce = append(inForce, s3SettingsOf(&collectors[i]))
		}
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for settings := range cache.clients {
		if !slices.Contains(inForce, settings) {
			delete(cache.clients, settings)
		}
	}
}

// s3FileCredentials are static credentials read from their files at every
// request.
type s3FileCredentials struct {
	accessKeyIDFile, secretAccessKeyFile, sessionTokenFile string
}

func (f s3FileCredentials) Retrieve(context.Context) (aws.Credentials, error) {
	var values [3]string
	for i, key := range []struct{ name, file string }{{"request.access_key_id_file", f.accessKeyIDFile}, {"request.secret_access_key_file", f.secretAccessKeyFile}, {"request.session_token_file", f.sessionTokenFile}} {
		if key.file == "" {
			continue
		}
		value, err := fetch.RequiredCredential(key.name, key.file)
		if err != nil {
			return aws.Credentials{}, err
		}
		values[i] = value
	}
	return aws.Credentials{AccessKeyID: values[0], SecretAccessKey: values[1], SessionToken: values[2], Source: "request.access_key_id_file"}, nil
}

// checkS3Files reads a collector's static credential files as a request
// reads them, for --dry-run, and reports a file that is missing,
// unreadable or empty. Loading the configuration reads none of them, since
// a file may be mounted after the exporter starts. The default chain is
// not asked: what it finds depends on where the exporter runs, and a dry
// run may run elsewhere.
func checkS3Files(c *model.Collector, t *model.StaticTarget) []string {
	if t != nil || s3FileRequest(c).AccessKeyIDFile == "" {
		return nil
	}
	s := s3SettingsOf(c)
	if _, err := (s3FileCredentials{s.accessKeyIDFile, s.secretAccessKeyFile, s.sessionTokenFile}).Retrieve(context.Background()); err != nil {
		return []string{fmt.Sprintf("collector %q: %v; a scrape would fail on it now (the file is read at every request, so one put in place later is used then)", c.Name, err)}
	}
	return nil
}

// s3FileSchemaRule is what an s3file collector's request requires,
// matching the exporter (validateS3FileRequest): root, written with
// something other than ""; access_key_id_file and secret_access_key_file
// together, if at all; and session_token_file only beside them. The
// exporter treats "" as a key left out, so each key counts as "written"
// when it is something else (SchemaWrittenKey).
func s3FileSchemaRule() map[string]any {
	rule := fetch.SchemaWrittenKey("root")
	rule["allOf"] = []any{
		map[string]any{"if": fetch.SchemaWrittenKey("access_key_id_file"), "then": fetch.SchemaWrittenKey("secret_access_key_file")},
		map[string]any{"if": fetch.SchemaWrittenKey("secret_access_key_file"), "then": fetch.SchemaWrittenKey("access_key_id_file")},
		map[string]any{"if": fetch.SchemaWrittenKey("session_token_file"), "then": fetch.SchemaWrittenKey("access_key_id_file")},
	}
	return rule
}

// s3FileKeyRules is what the configuration schema says of a s3file
// collector's own keys.
func s3FileKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"region":                 {"pattern": fetch.SchemaOptionalPattern(`^[A-Za-z0-9_-]+$`), "description": "s3file: the region requests are signed for, as the store names it, such as eu-west-1, auto for R2. Defaults to the AWS SDK's (AWS_REGION, the shared config), else us-east-1. See docs/S3FILE.md."},
		"endpoint":               {"pattern": fetch.SchemaOptionalPattern(`^https?://[^/?#@]+/?$`), "description": "s3file: the scheme, host and port of a store that speaks the S3 API, such as https://minio.example.com:9000, in place of AWS's. See docs/S3FILE.md#other-stores."},
		"path_style":             {"description": "s3file: name the bucket in the URL's path, endpoint/bucket/key, rather than its host, bucket.endpoint/key, as MinIO and most stores reached by address need. Defaults to false."},
		"access_key_id_file":     {"not": fetch.SchemaOnlyBlanks(), "description": "s3file, with secret_access_key_file: the file of a static access key's ID, read at every request. Without the two the AWS SDK's default chain finds the credentials: the environment, a web identity token (IRSA), the shared files, the container's or the instance's role. See docs/S3FILE.md#credentials."},
		"secret_access_key_file": {"not": fetch.SchemaOnlyBlanks(), "description": "s3file, with access_key_id_file: the file of the static access key's secret."},
		"session_token_file":     {"not": fetch.SchemaOnlyBlanks(), "description": "s3file, with access_key_id_file and secret_access_key_file: the file of a temporary access key's session token."},
		"checksums":              {"enum": fetch.SchemaOptionalEnum([]string{s3ChecksumsWhenPresent, s3ChecksumsRequired, s3ChecksumsOff}), "description": "s3file: when_present, the default, checks the checksum the store keeps of an object (CRC32, CRC32C, CRC64NVME, SHA-1 or SHA-256) as it is read, when it has one of the whole object; required fails a read of an object without one; off checks none. See docs/S3FILE.md#checksums."},
	}
}

// s3TracedHTTP sends the API's requests through next, recording each in
// the trace of its context, when it has one, as an HTTP request: its method
// and URL, the query values masked, the phases of its connection, its
// status, and a failure. A trip without a trace sends it as it is.
type s3TracedHTTP struct{ next s3.HTTPClient }

func (h s3TracedHTTP) Do(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	at := fetch.TraceRequestAt(ctx, req.Method, fetch.RedactURL(req.URL, fetch.MaskQueryValues), nil, "", false)
	if !at.Traced() {
		return h.next.Do(req)
	}
	trip := fetch.NewTripTrace(ctx, time.Now())
	trip.At = &at
	resp, err := h.next.Do(req.WithContext(httptrace.WithClientTrace(ctx, trip.Hooks())))
	if err != nil {
		trip.RecordPhases()
		at.Outcome("error: "+err.Error(), true)
		return resp, err
	}
	at.Answer(resp.StatusCode, 0)
	at.Outcome(resp.Status, false)
	return resp, nil
}
