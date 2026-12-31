package s3file

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/filesource"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// An s3file read uses the S3 API the way localfile uses an os.Root
// (internal/fetch/filesource/reads.go): s3Source is the FileSource of request.root in a bucket.
// A bucket has no directories, only keys, so root is a key prefix treated
// as a directory. Root /exports/app is the keys that start with
// exports/app/, and the file app.prom under it is the key
// exports/app/app.prom. Every name is checked lexically before it is
// joined onto the prefix, as in localfile. There are no links to follow,
// so the lexical check is the whole confinement.
//
// An object is a regular file. Its size is its Content-Length and its
// modification time is its Last-Modified. Stat is a HeadObject, OpenFile a
// GetObject, and a directory listing ListObjectsV2 with the delimiter /,
// whose common prefixes are the directory's subdirectories. A listing
// describes every object it lists. So the Stat that reading a directory
// does on each entry is answered from the listing, not with one HeadObject
// per entry, until a GetObject finds the object has changed (OpenFile).

// s3Source is request.root in a bucket, through the S3 API.
type s3Source struct {
	// ctx is the scrape's: the FileSource methods take none, and every
	// request a read makes is made within the scrape's deadline.
	ctx    context.Context
	client *s3.Client
	bucket string
	// prefix is root as a key prefix: "" for /, and otherwise root without
	// its leading /, ending in one.
	prefix string
	// required fails the read of an object the store sends no checksum of
	// the whole object with (request.checksums required).
	required bool
	// listed are the objects a listing described, by name under root.
	mu     sync.Mutex
	listed map[string]s3Info
}

// s3Prefix is request.root as the key prefix of the objects under it.
func s3Prefix(root string) string {
	if p := strings.Trim(root, "/"); p != "" {
		return p + "/"
	}
	return ""
}

// key is the object key of name, a name under root that the read has
// checked lexically already (FileUnderRoot); "." is root itself.
func (s *s3Source) key(name string) string {
	if name = path.Clean(name); name == "." {
		return s.prefix
	}
	return s.prefix + name
}

// s3Info describes an object, or a directory, a common prefix of a listing.
type s3Info struct {
	name     string
	size     int64
	modified time.Time
	etag     string
	dir      bool
}

func (i s3Info) Name() string { return i.name }
func (i s3Info) Size() int64  { return i.size }
func (i s3Info) Mode() fs.FileMode {
	if i.dir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}
func (i s3Info) ModTime() time.Time { return i.modified }
func (i s3Info) IsDir() bool        { return i.dir }
func (i s3Info) Sys() any           { return nil }

// objectInfo is the s3Info of an object from what an answer says of it. Its
// modification time is in whole seconds, as the Last-Modified header of an
// object's own answers has it. A listing of MinIO, Ceph or R2 has the
// fraction too, and compared with it every object would look changed since,
// and be read twice.
func objectInfo(name string, size *int64, modified *time.Time, etag *string) s3Info {
	return s3Info{name: path.Base(name), size: aws.ToInt64(size), modified: aws.ToTime(modified).Truncate(time.Second), etag: aws.ToString(etag)}
}

func (s *s3Source) Stat(name string) (fs.FileInfo, error) {
	s.mu.Lock()
	info, listed := s.listed[path.Clean(name)]
	s.mu.Unlock()
	if listed {
		return info, nil
	}
	out, err := s.client.HeadObject(s.ctx, &s3.HeadObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(s.key(name))})
	if err != nil {
		err = s.failure(err)
		// The answer to a HeadObject has no body, so a missing bucket and a
		// missing object are one 404 to it: the bucket is asked apart,
		// once the object is found missing.
		if errors.Is(err, fs.ErrNotExist) {
			if _, bucketErr := s.client.HeadBucket(s.ctx, &s3.HeadBucketInput{Bucket: aws.String(s.bucket)}); errors.Is(s.failure(bucketErr), fs.ErrNotExist) {
				return nil, fmt.Errorf("the bucket does not exist: %w", s3Told(bucketErr))
			}
		}
		return nil, err
	}
	return objectInfo(name, out.ContentLength, out.LastModified, out.ETag), nil
}

func (s *s3Source) OpenFile(name string) (filesource.SourceFile, error) {
	out, err := s.client.GetObject(s.ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(s.key(name))})
	if err != nil {
		return nil, s.failure(err)
	}
	if s.required && !s3WholeChecksum(out) {
		_ = out.Body.Close()
		return nil, errors.New("the store sent no checksum of the whole object, which request.checksums required asks for: an object uploaded without one, or in parts (a composite checksum), cannot be checked; upload it with a checksum, or set checksums to when_present")
	}
	info := objectInfo(name, out.ContentLength, out.LastModified, out.ETag)
	// An object replaced since the listing described it is described by its
	// own answers from now on, so the read tried again (ReadFile)
	// compares the object with itself, not with the listing.
	s.mu.Lock()
	if was, listed := s.listed[path.Clean(name)]; listed && (was.size != info.size || !was.modified.Equal(info.modified)) {
		delete(s.listed, path.Clean(name))
	}
	s.mu.Unlock()
	return &s3File{body: s3Decoded(out), info: info}, nil
}

func (s *s3Source) OpenDir(name string) (filesource.SourceDir, error) {
	prefix := s.key(name)
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return &s3Dir{src: s, dir: path.Clean(name), prefix: prefix}, nil
}

// s3WholeChecksum says whether the store sent a checksum of the whole
// object, which the SDK checks as the body is read: not a composite one,
// of the parts of an object uploaded in parts, which it does not. The store
// says which with x-amz-checksum-type; one that sends no type, as MinIO and
// Ceph did not at first, ends a composite checksum in - and the number of
// parts, which is what the SDK goes by.
func s3WholeChecksum(out *s3.GetObjectOutput) bool {
	if out.ChecksumType == types.ChecksumTypeComposite {
		return false
	}
	for _, sum := range []*string{
		out.ChecksumCRC64NVME, out.ChecksumCRC32, out.ChecksumCRC32C, out.ChecksumSHA256, out.ChecksumSHA1,
		out.ChecksumSHA512, out.ChecksumMD5, out.ChecksumXXHASH64, out.ChecksumXXHASH3, out.ChecksumXXHASH128,
	} {
		if value := aws.ToString(sum); value != "" {
			return !strings.Contains(value, "-")
		}
	}
	return false
}

// s3File is an object being read: the body of its GetObject, and what the
// answer said of it.
type s3File struct {
	body io.ReadCloser
	info s3Info
}

func (f *s3File) Read(p []byte) (int, error) { return f.body.Read(p) }
func (f *s3File) Stat() (fs.FileInfo, error) { return f.info, nil }
func (f *s3File) Close() error               { return f.body.Close() }

// s3EmptyPages is how many pages in a row a listing may answer with no
// entry while it says more follow, before it is refused: a store that does
// so forever would otherwise hold the scrape to its deadline.
const s3EmptyPages = 16

// s3Dir lists the objects directly under a prefix, a page at a time as the
// directory read asks for entries, so the bound on the entries a scrape
// lists (MaxListedEntries) is the bound on what is asked of the store.
type s3Dir struct {
	src    *s3Source
	dir    string
	prefix string
	token  *string
	done   bool
}

// Stat describes the directory. A prefix exists whether or not any key has
// it, so it is always a directory, empty when nothing is under it.
func (d *s3Dir) Stat() (fs.FileInfo, error) {
	return s3Info{name: path.Base(d.dir), dir: true}, nil
}

func (d *s3Dir) ReadDir(n int) ([]fs.DirEntry, error) {
	for empty := 0; !d.done; empty++ {
		if empty == s3EmptyPages {
			return nil, fmt.Errorf("the store answered %d requests for the objects under %q in a row with none while saying more follow", s3EmptyPages, d.prefix)
		}
		out, err := d.src.client.ListObjectsV2(d.src.ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(d.src.bucket),
			Prefix:            aws.String(d.prefix),
			Delimiter:         aws.String("/"),
			MaxKeys:           aws.Int32(int32(min(max(n, 1), 1000))), // #nosec G115 -- bounded to 1..1000
			ContinuationToken: d.token,
		})
		if err != nil {
			return nil, d.src.failure(err)
		}
		more, next := aws.ToBool(out.IsTruncated), aws.ToString(out.NextContinuationToken)
		if more && (next == "" || next == aws.ToString(d.token)) {
			// Taken as the end, the objects after this page would be
			// missing without a word.
			return nil, fmt.Errorf("the store says that more objects under %q follow those it listed, but not how to ask for them: its answer has IsTruncated and no new NextContinuationToken, as a store without ListObjectsV2 gives", d.prefix)
		}
		d.token, d.done = out.NextContinuationToken, !more
		var entries []fs.DirEntry
		for _, object := range out.Contents {
			base, ok := strings.CutPrefix(aws.ToString(object.Key), d.prefix)
			// The key of the prefix itself is the marker a console leaves
			// for a folder, no file of it.
			if !ok || base == "" || strings.Contains(base, "/") {
				continue
			}
			info := objectInfo(base, object.Size, object.LastModified, object.ETag)
			d.src.mu.Lock()
			if d.src.listed == nil {
				d.src.listed = map[string]s3Info{}
			}
			d.src.listed[path.Join(d.dir, base)] = info
			d.src.mu.Unlock()
			entries = append(entries, fs.FileInfoToDirEntry(info))
		}
		for _, common := range out.CommonPrefixes {
			base, ok := strings.CutPrefix(strings.TrimSuffix(aws.ToString(common.Prefix), "/"), d.prefix)
			if ok && base != "" {
				entries = append(entries, fs.FileInfoToDirEntry(s3Info{name: base, dir: true}))
			}
		}
		if len(entries) > 0 {
			return entries, nil
		}
	}
	return nil, io.EOF
}

func (d *s3Dir) Close() error { return nil }

// s3Told returns err, a failed request's error, marked as the operator's
// (model.WithOperatorDetail) when the store answered it or the SDK found no
// credentials. The store's message names the account and the principal
// the request was made as (`User: arn:aws:iam::123456789012:role/exporter
// is not authorized ...`). The SDK's credential chain names the sources it
// tried, with their files and endpoints. A probe's caller is told the
// operation, the status and the store's error code, or that no credentials
// were found, and that the rest is in the exporter's log. A network failure
// is left unchanged.
func s3Told(err error) error {
	if err == nil {
		return nil
	}
	operation := "the request"
	var op *smithy.OperationError
	if errors.As(err, &op) {
		operation = "operation error " + op.Service() + ": " + op.Operation()
	}
	if api, ok := errors.AsType[smithy.APIError](err); ok {
		answered := "the store answered"
		var status interface{ HTTPStatusCode() int }
		if errors.As(err, &status) {
			answered += " " + strconv.Itoa(status.HTTPStatusCode())
		}
		return model.WithOperatorDetail(err, operation+", "+answered+" "+api.ErrorCode()+"; its message is in the exporter's log")
	}
	// The SDK's words for an identity it could not get, before the chain's.
	if op != nil && strings.Contains(err.Error(), "get identity: ") {
		return model.WithOperatorDetail(err, operation+", the AWS SDK found no credentials it could use; which it tried is in the exporter's log")
	}
	return err
}

// s3Decoded is the body of an object, decompressed when the object is stored
// with the Content-Encoding gzip, as an http answer's is: S3 sends it as it
// is stored, whatever the request accepts. An object that says so and does
// not begin as gzip does is read as it is. The checksum the store keeps is of
// the object as stored, and is checked below, as those bytes are read.
func s3Decoded(out *s3.GetObjectOutput) io.ReadCloser {
	var encodings []string
	for part := range strings.SplitSeq(strings.ToLower(aws.ToString(out.ContentEncoding)), ",") {
		// aws-chunked is of an upload's transfer, and some stores keep it.
		if part = strings.TrimSpace(part); part != "" && part != "aws-chunked" {
			encodings = append(encodings, part)
		}
	}
	if len(encodings) != 1 || encodings[0] != "gzip" {
		return out.Body
	}
	return &s3Gzip{stored: out.Body}
}

// s3Gzip is the body of an object stored compressed.
type s3Gzip struct {
	stored io.ReadCloser
	// plain is what is read, set at the first read.
	plain io.Reader
}

func (g *s3Gzip) Read(p []byte) (int, error) {
	if g.plain == nil {
		buffered := bufio.NewReader(g.stored)
		g.plain = buffered
		if magic, _ := buffered.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
			unzipped, err := gzip.NewReader(buffered)
			if err != nil {
				return 0, fmt.Errorf("decompressing the object, whose Content-Encoding is gzip: %w", err)
			}
			g.plain = unzipped
		}
	}
	return g.plain.Read(p)
}

func (g *s3Gzip) Close() error { return g.stored.Close() }

// failure is a failed request's error (s3Error). One the store answered
// because the bucket is in another region, which it names in a header, says
// so: a HeadObject's answer has no body, and its error alone would be Bad
// Request or Moved Permanently.
func (s *s3Source) failure(err error) error {
	var answer *smithyhttp.ResponseError
	if errors.As(err, &answer) && answer.Response != nil && answer.Response.Response != nil {
		at, signed := answer.Response.Header.Get("X-Amz-Bucket-Region"), s.client.Options().Region
		switch answer.HTTPStatusCode() {
		case http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusBadRequest:
			if at != signed && s3RegionPattern.MatchString(at) {
				return fmt.Errorf("the bucket is in the region %s and the request was signed for %s; set request.region to %s: %w", at, signed, at, s3Told(err))
			}
		}
	}
	return s3Error(err)
}

// s3ArchivedCode is the store's code of an object in an archive storage
// class, such as GLACIER, which cannot be read until it is restored.
const s3ArchivedCode = "InvalidObjectState"

// s3Error returns a failed request's error in the form the file reads use
// (FileError). A missing object is fs.ErrNotExist, and a 403 answer
// says what the credentials lack, unless its code says that they are not
// why. Anything else is the SDK's error, which names the operation, the
// status and the store's own code.
func s3Error(err error) error {
	err = s3Told(err)
	var api smithy.APIError
	if errors.As(err, &api) && api.ErrorCode() == "NoSuchBucket" {
		return fmt.Errorf("the bucket does not exist: %w", err)
	}
	if api != nil && api.ErrorCode() == s3ArchivedCode {
		return fmt.Errorf("the object is archived, in a storage class such as GLACIER, and cannot be read until it is restored: %w", err)
	}
	var status interface{ HTTPStatusCode() int }
	if !errors.As(err, &status) {
		return err
	}
	switch status.HTTPStatusCode() {
	case http.StatusNotFound:
		return fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	case http.StatusForbidden:
		err = fmt.Errorf("access denied (403): the credentials need s3:GetObject on the object, and s3:ListBucket on the bucket for a missing object to be told apart and for a directory to be listed: %w", err)
	}
	return fetch.CredentialStatus(status.HTTPStatusCode(), err)
}
