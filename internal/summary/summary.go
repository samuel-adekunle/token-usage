package summary

import (
	"fmt"
	"strings"

	"github.com/samuel-adekunle/token-usage/internal/types"
)

func FormatMarkdownSummary(payload types.DashboardSlice) string {
	m := payload.Meta
	s := payload.Summary
	r := payload.Rolling
	srcName := m.Source
	if srcName == "" {
		srcName = types.SourceAll
	}
	lines := []string{}

	var sessionInfo string
	switch srcName {
	case types.SourceAll:
		sessionInfo = fmt.Sprintf(
			"**Sessions:** %d (%d Antigravity, %d OpenCode; %d transcripts, %d OC DB sessions scanned)",
			m.ConversationsCount,
			m.AntigravityConversationsCount,
			m.OpenCodeSessionsCount,
			m.TranscriptFilesCount,
			m.OpenCodeSessionsScanned,
		)
	case types.SourceOpenCode:
		sessionInfo = fmt.Sprintf(
			"**OpenCode Sessions:** %d active (%d OC DB sessions scanned)",
			m.ConversationsCount,
			m.OpenCodeSessionsScanned,
		)
	default:
		sessionInfo = fmt.Sprintf(
			"**Antigravity Convs:** %d with token telemetry (%d transcripts scanned)",
			m.ConversationsCount,
			m.TranscriptFilesCount,
		)
	}

	windowStr := "none"
	if m.EarliestUTC != "" {
		windowStr = m.EarliestUTC + " to " + m.LatestUTC
	}
	lines = append(lines,
		fmt.Sprintf("**Window:** %s | %s | **Calls:** %s | **Bad lines:** %d", windowStr, sessionInfo, types.FmtInt(s.Calls), m.BadLines),
		fmt.Sprintf("**Labeled Est. API Cost:** %s (%.1f%% of all tokens priced; cache savings %s)", types.FmtUsd(s.CostUSD), s.PricedPct, types.FmtUsd(s.CostCacheSaved)),
	)

	if len(m.LedgerPendingUpdates) > 0 {
		lastChecked := m.LedgerLastCheckedUTC
		if lastChecked == "" {
			lastChecked = "unknown"
		}
		lines = append(lines,
			"",
			fmt.Sprintf("**Note: %d auto-detected pricing ledger update(s) active (last checked %s; run `sync-pricing` to vendor into pricing.json):**", len(m.LedgerPendingUpdates), lastChecked),
		)
		for _, upd := range m.LedgerPendingUpdates {
			lines = append(lines, fmt.Sprintf("- `%s` (from %s): in=$%g, cache=$%g, out=$%g", upd.Family, upd.EffectiveFrom, upd.FreshIn, upd.CacheRead, upd.Output))
		}
	}

	if len(m.LedgerAnomalies) > 0 {
		lines = append(lines, "", "**Warning: pricing ledger anomalies (auto-update skipped):**")
		for _, anom := range m.LedgerAnomalies {
			lines = append(lines, "- "+anom)
		}
	}

	if len(m.UnpricedModels) > 0 {
		lines = append(lines, "", "**Warning: unpriced labeled model IDs (not in pricing.json):**")
		for _, um := range m.UnpricedModels {
			lines = append(lines, fmt.Sprintf("- `%s`: %s calls, %s tokens", um.Model, types.FmtInt(um.Calls), types.FmtCompact(float64(um.Tokens))))
		}
	}

	if srcName == types.SourceAll && len(s.BySource) > 0 {
		lines = append(lines,
			"",
			"### Source Breakdown",
			"",
			"| Source | Sessions | Calls | Total | Non-Cached | Output | Est. $ | Share % |",
			"| :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
		)
		pairs := [][2]string{
			{types.SourceAntigravity, "Antigravity"},
			{types.SourceOpenCode, "OpenCode"},
		}
		for _, p := range pairs {
			sb := s.BySource[p[0]]
			lines = append(lines, fmt.Sprintf(
				"| %s | %s | %s | %s | %s | %s | %s | %.1f%% |",
				p[1],
				types.FmtInt(sb.Convs),
				types.FmtInt(sb.Calls),
				types.FmtCompact(float64(sb.Total)),
				types.FmtCompact(float64(sb.NonCached)),
				types.FmtCompact(float64(sb.Output)),
				types.FmtUsd(sb.CostUSD),
				sb.SharePct,
			))
		}
	}

	lines = append(lines,
		"",
		"### Rolling Weekly Run-Rates",
		"",
		"| Window | Total / Week | Non-Cached / Week | Fresh In / Week | Cache Read / Week | Output / Week | Est. $/wk | Calls / Week |",
		"| :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
	)
	var partialRolling []string
	rollPairs := [][2]string{
		{"7", "Last 7 days"},
		{"14", "Last 14 days"},
		{"28", "Last 28 days"},
		{"30", "Last 30 days"},
	}
	for _, p := range rollPairs {
		w, ok := r[p[0]]
		if !ok {
			continue
		}
		costCell := ""
		switch {
		case w.PricedTokens == 0:
			costCell = "n/a"
		case w.PricedPct < 99:
			costCell = types.FmtUsd(w.CostWk) + "~"
			partialRolling = append(partialRolling, fmt.Sprintf("%sd: %.1f%%", p[0], w.PricedPct))
		default:
			costCell = types.FmtUsd(w.CostWk)
		}
		lines = append(lines, fmt.Sprintf(
			"| %s | %s | %s | %s | %s | %s | %s | %s |",
			p[1],
			types.FmtCompact(float64(w.TotalWk)),
			types.FmtCompact(float64(w.NonCachedWk)),
			types.FmtCompact(float64(w.FreshInWk)),
			types.FmtCompact(float64(w.CacheReadWk)),
			types.FmtCompact(float64(w.OutputWk)),
			costCell,
			types.FmtInt(w.CallsWk),
		))
	}
	if len(partialRolling) > 0 {
		lines = append(lines, "", fmt.Sprintf("~ Partial model-tag coverage (%s priced).", strings.Join(partialRolling, ", ")))
	}

	lines = append(lines,
		"",
		"### Weekly Breakdown (ISO Mon-Sun UTC)",
		"",
		"| Week | Dates | Convs | Calls | Total | Fresh In | Cache Read | Output | Non-Cached | Est. $ | Cache % | Subagent % |",
		"| :--- | :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
	)
	var partialWeeks []string
	for _, w := range payload.Weekly {
		tag := ""
		if w.IsPartial {
			tag = "*"
		}
		wCostCell := ""
		switch {
		case w.PricedTokens == 0:
			wCostCell = "n/a"
		case w.PricedPct < 99:
			wCostCell = types.FmtUsd(w.CostUSD) + "~"
			partialWeeks = append(partialWeeks, fmt.Sprintf("%s (%.0f%%)", w.Week, w.PricedPct))
		default:
			wCostCell = types.FmtUsd(w.CostUSD)
		}
		lines = append(lines, fmt.Sprintf(
			"| %s%s | %s | %d | %s | %s | %s | %s | %s | %s | %s | %.1f%% | %.1f%% |",
			w.Week, tag, w.Label, w.Convs, types.FmtInt(w.Calls),
			types.FmtCompact(float64(w.Total)),
			types.FmtCompact(float64(w.FreshIn)),
			types.FmtCompact(float64(w.CacheRead)),
			types.FmtCompact(float64(w.Output)),
			types.FmtCompact(float64(w.NonCached)),
			wCostCell, w.CacheHitPct, w.SubagentSharePct,
		))
	}
	footRange := "none"
	if len(m.EarliestUTC) >= 10 && len(m.LatestUTC) >= 10 {
		footRange = m.EarliestUTC[:10] + ".." + m.LatestUTC[:10]
	}
	lines = append(lines, fmt.Sprintf(
		"| **Total** | %s | **%d** | **%s** | **%s** | **%s** | **%s** | **%s** | **%s** | **%s (%.1f%%)** | **%.1f%%** | **%.1f%%** |",
		footRange, m.ConversationsCount, types.FmtInt(s.Calls),
		types.FmtCompact(float64(s.Total)),
		types.FmtCompact(float64(s.FreshIn)),
		types.FmtCompact(float64(s.CacheRead)),
		types.FmtCompact(float64(s.Output)),
		types.FmtCompact(float64(s.NonCached)),
		types.FmtUsd(s.CostUSD), s.PricedPct, s.CacheHitPct, s.SubagentSharePct,
	))
	if len(partialWeeks) > 0 {
		lines = append(lines, "", fmt.Sprintf("~ Partial model-tag coverage: %s.", strings.Join(partialWeeks, ", ")))
	}

	if len(payload.Models.Items) > 0 {
		sinceHdr := payload.Models.LabeledSinceUTC
		if sinceHdr == "" {
			sinceHdr = "start"
		}
		lines = append(lines,
			"",
			fmt.Sprintf("### Top Models (Since %s)", sinceHdr),
			"",
			"| Model | Sources | Convs | Calls | Total | Non-Cached | Output | Est. $ | Share % | Cost % | Cache % |",
			"| :--- | :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
		)
		limit := len(payload.Models.Items)
		if limit > 10 {
			limit = 10
		}
		for _, item := range payload.Models.Items[:limit] {
			mCostStr := "n/a"
			mCostShare := "n/a"
			if item.IsPriced {
				mCostStr = types.FmtUsd(item.CostUSD)
				mCostShare = fmt.Sprintf("%.1f%%", item.CostSharePct)
			}
			srcTags := make([]string, 0, len(item.Sources))
			for _, sid := range item.Sources {
				if sid == types.SourceOpenCode {
					srcTags = append(srcTags, "OC")
				} else {
					srcTags = append(srcTags, "AGY")
				}
			}
			srcJoined := strings.Join(srcTags, ",")
			if srcJoined == "" {
				srcJoined = "-"
			}
			lines = append(lines, fmt.Sprintf(
				"| `%s` | %s | %d | %s | %s | %s | %s | %s | %.1f%% | %s | %.1f%% |",
				item.Model, srcJoined, item.Convs, types.FmtInt(item.Calls),
				types.FmtCompact(float64(item.Total)),
				types.FmtCompact(float64(item.NonCached)),
				types.FmtCompact(float64(item.Output)),
				mCostStr, item.SharePct, mCostShare, item.CacheHitPct,
			))
		}
	}

	if len(payload.TopConversations) > 0 {
		lines = append(lines,
			"",
			"### Top 10 Conversations",
			"",
			"| Title | Depth | Model | Date | Calls | Total | Non-Cached | Output | Est. $ | Cache % |",
			"| :--- | :--- | :--- | :--- | ---: | ---: | ---: | ---: | ---: | ---: |",
		)
		limit := len(payload.TopConversations)
		if limit > 10 {
			limit = 10
		}
		for _, c := range payload.TopConversations[:limit] {
			depthLbl := "Root"
			if c.Depth != 0 {
				depthLbl = fmt.Sprintf("Sub L%d", c.Depth)
			}
			srcPrefix := "[AGY]"
			if c.Source == types.SourceOpenCode {
				srcPrefix = "[OC]"
			}
			safeTitle := strings.ReplaceAll(srcPrefix+" "+c.Title, "|", "/")
			if rTitle := []rune(safeTitle); len(rTitle) > 64 {
				safeTitle = string(rTitle[:64])
			}
			cCostStr := ""
			switch {
			case c.PricedTokens == 0:
				cCostStr = "n/a"
			case c.PricedPct < 99:
				cCostStr = types.FmtUsd(c.CostUSD) + "~"
			default:
				cCostStr = types.FmtUsd(c.CostUSD)
			}
			lines = append(lines, fmt.Sprintf(
				"| %s | %s | `%s` | %s | %s | %s | %s | %s | %s | %.1f%% |",
				safeTitle, depthLbl, c.PrimaryModel, c.LastDate,
				types.FmtInt(c.Calls),
				types.FmtCompact(float64(c.Total)),
				types.FmtCompact(float64(c.NonCached)),
				types.FmtCompact(float64(c.Output)),
				cCostStr, c.CacheHitPct,
			))
		}
	}

	return strings.Join(lines, "\n")
}
