# hip3-oracle-watchdog

A read-only health monitor for **HIP-3 builder-deployed perp dexes on Hyperliquid**, defaulting to Entropy's `io` dex.

HIP-3 deployers run their own oracle. When it drifts, stalls or jumps, every position on the dex is priced wrong. This service watches for that from the outside, using only the public `POST /info` endpoint: no wallet, no key, no funds.

## What it checks

| Rule | Fires when | Default |
|---|---|---|
| `oracle_mark_deviation` | mark and oracle disagree | > 100 bps |
| `oracle_jump` | oracle moves too far between two polls | > 300 bps |
| `oracle_stale` | oracle unchanged on a live market | > 10 min |
| `funding_extreme` | absolute hourly funding too high | > 0.0005 / h |
| `impact_spread_wide` | impact bid and ask far apart | > 200 bps |
| `cross_venue_deviation` | oracle far from the median of the same ticker on other HIP-3 dexes | > 150 bps |
| `market_listing_change` | a market appears or its delisted flag flips | - |
| `dex_config_change` | deployer, oracle updater or fee recipient changes | - |

`warn` above the threshold, `crit` at 2x or more. At startup it also reports any other dex that shares the oracle-updater address.

## Run

```bash
go run ./cmd/watchdog -dex io -once     # one pass, findings as JSON lines
go run ./cmd/watchdog -dex io           # long-running, serves :9108
go run ./cmd/watchdog -dex io -webhook "$SLACK_OR_DISCORD_URL"
```

Endpoints: `/status` (JSON), `/metrics` (Prometheus), `/healthz`. Every threshold is a flag (`-h`).

## Known limits

- Same ticker can be a different instrument on another dex; references more than 2x away are ignored.
- Equity oracles may not move while their market is closed; tune `-stale-after`.
- Polling, not ticks; the websocket feed is the next step.

## Development

```bash
go test -race ./...
```

Standard library only.
