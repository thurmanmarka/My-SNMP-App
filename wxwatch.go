package main

// Weather station watch: raises banner alerts on the web page when the WX
// station stops producing data, loses its SDR dongle, or stops answering
// SNMP. Data comes from MyWeatherDash's /api/station (same Pi) plus a direct
// SNMP get to the WX Pi. Alerts live in memory; transitions are also logged.

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/gosnmp/gosnmp"
)

const (
	alertCritical = "critical"
	alertWarning  = "warning"

	// A condition must hold this many checks in a row before it alerts, so
	// one slow request or a WeeWX restart doesn't raise a banner
	wxConfirmChecks = 2
	// Resolved alerts kept for the "recently resolved" list
	wxRecentKeep = 10
	wxRecentFor  = 24 * time.Hour
)

// Alert is one banner entry
type Alert struct {
	Key        string    `json:"key"`
	Severity   string    `json:"severity"`
	Title      string    `json:"title"`
	Detail     string    `json:"detail"`
	Since      time.Time `json:"since"`
	ResolvedAt time.Time `json:"resolved_at,omitzero"`
}

// wxStation is the part of MyWeatherDash's /api/station this watch reads
type wxStation struct {
	LastRecord    string `json:"lastRecord"`
	LastRecordAge int64  `json:"lastRecordAgeSec"`
	WeeWX         *struct {
		Source     string `json:"source"`
		FetchedAt  string `json:"fetchedAt"`
		SDRPresent *bool  `json:"sdrPresent"`
		Stale      bool   `json:"stale"`
	} `json:"weewx"`
}

// wxCondition is one failing check from a single run
type wxCondition struct {
	severity, title, detail string
}

type wxWatch struct {
	cfg    WeatherWatchConfig
	snmp   SNMPCheck
	client *http.Client

	mu        sync.RWMutex
	active    map[string]*Alert
	pending   map[string]int // consecutive failing checks not yet alerted
	recent    []Alert
	checkedAt time.Time
}

// SNMPCheck reaches the WX Pi; swapped out in tests
type SNMPCheck func(ip string) error

var weatherWatch *wxWatch

func newWeatherWatch(cfg WeatherWatchConfig, snmp SNMPCheck) *wxWatch {
	return &wxWatch{
		cfg:     cfg,
		snmp:    snmp,
		client:  &http.Client{Timeout: 10 * time.Second},
		active:  map[string]*Alert{},
		pending: map[string]int{},
	}
}

func (w *wxWatch) Start() {
	log.Printf("Weather watch: checking %s every %ds", w.cfg.StationURL, w.cfg.IntervalSeconds)
	ticker := time.NewTicker(time.Duration(w.cfg.IntervalSeconds) * time.Second)
	defer ticker.Stop()
	for {
		w.apply(w.check(), time.Now())
		<-ticker.C
	}
}

// check runs every probe and returns the conditions failing right now
func (w *wxWatch) check() map[string]wxCondition {
	conds := map[string]wxCondition{}

	st, err := w.fetchStation()
	if err != nil {
		conds["wx-dashboard"] = wxCondition{alertWarning, "Weather dashboard not answering",
			fmt.Sprintf("Can't read station status, so data and dongle checks are paused: %v", err)}
	} else {
		for k, c := range stationConditions(st, time.Duration(w.cfg.StaleMinutes)*time.Minute) {
			conds[k] = c
		}
	}

	if w.cfg.StationIP != "" && w.snmp != nil {
		if err := w.snmp(w.cfg.StationIP); err != nil {
			conds["wx-snmp"] = wxCondition{alertWarning, "WX Pi not answering SNMP",
				fmt.Sprintf("%s: %v", w.cfg.StationIP, err)}
		}
	}
	return conds
}

// stationConditions turns a /api/station response into failing conditions
func stationConditions(st *wxStation, staleAfter time.Duration) map[string]wxCondition {
	conds := map[string]wxCondition{}

	if st.LastRecord == "" {
		conds["wx-stale"] = wxCondition{alertCritical, "No weather data",
			"The archive has no records"}
	} else if age := time.Duration(st.LastRecordAge) * time.Second; age > staleAfter {
		conds["wx-stale"] = wxCondition{alertCritical, "Weather data stopped",
			fmt.Sprintf("No new record for %s (last at %s)", formatAge(age), clockOf(st.LastRecord))}
	}

	if wx := st.WeeWX; wx != nil && wx.Source == "db" {
		if wx.Stale {
			conds["wx-host"] = wxCondition{alertWarning, "WeeWX stopped reporting host status",
				fmt.Sprintf("stationinfo last updated %s; WeeWX may be down or hung", clockOf(wx.FetchedAt))}
		} else if wx.SDRPresent != nil && !*wx.SDRPresent {
			conds["wx-dongle"] = wxCondition{alertCritical, "SDR dongle missing",
				"The WX Pi no longer sees the RTL-SDR on USB; no sensor data can arrive"}
		}
	}
	return conds
}

// apply moves alerts between pending, active and resolved
func (w *wxWatch) apply(conds map[string]wxCondition, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.checkedAt = now

	for key, c := range conds {
		if a, ok := w.active[key]; ok {
			a.Severity, a.Title, a.Detail = c.severity, c.title, c.detail
			continue
		}
		w.pending[key]++
		if w.pending[key] < wxConfirmChecks {
			continue
		}
		delete(w.pending, key)
		since := now.Add(-time.Duration(wxConfirmChecks-1) * time.Duration(w.cfg.IntervalSeconds) * time.Second)
		w.active[key] = &Alert{Key: key, Severity: c.severity, Title: c.title, Detail: c.detail, Since: since}
		log.Printf("Weather watch ALERT [%s] %s: %s", c.severity, c.title, c.detail)
	}

	for key := range w.pending {
		if _, ok := conds[key]; !ok {
			delete(w.pending, key)
		}
	}
	for key, a := range w.active {
		if _, ok := conds[key]; ok {
			continue
		}
		delete(w.active, key)
		r := *a
		r.ResolvedAt = now
		w.recent = append([]Alert{r}, w.recent...)
		log.Printf("Weather watch RESOLVED %s (after %s)", a.Title, formatAge(now.Sub(a.Since)))
	}

	keep := w.recent[:0]
	for _, r := range w.recent {
		if now.Sub(r.ResolvedAt) < wxRecentFor && len(keep) < wxRecentKeep {
			keep = append(keep, r)
		}
	}
	w.recent = keep
}

func (w *wxWatch) fetchStation() (*wxStation, error) {
	resp, err := w.client.Get(w.cfg.StationURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var st wxStation
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return nil, fmt.Errorf("bad response: %v", err)
	}
	return &st, nil
}

// snmpReachable does one sysUpTime get using the community the scanner found
func snmpReachable(config *Config) SNMPCheck {
	return func(ip string) error {
		community := ""
		if d, ok := findDevice(ip); ok {
			community = d.Community
		}
		if community == "" && len(config.SNMP.Communities) > 0 {
			community = config.SNMP.Communities[0]
		}
		client := &gosnmp.GoSNMP{
			Target:    ip,
			Port:      uint16(config.SNMP.Port),
			Community: community,
			Version:   gosnmp.Version2c,
			Timeout:   config.GetSNMPTimeout(),
			Retries:   config.SNMP.Retries,
		}
		if err := client.Connect(); err != nil {
			return err
		}
		defer client.Conn.Close()
		_, err := getSNMPValue(client, ".1.3.6.1.2.1.1.3.0")
		return err
	}
}

func (w *wxWatch) snapshot() (active, recent []Alert, checkedAt time.Time) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	for _, a := range w.active {
		active = append(active, *a)
	}
	sort.Slice(active, func(i, j int) bool {
		if active[i].Severity != active[j].Severity {
			return active[i].Severity == alertCritical
		}
		return active[i].Since.Before(active[j].Since)
	})
	return active, append([]Alert(nil), w.recent...), w.checkedAt
}

// handleAPIAlerts serves the banner's data
func handleAPIAlerts(w http.ResponseWriter, r *http.Request) {
	out := map[string]interface{}{"enabled": weatherWatch != nil, "active": []Alert{}, "recent": []Alert{}}
	if weatherWatch != nil {
		active, recent, checkedAt := weatherWatch.snapshot()
		if active != nil {
			out["active"] = active
		}
		if recent != nil {
			out["recent"] = recent
		}
		if !checkedAt.IsZero() {
			out["checked_at"] = checkedAt
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(out)
}

func formatAge(d time.Duration) string {
	d = d.Round(time.Minute)
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	if h < 48 {
		return fmt.Sprintf("%dh %02dm", h, m)
	}
	return fmt.Sprintf("%d days", h/24)
}

// clockOf shows the station-local HH:MM of an RFC3339 time
func clockOf(ts string) string {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return ts
	}
	if time.Since(t) > 20*time.Hour {
		return t.Format("Jan 2 15:04")
	}
	return t.Format("15:04")
}
