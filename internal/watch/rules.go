package watch

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/ob002/hip3-oracle-watchdog/internal/hl"
)

// Rule names, stable so alerts can be routed and muted by name.
const (
	RuleOracleMark   = "oracle_mark_deviation"
	RuleOracleJump   = "oracle_jump"
	RuleOracleStale  = "oracle_stale"
	RuleFunding      = "funding_extreme"
	RuleImpactSpread = "impact_spread_wide"
	RuleCrossVenue   = "cross_venue_deviation"
	RuleListing      = "market_listing_change"
	RuleDexConfig    = "dex_config_change"
)

type Config struct {
	MaxOracleMarkBps   float64       // |mark-oracle|/oracle
	MaxJumpBps         float64       // oracle move between two polls
	StaleAfter         time.Duration // oracle unchanged this long while the market is live
	MaxFundingHourly   float64       // |funding| per hour (HL funding is hourly)
	MaxImpactSpreadBps float64       // (impactAsk-impactBid)/oracle
	MaxCrossVenueBps   float64       // oracle vs median oracle of the same ticker on other dexes
	MinOI              float64       // ignore markets with less open interest (in contracts)
}

func DefaultConfig() Config {
	return Config{
		MaxOracleMarkBps:   100, // 1%
		MaxJumpBps:         300, // 3% in one poll
		StaleAfter:         10 * time.Minute,
		MaxFundingHourly:   0.0005, // ~438% APR
		MaxImpactSpreadBps: 200,
		MaxCrossVenueBps:   150,
		MinOI:              0,
	}
}

type Finding struct {
	Time      time.Time `json:"time"`
	Dex       string    `json:"dex"`
	Market    string    `json:"market"`
	Rule      string    `json:"rule"`
	Severity  string    `json:"severity"` // warn | crit | info
	Value     float64   `json:"value"`
	Threshold float64   `json:"threshold"`
	Detail    string    `json:"detail"`
}

func (f Finding) Key() string { return f.Dex + "|" + f.Market + "|" + f.Rule }

type obs struct {
	oracle    float64
	changedAt time.Time
	delisted  bool
}

// Engine keeps per-market memory between polls. Not safe for concurrent use.
type Engine struct {
	cfg    Config
	last   map[string]obs
	dex    map[string]hl.PerpDex
	primed map[string]bool // dex has been polled at least once
}

func NewEngine(cfg Config) *Engine {
	return &Engine{cfg: cfg, last: map[string]obs{}, dex: map[string]hl.PerpDex{}, primed: map[string]bool{}}
}

// OracleAge returns how long a market's oracle price has gone unchanged.
func (e *Engine) OracleAge(name string, now time.Time) (time.Duration, bool) {
	o, ok := e.last[name]
	if !ok {
		return 0, false
	}
	return now.Sub(o.changedAt), true
}

func Bps(a, ref float64) float64 {
	if ref == 0 {
		return 0
	}
	return math.Abs(a-ref) / math.Abs(ref) * 1e4
}

func severity(v, thr float64) string {
	if v >= 2*thr {
		return "crit"
	}
	return "warn"
}

// comparable drops reference prices more than 2x away from px. Same ticker on two dexes
// is sometimes a different instrument (e.g. para:ANTH is quoted in different units than
// io:ANTH); a real 2x oracle failure is still caught by the jump and mark-gap rules.
func comparable(px float64, refs []float64) []float64 {
	var out []float64
	for _, r := range refs {
		if r > 0 && px/r < 2 && r/px < 2 {
			out = append(out, r)
		}
	}
	return out
}

func median(xs []float64) float64 {
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// Evaluate runs every market rule on one poll of a dex.
// refs maps ticker -> oracle prices of that ticker on other dexes; pass nil to skip the cross-venue rule.
func (e *Engine) Evaluate(now time.Time, markets []Market, refs map[string][]float64) []Finding {
	var out []Finding
	add := func(m Market, rule, sev string, v, thr float64, format string, args ...any) {
		out = append(out, Finding{Time: now, Dex: m.Dex, Market: m.Name, Rule: rule,
			Severity: sev, Value: v, Threshold: thr, Detail: fmt.Sprintf(format, args...)})
	}
	c := e.cfg
	if len(markets) > 0 {
		defer func(dex string) { e.primed[dex] = true }(markets[0].Dex)
	}

	for _, m := range markets {
		prev, seen := e.last[m.Name]

		// Listing state: new market, or delist flag flipped.
		if !seen && e.primed[m.Dex] {
			add(m, RuleListing, "info", 0, 0, "new market appeared (delisted=%v)", m.Delisted)
		} else if seen && prev.delisted != m.Delisted {
			add(m, RuleListing, "info", 0, 0, "delisted changed %v -> %v", prev.delisted, m.Delisted)
		}

		cur := obs{oracle: m.Oracle, changedAt: now, delisted: m.Delisted}
		if seen && m.Oracle == prev.oracle {
			cur.changedAt = prev.changedAt
		}
		e.last[m.Name] = cur

		if m.Delisted || m.Oracle <= 0 || m.OI < c.MinOI {
			continue
		}

		if v := Bps(m.Mark, m.Oracle); v > c.MaxOracleMarkBps {
			add(m, RuleOracleMark, severity(v, c.MaxOracleMarkBps), v, c.MaxOracleMarkBps,
				"mark %.6g vs oracle %.6g = %.0f bps", m.Mark, m.Oracle, v)
		}
		if seen && prev.oracle > 0 {
			if v := Bps(m.Oracle, prev.oracle); v > c.MaxJumpBps {
				add(m, RuleOracleJump, severity(v, c.MaxJumpBps), v, c.MaxJumpBps,
					"oracle %.6g -> %.6g in one poll = %.0f bps", prev.oracle, m.Oracle, v)
			}
		}
		if age := now.Sub(cur.changedAt); seen && c.StaleAfter > 0 && age > c.StaleAfter {
			add(m, RuleOracleStale, severity(age.Seconds(), c.StaleAfter.Seconds()), age.Seconds(), c.StaleAfter.Seconds(),
				"oracle unchanged at %.6g for %s (mark %.6g)", m.Oracle, age.Truncate(time.Second), m.Mark)
		}
		if v := math.Abs(m.Funding); v > c.MaxFundingHourly {
			add(m, RuleFunding, severity(v, c.MaxFundingHourly), v, c.MaxFundingHourly,
				"funding %.6f/h (~%.0f%% APR)", m.Funding, m.Funding*24*365*100)
		}
		if m.HasImpact && m.ImpactAsk > m.ImpactBid {
			if v := (m.ImpactAsk - m.ImpactBid) / m.Oracle * 1e4; v > c.MaxImpactSpreadBps {
				add(m, RuleImpactSpread, severity(v, c.MaxImpactSpreadBps), v, c.MaxImpactSpreadBps,
					"impact bid %.6g / ask %.6g = %.0f bps wide", m.ImpactBid, m.ImpactAsk, v)
			}
		}
		if others := comparable(m.Oracle, refs[m.Symbol]); len(others) > 0 {
			ref := median(others)
			if v := Bps(m.Oracle, ref); v > c.MaxCrossVenueBps {
				add(m, RuleCrossVenue, severity(v, c.MaxCrossVenueBps), v, c.MaxCrossVenueBps,
					"oracle %.6g vs median %.6g across %d other dex(es) = %.0f bps", m.Oracle, ref, len(others), v)
			}
		}
	}
	return out
}

// CheckDex flags changes to a dex's deployer, oracle updater or fee recipient.
func (e *Engine) CheckDex(now time.Time, d hl.PerpDex) []Finding {
	prev, ok := e.dex[d.Name]
	e.dex[d.Name] = d
	if !ok {
		return nil
	}
	var out []Finding
	cmp := func(field, a, b string) {
		if a != b {
			out = append(out, Finding{Time: now, Dex: d.Name, Market: "*", Rule: RuleDexConfig, Severity: "crit",
				Detail: fmt.Sprintf("%s changed %s -> %s", field, a, b)})
		}
	}
	str := func(p *string) string {
		if p == nil {
			return "null"
		}
		return *p
	}
	cmp("deployer", prev.Deployer, d.Deployer)
	cmp("oracleUpdater", str(prev.OracleUpdater), str(d.OracleUpdater))
	cmp("feeRecipient", str(prev.FeeRecipient), str(d.FeeRecipient))
	return out
}

// SharedUpdaters reports other dexes whose oracle updater is the same address as target's.
// A shared updater means one key or one outage hits several venues at once.
func SharedUpdaters(target string, dexes []hl.PerpDex) []string {
	var addr string
	for _, d := range dexes {
		if d.Name == target && d.OracleUpdater != nil {
			addr = *d.OracleUpdater
		}
	}
	if addr == "" {
		return nil
	}
	var out []string
	for _, d := range dexes {
		if d.Name != target && d.OracleUpdater != nil && *d.OracleUpdater == addr {
			out = append(out, d.Name)
		}
	}
	return out
}
