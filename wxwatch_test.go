package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func station(t *testing.T, js string) *wxStation {
	t.Helper()
	var st wxStation
	if err := json.Unmarshal([]byte(js), &st); err != nil {
		t.Fatal(err)
	}
	return &st
}

func TestStationConditions(t *testing.T) {
	const stale = 15 * time.Minute
	cases := []struct {
		name string
		js   string
		want []string
	}{
		{"healthy", `{"lastRecord":"2026-12-15T01:35:00-07:00","lastRecordAgeSec":83,
			"weewx":{"source":"db","sdrPresent":true,"fetchedAt":"2026-12-15T01:35:23-07:00"}}`, nil},
		{"stale data", `{"lastRecord":"2026-12-15T01:35:00-07:00","lastRecordAgeSec":1400}`, []string{"wx-stale"}},
		{"no data", `{"lastRecordAgeSec":0}`, []string{"wx-stale"}},
		{"dongle gone", `{"lastRecord":"2026-12-15T01:35:00-07:00","lastRecordAgeSec":60,
			"weewx":{"source":"db","sdrPresent":false}}`, []string{"wx-dongle"}},
		// stale host info doesn't vouch for the dongle either way
		{"host stale", `{"lastRecord":"2026-12-15T01:35:00-07:00","lastRecordAgeSec":2000,
			"weewx":{"source":"db","sdrPresent":false,"stale":true}}`, []string{"wx-host", "wx-stale"}},
		// web-page fallback has no dongle field
		{"report source", `{"lastRecord":"2026-12-15T01:35:00-07:00","lastRecordAgeSec":60,
			"weewx":{"source":"report"}}`, nil},
	}
	for _, c := range cases {
		got := stationConditions(station(t, c.js), stale)
		if len(got) != len(c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
			continue
		}
		for _, k := range c.want {
			if _, ok := got[k]; !ok {
				t.Errorf("%s: missing %s in %v", c.name, k, got)
			}
		}
	}
}

func TestApplyConfirmAndResolve(t *testing.T) {
	w := newWeatherWatch(WeatherWatchConfig{IntervalSeconds: 60}, nil)
	t0 := time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)
	bad := map[string]wxCondition{"wx-dongle": {alertCritical, "SDR dongle missing", "x"}}

	w.apply(bad, t0)
	if a, _, _ := w.snapshot(); len(a) != 0 {
		t.Fatalf("alerted after one check: %v", a)
	}
	// one good check in between resets the count
	w.apply(nil, t0.Add(time.Minute))
	w.apply(bad, t0.Add(2*time.Minute))
	if a, _, _ := w.snapshot(); len(a) != 0 {
		t.Fatalf("blip was not reset: %v", a)
	}
	w.apply(bad, t0.Add(3*time.Minute))
	active, _, _ := w.snapshot()
	if len(active) != 1 || !active[0].Since.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("want one alert since 02:02, got %+v", active)
	}

	w.apply(nil, t0.Add(10*time.Minute))
	active, recent, _ := w.snapshot()
	if len(active) != 0 || len(recent) != 1 || !recent[0].ResolvedAt.Equal(t0.Add(10*time.Minute)) {
		t.Fatalf("not resolved: active %v recent %v", active, recent)
	}

	// resolved entries age out after a day
	w.apply(nil, t0.Add(25*time.Hour))
	if _, recent, _ := w.snapshot(); len(recent) != 0 {
		t.Fatalf("old resolved alert kept: %v", recent)
	}
}

func TestCheckEndToEnd(t *testing.T) {
	body := `{"lastRecord":"2026-12-15T01:35:00-07:00","lastRecordAgeSec":3600,"weewx":{"source":"db","sdrPresent":true}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body))
	}))
	defer srv.Close()

	w := newWeatherWatch(WeatherWatchConfig{StationURL: srv.URL, StationIP: "192.0.2.1", StaleMinutes: 15, IntervalSeconds: 60},
		func(string) error { return errors.New("request timeout") })
	conds := w.check()
	if _, ok := conds["wx-stale"]; !ok {
		t.Errorf("missing wx-stale: %v", conds)
	}
	if c, ok := conds["wx-snmp"]; !ok || !strings.Contains(c.detail, "192.0.2.1") {
		t.Errorf("missing wx-snmp: %v", conds)
	}

	srv.Close()
	conds = w.check()
	if _, ok := conds["wx-dashboard"]; !ok {
		t.Errorf("unreachable dashboard not flagged: %v", conds)
	}
	if _, ok := conds["wx-stale"]; ok {
		t.Errorf("stale reported without data: %v", conds)
	}
}

func TestAlertsAPI(t *testing.T) {
	weatherWatch = nil
	rec := httptest.NewRecorder()
	handleAPIAlerts(rec, httptest.NewRequest("GET", "/api/alerts", nil))
	if !strings.Contains(rec.Body.String(), `"active":[]`) || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("disabled response: %s", rec.Body.String())
	}

	weatherWatch = newWeatherWatch(WeatherWatchConfig{IntervalSeconds: 60}, nil)
	defer func() { weatherWatch = nil }()
	now := time.Now()
	c := map[string]wxCondition{"wx-stale": {alertCritical, "Weather data stopped", "d"}, "wx-snmp": {alertWarning, "WX Pi not answering SNMP", "d"}}
	weatherWatch.apply(c, now.Add(-time.Minute))
	weatherWatch.apply(c, now)
	rec = httptest.NewRecorder()
	handleAPIAlerts(rec, httptest.NewRequest("GET", "/api/alerts", nil))
	var out struct {
		Active []Alert `json:"active"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Active) != 2 || out.Active[0].Key != "wx-stale" {
		t.Fatalf("want critical first: %+v", out.Active)
	}
}

func TestFormatAge(t *testing.T) {
	for d, want := range map[time.Duration]string{
		23 * time.Minute:              "23 min",
		125 * time.Minute:             "2h 05m",
		72 * time.Hour:                "3 days",
		30 * time.Second:              "1 min",
		29 * time.Second:              "0 min",
		47*time.Hour + 59*time.Minute: "47h 59m",
	} {
		if got := formatAge(d); got != want {
			t.Errorf("formatAge(%v) = %q, want %q", d, got, want)
		}
	}
}
