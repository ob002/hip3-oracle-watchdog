package watch

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/ob002/hip3-oracle-watchdog/internal/hl"
)

var t0 = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func mk(name string, oracle, mark float64) Market {
	return Market{Dex: "io", Name: "io:" + name, Symbol: name, Oracle: oracle, Mark: mark, OI: 100}
}

func rules(fs []Finding) map[string]Finding {
	out := map[string]Finding{}
	for _, f := range fs {
		out[f.Rule] = f
	}
	return out
}

func TestOracleMarkDeviation(t *testing.T) {
	got := rules(NewEngine(DefaultConfig()).Evaluate(t0, []Market{mk("A", 100, 101.5)}, nil))
	if f, ok := got[RuleOracleMark]; !ok || f.Severity != "warn" {
		t.Fatalf("want warn oracle_mark_deviation, got %+v", got)
	}
	got = rules(NewEngine(DefaultConfig()).Evaluate(t0, []Market{mk("A", 100, 103)}, nil))
	if got[RuleOracleMark].Severity != "crit" {
		t.Fatalf("want crit at 2x threshold, got %+v", got[RuleOracleMark])
	}
	got = rules(NewEngine(DefaultConfig()).Evaluate(t0, []Market{mk("A", 100, 100.5)}, nil))
	if _, ok := got[RuleOracleMark]; ok {
		t.Fatal("50 bps should not fire")
	}
}

func TestStaleAndJumpNeedTwoPolls(t *testing.T) {
	e := NewEngine(DefaultConfig())
	if fs := e.Evaluate(t0, []Market{mk("A", 100, 100)}, nil); len(fs) != 0 {
		t.Fatalf("first poll should be quiet, got %+v", fs)
	}
	got := rules(e.Evaluate(t0.Add(11*time.Minute), []Market{mk("A", 100, 100)}, nil))
	if _, ok := got[RuleOracleStale]; !ok {
		t.Fatalf("want oracle_stale, got %+v", got)
	}
	got = rules(e.Evaluate(t0.Add(12*time.Minute), []Market{mk("A", 105, 105)}, nil))
	if _, ok := got[RuleOracleJump]; !ok {
		t.Fatalf("want oracle_jump, got %+v", got)
	}
	if _, ok := got[RuleOracleStale]; ok {
		t.Fatal("stale must reset when the oracle changes")
	}
}

func TestDelistedAndLowOISkipped(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MinOI = 10
	d := mk("D", 100, 150)
	d.Delisted = true
	low := mk("L", 100, 150)
	low.OI = 1
	if fs := NewEngine(cfg).Evaluate(t0, []Market{d, low}, nil); len(fs) != 0 {
		t.Fatalf("delisted / low-OI markets must be skipped, got %+v", fs)
	}
}

func TestListingChangeIgnoresFirstPoll(t *testing.T) {
	e := NewEngine(DefaultConfig())
	if fs := e.Evaluate(t0, []Market{mk("A", 1, 1), mk("B", 1, 1)}, nil); len(fs) != 0 {
		t.Fatalf("first poll must not report listings, got %+v", fs)
	}
	got := e.Evaluate(t0.Add(time.Minute), []Market{mk("A", 1, 1), mk("B", 1, 1), mk("C", 1, 1)}, nil)
	if len(got) != 1 || got[0].Rule != RuleListing || got[0].Market != "io:C" {
		t.Fatalf("want one listing finding for io:C, got %+v", got)
	}
	b := mk("B", 1, 1)
	b.Delisted = true
	got = e.Evaluate(t0.Add(2*time.Minute), []Market{mk("A", 1, 1), b, mk("C", 1, 1)}, nil)
	if len(got) != 1 || got[0].Market != "io:B" {
		t.Fatalf("want delist finding for io:B, got %+v", got)
	}
}

func TestCrossVenueUsesMedian(t *testing.T) {
	refs := map[string][]float64{"NVDA": {100, 100.2, 140}}
	got := rules(NewEngine(DefaultConfig()).Evaluate(t0, []Market{mk("NVDA", 100.1, 100.1)}, refs))
	if _, ok := got[RuleCrossVenue]; ok {
		t.Fatal("median should ignore the single outlier reference")
	}
	got = rules(NewEngine(DefaultConfig()).Evaluate(t0, []Market{mk("NVDA", 104, 104)}, refs))
	if _, ok := got[RuleCrossVenue]; !ok {
		t.Fatalf("4%% off median should fire, got %+v", got)
	}
}

func TestCrossVenueIgnoresDifferentUnits(t *testing.T) {
	refs := map[string][]float64{"ANTH": {119.48}}
	if fs := NewEngine(DefaultConfig()).Evaluate(t0, []Market{mk("ANTH", 2105.8, 2105.8)}, refs); len(fs) != 0 {
		t.Fatalf("unit-mismatched reference must be ignored, got %+v", fs)
	}
}

func TestFundingAndImpact(t *testing.T) {
	m := mk("F", 100, 100)
	m.Funding = -0.001
	m.HasImpact, m.ImpactBid, m.ImpactAsk = true, 98, 102.5
	got := rules(NewEngine(DefaultConfig()).Evaluate(t0, []Market{m}, nil))
	if got[RuleFunding].Severity != "crit" {
		t.Fatalf("want crit funding, got %+v", got[RuleFunding])
	}
	if got[RuleImpactSpread].Severity != "crit" {
		t.Fatalf("want crit impact spread, got %+v", got[RuleImpactSpread])
	}
}

func TestDexConfigChange(t *testing.T) {
	e := NewEngine(DefaultConfig())
	a, b := "0xaaa", "0xbbb"
	if fs := e.CheckDex(t0, hl.PerpDex{Name: "io", Deployer: "0x1", OracleUpdater: &a}); fs != nil {
		t.Fatal("first sighting must be quiet")
	}
	fs := e.CheckDex(t0, hl.PerpDex{Name: "io", Deployer: "0x1", OracleUpdater: &b})
	if len(fs) != 1 || fs[0].Rule != RuleDexConfig || fs[0].Severity != "crit" {
		t.Fatalf("want crit dex_config_change, got %+v", fs)
	}
}

// Fixtures are real responses from api.hyperliquid.xyz.
func TestLiveFixtures(t *testing.T) {
	var dexes []*hl.PerpDex
	raw, err := os.ReadFile("../../testdata/perpDexs.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &dexes); err != nil {
		t.Fatal(err)
	}
	var list []hl.PerpDex
	for _, d := range dexes {
		if d != nil {
			list = append(list, *d)
		}
	}
	t.Logf("io oracle updater shared with: %v", SharedUpdaters("io", list))

	var pair []json.RawMessage
	raw, err = os.ReadFile("../../testdata/io_metaAndAssetCtxs.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &pair); err != nil {
		t.Fatal(err)
	}
	meta, ctxs, err := hl.DecodeMetaAndAssetCtxs(pair)
	if err != nil {
		t.Fatal(err)
	}
	ms, err := FromAPI("io", meta, ctxs)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) < 10 {
		t.Fatalf("expected the io universe, got %d markets", len(ms))
	}
	for _, f := range NewEngine(DefaultConfig()).Evaluate(t0, ms, nil) {
		t.Logf("%s %s %s", f.Severity, f.Market, f.Detail)
	}
}
