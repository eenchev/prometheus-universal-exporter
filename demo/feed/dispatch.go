package main

// The dispatch job's API, which takes three kinds of request to read, as
// many APIs do: the last run gives its id, the run's list its manifests, one
// a warehouse, and each manifest its parcels by carrier. The dispatch_api
// collector chains them, and fans out over the manifests
// (docs/REQUESTS-PAGINATION.md#chained-requests). Every answer about a run
// is computed at the moment the run began, which its id names: a chain that
// begins just before a run and ends just after it reads one run throughout.
// The parcels are those of the dispatch textfiles and of MySQL
// (fulfilment.go).

import (
	"net/http"
	"slices"
	"time"
)

// runLayout is how a run's id writes when it began.
const runLayout = "20060102T150405Z"

func dispatchAPI(mux *http.ServeMux) {
	mux.HandleFunc("GET /dispatch/runs/latest", func(w http.ResponseWriter, _ *http.Request) {
		run := lastDispatch(worldSeconds())
		writeJSON(w, http.StatusOK, map[string]any{"id": runID(run), "began_at": worldTime(run).Format(time.RFC3339)})
	})
	mux.HandleFunc("GET /dispatch/runs/{run}/manifests", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := runNamed(r.PathValue("run"), worldSeconds()); !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such run"})
			return
		}
		list := make([]map[string]string, 0, len(warehouses))
		for _, name := range warehouses {
			list = append(list, map[string]string{"warehouse": name, "region": warehouseRegion(name)})
		}
		writeJSON(w, http.StatusOK, map[string]any{"manifests": list})
	})
	mux.HandleFunc("GET /dispatch/runs/{run}/manifests/{warehouse}", func(w http.ResponseWriter, r *http.Request) {
		run, ok := runNamed(r.PathValue("run"), worldSeconds())
		if !ok || !slices.Contains(warehouses, r.PathValue("warehouse")) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such manifest"})
			return
		}
		writeJSON(w, http.StatusOK, manifestOf(r.PathValue("warehouse"), run))
	})
}

// runID is the id of the run at t seconds of the world.
func runID(t float64) string { return worldTime(t).Format(runLayout) }

// runNamed is the run of an id, in seconds of the world; ok is false for an
// id that no run has had by now.
func runNamed(id string, now float64) (run float64, ok bool) {
	at, err := time.Parse(runLayout, id)
	if err != nil {
		return 0, false
	}
	run = at.Sub(epoch0).Seconds()
	return run, run >= 0 && run <= now && lastDispatch(run) == run
}

// manifest is what a run handed over of a warehouse's parcels, and what all
// runs so far have, in all and by carrier.
type manifest struct {
	RunParcels   int               `json:"run_parcels"`
	TotalParcels int               `json:"total_parcels"`
	Carriers     []manifestCarrier `json:"carriers"`
}

type manifestCarrier struct {
	Name         string `json:"name"`
	TotalParcels int    `json:"total_parcels"`
}

func manifestOf(warehouse string, run float64) manifest {
	shipped := fulfilmentAt(warehouse, run).shipped
	m := manifest{RunParcels: shipped - fulfilmentAt(warehouse, run-dispatchPeriod).shipped, TotalParcels: shipped}
	byCarrier := carrierSplit(shipped)
	for _, c := range carriers {
		m.Carriers = append(m.Carriers, manifestCarrier{c.name, byCarrier[c.name]})
	}
	return m
}
