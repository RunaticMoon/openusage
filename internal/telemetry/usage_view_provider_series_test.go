package telemetry

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/janekbaraniewski/openusage/internal/core"
)

func TestProviderPeriodSeriesSplitRoutesAndMatchSQL(t *testing.T) {
	globalUsageViewCache.reset()
	_, db, store := openUsageViewRawTestStore(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 20, 11, 40, 0, 0, time.UTC)
	fixture := func(id, provider string, at time.Time, input, output, cached int64) IngestRequest {
		return IngestRequest{SourceSystem: "dsh", SourceChannel: SourceChannelJSONL,
			OccurredAt: at, ProviderID: provider, AccountID: "personal", AgentName: "dsh",
			EventType: EventTypeMessageUsage, SessionID: "routes", TurnID: id, ModelRaw: "deepseek-v4.1-flash",
			TokenUsage: core.TokenUsage{InputTokens: int64Ptr(input), OutputTokens: int64Ptr(output), CacheReadTokens: int64Ptr(cached)}}
	}
	for _, row := range []IngestRequest{
		fixture("api-1", "coralbricks", base, 100, 10, 1000),
		fixture("sub-1", "coralbricks-sub", base.Add(5*time.Minute), 200, 20, 2000),
		fixture("sub-2", "coralbricks-sub", base.Add(time.Hour), 300, 30, 3000),
		fixture("sub-3", "coralbricks-sub", base.Add(24*time.Hour), 400, 40, 4000),
	} {
		mustIngestUsageEvent(t, store, row, "route fixture")
	}
	failed := fixture("failed", "coralbricks", base, 999, 999, 999)
	failed.Status = EventStatusError
	mustIngestUsageEvent(t, store, failed, "failed")

	filter := usageFilter{SourceSystem: "dsh", AccountID: "personal", Since: base.Add(-time.Hour), WindowKey: core.TimeWindow30d}
	agg, err := loadUsageViewForFilter(ctx, db, usageViewCacheNamespace("provider-periods"), filter)
	if err != nil {
		t.Fatal(err)
	}
	sqlAgg, err := loadUsageViewForFilter(ctx, db, "", filter)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(agg.ProviderDaily, sqlAgg.ProviderDaily) || !reflect.DeepEqual(agg.ProviderHourly, sqlAgg.ProviderHourly) {
		t.Fatalf("incremental/SQL differ:\ndaily=%+v\nSQL=%+v\nhourly=%+v\nSQL=%+v", agg.ProviderDaily, sqlAgg.ProviderDaily, agg.ProviderHourly, sqlAgg.ProviderHourly)
	}
	if got := agg.ProviderDaily["coralbricks"]; len(got) != 1 || got[0].Requests != 1 || got[0].Tokens != 1110 || got[0].WorkTokens != 110 || got[0].CachedTokens != 1000 {
		t.Fatalf("pay-per-token daily = %+v", got)
	}
	if got := agg.ProviderDaily["coralbricks-sub"]; len(got) != 2 || got[0].Requests != 2 || got[0].Tokens != 5550 || got[1].Day != "2026-12-21" {
		t.Fatalf("subscription daily = %+v", got)
	}
	if got := agg.ProviderHourly["coralbricks-sub"]; len(got) != 3 || got[0].Day != "2026-12-20T11:00:00Z" || got[0].Tokens != 2220 {
		t.Fatalf("subscription hourly = %+v", got)
	}

	snap := core.UsageSnapshot{ProviderID: "dsh", Metrics: map[string]core.Metric{}, DailySeries: map[string][]core.TimePoint{
		"provider_stale_requests": {{Date: "1999-01-01", Value: 9}},
	}}
	applyUsageViewToSnapshotAt(&snap, agg, core.TimeWindow30d, base.Add(25*time.Hour))
	if _, exists := snap.DailySeries["provider_stale_requests"]; exists {
		t.Fatal("stale provider series survived a refresh")
	}
	want := map[string][]core.TimePoint{
		"provider_coralbricks_requests":          {{Date: "2026-12-20", Value: 1}},
		"provider_coralbricks_tokens":            {{Date: "2026-12-20", Value: 1110}},
		"provider_coralbricks_work_tokens":       {{Date: "2026-12-20", Value: 110}},
		"provider_coralbricks_cached_tokens":     {{Date: "2026-12-20", Value: 1000}},
		"provider_coralbricks_sub_requests":      {{Date: "2026-12-20", Value: 2}, {Date: "2026-12-21", Value: 1}},
		"provider_coralbricks_sub_tokens":        {{Date: "2026-12-20", Value: 5550}, {Date: "2026-12-21", Value: 4440}},
		"provider_coralbricks_sub_work_tokens":   {{Date: "2026-12-20", Value: 550}, {Date: "2026-12-21", Value: 440}},
		"provider_coralbricks_sub_cached_tokens": {{Date: "2026-12-20", Value: 5000}, {Date: "2026-12-21", Value: 4000}},
	}
	for key, points := range want {
		if got := snap.DailySeries[key]; !reflect.DeepEqual(got, points) {
			t.Fatalf("%s = %+v, want %+v", key, got, points)
		}
	}
	if got := snap.HourlySeries["provider_coralbricks_sub_tokens"]; len(got) != 3 || got[1].Date != "2026-12-20T12:00:00Z" || got[1].Value != 3330 {
		t.Fatalf("hourly subscription tokens = %+v", got)
	}
	if _, exists := snap.DailySeries["provider_coralbricks_token_split_partial"]; exists {
		t.Fatal("known token split was flagged partial")
	}
}
