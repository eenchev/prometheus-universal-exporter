package pagekit

import (
	"time"
)

// A page that refreshes itself does so as a Grafana dashboard does: with a
// Refresh button, and an auto-refresh of Off or one of Grafana's intervals,
// kept in the page's URL (?refresh=30s) so that a bookmark or a shared link
// keeps it. These are its bounds, its choices and its controls
// (RefreshStyle); each page's script fetches its own content again and swaps
// it in.

// Bounds of an auto-refresh. Below 30s a page left open in a few tabs, and
// above all a Target Allocator's pages, where every refresh walks the
// members, peers and targets, asks again before the last answer was built
// and read, for nothing that a person reads. Above a day, a browser's timer, which
// holds about 24.8 days, is no longer far off, and nobody waits that long
// for a page anyway.
const (
	MinRefresh = 30 * time.Second
	MaxRefresh = 24 * time.Hour
)

// RefreshChoices are the intervals a page offers: Grafana's from MinRefresh.
var RefreshChoices = []time.Duration{
	30 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute,
	time.Hour,
}

// RefreshOf reads an auto-refresh as web.ui.status_refresh and
// ?refresh= take it, off or a duration in whole seconds from MinRefresh to
// MaxRefresh, off being 0, and says whether it is one.
func RefreshOf(value string) (time.Duration, bool) {
	if value == "off" {
		return 0, true
	}
	d, err := time.ParseDuration(value)
	if err != nil || d%time.Second != 0 || d < MinRefresh || d > MaxRefresh {
		return 0, false
	}
	return d, true
}

// RefreshText is d as a page and its URL write it, as Grafana does: 30s,
// 1m, 1h30m, which is as Duration writes it; off for 0.
func RefreshText(d time.Duration) string {
	if d <= 0 {
		return "off"
	}
	return Duration(d)
}

// RefreshControl is a page's refresh controls: the interval in force, from
// ?refresh= or else the page's default, and the choices, the one in force
// among them even when it is none of Grafana's.
type RefreshControl struct {
	// Interval is the interval in force as the URL writes it, Seconds the
	// same in seconds, 0 when off.
	Interval string
	Seconds  int64
	Choices  []RefreshChoice
}

// RefreshChoice is one choice of a RefreshControl.
type RefreshChoice struct {
	Value    string
	Seconds  int64
	Selected bool
}

// NewRefreshControl returns the controls of a page whose default interval is
// def, as requested by query, the value of ?refresh=. A value that is not a
// valid auto-refresh is ignored and the default applies, so a mistyped link
// still shows the page; one shorter than MinRefresh, such as an old link's
// ?refresh=5s, refreshes at MinRefresh.
func NewRefreshControl(def time.Duration, query string) RefreshControl {
	interval := def
	if d, ok := RefreshOf(query); ok {
		interval = d
	} else if d, err := time.ParseDuration(query); err == nil && d > 0 && d < MinRefresh {
		interval = MinRefresh
	}
	control := RefreshControl{Interval: RefreshText(interval), Seconds: int64(interval / time.Second)}
	control.Choices = append(control.Choices, RefreshChoice{Value: "off", Selected: interval == 0})
	listed := interval == 0
	for _, d := range RefreshChoices {
		if !listed && interval < d {
			control.Choices = append(control.Choices, RefreshChoice{Value: control.Interval, Seconds: control.Seconds, Selected: true})
			listed = true
		}
		control.Choices = append(control.Choices, RefreshChoice{Value: RefreshText(d), Seconds: int64(d / time.Second), Selected: d == interval})
		if d == interval {
			listed = true
		}
	}
	if !listed {
		control.Choices = append(control.Choices, RefreshChoice{Value: control.Interval, Seconds: control.Seconds, Selected: true})
	}
	return control
}

// RefreshStyle is the style of a page's refresh controls: a form.refresh with
// a Refresh a.button, an Auto-refresh label around its select, a button for
// a browser without JavaScript, and a line saying how old the content is.
var RefreshStyle = pageFile("refresh.css")
