//go:build !select_request_types || request_type_http

package exporter

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The series of a large run are answered a page at a time
// (debugseries.go).

// roomsBody is the example's answer with n rooms.
func roomsBody(n int) string {
	rooms := make([]string, n)
	for i := range rooms {
		rooms[i] = fmt.Sprintf(`{"name": "room-%04d", "celsius": %d}`, i, i%30)
	}
	return `{"rooms": [` + strings.Join(rooms, ", ") + `]}`
}

// seriesPage asks for the page of the series held under id from from.
func seriesPage(server *Server, id string, from int, header bool) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/debug/series?id=%s&from=%d", id, from), nil)
	if header {
		request.Header.Set("X-Debug-Run", "series")
	}
	return serve(server, request)
}

// A run whose series are more than a page answers the first page, whole
// lines, and the bytes they come to and where the next page begins; the
// pages asked for in order are the rest of them to the byte, the last
// saying there is none after it. The report still ends with the series
// whole. A page is asked for with the page's header, from where a page
// begins, of series still held.
func TestALargeRunsSeriesComeAPageAtATime(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	run := pastedTo("rooms", roomsBody(40))
	whole := postRun(t, server, run, http.StatusOK)
	if whole.SeriesMore != nil || !whole.ReportSeries {
		t.Fatalf("a run within a page: %+v", whole.SeriesMore)
	}
	t.Cleanup(debugSeriesPage.Set(300))
	paged := postRun(t, server, run, http.StatusOK)
	more := paged.SeriesMore
	if more == nil || more.ID == "" || more.Bytes != len(whole.Series) || more.Next != len(paged.Series) || len(paged.Series) > 300 || !strings.HasSuffix(paged.Series, "\n") || !strings.HasPrefix(whole.Series, paged.Series) {
		t.Fatalf("the first page %q, with %+v, of\n%s", paged.Series, more, whole.Series)
	}
	if !paged.ReportSeries || !strings.HasSuffix(paged.Report, "Metrics a probe would have served\n") {
		t.Errorf("the report of a paged run:\n%s", paged.Report)
	}
	var got strings.Builder
	got.WriteString(paged.Series)
	from, pages := more.Next, 1
	for from != 0 {
		recorder := seriesPage(server, more.ID, from, true)
		var page debugSeriesAnswer
		if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil || recorder.Code != http.StatusOK || page.Error != "" {
			t.Fatalf("the page from %d: %d %s", from, recorder.Code, recorder.Body)
		}
		if !strings.HasSuffix(page.Series, "\n") || len(page.Series) > 300 {
			t.Errorf("the page from %d is %q", from, page.Series)
		}
		got.WriteString(page.Series)
		from, pages = page.Next, pages+1
	}
	if got.String() != whole.Series || pages < 3 {
		t.Errorf("%d pages gave\n%s\nwant\n%s", pages, got.String(), whole.Series)
	}
	for name, c := range map[string]struct {
		recorder *httptest.ResponseRecorder
		code     int
		says     string
	}{
		"no header":           {seriesPage(server, more.ID, more.Next, false), http.StatusForbidden, "X-Debug-Run"},
		"not where one began": {seriesPage(server, more.ID, more.Next+1, true), http.StatusBadRequest, "where a page of the run's series begins"},
		"from the start":      {seriesPage(server, more.ID, 0, true), http.StatusBadRequest, "where a page"},
		"another id":          {seriesPage(server, strings.Repeat("0", 32), more.Next, true), http.StatusGone, "no longer held"},
		"a POST":              {serve(server, httptest.NewRequest(http.MethodPost, "/debug/series?id="+more.ID, nil)), http.StatusMethodNotAllowed, "use GET"},
	} {
		if c.recorder.Code != c.code || !strings.Contains(c.recorder.Body.String(), c.says) {
			t.Errorf("%s: %d %s", name, c.recorder.Code, c.recorder.Body)
		}
	}
}

// Series with a line longer than a report shows are paged as any are, and
// are not sent again in the report, which says nothing of a cut: the page
// has the lines whole.
func TestARunsLongLinesAreNotInItsReport(t *testing.T) {
	t.Cleanup(debugSeriesPage.Set(300))
	long := strings.Repeat("n", debugLineLimit)
	body := strings.Replace(roomsBody(40), "room-0039", long, 1)
	c := roomsCollector("rooms")
	c.Limits.MaxLabelValueLength = 2 * debugLineLimit
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{c}})
	answer := postRun(t, server, pastedTo("rooms", body), http.StatusOK)
	if !answer.OK || answer.SeriesMore == nil || answer.SeriesMore.Bytes < debugLineLimit || !answer.ReportSeries {
		t.Fatalf("the run: %s, %+v", answer.Verdict, answer.SeriesMore)
	}
	if !strings.HasSuffix(answer.Report, "Metrics a probe would have served\n") || strings.Contains(answer.Report, "are cut below") {
		t.Errorf("the report ends %q", answer.Report[max(0, len(answer.Report)-300):])
	}
}

// A page is whole lines up to its bytes, or one longer line alone; the
// last page says there is none after it.
func TestASeriesPageIsWholeLines(t *testing.T) {
	t.Cleanup(debugSeriesPage.Set(10))
	for text, want := range map[string][]string{
		"a 1\nb 2\nlong_line_of_a_series 3\nc 4\n": {"a 1\nb 2\n", "long_line_of_a_series 3\n", "c 4\n"},
		"a 1\nlong_line_of_a_series 3\n":           {"a 1\n", "long_line_of_a_series 3\n"},
		"a 1\nb 2\n":                               {"a 1\nb 2\n"},
	} {
		var pages []string
		for from := 0; ; {
			page, next := debugSeriesPageOf(text, from)
			pages = append(pages, page)
			if next == 0 {
				break
			}
			from = next
		}
		if strings.Join(pages, "|") != strings.Join(want, "|") {
			t.Errorf("%q: pages %q, want %q", text, pages, want)
		}
	}
}

// What is held is bounded: the oldest series are let go once the newest
// would not fit, every one after its time, and a run's series larger than
// the bound are not held at all.
func TestTheRunsSeriesHeldAreBounded(t *testing.T) {
	t.Cleanup(debugSeriesHeld.Set(10))
	var store debugSeriesStore
	now := time.Now()
	held := func(id string, at time.Time) bool { _, ok := store.get(id, at); return ok }
	first := store.hold("01234", now)
	second := store.hold("56789", now)
	if first == "" || second == "" || first == second || !held(first, now) {
		t.Fatalf("two halves: %q %q", first, second)
	}
	third := store.hold("x", now)
	if held(first, now) || !held(second, now) || !held(third, now) {
		t.Errorf("the oldest was not let go for the newest")
	}
	if held(second, now.Add(debugSeriesTTL)) {
		t.Errorf("series were held past their time")
	}
	if id := store.hold("0123456789a", now); id != "" {
		t.Errorf("series larger than the bound were held as %q", id)
	}
	later := now.Add(debugSeriesTTL + time.Second)
	store.hold("y", later)
	if store.bytes != 1 || len(store.order) != 1 {
		t.Errorf("the expired series were kept: %d bytes, %d held", store.bytes, len(store.order))
	}
}
