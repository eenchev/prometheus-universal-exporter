package main

// The shop's bucket, shop-reports, on a store that speaks the S3 API as far
// as the demo's s3file collectors ask it: HeadObject, GetObject and
// ListObjectsV2, with the bucket in the URL's path. It holds what the shop's
// jobs upload:
//
//   - stock-counts/<warehouse>.json, each warehouse's last stock count,
//     uploaded when it is counted, the count the inventory CSV serves;
//   - backups/orders-db.json, the report of the orders database's hourly
//     backup, with the orders the shop had when it began.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"hash/crc32"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	bucketName = "shop-reports"
	// bucketKeyID is the access key demo/start.sh gives the exporters.
	bucketKeyID = "demo"
	// backupPeriod is how often the orders database is backed up, in
	// seconds, and backupTime the most a backup takes.
	backupPeriod = 3600
	backupTime   = 60
)

type bucketObject struct {
	key      string
	body     []byte
	modified time.Time
}

func (o bucketObject) etag() string {
	sum := sha256.Sum256(o.body) // Any text will do that changes with the object.
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// worldTime is the time t seconds of the world.
func worldTime(t float64) time.Time { return epoch0.Add(time.Duration(t * float64(time.Second))) }

// bucketObjects is what the bucket holds now, in the order of the keys.
func bucketObjects() []bucketObject {
	now := worldSeconds()
	object := func(key string, modified float64, v any) bucketObject {
		body, _ := json.Marshal(v)
		return bucketObject{key, body, worldTime(modified).Truncate(time.Second)}
	}
	started := math.Floor((now-backupTime)/backupPeriod) * backupPeriod
	total := 0
	for _, r := range regions {
		total += ordersAt(r, started)
	}
	// A row of an order takes about 180 bytes of the dump, and each second
	// writes four megabytes of it, after the ten the snapshot takes.
	bytes := total * 180
	took := math.Min(10+float64(bytes)/4e6, backupTime)
	out := []bucketObject{object("backups/orders-db.json", started+took, map[string]any{
		"database":    "orders",
		"status":      "ok",
		"started_at":  worldTime(started).Format(time.RFC3339),
		"finished_at": worldTime(started + took).Format(time.RFC3339),
		"duration":    strconv.FormatFloat(took, 'f', 1, 64) + "s",
		"bytes":       bytes,
		"orders":      total,
	})}
	counted := math.Floor(now/stockCount) * stockCount
	for _, w := range slices.Sorted(slices.Values(warehouses)) {
		items := make([]map[string]any, 0, len(products))
		for i, p := range products {
			items = append(items, map[string]any{"product": p.name, "sku": p.sku, "quantity": quantity(w, i)})
		}
		out = append(out, object("stock-counts/"+w+".json", counted, map[string]any{
			"warehouse": w, "region": warehouseRegion(w), "counted_at": worldTime(counted).Format(time.RFC3339), "items": items,
		}))
	}
	return out
}

// bucketListing is the answer of a ListObjectsV2.
type bucketListing struct {
	XMLName     xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListBucketResult"`
	Name        string
	Prefix      string
	KeyCount    int
	MaxKeys     int
	IsTruncated bool
	Contents    []bucketEntry
}

type bucketEntry struct {
	Key          string
	LastModified string
	ETag         string
	Size         int
}

type bucketError struct {
	XMLName xml.Name `xml:"Error"`
	Code    string
	Message string
}

func bucketFail(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_ = xml.NewEncoder(w).Encode(bucketError{Code: code, Message: message})
}

// bucket serves the store. It looks at the access key a request is signed
// with and does not check the signature.
func bucket() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		switch {
		case !strings.Contains(r.Header.Get("Authorization"), "Credential="+bucketKeyID+"/"):
			bucketFail(w, http.StatusForbidden, "AccessDenied", "Access Denied")
			return
		case name != bucketName:
			bucketFail(w, http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist")
			return
		case key == "" && r.URL.Query().Get("list-type") == "2":
			listBucket(w, r.URL.Query().Get("prefix"))
			return
		}
		for _, o := range bucketObjects() {
			if o.key != key {
				continue
			}
			h := w.Header()
			h.Set("Content-Type", "application/json")
			h.Set("Content-Length", strconv.Itoa(len(o.body)))
			h.Set("Last-Modified", o.modified.UTC().Format(http.TimeFormat))
			h.Set("ETag", o.etag())
			if r.Header.Get("X-Amz-Checksum-Mode") == "ENABLED" {
				sum := binary.BigEndian.AppendUint32(nil, crc32.ChecksumIEEE(o.body))
				h.Set("X-Amz-Checksum-Crc32", base64.StdEncoding.EncodeToString(sum))
				h.Set("X-Amz-Checksum-Type", "FULL_OBJECT")
			}
			if r.Method != http.MethodHead {
				_, _ = w.Write(o.body)
			}
			return
		}
		bucketFail(w, http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
	})
}

// listBucket lists the objects under prefix, all in one page. No prefix the
// demo lists has another below it.
func listBucket(w http.ResponseWriter, prefix string) {
	listing := bucketListing{Name: bucketName, Prefix: prefix, MaxKeys: 1000}
	for _, o := range bucketObjects() {
		if strings.HasPrefix(o.key, prefix) {
			listing.Contents = append(listing.Contents, bucketEntry{o.key, o.modified.UTC().Format("2006-01-02T15:04:05.000Z"), o.etag(), len(o.body)})
		}
	}
	listing.KeyCount = len(listing.Contents)
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(listing)
}
