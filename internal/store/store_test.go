package store

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/samuel-adekunle/token-usage/internal/pricing"
	"github.com/samuel-adekunle/token-usage/internal/types"
)

func testPricing(t *testing.T) types.PricingConfig {
	t.Helper()
	p, _ := filepath.Abs(filepath.Join("..", "..", "data", "pricing.json"))
	cfg, err := pricing.LoadPricing(context.Background(), p, "", pricing.RefreshLedgerOptions{CheckUpstream: false})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestISO53WeekHandling(t *testing.T) {
	cases := []struct {
		day  string
		want string
	}{
		{"2020-12-31", "2020-W53"},
		{"2021-01-01", "2020-W53"},
		{"2026-12-20", "2026-W51"},
		{"2026-12-31", "2026-W53"},
		{"2027-01-01", "2026-W53"},
		{"2027-01-04", "2027-W01"},
	}
	for _, tc := range cases {
		dt, err := time.Parse("2006-01-02", tc.day)
		if err != nil {
			t.Fatal(err)
		}
		if got := types.GetISOWeekParts(dt).Key; got != tc.want {
			t.Fatalf("%s -> %q, want %q", tc.day, got, tc.want)
		}
	}
}

func TestStoreMaterializationAndRollups(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "telemetry.db")
	// Seed stale DuckDB files to verify cleanup when writing telemetry.db.
	_ = os.WriteFile(filepath.Join(tmp, "telemetry.duckdb"), []byte("stale"), 0o644)
	_ = os.WriteFile(filepath.Join(tmp, "telemetry.duckdb.wal"), []byte("stale"), 0o644)

	pricingCfg := testPricing(t)
	steps := []types.StepRecord{
		{
			Source: "antigravity", CID: "conv-1", DisplayID: "conv-1",
			TsMs:  time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC).UnixMilli(),
			TsISO: "2026-12-18T10:00:00Z", DayKey: "2026-12-18", ISOWeek: "2026-W51",
			Weekday: 4, Hour: 10, FreshIn: 1000, CacheRead: 9000, Output: 500,
			Total: 10500, NonCached: 1500, Depth: 0, Title: "Test Conv",
			IsLabeled: true, ModelName: "gemini-4-neon-high",
			CostIn: 0.003, CostCr: 0.00135, CostOut: 0.0075, CostSaved: 0.02565,
			PricedTokens: 10500, IsPriced: true,
		},
		{
			Source: "opencode", CID: "oc:sess-1", DisplayID: "sess-1",
			TsMs:  time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC).UnixMilli(),
			TsISO: "2026-12-20T14:00:00Z", DayKey: "2026-12-20", ISOWeek: "2026-W51",
			Weekday: 6, Hour: 14, FreshIn: 2000, CacheRead: 8000, Output: 1000,
			Total: 11000, NonCached: 3000, IsSubagent: true, Depth: 1, Title: "OC Subagent",
			IsLabeled: true, ModelName: "opencode/hy4-flash-free",
			CostIn: 0.00014, CostCr: 0.000024, CostOut: 0.000281, CostSaved: 0.000536,
			PricedTokens: 11000, IsPriced: true,
		},
	}

	ctx := context.Background()
	if err := MaterializeStepsToSQLite(ctx, steps, dbPath); err != nil {
		t.Fatalf("MaterializeStepsToSQLite: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "telemetry.duckdb")); !os.IsNotExist(err) {
		t.Fatal("expected stale telemetry.duckdb to be removed")
	}
	if _, err := os.Stat(filepath.Join(tmp, "telemetry.duckdb.wal")); !os.IsNotExist(err) {
		t.Fatal("expected stale telemetry.duckdb.wal to be removed")
	}

	db, err := OpenReadonlySQLite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	rows, err := db.Query("SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	_ = rows.Close()
	wantTables := []string{"conversations", "daily_rollup", "model_rollup", "steps"}
	if !reflect.DeepEqual(tables, wantTables) {
		t.Fatalf("tables = %v, want %v", tables, wantTables)
	}

	nowUTC := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	counts := MetaCounts{
		TranscriptFilesCount:    1,
		OpenCodeSessionsScanned: 1,
		OpenCodeDBPresent:       true,
	}
	slice, err := QueryDashboardSlice(ctx, db, types.SourceAll, nowUTC, counts, pricingCfg)
	if err != nil {
		t.Fatal(err)
	}
	if slice.Meta.ConversationsCount != 2 || slice.Summary.Calls != 2 || slice.Summary.Total != 21500 {
		t.Fatalf("unexpected slice summary: %+v", slice.Summary)
	}
	if slice.Summary.MedianTokensPerCall != 10750 {
		t.Fatalf("median = %d, want 10750", slice.Summary.MedianTokensPerCall)
	}
	if len(slice.Daily) != 3 || slice.Daily[1].Calls != 0 {
		t.Fatalf("unexpected gap-filled daily: %+v", slice.Daily)
	}
	if slice.Heatmap.Calls[4][10] != 1 || slice.Heatmap.Calls[6][14] != 1 {
		t.Fatalf("unexpected heatmap calls")
	}
	if slice.Summary.BySource[types.SourceAntigravity].Total != 10500 || slice.Summary.BySource[types.SourceOpenCode].Total != 11000 {
		t.Fatalf("unexpected by_source: %+v", slice.Summary.BySource)
	}

	ocSlice, err := QueryDashboardSlice(ctx, db, types.SourceOpenCode, nowUTC, counts, pricingCfg)
	if err != nil {
		t.Fatal(err)
	}
	if ocSlice.Summary.Calls != 1 || ocSlice.Summary.Total != 11000 || ocSlice.Summary.MedianTokensPerCall != 11000 {
		t.Fatalf("unexpected oc slice: %+v", ocSlice.Summary)
	}
}

func TestEmptyStoreAndFixedNowUTC(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "empty.db")
	pricingCfg := testPricing(t)
	ctx := context.Background()

	if err := MaterializeStepsToSQLite(ctx, nil, dbPath); err != nil {
		t.Fatal(err)
	}
	db, err := OpenReadonlySQLite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	slice, err := QueryDashboardSlice(ctx, db, types.SourceAll, time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC), MetaCounts{}, pricingCfg)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if slice.Summary.Calls != 0 || len(slice.Weekly) != 0 || len(slice.Daily) != 0 || len(slice.TopConversations) != 0 {
		t.Fatalf("unexpected empty slice: %+v", slice)
	}

	agyDir := filepath.Join(tmp, "agy")
	logDir := filepath.Join(agyDir, "brain", "conv-future", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-18T10:00:00Z","model":"gemini-4-neon-high","input_tokens":1000,"cache_read_tokens":0,"output_tokens":500}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2099-01-01T00:00:00Z","model":"gemini-4-neon-high","input_tokens":100,"cache_read_tokens":0,"output_tokens":50}`,
	}, "\n")
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(transcript), 0o644); err != nil {
		t.Fatal(err)
	}

	futureDB := filepath.Join(tmp, "future.db")
	pricingPath, _ := filepath.Abs(filepath.Join("..", "..", "data", "pricing.json"))
	fixedNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	payload, err := CollectDashboardPayload(ctx, CollectTelemetryOptions{
		AntigravityDir: agyDir,
		PricingPath:    pricingPath,
		DBPath:         futureDB,
		CheckUpstream:  false,
		Quiet:          true,
		Now:            fixedNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if payload.Meta.GeneratedAtUTC != "2026-12-20T12:00:00Z" || payload.Rolling["7"].Total != 1500 {
		t.Fatalf("unexpected fixed nowUtc payload: gen=%s rolling7=%d", payload.Meta.GeneratedAtUTC, payload.Rolling["7"].Total)
	}

	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, "-wal") || strings.HasSuffix(name, "-shm") || strings.HasSuffix(name, "-journal") || strings.HasPrefix(name, ".telemetry.") {
			t.Fatalf("leftover temp/WAL file: %s", name)
		}
	}
}

func TestWindowedQueries(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "windowed.db")
	pricingCfg := testPricing(t)
	nowUTC := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC) // Sunday 2026-W51

	makeStep := func(src, cid, model string, dayOffset int, total int64, cost float64) types.StepRecord {
		day := types.AddUTCDays(types.StartOfUTCDay(nowUTC), -dayOffset)
		ts := day.Add(10 * time.Hour)
		return types.StepRecord{
			Source: src, CID: cid, DisplayID: cid,
			TsMs: ts.UnixMilli(), TsISO: types.FormatUTCISOSeconds(ts),
			DayKey: types.FormatUTCDay(day), ISOWeek: types.GetISOWeekParts(day).Key,
			Weekday: types.GetPythonWeekday(day), Hour: 10,
			FreshIn: total, Total: total, NonCached: total,
			Title: cid, IsLabeled: true, ModelName: model,
			CostIn: cost, PricedTokens: total, IsPriced: true,
		}
	}

	steps := []types.StepRecord{
		makeStep(types.SourceAntigravity, "c-120", "model-old", 120, 1000, 1.0),
		makeStep(types.SourceAntigravity, "c-45", "model-mid", 45, 2000, 2.0),
		makeStep(types.SourceOpenCode, "c-10", "model-warm", 10, 7000, 7.0),
		makeStep(types.SourceAntigravity, "c-2", "model-recent", 2, 3000, 3.0),
		makeStep(types.SourceOpenCode, "c-0", "model-today", 0, 4000, 4.0),
	}

	ctx := context.Background()
	if err := MaterializeStepsToSQLite(ctx, steps, dbPath); err != nil {
		t.Fatal(err)
	}
	db, err := OpenReadonlySQLite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	counts := MetaCounts{TranscriptFilesCount: 3, OpenCodeSessionsScanned: 2, OpenCodeDBPresent: true}
	s7, err := QueryDashboardSliceWindow(ctx, db, types.SourceAll, types.Window7d, nowUTC, counts, pricingCfg)
	if err != nil {
		t.Fatal(err)
	}
	s30, err := QueryDashboardSliceWindow(ctx, db, types.SourceAll, types.Window30d, nowUTC, counts, pricingCfg)
	if err != nil {
		t.Fatal(err)
	}
	s90, err := QueryDashboardSliceWindow(ctx, db, types.SourceAll, types.Window90d, nowUTC, counts, pricingCfg)
	if err != nil {
		t.Fatal(err)
	}
	sAll, err := QueryDashboardSliceWindow(ctx, db, types.SourceAll, types.WindowAll, nowUTC, counts, pricingCfg)
	if err != nil {
		t.Fatal(err)
	}

	if s7.Summary.Total != 7000 || s30.Summary.Total != 14000 || s90.Summary.Total != 16000 || sAll.Summary.Total != 17000 {
		t.Fatalf("totals mismatch: 7d=%d 30d=%d 90d=%d all=%d", s7.Summary.Total, s30.Summary.Total, s90.Summary.Total, sAll.Summary.Total)
	}
	if s7.Meta.Window != "7d" || s30.Meta.Window != "30d" || s90.Meta.Window != "90d" || sAll.Meta.Window != "all" {
		t.Fatalf("window metadata mismatch: %q %q %q %q", s7.Meta.Window, s30.Meta.Window, s90.Meta.Window, sAll.Meta.Window)
	}

	// Rolling 28d stays unclipped across all window selections.
	wantR28 := sAll.Rolling["28"].Total
	if s7.Rolling["28"].Total != wantR28 || s30.Rolling["28"].Total != wantR28 || s90.Rolling["28"].Total != wantR28 {
		t.Fatalf("rolling 28d clipped: 7d=%d 30d=%d 90d=%d all=%d",
			s7.Rolling["28"].Total, s30.Rolling["28"].Total, s90.Rolling["28"].Total, wantR28)
	}

	// 7d daily series has exact 7 days and day-1 MA7 includes the 10d-ago warm-up step (7000 / 7 = 1000).
	if len(s7.Daily) != 7 {
		t.Fatalf("len(s7.Daily) = %d, want 7", len(s7.Daily))
	}
	if s7.Daily[0].Date != "2026-12-14" || s7.Daily[0].MA7Total != 1000 {
		t.Fatalf("unexpected 7d day-0: date=%s ma7=%d (want 2026-12-14 / 1000)", s7.Daily[0].Date, s7.Daily[0].MA7Total)
	}

	// Models, heatmap, and top conversations are scoped to the window.
	if len(s7.Models.Items) != 2 || len(s7.TopConversations) != 2 {
		t.Fatalf("expected 2 models and 2 top convs in 7d, got models=%d convs=%d", len(s7.Models.Items), len(s7.TopConversations))
	}
	if s7.Heatmap.Calls[4][10] != 1 || s7.Heatmap.Calls[6][10] != 1 {
		t.Fatalf("unexpected 7d heatmap calls: fri=%d sun=%d", s7.Heatmap.Calls[4][10], s7.Heatmap.Calls[6][10])
	}

	// Leading mid-week cutoff (30d ending Sun 2026-12-20 starts Sat 2026-11-21) clips Weekly[0].
	if len(s30.Weekly) == 0 || !s30.Weekly[0].IsPartial || s30.Weekly[0].StartDate != "2026-11-21" {
		t.Fatalf("expected leading partial week starting 2026-11-21, got %+v", s30.Weekly[0])
	}

	// QueryDashboardPayloadFromDB returns all, antigravity, and opencode with preserved metadata.
	payload, err := QueryDashboardPayloadFromDB(ctx, dbPath, types.Window30d, WindowQueryMetadata{
		NowUTC:       nowUTC,
		AllMeta:      types.DashboardMeta{TranscriptFilesCount: 3, OpenCodeSessionsScanned: 2, OpenCodeDBPresent: true},
		AgyMeta:      types.DashboardMeta{TranscriptFilesCount: 3},
		OpenCodeMeta: types.DashboardMeta{OpenCodeSessionsScanned: 2, OpenCodeDBPresent: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if payload.Meta.Window != "30d" || payload.Meta.TranscriptFilesCount != 3 ||
		payload.Sources[types.SourceAntigravity].Summary.Total != 3000 ||
		payload.Sources[types.SourceOpenCode].Summary.Total != 11000 ||
		payload.Sources[types.SourceOpenCode].Meta.Window != "30d" {
		t.Fatalf("unexpected payload from DB: all=%d agy=%d oc=%d",
			payload.Summary.Total,
			payload.Sources[types.SourceAntigravity].Summary.Total,
			payload.Sources[types.SourceOpenCode].Summary.Total)
	}
}
