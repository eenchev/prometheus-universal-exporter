package exporter

import (
	"testing"
	"time"
)

// An interval is written as Grafana writes it, without the zero units Go's
// would have.
func TestStatusRefreshText(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "off", 5 * time.Second: "5s", time.Minute: "1m", 90 * time.Second: "1m30s",
		time.Hour: "1h", time.Hour + time.Second: "1h1s", 24 * time.Hour: "24h",
	} {
		if got := statusRefreshText(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}
