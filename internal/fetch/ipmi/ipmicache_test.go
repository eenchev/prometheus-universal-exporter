package ipmi

import (
	"strconv"
	"testing"
	"time"
)

// The records kept are bounded over all targets: the least recently read
// target's go first.
func TestTheRecordsKeptAreBounded(t *testing.T) {
	cache := newIPMICache[int](func(records []ipmiSDR) int { return len(records) })
	now := time.Now()
	records := make([]ipmiSDR, sdrMaxRecords)
	for i := range 200 {
		cache.keep(strconv.Itoa(i), 1, records, now.Add(time.Duration(i)*time.Second))
		cache.keep(strconv.Itoa(i), 2, records, now.Add(time.Duration(i)*time.Second))
	}
	if want := ipmiCacheRecords / sdrMaxRecords; len(cache.targets) != want || cache.records != want*sdrMaxRecords {
		t.Errorf("%d targets with %d records, want %d targets", len(cache.targets), cache.records, want)
	}
	if cache.targets["0"] != nil || cache.targets["199"] == nil {
		t.Error("want the least recently read target dropped and the last one kept")
	}
}
