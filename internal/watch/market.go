package watch

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/ob002/hip3-oracle-watchdog/internal/hl"
)

// Market is one asset with its string fields parsed to numbers.
type Market struct {
	Dex       string  `json:"dex"`
	Name      string  `json:"name"`   // e.g. "io:NVDA"
	Symbol    string  `json:"symbol"` // e.g. "NVDA"
	Delisted  bool    `json:"delisted"`
	Oracle    float64 `json:"oracle"`
	Mark      float64 `json:"mark"`
	Mid       float64 `json:"mid"`
	HasMid    bool    `json:"hasMid"`
	Funding   float64 `json:"fundingHourly"`
	OI        float64 `json:"openInterest"`
	DayVlm    float64 `json:"dayNtlVlm"`
	ImpactBid float64 `json:"impactBid"`
	ImpactAsk float64 `json:"impactAsk"`
	HasImpact bool    `json:"hasImpact"`
}

// Symbol strips the "dex:" prefix so the same ticker can be matched across dexes.
func Symbol(name string) string {
	if i := strings.IndexByte(name, ':'); i >= 0 {
		return name[i+1:]
	}
	return name
}

func num(s string) (float64, error) {
	if s == "" {
		return 0, nil
	}
	return strconv.ParseFloat(s, 64)
}

// FromAPI joins the universe with its contexts.
func FromAPI(dex string, meta hl.Meta, ctxs []hl.AssetCtx) ([]Market, error) {
	if len(meta.Universe) != len(ctxs) {
		return nil, fmt.Errorf("%s: universe/ctx length mismatch", dex)
	}
	out := make([]Market, 0, len(ctxs))
	for i, a := range meta.Universe {
		c := ctxs[i]
		m := Market{Dex: dex, Name: a.Name, Symbol: Symbol(a.Name), Delisted: a.IsDelisted}
		var err error
		for _, f := range []struct {
			dst *float64
			src string
		}{
			{&m.Oracle, c.OraclePx}, {&m.Mark, c.MarkPx}, {&m.Funding, c.Funding},
			{&m.OI, c.OpenInterest}, {&m.DayVlm, c.DayNtlVlm},
		} {
			if *f.dst, err = num(f.src); err != nil {
				return nil, fmt.Errorf("%s: %w", a.Name, err)
			}
		}
		if c.MidPx != nil {
			if m.Mid, err = num(*c.MidPx); err != nil {
				return nil, fmt.Errorf("%s midPx: %w", a.Name, err)
			}
			m.HasMid = true
		}
		if len(c.ImpactPxs) == 2 {
			if m.ImpactBid, err = num(c.ImpactPxs[0]); err != nil {
				return nil, err
			}
			if m.ImpactAsk, err = num(c.ImpactPxs[1]); err != nil {
				return nil, err
			}
			m.HasImpact = true
		}
		out = append(out, m)
	}
	return out, nil
}
