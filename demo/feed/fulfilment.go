package main

// The fulfilment of the demo's world: each region's orders are split
// between its warehouses, packed there ten minutes after they were placed
// (the packing lines, industrial.go) and handed to the carriers by a
// dispatch job that runs every five minutes, an hour after they were
// placed. conf/init-mysql.sql computes the same from the same clock, so the
// fulfilment database, the packing lines and the dispatch job's files agree
// with the shop: a warehouse's orders >= its packed parcels >= its shipped
// parcels, the warehouses of a region add up to its orders, and the
// carriers of a warehouse add up to its shipped parcels.

import (
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Delays of the fulfilment, in seconds.
const (
	packDelay      = 600
	dispatchDelay  = 3600
	dispatchPeriod = 300
)

// warehouseShares are the share of its region's orders each warehouse
// fulfils, in the order the split goes; conf/init-mysql.sql has the same.
var warehouseShares = map[string]float64{"sofia": 0.4, "berlin": 0.6, "newark": 1, "singapore": 1}

type carrier struct {
	name  string
	share float64
}

// carriers take a warehouse's shipped parcels, in the order the split goes;
// conf/init-mysql.sql has the same, the last at position 3.
var carriers = []carrier{{"dhl", 0.5}, {"ups", 0.3}, {"local", 0.2}}

// ordersAt is a region's orders at t seconds of the world.
func ordersAt(r region, t float64) int { return int(math.Floor(r.rate * max(t, 0))) }

// split splits total by shares as conf/init.sql and conf/init-mysql.sql do:
// each name in turn takes its share of what the names before it left,
// rounded down, and the last the rest. So the parts add up to total, and as
// total grows none of them ever goes down, which would be a counter's reset.
// Rounding down each one's share of the whole total would not do: the last
// loses one when two others gain one at once.
func split(total int, names []string, share func(string) float64) map[string]int {
	out, left, shares := map[string]int{}, total, 1.0
	for i, name := range names {
		n := left
		if i < len(names)-1 {
			n = int(math.Floor(float64(left) * (share(name) / shares)))
		}
		out[name] = n
		left -= n
		shares -= share(name)
	}
	return out
}

func warehouseSplit(r region, total int) map[string]int {
	return split(total, r.warehouses, func(w string) float64 { return warehouseShares[w] })
}

// lastDispatch is when the dispatch job last ran, at t seconds of the world.
func lastDispatch(t float64) float64 { return math.Floor(t/dispatchPeriod) * dispatchPeriod }

// fulfilment is what a warehouse has of its region's orders at t: placed,
// packed and shipped.
type fulfilment struct{ ordered, packed, shipped int }

func fulfilmentAt(w string, t float64) fulfilment {
	reg, _ := regionNamed(warehouseRegion(w))
	return fulfilment{
		ordered: warehouseSplit(reg, ordersAt(reg, t))[w],
		packed:  warehouseSplit(reg, ordersAt(reg, t-packDelay))[w],
		shipped: warehouseSplit(reg, ordersAt(reg, lastDispatch(t)-dispatchDelay))[w],
	}
}

// carrierSplit splits a warehouse's shipped parcels between the carriers.
func carrierSplit(shipped int) map[string]int {
	names := make([]string, len(carriers))
	shares := map[string]float64{}
	for i, c := range carriers {
		names[i] = c.name
		shares[c.name] = c.share
	}
	return split(shipped, names, func(c string) float64 { return shares[c] })
}

// dispatchFile is the textfile the dispatch job of a warehouse writes when
// it runs at t seconds of the world, as node_exporter's textfile collector
// reads them: the parcels handed to each carrier so far, and its last run.
func dispatchFile(w string, run float64) string {
	shipped := fulfilmentAt(w, run).shipped
	before := fulfilmentAt(w, run-dispatchPeriod).shipped
	byCarrier := carrierSplit(shipped)
	var b strings.Builder
	b.WriteString("# HELP dispatch_parcels_total Parcels the dispatch job handed to each carrier.\n# TYPE dispatch_parcels_total counter\n")
	for _, c := range carriers {
		fmt.Fprintf(&b, "dispatch_parcels_total{carrier=%q} %d\n", c.name, byCarrier[c.name])
	}
	fmt.Fprintf(&b, `# HELP dispatch_last_run_parcels Parcels the last run of the dispatch job handed over.
# TYPE dispatch_last_run_parcels gauge
dispatch_last_run_parcels %d
# HELP dispatch_last_run_timestamp_seconds When the dispatch job last ran.
# TYPE dispatch_last_run_timestamp_seconds gauge
dispatch_last_run_timestamp_seconds %d
# HELP dispatch_last_run_duration_seconds How long the dispatch job's last run took.
# TYPE dispatch_last_run_duration_seconds gauge
dispatch_last_run_duration_seconds %.2f
`, shipped-before, epoch0.Add(time.Duration(run)*time.Second).Unix(), 2+0.05*float64(shipped-before))
	return b.String()
}

// writeDispatchFiles writes each warehouse's dispatch file into dir, as
// the job leaves it after each run, its time the run's, and again after
// each run, until stop is closed.
func writeDispatchFiles(dir string, stop <-chan struct{}) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	written := -1.0
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if run := lastDispatch(worldSeconds()); run != written {
			at := epoch0.Add(time.Duration(run) * time.Second)
			for _, w := range warehouses {
				path := filepath.Join(dir, w+".prom")
				// Written beside and renamed, as the job does, so a scrape
				// never reads half a file.
				if err := os.WriteFile(path+".tmp", []byte(dispatchFile(w, run)), 0o600); err != nil {
					return err
				}
				if err := os.Rename(path+".tmp", path); err != nil {
					return err
				}
				if err := os.Chtimes(path, at, at); err != nil {
					return err
				}
			}
			slog.Info("the dispatch job ran", "at", at.Format(time.RFC3339))
			written = run
		}
		select {
		case <-stop:
			return nil
		case <-tick.C:
		}
	}
}
