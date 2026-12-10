// Package server exposes the latest poll as JSON (/status) and Prometheus text (/metrics).
package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ob002/hip3-oracle-watchdog/internal/watch"
)

type MarketView struct {
	watch.Market
	OracleMarkBps    float64 `json:"oracleMarkBps"`
	OracleAgeSeconds float64 `json:"oracleAgeSeconds"`
}

type Snapshot struct {
	Dex            string          `json:"dex"`
	PolledAt       time.Time       `json:"polledAt"`
	Deployer       string          `json:"deployer,omitempty"`
	OracleUpdater  string          `json:"oracleUpdater,omitempty"`
	SharedUpdater  []string        `json:"oracleUpdaterSharedWith,omitempty"`
	Markets        []MarketView    `json:"markets"`
	RecentFindings []watch.Finding `json:"recentFindings"`
	PollErrors     uint64          `json:"pollErrors"`
}

type State struct {
	mu            sync.RWMutex
	snap          Snapshot
	findingsTotal map[string]uint64 // rule|severity -> count
}

func NewState() *State { return &State{findingsTotal: map[string]uint64{}} }

func (s *State) Update(fn func(*Snapshot)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.snap)
}

func (s *State) Record(fs []watch.Finding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range fs {
		s.findingsTotal[f.Rule+"|"+f.Severity]++
	}
	s.snap.RecentFindings = append(s.snap.RecentFindings, fs...)
	if n := len(s.snap.RecentFindings); n > 200 {
		s.snap.RecentFindings = s.snap.RecentFindings[n-200:]
	}
}

func (s *State) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.RLock()
		defer s.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(s.snap)
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.RLock()
		defer s.mu.RUnlock()
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprint(w, s.metrics())
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.RLock()
		polled := s.snap.PolledAt
		s.mu.RUnlock()
		if polled.IsZero() || time.Since(polled) > 5*time.Minute {
			http.Error(w, "no recent poll", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	return mux
}

func (s *State) metrics() string {
	var b strings.Builder
	gauge := func(name, help string, val func(MarketView) float64) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", name, help, name)
		for _, m := range s.snap.Markets {
			if m.Delisted {
				continue
			}
			fmt.Fprintf(&b, "%s{dex=%q,market=%q} %g\n", name, m.Dex, m.Name, val(m))
		}
	}
	gauge("hip3_oracle_px", "Oracle price.", func(m MarketView) float64 { return m.Oracle })
	gauge("hip3_mark_px", "Mark price.", func(m MarketView) float64 { return m.Mark })
	gauge("hip3_oracle_mark_bps", "Absolute mark vs oracle gap in basis points.", func(m MarketView) float64 { return m.OracleMarkBps })
	gauge("hip3_oracle_age_seconds", "Seconds since the oracle price last changed.", func(m MarketView) float64 { return m.OracleAgeSeconds })
	gauge("hip3_funding_hourly", "Current hourly funding rate.", func(m MarketView) float64 { return m.Funding })
	gauge("hip3_open_interest", "Open interest in contracts.", func(m MarketView) float64 { return m.OI })

	fmt.Fprintf(&b, "# HELP hip3_findings_total Findings raised since start.\n# TYPE hip3_findings_total counter\n")
	keys := make([]string, 0, len(s.findingsTotal))
	for k := range s.findingsTotal {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		rule, sev, _ := strings.Cut(k, "|")
		fmt.Fprintf(&b, "hip3_findings_total{dex=%q,rule=%q,severity=%q} %d\n", s.snap.Dex, rule, sev, s.findingsTotal[k])
	}
	fmt.Fprintf(&b, "# HELP hip3_poll_errors_total Failed polls since start.\n# TYPE hip3_poll_errors_total counter\nhip3_poll_errors_total{dex=%q} %d\n", s.snap.Dex, s.snap.PollErrors)
	return b.String()
}
