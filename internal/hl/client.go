// Package hl is a minimal read-only client for the Hyperliquid info API.
// It needs no wallet, no key and no funds: every call is a public POST /info.
package hl

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const MainnetURL = "https://api.hyperliquid.xyz/info"

type Client struct {
	URL  string
	HTTP *http.Client
}

func New(url string) *Client {
	if url == "" {
		url = MainnetURL
	}
	return &Client{URL: url, HTTP: &http.Client{Timeout: 10 * time.Second}}
}

// PerpDex is one HIP-3 builder-deployed dex as returned by {"type":"perpDexs"}.
type PerpDex struct {
	Name          string  `json:"name"`
	FullName      string  `json:"fullName"`
	Deployer      string  `json:"deployer"`
	OracleUpdater *string `json:"oracleUpdater"`
	FeeRecipient  *string `json:"feeRecipient"`
}

// Asset is one entry of meta.universe.
type Asset struct {
	Name        string `json:"name"`
	SzDecimals  int    `json:"szDecimals"`
	MaxLeverage int    `json:"maxLeverage"`
	IsDelisted  bool   `json:"isDelisted"`
}

type Meta struct {
	Universe []Asset `json:"universe"`
}

// AssetCtx is the live state of one market. Hyperliquid sends numbers as strings.
type AssetCtx struct {
	Funding      string   `json:"funding"`
	OpenInterest string   `json:"openInterest"`
	PrevDayPx    string   `json:"prevDayPx"`
	DayNtlVlm    string   `json:"dayNtlVlm"`
	Premium      *string  `json:"premium"`
	OraclePx     string   `json:"oraclePx"`
	MarkPx       string   `json:"markPx"`
	MidPx        *string  `json:"midPx"`
	ImpactPxs    []string `json:"impactPxs"`
}

func (c *Client) post(ctx context.Context, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("hl info %s: http %d: %.200s", b, resp.StatusCode, raw)
	}
	return json.Unmarshal(raw, out)
}

// PerpDexs lists the HIP-3 dexes. The API puts null first (the native dex); it is dropped.
func (c *Client) PerpDexs(ctx context.Context) ([]PerpDex, error) {
	var raw []*PerpDex
	if err := c.post(ctx, map[string]string{"type": "perpDexs"}, &raw); err != nil {
		return nil, err
	}
	out := make([]PerpDex, 0, len(raw))
	for _, d := range raw {
		if d != nil {
			out = append(out, *d)
		}
	}
	return out, nil
}

// MetaAndAssetCtxs returns the universe and live contexts of one dex, index-aligned.
func (c *Client) MetaAndAssetCtxs(ctx context.Context, dex string) (Meta, []AssetCtx, error) {
	var pair []json.RawMessage
	if err := c.post(ctx, map[string]string{"type": "metaAndAssetCtxs", "dex": dex}, &pair); err != nil {
		return Meta{}, nil, err
	}
	return DecodeMetaAndAssetCtxs(pair)
}

func DecodeMetaAndAssetCtxs(pair []json.RawMessage) (Meta, []AssetCtx, error) {
	if len(pair) != 2 {
		return Meta{}, nil, fmt.Errorf("metaAndAssetCtxs: want 2 elements, got %d", len(pair))
	}
	var m Meta
	var ctxs []AssetCtx
	if err := json.Unmarshal(pair[0], &m); err != nil {
		return Meta{}, nil, fmt.Errorf("meta: %w", err)
	}
	if err := json.Unmarshal(pair[1], &ctxs); err != nil {
		return Meta{}, nil, fmt.Errorf("assetCtxs: %w", err)
	}
	if len(m.Universe) != len(ctxs) {
		return Meta{}, nil, fmt.Errorf("universe has %d assets but %d contexts", len(m.Universe), len(ctxs))
	}
	return m, ctxs, nil
}
