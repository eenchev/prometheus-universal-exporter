package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The dispatch API's manifests of a run agree with the run's textfiles and
// with themselves: a warehouse's carriers add up to its parcels. An id that
// is no run's is not found.
func TestTheDispatchAPIAgreesWithTheTextfiles(t *testing.T) {
	mux := http.NewServeMux()
	dispatchAPI(mux)
	get := func(path string, code int, into any) {
		t.Helper()
		answer := httptest.NewRecorder()
		mux.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, path, nil))
		if answer.Code != code {
			t.Fatalf("%s is answered %d, want %d", path, answer.Code, code)
		}
		if err := json.Unmarshal(answer.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}
	var latest struct{ ID string }
	get("/dispatch/runs/latest", http.StatusOK, &latest)
	run, ok := runNamed(latest.ID, worldSeconds())
	if !ok {
		t.Fatalf("the latest run, %q, is no run", latest.ID)
	}
	var list struct{ Manifests []struct{ Warehouse string } }
	get("/dispatch/runs/"+latest.ID+"/manifests", http.StatusOK, &list)
	if len(list.Manifests) != len(warehouses) {
		t.Fatalf("%d manifests, want one a warehouse", len(list.Manifests))
	}
	for _, listed := range list.Manifests {
		var m manifest
		get("/dispatch/runs/"+latest.ID+"/manifests/"+listed.Warehouse, http.StatusOK, &m)
		file, sum := dispatchFile(listed.Warehouse, run), 0
		for _, c := range m.Carriers {
			sum += c.TotalParcels
			if want := fmt.Sprintf("dispatch_parcels_total{carrier=%q} %d\n", c.Name, c.TotalParcels); !strings.Contains(file, want) {
				t.Errorf("%s's textfile has no %q:\n%s", listed.Warehouse, want, file)
			}
		}
		if sum != m.TotalParcels || !strings.Contains(file, fmt.Sprintf("dispatch_last_run_parcels %d\n", m.RunParcels)) {
			t.Errorf("%s: carriers add up to %d of %d, the run handed over %d:\n%s", listed.Warehouse, sum, m.TotalParcels, m.RunParcels, file)
		}
	}
	// A region's handover adds up its warehouses' manifests.
	for _, reg := range regions {
		var last struct{ Run string }
		get("/handovers/"+reg.name+"/latest", http.StatusOK, &last)
		var h handover
		get("/handovers/"+reg.name+"/"+latest.ID, http.StatusOK, &h)
		if _, ok := runNamed(last.Run, worldSeconds()); !ok || h.Warehouses != len(reg.warehouses) || len(h.Carriers) != len(carriers) {
			t.Fatalf("%s's last run is %q, its handover %+v", reg.name, last.Run, h)
		}
		for i, c := range h.Carriers {
			want := 0
			for _, name := range reg.warehouses {
				want += manifestOf(name, run).Carriers[i].TotalParcels
			}
			if c.TotalParcels != want {
				t.Errorf("%s has had %d parcels of %s, its warehouses' manifests say %d", c.Name, c.TotalParcels, reg.name, want)
			}
		}
	}
	get("/handovers/mars/latest", http.StatusNotFound, &struct{}{})
	for _, id := range []string{"20261201T000001Z", "20991231T000000Z", "yesterday"} {
		get("/dispatch/runs/"+id+"/manifests", http.StatusNotFound, &struct{}{})
		get("/handovers/eu/"+id, http.StatusNotFound, &struct{}{})
	}
}
