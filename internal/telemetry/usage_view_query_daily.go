package telemetry

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/janekbaraniewski/openusage/internal/core"
)

func queryDailyTotals(ctx context.Context, db *sql.DB, filter usageFilter) ([]telemetryDayPoint, error) {
	return queryUsagePeriodTotals(ctx, db, filter, false)
}

func queryHourlyTotals(ctx context.Context, db *sql.DB, filter usageFilter) ([]telemetryDayPoint, error) {
	return queryUsagePeriodTotals(ctx, db, filter, true)
}

func queryUsagePeriodTotals(ctx context.Context, db *sql.DB, filter usageFilter, hourly bool) ([]telemetryDayPoint, error) {
	byKey, err := queryUsagePeriodPartitions(ctx, db, filter, hourly, "''")
	if err != nil {
		return nil, err
	}
	return byKey[""], nil
}

// queryProviderPeriodTotals returns daily or hourly totals for each upstream provider.
func queryProviderPeriodTotals(ctx context.Context, db *sql.DB, filter usageFilter, hourly bool) (map[string][]telemetryDayPoint, error) {
	return queryUsagePeriodPartitions(ctx, db, filter, hourly, usageProviderNameSQL)
}

func queryUsagePeriodPartitions(ctx context.Context, db *sql.DB, filter usageFilter, hourly bool, partition string) (map[string][]telemetryDayPoint, error) {
	usageCTE, whereArgs := dedupedUsageCTE(filter)
	bucket, costs, costSamples, costMissing := "date(occurred_at)", "SUM(COALESCE(cost_usd, 0))", "0", "0"
	if hourly {
		bucket = "strftime('%Y-%m-%dT%H:00:00Z', occurred_at)"
		costs = "SUM(CASE WHEN cost_usd >= 0 THEN cost_usd ELSE 0 END)"
		costSamples = "SUM(CASE WHEN cost_usd >= 0 THEN 1 ELSE 0 END)"
		costMissing = "SUM(CASE WHEN cost_usd >= 0 THEN 0 ELSE 1 END)"
	}
	total := `COALESCE(total_tokens, COALESCE(input_tokens, 0) + COALESCE(output_tokens, 0) +
		COALESCE(reasoning_tokens, 0) + COALESCE(cache_read_tokens, 0) + COALESCE(cache_write_tokens, 0))`
	cached := `(COALESCE(cache_read_tokens, 0) + COALESCE(cache_write_tokens, 0))`
	known := fmt.Sprintf(`(cache_read_tokens IS NOT NULL OR cache_write_tokens IS NOT NULL) AND
		(total_tokens IS NOT NULL OR (input_tokens IS NOT NULL AND output_tokens IS NOT NULL)) AND
		%s >= %s AND %s >= 0`, total, cached, cached)
	dailyTimeFilter := ""
	query := usageCTE + fmt.Sprintf(`
		SELECT
			%s AS partition_key,
			%s AS day,
			%s AS cost_usd,
			SUM(COALESCE(requests, 1)) AS requests,
			SUM(%s) AS tokens,
			SUM(CASE WHEN %s THEN %s - %s ELSE 0 END) AS work_tokens,
			SUM(CASE WHEN %s THEN %s ELSE 0 END) AS cached_tokens,
			SUM(CASE WHEN %s THEN 1 ELSE 0 END) AS split_samples,
			SUM(CASE WHEN %s THEN 0 ELSE 1 END) AS split_missing,
			%s AS cost_samples, %s AS cost_missing
		FROM deduped_usage
		WHERE 1=1
		  AND event_type = 'message_usage'
		  AND status != 'error'%s
		GROUP BY partition_key, day
		ORDER BY partition_key ASC, day ASC
	`, partition, bucket, costs, total, known, total, cached, known, cached, known, known, costSamples, costMissing, dailyTimeFilter)
	rows, err := db.QueryContext(ctx, query, whereArgs...)
	if err != nil {
		return nil, fmt.Errorf("canonical usage daily query: %w", err)
	}
	defer rows.Close()

	out := make(map[string][]telemetryDayPoint)
	for rows.Next() {
		var key string
		var row telemetryDayPoint
		if err := rows.Scan(&key, &row.Day, &row.CostUSD, &row.Requests, &row.Tokens,
			&row.WorkTokens, &row.CachedTokens, &row.TokenSplitSamples, &row.TokenSplitMissing, &row.CostSamples, &row.CostMissing); err != nil {
			return nil, fmt.Errorf("scan canonical usage daily row: %w", err)
		}
		out[key] = append(out[key], row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating rows: %w", err)
	}
	return out, nil
}

func queryDailyByDimension(ctx context.Context, db *sql.DB, filter usageFilter, dimension string) (map[string][]core.TimePoint, error) {
	usageCTE, whereArgs := dedupedUsageCTE(filter)
	dailyTimeFilter := ""
	var query string

	switch dimension {
	case "model":
		query = usageCTE + fmt.Sprintf(`
			SELECT date(occurred_at) AS day,
			       COALESCE(NULLIF(TRIM(COALESCE(model_canonical, model_raw)), ''), 'unknown') AS dim_key,
			       SUM(COALESCE(requests, 1)) AS value
			FROM deduped_usage
			WHERE 1=1
			  AND event_type = 'message_usage'
			  AND status != 'error'%s
			GROUP BY day, dim_key
		`, dailyTimeFilter)
	case "source":
		query = usageCTE + fmt.Sprintf(`
			SELECT date(occurred_at) AS day,
			       %s AS dim_key,
			       SUM(COALESCE(requests, 1)) AS value
			FROM deduped_usage
			WHERE 1=1
			  AND event_type = 'message_usage'
			  AND status != 'error'%s
			GROUP BY day, dim_key
		`, clientDimensionExpr(), dailyTimeFilter)
	case "project":
		query = usageCTE + fmt.Sprintf(`
			SELECT date(occurred_at) AS day,
			       COALESCE(NULLIF(TRIM(workspace_id), ''), '') AS dim_key,
			       SUM(COALESCE(requests, 1)) AS value
			FROM deduped_usage
			WHERE 1=1
			  AND event_type = 'message_usage'
			  AND status != 'error'
			  AND NULLIF(TRIM(workspace_id), '') IS NOT NULL%s
			GROUP BY day, dim_key
		`, dailyTimeFilter)
	case "client":
		query = usageCTE + fmt.Sprintf(`
			SELECT date(occurred_at) AS day,
			       %s AS dim_key,
			       SUM(COALESCE(requests, 1)) AS value
			FROM deduped_usage
			WHERE 1=1
			  AND event_type = 'message_usage'
			  AND status != 'error'%s
			GROUP BY day, dim_key
		`, clientDimensionExpr(), dailyTimeFilter)
	default:
		return map[string][]core.TimePoint{}, nil
	}

	rows, err := db.QueryContext(ctx, query, whereArgs...)
	if err != nil {
		return nil, fmt.Errorf("canonical usage daily dimension query (%s): %w", dimension, err)
	}
	defer rows.Close()

	byDim := make(map[string]map[string]float64)
	for rows.Next() {
		var day, key string
		var value float64
		if err := rows.Scan(&day, &key, &value); err != nil {
			return nil, fmt.Errorf("scan canonical usage daily %s row: %w", dimension, err)
		}
		key = sanitizeMetricID(key)
		if key == "" {
			key = "unknown"
		}
		if dimension == "project" && key == "unknown" {
			continue
		}
		if byDim[key] == nil {
			byDim[key] = make(map[string]float64)
		}
		byDim[key][day] += value
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating rows: %w", err)
	}

	out := make(map[string][]core.TimePoint, len(byDim))
	for key, dayMap := range byDim {
		out[key] = core.SortedTimePoints(dayMap)
	}
	return out, nil
}

func queryDailyClientTokens(ctx context.Context, db *sql.DB, filter usageFilter) (map[string][]core.TimePoint, error) {
	usageCTE, whereArgs := dedupedUsageCTE(filter)
	dailyTimeFilter := ""
	query := usageCTE + fmt.Sprintf(`
		SELECT
			date(occurred_at) AS day,
			%s AS source_name,
			SUM(COALESCE(total_tokens,
				COALESCE(input_tokens, 0) +
				COALESCE(output_tokens, 0) +
				COALESCE(reasoning_tokens, 0) +
				COALESCE(cache_read_tokens, 0) +
				COALESCE(cache_write_tokens, 0))) AS tokens
		FROM deduped_usage
		WHERE 1=1
		  AND event_type = 'message_usage'
		  AND status != 'error'%s
		GROUP BY day, source_name
	`, clientDimensionExpr(), dailyTimeFilter)
	rows, err := db.QueryContext(ctx, query, whereArgs...)
	if err != nil {
		return nil, fmt.Errorf("canonical usage daily client token query: %w", err)
	}
	defer rows.Close()

	byClient := make(map[string]map[string]float64)
	for rows.Next() {
		var day, client string
		var value float64
		if err := rows.Scan(&day, &client, &value); err != nil {
			return nil, fmt.Errorf("scan canonical usage daily client token row: %w", err)
		}
		client = sanitizeMetricID(client)
		if client == "" {
			client = "unknown"
		}
		if byClient[client] == nil {
			byClient[client] = make(map[string]float64)
		}
		byClient[client][day] += value
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating rows: %w", err)
	}

	out := make(map[string][]core.TimePoint, len(byClient))
	for key, dayMap := range byClient {
		out[key] = core.SortedTimePoints(dayMap)
	}
	return out, nil
}

func queryDailyMCP(ctx context.Context, db *sql.DB, filter usageFilter) (map[string][]core.TimePoint, error) {
	usageCTE, whereArgs := dedupedUsageCTE(filter)
	query := usageCTE + `
		SELECT
			date(occurred_at) AS day,
			COALESCE(NULLIF(TRIM(LOWER(tool_name)), ''), 'unknown') AS tool_name,
			SUM(COALESCE(requests, 1)) AS calls
		FROM deduped_usage
		WHERE 1=1
		  AND event_type = 'tool_usage'
		GROUP BY day, tool_name
	`
	rows, err := db.QueryContext(ctx, query, whereArgs...)
	if err != nil {
		return nil, fmt.Errorf("canonical usage daily mcp query: %w", err)
	}
	defer rows.Close()

	byServer := make(map[string]map[string]float64)
	for rows.Next() {
		var day, toolName string
		var value float64
		if err := rows.Scan(&day, &toolName, &value); err != nil {
			return nil, fmt.Errorf("scan canonical usage daily mcp row: %w", err)
		}
		server, _, ok := parseMCPToolName(toolName)
		if !ok || strings.TrimSpace(server) == "" {
			continue
		}
		server = sanitizeMetricID(server)
		if server == "" {
			server = "unknown"
		}
		if byServer[server] == nil {
			byServer[server] = make(map[string]float64)
		}
		byServer[server][day] += value
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating rows: %w", err)
	}

	out := make(map[string][]core.TimePoint, len(byServer))
	for key, dayMap := range byServer {
		out[key] = core.SortedTimePoints(dayMap)
	}
	return out, nil
}
