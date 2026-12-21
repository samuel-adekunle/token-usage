package types

import (
	"encoding/json"
	"strings"
)

type SourceId = string

const (
	SourceAntigravity SourceId = "antigravity"
	SourceOpenCode    SourceId = "opencode"
	SourceAll         SourceId = "all"
)

const (
	Window7d  = "7d"
	Window30d = "30d"
	Window90d = "90d"
	WindowAll = "all"
)

func ParseWindowFilter(raw string) (window string, days int, ok bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", WindowAll:
		return WindowAll, 0, true
	case Window7d:
		return Window7d, 7, true
	case Window30d:
		return Window30d, 30, true
	case Window90d:
		return Window90d, 90, true
	default:
		return "", 0, false
	}
}

type Over200KRate struct {
	FreshIn    float64  `json:"fresh_in"`
	CacheWrite *float64 `json:"cache_write,omitempty"`
	CacheRead  float64  `json:"cache_read"`
	Output     float64  `json:"output"`
}

type RateScheduleEntry struct {
	EffectiveFrom string        `json:"effective_from"`
	FreshIn       float64       `json:"fresh_in"`
	CacheWrite    *float64      `json:"cache_write,omitempty"`
	CacheRead     float64       `json:"cache_read"`
	Output        float64       `json:"output"`
	Note          string        `json:"note,omitempty"`
	Over200K      *Over200KRate `json:"over_200k,omitempty"`
	DetectedAtUTC string        `json:"detected_at_utc,omitempty"`
}

type UpstreamSpec struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
}

type ExactMappingEntry struct {
	EffectiveFrom string `json:"effective_from"`
	Family        string `json:"family"`
}

// ExactMapping decodes either a bare family string or an effective-dated array.
type ExactMapping struct {
	Family  string
	Entries []ExactMappingEntry
}

func (m ExactMapping) MarshalJSON() ([]byte, error) {
	if len(m.Entries) > 0 {
		return json.Marshal(m.Entries)
	}
	return json.Marshal(m.Family)
}

func (m *ExactMapping) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		m.Family = s
		m.Entries = nil
		return nil
	}
	var entries []ExactMappingEntry
	if err := json.Unmarshal(data, &entries); err == nil {
		m.Family = ""
		m.Entries = entries
		return nil
	}
	return json.Unmarshal(data, &s)
}

type RawModelSpec struct {
	Label    string              `json:"label,omitempty"`
	Upstream *UpstreamSpec       `json:"upstream,omitempty"`
	Schedule []RateScheduleEntry `json:"schedule"`
}

type RawPricing struct {
	SchemaVersion int                      `json:"schema_version,omitempty"`
	Currency      string                   `json:"currency,omitempty"`
	Unit          string                   `json:"unit,omitempty"`
	Exact         map[string]ExactMapping  `json:"exact,omitempty"`
	Models        map[string]*RawModelSpec `json:"models,omitempty"`
}

type PricingLedger struct {
	SchemaVersion  int                            `json:"schema_version"`
	LastCheckedUTC string                         `json:"last_checked_utc"`
	LastCheckOK    *bool                          `json:"last_check_ok"`
	LastError      string                         `json:"last_error"`
	Models         map[string][]RateScheduleEntry `json:"models"`
	Anomalies      []string                       `json:"anomalies"`
}

type LedgerPendingUpdate struct {
	Family        string  `json:"family"`
	EffectiveFrom string  `json:"effective_from"`
	FreshIn       float64 `json:"fresh_in"`
	CacheRead     float64 `json:"cache_read"`
	Output        float64 `json:"output"`
}

type LoadedModelSpec struct {
	Label    string
	Schedule []RateScheduleEntry
}

type PricingConfig struct {
	Path                 string
	LedgerPath           string
	LedgerLastCheckedUTC string
	LedgerPending        []LedgerPendingUpdate
	LedgerAnomalies      []string
	Exact                map[string]ExactMapping
	Models               map[string]LoadedModelSpec
	SortedPrefixes       []string
}

type NormalizedRate struct {
	FreshIn          float64
	CacheRead        float64
	CacheReadOmitted bool
	Output           float64
	CacheWrite       *float64
}

type StepCost struct {
	CostIn    float64
	CostCr    float64
	CostOut   float64
	CostSaved float64
}

type StepRecord struct {
	Source       string  `json:"source"`
	CID          string  `json:"cid"`
	DisplayID    string  `json:"display_id"`
	TsMs         int64   `json:"ts_ms"`
	TsISO        string  `json:"ts_iso"`
	DayKey       string  `json:"day_key"`
	ISOWeek      string  `json:"iso_week"`
	Weekday      int     `json:"weekday"`
	Hour         int     `json:"hour"`
	FreshIn      int64   `json:"fresh_in"`
	CacheWrite   int64   `json:"cache_write"`
	CacheRead    int64   `json:"cache_read"`
	Output       int64   `json:"output"`
	Reasoning    int64   `json:"reasoning"`
	Total        int64   `json:"total"`
	NonCached    int64   `json:"non_cached"`
	IsSubagent   bool    `json:"is_subagent"`
	Depth        int     `json:"depth"`
	Title        string  `json:"title"`
	IsCheckpoint bool    `json:"is_checkpoint"`
	IsLabeled    bool    `json:"is_labeled"`
	ModelName    string  `json:"model_name"`
	CostIn       float64 `json:"cost_in"`
	CostCr       float64 `json:"cost_cr"`
	CostOut      float64 `json:"cost_out"`
	CostSaved    float64 `json:"cost_saved"`
	PricedTokens int64   `json:"priced_tokens"`
	IsPriced     bool    `json:"is_priced"`
}

type LoadStepsResult struct {
	Steps        []StepRecord
	ScannedCount int
	BadLines     int
}

type UnpricedModelInfo struct {
	Model  string `json:"model"`
	Calls  int64  `json:"calls"`
	Tokens int64  `json:"tokens"`
}

type SourceBucketSummary struct {
	Convs     int64   `json:"convs"`
	Calls     int64   `json:"calls"`
	Total     int64   `json:"total"`
	FreshIn   int64   `json:"fresh_in"`
	CacheRead int64   `json:"cache_read"`
	Output    int64   `json:"output"`
	NonCached int64   `json:"non_cached"`
	CostUSD   float64 `json:"cost_usd"`
	SharePct  float64 `json:"share_pct"`
}

type CheckpointSummary struct {
	Calls     int64 `json:"calls"`
	Total     int64 `json:"total"`
	FreshIn   int64 `json:"fresh_in"`
	CacheRead int64 `json:"cache_read"`
	Output    int64 `json:"output"`
}

type DashboardMeta struct {
	Source                        string                `json:"source"`
	Window                        string                `json:"window,omitempty"`
	GeneratedAtUTC                string                `json:"generated_at_utc"`
	EarliestUTC                   string                `json:"earliest_utc"`
	LatestUTC                     string                `json:"latest_utc"`
	ConversationsCount            int64                 `json:"conversations_count"`
	AntigravityConversationsCount int64                 `json:"antigravity_conversations_count"`
	OpenCodeSessionsCount         int64                 `json:"opencode_sessions_count"`
	TranscriptFilesCount          int                   `json:"transcript_files_count"`
	OpenCodeSessionsScanned       int                   `json:"opencode_sessions_scanned"`
	OpenCodeDBPresent             bool                  `json:"opencode_db_present"`
	BadLines                      int                   `json:"bad_lines"`
	ModelLabelStartUTC            string                `json:"model_label_start_utc"`
	PricingFile                   string                `json:"pricing_file"`
	PricingLedgerFile             string                `json:"pricing_ledger_file"`
	LedgerLastCheckedUTC          string                `json:"ledger_last_checked_utc"`
	LedgerPendingUpdates          []LedgerPendingUpdate `json:"ledger_pending_updates"`
	LedgerAnomalies               []string              `json:"ledger_anomalies"`
	UnpricedModels                []UnpricedModelInfo   `json:"unpriced_models"`
}

type DashboardSummary struct {
	Total               int64                          `json:"total"`
	FreshIn             int64                          `json:"fresh_in"`
	CacheRead           int64                          `json:"cache_read"`
	Output              int64                          `json:"output"`
	NonCached           int64                          `json:"non_cached"`
	Calls               int64                          `json:"calls"`
	CacheHitPct         float64                        `json:"cache_hit_pct"`
	SubagentSharePct    float64                        `json:"subagent_share_pct"`
	AvgTokensPerCall    int64                          `json:"avg_tokens_per_call"`
	MedianTokensPerCall int64                          `json:"median_tokens_per_call"`
	AvgCallsPerConv     float64                        `json:"avg_calls_per_conv"`
	CostUSD             float64                        `json:"cost_usd"`
	CostIn              float64                        `json:"cost_in"`
	CostCr              float64                        `json:"cost_cr"`
	CostOut             float64                        `json:"cost_out"`
	CostCacheSaved      float64                        `json:"cost_cache_saved"`
	PricedTokens        int64                          `json:"priced_tokens"`
	PricedPct           float64                        `json:"priced_pct"`
	BySource            map[string]SourceBucketSummary `json:"by_source"`
	Checkpoint          CheckpointSummary              `json:"checkpoint"`
}

type RollingWindowItem struct {
	Days           int     `json:"days"`
	Total          int64   `json:"total"`
	FreshIn        int64   `json:"fresh_in"`
	CacheRead      int64   `json:"cache_read"`
	Output         int64   `json:"output"`
	NonCached      int64   `json:"non_cached"`
	Calls          int64   `json:"calls"`
	Convs          int64   `json:"convs"`
	TotalWk        int64   `json:"total_wk"`
	NonCachedWk    int64   `json:"non_cached_wk"`
	FreshInWk      int64   `json:"fresh_in_wk"`
	CacheReadWk    int64   `json:"cache_read_wk"`
	OutputWk       int64   `json:"output_wk"`
	CallsWk        int64   `json:"calls_wk"`
	CostUSD        float64 `json:"cost_usd"`
	CostIn         float64 `json:"cost_in"`
	CostCr         float64 `json:"cost_cr"`
	CostOut        float64 `json:"cost_out"`
	CostCacheSaved float64 `json:"cost_cache_saved"`
	CostWk         float64 `json:"cost_wk"`
	CostInWk       float64 `json:"cost_in_wk"`
	CostCrWk       float64 `json:"cost_cr_wk"`
	CostOutWk      float64 `json:"cost_out_wk"`
	PricedTokens   int64   `json:"priced_tokens"`
	PricedPct      float64 `json:"priced_pct"`
}

type WeeklyItem struct {
	Week             string  `json:"week"`
	ShortWeek        string  `json:"short_week"`
	StartDate        string  `json:"start_date"`
	EndDate          string  `json:"end_date"`
	Label            string  `json:"label"`
	ElapsedPct       float64 `json:"elapsed_pct"`
	IsPartial        bool    `json:"is_partial"`
	Convs            int64   `json:"convs"`
	Calls            int64   `json:"calls"`
	Total            int64   `json:"total"`
	FreshIn          int64   `json:"fresh_in"`
	CacheRead        int64   `json:"cache_read"`
	Output           int64   `json:"output"`
	NonCached        int64   `json:"non_cached"`
	CacheHitPct      float64 `json:"cache_hit_pct"`
	RootTotal        int64   `json:"root_total"`
	SubagentTotal    int64   `json:"subagent_total"`
	SubagentSharePct float64 `json:"subagent_share_pct"`
	CheckpointCalls  int64   `json:"checkpoint_calls"`
	CheckpointTotal  int64   `json:"checkpoint_total"`
	CostUSD          float64 `json:"cost_usd"`
	CostIn           float64 `json:"cost_in"`
	CostCr           float64 `json:"cost_cr"`
	CostOut          float64 `json:"cost_out"`
	CostCacheSaved   float64 `json:"cost_cache_saved"`
	PricedTokens     int64   `json:"priced_tokens"`
	PricedPct        float64 `json:"priced_pct"`
	AgyTotal         int64   `json:"agy_total"`
	OcTotal          int64   `json:"oc_total"`
	AgyCalls         int64   `json:"agy_calls"`
	OcCalls          int64   `json:"oc_calls"`
	AgyCostUSD       float64 `json:"agy_cost_usd"`
	OcCostUSD        float64 `json:"oc_cost_usd"`
}

type DailyItem struct {
	Date         string  `json:"date"`
	Label        string  `json:"label"`
	Week         string  `json:"week"`
	Weekday      int     `json:"weekday"`
	Convs        int64   `json:"convs"`
	Calls        int64   `json:"calls"`
	Total        int64   `json:"total"`
	FreshIn      int64   `json:"fresh_in"`
	CacheRead    int64   `json:"cache_read"`
	Output       int64   `json:"output"`
	NonCached    int64   `json:"non_cached"`
	MA7Total     int64   `json:"ma7_total"`
	MA7NonCached int64   `json:"ma7_non_cached"`
	CostUSD      float64 `json:"cost_usd"`
	CostIn       float64 `json:"cost_in"`
	CostCr       float64 `json:"cost_cr"`
	CostOut      float64 `json:"cost_out"`
	MA7Cost      float64 `json:"ma7_cost"`
	PricedTokens int64   `json:"priced_tokens"`
	PricedPct    float64 `json:"priced_pct"`
}

type ModelItem struct {
	Model             string   `json:"model"`
	Sources           []string `json:"sources"`
	Convs             int64    `json:"convs"`
	Calls             int64    `json:"calls"`
	Total             int64    `json:"total"`
	FreshIn           int64    `json:"fresh_in"`
	CacheRead         int64    `json:"cache_read"`
	Output            int64    `json:"output"`
	NonCached         int64    `json:"non_cached"`
	CacheHitPct       float64  `json:"cache_hit_pct"`
	SharePct          float64  `json:"share_pct"`
	NonCachedSharePct float64  `json:"non_cached_share_pct"`
	OutputSharePct    float64  `json:"output_share_pct"`
	CostUSD           float64  `json:"cost_usd"`
	CostIn            float64  `json:"cost_in"`
	CostCr            float64  `json:"cost_cr"`
	CostOut           float64  `json:"cost_out"`
	CostSharePct      float64  `json:"cost_share_pct"`
	IsPriced          bool     `json:"is_priced"`
}

type ModelsSection struct {
	LabeledTotal    int64       `json:"labeled_total"`
	UnlabeledTotal  int64       `json:"unlabeled_total"`
	UnlabeledCalls  int64       `json:"unlabeled_calls"`
	LabeledSinceUTC string      `json:"labeled_since_utc"`
	PricedCostTotal float64     `json:"priced_cost_total"`
	Items           []ModelItem `json:"items"`
}

type HeatmapSection struct {
	Total     [][]int64   `json:"total"`
	NonCached [][]int64   `json:"non_cached"`
	Calls     [][]int64   `json:"calls"`
	Cost      [][]float64 `json:"cost"`
}

type TopConversationItem struct {
	ID           string  `json:"id"`
	Source       string  `json:"source"`
	Title        string  `json:"title"`
	FirstDate    string  `json:"first_date"`
	LastDate     string  `json:"last_date"`
	Depth        int     `json:"depth"`
	Calls        int64   `json:"calls"`
	Total        int64   `json:"total"`
	FreshIn      int64   `json:"fresh_in"`
	CacheRead    int64   `json:"cache_read"`
	Output       int64   `json:"output"`
	NonCached    int64   `json:"non_cached"`
	CacheHitPct  float64 `json:"cache_hit_pct"`
	PrimaryModel string  `json:"primary_model"`
	CostUSD      float64 `json:"cost_usd"`
	CostIn       float64 `json:"cost_in"`
	CostCr       float64 `json:"cost_cr"`
	CostOut      float64 `json:"cost_out"`
	PricedTokens int64   `json:"priced_tokens"`
	PricedPct    float64 `json:"priced_pct"`
}

type DashboardSlice struct {
	Meta             DashboardMeta                `json:"meta"`
	Summary          DashboardSummary             `json:"summary"`
	Rolling          map[string]RollingWindowItem `json:"rolling"`
	Weekly           []WeeklyItem                 `json:"weekly"`
	Daily            []DailyItem                  `json:"daily"`
	Models           ModelsSection                `json:"models"`
	Heatmap          HeatmapSection               `json:"heatmap"`
	TopConversations []TopConversationItem        `json:"top_conversations"`
}

type DashboardPayload struct {
	DashboardSlice
	Sources map[string]DashboardSlice `json:"sources"`
}

type RefreshResult struct {
	OK             bool    `json:"ok"`
	GeneratedAtUTC string  `json:"generated_at_utc"`
	Total          int64   `json:"total"`
	NonCached      int64   `json:"non_cached"`
	Calls          int64   `json:"calls"`
	CostUSD        float64 `json:"cost_usd"`
}
