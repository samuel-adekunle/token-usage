package summary

import (
	"strings"
	"testing"

	"github.com/samuel-adekunle/token-usage/internal/types"
)

func TestFormatMarkdownSummary(t *testing.T) {
	slice := types.DashboardSlice{
		Meta: types.DashboardMeta{
			Source:                        types.SourceAll,
			EarliestUTC:                   "2026-12-18T10:00:00Z",
			LatestUTC:                     "2026-12-20T12:00:00Z",
			ConversationsCount:            2,
			AntigravityConversationsCount: 1,
			OpenCodeSessionsCount:         1,
			TranscriptFilesCount:          1,
			OpenCodeSessionsScanned:       1,
		},
		Summary: types.DashboardSummary{
			Total:            21500,
			FreshIn:          3000,
			CacheRead:        17000,
			Output:           1500,
			NonCached:        4500,
			Calls:            2,
			CacheHitPct:      85.0,
			SubagentSharePct: 51.16,
			CostUSD:          1234.56,
			CostCacheSaved:   500.0,
			PricedPct:        100.0,
			BySource: map[string]types.SourceBucketSummary{
				types.SourceAntigravity: {Convs: 1, Calls: 1, Total: 10500, NonCached: 1500, Output: 500, CostUSD: 1234.0, SharePct: 48.84},
				types.SourceOpenCode:    {Convs: 1, Calls: 1, Total: 11000, NonCached: 3000, Output: 1000, CostUSD: 0.56, SharePct: 51.16},
			},
		},
		Rolling: map[string]types.RollingWindowItem{
			"7": {Days: 7, TotalWk: 21500, NonCachedWk: 4500, FreshInWk: 3000, CacheReadWk: 17000, OutputWk: 1500, CostWk: 1234.56, CallsWk: 2, PricedTokens: 21500, PricedPct: 100},
		},
		Weekly: []types.WeeklyItem{
			{Week: "2026-W51", Label: "Dec 14-20", IsPartial: true, Convs: 2, Calls: 2, Total: 21500, FreshIn: 3000, CacheRead: 17000, Output: 1500, NonCached: 4500, CostUSD: 1234.56, PricedTokens: 21500, PricedPct: 100, CacheHitPct: 85.0, SubagentSharePct: 51.16},
		},
		Models: types.ModelsSection{
			LabeledSinceUTC: "2026-12-18T10:00:00Z",
			Items: []types.ModelItem{
				{Model: "gemini-4-neon-high", Sources: []string{"antigravity"}, Convs: 1, Calls: 1, Total: 10500, NonCached: 1500, Output: 500, CostUSD: 1234.0, SharePct: 48.8, CostSharePct: 99.9, CacheHitPct: 90.0, IsPriced: true},
			},
		},
		TopConversations: []types.TopConversationItem{
			{ID: "conv-1", Source: "antigravity", Title: "Main | Work", Depth: 0, PrimaryModel: "gemini-4-neon-high", LastDate: "2026-12-18", Calls: 1, Total: 10500, NonCached: 1500, Output: 500, CostUSD: 1234.0, PricedTokens: 10500, PricedPct: 100, CacheHitPct: 90.0},
		},
	}

	md := FormatMarkdownSummary(slice)
	checks := []string{
		"### Source Breakdown",
		"$1,234.56",
		"2026-W51*",
		"### Top Models (Since 2026-12-18T10:00:00Z)",
		"[AGY] Main / Work",
	}
	for _, want := range checks {
		if !strings.Contains(md, want) {
			t.Fatalf("missing %q in markdown:\n%s", want, md)
		}
	}
}
