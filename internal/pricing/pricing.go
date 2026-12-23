package pricing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/samuel-adekunle/token-usage/internal/types"
)

const (
	OpenCodeModelsURL       = "https://opencode.ai/inference/v1/models"
	OpenCodeGoModelsURL     = "https://opencode.ai/inference/go/v1/models"
	ModelsDevURL            = "https://models.dev/api.json"
	PricingCheckTTLSec      = 86400
	PricingRetryBackoffSec  = 3600
	defaultFetchTimeout     = 15 * time.Second
	maxUpstreamResponseSize = 64 << 20 // 64 MiB defensive cap for models.dev/api.json
)

var upstreamHTTPClient = &http.Client{
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		for _, prev := range via {
			if strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
				return fmt.Errorf("refusing redirect downgrade from %s to %s", prev.URL.Scheme, req.URL.Scheme)
			}
		}
		return nil
	},
}

var tzSuffixRe = regexp.MustCompile(`(?i)([zZ]|[+-]\d{2}:?\d{2})$`)
var tzNoColonRe = regexp.MustCompile(`([+-]\d{2})(\d{2})$`)

func ParseISOUTC(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	normalized := strings.Replace(s, " ", "T", 1)
	if !tzSuffixRe.MatchString(normalized) {
		normalized += "Z"
	} else if !strings.HasSuffix(strings.ToUpper(normalized), "Z") {
		if loc := tzNoColonRe.FindStringIndex(normalized); loc != nil && loc[1] == len(normalized) {
			normalized = tzNoColonRe.ReplaceAllString(normalized, "$1:$2")
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, normalized); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse("2006-01-02T15:04:05Z07:00", normalized); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

func EmptyLedger() types.PricingLedger {
	return types.PricingLedger{
		SchemaVersion:  1,
		LastCheckedUTC: "",
		LastCheckOK:    nil,
		LastError:      "",
		Models:         map[string][]types.RateScheduleEntry{},
		Anomalies:      []string{},
	}
}

func ReadLedger(ledgerPath string) types.PricingLedger {
	if ledgerPath == "" {
		return EmptyLedger()
	}
	data, err := os.ReadFile(ledgerPath)
	if err != nil {
		return EmptyLedger()
	}
	var ledger types.PricingLedger
	if err := json.Unmarshal(data, &ledger); err != nil {
		return EmptyLedger()
	}
	if ledger.SchemaVersion == 0 {
		ledger.SchemaVersion = 1
	}
	if ledger.Models == nil {
		ledger.Models = map[string][]types.RateScheduleEntry{}
	}
	if ledger.Anomalies == nil {
		ledger.Anomalies = []string{}
	}
	return ledger
}

func WriteFileAtomic(targetPath string, content []byte) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	base := filepath.Base(targetPath)
	tmp, err := os.CreateTemp(dir, "."+base+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func WriteLedger(ledgerPath string, ledger types.PricingLedger) error {
	if ledger.Models == nil {
		ledger.Models = map[string][]types.RateScheduleEntry{}
	}
	if ledger.Anomalies == nil {
		ledger.Anomalies = []string{}
	}
	data, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return WriteFileAtomic(ledgerPath, data)
}

type JSONFetcher func(ctx context.Context, url string, timeout time.Duration) (map[string]any, error)

func DefaultFetchJSONURL(ctx context.Context, url string, timeout time.Duration) (map[string]any, error) {
	if timeout <= 0 {
		timeout = defaultFetchTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "token-usage/1.0")
	req.Header.Set("Accept", "application/json")

	resp, err := upstreamHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, url)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamResponseSize+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxUpstreamResponseSize {
		return nil, fmt.Errorf("response too large fetching %s", url)
	}
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("invalid JSON from %s: %w", url, err)
	}
	if parsed == nil {
		return nil, fmt.Errorf("expected JSON object from %s", url)
	}
	return parsed, nil
}

type UpstreamCatalogs struct {
	OCCatalog        map[string]map[string]any
	OCGoCatalog      map[string]map[string]any
	ModelsDevCatalog map[string]any
}

func fetchOpenCodeCatalog(ctx context.Context, url string, fetcher JSONFetcher) (map[string]map[string]any, error) {
	payload, err := fetcher(ctx, url, defaultFetchTimeout)
	if err != nil {
		return nil, err
	}
	catalog := map[string]map[string]any{}
	if items, ok := payload["data"].([]any); ok {
		for _, rawItem := range items {
			if rec, ok := rawItem.(map[string]any); ok {
				if id, ok := rec["id"].(string); ok && id != "" {
					catalog[id] = rec
				}
			}
		}
	}
	return catalog, nil
}

func FetchUpstreamCatalogs(ctx context.Context, rawPricing types.RawPricing, fetcher JSONFetcher) (UpstreamCatalogs, error) {
	if fetcher == nil {
		fetcher = DefaultFetchJSONURL
	}
	providersNeeded := map[string]bool{}
	for _, spec := range rawPricing.Models {
		if spec != nil && spec.Upstream != nil && spec.Upstream.Provider != "" {
			providersNeeded[spec.Upstream.Provider] = true
		}
	}

	out := UpstreamCatalogs{
		OCCatalog:        map[string]map[string]any{},
		OCGoCatalog:      map[string]map[string]any{},
		ModelsDevCatalog: map[string]any{},
	}

	if providersNeeded["opencode"] {
		catalog, err := fetchOpenCodeCatalog(ctx, OpenCodeModelsURL, fetcher)
		if err != nil {
			return out, err
		}
		out.OCCatalog = catalog
	}

	if providersNeeded["opencode-go"] {
		catalog, err := fetchOpenCodeCatalog(ctx, OpenCodeGoModelsURL, fetcher)
		if err != nil {
			return out, err
		}
		out.OCGoCatalog = catalog
	}

	if providersNeeded["models.dev"] {
		payload, err := fetcher(ctx, ModelsDevURL, defaultFetchTimeout)
		if err != nil {
			return out, err
		}
		out.ModelsDevCatalog = payload
	}

	return out, nil
}

func asMap(val any) map[string]any {
	m, _ := val.(map[string]any)
	return m
}

func asFloat(val any) (float64, bool) {
	switch v := val.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func extractOpenCodeRate(item map[string]any) *types.NormalizedRate {
	if item == nil {
		return nil
	}
	costText := asMap(asMap(item["cost"])["text"])
	inObj := asMap(costText["input"])
	outObj := asMap(costText["output"])
	if inObj == nil || outObj == nil {
		return nil
	}
	if inObj["price"] == nil || outObj["price"] == nil {
		return nil
	}
	freshIn, okIn := asFloat(inObj["price"])
	output, okOut := asFloat(outObj["price"])
	if !okIn || !okOut {
		return nil
	}
	cacheRead := freshIn
	cacheReadOmitted := true
	cacheObj := asMap(inObj["cache"])
	if cacheObj != nil {
		if rawCR, hasCR := cacheObj["read"]; hasCR && rawCR != nil {
			cr, ok := asFloat(rawCR)
			if !ok {
				return nil
			}
			cacheRead = cr
			cacheReadOmitted = false
		}
	}
	rate := &types.NormalizedRate{
		FreshIn:          freshIn,
		CacheRead:        cacheRead,
		CacheReadOmitted: cacheReadOmitted,
		Output:           output,
	}
	if cacheObj != nil && cacheObj["write"] != nil {
		if cw, ok := asFloat(cacheObj["write"]); ok && cw > 0 {
			cwCopy := cw
			rate.CacheWrite = &cwCopy
		}
	}
	return rate
}

func ExtractUpstreamRate(specUpstream types.UpstreamSpec, catalogs UpstreamCatalogs) *types.NormalizedRate {
	provider := strings.TrimSpace(specUpstream.Provider)
	targetID := strings.TrimSpace(specUpstream.ID)
	if provider == "" || targetID == "" {
		return nil
	}

	switch provider {
	case "opencode":
		return extractOpenCodeRate(catalogs.OCCatalog[targetID])
	case "opencode-go":
		return extractOpenCodeRate(catalogs.OCGoCatalog[targetID])

	case "models.dev":
		slashIdx := strings.IndexByte(targetID, '/')
		if slashIdx <= 0 {
			return nil
		}
		provKey := targetID[:slashIdx]
		modelKey := targetID[slashIdx+1:]
		provModels := asMap(asMap(catalogs.ModelsDevCatalog[provKey])["models"])
		item := asMap(provModels[modelKey])
		if item == nil {
			return nil
		}
		cost := asMap(item["cost"])
		if cost == nil || cost["input"] == nil || cost["output"] == nil {
			return nil
		}
		freshIn, okIn := asFloat(cost["input"])
		output, okOut := asFloat(cost["output"])
		if !okIn || !okOut {
			return nil
		}
		cacheRead := freshIn
		cacheReadOmitted := true
		if rawCR, hasCR := cost["cache_read"]; hasCR && rawCR != nil {
			cr, ok := asFloat(rawCR)
			if !ok {
				return nil
			}
			cacheRead = cr
			cacheReadOmitted = false
		}
		rate := &types.NormalizedRate{
			FreshIn:          freshIn,
			CacheRead:        cacheRead,
			CacheReadOmitted: cacheReadOmitted,
			Output:           output,
		}
		if cost["cache_write"] != nil {
			if cw, ok := asFloat(cost["cache_write"]); ok && cw > 0 {
				cwCopy := cw
				rate.CacheWrite = &cwCopy
			}
		}
		return rate
	}

	return nil
}

func ValidateRateTransition(liveRate types.NormalizedRate, currentEntry *types.RateScheduleEntry, allowLargeJump bool) (bool, string) {
	vals := []float64{liveRate.FreshIn, liveRate.CacheRead, liveRate.Output}
	if liveRate.CacheWrite != nil {
		vals = append(vals, *liveRate.CacheWrite)
	}
	for _, v := range vals {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false, "non-finite rate value"
		}
	}
	if liveRate.FreshIn <= 0 || liveRate.FreshIn > 200 {
		return false, fmt.Sprintf("fresh_in out of bounds (0, 200]: %v", liveRate.FreshIn)
	}
	if liveRate.Output <= 0 || liveRate.Output > 1000 {
		return false, fmt.Sprintf("output out of bounds (0, 1000]: %v", liveRate.Output)
	}
	if liveRate.CacheRead < 0 || liveRate.CacheRead > liveRate.FreshIn+1e-9 {
		return false, fmt.Sprintf("cache_read (%v) invalid relative to fresh_in (%v)", liveRate.CacheRead, liveRate.FreshIn)
	}
	if liveRate.CacheWrite != nil {
		cw := *liveRate.CacheWrite
		if cw <= 0 || cw > 500 {
			return false, fmt.Sprintf("cache_write out of bounds (0, 500]: %v", cw)
		}
	}

	if currentEntry != nil && !allowLargeJump {
		if liveRate.CacheReadOmitted && currentEntry.CacheRead < currentEntry.FreshIn-1e-9 {
			return false, fmt.Sprintf("upstream omitted cache_read while active cache_read (%v) < fresh_in (%v)", currentEntry.CacheRead, currentEntry.FreshIn)
		}
		if liveRate.CacheWrite != nil && *liveRate.CacheWrite > 5*liveRate.FreshIn+1e-9 {
			return false, fmt.Sprintf("cache_write (%v) exceeds 5x fresh_in (%v); run sync-pricing --force if intentional", *liveRate.CacheWrite, liveRate.FreshIn)
		}
		checks := []struct {
			key  string
			oldV float64
			newV float64
		}{
			{"fresh_in", currentEntry.FreshIn, liveRate.FreshIn},
			{"output", currentEntry.Output, liveRate.Output},
		}
		if currentEntry.CacheRead > 0 {
			checks = append(checks, struct {
				key  string
				oldV float64
				newV float64
			}{"cache_read", currentEntry.CacheRead, liveRate.CacheRead})
		}
		if currentEntry.CacheWrite != nil && *currentEntry.CacheWrite > 0 && liveRate.CacheWrite != nil && *liveRate.CacheWrite > 0 {
			checks = append(checks, struct {
				key  string
				oldV float64
				newV float64
			}{"cache_write", *currentEntry.CacheWrite, *liveRate.CacheWrite})
		}
		for _, c := range checks {
			if c.oldV > 0 {
				ratio := c.newV / c.oldV
				if ratio < 0.1 || ratio > 10.0 {
					return false, fmt.Sprintf("%s ratio jump outside 0.1x..10x (%v -> %v); run sync-pricing --force if intentional", c.key, c.oldV, c.newV)
				}
			}
		}
	}
	return true, ""
}

func RatesDiffer(live types.NormalizedRate, active types.RateScheduleEntry) bool {
	if math.Abs(live.FreshIn-active.FreshIn) > 1e-6 {
		return true
	}
	if math.Abs(live.CacheRead-active.CacheRead) > 1e-6 {
		return true
	}
	if math.Abs(live.Output-active.Output) > 1e-6 {
		return true
	}
	liveCW := live.FreshIn
	if live.CacheWrite != nil {
		liveCW = *live.CacheWrite
	}
	activeCW := active.FreshIn
	if active.CacheWrite != nil {
		activeCW = *active.CacheWrite
	}
	return math.Abs(liveCW-activeCW) > 1e-6
}

func cloneOver200K(src *types.Over200KRate) *types.Over200KRate {
	if src == nil {
		return nil
	}
	cp := *src
	if src.CacheWrite != nil {
		cw := *src.CacheWrite
		cp.CacheWrite = &cw
	}
	return &cp
}

func cloneScheduleEntry(src types.RateScheduleEntry) types.RateScheduleEntry {
	cp := src
	if src.CacheWrite != nil {
		cw := *src.CacheWrite
		cp.CacheWrite = &cw
	}
	cp.Over200K = cloneOver200K(src.Over200K)
	return cp
}

func cleanScheduleEntry(entry types.RateScheduleEntry) types.RateScheduleEntry {
	out := types.RateScheduleEntry{
		EffectiveFrom: entry.EffectiveFrom,
		FreshIn:       entry.FreshIn,
		CacheRead:     entry.CacheRead,
		Output:        entry.Output,
		Note:          entry.Note,
		Over200K:      cloneOver200K(entry.Over200K),
	}
	if entry.CacheWrite != nil {
		cw := *entry.CacheWrite
		out.CacheWrite = &cw
	}
	return out
}

func MergeSchedules(baseSchedule, ledgerEntries []types.RateScheduleEntry) []types.RateScheduleEntry {
	byDate := map[string]types.RateScheduleEntry{}
	for _, item := range baseSchedule {
		if item.EffectiveFrom != "" {
			byDate[item.EffectiveFrom] = cloneScheduleEntry(item)
		}
	}
	for _, item := range ledgerEntries {
		if item.EffectiveFrom != "" {
			byDate[item.EffectiveFrom] = cloneScheduleEntry(item)
		}
	}
	out := make([]types.RateScheduleEntry, 0, len(byDate))
	for _, item := range byDate {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].EffectiveFrom < out[j].EffectiveFrom
	})
	return out
}

func ActiveScheduleEntry(schedule []types.RateScheduleEntry, dayISO string) *types.RateScheduleEntry {
	if len(schedule) == 0 {
		return nil
	}
	idx := 0
	for i := range schedule {
		if schedule[i].EffectiveFrom <= dayISO {
			idx = i
		} else {
			break
		}
	}
	res := cloneScheduleEntry(schedule[idx])
	return &res
}

func activeExactEntry(entries []types.ExactMappingEntry, dayISO string) *types.ExactMappingEntry {
	if len(entries) == 0 {
		return nil
	}
	idx := 0
	for i := range entries {
		if entries[i].EffectiveFrom <= dayISO {
			idx = i
		} else {
			break
		}
	}
	res := entries[idx]
	return &res
}

type RefreshLedgerOptions struct {
	CheckUpstream bool
	Force         bool
	Now           time.Time
	Fetcher       JSONFetcher
}

func MaybeRefreshPricingLedger(ctx context.Context, rawPricing types.RawPricing, ledgerPath string, opts RefreshLedgerOptions) types.PricingLedger {
	ledger := ReadLedger(ledgerPath)
	if !opts.CheckUpstream || ledgerPath == "" {
		return ledger
	}

	nowUTC := opts.Now.UTC()
	if opts.Now.IsZero() {
		nowUTC = time.Now().UTC()
	}
	nowISO := types.FormatUTCISOSeconds(nowUTC)
	todayISO := types.FormatUTCDay(nowUTC)

	ttl := int64(PricingRetryBackoffSec)
	if ledger.LastCheckOK != nil && *ledger.LastCheckOK {
		ttl = PricingCheckTTLSec
	}
	if !opts.Force {
		if lastDT, ok := ParseISOUTC(ledger.LastCheckedUTC); ok {
			if nowUTC.Sub(lastDT).Seconds() < float64(ttl) {
				return ledger
			}
		}
	}

	catalogs, err := FetchUpstreamCatalogs(ctx, rawPricing, opts.Fetcher)
	if err != nil {
		okFalse := false
		ledger.LastCheckedUTC = nowISO
		ledger.LastCheckOK = &okFalse
		ledger.LastError = err.Error()
		if werr := WriteLedger(ledgerPath, ledger); werr != nil {
			fmt.Fprintf(os.Stderr, "pricing: warning: failed writing ledger %q: %v\n", ledgerPath, werr)
		}
		return ledger
	}

	anomalies := []string{}
	if ledger.Models == nil {
		ledger.Models = map[string][]types.RateScheduleEntry{}
	}
	families := make([]string, 0, len(rawPricing.Models))
	for fam := range rawPricing.Models {
		families = append(families, fam)
	}
	sort.Strings(families)

	for _, family := range families {
		spec := rawPricing.Models[family]
		if spec == nil || spec.Upstream == nil {
			continue
		}
		up := *spec.Upstream
		live := ExtractUpstreamRate(up, catalogs)
		if live == nil {
			anomalies = append(anomalies, fmt.Sprintf("%s: missing from upstream %s:%s", family, up.Provider, up.ID))
			continue
		}
		merged := MergeSchedules(spec.Schedule, ledger.Models[family])
		active := ActiveScheduleEntry(merged, todayISO)
		if active == nil || RatesDiffer(*live, *active) {
			if ok, reason := ValidateRateTransition(*live, active, false); ok {
				newEntry := types.RateScheduleEntry{
					EffectiveFrom: todayISO,
					FreshIn:       live.FreshIn,
					CacheRead:     live.CacheRead,
					Output:        live.Output,
					Note:          fmt.Sprintf("Auto-detected upstream update (%s:%s)", up.Provider, up.ID),
					DetectedAtUTC: nowISO,
				}
				if live.CacheWrite != nil {
					cw := *live.CacheWrite
					newEntry.CacheWrite = &cw
				}
				if active != nil && active.Over200K != nil {
					newEntry.Over200K = cloneOver200K(active.Over200K)
				}
				existing := make([]types.RateScheduleEntry, 0, len(ledger.Models[family])+1)
				for _, e := range ledger.Models[family] {
					if e.EffectiveFrom != "" && e.EffectiveFrom != todayISO {
						existing = append(existing, e)
					}
				}
				existing = append(existing, newEntry)
				sort.Slice(existing, func(i, j int) bool {
					return existing[i].EffectiveFrom < existing[j].EffectiveFrom
				})
				ledger.Models[family] = existing
			} else {
				anomalies = append(anomalies, fmt.Sprintf("%s: %s", family, reason))
			}
		}
	}

	okTrue := true
	ledger.LastCheckedUTC = nowISO
	ledger.LastCheckOK = &okTrue
	ledger.LastError = ""
	ledger.Anomalies = anomalies
	if werr := WriteLedger(ledgerPath, ledger); werr != nil {
		fmt.Fprintf(os.Stderr, "pricing: warning: failed writing ledger %q: %v\n", ledgerPath, werr)
	}
	return ledger
}

func LoadPricing(ctx context.Context, pricingPath, ledgerPath string, opts RefreshLedgerOptions) (types.PricingConfig, error) {
	data, err := os.ReadFile(pricingPath)
	if err != nil {
		return types.PricingConfig{}, err
	}
	var raw types.RawPricing
	if err := json.Unmarshal(data, &raw); err != nil {
		return types.PricingConfig{}, err
	}

	ledger := MaybeRefreshPricingLedger(ctx, raw, ledgerPath, opts)

	exact := map[string]types.ExactMapping{}
	for k, v := range raw.Exact {
		if len(v.Entries) > 0 {
			filtered := make([]types.ExactMappingEntry, 0, len(v.Entries))
			for _, item := range v.Entries {
				if item.Family != "" {
					filtered = append(filtered, item)
				}
			}
			sort.Slice(filtered, func(i, j int) bool {
				return filtered[i].EffectiveFrom < filtered[j].EffectiveFrom
			})
			if len(filtered) > 0 {
				exact[k] = types.ExactMapping{Entries: filtered}
			}
		} else if v.Family != "" {
			exact[k] = types.ExactMapping{Family: v.Family}
		}
	}

	models := map[string]types.LoadedModelSpec{}
	ledgerPending := []types.LedgerPendingUpdate{}

	families := make([]string, 0, len(raw.Models))
	for fam := range raw.Models {
		families = append(families, fam)
	}
	sort.Strings(families)

	for _, prefix := range families {
		spec := raw.Models[prefix]
		if spec == nil {
			continue
		}
		baseByDate := map[string]types.RateScheduleEntry{}
		for _, item := range spec.Schedule {
			if item.EffectiveFrom != "" {
				baseByDate[item.EffectiveFrom] = item
			}
		}
		for _, lEntry := range ledger.Models[prefix] {
			if lEntry.EffectiveFrom == "" {
				continue
			}
			baseItem, ok := baseByDate[lEntry.EffectiveFrom]
			live := types.NormalizedRate{
				FreshIn:    lEntry.FreshIn,
				CacheRead:  lEntry.CacheRead,
				Output:     lEntry.Output,
				CacheWrite: lEntry.CacheWrite,
			}
			if !ok || RatesDiffer(live, baseItem) {
				ledgerPending = append(ledgerPending, types.LedgerPendingUpdate{
					Family:        prefix,
					EffectiveFrom: lEntry.EffectiveFrom,
					FreshIn:       lEntry.FreshIn,
					CacheRead:     lEntry.CacheRead,
					Output:        lEntry.Output,
				})
			}
		}
		label := spec.Label
		if label == "" {
			label = prefix
		}
		models[prefix] = types.LoadedModelSpec{
			Label:    label,
			Schedule: MergeSchedules(spec.Schedule, ledger.Models[prefix]),
		}
	}

	sortedPrefixes := make([]string, 0, len(models))
	for k := range models {
		sortedPrefixes = append(sortedPrefixes, k)
	}
	sort.Slice(sortedPrefixes, func(i, j int) bool {
		if len(sortedPrefixes[i]) != len(sortedPrefixes[j]) {
			return len(sortedPrefixes[i]) > len(sortedPrefixes[j])
		}
		return sortedPrefixes[i] < sortedPrefixes[j]
	})

	anomalies := make([]string, len(ledger.Anomalies))
	copy(anomalies, ledger.Anomalies)

	return types.PricingConfig{
		Path:                 pricingPath,
		LedgerPath:           ledgerPath,
		LedgerLastCheckedUTC: ledger.LastCheckedUTC,
		LedgerPending:        ledgerPending,
		LedgerAnomalies:      anomalies,
		Exact:                exact,
		Models:               models,
		SortedPrefixes:       sortedPrefixes,
	}, nil
}

func MatchModelFamily(pricing types.PricingConfig, name, dayISO string) string {
	if name == "" {
		return ""
	}
	family := ""
	if target, ok := pricing.Exact[name]; ok {
		if len(target.Entries) > 0 {
			if dayISO != "" {
				if entry := activeExactEntry(target.Entries, dayISO); entry != nil {
					family = entry.Family
				}
			} else {
				family = target.Entries[len(target.Entries)-1].Family
			}
		} else {
			family = target.Family
		}
	}
	if family != "" {
		if _, ok := pricing.Models[family]; ok {
			return family
		}
	}
	for _, prefix := range pricing.SortedPrefixes {
		if strings.HasSuffix(prefix, "/") {
			if strings.HasPrefix(name, prefix) && len(name) > len(prefix) {
				return prefix
			}
		} else if name == prefix || strings.HasPrefix(name, prefix+"-") {
			return prefix
		}
	}
	return ""
}

func ResolveRateEntry(pricing types.PricingConfig, modelName, dayISO string, promptTokens int64) *types.NormalizedRate {
	if modelName == "" {
		return nil
	}
	family := MatchModelFamily(pricing, modelName, dayISO)
	if family == "" {
		if slashIdx := strings.IndexByte(modelName, '/'); slashIdx >= 0 {
			family = MatchModelFamily(pricing, modelName[slashIdx+1:], dayISO)
		}
	}
	if family == "" {
		return nil
	}
	spec, ok := pricing.Models[family]
	if !ok {
		return nil
	}
	entry := ActiveScheduleEntry(spec.Schedule, dayISO)
	if entry == nil {
		return nil
	}
	if promptTokens > 200_000 && entry.Over200K != nil {
		r := &types.NormalizedRate{
			FreshIn:   entry.Over200K.FreshIn,
			CacheRead: entry.Over200K.CacheRead,
			Output:    entry.Over200K.Output,
		}
		if entry.Over200K.CacheWrite != nil {
			cw := *entry.Over200K.CacheWrite
			r.CacheWrite = &cw
		}
		return r
	}
	r := &types.NormalizedRate{
		FreshIn:   entry.FreshIn,
		CacheRead: entry.CacheRead,
		Output:    entry.Output,
	}
	if entry.CacheWrite != nil {
		cw := *entry.CacheWrite
		r.CacheWrite = &cw
	}
	return r
}

func CalcStepCost(pricing types.PricingConfig, modelName, dayISO string, freshIn, cacheRead, output, cacheWrite int64) *types.StepCost {
	rate := ResolveRateEntry(pricing, modelName, dayISO, freshIn+cacheRead)
	if rate == nil {
		return nil
	}
	rIn := rate.FreshIn
	rCW := rIn
	if rate.CacheWrite != nil {
		rCW = *rate.CacheWrite
	}
	rCR := rate.CacheRead
	rOut := rate.Output
	rawIn := freshIn - cacheWrite
	if rawIn < 0 {
		rawIn = 0
	}
	savedPerToken := rIn - rCR
	if savedPerToken < 0 {
		savedPerToken = 0
	}
	return &types.StepCost{
		CostIn:    (float64(rawIn)*rIn + float64(cacheWrite)*rCW) / 1_000_000.0,
		CostCr:    (float64(cacheRead) * rCR) / 1_000_000.0,
		CostOut:   (float64(output) * rOut) / 1_000_000.0,
		CostSaved: (float64(cacheRead) * savedPerToken) / 1_000_000.0,
	}
}

func fmtRateTuple(entry *types.RateScheduleEntry, live *types.NormalizedRate) string {
	switch {
	case live != nil:
		return fmt.Sprintf("$%s / $%s / $%s", fmtRateNum(live.FreshIn), fmtRateNum(live.CacheRead), fmtRateNum(live.Output))
	case entry != nil:
		return fmt.Sprintf("$%s / $%s / $%s", fmtRateNum(entry.FreshIn), fmtRateNum(entry.CacheRead), fmtRateNum(entry.Output))
	default:
		return "n/a"
	}
}

func fmtRateNum(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func schedulesEqual(a, b []types.RateScheduleEntry) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return string(ja) == string(jb)
}

type SyncPricingOptions struct {
	DryRun  bool
	Force   bool
	Now     time.Time
	Fetcher JSONFetcher
}

type SyncPricingResult struct {
	ExitCode  int
	Report    string
	Anomalies []string
	Changed   bool
}

func SyncPricing(ctx context.Context, pricingPath, ledgerPath string, opts SyncPricingOptions) SyncPricingResult {
	data, err := os.ReadFile(pricingPath)
	if err != nil {
		msg := err.Error()
		return SyncPricingResult{
			ExitCode:  1,
			Report:    "Error: failed reading pricing file: " + msg,
			Anomalies: []string{msg},
		}
	}
	var rawPricing types.RawPricing
	if err := json.Unmarshal(data, &rawPricing); err != nil {
		msg := err.Error()
		return SyncPricingResult{
			ExitCode:  1,
			Report:    "Error: failed parsing pricing file: " + msg,
			Anomalies: []string{msg},
		}
	}
	ledger := ReadLedger(ledgerPath)

	catalogs, err := FetchUpstreamCatalogs(ctx, rawPricing, opts.Fetcher)
	if err != nil {
		msg := err.Error()
		return SyncPricingResult{
			ExitCode:  1,
			Report:    "Error: failed fetching upstream pricing catalogs: " + msg,
			Anomalies: []string{msg},
		}
	}

	nowUTC := opts.Now.UTC()
	if opts.Now.IsZero() {
		nowUTC = time.Now().UTC()
	}
	nowISO := types.FormatUTCISOSeconds(nowUTC)
	todayISO := types.FormatUTCDay(nowUTC)

	anomalies := []string{}
	blockedFamilies := map[string]bool{}
	type row [4]string
	rows := []row{}
	changed := false

	families := make([]string, 0, len(rawPricing.Models))
	for fam := range rawPricing.Models {
		families = append(families, fam)
	}
	sort.Strings(families)

	for _, family := range families {
		spec := rawPricing.Models[family]
		if spec == nil {
			continue
		}
		baseSched := make([]types.RateScheduleEntry, 0, len(spec.Schedule))
		for _, x := range spec.Schedule {
			if x.EffectiveFrom != "" {
				baseSched = append(baseSched, cleanScheduleEntry(x))
			}
		}
		famLedger := make([]types.RateScheduleEntry, 0, len(ledger.Models[family]))
		for _, x := range ledger.Models[family] {
			if x.EffectiveFrom != "" {
				famLedger = append(famLedger, x)
			}
		}
		merged := MergeSchedules(baseSched, famLedger)
		candidateSched := make([]types.RateScheduleEntry, 0, len(merged))
		for _, x := range merged {
			candidateSched = append(candidateSched, cleanScheduleEntry(x))
		}
		promoted := !schedulesEqual(candidateSched, baseSched)
		baseActive := ActiveScheduleEntry(baseSched, todayISO)

		blocked := false
		if spec.Upstream != nil {
			up := *spec.Upstream
			live := ExtractUpstreamRate(up, catalogs)
			if live == nil {
				anomalies = append(anomalies, fmt.Sprintf("%s: missing from upstream %s:%s", family, up.Provider, up.ID))
				rows = append(rows, row{family, fmtRateTuple(baseActive, nil), "MISSING", "blocked (missing)"})
				blocked = true
			} else {
				liveStr := fmtRateTuple(nil, live)
				active := ActiveScheduleEntry(candidateSched, todayISO)
				status := ""
				if active == nil || RatesDiffer(*live, *active) {
					if ok, reason := ValidateRateTransition(*live, active, opts.Force); ok {
						newEntry := types.RateScheduleEntry{
							EffectiveFrom: todayISO,
							FreshIn:       live.FreshIn,
							CacheRead:     live.CacheRead,
							Output:        live.Output,
							Note:          fmt.Sprintf("Synced from upstream (%s:%s)", up.Provider, up.ID),
						}
						if live.CacheWrite != nil {
							cw := *live.CacheWrite
							newEntry.CacheWrite = &cw
						}
						if active != nil && active.Over200K != nil {
							newEntry.Over200K = cloneOver200K(active.Over200K)
						}
						next := make([]types.RateScheduleEntry, 0, len(candidateSched)+1)
						for _, e := range candidateSched {
							if e.EffectiveFrom != todayISO {
								next = append(next, e)
							}
						}
						next = append(next, newEntry)
						sort.Slice(next, func(i, j int) bool {
							return next[i].EffectiveFrom < next[j].EffectiveFrom
						})
						candidateSched = next
						if opts.DryRun {
							status = "updated (dry-run)"
						} else {
							status = "updated"
						}
					} else {
						anomalies = append(anomalies, fmt.Sprintf("%s: %s", family, reason))
						rows = append(rows, row{family, fmtRateTuple(baseActive, nil), liveStr, "blocked (anomaly)"})
						blocked = true
						status = "blocked"
					}
				} else if promoted {
					if opts.DryRun {
						status = "promoted from ledger (dry-run)"
					} else {
						status = "promoted from ledger"
					}
				} else {
					status = "unchanged"
				}
				if !blocked {
					rows = append(rows, row{family, fmtRateTuple(baseActive, nil), liveStr, status})
				}
			}
		} else {
			status := "static (no upstream)"
			if promoted {
				if opts.DryRun {
					status = "promoted from ledger (dry-run)"
				} else {
					status = "promoted from ledger"
				}
			}
			rows = append(rows, row{family, fmtRateTuple(baseActive, nil), "-", status})
		}

		if blocked {
			blockedFamilies[family] = true
		} else if !schedulesEqual(candidateSched, baseSched) {
			spec.Schedule = candidateSched
			changed = true
		}
	}

	lines := []string{
		fmt.Sprintf("**Upstream pricing sync check (%s):**", todayISO),
		"",
		"| Family | pricing.json Active (In / CR / Out) | Live Upstream (In / CR / Out) | Status |",
		"| :--- | :--- | :--- | :--- |",
	}
	for _, r := range rows {
		lines = append(lines, fmt.Sprintf("| `%s` | %s | %s | %s |", r[0], r[1], r[2], r[3]))
	}
	if len(anomalies) > 0 {
		lines = append(lines, "", "**Anomalies:**")
		for _, a := range anomalies {
			lines = append(lines, "- "+a)
		}
	}

	if !opts.DryRun {
		if changed {
			out, err := json.MarshalIndent(rawPricing, "", "  ")
			if err != nil {
				return SyncPricingResult{
					ExitCode:  1,
					Report:    "Error: failed encoding updated pricing.json: " + err.Error(),
					Anomalies: append(anomalies, err.Error()),
				}
			}
			out = append(out, '\n')
			if err := WriteFileAtomic(pricingPath, out); err != nil {
				return SyncPricingResult{
					ExitCode:  1,
					Report:    "Error: failed writing updated pricing.json: " + err.Error(),
					Anomalies: append(anomalies, err.Error()),
				}
			}
			lines = append(lines, "", fmt.Sprintf("Updated %s.", pricingPath))
		}
		preservedModels := map[string][]types.RateScheduleEntry{}
		for family := range blockedFamilies {
			if famEntries := ledger.Models[family]; len(famEntries) > 0 {
				preservedModels[family] = famEntries
			}
		}
		okTrue := true
		newLedger := types.PricingLedger{
			SchemaVersion:  1,
			LastCheckedUTC: nowISO,
			LastCheckOK:    &okTrue,
			LastError:      "",
			Models:         preservedModels,
			Anomalies:      anomalies,
		}
		if werr := WriteLedger(ledgerPath, newLedger); werr != nil {
			msg := fmt.Sprintf("failed writing ledger %q: %v", ledgerPath, werr)
			anomalies = append(anomalies, msg)
			lines = append(lines, "", "Error: "+msg)
		}
	}

	exitCode := 0
	if len(anomalies) > 0 {
		exitCode = 1
	}
	return SyncPricingResult{
		ExitCode:  exitCode,
		Report:    strings.Join(lines, "\n"),
		Anomalies: anomalies,
		Changed:   changed,
	}
}
