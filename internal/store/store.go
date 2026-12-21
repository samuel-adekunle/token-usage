package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/samuel-adekunle/token-usage/internal/loaders"
	"github.com/samuel-adekunle/token-usage/internal/pricing"
	"github.com/samuel-adekunle/token-usage/internal/types"
)

type MetaCounts struct {
	TranscriptFilesCount    int
	OpenCodeSessionsScanned int
	OpenCodeDBPresent       bool
	BadLines                int
}

func sqliteDSN(dbPath, query string) (string, error) {
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return "", err
	}
	u := url.URL{
		Scheme:   "file",
		Path:     absPath,
		RawQuery: query,
	}
	return u.String(), nil
}

func removeIfExists(p string) {
	_ = os.Remove(p)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func withMaterializedSQLite[T any](
	ctx context.Context,
	steps []types.StepRecord,
	dbPath string,
	fn func(*sql.DB) (T, error),
) (T, error) {
	var zero T
	absDBPath, err := filepath.Abs(dbPath)
	if err != nil {
		return zero, err
	}
	dir := filepath.Dir(absDBPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return zero, err
	}

	tmpFile, err := os.CreateTemp(dir, ".telemetry.*.db")
	if err != nil {
		return zero, err
	}
	tmpDB := tmpFile.Name()
	if err := tmpFile.Close(); err != nil {
		removeIfExists(tmpDB)
		return zero, err
	}

	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			removeIfExists(tmpDB)
			removeIfExists(tmpDB + "-wal")
			removeIfExists(tmpDB + "-shm")
			removeIfExists(tmpDB + "-journal")
		}
	}()

	dsn, err := sqliteDSN(tmpDB, "_pragma=journal_mode(DELETE)&_pragma=synchronous(OFF)&_pragma=busy_timeout(5000)")
	if err != nil {
		return zero, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return zero, err
	}
	db.SetMaxOpenConns(1)

	if err := buildSQLiteTables(ctx, db, steps); err != nil {
		_ = db.Close()
		return zero, err
	}

	// Query all slices against the immutable temp DB before publishing over absDBPath.
	result, err := fn(db)
	if err != nil {
		_ = db.Close()
		return zero, err
	}

	if err := db.Close(); err != nil {
		return zero, err
	}

	if f, err := os.OpenFile(tmpDB, os.O_RDWR, 0o644); err != nil {
		return zero, err
	} else {
		if err := f.Chmod(0o644); err != nil {
			_ = f.Close()
			return zero, err
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return zero, err
		}
		if err := f.Close(); err != nil {
			return zero, err
		}
	}

	if err := os.Rename(tmpDB, absDBPath); err != nil {
		return zero, err
	}
	cleanupTmp = false

	removeIfExists(absDBPath + "-wal")
	removeIfExists(absDBPath + "-shm")
	removeIfExists(absDBPath + "-journal")
	if filepath.Base(absDBPath) == "telemetry.db" {
		removeIfExists(filepath.Join(dir, "telemetry.duckdb"))
		removeIfExists(filepath.Join(dir, "telemetry.duckdb.wal"))
	}

	return result, nil
}

func buildSQLiteTables(ctx context.Context, db *sql.DB, steps []types.StepRecord) error {
	schemaSQL := `
CREATE TABLE steps (
  source TEXT,
  cid TEXT,
  display_id TEXT,
  ts_ms INTEGER,
  ts_iso TEXT,
  day_key TEXT,
  iso_week TEXT,
  weekday INTEGER,
  hour INTEGER,
  fresh_in INTEGER,
  cache_write INTEGER,
  cache_read INTEGER,
  output INTEGER,
  reasoning INTEGER,
  total INTEGER,
  non_cached INTEGER,
  is_subagent INTEGER,
  depth INTEGER,
  title TEXT,
  is_checkpoint INTEGER,
  is_labeled INTEGER,
  model_name TEXT,
  cost_in REAL,
  cost_cr REAL,
  cost_out REAL,
  cost_saved REAL,
  priced_tokens INTEGER,
  is_priced INTEGER
);
`
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("create steps table: %w", err)
	}

	if len(steps) > 0 {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		stmt, err := tx.PrepareContext(ctx, `
INSERT INTO steps (
  source, cid, display_id, ts_ms, ts_iso, day_key, iso_week, weekday, hour,
  fresh_in, cache_write, cache_read, output, reasoning, total, non_cached,
  is_subagent, depth, title, is_checkpoint, is_labeled, model_name,
  cost_in, cost_cr, cost_out, cost_saved, priced_tokens, is_priced
) VALUES (
  ?, ?, ?, ?, ?, ?, ?, ?, ?,
  ?, ?, ?, ?, ?, ?, ?,
  ?, ?, ?, ?, ?, ?,
  ?, ?, ?, ?, ?, ?
)
`)
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		for i := range steps {
			s := &steps[i]
			if _, err := stmt.ExecContext(
				ctx,
				s.Source, s.CID, s.DisplayID, s.TsMs, s.TsISO, s.DayKey, s.ISOWeek, s.Weekday, s.Hour,
				s.FreshIn, s.CacheWrite, s.CacheRead, s.Output, s.Reasoning, s.Total, s.NonCached,
				boolToInt(s.IsSubagent), s.Depth, s.Title, boolToInt(s.IsCheckpoint), boolToInt(s.IsLabeled), s.ModelName,
				s.CostIn, s.CostCr, s.CostOut, s.CostSaved, s.PricedTokens, boolToInt(s.IsPriced),
			); err != nil {
				_ = stmt.Close()
				_ = tx.Rollback()
				return fmt.Errorf("insert step %d: %w", i, err)
			}
		}
		if err := stmt.Close(); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}

	rollupSQL := `
CREATE TABLE conversations AS
WITH conv_models AS (
  SELECT
    cid,
    model_name,
    SUM(total) AS model_total,
    ROW_NUMBER() OVER (PARTITION BY cid ORDER BY SUM(total) DESC, model_name ASC) AS rn
  FROM steps
  WHERE model_name <> ''
  GROUP BY cid, model_name
)
SELECT
  s.cid AS cid,
  MIN(s.source) AS source,
  MIN(s.display_id) AS display_id,
  MIN(s.title) AS title,
  MAX(s.depth) AS depth,
  MIN(s.day_key) AS first_date,
  MAX(s.day_key) AS last_date,
  COUNT(*) AS calls,
  SUM(s.fresh_in) AS fresh_in,
  SUM(s.cache_read) AS cache_read,
  SUM(s.output) AS output,
  SUM(s.total) AS total,
  SUM(s.non_cached) AS non_cached,
  SUM(s.cost_in) AS cost_in,
  SUM(s.cost_cr) AS cost_cr,
  SUM(s.cost_out) AS cost_out,
  SUM(s.cost_in + s.cost_cr + s.cost_out) AS cost_usd,
  SUM(s.priced_tokens) AS priced_tokens,
  COALESCE(MIN(cm.model_name), 'Unlabeled') AS primary_model
FROM steps s
LEFT JOIN conv_models cm ON cm.cid = s.cid AND cm.rn = 1
GROUP BY s.cid;

CREATE TABLE daily_rollup AS
SELECT
  source,
  day_key,
  MIN(iso_week) AS iso_week,
  MIN(weekday) AS weekday,
  COUNT(DISTINCT cid) AS convs,
  COUNT(*) AS calls,
  SUM(fresh_in) AS fresh_in,
  SUM(cache_read) AS cache_read,
  SUM(output) AS output,
  SUM(total) AS total,
  SUM(non_cached) AS non_cached,
  SUM(cost_in) AS cost_in,
  SUM(cost_cr) AS cost_cr,
  SUM(cost_out) AS cost_out,
  SUM(priced_tokens) AS priced_tokens
FROM steps
GROUP BY source, day_key
ORDER BY day_key ASC, source ASC;

CREATE TABLE model_rollup AS
SELECT
  source,
  model_name,
  COUNT(DISTINCT cid) AS convs,
  COUNT(*) AS calls,
  SUM(fresh_in) AS fresh_in,
  SUM(cache_read) AS cache_read,
  SUM(output) AS output,
  SUM(total) AS total,
  SUM(non_cached) AS non_cached,
  SUM(cost_in) AS cost_in,
  SUM(cost_cr) AS cost_cr,
  SUM(cost_out) AS cost_out,
  MAX(CASE WHEN is_priced = 1 THEN 1 ELSE 0 END) AS is_priced
FROM steps
WHERE is_labeled = 1 AND model_name <> ''
GROUP BY source, model_name
ORDER BY total DESC, model_name ASC;

CREATE INDEX idx_steps_source_day ON steps (source, day_key);
CREATE INDEX idx_steps_ts_ms ON steps (ts_ms);
`
	if _, err := db.ExecContext(ctx, rollupSQL); err != nil {
		return fmt.Errorf("create rollup tables: %w", err)
	}
	return nil
}

func MaterializeStepsToSQLite(ctx context.Context, steps []types.StepRecord, dbPath string) error {
	_, err := withMaterializedSQLite(ctx, steps, dbPath, func(_ *sql.DB) (struct{}, error) {
		return struct{}{}, nil
	})
	return err
}

func OpenReadonlySQLite(dbPath string) (*sql.DB, error) {
	dsn, err := sqliteDSN(dbPath, "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func QueryDashboardSlice(
	ctx context.Context,
	db *sql.DB,
	sourceFilter string,
	nowUTC time.Time,
	metaCounts MetaCounts,
	pricingCfg types.PricingConfig,
) (types.DashboardSlice, error) {
	return QueryDashboardSliceWindow(ctx, db, sourceFilter, types.WindowAll, nowUTC, metaCounts, pricingCfg)
}

func QueryDashboardSliceWindow(
	ctx context.Context,
	db *sql.DB,
	sourceFilter string,
	window string,
	nowUTC time.Time,
	metaCounts MetaCounts,
	pricingCfg types.PricingConfig,
) (types.DashboardSlice, error) {
	var slice types.DashboardSlice
	normWindow, windowDays, ok := types.ParseWindowFilter(window)
	if !ok {
		return slice, fmt.Errorf("invalid window filter: %q", window)
	}

	var conditions []string
	var filterArgs []any
	if sourceFilter != types.SourceAll {
		conditions = append(conditions, "source = ?")
		filterArgs = append(filterArgs, sourceFilter)
	}
	var cutoffDay time.Time
	var cutoffMs int64
	if windowDays > 0 {
		cutoffDay = types.AddUTCDays(types.StartOfUTCDay(nowUTC.UTC()), -(windowDays - 1))
		cutoffMs = cutoffDay.UnixMilli()
		conditions = append(conditions, "ts_ms >= ?")
		filterArgs = append(filterArgs, cutoffMs)
	}
	whereClause := ""
	whereAnd := "WHERE"
	if len(conditions) > 0 {
		joined := strings.Join(conditions, " AND ")
		whereClause = "WHERE " + joined
		whereAnd = "WHERE " + joined + " AND"
	}

	// Summary aggregate query.
	var (
		grandCalls, convsCount, agyConvs, ocConvs               int64
		grandIn, grandCr, grandOut, grandTotal, grandNc         int64
		grandSubagentTotal                                      int64
		grandCostIn, grandCostCr, grandCostOut, grandCostSaved  float64
		grandPricedTokens                                       int64
		cpCalls, cpIn, cpCr, cpOut                              int64
		labeledTotal, unlabeledTotal, unlabeledCalls            int64
		earliestMs, latestMs, modelLabelStartMs                 sql.NullInt64
	)
	summaryQuery := fmt.Sprintf(`
		SELECT
			COUNT(*),
			COUNT(DISTINCT cid),
			COUNT(DISTINCT CASE WHEN source = 'antigravity' THEN cid END),
			COUNT(DISTINCT CASE WHEN source = 'opencode' THEN cid END),
			COALESCE(SUM(fresh_in), 0),
			COALESCE(SUM(cache_read), 0),
			COALESCE(SUM(output), 0),
			COALESCE(SUM(total), 0),
			COALESCE(SUM(non_cached), 0),
			COALESCE(SUM(CASE WHEN is_subagent = 1 THEN total ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN is_priced = 1 THEN cost_in ELSE 0 END), 0.0),
			COALESCE(SUM(CASE WHEN is_priced = 1 THEN cost_cr ELSE 0 END), 0.0),
			COALESCE(SUM(CASE WHEN is_priced = 1 THEN cost_out ELSE 0 END), 0.0),
			COALESCE(SUM(CASE WHEN is_priced = 1 THEN cost_saved ELSE 0 END), 0.0),
			COALESCE(SUM(CASE WHEN is_priced = 1 THEN priced_tokens ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN is_checkpoint = 1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN is_checkpoint = 1 THEN fresh_in ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN is_checkpoint = 1 THEN cache_read ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN is_checkpoint = 1 THEN output ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN is_labeled = 1 AND model_name <> '' THEN total ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN NOT (is_labeled = 1 AND model_name <> '') THEN total ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN NOT (is_labeled = 1 AND model_name <> '') THEN 1 ELSE 0 END), 0),
			MIN(ts_ms),
			MAX(ts_ms),
			MIN(CASE WHEN is_labeled = 1 AND model_name <> '' THEN ts_ms END)
		FROM steps
		%s
	`, whereClause)
	if err := db.QueryRowContext(ctx, summaryQuery, filterArgs...).Scan(
		&grandCalls, &convsCount, &agyConvs, &ocConvs,
		&grandIn, &grandCr, &grandOut, &grandTotal, &grandNc,
		&grandSubagentTotal,
		&grandCostIn, &grandCostCr, &grandCostOut, &grandCostSaved,
		&grandPricedTokens,
		&cpCalls, &cpIn, &cpCr, &cpOut,
		&labeledTotal, &unlabeledTotal, &unlabeledCalls,
		&earliestMs, &latestMs, &modelLabelStartMs,
	); err != nil {
		return slice, fmt.Errorf("summary query: %w", err)
	}

	var medianTokens float64
	medianQuery := fmt.Sprintf(`
		WITH ordered AS (
			SELECT total,
			       ROW_NUMBER() OVER (ORDER BY total) AS rn,
			       COUNT(*) OVER () AS cnt
			FROM steps
			%s
		)
		SELECT COALESCE(AVG(CAST(total AS REAL)), 0.0)
		FROM ordered
		WHERE rn IN ((cnt + 1) / 2, (cnt + 2) / 2)
	`, whereClause)
	if err := db.QueryRowContext(ctx, medianQuery, filterArgs...).Scan(&medianTokens); err != nil {
		return slice, fmt.Errorf("median query: %w", err)
	}

	// By source.
	bySource := map[string]types.SourceBucketSummary{
		types.SourceAntigravity: {},
		types.SourceOpenCode:    {},
	}
	srcQuery := fmt.Sprintf(`
		SELECT
			source,
			COUNT(DISTINCT cid),
			COUNT(*),
			COALESCE(SUM(fresh_in), 0),
			COALESCE(SUM(cache_read), 0),
			COALESCE(SUM(output), 0),
			COALESCE(SUM(total), 0),
			COALESCE(SUM(non_cached), 0),
			COALESCE(SUM(cost_in + cost_cr + cost_out), 0.0)
		FROM steps
		%s
		GROUP BY source
	`, whereClause)
	srcRows, err := db.QueryContext(ctx, srcQuery, filterArgs...)
	if err != nil {
		return slice, fmt.Errorf("by_source query: %w", err)
	}
	for srcRows.Next() {
		var src string
		var b types.SourceBucketSummary
		if err := srcRows.Scan(&src, &b.Convs, &b.Calls, &b.FreshIn, &b.CacheRead, &b.Output, &b.Total, &b.NonCached, &b.CostUSD); err != nil {
			_ = srcRows.Close()
			return slice, err
		}
		if src != types.SourceAntigravity && src != types.SourceOpenCode {
			continue
		}
		b.CostUSD = types.RoundTo(b.CostUSD, 4)
		if grandTotal > 0 {
			b.SharePct = types.RoundTo(100.0*float64(b.Total)/float64(grandTotal), 2)
		}
		bySource[src] = b
	}
	if err := srcRows.Err(); err != nil {
		_ = srcRows.Close()
		return slice, err
	}
	_ = srcRows.Close()

	// Unpriced models.
	unpricedModels := []types.UnpricedModelInfo{}
	unpricedQuery := fmt.Sprintf(`
		SELECT model_name, COUNT(*), COALESCE(SUM(total), 0)
		FROM steps
		%s is_priced = 0 AND model_name <> ''
		GROUP BY model_name
		ORDER BY SUM(total) DESC, model_name ASC
	`, whereAnd)
	upRows, err := db.QueryContext(ctx, unpricedQuery, filterArgs...)
	if err != nil {
		return slice, fmt.Errorf("unpriced query: %w", err)
	}
	for upRows.Next() {
		var u types.UnpricedModelInfo
		if err := upRows.Scan(&u.Model, &u.Calls, &u.Tokens); err != nil {
			_ = upRows.Close()
			return slice, err
		}
		unpricedModels = append(unpricedModels, u)
	}
	if err := upRows.Err(); err != nil {
		_ = upRows.Close()
		return slice, err
	}
	_ = upRows.Close()

	// Rolling windows.
	nowMs := nowUTC.UTC().UnixMilli()
	rollingFilter := ""
	rollingArgs := []any{nowMs, nowMs}
	if sourceFilter != types.SourceAll {
		rollingFilter = "AND s.source = ?"
		rollingArgs = append(rollingArgs, sourceFilter)
	}
	rollingQuery := fmt.Sprintf(`
		WITH windows(days) AS (VALUES (7), (14), (28), (30))
		SELECT
			w.days,
			COUNT(s.cid),
			COUNT(DISTINCT s.cid),
			COALESCE(SUM(s.fresh_in), 0),
			COALESCE(SUM(s.cache_read), 0),
			COALESCE(SUM(s.output), 0),
			COALESCE(SUM(s.total), 0),
			COALESCE(SUM(s.non_cached), 0),
			COALESCE(SUM(s.cost_in), 0.0),
			COALESCE(SUM(s.cost_cr), 0.0),
			COALESCE(SUM(s.cost_out), 0.0),
			COALESCE(SUM(s.cost_saved), 0.0),
			COALESCE(SUM(s.priced_tokens), 0)
		FROM windows w
		LEFT JOIN steps s
			ON (? - s.ts_ms) >= 0
			AND (? - s.ts_ms) <= (w.days * 86400000)
			%s
		GROUP BY w.days
		ORDER BY w.days ASC
	`, rollingFilter)
	rollRows, err := db.QueryContext(ctx, rollingQuery, rollingArgs...)
	if err != nil {
		return slice, fmt.Errorf("rolling query: %w", err)
	}
	rolling := map[string]types.RollingWindowItem{}
	for rollRows.Next() {
		var (
			days                                             int
			rCalls, rConvs, rIn, rCr, rOut, rTotal, rNc      int64
			rCin, rCcr, rCout, rCsaved                       float64
			rPriced                                          int64
		)
		if err := rollRows.Scan(&days, &rCalls, &rConvs, &rIn, &rCr, &rOut, &rTotal, &rNc, &rCin, &rCcr, &rCout, &rCsaved, &rPriced); err != nil {
			_ = rollRows.Close()
			return slice, err
		}
		scale := 7.0 / float64(days)
		rCtot := rCin + rCcr + rCout
		rolling[strconv.Itoa(days)] = types.RollingWindowItem{
			Days:           days,
			Total:          rTotal,
			FreshIn:        rIn,
			CacheRead:      rCr,
			Output:         rOut,
			NonCached:      rNc,
			Calls:          rCalls,
			Convs:          rConvs,
			TotalWk:        types.RoundInt(float64(rTotal) * scale),
			NonCachedWk:    types.RoundInt(float64(rNc) * scale),
			FreshInWk:      types.RoundInt(float64(rIn) * scale),
			CacheReadWk:    types.RoundInt(float64(rCr) * scale),
			OutputWk:       types.RoundInt(float64(rOut) * scale),
			CallsWk:        types.RoundInt(float64(rCalls) * scale),
			CostUSD:        types.RoundTo(rCtot, 4),
			CostIn:         types.RoundTo(rCin, 4),
			CostCr:         types.RoundTo(rCcr, 4),
			CostOut:        types.RoundTo(rCout, 4),
			CostCacheSaved: types.RoundTo(rCsaved, 4),
			CostWk:         types.RoundTo(rCtot*scale, 4),
			CostInWk:       types.RoundTo(rCin*scale, 4),
			CostCrWk:       types.RoundTo(rCcr*scale, 4),
			CostOutWk:      types.RoundTo(rCout*scale, 4),
			PricedTokens:   rPriced,
			PricedPct:      types.CalcPricedPct(rPriced, rTotal),
		}
	}
	if err := rollRows.Err(); err != nil {
		_ = rollRows.Close()
		return slice, err
	}
	_ = rollRows.Close()

	// Weekly breakdown.
	type weekAgg struct {
		convs, calls, freshIn, cacheRead, output, total, nonCached int64
		subagentTotal, rootTotal, cpCalls, cpTotal                 int64
		costIn, costCr, costOut, costSaved                         float64
		pricedTokens                                               int64
		agyTotal, ocTotal, agyCalls, ocCalls                       int64
		agyCost, ocCost                                            float64
	}
	weekMap := map[string]weekAgg{}
	weeklyQuery := fmt.Sprintf(`
		SELECT
			iso_week,
			COUNT(DISTINCT cid),
			COUNT(*),
			COALESCE(SUM(fresh_in), 0),
			COALESCE(SUM(cache_read), 0),
			COALESCE(SUM(output), 0),
			COALESCE(SUM(total), 0),
			COALESCE(SUM(non_cached), 0),
			COALESCE(SUM(CASE WHEN is_subagent = 1 THEN total ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN is_subagent = 0 THEN total ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN is_checkpoint = 1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN is_checkpoint = 1 THEN total ELSE 0 END), 0),
			COALESCE(SUM(cost_in), 0.0),
			COALESCE(SUM(cost_cr), 0.0),
			COALESCE(SUM(cost_out), 0.0),
			COALESCE(SUM(cost_saved), 0.0),
			COALESCE(SUM(priced_tokens), 0),
			COALESCE(SUM(CASE WHEN source = 'antigravity' THEN total ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN source = 'opencode' THEN total ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN source = 'antigravity' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN source = 'opencode' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN source = 'antigravity' THEN cost_in + cost_cr + cost_out ELSE 0 END), 0.0),
			COALESCE(SUM(CASE WHEN source = 'opencode' THEN cost_in + cost_cr + cost_out ELSE 0 END), 0.0)
		FROM steps
		%s
		GROUP BY iso_week
		ORDER BY iso_week ASC
	`, whereClause)
	wkRows, err := db.QueryContext(ctx, weeklyQuery, filterArgs...)
	if err != nil {
		return slice, fmt.Errorf("weekly query: %w", err)
	}
	for wkRows.Next() {
		var wk string
		var a weekAgg
		if err := wkRows.Scan(
			&wk, &a.convs, &a.calls, &a.freshIn, &a.cacheRead, &a.output, &a.total, &a.nonCached,
			&a.subagentTotal, &a.rootTotal, &a.cpCalls, &a.cpTotal,
			&a.costIn, &a.costCr, &a.costOut, &a.costSaved, &a.pricedTokens,
			&a.agyTotal, &a.ocTotal, &a.agyCalls, &a.ocCalls, &a.agyCost, &a.ocCost,
		); err != nil {
			_ = wkRows.Close()
			return slice, err
		}
		weekMap[wk] = a
	}
	if err := wkRows.Err(); err != nil {
		_ = wkRows.Close()
		return slice, err
	}
	_ = wkRows.Close()

	var earliestDT, latestDT, modelLabelStartDT time.Time
	hasEarliest := earliestMs.Valid
	if hasEarliest {
		earliestDT = time.UnixMilli(earliestMs.Int64).UTC()
	}
	hasLatest := latestMs.Valid
	if hasLatest {
		latestDT = time.UnixMilli(latestMs.Int64).UTC()
	}
	hasModelLabelStart := modelLabelStartMs.Valid
	if hasModelLabelStart {
		modelLabelStartDT = time.UnixMilli(modelLabelStartMs.Int64).UTC()
	}

	var allEarliestMs sql.NullInt64
	if windowDays > 0 {
		allEarliestQuery := "SELECT MIN(ts_ms) FROM steps"
		var allEarliestArgs []any
		if sourceFilter != types.SourceAll {
			allEarliestQuery += " WHERE source = ?"
			allEarliestArgs = []any{sourceFilter}
		}
		if err := db.QueryRowContext(ctx, allEarliestQuery, allEarliestArgs...).Scan(&allEarliestMs); err != nil {
			return slice, fmt.Errorf("all earliest query: %w", err)
		}
	}

	var dailyStart, maWarmupStart time.Time
	if windowDays > 0 && hasEarliest {
		dailyStart = cutoffDay
		maWarmupStart = types.AddUTCDays(dailyStart, -6)
		if allEarliestMs.Valid {
			allEarliestDay := types.StartOfUTCDay(time.UnixMilli(allEarliestMs.Int64).UTC())
			if allEarliestDay.After(dailyStart) {
				dailyStart = allEarliestDay
			}
			maWarmupStart = types.AddUTCDays(dailyStart, -6)
			if allEarliestDay.After(maWarmupStart) {
				maWarmupStart = allEarliestDay
			}
		}
	}

	weekly := []types.WeeklyItem{}
	if hasEarliest {
		endRef := nowUTC.UTC()
		if hasLatest && latestDT.After(endRef) {
			endRef = latestDT
		}
		weekStartRef := earliestDT
		if windowDays > 0 {
			weekStartRef = dailyStart
		}
		curMonday := types.StartOfISOWeekUTC(weekStartRef)
		endMonday := types.StartOfISOWeekUTC(endRef)
		for !curMonday.After(endMonday) {
			parts := types.GetISOWeekParts(curMonday)
			sunDate := types.AddUTCDays(curMonday, 6)
			effStart := curMonday
			var elapsedPct float64
			var isPartial bool
			if windowDays > 0 && cutoffDay.After(curMonday) {
				effStart = cutoffDay
				weekEndBound := types.AddUTCDays(sunDate, 1).UnixMilli()
				if nowMs < weekEndBound {
					weekEndBound = nowMs
				}
				elapsedPct = float64(weekEndBound-effStart.UnixMilli()) / float64(7*86400000) * 100.0
				elapsedPct = math.Min(100, math.Max(0, elapsedPct))
				isPartial = true
			} else {
				elapsedPct = float64(nowMs-curMonday.UnixMilli()) / float64(7*86400000) * 100.0
				elapsedPct = math.Min(100, math.Max(0, elapsedPct))
				isPartial = elapsedPct < 99
			}
			wb := weekMap[parts.Key]
			wCtot := wb.costIn + wb.costCr + wb.costOut
			subShare := 0.0
			if wb.total > 0 {
				subShare = types.RoundTo(100.0*float64(wb.subagentTotal)/float64(wb.total), 2)
			}
			weekly = append(weekly, types.WeeklyItem{
				Week:             parts.Key,
				ShortWeek:        parts.Short,
				StartDate:        types.FormatUTCDay(effStart),
				EndDate:          types.FormatUTCDay(sunDate),
				Label:            types.FormatDateRange(effStart, sunDate),
				ElapsedPct:       types.RoundTo(elapsedPct, 1),
				IsPartial:        isPartial,
				Convs:            wb.convs,
				Calls:            wb.calls,
				Total:            wb.total,
				FreshIn:          wb.freshIn,
				CacheRead:        wb.cacheRead,
				Output:           wb.output,
				NonCached:        wb.nonCached,
				CacheHitPct:      types.CalcCacheHitPct(wb.freshIn, wb.cacheRead),
				RootTotal:        wb.rootTotal,
				SubagentTotal:    wb.subagentTotal,
				SubagentSharePct: subShare,
				CheckpointCalls:  wb.cpCalls,
				CheckpointTotal:  wb.cpTotal,
				CostUSD:          types.RoundTo(wCtot, 4),
				CostIn:           types.RoundTo(wb.costIn, 4),
				CostCr:           types.RoundTo(wb.costCr, 4),
				CostOut:          types.RoundTo(wb.costOut, 4),
				CostCacheSaved:   types.RoundTo(wb.costSaved, 4),
				PricedTokens:     wb.pricedTokens,
				PricedPct:        types.CalcPricedPct(wb.pricedTokens, wb.total),
				AgyTotal:         wb.agyTotal,
				OcTotal:          wb.ocTotal,
				AgyCalls:         wb.agyCalls,
				OcCalls:          wb.ocCalls,
				AgyCostUSD:       types.RoundTo(wb.agyCost, 4),
				OcCostUSD:        types.RoundTo(wb.ocCost, 4),
			})
			curMonday = types.AddUTCDays(curMonday, 7)
		}
	}

	// Daily breakdown.
	type dayAgg struct {
		convs, calls, freshIn, cacheRead, output, total, nonCached, pricedTokens int64
		costIn, costCr, costOut                                                  float64
	}
	dayMap := map[string]dayAgg{}
	dailyWhere := whereClause
	dailyArgs := filterArgs
	skipDailyQuery := false
	if windowDays > 0 {
		if !hasEarliest {
			skipDailyQuery = true
		} else {
			var dConds []string
			dailyArgs = nil
			if sourceFilter != types.SourceAll {
				dConds = append(dConds, "source = ?")
				dailyArgs = append(dailyArgs, sourceFilter)
			}
			dConds = append(dConds, "ts_ms >= ?")
			dailyArgs = append(dailyArgs, maWarmupStart.UnixMilli())
			dailyWhere = "WHERE " + strings.Join(dConds, " AND ")
		}
	}
	if !skipDailyQuery {
		dailyQuery := fmt.Sprintf(`
			SELECT
				day_key,
				COUNT(DISTINCT cid),
				COUNT(*),
				COALESCE(SUM(fresh_in), 0),
				COALESCE(SUM(cache_read), 0),
				COALESCE(SUM(output), 0),
				COALESCE(SUM(total), 0),
				COALESCE(SUM(non_cached), 0),
				COALESCE(SUM(cost_in), 0.0),
				COALESCE(SUM(cost_cr), 0.0),
				COALESCE(SUM(cost_out), 0.0),
				COALESCE(SUM(priced_tokens), 0)
			FROM steps
			%s
			GROUP BY day_key
			ORDER BY day_key ASC
		`, dailyWhere)
		dayRows, err := db.QueryContext(ctx, dailyQuery, dailyArgs...)
		if err != nil {
			return slice, fmt.Errorf("daily query: %w", err)
		}
		for dayRows.Next() {
			var dk string
			var d dayAgg
			if err := dayRows.Scan(
				&dk, &d.convs, &d.calls, &d.freshIn, &d.cacheRead, &d.output, &d.total, &d.nonCached,
				&d.costIn, &d.costCr, &d.costOut, &d.pricedTokens,
			); err != nil {
				_ = dayRows.Close()
				return slice, err
			}
			dayMap[dk] = d
		}
		if err := dayRows.Err(); err != nil {
			_ = dayRows.Close()
			return slice, err
		}
		_ = dayRows.Close()
	}

	daily := []types.DailyItem{}
	if hasEarliest {
		curDay := types.StartOfUTCDay(earliestDT)
		emitFrom := curDay
		if windowDays > 0 {
			curDay = maWarmupStart
			emitFrom = dailyStart
		}
		endRef := nowUTC.UTC()
		if hasLatest && latestDT.After(endRef) {
			endRef = latestDT
		}
		endDayRef := types.StartOfUTCDay(endRef)
		var trailingTot, trailingNc []int64
		var trailingCost []float64
		for !curDay.After(endDayRef) {
			dayKey := types.FormatUTCDay(curDay)
			d := dayMap[dayKey]
			dCtot := d.costIn + d.costCr + d.costOut
			trailingTot = append(trailingTot, d.total)
			trailingNc = append(trailingNc, d.nonCached)
			trailingCost = append(trailingCost, dCtot)
			if !curDay.Before(emitFrom) {
				winStart := len(trailingTot) - 7
				if winStart < 0 {
					winStart = 0
				}
				var sumTot, sumNc int64
				var sumCost float64
				nWin := len(trailingTot) - winStart
				for i := winStart; i < len(trailingTot); i++ {
					sumTot += trailingTot[i]
					sumNc += trailingNc[i]
					sumCost += trailingCost[i]
				}
				daily = append(daily, types.DailyItem{
					Date:         dayKey,
					Label:        types.FormatDayLabel(curDay),
					Week:         types.GetISOWeekParts(curDay).Key,
					Weekday:      types.GetPythonWeekday(curDay),
					Convs:        d.convs,
					Calls:        d.calls,
					Total:        d.total,
					FreshIn:      d.freshIn,
					CacheRead:    d.cacheRead,
					Output:       d.output,
					NonCached:    d.nonCached,
					MA7Total:     types.RoundInt(float64(sumTot) / float64(nWin)),
					MA7NonCached: types.RoundInt(float64(sumNc) / float64(nWin)),
					CostUSD:      types.RoundTo(dCtot, 4),
					CostIn:       types.RoundTo(d.costIn, 4),
					CostCr:       types.RoundTo(d.costCr, 4),
					CostOut:      types.RoundTo(d.costOut, 4),
					MA7Cost:      types.RoundTo(sumCost/float64(nWin), 4),
					PricedTokens: d.pricedTokens,
					PricedPct:    types.CalcPricedPct(d.pricedTokens, d.total),
				})
			}
			curDay = types.AddUTCDays(curDay, 1)
		}
	}

	// Models and distinct sources per model.
	modelSourcesMap := map[string][]string{}
	msQuery := fmt.Sprintf(`
		SELECT DISTINCT model_name, source
		FROM steps
		%s is_labeled = 1 AND model_name <> ''
		ORDER BY model_name ASC, source ASC
	`, whereAnd)
	msRows, err := db.QueryContext(ctx, msQuery, filterArgs...)
	if err != nil {
		return slice, fmt.Errorf("model sources query: %w", err)
	}
	for msRows.Next() {
		var modelName, src string
		if err := msRows.Scan(&modelName, &src); err != nil {
			_ = msRows.Close()
			return slice, err
		}
		modelSourcesMap[modelName] = append(modelSourcesMap[modelName], src)
	}
	if err := msRows.Err(); err != nil {
		_ = msRows.Close()
		return slice, err
	}
	_ = msRows.Close()

	type rawModelRow struct {
		model                                                      string
		convs, calls, freshIn, cacheRead, output, total, nonCached int64
		costIn, costCr, costOut                                    float64
		isPriced                                                   int
	}
	var rawModels []rawModelRow
	modelQuery := fmt.Sprintf(`
		SELECT
			model_name,
			COUNT(DISTINCT cid),
			COUNT(*),
			COALESCE(SUM(fresh_in), 0),
			COALESCE(SUM(cache_read), 0),
			COALESCE(SUM(output), 0),
			COALESCE(SUM(total), 0),
			COALESCE(SUM(non_cached), 0),
			COALESCE(SUM(CASE WHEN is_priced = 1 THEN cost_in ELSE 0 END), 0.0),
			COALESCE(SUM(CASE WHEN is_priced = 1 THEN cost_cr ELSE 0 END), 0.0),
			COALESCE(SUM(CASE WHEN is_priced = 1 THEN cost_out ELSE 0 END), 0.0),
			MAX(CASE WHEN is_priced = 1 THEN 1 ELSE 0 END)
		FROM steps
		%s is_labeled = 1 AND model_name <> ''
		GROUP BY model_name
		ORDER BY SUM(total) DESC, model_name ASC
	`, whereAnd)
	mRows, err := db.QueryContext(ctx, modelQuery, filterArgs...)
	if err != nil {
		return slice, fmt.Errorf("models query: %w", err)
	}
	var labeledNonCached, labeledOutput int64
	var pricedCostTotal float64
	for mRows.Next() {
		var r rawModelRow
		if err := mRows.Scan(
			&r.model, &r.convs, &r.calls, &r.freshIn, &r.cacheRead, &r.output, &r.total, &r.nonCached,
			&r.costIn, &r.costCr, &r.costOut, &r.isPriced,
		); err != nil {
			_ = mRows.Close()
			return slice, err
		}
		labeledNonCached += r.nonCached
		labeledOutput += r.output
		pricedCostTotal += r.costIn + r.costCr + r.costOut
		rawModels = append(rawModels, r)
	}
	if err := mRows.Err(); err != nil {
		_ = mRows.Close()
		return slice, err
	}
	_ = mRows.Close()

	modelItems := make([]types.ModelItem, 0, len(rawModels))
	for _, r := range rawModels {
		mCtot := r.costIn + r.costCr + r.costOut
		srcs := modelSourcesMap[r.model]
		if srcs == nil {
			srcs = []string{}
		}
		sort.Strings(srcs)
		sharePct, ncSharePct, outSharePct, costSharePct := 0.0, 0.0, 0.0, 0.0
		if labeledTotal > 0 {
			sharePct = types.RoundTo(100.0*float64(r.total)/float64(labeledTotal), 2)
		}
		if labeledNonCached > 0 {
			ncSharePct = types.RoundTo(100.0*float64(r.nonCached)/float64(labeledNonCached), 2)
		}
		if labeledOutput > 0 {
			outSharePct = types.RoundTo(100.0*float64(r.output)/float64(labeledOutput), 2)
		}
		if pricedCostTotal > 0 {
			costSharePct = types.RoundTo(100.0*mCtot/pricedCostTotal, 2)
		}
		modelItems = append(modelItems, types.ModelItem{
			Model:             r.model,
			Sources:           srcs,
			Convs:             r.convs,
			Calls:             r.calls,
			Total:             r.total,
			FreshIn:           r.freshIn,
			CacheRead:         r.cacheRead,
			Output:            r.output,
			NonCached:         r.nonCached,
			CacheHitPct:       types.CalcCacheHitPct(r.freshIn, r.cacheRead),
			SharePct:          sharePct,
			NonCachedSharePct: ncSharePct,
			OutputSharePct:    outSharePct,
			CostUSD:           types.RoundTo(mCtot, 4),
			CostIn:            types.RoundTo(r.costIn, 4),
			CostCr:            types.RoundTo(r.costCr, 4),
			CostOut:           types.RoundTo(r.costOut, 4),
			CostSharePct:      costSharePct,
			IsPriced:          r.isPriced != 0,
		})
	}

	// Heatmap 7x24.
	heatmap := types.HeatmapSection{
		Total:     make([][]int64, 7),
		NonCached: make([][]int64, 7),
		Calls:     make([][]int64, 7),
		Cost:      make([][]float64, 7),
	}
	for wd := 0; wd < 7; wd++ {
		heatmap.Total[wd] = make([]int64, 24)
		heatmap.NonCached[wd] = make([]int64, 24)
		heatmap.Calls[wd] = make([]int64, 24)
		heatmap.Cost[wd] = make([]float64, 24)
	}
	heatQuery := fmt.Sprintf(`
		SELECT
			weekday,
			hour,
			COALESCE(SUM(total), 0),
			COALESCE(SUM(non_cached), 0),
			COUNT(*),
			COALESCE(SUM(cost_in + cost_cr + cost_out), 0.0)
		FROM steps
		%s
		GROUP BY weekday, hour
	`, whereClause)
	hRows, err := db.QueryContext(ctx, heatQuery, filterArgs...)
	if err != nil {
		return slice, fmt.Errorf("heatmap query: %w", err)
	}
	for hRows.Next() {
		var wd, hr int
		var tot, nc, calls int64
		var cost float64
		if err := hRows.Scan(&wd, &hr, &tot, &nc, &calls, &cost); err != nil {
			_ = hRows.Close()
			return slice, err
		}
		if wd < 0 || wd > 6 || hr < 0 || hr > 23 {
			continue
		}
		heatmap.Total[wd][hr] = tot
		heatmap.NonCached[wd][hr] = nc
		heatmap.Calls[wd][hr] = calls
		heatmap.Cost[wd][hr] = types.RoundTo(cost, 4)
	}
	if err := hRows.Err(); err != nil {
		_ = hRows.Close()
		return slice, err
	}
	_ = hRows.Close()

	// Top conversations (union of top 30 by tokens and top 15 by cost).
	var topQuery string
	var topArgs []any
	if windowDays == 0 {
		if len(filterArgs) > 0 {
			topArgs = append(topArgs, filterArgs[0], filterArgs[0])
		}
		topQuery = fmt.Sprintf(`
			WITH by_tok AS (
				SELECT cid FROM conversations %s ORDER BY total DESC, cid ASC LIMIT 30
			),
			by_cost AS (
				SELECT cid FROM conversations %s ORDER BY cost_usd DESC, cid ASC LIMIT 15
			),
			picked AS (
				SELECT cid FROM by_tok
				UNION
				SELECT cid FROM by_cost
			)
			SELECT
				c.cid, c.source, c.display_id, c.title, c.depth, c.first_date, c.last_date,
				c.calls, c.fresh_in, c.cache_read, c.output, c.total, c.non_cached,
				c.cost_in, c.cost_cr, c.cost_out, c.cost_usd, c.priced_tokens, c.primary_model
			FROM conversations c
			JOIN picked p ON p.cid = c.cid
			ORDER BY c.total DESC, c.cid ASC
		`, whereClause, whereClause)
	} else {
		topArgs = filterArgs
		topQuery = fmt.Sprintf(`
			WITH filtered_steps AS (
				SELECT * FROM steps %s
			),
			conv_models AS (
				SELECT
					cid,
					model_name,
					SUM(total) AS model_total,
					ROW_NUMBER() OVER (PARTITION BY cid ORDER BY SUM(total) DESC, model_name ASC) AS rn
				FROM filtered_steps
				WHERE model_name <> ''
				GROUP BY cid, model_name
			),
			window_convs AS (
				SELECT
					s.cid AS cid,
					MIN(s.source) AS source,
					MIN(s.display_id) AS display_id,
					MIN(s.title) AS title,
					MAX(s.depth) AS depth,
					MIN(s.day_key) AS first_date,
					MAX(s.day_key) AS last_date,
					COUNT(*) AS calls,
					SUM(s.fresh_in) AS fresh_in,
					SUM(s.cache_read) AS cache_read,
					SUM(s.output) AS output,
					SUM(s.total) AS total,
					SUM(s.non_cached) AS non_cached,
					SUM(s.cost_in) AS cost_in,
					SUM(s.cost_cr) AS cost_cr,
					SUM(s.cost_out) AS cost_out,
					SUM(s.cost_in + s.cost_cr + s.cost_out) AS cost_usd,
					SUM(s.priced_tokens) AS priced_tokens,
					COALESCE(MIN(cm.model_name), 'Unlabeled') AS primary_model
				FROM filtered_steps s
				LEFT JOIN conv_models cm ON cm.cid = s.cid AND cm.rn = 1
				GROUP BY s.cid
			),
			by_tok AS (
				SELECT cid FROM window_convs ORDER BY total DESC, cid ASC LIMIT 30
			),
			by_cost AS (
				SELECT cid FROM window_convs ORDER BY cost_usd DESC, cid ASC LIMIT 15
			),
			picked AS (
				SELECT cid FROM by_tok
				UNION
				SELECT cid FROM by_cost
			)
			SELECT
				c.cid, c.source, c.display_id, c.title, c.depth, c.first_date, c.last_date,
				c.calls, c.fresh_in, c.cache_read, c.output, c.total, c.non_cached,
				c.cost_in, c.cost_cr, c.cost_out, c.cost_usd, c.priced_tokens, c.primary_model
			FROM window_convs c
			JOIN picked p ON p.cid = c.cid
			ORDER BY c.total DESC, c.cid ASC
		`, whereClause)
	}
	tRows, err := db.QueryContext(ctx, topQuery, topArgs...)
	if err != nil {
		return slice, fmt.Errorf("top_conversations query: %w", err)
	}
	topConvs := []types.TopConversationItem{}
	for tRows.Next() {
		var (
			cid, displayID string
			tc             types.TopConversationItem
		)
		if err := tRows.Scan(
			&cid, &tc.Source, &displayID, &tc.Title, &tc.Depth, &tc.FirstDate, &tc.LastDate,
			&tc.Calls, &tc.FreshIn, &tc.CacheRead, &tc.Output, &tc.Total, &tc.NonCached,
			&tc.CostIn, &tc.CostCr, &tc.CostOut, &tc.CostUSD, &tc.PricedTokens, &tc.PrimaryModel,
		); err != nil {
			_ = tRows.Close()
			return slice, err
		}
		if displayID != "" {
			tc.ID = displayID
		} else if len(cid) > 8 {
			tc.ID = cid[:8]
		} else {
			tc.ID = cid
		}
		if tc.PrimaryModel == "" {
			tc.PrimaryModel = "Unlabeled"
		}
		tc.CacheHitPct = types.CalcCacheHitPct(tc.FreshIn, tc.CacheRead)
		tc.CostUSD = types.RoundTo(tc.CostUSD, 4)
		tc.CostIn = types.RoundTo(tc.CostIn, 4)
		tc.CostCr = types.RoundTo(tc.CostCr, 4)
		tc.CostOut = types.RoundTo(tc.CostOut, 4)
		tc.PricedPct = types.CalcPricedPct(tc.PricedTokens, tc.Total)
		topConvs = append(topConvs, tc)
	}
	if err := tRows.Err(); err != nil {
		_ = tRows.Close()
		return slice, err
	}
	_ = tRows.Close()

	grandCostTotal := grandCostIn + grandCostCr + grandCostOut
	subSharePct := 0.0
	if grandTotal > 0 {
		subSharePct = types.RoundTo(100.0*float64(grandSubagentTotal)/float64(grandTotal), 2)
	}
	avgTokensPerCall := int64(0)
	medianTokensPerCall := int64(0)
	if grandCalls > 0 {
		avgTokensPerCall = types.RoundInt(float64(grandTotal) / float64(grandCalls))
		medianTokensPerCall = types.RoundInt(medianTokens)
	}
	avgCallsPerConv := 0.0
	if convsCount > 0 {
		avgCallsPerConv = types.RoundTo(float64(grandCalls)/float64(convsCount), 1)
	}

	earliestStr := ""
	if hasEarliest {
		earliestStr = types.FormatUTCISOSeconds(earliestDT)
	}
	latestStr := ""
	if hasLatest {
		latestStr = types.FormatUTCISOSeconds(latestDT)
	}
	modelLabelStartStr := ""
	if hasModelLabelStart {
		modelLabelStartStr = types.FormatUTCISOSeconds(modelLabelStartDT)
	}

	pending := make([]types.LedgerPendingUpdate, len(pricingCfg.LedgerPending))
	copy(pending, pricingCfg.LedgerPending)
	anomalies := make([]string, len(pricingCfg.LedgerAnomalies))
	copy(anomalies, pricingCfg.LedgerAnomalies)

	return types.DashboardSlice{
		Meta: types.DashboardMeta{
			Source:                        sourceFilter,
			Window:                        normWindow,
			GeneratedAtUTC:                types.FormatUTCISOSeconds(nowUTC),
			EarliestUTC:                   earliestStr,
			LatestUTC:                     latestStr,
			ConversationsCount:            convsCount,
			AntigravityConversationsCount: agyConvs,
			OpenCodeSessionsCount:         ocConvs,
			TranscriptFilesCount:          metaCounts.TranscriptFilesCount,
			OpenCodeSessionsScanned:       metaCounts.OpenCodeSessionsScanned,
			OpenCodeDBPresent:             metaCounts.OpenCodeDBPresent,
			BadLines:                      metaCounts.BadLines,
			ModelLabelStartUTC:            modelLabelStartStr,
			PricingFile:                   pricingCfg.Path,
			PricingLedgerFile:             pricingCfg.LedgerPath,
			LedgerLastCheckedUTC:          pricingCfg.LedgerLastCheckedUTC,
			LedgerPendingUpdates:          pending,
			LedgerAnomalies:               anomalies,
			UnpricedModels:                unpricedModels,
		},
		Summary: types.DashboardSummary{
			Total:               grandTotal,
			FreshIn:             grandIn,
			CacheRead:           grandCr,
			Output:              grandOut,
			NonCached:           grandNc,
			Calls:               grandCalls,
			CacheHitPct:         types.CalcCacheHitPct(grandIn, grandCr),
			SubagentSharePct:    subSharePct,
			AvgTokensPerCall:    avgTokensPerCall,
			MedianTokensPerCall: medianTokensPerCall,
			AvgCallsPerConv:     avgCallsPerConv,
			CostUSD:             types.RoundTo(grandCostTotal, 4),
			CostIn:              types.RoundTo(grandCostIn, 4),
			CostCr:              types.RoundTo(grandCostCr, 4),
			CostOut:             types.RoundTo(grandCostOut, 4),
			CostCacheSaved:      types.RoundTo(grandCostSaved, 4),
			PricedTokens:        grandPricedTokens,
			PricedPct:           types.CalcPricedPct(grandPricedTokens, grandTotal),
			BySource:            bySource,
			Checkpoint: types.CheckpointSummary{
				Calls:     cpCalls,
				Total:     cpIn + cpCr + cpOut,
				FreshIn:   cpIn,
				CacheRead: cpCr,
				Output:    cpOut,
			},
		},
		Rolling: rolling,
		Weekly:  weekly,
		Daily:   daily,
		Models: types.ModelsSection{
			LabeledTotal:    labeledTotal,
			UnlabeledTotal:  unlabeledTotal,
			UnlabeledCalls:  unlabeledCalls,
			LabeledSinceUTC: modelLabelStartStr,
			PricedCostTotal: types.RoundTo(pricedCostTotal, 4),
			Items:           modelItems,
		},
		Heatmap:          heatmap,
		TopConversations: topConvs,
	}, nil
}

type WindowQueryMetadata struct {
	NowUTC       time.Time
	AllMeta      types.DashboardMeta
	AgyMeta      types.DashboardMeta
	OpenCodeMeta types.DashboardMeta
}

func metaToCounts(m types.DashboardMeta) MetaCounts {
	return MetaCounts{
		TranscriptFilesCount:    m.TranscriptFilesCount,
		OpenCodeSessionsScanned: m.OpenCodeSessionsScanned,
		OpenCodeDBPresent:       m.OpenCodeDBPresent,
		BadLines:                m.BadLines,
	}
}

func metaToPricingConfig(m types.DashboardMeta) types.PricingConfig {
	pending := make([]types.LedgerPendingUpdate, len(m.LedgerPendingUpdates))
	copy(pending, m.LedgerPendingUpdates)
	anomalies := make([]string, len(m.LedgerAnomalies))
	copy(anomalies, m.LedgerAnomalies)
	return types.PricingConfig{
		Path:                 m.PricingFile,
		LedgerPath:           m.PricingLedgerFile,
		LedgerLastCheckedUTC: m.LedgerLastCheckedUTC,
		LedgerPending:        pending,
		LedgerAnomalies:      anomalies,
	}
}

func QueryDashboardPayloadFromDB(
	ctx context.Context,
	dbPath string,
	window string,
	meta WindowQueryMetadata,
) (types.DashboardPayload, error) {
	var zero types.DashboardPayload
	normWindow, _, ok := types.ParseWindowFilter(window)
	if !ok {
		return zero, fmt.Errorf("invalid window filter: %q", window)
	}

	nowUTC := meta.NowUTC.UTC()
	if meta.NowUTC.IsZero() {
		if parsed, err := time.Parse(time.RFC3339, meta.AllMeta.GeneratedAtUTC); err == nil {
			nowUTC = parsed.UTC()
		} else {
			nowUTC = time.Now().UTC()
		}
	}

	db, err := OpenReadonlySQLite(dbPath)
	if err != nil {
		return zero, err
	}
	defer db.Close()

	allSlice, err := QueryDashboardSliceWindow(ctx, db, types.SourceAll, normWindow, nowUTC, metaToCounts(meta.AllMeta), metaToPricingConfig(meta.AllMeta))
	if err != nil {
		return zero, err
	}
	agySlice, err := QueryDashboardSliceWindow(ctx, db, types.SourceAntigravity, normWindow, nowUTC, metaToCounts(meta.AgyMeta), metaToPricingConfig(meta.AgyMeta))
	if err != nil {
		return zero, err
	}
	ocSlice, err := QueryDashboardSliceWindow(ctx, db, types.SourceOpenCode, normWindow, nowUTC, metaToCounts(meta.OpenCodeMeta), metaToPricingConfig(meta.OpenCodeMeta))
	if err != nil {
		return zero, err
	}

	return types.DashboardPayload{
		DashboardSlice: allSlice,
		Sources: map[string]types.DashboardSlice{
			types.SourceAntigravity: agySlice,
			types.SourceOpenCode:    ocSlice,
		},
	}, nil
}

type CollectTelemetryOptions struct {
	AntigravityDir string
	OpenCodeDBPath string
	PricingPath    string
	LedgerPath     string
	DBPath         string
	CheckUpstream  bool
	Quiet          bool
	Now            time.Time
}

func CollectDashboardPayload(ctx context.Context, opts CollectTelemetryOptions) (types.DashboardPayload, error) {
	var zero types.DashboardPayload
	pricingCfg, err := pricing.LoadPricing(ctx, opts.PricingPath, opts.LedgerPath, pricing.RefreshLedgerOptions{
		CheckUpstream: opts.CheckUpstream,
		Now:           opts.Now,
	})
	if err != nil {
		return zero, err
	}

	agyResult := loaders.LoadAntigravitySteps(opts.AntigravityDir, pricingCfg, opts.Quiet)
	ocResult, err := loaders.LoadOpencodeSteps(opts.OpenCodeDBPath, pricingCfg)
	if err != nil {
		return zero, fmt.Errorf("load opencode steps: %w", err)
	}
	allSteps := make([]types.StepRecord, 0, len(agyResult.Steps)+len(ocResult.Steps))
	allSteps = append(allSteps, agyResult.Steps...)
	allSteps = append(allSteps, ocResult.Steps...)

	nowUTC := opts.Now.UTC()
	if opts.Now.IsZero() {
		nowUTC = time.Now().UTC()
	}

	ocPresent := false
	if opts.OpenCodeDBPath != "" {
		_, statErr := os.Stat(opts.OpenCodeDBPath)
		ocPresent = statErr == nil
	}

	allCounts := MetaCounts{
		TranscriptFilesCount:    agyResult.ScannedCount,
		OpenCodeSessionsScanned: ocResult.ScannedCount,
		OpenCodeDBPresent:       ocPresent,
		BadLines:                agyResult.BadLines + ocResult.BadLines,
	}
	agyCounts := MetaCounts{
		TranscriptFilesCount:    agyResult.ScannedCount,
		OpenCodeSessionsScanned: 0,
		OpenCodeDBPresent:       ocPresent,
		BadLines:                agyResult.BadLines,
	}
	ocCounts := MetaCounts{
		TranscriptFilesCount:    0,
		OpenCodeSessionsScanned: ocResult.ScannedCount,
		OpenCodeDBPresent:       ocPresent,
		BadLines:                ocResult.BadLines,
	}

	type trio struct {
		all types.DashboardSlice
		agy types.DashboardSlice
		oc  types.DashboardSlice
	}
	res, err := withMaterializedSQLite(ctx, allSteps, opts.DBPath, func(db *sql.DB) (trio, error) {
		var t trio
		var qErr error
		t.all, qErr = QueryDashboardSlice(ctx, db, types.SourceAll, nowUTC, allCounts, pricingCfg)
		if qErr != nil {
			return t, qErr
		}
		t.agy, qErr = QueryDashboardSlice(ctx, db, types.SourceAntigravity, nowUTC, agyCounts, pricingCfg)
		if qErr != nil {
			return t, qErr
		}
		t.oc, qErr = QueryDashboardSlice(ctx, db, types.SourceOpenCode, nowUTC, ocCounts, pricingCfg)
		if qErr != nil {
			return t, qErr
		}
		return t, nil
	})
	if err != nil {
		return zero, err
	}

	return types.DashboardPayload{
		DashboardSlice: res.all,
		Sources: map[string]types.DashboardSlice{
			types.SourceAntigravity: res.agy,
			types.SourceOpenCode:    res.oc,
		},
	}, nil
}
