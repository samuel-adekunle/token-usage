package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samuel-adekunle/token-usage/internal/store"
	"github.com/samuel-adekunle/token-usage/internal/types"
)

func makeMinimalSlice(source string, total int64) types.DashboardSlice {
	agyConvs, ocConvs := int64(1), int64(1)
	if source == types.SourceOpenCode {
		agyConvs = 0
	} else if source == types.SourceAntigravity {
		ocConvs = 0
	}
	return types.DashboardSlice{
		Meta: types.DashboardMeta{
			Source:                        source,
			GeneratedAtUTC:                "2026-12-20T16:00:00Z",
			EarliestUTC:                   "2026-12-20T10:00:00Z",
			LatestUTC:                     "2026-12-20T15:00:00Z",
			ConversationsCount:            1,
			AntigravityConversationsCount: agyConvs,
			OpenCodeSessionsCount:         ocConvs,
			TranscriptFilesCount:          1,
			OpenCodeSessionsScanned:       1,
			OpenCodeDBPresent:             true,
			LedgerPendingUpdates:          []types.LedgerPendingUpdate{},
			LedgerAnomalies:               []string{},
			UnpricedModels:                []types.UnpricedModelInfo{},
		},
		Summary: types.DashboardSummary{
			Total:               total,
			FreshIn:             total,
			NonCached:           total,
			Calls:               1,
			AvgTokensPerCall:    total,
			MedianTokensPerCall: total,
			AvgCallsPerConv:     1,
			CostUSD:             1.23,
			CostIn:              1.23,
			PricedTokens:        total,
			PricedPct:           100,
			BySource: map[string]types.SourceBucketSummary{
				types.SourceAntigravity: {Convs: 1, Calls: 1, Total: 100, FreshIn: 100, NonCached: 100, CostUSD: 1, SharePct: 50},
				types.SourceOpenCode:    {Convs: 1, Calls: 1, Total: 100, FreshIn: 100, NonCached: 100, CostUSD: 0.23, SharePct: 50},
			},
		},
		Rolling:          map[string]types.RollingWindowItem{},
		Weekly:           []types.WeeklyItem{},
		Daily:            []types.DailyItem{},
		Models:           types.ModelsSection{Items: []types.ModelItem{}},
		Heatmap:          types.HeatmapSection{Total: [][]int64{}, NonCached: [][]int64{}, Calls: [][]int64{}, Cost: [][]float64{}},
		TopConversations: []types.TopConversationItem{},
	}
}

func TestDashboardHTTPServer(t *testing.T) {
	tmp := t.TempDir()
	publicDir := filepath.Join(tmp, "public")
	if err := os.MkdirAll(publicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(publicDir, "index.html"), []byte("<!doctype html><title>ok</title>"), 0o644)
	_ = os.WriteFile(filepath.Join(publicDir, "app.js"), []byte("console.log('ok');"), 0o644)
	_ = os.WriteFile(filepath.Join(publicDir, "styles.css"), []byte("body{}"), 0o644)
	_ = os.WriteFile(filepath.Join(publicDir, "icon.svg"), []byte("<svg xmlns='http://www.w3.org/2000/svg'></svg>"), 0o644)

	samplePayload := types.DashboardPayload{
		DashboardSlice: makeMinimalSlice(types.SourceAll, 200),
		Sources: map[string]types.DashboardSlice{
			types.SourceAntigravity: makeMinimalSlice(types.SourceAntigravity, 120),
			types.SourceOpenCode:    makeMinimalSlice(types.SourceOpenCode, 80),
		},
	}
	snapshotPath := filepath.Join(tmp, "dashboard-data.json")
	rawSample, _ := json.Marshal(samplePayload)
	if err := os.WriteFile(snapshotPath, rawSample, 0o644); err != nil {
		t.Fatal(err)
	}

	var refreshCount atomic.Int32
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32

	t.Setenv("TOKEN_USAGE_ALLOWED_ORIGINS", "")
	t.Setenv("TOKEN_USAGE_FONT_CSS", "")
	t.Setenv("TOKEN_USAGE_PUBLIC_URL", "")
	handler := NewHandler(Config{
		Port:           0,
		PublicDir:      publicDir,
		SnapshotPath:   snapshotPath,
		DBPath:         filepath.Join(tmp, "telemetry.db"),
		AllowedOrigins: "https://tokens.example.com/",
		PublicURL:      "https://tokens.example.com/",
		Quiet:          true,
		OnRefresh: func(_ context.Context) (types.DashboardPayload, types.RefreshResult, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
			inFlight.Add(-1)
			refreshCount.Add(1)
			return samplePayload, types.RefreshResult{
				OK:             true,
				GeneratedAtUTC: "2026-12-20T16:05:00Z",
				Total:          250,
				NonCached:      250,
				Calls:          2,
				CostUSD:        2.5,
			}, nil
		},
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()

	// Health check.
	resp, err := http.Get(ts.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("/health status = %d", resp.StatusCode)
	}
	var health map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&health)
	_ = resp.Body.Close()
	if health["status"] != "ok" {
		t.Fatalf("unexpected health: %+v", health)
	}
	if _, ok := health["mtime"].(float64); !ok {
		t.Fatalf("expected float64 mtime in health: %+v", health)
	}

	// Static routes & 404.
	for _, route := range []string{"/", "/app.js", "/styles.css", "/icon.svg"} {
		r, err := http.Get(ts.URL + route)
		if err != nil {
			t.Fatal(err)
		}
		if r.StatusCode != 200 {
			t.Fatalf("%s status = %d", route, r.StatusCode)
		}
		if route == "/icon.svg" && r.Header.Get("Content-Type") != "image/svg+xml" {
			t.Fatalf("/icon.svg content-type = %q", r.Header.Get("Content-Type"))
		}
		_ = r.Body.Close()
	}
	for _, route := range []string{"/pricing.json", "/does-not-exist"} {
		r, _ := http.Get(ts.URL + route)
		if r.StatusCode != 404 {
			t.Fatalf("%s status = %d, want 404", route, r.StatusCode)
		}
		_ = r.Body.Close()
	}

	// /api/data filtering.
	for _, tc := range []struct {
		query string
		code  int
		total int64
	}{
		{"", 200, 200},
		{"?source=antigravity", 200, 120},
		{"?source=opencode", 200, 80},
		{"?source=bogus", 400, 0},
	} {
		r, err := http.Get(ts.URL + "/api/data" + tc.query)
		if err != nil {
			t.Fatal(err)
		}
		if r.StatusCode != tc.code {
			t.Fatalf("/api/data%s status = %d, want %d", tc.query, r.StatusCode, tc.code)
		}
		if tc.code == 200 {
			var s types.DashboardSlice
			if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
				t.Fatal(err)
			}
			if s.Summary.Total != tc.total {
				t.Fatalf("/api/data%s total = %d, want %d", tc.query, s.Summary.Total, tc.total)
			}
		}
		_ = r.Body.Close()
	}

	// CSRF checks.
	csrfCases := []struct {
		name    string
		headers map[string]string
		host    string
		want    int
	}{
		{"cross-site sec-fetch-site", map[string]string{"Sec-Fetch-Site": "cross-site"}, "", 403},
		{"evil origin", map[string]string{"Origin": "https://evil.example.com"}, "", 403},
		{"http downgraded origin", map[string]string{"Origin": "http://tokens.example.com"}, "", 403},
		{"non-443 port origin", map[string]string{"Origin": "https://tokens.example.com:8443"}, "", 403},
		{"path origin", map[string]string{"Origin": "https://tokens.example.com/foo"}, "", 403},
		{"userinfo origin", map[string]string{"Origin": "https://a:b@tokens.example.com"}, "", 403},
		{"null origin", map[string]string{"Origin": "null"}, "", 403},
		{"dns rebind host", map[string]string{"Origin": "http://evil.example.com:8787"}, "evil.example.com:8787", 403},
		{"allowed configured origin", map[string]string{"Origin": "https://tokens.example.com", "Sec-Fetch-Site": "same-origin"}, "", 200},
		{"loopback allowed", map[string]string{"Origin": "http://127.0.0.1:8787"}, "", 200},
		{"ipv6 loopback allowed", map[string]string{"Origin": "http://[::1]:8787"}, "", 200},
	}
	for _, tc := range csrfCases {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/refresh", nil)
		for k, v := range tc.headers {
			req.Header.Set(k, v)
		}
		if tc.host != "" {
			req.Host = tc.host
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != tc.want {
			t.Fatalf("%s: status = %d, want %d", tc.name, r.StatusCode, tc.want)
		}
	}

	// Verify refresh mutex serialization under concurrency.
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/refresh", nil)
			req.Header.Set("Origin", "http://localhost:8787")
			r, err := http.DefaultClient.Do(req)
			if err == nil {
				_ = r.Body.Close()
			}
		}()
	}
	wg.Wait()
	if maxInFlight.Load() != 1 {
		t.Fatalf("refresh ran concurrently: maxInFlight=%d", maxInFlight.Load())
	}
	if refreshCount.Load() != 6 {
		t.Fatalf("refreshCount=%d, want 6", refreshCount.Load())
	}

	// Method checks & Allow header + HEAD 405 body suppression.
	r1, _ := http.Get(ts.URL + "/api/refresh")
	_ = r1.Body.Close()
	if r1.StatusCode != 405 || r1.Header.Get("Allow") != "POST" {
		t.Fatalf("GET /api/refresh = %d Allow=%q, want 405 POST", r1.StatusCode, r1.Header.Get("Allow"))
	}
	hrReq, _ := http.NewRequest(http.MethodHead, ts.URL+"/api/refresh", nil)
	hr, _ := http.DefaultClient.Do(hrReq)
	hrBody, _ := io.ReadAll(hr.Body)
	_ = hr.Body.Close()
	if hr.StatusCode != 405 || hr.Header.Get("Allow") != "POST" || len(hrBody) != 0 {
		t.Fatalf("HEAD /api/refresh = %d Allow=%q len=%d, want 405 POST empty body", hr.StatusCode, hr.Header.Get("Allow"), len(hrBody))
	}
	r2, _ := http.Post(ts.URL+"/health", "application/json", nil)
	_ = r2.Body.Close()
	if r2.StatusCode != 405 || r2.Header.Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST /health = %d Allow=%q, want 405 GET, HEAD", r2.StatusCode, r2.Header.Get("Allow"))
	}

	// Host allowlist & security headers on GET routes.
	badHostReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/health", nil)
	badHostReq.Host = "evil.example:8787"
	badHostResp, err := http.DefaultClient.Do(badHostReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badHostResp.Body.Close()
	if badHostResp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET /health evil host = %d, want 403", badHostResp.StatusCode)
	}
	if badHostResp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		badHostResp.Header.Get("X-Frame-Options") != "DENY" ||
		badHostResp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing security headers on 403: %v", badHostResp.Header)
	}
}

func TestFontCSSInjectionAndHealthPublicURL(t *testing.T) {
	tmp := t.TempDir()
	publicDir := filepath.Join(tmp, "public")
	if err := os.MkdirAll(publicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(publicDir, "index.html"), []byte("<!doctype html><html><head><title>ok</title></head><body>hi</body></html>"), 0o644)

	handler := NewHandler(Config{
		Port:       0,
		PublicDir:  publicDir,
		FontCSSURL: "https://fonts.example.com/v1/app.css",
		PublicURL:  "https://tokens.example.com/",
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()

	getResp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	if !strings.Contains(string(body), `href="https://fonts.example.com"`) || !strings.Contains(string(body), `href="https://fonts.example.com/v1/app.css"`) {
		t.Fatalf("missing injected font links in index.html:\n%s", string(body))
	}

	headResp, err := http.Head(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = headResp.Body.Close()
	if headResp.ContentLength != int64(len(body)) {
		t.Fatalf("HEAD Content-Length=%d, want %d", headResp.ContentLength, len(body))
	}

	healthResp, err := http.Get(ts.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	var h map[string]any
	_ = json.NewDecoder(healthResp.Body).Decode(&h)
	_ = healthResp.Body.Close()
	if h["public_url"] != "https://tokens.example.com/" {
		t.Fatalf("unexpected health public_url: %v", h)
	}

	for _, bad := range []string{"http://fonts.example.com/a.css", `https://fonts.example.com/"onload="x`, "https://u:p@fonts.example.com/a.css", "javascript:alert(1)"} {
		if _, _, ok := validateFontCSSURL(bad); ok {
			t.Fatalf("expected invalid font CSS URL %q to be rejected", bad)
		}
	}
}

func TestMissingSourceSliceReturns404(t *testing.T) {
	tmp := t.TempDir()
	snapshotPath := filepath.Join(tmp, "dashboard-data.json")
	raw, _ := json.Marshal(makeMinimalSlice(types.SourceAll, 50))
	if err := os.WriteFile(snapshotPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(NewHandler(Config{
		SnapshotPath: snapshotPath,
		DBPath:       filepath.Join(tmp, "telemetry.db"),
		Quiet:        true,
	}))
	defer ts.Close()

	r, err := http.Get(ts.URL + "/api/data?source=antigravity")
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Body.Close()
	if r.StatusCode != 404 {
		t.Fatalf("missing source slice status = %d, want 404", r.StatusCode)
	}
}

func TestEmbeddedStaticAssetsServed(t *testing.T) {
	tmp := t.TempDir()
	ts := httptest.NewServer(NewHandler(Config{
		SnapshotPath: filepath.Join(tmp, "missing.json"),
		DBPath:       filepath.Join(tmp, "missing.db"),
		Quiet:        true,
	}))
	defer ts.Close()

	for _, route := range []string{"/", "/app.js", "/styles.css", "/icon.svg"} {
		r, err := http.Get(ts.URL + route)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("embedded %s status = %d, want 200", route, r.StatusCode)
		}
	}
}

func TestWindowQueryEndpointsAndCacheInvalidation(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "telemetry.db")
	snapshotPath := filepath.Join(tmp, "dashboard-data.json")
	nowUTC := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)

	makeStep := func(src, cid string, dayOffset int, total int64, cost float64) types.StepRecord {
		day := types.AddUTCDays(types.StartOfUTCDay(nowUTC), -dayOffset)
		ts := day.Add(10 * time.Hour)
		return types.StepRecord{
			Source: src, CID: cid, DisplayID: cid,
			TsMs: ts.UnixMilli(), TsISO: types.FormatUTCISOSeconds(ts),
			DayKey: types.FormatUTCDay(day), ISOWeek: types.GetISOWeekParts(day).Key,
			Weekday: types.GetPythonWeekday(day), Hour: 10,
			FreshIn: total, Total: total, NonCached: total,
			Title: cid, IsLabeled: true, ModelName: "gemini-4-neon-high",
			CostIn: cost, PricedTokens: total, IsPriced: true,
		}
	}

	steps := []types.StepRecord{
		makeStep(types.SourceAntigravity, "c-old", 120, 1000, 0.1),
		makeStep(types.SourceAntigravity, "c-45", 45, 2000, 0.2),
		makeStep(types.SourceOpenCode, "c-10", 10, 3000, 0.3),
		makeStep(types.SourceOpenCode, "c-today", 0, 4000, 0.4),
	}

	ctx := context.Background()
	if err := store.MaterializeStepsToSQLite(ctx, steps, dbPath); err != nil {
		t.Fatal(err)
	}
	baseSlice := makeMinimalSlice(types.SourceAll, 10000)
	baseSlice.Meta.GeneratedAtUTC = types.FormatUTCISOSeconds(nowUTC)
	agySlice := makeMinimalSlice(types.SourceAntigravity, 3000)
	agySlice.Meta.GeneratedAtUTC = types.FormatUTCISOSeconds(nowUTC)
	ocSlice := makeMinimalSlice(types.SourceOpenCode, 7000)
	ocSlice.Meta.GeneratedAtUTC = types.FormatUTCISOSeconds(nowUTC)
	payload := types.DashboardPayload{
		DashboardSlice: baseSlice,
		Sources: map[string]types.DashboardSlice{
			types.SourceAntigravity: agySlice,
			types.SourceOpenCode:    ocSlice,
		},
	}
	raw, _ := json.Marshal(payload)
	if err := os.WriteFile(snapshotPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(NewHandler(Config{
		SnapshotPath: snapshotPath,
		DBPath:       dbPath,
		Quiet:        true,
		OnRefresh: func(rctx context.Context) (types.DashboardPayload, types.RefreshResult, error) {
			updated := append(steps, makeStep(types.SourceOpenCode, "c-new", 0, 5000, 0.5))
			if err := store.MaterializeStepsToSQLite(rctx, updated, dbPath); err != nil {
				return types.DashboardPayload{}, types.RefreshResult{}, err
			}
			// Keep identical snapshot mtime/size to prove explicit cache invalidation on refresh.
			return payload, types.RefreshResult{OK: true, Total: 15000}, nil
		},
	}))
	defer ts.Close()

	check := func(query string, wantStatus int, wantTotal int64, wantWindow string) {
		t.Helper()
		r, err := http.Get(ts.URL + "/api/data" + query)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		if r.StatusCode != wantStatus {
			t.Fatalf("/api/data%s status = %d, want %d", query, r.StatusCode, wantStatus)
		}
		if wantStatus != 200 {
			return
		}
		var s types.DashboardSlice
		if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
			t.Fatal(err)
		}
		if s.Summary.Total != wantTotal {
			t.Fatalf("/api/data%s total = %d, want %d", query, s.Summary.Total, wantTotal)
		}
		if wantWindow != "" && s.Meta.Window != wantWindow {
			t.Fatalf("/api/data%s window = %q, want %q", query, s.Meta.Window, wantWindow)
		}
	}

	check("", 200, 10000, "")
	check("?window=7d", 200, 4000, "7d")
	check("?window=30d", 200, 7000, "30d")
	check("?window=90d", 200, 9000, "90d")
	check("?window=30d&source=opencode", 200, 7000, "30d")
	check("?window=30d&source=antigravity", 200, 0, "30d")
	check("?window=bogus", 400, 0, "")

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/refresh", nil)
	req.Header.Set("Origin", "http://127.0.0.1:8787")
	refResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = refResp.Body.Close()
	if refResp.StatusCode != 200 {
		t.Fatalf("POST /api/refresh = %d, want 200", refResp.StatusCode)
	}
	check("?window=7d", 200, 9000, "7d")

	// Missing DB returns 404 for windowed queries.
	noDB := httptest.NewServer(NewHandler(Config{
		SnapshotPath: snapshotPath,
		DBPath:       filepath.Join(tmp, "missing.db"),
		Quiet:        true,
	}))
	defer noDB.Close()
	r, err := http.Get(noDB.URL + "/api/data?window=30d")
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Body.Close()
	if r.StatusCode != 404 {
		t.Fatalf("missing db windowed status = %d, want 404", r.StatusCode)
	}
}
