//go:build !select_request_types || request_type_http

package exporter

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// examples/config.usgs.csv-test.yaml reads the USGS earthquake feed of the
// last hour. testdata/csv/usgs-all-hour.csv is a feed in the columns the
// USGS documents, twelve events: the places hold commas inside quotes, some
// of nst, gap, dmin, horizontalError, magError and magNst are empty, as the
// example's comments say they often are, and one event has no magnitude.

const (
	usgsConfig = "../../examples/config.usgs.csv-test.yaml"
	usgsPath   = "/earthquakes/feed/v1.0/summary/all_hour.csv"
)

func newUSGS(t *testing.T) (*standIn, *Server) {
	t.Helper()
	service, cfg := newStandIn(t, usgsConfig, map[string]standInAnswer{
		usgsPath: {"text/csv", readTestdata(t, "csv/usgs-all-hour.csv")},
	})
	if len(cfg.Collectors) != 1 || cfg.Collectors[0].Name != "earthquakes" {
		t.Fatalf("%s no longer holds the one collector earthquakes", usgsConfig)
	}
	return service, NewServer(config.NewManager(cfg, usgsConfig, slog.Default()), "python3", slog.Default())
}

// A magnitude and a depth per event of the feed, each with the event's id
// and network, the magnitude with its type and review status too. The event
// without a magnitude has its depth and no magnitude, and is reported once,
// as the example's comments promise of an incomplete row: one warning for
// the rule, with the number of rows it could not read, and the probe is
// answered. The columns the rules do not read may be empty without a word.
// The feed is asked for once, at the example's path. The magnitudes are
// answered together and the depths after them, each in the order of the
// feed's events, as the text format wants a metric's series.
func TestTheUSGSExampleReadsTheFeedAndReportsAnIncompleteRow(t *testing.T) {
	logs := testutil.CaptureLogs(t)
	service, server := newUSGS(t)

	linesInOrder(t, "series", probeStandIn(t, server, service, "earthquakes", ""), []string{
		`earthquake_magnitude{id="pr71532588",magnitude_type="md",network="pr",review_status="reviewed"} 2.09`,
		`earthquake_magnitude{id="nc75242391",magnitude_type="md",network="nc",review_status="automatic"} 0.82`,
		`earthquake_magnitude{id="ak0269cx1f2k",magnitude_type="ml",network="ak",review_status="automatic"} 1.6`,
		`earthquake_magnitude{id="ci41097632",magnitude_type="ml",network="ci",review_status="automatic"} 0.54`,
		`earthquake_magnitude{id="hv74481052",magnitude_type="md",network="hv",review_status="automatic"} 1.87`,
		`earthquake_magnitude{id="us7000rb4q",magnitude_type="mb",network="us",review_status="reviewed"} 4.6`,
		`earthquake_magnitude{id="nc75242386",magnitude_type="md",network="nc",review_status="automatic"} 1.33`,
		`earthquake_magnitude{id="tx2026tkqgzb",magnitude_type="ml",network="tx",review_status="automatic"} 2.3`,
		`earthquake_magnitude{id="uw62204187",magnitude_type="ml",network="uw",review_status="reviewed"} 0.31`,
		`earthquake_magnitude{id="ak0269cwqv8m",magnitude_type="ml",network="ak",review_status="automatic"} 3.1`,
		`earthquake_magnitude{id="ci41097608",magnitude_type="ml",network="ci",review_status="automatic"} 1.02`,
		`earthquake_depth_meters{id="pr71532588",network="pr"} 7560`,
		`earthquake_depth_meters{id="nc75242391",network="nc"} 1710`,
		`earthquake_depth_meters{id="ak0269cx1f2k",network="ak"} 45200`,
		`earthquake_depth_meters{id="ci41097632",network="ci"} 3040`,
		`earthquake_depth_meters{id="hv74481052",network="hv"} 120`,
		`earthquake_depth_meters{id="us7000rb4q",network="us"} 112853`,
		`earthquake_depth_meters{id="nc75242386",network="nc"} 6350`,
		`earthquake_depth_meters{id="tx2026tkqgzb",network="tx"} 5981.4`,
		`earthquake_depth_meters{id="uu80091472",network="uu"} -1380`,
		`earthquake_depth_meters{id="uw62204187",network="uw"} 470`,
		`earthquake_depth_meters{id="ak0269cwqv8m",network="ak"} 118600`,
		`earthquake_depth_meters{id="ci41097608",network="ci"} 8109.999999999999`,
	})
	if asked := service.requests(); !slices.Equal(asked, []string{usgsPath}) {
		t.Errorf("the stand-in was asked %v, want %s once", asked, usgsPath)
	}
	loggedOnly(t, logs, `WARN earthquakes earthquake_magnitude: 1 failed: CSV column "mag" is empty in row 9`)
}

// A second probe within the minute of cache.ttl is answered from memory,
// with the same series, and the incomplete row is not reported again.
func TestTheUSGSExampleAnswersARepeatedProbeFromMemory(t *testing.T) {
	logs := testutil.CaptureLogs(t)
	service, server := newUSGS(t)

	first := probeStandIn(t, server, service, "earthquakes", "")
	logs.Reset()
	sameSeries(t, probeStandIn(t, server, service, "earthquakes", ""), first)
	if asked := len(service.requests()); asked != 1 {
		t.Errorf("the stand-in was asked %d times by two probes within cache.ttl, want once", asked)
	}
	loggedOnly(t, logs)
}
