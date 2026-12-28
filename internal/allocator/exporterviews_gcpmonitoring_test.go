//go:build request_type_gcpmonitoring && (!select_request_types || request_type_http)

package allocator

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// The leader's page of Google Cloud Monitoring has the rows of every exporter,
// each naming its own, in the order the exporter's page has them, and what is
// billed added up.
func TestTheAllocatorShowsGoogleCloudOfEveryExporter(t *testing.T) {
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, readsConfig, readsTargets, "")), "r1", "r2")
	texts := func(cells ...string) (row []allocapi.TableCell) {
		for _, text := range cells {
			row = append(row, allocapi.TableCell{Text: text})
		}
		return row
	}
	typeRow := func(name, series, failure string, n float64) []allocapi.TableCell {
		row := texts(name, "gcp", "projects/hub-one", series, "1s", "2026-12-28T10:00:00Z", failure)
		row[3].Num, row[5].At = &n, true
		return row
	}
	post := func(member string, billed []allocapi.TableCell, types ...[]allocapi.TableCell) {
		postParts(t, a, member, map[string]any{
			allocapi.TablePart("gcpmonitoring", "projects"): allocapi.TableRows{Rows: [][]allocapi.TableCell{billed}},
			allocapi.TablePart("gcpmonitoring", "types"):    allocapi.TableRows{Rows: types, Unlisted: 7},
			allocapi.TablePart("gcpmonitoring", "targets"):  allocapi.TableRows{Rows: [][]allocapi.TableCell{texts("too", "few")}},
		})
	}
	post("r1", texts("projects/hub-one", "1", "10", "0", "100", "7200"), typeRow("busy", "500", "", 500))
	post("r2", texts("projects/hub-one", "2", "20", "3", "200", "14400"), typeRow("broken", "0", "403", 0), typeRow("quiet", "4", "", 4))

	h := a.Handler("")
	page := strings.ReplaceAll(ask(h, "/?view=gcpmonitoring", "").Body.String(), "<wbr>", "")
	for _, want := range []string{"<h1>GCP Cloud Monitoring</h1>", `id="gcpmonitoring-types"`, `data-label="Exporter"><span class="v">r2</span>`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	v := statusViewOf[ViewStatus](t, h, "view=gcpmonitoring", "")
	tables := map[string]fetch.StatusTable{}
	for _, table := range v.Section.Tables {
		tables[table.Name] = table
	}
	rows := func(name string) (out [][]string) {
		for _, row := range tables[name].Rows {
			var cells []string
			for _, cell := range row {
				cells = append(cells, cell.Text)
			}
			out = append(out, cells)
		}
		return out
	}
	if got, want := rows("projects"), []string{"projects/hub-one", "3", "30", "3", "300", "21600"}; len(got) != 1 || !slices.Equal(got[0], want) {
		t.Errorf("what is billed is %v, want %v", got, want)
	}
	types := rows("types")
	if len(types) != 3 || types[0][0] != "broken" || types[0][1] != "r2" || types[1][0] != "busy" || types[1][1] != "r1" || types[2][0] != "quiet" || tables["types"].Columns[1] != "Exporter" {
		t.Errorf("the types are %v under %v", types, tables["types"].Columns)
	}
	if note := tables["types"].Rows[0][6].Note; !strings.HasSuffix(note, "ago") && !strings.HasPrefix(note, "in ") {
		t.Errorf("the last scrape's note is %q", note)
	}
	if more := tables["types"].More; !strings.Contains(more, "r1: 7 rows are left out for room.") {
		t.Errorf("what is left out is %q", more)
	}
	if !strings.Contains(page, "Filter: exporter, metric type") {
		t.Error("the filter's label does not name the exporter")
	}
	if got := rows("targets"); len(got) != 0 {
		t.Errorf("a row of other columns is taken: %v", got)
	}
}

// The target of a probe that moved to another exporter is a row of the one
// that scraped it last, and past the most rows those that fail are kept.
func TestTheLatestAndTheFailingRowsAreShown(t *testing.T) {
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, readsConfig, readsTargets, "")), "r1", "r2")
	row := func(name, at, failure string) []allocapi.TableCell {
		n := 1.0
		return []allocapi.TableCell{{Text: name}, {Text: "gcp"}, {Text: "projects/hub-one"}, {Text: "1", Num: &n}, {Text: "1s"}, {Text: at, At: true}, {Text: failure, Bad: failure != ""}}
	}
	part := allocapi.TablePart("gcpmonitoring", "types")
	postParts(t, a, "r1", map[string]any{part: allocapi.TableRows{Rows: [][]allocapi.TableCell{row("moved", "2026-12-28T10:00:00Z", "403")}}})
	postParts(t, a, "r2", map[string]any{part: allocapi.TableRows{Rows: [][]allocapi.TableCell{row("moved", "2026-12-28T11:00:00Z", "")}}})
	types := func() fetch.StatusTable {
		v := statusViewOf[ViewStatus](t, a.Handler(""), "view=gcpmonitoring", "")
		return v.Section.Tables[slices.IndexFunc(v.Section.Tables, func(t fetch.StatusTable) bool { return t.Name == "types" })]
	}
	if got := types().Rows; len(got) != 1 || got[0][1].Text != "r2" {
		t.Errorf("the rows of the target that moved are %v", got)
	}
	var many [][]allocapi.TableCell
	for i := range maxViewRows {
		many = append(many, row(fmt.Sprintf("t%04d", i), "2026-12-28T10:00:00Z", ""))
	}
	postParts(t, a, "r1", map[string]any{part: allocapi.TableRows{Rows: append(many, row("last", "2026-12-28T10:00:00Z", "403"))}})
	if got := types(); len(got.Rows) != maxViewRows || got.Rows[0][0].Text != "last" || !strings.HasPrefix(got.More, "2000 of 2002 rows are shown") {
		t.Errorf("%d rows, first %v: %s", len(got.Rows), got.Rows[0], got.More)
	}
}
