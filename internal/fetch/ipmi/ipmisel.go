package ipmi

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"time"
)

// The event log's entries (IPMI 2.0 § 31, § 32), with sel_entries: Get SEL
// Entry reads one entry a request, from the first, each naming the next,
// to the one whose next is 0xffff. A log of a thousand entries takes a
// thousand requests, so what was read is kept, by collector and target,
// as the SDR repository is: while the log's last erase stays the same, a
// scrape reads only the entries added since, from the last one kept on,
// and a log that neither gained nor lost one is not read at all. A log the
// BMC overwrote, its oldest entries dropped for new ones when full, is
// read again whole.

const (
	cmdGetSELEntry = 0x43
	// selMaxEntries bounds the entries a log is read for, past the few
	// thousand a BMC keeps; selEvents is how many of the newest the
	// document lists.
	selMaxEntries = 4096
	selEvents     = 100
	// selFirstTimestamp is the least timestamp of a time of day: the BMC
	// writes smaller ones counting from its start, before its clock is set
	// (§ 37.1).
	selFirstTimestamp = 0x20000000
)

// ipmiSELStamp is what says the log is the one read before.
type ipmiSELStamp struct {
	entries       int
	added, erased uint32
}

// ipmiSELKept is what was read of a log: its entries, and the ID of the
// last, which names the next once one is added.
type ipmiSELKept struct {
	entries []ipmiSELEntry
	last    uint16
}

// ipmiSELCache keeps the entries read of each target.
var ipmiSELCache = newIPMICache[ipmiSELStamp](func(log ipmiSELKept) int { return len(log.entries) })

// ipmiSELEntry is an entry of the log as read, and, for a system event, the
// controller that generated it, its address and LUN.
type ipmiSELEntry struct {
	event          ipmiSELEventDoc
	generator, lun byte
	number         byte
}

// ipmiSELEventDoc is an entry of the event log.
type ipmiSELEventDoc struct {
	RecordID int `json:"record_id"`
	// Timestamp is the entry's Unix seconds, by the BMC's clock; null for
	// an entry without one, or written before the clock was set.
	Timestamp *int64 `json:"timestamp"`
	// Type is system for a system event, oem_timestamped or oem for the
	// OEM records, of which the rest says nothing.
	Type           string `json:"type"`
	SensorType     string `json:"sensor_type"`
	SensorTypeCode int    `json:"sensor_type_code"`
	SensorNumber   int    `json:"sensor_number"`
	// Sensor is the sensor's name, when the sensors were read and the BMC
	// owns it; "" otherwise.
	Sensor string `json:"sensor"`
	// EventType is threshold, discrete, sensor_specific or oem, and
	// Offset the state of that type the event is of; Assertion says the
	// state began, not ended.
	EventType     string `json:"event_type"`
	EventTypeCode int    `json:"event_type_code"`
	Assertion     bool   `json:"assertion"`
	Offset        int    `json:"offset"`
	// Severity is a threshold event's: warning past a non-critical
	// threshold, critical past a critical or non-recoverable one; "" for
	// other events, whose types say no severity.
	Severity string `json:"severity"`
}

// ipmiSELTypeDoc counts a sensor type's events in the log.
type ipmiSELTypeDoc struct {
	SensorType string `json:"sensor_type"`
	Events     int    `json:"events"`
	// Assertions are those of a state beginning, Critical those past a
	// critical threshold, and NewestTimestamp the time of the newest.
	Assertions      int    `json:"assertions"`
	Critical        int    `json:"critical"`
	NewestTimestamp *int64 `json:"newest_timestamp"`
}

// selEntries reads the event log's entries, with Get SEL Info's answer,
// asked first unless sel asked it, and writes the newest of them and their
// counts by sensor type into doc. A log whose Get SEL Info was refused is
// not read: its error is the document's already.
func (s *ipmiSession) selEntries(ctx context.Context, doc *ipmiDocument, key string, selRead bool) error {
	if !selRead {
		if err := s.sel(ctx, doc); err != nil {
			return err
		}
	}
	if doc.SEL == nil {
		return nil
	}
	raw := func(t *int64) uint32 {
		if t == nil {
			return sdrUnknownTime
		}
		return uint32(*t) //nolint:gosec // G115: read from 32 bits
	}
	stamp := ipmiSELStamp{entries: doc.SEL.Entries, added: raw(doc.SEL.LastAddTimestamp), erased: raw(doc.SEL.LastEraseTimestamp)}
	known := ipmiSDRStamp{added: stamp.added, erased: stamp.erased}.known()
	now := time.Now()
	var read ipmiSELKept
	if stamp.entries > 0 {
		var err error
		if read, err = s.readSEL(ctx, key, stamp, known, now); err != nil {
			return err
		}
	}
	if known {
		ipmiSELCache.keep(key, stamp, read, now)
	}
	doc.SEL.Events, doc.SEL.EventsBySensorType = s.selDocs(read.entries)
	return nil
}

// readSEL is the log's entries: those kept of key, read on from the last of
// them when the log gained some since, else read whole.
func (s *ipmiSession) readSEL(ctx context.Context, key string, stamp ipmiSELStamp, known bool, now time.Time) (ipmiSELKept, error) {
	if !known {
		return s.walkSEL(ctx, ipmiSELKept{}, false)
	}
	at, kept, ok := ipmiSELCache.get(key, now)
	switch {
	case !ok || at.erased != stamp.erased || len(kept.entries) > stamp.entries:
		return s.walkSEL(ctx, ipmiSELKept{}, false)
	case at == stamp:
		return kept, nil
	}
	read, err := s.walkSEL(ctx, kept, true)
	var gone ipmiSELGoneError
	if !errors.As(err, &gone) && (err != nil || len(read.entries) == stamp.entries) {
		return read, err
	}
	// Overwritten, or the last entry kept deleted: what is kept is not the
	// start of the log.
	return s.walkSEL(ctx, ipmiSELKept{}, false)
}

// ipmiSELGoneError is the BMC's refusal of the last entry kept: the log no
// longer holds it, as when it was deleted, or overwritten with every other
// entry kept.
type ipmiSELGoneError struct{ error }

// walkSEL reads the log's entries: after those of kept, from the last of
// them on, with from, else from the first.
func (s *ipmiSession) walkSEL(ctx context.Context, kept ipmiSELKept, from bool) (ipmiSELKept, error) {
	read := ipmiSELKept{entries: []ipmiSELEntry{}}
	id := uint16(0)
	from = from && len(kept.entries) > 0
	if from {
		read.entries = slices.Clone(kept.entries)
		id = kept.last
	}
	seen := map[uint16]bool{}
	for {
		if seen[id] || len(read.entries) >= selMaxEntries {
			return ipmiSELKept{}, fmt.Errorf("the event log of %s lists entry %d twice, or more than %d entries", s.address, id, selMaxEntries)
		}
		seen[id] = true
		// Reservation 0 asks for a whole entry, which needs none.
		answer, err := s.command(ctx, netFnStorage, cmdGetSELEntry, 0, []byte{0, 0, byte(id), byte(id >> 8), 0, 0xff}, fmt.Sprintf("Get SEL Entry of entry %d", id))
		if err != nil {
			return ipmiSELKept{}, err
		}
		if answer.code != 0 || len(answer.data) < 18 {
			err := s.failed(fmt.Sprintf("Get SEL Entry of entry %d", id), answer, 18)
			if from && id == kept.last && answer.code != 0 {
				err = ipmiSELGoneError{err}
			}
			return ipmiSELKept{}, err
		}
		next, record := binary.LittleEndian.Uint16(answer.data), answer.data[2:18]
		if from && id == kept.last {
			from = false // the last entry kept, read again for its next
		} else {
			read.entries = append(read.entries, parseSELEntry(record))
		}
		read.last = binary.LittleEndian.Uint16(record)
		if next == sdrLastRecord {
			return read, nil
		}
		id = next
	}
}

// parseSELEntry reads a 16-byte entry of the log (§ 32.1 to § 32.3).
func parseSELEntry(r []byte) ipmiSELEntry {
	entry := ipmiSELEntry{event: ipmiSELEventDoc{RecordID: int(binary.LittleEndian.Uint16(r))}}
	e := &entry.event
	kind := r[2]
	if kind < 0xe0 {
		if t := binary.LittleEndian.Uint32(r[3:]); t != sdrUnknownTime && t >= selFirstTimestamp {
			seconds := int64(t)
			e.Timestamp = &seconds
		}
	}
	switch {
	case kind >= 0xe0:
		e.Type = "oem"
		return entry
	case kind >= 0xc0:
		e.Type = "oem_timestamped"
		return entry
	}
	e.Type = "system"
	entry.generator, entry.lun = r[7], r[8]&0x03
	e.SensorTypeCode, e.SensorType = int(r[10]), ipmiSensorType(r[10])
	entry.number, e.SensorNumber = r[11], int(r[11])
	e.EventTypeCode, e.EventType = int(r[12]&0x7f), ipmiReadingType(r[12]&0x7f)
	e.Assertion = r[12]&0x80 == 0
	e.Offset = int(r[13] & 0x0f)
	if e.EventTypeCode == 0x01 {
		// Lower and upper non-critical, critical and non-recoverable, each
		// going low and going high (table 42-2).
		e.Severity = "critical"
		if e.Offset <= 1 || e.Offset == 6 || e.Offset == 7 {
			e.Severity = "warning"
		}
	}
	return entry
}

// selDocs is the document's newest entries, the newest first, each with its
// sensor's name when the BMC owns it and the sensors were read, and the
// entries' counts by sensor type.
func (s *ipmiSession) selDocs(entries []ipmiSELEntry) ([]ipmiSELEventDoc, []ipmiSELTypeDoc) {
	events := make([]ipmiSELEventDoc, 0, min(len(entries), selEvents))
	for i := len(entries) - 1; i >= 0 && len(events) < selEvents; i-- {
		e := entries[i].event
		if entries[i].generator == ipmiBMCAddress {
			e.Sensor = s.sensorNames[[2]byte{entries[i].number, entries[i].lun}]
		}
		events = append(events, e)
	}
	byType := map[string]*ipmiSELTypeDoc{}
	for _, entry := range entries {
		e := entry.event
		if e.Type != "system" {
			continue
		}
		t := byType[e.SensorType]
		if t == nil {
			t = &ipmiSELTypeDoc{SensorType: e.SensorType}
			byType[e.SensorType] = t
		}
		t.Events++
		if e.Assertion {
			t.Assertions++
		}
		if e.Severity == "critical" {
			t.Critical++
		}
		if e.Timestamp != nil && (t.NewestTimestamp == nil || *e.Timestamp > *t.NewestTimestamp) {
			t.NewestTimestamp = e.Timestamp
		}
	}
	counts := make([]ipmiSELTypeDoc, 0, len(byType))
	for _, t := range byType {
		counts = append(counts, *t)
	}
	slices.SortFunc(counts, func(a, b ipmiSELTypeDoc) int { return cmp.Compare(a.SensorType, b.SensorType) })
	return events, counts
}
