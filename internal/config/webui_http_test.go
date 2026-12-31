//go:build !select_request_types || request_type_http

package config

import (
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

func loadUI(t *testing.T, ui string) (model.UIConfig, error) {
	t.Helper()
	cfg, err := Load(testutil.WriteFile(t, "config.yaml", "web:\n  ui: "+ui+"\n"+testutil.MinimalConfig))
	if err != nil {
		return model.UIConfig{}, err
	}
	return cfg.Web.UI, nil
}

// The pages are on and debugging off unless web.ui says otherwise, and pages switched off take debugging
// with them.
func TestWebUIIsReadFromTheConfiguration(t *testing.T) {
	now := time.Date(2027, 1, 2, 18, 0, 0, 0, time.UTC)
	for ui, want := range map[string]struct {
		on    bool
		debug string
		gone  time.Duration
	}{
		"{}":                           {true, "off", time.Hour},
		"{enabled: true, debug: edit}": {true, "edit", time.Hour},
		"{enabled: false, debug: full, show_gone: 0}":                                {false, "off", 0},
		"{debug: off, status_refresh: off}":                                          {true, "off", time.Hour},
		"{show_gone: 24h}":                                                           {true, "off", 24 * time.Hour},
		"{debug: full, debug_until: 2027-01-02T18:00:01Z}":                           {true, "full", time.Hour},
		"{debug: full, debug_until: '2027-01-02T20:00:00+02:00'}":                    {true, "off", time.Hour},
		"{debug: '', debug_until: '', status_refresh: ''}":                           {true, "off", time.Hour},
		"{debug: dangerous, status_refresh: 30s, debug_until: 2027-01-02T18:30:00Z}": {true, "dangerous", time.Hour},
	} {
		got, err := loadUI(t, ui)
		if err != nil {
			t.Errorf("%s: %v", ui, err)
			continue
		}
		if got.On() != want.on || got.DebugAt(now) != want.debug || got.GoneFor() != want.gone {
			t.Errorf("%s: on %v, debug %s, gone %s", ui, got.On(), got.DebugAt(now), got.GoneFor())
		}
	}
}

func TestAWrongWebUIIsRefused(t *testing.T) {
	for ui, want := range map[string]string{
		"{debug: on}":                         `web.ui.debug is "on"; want one of off, edit, full, dangerous, in lower case`,
		"{debug: true}":                       "debug is written true, which YAML reads as a boolean",
		"{debug: FULL}":                       `web.ui.debug is "FULL"`,
		"{debug_until: 2027-01-02}":           `web.ui.debug_until is "2027-01-02"; want a date, a time and a time zone`,
		"{debug_until: tomorrow}":             `web.ui.debug_until is "tomorrow"`,
		"{debug_until: 2027-02-30T00:00:00Z}": `web.ui.debug_until is "2027-02-30T00:00:00Z"`,
		"{status_refresh: 0s}":                `web.ui.status_refresh is "0s"; want off or a duration in whole seconds from 30s to 24h`,
		"{status_refresh: 5s}":                `web.ui.status_refresh is "5s"`,
		"{status_refresh: 30.5s}":             `web.ui.status_refresh is "30.5s"`,
		"{status_refresh: 48h}":               `web.ui.status_refresh is "48h"`,
		"{status_refresh: true}":              "status_refresh is written true, which YAML reads as a boolean",
		"{show_gone: 25h}":                    "web.ui.show_gone is 25h0m0s; want 0 to 24h",
		"{show_gone: -1s}":                    "web.ui.show_gone is -1s; want 0 to 24h",
		"{show_gone: always}":                 `"always" is not a duration`,
		"{enabled: full}":                     "expected true or false",
		"{page: on}":                          `unknown key "page" in web.ui`,
	} {
		if _, err := loadUI(t, ui); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v\nwant %s", ui, err, want)
		}
	}
}
