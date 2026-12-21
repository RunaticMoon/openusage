---
title: Snapshots
description: The UsageSnapshot data model, what metrics it carries, refresh cadence, and how time-window filtering works.
---

A `UsageSnapshot` is the unit of data the TUI renders. Each provider produces one snapshot per account per fetch. Everything you see on screen — tiles, gauges, detail tables, status badges — comes from a snapshot plus the provider's static widget definition.

## What a snapshot carries

A snapshot is a normalized container. Not every provider populates every field; what's missing simply isn't shown.

### Identity

- account ID and provider ID
- timestamp of the fetch
- status (`OK`, `WARN`, `LIMIT`, `AUTH`, `ERR`, `UNKNOWN`)

### Spend

- total spend in the provider's reported currency
- monthly / cycle spend
- spend limits (hard, soft, plan-included, plan-bonus)
- credit balance breakdown (cash, voucher, granted)

Currencies vary: most providers report USD, Mistral reports EUR, DeepSeek defaults to CNY. The detail view shows the provider's native currency without conversion.

### Tokens

- input / output / cache-read / cache-create / reasoning tokens
- per-model token counts
- tool-call counts (for agents that report them)

### Daily token history

The telemetry read model includes UTC daily token series in `daily_series`:

| Key | Value |
|---|---|
| `analytics_tokens` | Canonical total tokens from deduplicated usage events |
| `analytics_work_tokens` | Total tokens minus cache reads and cache writes |
| `analytics_cached_tokens` | Cache reads plus cache writes |
| `analytics_token_split_partial` | `1` when a day's Work/Cached totals cover only the events with a known token breakdown |

Work and Cached use the same account, event deduplication, and date boundaries as
the total series. A recorded zero remains zero. An event without a cache
breakdown does not become a zero-cache observation, and a day without any known
breakdowns has no Work/Cached point. Partial days contain the measured subtotal;
consumers should mark it as incomplete.

These series also travel with exported snapshots. Each sending daemon must be
updated for a multi-machine dashboard to receive its daily breakdown. Restarting
the updated daemon rebuilds the series from retained usage events, including
existing history; no database migration is required. Older snapshots without
these keys remain valid, but cannot supply daily Work/Cached curves.

### Hourly usage history

Snapshots may also contain `hourly_series`, a separate optional map with the same
point shape as `daily_series`. Its `date` is a UTC hour start in RFC3339 format
(for example, `2026-10-24T03:00:00Z`). It contains actual observed events, never
fractions of daily totals.

| Key | Value |
|---|---|
| `analytics_tokens` | Deduplicated total tokens |
| `analytics_requests` | Observed usage requests |
| `analytics_work_tokens` | Total tokens minus cache reads and writes |
| `analytics_cached_tokens` | Cache reads plus writes |
| `analytics_token_split_partial` | `1` when only some events have a known token split |
| `analytics_cost` | Known observed or provider-estimated cost subtotal |
| `analytics_cost_partial` | `1` when some events have no known cost |

A known zero remains zero. An hour with no known costs has no cost point; missing
cost does not mean free usage. Codex uses the same request-level price estimates
as its daily series, and Jev preserves its ledger's known, unknown and corrected
observations. Hours are bounded to today and the preceding 29 UTC dates, through
the current hour. Canonical telemetry also applies its selected time window;
Jev exports its recent ledger hours for consumers to filter.

Restarting an updated collector rebuilds hourly values from retained usage
events. No schema migration or history reset is required. Update the **Hub first**,
then update each collector: an older Hub drops this unknown optional field.
Older collectors and daily-only providers remain valid but cannot supply hourly
curves. Consumers can combine hours into larger intervals, retaining missing and
partial coverage; they must not invent hours from daily totals.

### Per-provider period history

Canonical telemetry snapshots (all except Codex) also partition the same daily and
hourly totals by upstream provider, the key already used by the window counters
`provider_<id>_*`. For DeepSeek Harness this is the configured route, for example
`coralbricks` (pay-per-token) and `coralbricks_sub` (subscription). Both
`daily_series` and `hourly_series` may contain:

| Key | Value |
|---|---|
| `provider_<id>_requests` | Observed usage requests |
| `provider_<id>_tokens` | Deduplicated total tokens, including cache |
| `provider_<id>_work_tokens` | Total minus cache reads and writes, for buckets with a known split |
| `provider_<id>_cached_tokens` | Cache reads plus writes, for buckets with a known split |
| `provider_<id>_token_split_partial` | `1` when only some events have a known token split |

`<id>` is the sanitized provider ID. Provider IDs that sanitize to the same key are
merged per bucket. Each series is a breakdown of the `analytics_*` totals, so never
add it to them. These keys are additive, and older collectors do not produce them.

### Rate limits

Providers may expose any combination of:

- requests per minute (rpm)
- tokens per minute (tpm)
- requests per day (rpd)
- tokens per day (tpd)
- concurrency caps

For each, the snapshot can carry `limit`, `remaining`, and `reset` timestamps.

### Per-model breakdown

A list of per-model rows with input/output/cache tokens, request counts, and (where available) cost in the provider's currency.

### Provider-specific extras

A free-form key/value map for things that don't fit a standard field. Detail widgets can render these as their own sections (e.g. Claude Code billing blocks, Z.AI grants list).

## Refresh cadence

The daemon drives the poll loop and the TUI refreshes its read model on a tick.

- Default: **30 seconds** (`--interval` for the daemon, `ui.refresh_interval_seconds` for how often the TUI re-fetches the read model).
- Collectors run every interval; hooks deliver events between ticks for agents that emit them.
- Manual refresh: press `r` in the TUI to ask the daemon for a fresh read model.

There is no streaming — every snapshot is a fresh full state, not a delta.

## Time-window filtering

The TUI exposes a window selector with `w`:

| Token | Meaning |
|---|---|
| `1d` | Today since local midnight |
| `3d` | Rolling 72 hours |
| `7d` | Rolling 7 days |
| `30d` | Rolling 30 days (default) |
| `all` | No filter |

What the window changes:

- Aggregations in the detail view (total spend, total tokens) are restricted to the window.
- Per-day bar charts in the Analytics screen scale to the window.
- Live "current" values (rate-limit gauges, balances) are not affected — those are always the latest snapshot.

The window only applies to data the daemon has actually seen — everything within `data.retention_days` (default 30). See [telemetry](telemetry.md).

## Snapshot lifecycle

```
provider.Fetch()
   │
   ▼
UsageSnapshot
   │
   └─► telemetry.Store
              │
              ▼
         ReadModel
              │
              ▼
       UsageSnapshot
              │
              ▼
       UDS /v1/read-model ─► render
```

The snapshot returned to the TUI is rebuilt from stored events on each request. That means historical data persists across TUI restarts and daemon restarts.

## When fields go missing

If a provider can't reach its source, the snapshot still renders, but with reduced fields and a non-OK status:

- `AUTH` — the configured env var or local credentials are missing or invalid.
- `ERR` — fetch failed (network, parse error, unexpected payload). The detail panel shows the error message.
- `UNKNOWN` — provider is registered but no data has been collected yet.

Tiles never disappear because of a transient failure; they just badge themselves and keep retrying on the next tick.
