package pricing

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/samuel-adekunle/token-usage/internal/types"
)

func repoPricingPath(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "data", "pricing.json"))
	if err != nil {
		t.Fatalf("abs pricing path: %v", err)
	}
	return p
}

func TestValidateRateTransitionBounds(t *testing.T) {
	cases := []struct {
		name  string
		rate  types.NormalizedRate
		cur   *types.RateScheduleEntry
		force bool
		want  bool
	}{
		{"zero fresh_in", types.NormalizedRate{FreshIn: 0, CacheRead: 0, Output: 1}, nil, false, false},
		{"neg fresh_in", types.NormalizedRate{FreshIn: -1, CacheRead: 0, Output: 1}, nil, false, false},
		{"zero output", types.NormalizedRate{FreshIn: 1, CacheRead: 0, Output: 0}, nil, false, false},
		{"nan fresh_in", types.NormalizedRate{FreshIn: math.NaN(), CacheRead: 0, Output: 1}, nil, false, false},
		{"inf fresh_in", types.NormalizedRate{FreshIn: math.Inf(1), CacheRead: 0, Output: 1}, nil, false, false},
		{"cache_read gt fresh_in", types.NormalizedRate{FreshIn: 2, CacheRead: 2.5, Output: 5}, nil, false, false},
		{"cache_read neg", types.NormalizedRate{FreshIn: 2, CacheRead: -0.1, Output: 5}, nil, false, false},
		{"cache_read eq fresh_in", types.NormalizedRate{FreshIn: 2, CacheRead: 2, Output: 5}, nil, false, true},
		{"jump up blocked", types.NormalizedRate{FreshIn: 25, CacheRead: 0.1, Output: 10}, &types.RateScheduleEntry{EffectiveFrom: "2026-01-01", FreshIn: 2, CacheRead: 0.1, Output: 10}, false, false},
		{"jump down blocked", types.NormalizedRate{FreshIn: 0.15, CacheRead: 0.01, Output: 10}, &types.RateScheduleEntry{EffectiveFrom: "2026-01-01", FreshIn: 2, CacheRead: 0.1, Output: 10}, false, false},
		{"jump up forced", types.NormalizedRate{FreshIn: 25, CacheRead: 0.1, Output: 10}, &types.RateScheduleEntry{EffectiveFrom: "2026-01-01", FreshIn: 2, CacheRead: 0.1, Output: 10}, true, true},
		{"2x transition allowed", types.NormalizedRate{FreshIn: 4, CacheRead: 0.2, Output: 20}, &types.RateScheduleEntry{EffectiveFrom: "2026-01-01", FreshIn: 2, CacheRead: 0.1, Output: 10}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := ValidateRateTransition(tc.rate, tc.cur, tc.force)
			if got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPricingMatchingAndCostMath(t *testing.T) {
	cfg, err := LoadPricing(context.Background(), repoPricingPath(t), "", RefreshLedgerOptions{CheckUpstream: false})
	if err != nil {
		t.Fatalf("LoadPricing: %v", err)
	}

	if got := MatchModelFamily(cfg, "gemini-flash-worker-agy", "2026-12-17"); got != "gemini-4-hydrogen" {
		t.Fatalf("2026-12-17 family = %q, want gemini-4-hydrogen", got)
	}
	if got := MatchModelFamily(cfg, "gemini-flash-worker-agy", "2026-12-18"); got != "gemini-helium" {
		t.Fatalf("2026-12-18 family = %q, want gemini-helium", got)
	}
	if got := MatchModelFamily(cfg, "vllm/my-local-model", "2026-12-20"); got != "vllm/" {
		t.Fatalf("vllm/my-local-model family = %q, want vllm/", got)
	}
	if got := MatchModelFamily(cfg, "vllm/", "2026-12-20"); got != "" {
		t.Fatalf("bare vllm/ family = %q, want empty", got)
	}

	vllmCost := CalcStepCost(cfg, "vllm/qwen", "2026-12-20", 100_000, 50_000, 10_000, 0)
	if vllmCost == nil || vllmCost.CostIn != 0 || vllmCost.CostCr != 0 || vllmCost.CostOut != 0 || vllmCost.CostSaved != 0 {
		t.Fatalf("unexpected vllm cost: %+v", vllmCost)
	}

	std := ResolveRateEntry(cfg, "gemini-3.1-pro", "2026-12-20", 200_000)
	over := ResolveRateEntry(cfg, "gemini-3.1-pro", "2026-12-20", 200_001)
	if std == nil || std.FreshIn != 2 || over == nil || over.FreshIn != 4 {
		t.Fatalf("unexpected over_200k rates: std=%+v over=%+v", std, over)
	}

	// Anthropic cache_write split out of fresh_in.
	cost := CalcStepCost(cfg, "anthropic/claude-opus-5.5", "2026-12-20", 1_500_000, 2_000_000, 100_000, 500_000)
	if cost == nil {
		t.Fatal("expected non-nil cost")
	}
	assertClose(t, "costIn", cost.CostIn, (1_000_000*4.0+500_000*5.0)/1_000_000.0)
	assertClose(t, "costCr", cost.CostCr, (2_000_000*0.2)/1_000_000.0)
	assertClose(t, "costOut", cost.CostOut, (100_000*20.0)/1_000_000.0)
	assertClose(t, "costSaved", cost.CostSaved, (2_000_000*(4.0-0.2))/1_000_000.0)

	nov := ResolveRateEntry(cfg, "gemini-4-carbon-high", "2026-11-30", 10_000)
	dec := ResolveRateEntry(cfg, "gemini-4-carbon-high", "2026-12-01", 10_000)
	if nov == nil || nov.FreshIn != 2 || dec == nil || dec.FreshIn != 4 {
		t.Fatalf("unexpected promo transition: nov=%+v dec=%+v", nov, dec)
	}
}

func assertClose(t *testing.T, label string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-8 {
		t.Fatalf("%s = %.10f, want %.10f", label, got, want)
	}
}

func TestLedgerThrottleAndBackoff(t *testing.T) {
	tmp := t.TempDir()
	ledgerPath := filepath.Join(tmp, "ledger.json")
	rawPricing := types.RawPricing{
		Models: map[string]*types.RawModelSpec{
			"test-model": {
				Upstream: &types.UpstreamSpec{Provider: "opencode", ID: "test-model"},
				Schedule: []types.RateScheduleEntry{
					{EffectiveFrom: "2026-01-01", FreshIn: 2, CacheRead: 0.2, Output: 10},
				},
			},
		},
	}

	calls := 0
	failFetcher := func(_ context.Context, _ string, _ time.Duration) (map[string]any, error) {
		calls++
		return nil, os.ErrDeadlineExceeded
	}
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	failLedger := MaybeRefreshPricingLedger(context.Background(), rawPricing, ledgerPath, RefreshLedgerOptions{
		CheckUpstream: true,
		Now:           t0,
		Fetcher:       failFetcher,
	})
	if failLedger.LastCheckOK == nil || *failLedger.LastCheckOK || calls != 1 {
		t.Fatalf("expected failed first check (calls=%d): %+v", calls, failLedger)
	}

	// Within 1h backoff.
	MaybeRefreshPricingLedger(context.Background(), rawPricing, ledgerPath, RefreshLedgerOptions{
		CheckUpstream: true,
		Now:           t0.Add(30 * time.Minute),
		Fetcher:       failFetcher,
	})
	if calls != 1 {
		t.Fatalf("expected backoff skip, calls=%d", calls)
	}

	okFetcher := func(_ context.Context, _ string, _ time.Duration) (map[string]any, error) {
		calls++
		return map[string]any{
			"data": []any{
				map[string]any{
					"id": "test-model",
					"cost": map[string]any{
						"text": map[string]any{
							"input":  map[string]any{"price": 3.0, "cache": map[string]any{"read": 0.3}},
							"output": map[string]any{"price": 12.0},
						},
					},
				},
			},
		}, nil
	}
	okLedger := MaybeRefreshPricingLedger(context.Background(), rawPricing, ledgerPath, RefreshLedgerOptions{
		CheckUpstream: true,
		Now:           t0.Add(61 * time.Minute),
		Fetcher:       okFetcher,
	})
	if calls != 2 || okLedger.LastCheckOK == nil || !*okLedger.LastCheckOK {
		t.Fatalf("expected retry success: calls=%d ledger=%+v", calls, okLedger)
	}
	if len(okLedger.Models["test-model"]) != 1 || okLedger.Models["test-model"][0].FreshIn != 3 {
		t.Fatalf("unexpected ledger update: %+v", okLedger.Models)
	}

	// Within 24h TTL.
	MaybeRefreshPricingLedger(context.Background(), rawPricing, ledgerPath, RefreshLedgerOptions{
		CheckUpstream: true,
		Now:           t0.Add(19 * time.Hour),
		Fetcher:       okFetcher,
	})
	if calls != 2 {
		t.Fatalf("expected 24h TTL skip, calls=%d", calls)
	}
}

func TestSyncPricingPreservesOver200KAndBlockedEntries(t *testing.T) {
	cw := 5.0
	if !RatesDiffer(
		types.NormalizedRate{FreshIn: 4, CacheRead: 0.2, Output: 20},
		types.RateScheduleEntry{EffectiveFrom: "2026-01-01", FreshIn: 4, CacheWrite: &cw, CacheRead: 0.2, Output: 20},
	) {
		t.Fatal("expected RatesDiffer to detect removed cache_write")
	}
	if RatesDiffer(
		types.NormalizedRate{FreshIn: 4, CacheRead: 0.2, Output: 20},
		types.RateScheduleEntry{EffectiveFrom: "2026-01-01", FreshIn: 4, CacheRead: 0.2, Output: 20},
	) {
		t.Fatal("expected identical rates not to differ")
	}

	tmp := t.TempDir()
	pricingPath := filepath.Join(tmp, "pricing.json")
	ledgerPath := filepath.Join(tmp, "ledger.json")
	over := &types.Over200KRate{FreshIn: 2, CacheRead: 0.1, Output: 7.5}
	rawPricing := types.RawPricing{
		SchemaVersion: 1,
		Currency:      "USD",
		Unit:          "per_1m_tokens",
		Models: map[string]*types.RawModelSpec{
			"tiered-model": {
				Upstream: &types.UpstreamSpec{Provider: "opencode", ID: "tiered-model"},
				Schedule: []types.RateScheduleEntry{
					{EffectiveFrom: "2026-01-01", FreshIn: 1, CacheRead: 0.05, Output: 5, Over200K: over},
				},
			},
			"blocked-model": {
				Upstream: &types.UpstreamSpec{Provider: "opencode", ID: "blocked-model"},
				Schedule: []types.RateScheduleEntry{
					{EffectiveFrom: "2026-01-01", FreshIn: 1, CacheRead: 0.1, Output: 5},
				},
			},
		},
	}
	rawBytes, _ := json.MarshalIndent(rawPricing, "", "  ")
	if err := os.WriteFile(pricingPath, rawBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	okTrue := true
	seedLedger := types.PricingLedger{
		SchemaVersion:  1,
		LastCheckedUTC: "2026-12-19T00:00:00Z",
		LastCheckOK:    &okTrue,
		Models: map[string][]types.RateScheduleEntry{
			"blocked-model": {
				{EffectiveFrom: "2026-12-19", FreshIn: 2, CacheRead: 0.2, Output: 6},
			},
		},
		Anomalies: []string{},
	}
	if err := WriteLedger(ledgerPath, seedLedger); err != nil {
		t.Fatal(err)
	}

	fetcher := func(_ context.Context, _ string, _ time.Duration) (map[string]any, error) {
		return map[string]any{
			"data": []any{
				map[string]any{
					"id": "tiered-model",
					"cost": map[string]any{
						"text": map[string]any{
							"input":  map[string]any{"price": 1.5, "cache": map[string]any{"read": 0.075}},
							"output": map[string]any{"price": 6.0},
						},
					},
				},
				map[string]any{
					"id": "blocked-model",
					"cost": map[string]any{
						"text": map[string]any{
							"input":  map[string]any{"price": 50.0, "cache": map[string]any{"read": 5.0}},
							"output": map[string]any{"price": 100.0},
						},
					},
				},
			},
		}, nil
	}

	passive := MaybeRefreshPricingLedger(context.Background(), rawPricing, ledgerPath, RefreshLedgerOptions{
		CheckUpstream: true,
		Force:         true,
		Now:           time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
		Fetcher:       fetcher,
	})
	if len(passive.Models["tiered-model"]) != 1 || passive.Models["tiered-model"][0].Over200K == nil || passive.Models["tiered-model"][0].Over200K.Output != 7.5 {
		t.Fatalf("passive update dropped over_200k: %+v", passive.Models["tiered-model"])
	}

	dry := SyncPricing(context.Background(), pricingPath, ledgerPath, SyncPricingOptions{
		DryRun:  true,
		Now:     time.Date(2026, 12, 20, 13, 0, 0, 0, time.UTC),
		Fetcher: fetcher,
	})
	if dry.ExitCode != 1 || len(dry.Anomalies) != 1 || !dry.Changed {
		t.Fatalf("unexpected dry run result: %+v", dry)
	}
	dryDiskBytes, err := os.ReadFile(pricingPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(dryDiskBytes) != string(rawBytes) {
		t.Fatal("dry-run modified pricing.json on disk")
	}

	synced := SyncPricing(context.Background(), pricingPath, ledgerPath, SyncPricingOptions{
		DryRun:  false,
		Force:   false,
		Now:     time.Date(2026, 12, 20, 13, 0, 0, 0, time.UTC),
		Fetcher: fetcher,
	})
	if synced.ExitCode != 1 || !synced.Changed {
		t.Fatalf("unexpected sync result: %+v", synced)
	}
	updatedBytes, err := os.ReadFile(pricingPath)
	if err != nil {
		t.Fatal(err)
	}
	var updated types.RawPricing
	if err := json.Unmarshal(updatedBytes, &updated); err != nil {
		t.Fatal(err)
	}
	sched := updated.Models["tiered-model"].Schedule
	if len(sched) != 2 || sched[1].Over200K == nil || sched[1].Over200K.FreshIn != 2 {
		t.Fatalf("sync dropped over_200k: %+v", sched)
	}
	afterLedger := ReadLedger(ledgerPath)
	if _, ok := afterLedger.Models["tiered-model"]; ok {
		t.Fatalf("expected tiered-model ledger entry cleared after promotion: %+v", afterLedger.Models)
	}
	if len(afterLedger.Models["blocked-model"]) != 1 || afterLedger.Models["blocked-model"][0].FreshIn != 2 {
		t.Fatalf("expected blocked-model ledger entry preserved: %+v", afterLedger.Models)
	}

	// Verify --force promotes blocked jump cleanly.
	forced := SyncPricing(context.Background(), pricingPath, ledgerPath, SyncPricingOptions{
		DryRun:  false,
		Force:   true,
		Now:     time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC),
		Fetcher: fetcher,
	})
	if forced.ExitCode != 0 || !forced.Changed {
		t.Fatalf("unexpected forced sync: %+v", forced)
	}
}

func TestWriteFileAtomicMode0600AndValidationAdditions(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "sub")
	target := filepath.Join(dir, "out.json")
	if err := WriteFileAtomic(target, []byte(`{"ok":true}`)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("got file perm %o, want 0600", perm)
	}
	dinfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := dinfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("got dir perm %o, want 0700", perm)
	}

	// Malformed present cache_read is rejected; omitted cache_read sets CacheReadOmitted.
	cat := UpstreamCatalogs{
		OCCatalog: map[string]map[string]any{
			"bad-cr": {
				"cost": map[string]any{
					"text": map[string]any{
						"input":  map[string]any{"price": 2.0, "cache": map[string]any{"read": "nope"}},
						"output": map[string]any{"price": 10.0},
					},
				},
			},
			"omit-cr": {
				"cost": map[string]any{
					"text": map[string]any{
						"input":  map[string]any{"price": 2.0},
						"output": map[string]any{"price": 10.0},
					},
				},
			},
		},
		ModelsDevCatalog: map[string]any{
			"prov": map[string]any{
				"models": map[string]any{
					"bad": map[string]any{
						"cost": map[string]any{"input": 2.0, "output": 10.0, "cache_read": "invalid"},
					},
				},
			},
		},
	}
	if got := ExtractUpstreamRate(types.UpstreamSpec{Provider: "opencode", ID: "bad-cr"}, cat); got != nil {
		t.Fatalf("expected nil for malformed opencode cache.read, got %+v", got)
	}
	if got := ExtractUpstreamRate(types.UpstreamSpec{Provider: "models.dev", ID: "prov/bad"}, cat); got != nil {
		t.Fatalf("expected nil for malformed models.dev cache_read, got %+v", got)
	}
	omitted := ExtractUpstreamRate(types.UpstreamSpec{Provider: "opencode", ID: "omit-cr"}, cat)
	if omitted == nil || !omitted.CacheReadOmitted {
		t.Fatalf("expected CacheReadOmitted=true, got %+v", omitted)
	}
	curLowCR := &types.RateScheduleEntry{EffectiveFrom: "2026-01-01", FreshIn: 2.0, CacheRead: 0.2, Output: 10.0}
	if ok, _ := ValidateRateTransition(*omitted, curLowCR, false); ok {
		t.Fatalf("expected omitted cache_read to be rejected when active cache_read < fresh_in")
	}

	// Cache_read 10x jump and cache_write > 5*fresh_in / 10x jump blocked.
	if ok, _ := ValidateRateTransition(types.NormalizedRate{FreshIn: 2.0, CacheRead: 2.0, Output: 10.0}, &types.RateScheduleEntry{FreshIn: 2.0, CacheRead: 0.1, Output: 10.0}, false); ok {
		t.Fatalf("expected 20x cache_read jump blocked")
	}
	cwOld := 2.5
	cwBig := 12.0
	if ok, _ := ValidateRateTransition(types.NormalizedRate{FreshIn: 2.0, CacheRead: 0.2, CacheWrite: &cwBig, Output: 10.0}, &types.RateScheduleEntry{FreshIn: 2.0, CacheRead: 0.2, CacheWrite: &cwOld, Output: 10.0}, false); ok {
		t.Fatalf("expected cache_write > 5*fresh_in blocked")
	}
}

func TestOpenCodeGoUpstreamCatalog(t *testing.T) {
	var seenURL string
	fetcher := func(_ context.Context, url string, _ time.Duration) (map[string]any, error) {
		seenURL = url
		return map[string]any{
			"data": []any{
				map[string]any{
					"id": "deepseek-v4.1-flash",
					"cost": map[string]any{
						"text": map[string]any{
							"input":  map[string]any{"price": 0.15, "cache": map[string]any{"read": 0.003}},
							"output": map[string]any{"price": 0.6},
						},
					},
				},
			},
		}, nil
	}
	raw := types.RawPricing{Models: map[string]*types.RawModelSpec{
		"go-x": {Upstream: &types.UpstreamSpec{Provider: "opencode-go", ID: "deepseek-v4.1-flash"}},
	}}
	catalogs, err := FetchUpstreamCatalogs(context.Background(), raw, fetcher)
	if err != nil {
		t.Fatalf("FetchUpstreamCatalogs: %v", err)
	}
	if seenURL != OpenCodeGoModelsURL {
		t.Fatalf("fetched URL = %q, want %q", seenURL, OpenCodeGoModelsURL)
	}
	rate := ExtractUpstreamRate(*raw.Models["go-x"].Upstream, catalogs)
	if rate == nil || rate.FreshIn != 0.15 || rate.CacheRead != 0.003 || rate.Output != 0.6 {
		t.Fatalf("unexpected Go rate: %+v", rate)
	}
	if rate.CacheWrite != nil {
		t.Fatalf("expected no cache_write, got %v", *rate.CacheWrite)
	}
}
