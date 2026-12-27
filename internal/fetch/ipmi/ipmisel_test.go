package ipmi

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/ipmitest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// With sel_entries, a scrape reads the event log's entries and lists the
// newest first, each system event with its sensor type, its BMC sensor's
// name when the sensors were read, whether it began a state and, of a
// threshold, its severity; an OEM entry says no more than its type, and a
// time before the BMC's clock was set is null. Every entry is counted by
// sensor type. What was read is kept: a log unchanged is not read again; one
// that gained entries is read from the last kept on; one the BMC overwrote,
// its oldest dropped, or that holds fewer entries than kept, is read again
// whole; an erased one is empty. Without
// sel_entries, which the reads left out do not include, no entry is read.
func TestAnIPMIScrapeReadsTheEventLog(t *testing.T) {
	bmc := serverBMC(t)
	memory := ipmitest.SystemEvent(1, 1_700_000_000, 0x0c, 0x10, 0x6f, 0x03) // a DIMM's sensor-specific state 3, asserted
	hot := ipmitest.SystemEvent(2, 1_700_000_050, 0x01, 1, 0x01, 0x59)       // CPU Temp past upper critical, going high
	oem := append([]byte{3, 0, 0xe0}, make([]byte, 13)...)                   // OEM, no timestamp
	early := ipmitest.SystemEvent(4, 0x100, 0x01, 1, 0x81, 0x57)             // upper non-critical ended, before the clock
	later := ipmitest.SystemEvent(5, 1_700_000_200, 0x04, 2, 0x01, 0x52)     // Fan1 lower critical
	bmc.Edit(func(b *ipmitest.BMC) {
		b.SELEntries = [][]byte{memory, hot, oem}
		b.SEL = ipmitest.SELInfo(3, 1_700_000_100, 1_699_000_000)
	})
	c := ipmiCollector(t, "secret", func(_ *model.Collector, own *IPMIConfig) {
		own.Reports = []string{"sensors", "sel_entries"}
	})
	asked := 0
	entriesAsked := func() int {
		n := 0
		all := bmc.Asked()
		for _, a := range all[asked:] {
			if a.NetFn == ipmitest.NetFnStorage && a.Cmd == ipmitest.CmdGetSELEntry {
				n++
			}
		}
		asked = len(all)
		return n
	}
	events := func(doc ipmiDocument) string {
		var out []string
		for _, e := range doc.SEL.Events {
			at := "null"
			if e.Timestamp != nil {
				at = strconv.FormatInt(*e.Timestamp, 10)
			}
			out = append(out, fmt.Sprintf("%d:%s:%s:%s:%s:%v:%d:%s@%s", e.RecordID, e.Type, e.SensorType, e.Sensor, e.EventType, e.Assertion, e.Offset, e.Severity, at))
		}
		return strings.Join(out, " ")
	}
	scrape := func() ipmiDocument {
		t.Helper()
		doc, err := ipmiDoc(t, c, bmc.Addr, 0)
		if err != nil {
			t.Fatal(err)
		}
		if doc.SEL == nil || doc.SEL.Events == nil || len(doc.Errors) != 0 {
			t.Fatalf("sel %+v, errors %q", doc.SEL, doc.Errors)
		}
		return doc
	}

	doc := scrape()
	want := "3:oem::::false:0:@null 2:system:temperature:CPU Temp:threshold:true:9:critical@1700000050 1:system:memory:DIMM1:sensor_specific:true:3:@1700000000"
	if got := events(doc); got != want {
		t.Errorf("events %s\nwant   %s", got, want)
	}
	counts := fmt.Sprintf("%+v", doc.SEL.EventsBySensorType)
	if !strings.HasPrefix(counts, "[{SensorType:memory Events:1 Assertions:1 Critical:0 NewestTimestamp:") || !strings.Contains(counts, "{SensorType:temperature Events:1 Assertions:1 Critical:1") || len(doc.SEL.EventsBySensorType) != 2 {
		t.Errorf("counts %s", counts)
	}
	if n := entriesAsked(); n != 3 {
		t.Errorf("the first scrape asked %d entries, want 3", n)
	}
	if scrape(); entriesAsked() != 0 {
		t.Error("an unchanged log was read again")
	}

	bmc.Edit(func(b *ipmitest.BMC) {
		b.SELEntries = append(b.SELEntries, early)
		b.SEL = ipmitest.SELInfo(4, 1_700_000_150, 1_699_000_000)
	})
	doc = scrape()
	if got := events(doc); !strings.HasPrefix(got, "4:system:temperature:CPU Temp:threshold:false:7:warning@null 3:oem") {
		t.Errorf("events %s", got)
	}
	if n := entriesAsked(); n != 2 {
		t.Errorf("a log that gained one entry: %d asked, want the last kept and the new one", n)
	}

	bmc.Edit(func(b *ipmitest.BMC) {
		b.SELEntries = [][]byte{hot, oem, early, later}
		b.SEL = ipmitest.SELInfo(4, 1_700_000_200, 1_699_000_000)
	})
	doc = scrape()
	if got := events(doc); !strings.HasPrefix(got, "5:system:fan:Fan1:threshold:true:2:critical@1700000200 4:") || len(doc.SEL.Events) != 4 {
		t.Errorf("an overwritten log: %s", got)
	}
	if n := entriesAsked(); n != 6 {
		t.Errorf("an overwritten log: %d asked, want 2 from the last kept and 4 again", n)
	}
	bmc.Edit(func(b *ipmitest.BMC) {
		b.SELEntries = [][]byte{early, later}
		b.SEL = ipmitest.SELInfo(2, 1_700_000_200, 1_699_000_000)
	})
	if doc = scrape(); len(doc.SEL.Events) != 2 || entriesAsked() != 2 {
		t.Errorf("a log with fewer entries than kept is read again whole: %s", events(doc))
	}

	// The last entry kept is gone, deleted or overwritten with the rest, so
	// its next cannot be asked: the log is read again whole.
	bmc.Edit(func(b *ipmitest.BMC) {
		b.SELEntries = [][]byte{memory, hot, oem}
		b.SEL = ipmitest.SELInfo(3, 1_700_000_250, 1_699_000_000)
	})
	if doc = scrape(); len(doc.SEL.Events) != 3 || entriesAsked() != 4 {
		t.Errorf("a log without the last entry kept: %s", events(doc))
	}

	bmc.Edit(func(b *ipmitest.BMC) {
		b.SELEntries = nil
		b.SEL = ipmitest.SELInfo(0, 1_700_000_200, 1_700_000_300)
	})
	if doc = scrape(); len(doc.SEL.Events) != 0 || len(doc.SEL.EventsBySensorType) != 0 || entriesAsked() != 0 {
		t.Errorf("an erased log: %s", events(doc))
	}

	// A refused Get SEL Info is one error, with sel and sel_entries both
	// read, and no entry is asked.
	bmc.Edit(func(b *ipmitest.BMC) {
		b.Codes = map[[2]byte]byte{{ipmitest.NetFnStorage, ipmitest.CmdGetSELInfo}: 0xd4}
	})
	both := ipmiCollector(t, "secret", func(_ *model.Collector, own *IPMIConfig) { own.Reports = []string{"sel", "sel_entries"} })
	if doc, err := ipmiDoc(t, both, bmc.Addr, 0); err != nil || doc.SEL != nil || len(doc.Errors) != 1 || entriesAsked() != 0 {
		t.Errorf("a refused Get SEL Info: %v, sel %+v, errors %q", err, doc.SEL, doc.Errors)
	}
	bmc.Edit(func(b *ipmitest.BMC) { b.Codes = nil })

	doc, err := ipmiDoc(t, ipmiCollector(t, "secret", nil), bmc.Addr, 0)
	if err != nil || doc.SEL == nil || doc.SEL.Events != nil || entriesAsked() != 0 {
		t.Errorf("without sel_entries: %v, sel %+v", err, doc.SEL)
	}
	if own := ipmiRequest(ipmiCollector(t, "secret", nil)); slices.Contains(own.Reports, readSELEntries) {
		t.Errorf("the reads left out include sel_entries: %q", own.Reports)
	}
}

// A log whose times the BMC does not know is read whole at each scrape, as
// nothing tells it changed; an OEM entry with a time keeps it; a log that
// lists an entry twice, and a Get SEL Entry the BMC refuses, are errors of
// the document rather than reads without end.
func TestAnIPMIEventLogOfUnknownTimesOrALoop(t *testing.T) {
	bmc := serverBMC(t)
	stamped := append([]byte{7, 0, 0xc0}, ipmitest.SystemEvent(7, 1_700_000_000, 0, 0, 0, 0)[3:]...)
	bmc.Edit(func(b *ipmitest.BMC) {
		b.SELEntries = [][]byte{ipmitest.SystemEvent(1, 1_700_000_000, 0x0c, 0x10, 0x6f, 0x03), stamped}
		b.SEL = ipmitest.SELInfo(2, 0xffffffff, 0xffffffff)
	})
	c := ipmiCollector(t, "secret", func(_ *model.Collector, own *IPMIConfig) { own.Reports = []string{"sel_entries"} })
	entries := func() int {
		n := 0
		for _, a := range bmc.Asked() {
			if a.NetFn == ipmitest.NetFnStorage && a.Cmd == ipmitest.CmdGetSELEntry {
				n++
			}
		}
		return n
	}
	for range 2 {
		doc, err := ipmiDoc(t, c, bmc.Addr, 0)
		if err != nil || len(doc.Errors) != 0 || len(doc.SEL.Events) != 2 || doc.SEL.Events[0].Type != "oem_timestamped" || doc.SEL.Events[0].Timestamp == nil {
			t.Fatalf("%v, errors %q, sel %+v", err, doc.Errors, doc.SEL)
		}
	}
	if n := entries(); n != 4 {
		t.Errorf("%d entries asked over two scrapes, want the log read whole at each", n)
	}

	bmc.Edit(func(b *ipmitest.BMC) {
		b.SELEntries = [][]byte{ipmitest.SystemEvent(1, 1_700_000_000, 0x0c, 0x10, 0x6f, 0x03), ipmitest.SystemEvent(1, 1_700_000_001, 0x0c, 0x10, 0x6f, 0x03)}
	})
	// 0 is a time the BMC does not know too, as OpenIPMI's says it.
	bmc.Edit(func(b *ipmitest.BMC) { b.SEL = ipmitest.SELInfo(2, 0, 0) })
	doc, err := ipmiDoc(t, c, bmc.Addr, 0)
	if err != nil || doc.SEL.LastAddTimestamp != nil || doc.SEL.LastEraseTimestamp != nil {
		t.Errorf("times of 0: %v, sel %+v", err, doc.SEL)
	}
	if err != nil || len(doc.Errors) != 1 || !strings.Contains(doc.Errors[0], "lists entry 1 twice") {
		t.Errorf("a log that loops: %v, errors %q", err, doc.Errors)
	}
	bmc.Edit(func(b *ipmitest.BMC) {
		b.Codes = map[[2]byte]byte{{ipmitest.NetFnStorage, ipmitest.CmdGetSELEntry}: 0xd5}
	})
	doc, err = ipmiDoc(t, c, bmc.Addr, 0)
	if err != nil || len(doc.Errors) != 1 || !strings.Contains(doc.Errors[0], "Get SEL Entry of entry 0") {
		t.Errorf("a refused Get SEL Entry: %v, errors %q", err, doc.Errors)
	}
}
