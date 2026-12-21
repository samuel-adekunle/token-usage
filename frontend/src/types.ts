export type SourceId = "antigravity" | "opencode";
export type SourceFilter = "all" | SourceId;
export type WindowFilter = "7d" | "30d" | "90d" | "all";

export interface LedgerPendingUpdate {
  family: string;
  effective_from: string;
  fresh_in: number;
  cache_read: number;
  output: number;
}

export interface UnpricedModelInfo {
  model: string;
  calls: number;
  tokens: number;
}

export interface SourceBucketSummary {
  convs: number;
  calls: number;
  total: number;
  fresh_in: number;
  cache_read: number;
  output: number;
  non_cached: number;
  cost_usd: number;
  share_pct: number;
}

export interface CheckpointSummary {
  calls: number;
  total: number;
  fresh_in: number;
  cache_read: number;
  output: number;
}

export interface DashboardMeta {
  source: SourceFilter;
  window?: WindowFilter;
  generated_at_utc: string;
  earliest_utc: string;
  latest_utc: string;
  conversations_count: number;
  antigravity_conversations_count: number;
  opencode_sessions_count: number;
  transcript_files_count: number;
  opencode_sessions_scanned: number;
  opencode_db_present: boolean;
  bad_lines: number;
  model_label_start_utc: string;
  pricing_file: string;
  pricing_ledger_file: string;
  ledger_last_checked_utc: string;
  ledger_pending_updates: LedgerPendingUpdate[];
  ledger_anomalies: string[];
  unpriced_models: UnpricedModelInfo[];
}

export interface DashboardSummary {
  total: number;
  fresh_in: number;
  cache_read: number;
  output: number;
  non_cached: number;
  calls: number;
  cache_hit_pct: number;
  subagent_share_pct: number;
  avg_tokens_per_call: number;
  median_tokens_per_call: number;
  avg_calls_per_conv: number;
  cost_usd: number;
  cost_in: number;
  cost_cr: number;
  cost_out: number;
  cost_cache_saved: number;
  priced_tokens: number;
  priced_pct: number;
  by_source: Record<SourceId, SourceBucketSummary>;
  checkpoint: CheckpointSummary;
}

export interface RollingWindowItem {
  days: number;
  total: number;
  fresh_in: number;
  cache_read: number;
  output: number;
  non_cached: number;
  calls: number;
  convs: number;
  total_wk: number;
  non_cached_wk: number;
  fresh_in_wk: number;
  cache_read_wk: number;
  output_wk: number;
  calls_wk: number;
  cost_usd: number;
  cost_in: number;
  cost_cr: number;
  cost_out: number;
  cost_cache_saved: number;
  cost_wk: number;
  cost_in_wk: number;
  cost_cr_wk: number;
  cost_out_wk: number;
  priced_tokens: number;
  priced_pct: number;
}

export interface WeeklyItem {
  week: string;
  short_week: string;
  start_date: string;
  end_date: string;
  label: string;
  elapsed_pct: number;
  is_partial: boolean;
  convs: number;
  calls: number;
  total: number;
  fresh_in: number;
  cache_read: number;
  output: number;
  non_cached: number;
  cache_hit_pct: number;
  root_total: number;
  subagent_total: number;
  subagent_share_pct: number;
  checkpoint_calls: number;
  checkpoint_total: number;
  cost_usd: number;
  cost_in: number;
  cost_cr: number;
  cost_out: number;
  cost_cache_saved: number;
  priced_tokens: number;
  priced_pct: number;
  agy_total: number;
  oc_total: number;
  agy_calls: number;
  oc_calls: number;
  agy_cost_usd: number;
  oc_cost_usd: number;
}

export interface DailyItem {
  date: string;
  label: string;
  week: string;
  weekday: number;
  convs: number;
  calls: number;
  total: number;
  fresh_in: number;
  cache_read: number;
  output: number;
  non_cached: number;
  ma7_total: number;
  ma7_non_cached: number;
  cost_usd: number;
  cost_in: number;
  cost_cr: number;
  cost_out: number;
  ma7_cost: number;
  priced_tokens: number;
  priced_pct: number;
}

export interface ModelItem {
  model: string;
  sources: SourceId[];
  convs: number;
  calls: number;
  total: number;
  fresh_in: number;
  cache_read: number;
  output: number;
  non_cached: number;
  cache_hit_pct: number;
  share_pct: number;
  non_cached_share_pct: number;
  output_share_pct: number;
  cost_usd: number;
  cost_in: number;
  cost_cr: number;
  cost_out: number;
  cost_share_pct: number;
  is_priced: boolean;
}

export interface ModelsSection {
  labeled_total: number;
  unlabeled_total: number;
  unlabeled_calls: number;
  labeled_since_utc: string;
  priced_cost_total: number;
  items: ModelItem[];
}

export interface HeatmapSection {
  total: number[][];
  non_cached: number[][];
  calls: number[][];
  cost: number[][];
}

export interface TopConversationItem {
  id: string;
  source: SourceId;
  title: string;
  first_date: string;
  last_date: string;
  depth: number;
  calls: number;
  total: number;
  fresh_in: number;
  cache_read: number;
  output: number;
  non_cached: number;
  cache_hit_pct: number;
  primary_model: string;
  cost_usd: number;
  cost_in: number;
  cost_cr: number;
  cost_out: number;
  priced_tokens: number;
  priced_pct: number;
}

export interface DashboardSlice {
  meta: DashboardMeta;
  summary: DashboardSummary;
  rolling: Record<string, RollingWindowItem>;
  weekly: WeeklyItem[];
  daily: DailyItem[];
  models: ModelsSection;
  heatmap: HeatmapSection;
  top_conversations: TopConversationItem[];
}

export interface DashboardPayload extends DashboardSlice {
  sources: Record<SourceId, DashboardSlice>;
}
