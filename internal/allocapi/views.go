package allocapi

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

// In allocator mode each replica makes the chained requests and the reads of
// its own share, so what the pages of the chained collectors and of a request
// type show (statusviews) is spread over the replicas. The allocator's leader
// shows them together. A heartbeat's reply asks for them and says what the
// leader has; the replica posts the parts that differ to ViewsPath, each
// compressed. The leader keeps a part as it came and reads it when a page is
// asked for, so a part costs it little until then.

// Views are the parts of a replica's views. Member, Instance and Sequence are
// those of the heartbeat whose reply asked.
type Views struct {
	Member   string `json:"member"`
	Instance string `json:"instance"`
	Sequence uint64 `json:"sequence"`
	// Parts are all the parts the replica has, by name: ChainsPart, or
	// TablePart's of a table. The allocator drops the others it held.
	Parts map[string]ViewPart `json:"parts"`
}

// ViewPart is a part: the digest of its JSON, and the JSON compressed with
// gzip, nil when the allocator has the part of that digest.
type ViewPart struct {
	Digest string `json:"digest"`
	Data   []byte `json:"data,omitempty"`
}

// ChainsPart is the name of the part that is a ChainTrips.
const ChainsPart = "chains"

// TablePart is the name of the part that is the TableRows of a table of a
// request type's section.
func TablePart(requestType, table string) string { return requestType + "/" + table }

// The bounds of Views: the JSON of a part, which the replica cuts it to, the
// number of parts, and what the allocator reads of a post.
const (
	MaxViewPartBytes = 512 << 10
	MaxViewParts     = 32
	MaxViewsBytes    = 4 << 20
)

// ChainTrips are the last trips of a replica's chained collectors, those that
// failed first. Unlisted counts those left out for room.
type ChainTrips struct {
	Trips    []ChainTrip `json:"trips"`
	Unlisted int         `json:"unlisted,omitempty"`
}

// ChainTrip is a chained collector's last trip on a replica: when it ended,
// RFC 3339 in UTC, the static target it was a scrape of, "" for a probe, the
// target as logs show it, the requests it sent, whether it failed at a step,
// and the blocks of its diagram.
type ChainTrip struct {
	Collector    string       `json:"collector"`
	At           string       `json:"at"`
	StaticTarget string       `json:"static_target,omitempty"`
	Target       string       `json:"target,omitempty"`
	Requests     int          `json:"requests"`
	Failed       bool         `json:"failed,omitempty"`
	Blocks       []ChainBlock `json:"blocks"`
}

// ChainBlock is one block of a chain's workflow diagram, a step: its state's
// class and word, its lines of text, whether it is drawn as a stack, as a
// fan-out is, the amber note under it, for a cut fan-out, and the id of the
// element it links to, "" for none.
type ChainBlock struct {
	Class   string   `json:"class"`
	Word    string   `json:"-"`
	Lines   []string `json:"lines"`
	Stacked bool     `json:"stacked,omitempty"`
	Note    string   `json:"note,omitempty"`
	Link    string   `json:"-"`
}

// TableRows are the rows of a table of a request type's section, as
// fetch.StatusTable has them. More says what the replica's own page leaves
// out of them, and Unlisted counts the rows left out for room.
type TableRows struct {
	Rows     [][]TableCell `json:"rows"`
	More     string        `json:"more,omitempty"`
	Unlisted int           `json:"unlisted,omitempty"`
}

// TableCell is a cell, with the fields of fetch.StatusCell. The note of a
// cell that is a time is left out: it says how long ago that was.
type TableCell struct {
	Text string   `json:"t"`
	Note string   `json:"n,omitempty"`
	Bad  bool     `json:"b,omitempty"`
	Warn bool     `json:"w,omitempty"`
	Long bool     `json:"l,omitempty"`
	At   bool     `json:"a,omitempty"`
	Wide bool     `json:"i,omitempty"`
	Num  *float64 `json:"v,omitempty"`
}

// FailingFirst orders rows for a cut, those with a cell marked bad or as a
// warning first.
func FailingFirst(a, b []TableCell) int {
	failing := func(row []TableCell) bool {
		return slices.ContainsFunc(row, func(c TableCell) bool { return c.Bad || c.Warn })
	}
	return TrueFirst(failing(a), failing(b))
}

// TrueFirst orders what is true before what is not.
func TrueFirst(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}

// FitRows are the first of rows whose JSON fits in a part, and how many are
// left out.
func FitRows[T any](rows []T) (kept []T, unlisted int) {
	// What is around the rows, and their count, fits in the rest.
	size := 1 << 10
	for i := range rows {
		body, err := json.Marshal(rows[i])
		if err != nil {
			return rows[:i], len(rows) - i
		}
		if size += len(body) + 1; size > MaxViewPartBytes {
			return rows[:i], len(rows) - i
		}
	}
	return rows, 0
}

// PackPart is v as a part, without its data when held is its digest.
func PackPart(v any, held string) (ViewPart, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return ViewPart{}, err
	}
	sum := sha256.Sum256(body)
	part := ViewPart{Digest: hex.EncodeToString(sum[:8])}
	if part.Digest == held {
		return part, nil
	}
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(body); err != nil {
		return ViewPart{}, err
	}
	if err := w.Close(); err != nil {
		return ViewPart{}, err
	}
	part.Data = b.Bytes()
	return part, nil
}

// errPartTooLarge refuses a part that is larger uncompressed than any replica
// sends.
var errPartTooLarge = errors.New("the part is larger than a replica sends")

// UnpackPart reads the data of a part into v.
func UnpackPart(data []byte, v any) error {
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("the part is not compressed with gzip: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(r, MaxViewPartBytes+1))
	if err != nil {
		return err
	}
	if len(body) > MaxViewPartBytes {
		return errPartTooLarge
	}
	return json.Unmarshal(body, v)
}
