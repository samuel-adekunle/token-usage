import {
  buildApiDataUrl,
  fmtCompact,
  fmtDateShort,
  fmtInt,
  fmtUsd,
  fmtUsdShort,
  formatWindowLabel,
  getActiveSlice,
} from "./format";
import type {
  DailyItem,
  DashboardPayload,
  DashboardSlice,
  ModelItem,
  SourceFilter,
  SourceId,
  TopConversationItem,
  WeeklyItem,
  WindowFilter,
} from "./types";

type MetricMode = "all" | "non_cached" | "cost";
type ModelSortKey = "total" | "non_cached" | "output" | "cost_usd";
type ConvSortKey =
  | "title"
  | "last_date"
  | "calls"
  | "total"
  | "non_cached"
  | "output"
  | "cost_usd"
  | "cache_hit_pct";

const SVG_NS = "http://www.w3.org/2000/svg";

const state: {
  source: SourceFilter;
  window: WindowFilter;
  mode: MetricMode;
  selectedWeek: string | null;
  modelSort: ModelSortKey;
  convSearch: string;
  convSortKey: ConvSortKey;
  convSortDir: 1 | -1;
} = {
  source: "all",
  window: "30d",
  mode: "all",
  selectedWeek: null,
  modelSort: "total",
  convSearch: "",
  convSortKey: "total",
  convSortDir: -1,
};

const payloadCache = new Map<WindowFilter, DashboardPayload>();
let activeRequestSeq = 0;
let activeController: AbortController | null = null;
let currentSlice: DashboardSlice | null = null;

function byId<T extends HTMLElement = HTMLElement>(id: string): T {
  const el = document.getElementById(id);
  if (!el) throw new Error(`Missing element #${id}`);
  return el as T;
}

function escHtml(s: string): string {
  return String(s)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

function svgEl(tag: string, attrs?: Record<string, string | number>): SVGElement {
  const el = document.createElementNS(SVG_NS, tag);
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      el.setAttribute(k, String(v));
    }
  }
  return el;
}

function sourcePill(src: SourceId): HTMLSpanElement {
  const pill = document.createElement("span");
  const isOc = src === "opencode";
  pill.className = `pill ${isOc ? "pill-oc" : "pill-agy"}`;
  pill.textContent = isOc ? "OC" : "AGY";
  return pill;
}

function niceMax(val: number, isCost: boolean): number {
  if (val <= 0) return isCost ? 1 : 10;
  const exp = 10 ** Math.floor(Math.log10(val));
  const frac = val / exp;
  let nice = 10;
  if (frac <= 1.1) nice = 1.2;
  else if (frac <= 1.5) nice = 1.5;
  else if (frac <= 2.0) nice = 2.0;
  else if (frac <= 2.5) nice = 2.5;
  else if (frac <= 3.5) nice = 3.5;
  else if (frac <= 5.0) nice = 5.0;
  else if (frac <= 7.5) nice = 7.5;
  return nice * exp;
}

const tooltip = byId("tooltip");

function showTooltip(evt: MouseEvent, html: string): void {
  tooltip.innerHTML = html;
  tooltip.classList.add("visible");
  tooltip.setAttribute("aria-hidden", "false");
  moveTooltip(evt);
}

function moveTooltip(evt: MouseEvent): void {
  const pad = 14;
  const rect = tooltip.getBoundingClientRect();
  let x = evt.clientX + pad;
  let y = evt.clientY + pad;
  if (x + rect.width > window.innerWidth - 10) {
    x = Math.max(10, evt.clientX - rect.width - pad);
  }
  if (y + rect.height > window.innerHeight - 10) {
    y = Math.max(10, evt.clientY - rect.height - pad);
  }
  tooltip.style.left = `${x}px`;
  tooltip.style.top = `${y}px`;
}

function hideTooltip(): void {
  tooltip.classList.remove("visible");
  tooltip.setAttribute("aria-hidden", "true");
}

function renderEmptySvg(svg: SVGElement, msg: string): void {
  const txt = svgEl("text", { x: 480, y: 150, "text-anchor": "middle", class: "axis-text" });
  txt.textContent = msg;
  svg.appendChild(txt);
}

function applyTheme(theme: "light" | "dark"): void {
  if (theme === "dark") {
    document.documentElement.setAttribute("data-theme", "dark");
    byId("theme-label").textContent = "Light";
  } else {
    document.documentElement.removeAttribute("data-theme");
    byId("theme-label").textContent = "Dark";
  }
}

function initTheme(): void {
  const saved = localStorage.getItem("ag-token-dashboard-theme");
  const prefersDark =
    window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches;
  const theme = saved === "dark" || saved === "light" ? saved : prefersDark ? "dark" : "light";
  applyTheme(theme);
}

function renderLegend(
  containerId: string,
  items: Array<{ label: string; color?: string; line?: boolean }>,
): void {
  const el = byId(containerId);
  el.innerHTML = "";
  for (const it of items) {
    const span = document.createElement("span");
    span.className = "legend-item";
    const sw = document.createElement("span");
    if (it.line) {
      sw.className = "swatch-line";
    } else {
      sw.className = "swatch";
      sw.style.background = it.color ?? "var(--emerald)";
    }
    const txt = document.createElement("span");
    txt.textContent = it.label;
    span.appendChild(sw);
    span.appendChild(txt);
    el.appendChild(span);
  }
}

function renderHeader(view: DashboardSlice): void {
  const m = view.meta;
  const s = view.summary;
  const rangeStr = m.earliest_utc
    ? `${fmtDateShort(m.earliest_utc)} to ${fmtDateShort(m.latest_utc)} UTC`
    : "no calls yet";
  const winLabel = formatWindowLabel(state.window);
  let sub: string;
  if (state.source === "all") {
    sub =
      `${winLabel} · ${fmtInt(m.conversations_count)} sessions (` +
      `${fmtInt(m.antigravity_conversations_count)} AGY · ` +
      `${fmtInt(m.opencode_sessions_count)} OC) · ` +
      `${fmtInt(s.calls)} calls · ` +
      `${fmtUsd(s.cost_usd)} labeled est. · ${rangeStr}`;
  } else if (state.source === "opencode") {
    sub =
      `${winLabel} · ${fmtInt(m.conversations_count)} OpenCode sessions · ` +
      `${fmtInt(s.calls)} calls · ${fmtUsd(s.cost_usd)} labeled est. · ${rangeStr}`;
  } else {
    sub =
      `${winLabel} · ${fmtInt(m.conversations_count)} AGY convs · ` +
      `${fmtInt(s.calls)} calls · ${fmtUsd(s.cost_usd)} labeled est. · ${rangeStr}`;
  }
  byId("header-subtitle").textContent = sub;

  const ledgerPending = m.ledger_pending_updates ?? [];
  const ledgerNote = ledgerPending.length
    ? ` ${fmtInt(ledgerPending.length)} auto-ledger rate update(s) active in pricing-ledger.json.`
    : "";
  byId("footer-note").textContent =
    "Total = Fresh In + Cache Read + Output (OpenCode Output includes reasoning; Fresh In includes cache write). " +
    "CHECKPOINT/compaction calls included. Est. USD uses active-date PAYG rates from pricing.json + pricing-ledger.json. " +
    `Scanned ${fmtInt(m.transcript_files_count)} AGY transcripts & ${fmtInt(m.opencode_sessions_scanned)} OpenCode DB sessions.` +
    `${ledgerNote} Timestamps in UTC.`;

  const banner = byId("unpriced-banner");
  const warnings: string[] = [];
  if (m.unpriced_models.length > 0) {
    const items = m.unpriced_models
      .map((u) => `${u.model} (${fmtInt(u.calls)} calls, ${fmtCompact(u.tokens)})`)
      .join(", ");
    warnings.push(`Unpriced labeled models missing from pricing.json: ${items}`);
  }
  if (m.ledger_anomalies.length > 0) {
    warnings.push(`Pricing ledger anomalies: ${m.ledger_anomalies.join("; ")}`);
  }
  if (warnings.length > 0) {
    banner.textContent = warnings.join(" | ");
    banner.classList.remove("hidden");
  } else {
    banner.textContent = "";
    banner.classList.add("hidden");
  }
}

function renderKPIs(view: DashboardSlice): void {
  const r7 = view.rolling["7"];
  const r14 = view.rolling["14"];
  const r28 = view.rolling["28"];
  if (!r7 || !r14 || !r28) return;
  const s = view.summary;
  const m = view.meta;
  const isCost = state.mode === "cost";
  const isAll = state.mode === "all";
  const unitPlural = state.source === "antigravity" ? "convs" : "sessions";

  interface KpiCardSpec {
    cls: string;
    label: string;
    pill: { cls: string; text: string } | null;
    value: string;
    sub: string;
  }

  let cards: KpiCardSpec[];
  if (isCost) {
    const delta14 = r28.cost_wk > 0 ? ((r14.cost_wk - r28.cost_wk) / r28.cost_wk) * 100 : 0;
    const deltaSign = delta14 >= 0 ? "+" : "";
    const sinceTxt = view.models.labeled_since_utc
      ? `Since ${fmtDateShort(view.models.labeled_since_utc)} · `
      : "";
    cards = [
      {
        cls: "kpi-card primary",
        label: "28d Weekly Avg",
        pill: null,
        value: `${fmtUsd(r28.cost_wk)}/wk`,
        sub:
          `${fmtCompact(r28.total_wk)}/wk tokens` +
          (r28.total > 0 && r28.priced_pct < 99 ? ` · ${r28.priced_pct.toFixed(0)}% priced` : ""),
      },
      {
        cls: "kpi-card",
        label: "14d Recent Pace",
        pill: {
          cls: delta14 >= 0 ? "pill-up" : "pill-down",
          text: `${deltaSign}${delta14.toFixed(1)}% vs 28d`,
        },
        value: `${fmtUsd(r14.cost_wk)}/wk`,
        sub: `${fmtInt(r14.calls_wk)} calls/wk · ${r14.priced_pct.toFixed(1)}% priced`,
      },
      {
        cls: "kpi-card",
        label: "Last 7 Days",
        pill: { cls: "pill-neutral", text: `${fmtInt(r7.calls)} calls` },
        value: fmtUsd(r7.cost_usd),
        sub: `${fmtUsd(r7.cost_in)} in · ${fmtUsd(r7.cost_cr)} cache · ${fmtUsd(r7.cost_out)} out`,
      },
      {
        cls: "kpi-card",
        label: "Cache Savings",
        pill: { cls: "pill-down", text: `${s.cache_hit_pct.toFixed(1)}% hit` },
        value: fmtUsd(s.cost_cache_saved),
        sub: `${fmtUsd(s.cost_cr)} cache read vs uncached`,
      },
      {
        cls: "kpi-card",
        label: state.window === "all" ? "Labeled Total" : `${state.window} Labeled Cost`,
        pill: { cls: "pill-neutral", text: `${s.priced_pct.toFixed(1)}% priced` },
        value: fmtUsd(s.cost_usd),
        sub: `${sinceTxt}${fmtUsd(s.cost_out)} out`,
      },
    ];
  } else {
    const val28 = isAll ? r28.total_wk : r28.non_cached_wk;
    const alt28 = isAll ? r28.non_cached_wk : r28.total_wk;
    const val14 = isAll ? r14.total_wk : r14.non_cached_wk;
    const val7 = isAll ? r7.total : r7.non_cached;
    const alt7 = isAll ? r7.non_cached : r7.total;
    const valCum = isAll ? s.total : s.non_cached;
    const delta14 = val28 > 0 ? ((val14 - val28) / val28) * 100 : 0;
    const deltaSign = delta14 >= 0 ? "+" : "";

    cards = [
      {
        cls: "kpi-card primary",
        label: "28d Weekly Avg",
        pill: null,
        value: `${fmtCompact(val28)}/wk`,
        sub: `${fmtCompact(alt28)}/wk ${isAll ? "non-cached" : "total"} · ${fmtInt(r28.calls_wk)} calls/wk`,
      },
      {
        cls: "kpi-card",
        label: "14d Recent Pace",
        pill: {
          cls: delta14 >= 0 ? "pill-up" : "pill-down",
          text: `${deltaSign}${delta14.toFixed(1)}% vs 28d`,
        },
        value: `${fmtCompact(val14)}/wk`,
        sub: `${fmtInt(r14.calls_wk)} calls/wk · ${fmtInt(r14.convs)} ${unitPlural}`,
      },
      {
        cls: "kpi-card",
        label: "Last 7 Days",
        pill: { cls: "pill-neutral", text: `${fmtInt(r7.calls)} calls` },
        value: fmtCompact(val7),
        sub: `${fmtCompact(alt7)} ${isAll ? "non-cached" : "total"} · ${fmtInt(r7.convs)} ${unitPlural}`,
      },
      {
        cls: "kpi-card",
        label: "Cache Hit Rate",
        pill: null,
        value: `${s.cache_hit_pct.toFixed(1)}%`,
        sub: `${fmtCompact(s.cache_read)} cached · ${fmtCompact(s.fresh_in)} fresh in`,
      },
      {
        cls: "kpi-card",
        label: state.window === "all" ? `${view.weekly.length}-Week Total` : `${state.window} Window Total`,
        pill: { cls: "pill-neutral", text: `${fmtInt(m.conversations_count)} ${unitPlural}` },
        value: fmtCompact(valCum),
        sub: `${fmtCompact(s.output)} output · ${fmtInt(s.calls)} calls`,
      },
    ];
  }

  const grid = byId("kpi-grid");
  grid.innerHTML = "";
  for (const c of cards) {
    const card = document.createElement("div");
    card.className = c.cls;
    const head = document.createElement("div");
    head.className = "kpi-head";
    const lbl = document.createElement("span");
    lbl.className = "kpi-label";
    lbl.textContent = c.label;
    head.appendChild(lbl);
    if (c.pill) {
      const p = document.createElement("span");
      p.className = `pill ${c.pill.cls} tabular`;
      p.textContent = c.pill.text;
      head.appendChild(p);
    }
    const val = document.createElement("div");
    val.className = "kpi-value tabular";
    val.textContent = c.value;
    const sub = document.createElement("div");
    sub.className = "kpi-sub tabular";
    sub.textContent = c.sub;
    card.appendChild(head);
    card.appendChild(val);
    card.appendChild(sub);
    grid.appendChild(card);
  }
}

function buildWeekTooltipHtml(w: WeeklyItem): string {
  const partial = w.is_partial ? ` (${w.elapsed_pct}% elapsed)` : "";
  const costLabel =
    w.priced_tokens > 0
      ? fmtUsd(w.cost_usd) + (w.priced_pct < 99 ? ` (${w.priced_pct.toFixed(0)}% priced)` : "")
      : "Unlabeled";
  const costSplit =
    w.priced_tokens > 0
      ? `<div class="tt-row"><span>In / Cache / Out</span><strong>${fmtUsd(w.cost_in)} / ${fmtUsd(w.cost_cr)} / ${fmtUsd(w.cost_out)}</strong></div>`
      : "";
  const sourceSplit =
    state.source === "all" && w.oc_calls > 0
      ? `<div class="tt-row"><span>AGY / OpenCode</span><strong>${
          state.mode === "cost"
            ? `${fmtUsd(w.agy_cost_usd)} / ${fmtUsd(w.oc_cost_usd)}`
            : `${fmtCompact(w.agy_total)} / ${fmtCompact(w.oc_total)}`
        }</strong></div>`
      : "";
  return (
    `<div class="tt-title">${escHtml(w.week)} · ${escHtml(w.label)}${partial}</div>` +
    `<div class="tt-row"><span>Total</span><strong>${fmtCompact(w.total)} (${fmtInt(w.total)})</strong></div>` +
    `<div class="tt-row"><span>Non-Cached</span><strong>${fmtCompact(w.non_cached)}</strong></div>` +
    `<div class="tt-row"><span>Fresh In</span><strong>${fmtCompact(w.fresh_in)}</strong></div>` +
    `<div class="tt-row"><span>Cache Read</span><strong>${fmtCompact(w.cache_read)}</strong></div>` +
    `<div class="tt-row"><span>Output</span><strong>${fmtCompact(w.output)}</strong></div>` +
    sourceSplit +
    `<hr class="tt-sep">` +
    `<div class="tt-row"><span>Est. API Cost</span><strong>${costLabel}</strong></div>` +
    costSplit +
    `<hr class="tt-sep">` +
    `<div class="tt-row"><span>Cache Hit</span><strong>${w.cache_hit_pct.toFixed(1)}%</strong></div>` +
    `<div class="tt-row"><span>Subagent Share</span><strong>${w.subagent_share_pct.toFixed(1)}%</strong></div>` +
    `<div class="tt-row"><span>Activity</span><strong>${fmtInt(w.convs)} sessions · ${fmtInt(w.calls)} calls</strong></div>`
  );
}

function buildDayTooltipHtml(d: DailyItem): string {
  const isCost = state.mode === "cost";
  const ma = isCost
    ? fmtUsd(d.ma7_cost)
    : fmtCompact(state.mode === "all" ? d.ma7_total : d.ma7_non_cached);
  const costLabel =
    d.priced_tokens > 0
      ? fmtUsd(d.cost_usd) + (d.priced_pct < 99 ? ` (${d.priced_pct.toFixed(0)}% priced)` : "")
      : d.calls > 0
        ? "Unlabeled"
        : "$0.00";
  const costSplit =
    isCost && d.priced_tokens > 0
      ? `<div class="tt-row"><span>In / Cache / Out</span><strong>${fmtUsd(d.cost_in)} / ${fmtUsd(d.cost_cr)} / ${fmtUsd(d.cost_out)}</strong></div>`
      : "";
  return (
    `<div class="tt-title">${escHtml(d.date)} (${escHtml(d.week)})</div>` +
    `<div class="tt-row"><span>Total</span><strong>${fmtCompact(d.total)}</strong></div>` +
    `<div class="tt-row"><span>Non-Cached</span><strong>${fmtCompact(d.non_cached)}</strong></div>` +
    `<div class="tt-row"><span>Fresh In</span><strong>${fmtCompact(d.fresh_in)}</strong></div>` +
    `<div class="tt-row"><span>Cache Read</span><strong>${fmtCompact(d.cache_read)}</strong></div>` +
    `<div class="tt-row"><span>Output</span><strong>${fmtCompact(d.output)}</strong></div>` +
    `<hr class="tt-sep">` +
    `<div class="tt-row"><span>Est. API Cost</span><strong>${costLabel}</strong></div>` +
    costSplit +
    `<div class="tt-row"><span>7d Moving Avg</span><strong>${ma}</strong></div>` +
    `<div class="tt-row"><span>Activity</span><strong>${fmtInt(d.convs)} convs · ${fmtInt(d.calls)} calls</strong></div>`
  );
}

function renderWeeklyChart(view: DashboardSlice): void {
  const isCost = state.mode === "cost";
  const isAll = state.mode === "all";

  byId("weekly-title").textContent = isCost ? "Weekly Est. API Cost (USD)" : "Weekly Token Volume";
  byId("weekly-sub").textContent = isCost
    ? "API-equivalent spend by ISO Mon-Sun UTC (unlabeled turns excluded). Click any week bar to filter below."
    : "ISO Mon-Sun UTC. Click any week bar to highlight its days below.";

  const legendItems = isCost
    ? [
        { label: "Cache Read $", color: "var(--cache-fill)" },
        { label: "Fresh In $", color: "var(--fresh-fill)" },
        { label: "Output $", color: "var(--output-fill)" },
      ]
    : isAll
      ? [
          { label: "Cache Read", color: "var(--cache-fill)" },
          { label: "Fresh In", color: "var(--fresh-fill)" },
          { label: "Output", color: "var(--output-fill)" },
        ]
      : [
          { label: "Fresh In", color: "var(--fresh-fill)" },
          { label: "Output", color: "var(--output-fill)" },
        ];
  renderLegend("weekly-legend", legendItems);

  const chip = byId("week-filter-chip");
  if (state.selectedWeek) {
    chip.classList.remove("hidden");
    chip.textContent = `Filtered: ${state.selectedWeek} ×`;
  } else {
    chip.classList.add("hidden");
  }

  const svg = document.getElementById("weekly-chart") as SVGSVGElement | null;
  if (!svg) return;
  svg.innerHTML = "";
  const weeks = view.weekly;
  if (!weeks.length) {
    renderEmptySvg(svg, "No weekly telemetry recorded for this source and window yet.");
    return;
  }

  const W = 960;
  const H = 320;
  const pad = { left: 68, right: 24, top: 28, bottom: 52 };
  const plotW = W - pad.left - pad.right;
  const plotH = H - pad.top - pad.bottom;

  const r28 = view.rolling["28"];
  const avg28 = r28
    ? isCost
      ? r28.cost_wk
      : isAll
        ? r28.total_wk
        : r28.non_cached_wk
    : 0;
  const maxBar = Math.max(
    avg28,
    ...weeks.map((w) => (isCost ? w.cost_usd : isAll ? w.total : w.non_cached)),
  );
  const yMax = niceMax(maxBar * 1.08, isCost);
  const yPos = (val: number) => pad.top + plotH - (val / yMax) * plotH;

  for (let i = 0; i <= 4; i++) {
    const val = (yMax / 4) * i;
    const y = yPos(val);
    svg.appendChild(
      svgEl("line", {
        x1: pad.left,
        x2: W - pad.right,
        y1: y,
        y2: y,
        stroke: "var(--grid-line)",
        "stroke-width": 1,
      }),
    );
    const lbl = svgEl("text", {
      x: pad.left - 10,
      y: y + 4,
      "text-anchor": "end",
      class: "axis-text tabular",
    });
    lbl.textContent =
      val === 0 ? (isCost ? "$0" : "0") : isCost ? fmtUsdShort(val) : fmtCompact(val);
    svg.appendChild(lbl);
  }

  const slotW = plotW / weeks.length;
  const barW = Math.min(72, slotW * 0.56);
  const barBoxes: Array<{ x1: number; x2: number; y1: number; y2: number }> = [];

  weeks.forEach((w, idx) => {
    const cx = pad.left + slotW * idx + slotW / 2;
    const bx = cx - barW / 2;
    const dimmed = state.selectedWeek !== null && state.selectedWeek !== w.week;
    const g = svgEl("g", { opacity: dimmed ? 0.3 : 1 });

    if (state.selectedWeek === w.week) {
      g.appendChild(
        svgEl("rect", {
          x: pad.left + slotW * idx + 4,
          y: pad.top,
          width: slotW - 8,
          height: plotH,
          rx: 8,
          fill: "var(--emerald-soft)",
        }),
      );
    }

    const segments = (
      isCost
        ? [
            { val: w.cost_cr, color: "var(--cache-fill)" },
            { val: w.cost_in, color: "var(--fresh-fill)" },
            { val: w.cost_out, color: "var(--output-fill)" },
          ]
        : isAll
          ? [
              { val: w.cache_read, color: "var(--cache-fill)" },
              { val: w.fresh_in, color: "var(--fresh-fill)" },
              { val: w.output, color: "var(--output-fill)" },
            ]
          : [
              { val: w.fresh_in, color: "var(--fresh-fill)" },
              { val: w.output, color: "var(--output-fill)" },
            ]
    ).filter((seg) => seg.val > 0);

    let cum = 0;
    segments.forEach((seg, sIdx) => {
      const yTop = yPos(cum + seg.val);
      const yBot = yPos(cum);
      g.appendChild(
        svgEl("rect", {
          x: bx,
          y: yTop,
          width: barW,
          height: Math.max(1.5, yBot - yTop),
          fill: seg.color,
          rx: sIdx === segments.length - 1 ? 2 : 0,
        }),
      );
      cum += seg.val;
    });

    const lblY = Math.max(pad.top + 10, yPos(cum) - 7);
    barBoxes.push({ x1: bx - 4, x2: bx + barW + 4, y1: lblY - 14, y2: pad.top + plotH });
    const valLbl = svgEl("text", {
      x: cx,
      y: lblY,
      "text-anchor": "middle",
      class: "bar-label tabular",
    });
    if (isCost && w.priced_tokens === 0) {
      valLbl.textContent = "n/a";
      valLbl.setAttribute("style", "fill: var(--subtle);");
    } else {
      const partialMark = (w.is_partial ? "*" : "") + (isCost && w.priced_pct < 99 ? "~" : "");
      valLbl.textContent = (isCost ? fmtUsdShort(cum) : fmtCompact(cum)) + partialMark;
    }
    g.appendChild(valLbl);

    const wkLbl = svgEl("text", {
      x: cx,
      y: pad.top + plotH + 18,
      "text-anchor": "middle",
      class: "axis-text-strong tabular",
    });
    wkLbl.textContent = w.short_week + (w.is_partial ? "*" : "");
    g.appendChild(wkLbl);

    const dtLbl = svgEl("text", {
      x: cx,
      y: pad.top + plotH + 34,
      "text-anchor": "middle",
      class: "axis-text tabular",
    });
    dtLbl.textContent = w.label;
    g.appendChild(dtLbl);

    const hit = svgEl("rect", {
      x: pad.left + slotW * idx,
      y: pad.top,
      width: slotW,
      height: plotH + 42,
      fill: "transparent",
      class: "week-hit",
    });
    hit.addEventListener("mouseenter", (evt) => showTooltip(evt as MouseEvent, buildWeekTooltipHtml(w)));
    hit.addEventListener("mousemove", (evt) => moveTooltip(evt as MouseEvent));
    hit.addEventListener("mouseleave", hideTooltip);
    hit.addEventListener("click", () => toggleWeekFilter(w.week));
    g.appendChild(hit);
    svg.appendChild(g);
  });

  const refY = yPos(avg28);
  svg.appendChild(
    svgEl("line", {
      x1: pad.left,
      x2: W - pad.right,
      y1: refY,
      y2: refY,
      stroke: "var(--ref-line)",
      "stroke-width": 1.6,
      "stroke-dasharray": "6 4",
    }),
  );

  const refText = `28d avg: ${isCost ? fmtUsdShort(avg28) : fmtCompact(avg28)}/wk`;
  const pillW = Math.max(134, refText.length * 6.8 + 18);
  const pillH = 19;
  const pillY = Math.max(4, refY - pillH - 4);
  const candidates = [pad.left + 8, W - pad.right - pillW];
  weeks.forEach((_, idx) => {
    const cx = pad.left + slotW * idx + slotW / 2;
    candidates.push(Math.max(pad.left + 4, Math.min(W - pad.right - pillW, cx - pillW / 2)));
  });
  let pillX = candidates[0] ?? pad.left + 8;
  let bestOverlap = Infinity;
  for (const candX of candidates) {
    let overlap = 0;
    for (const b of barBoxes) {
      const ox = Math.max(0, Math.min(candX + pillW + 4, b.x2) - Math.max(candX - 4, b.x1));
      const oy = Math.max(0, Math.min(pillY + pillH + 2, b.y2) - Math.max(pillY - 2, b.y1));
      overlap += ox * oy;
    }
    if (overlap < bestOverlap) {
      bestOverlap = overlap;
      pillX = candX;
      if (overlap === 0) break;
    }
  }
  svg.appendChild(
    svgEl("rect", {
      x: pillX,
      y: pillY,
      width: pillW,
      height: pillH,
      rx: 5,
      fill: "var(--ref-bg)",
      stroke: "var(--ref-line)",
      "stroke-width": 0.9,
    }),
  );
  const refLbl = svgEl("text", {
    x: pillX + pillW / 2,
    y: pillY + 13,
    "text-anchor": "middle",
    class: "axis-text-strong tabular",
    style: "fill: var(--output-text); font-size: 10.5px;",
  });
  refLbl.textContent = refText;
  svg.appendChild(refLbl);
}

function renderDailyChart(view: DashboardSlice): void {
  const isCost = state.mode === "cost";
  const isAll = state.mode === "all";

  byId("daily-title").textContent = isCost ? "Daily Est. API Cost (USD)" : "Daily Token Timeline";
  const legendItems = isCost
    ? [
        { label: "Cache Read $", color: "var(--cache-fill)" },
        { label: "Fresh In $", color: "var(--fresh-fill)" },
        { label: "Output $", color: "var(--output-fill)" },
        { label: "7d Moving Avg", line: true },
      ]
    : isAll
      ? [
          { label: "Cache Read", color: "var(--cache-fill)" },
          { label: "Fresh In", color: "var(--fresh-fill)" },
          { label: "Output", color: "var(--output-fill)" },
          { label: "7d Moving Avg", line: true },
        ]
      : [
          { label: "Fresh In", color: "var(--fresh-fill)" },
          { label: "Output", color: "var(--output-fill)" },
          { label: "7d Moving Avg", line: true },
        ];
  renderLegend("daily-legend", legendItems);

  const days = view.daily;
  const winLabel = formatWindowLabel(state.window);
  const dailySub = byId("daily-sub");
  if (!days.length) {
    dailySub.textContent = "No daily telemetry recorded for this source and window yet.";
  } else if (state.selectedWeek) {
    const wk = view.weekly.find((w) => w.week === state.selectedWeek);
    dailySub.textContent =
      `Highlighting ${state.selectedWeek}` +
      (wk ? ` (${wk.label})` : "") +
      ` across ${days.length} calendar days (${winLabel}).`;
  } else {
    dailySub.textContent =
      `${days.length} calendar days in UTC (${winLabel}, zero-filled on inactive days) with 7-day trailing moving average` +
      (isCost ? " (labeled turns only)." : ".");
  }

  const svg = document.getElementById("daily-chart") as SVGSVGElement | null;
  if (!svg) return;
  svg.innerHTML = "";
  if (!days.length) {
    renderEmptySvg(svg, "No daily telemetry recorded for this source and window yet.");
    return;
  }

  const W = 960;
  const H = 285;
  const pad = { left: 68, right: 24, top: 20, bottom: 42 };
  const plotW = W - pad.left - pad.right;
  const plotH = H - pad.top - pad.bottom;

  const maxVal = Math.max(
    ...days.map((d) =>
      isCost
        ? Math.max(d.cost_usd, d.ma7_cost)
        : isAll
          ? Math.max(d.total, d.ma7_total)
          : Math.max(d.non_cached, d.ma7_non_cached),
    ),
  );
  const yMax = niceMax(maxVal * 1.08, isCost);
  const yPos = (val: number) => pad.top + plotH - (val / yMax) * plotH;

  for (let i = 0; i <= 4; i++) {
    const val = (yMax / 4) * i;
    const y = yPos(val);
    svg.appendChild(
      svgEl("line", {
        x1: pad.left,
        x2: W - pad.right,
        y1: y,
        y2: y,
        stroke: "var(--grid-line)",
        "stroke-width": 1,
      }),
    );
    const lbl = svgEl("text", {
      x: pad.left - 10,
      y: y + 4,
      "text-anchor": "end",
      class: "axis-text tabular",
    });
    lbl.textContent =
      val === 0 ? (isCost ? "$0" : "0") : isCost ? fmtUsdShort(val) : fmtCompact(val);
    svg.appendChild(lbl);
  }

  const slotW = plotW / days.length;
  const barW = Math.max(3, Math.min(18, slotW * 0.72));

  if (state.selectedWeek) {
    const matchIndices: number[] = [];
    days.forEach((d, i) => {
      if (d.week === state.selectedWeek) matchIndices.push(i);
    });
    if (matchIndices.length) {
      const firstIdx = matchIndices[0]!;
      const lastIdx = matchIndices[matchIndices.length - 1]!;
      svg.appendChild(
        svgEl("rect", {
          x: pad.left + firstIdx * slotW,
          y: pad.top,
          width: (lastIdx - firstIdx + 1) * slotW,
          height: plotH,
          rx: 6,
          fill: "var(--emerald-soft)",
        }),
      );
    }
  }

  const maPoints: string[] = [];
  days.forEach((d, idx) => {
    const cx = pad.left + slotW * idx + slotW / 2;
    const bx = cx - barW / 2;
    const dimmed = state.selectedWeek !== null && d.week !== state.selectedWeek;
    const g = svgEl("g", { opacity: dimmed ? 0.22 : 1 });
    const segments = (
      isCost
        ? [
            { val: d.cost_cr, color: "var(--cache-fill)" },
            { val: d.cost_in, color: "var(--fresh-fill)" },
            { val: d.cost_out, color: "var(--output-fill)" },
          ]
        : isAll
          ? [
              { val: d.cache_read, color: "var(--cache-fill)" },
              { val: d.fresh_in, color: "var(--fresh-fill)" },
              { val: d.output, color: "var(--output-fill)" },
            ]
          : [
              { val: d.fresh_in, color: "var(--fresh-fill)" },
              { val: d.output, color: "var(--output-fill)" },
            ]
    ).filter((seg) => seg.val > 0);

    let cum = 0;
    segments.forEach((seg, sIdx) => {
      const yTop = yPos(cum + seg.val);
      const yBot = yPos(cum);
      g.appendChild(
        svgEl("rect", {
          x: bx,
          y: yTop,
          width: barW,
          height: Math.max(1, yBot - yTop),
          fill: seg.color,
          rx: sIdx === segments.length - 1 ? 1.5 : 0,
        }),
      );
      cum += seg.val;
    });

    if (d.calls === 0) {
      g.appendChild(
        svgEl("circle", { cx, cy: pad.top + plotH - 2, r: 1.5, fill: "var(--border-strong)" }),
      );
    }
    svg.appendChild(g);

    const maVal = isCost ? d.ma7_cost : isAll ? d.ma7_total : d.ma7_non_cached;
    maPoints.push(`${cx.toFixed(1)},${yPos(maVal).toFixed(1)}`);
  });

  if (maPoints.length > 1) {
    const pts = maPoints.join(" ");
    svg.appendChild(
      svgEl("polyline", {
        points: pts,
        fill: "none",
        stroke: "var(--ma-halo)",
        "stroke-width": 4.2,
        "stroke-linecap": "round",
        "stroke-linejoin": "round",
      }),
    );
    svg.appendChild(
      svgEl("polyline", {
        points: pts,
        fill: "none",
        stroke: "var(--ma-line)",
        "stroke-width": 2.1,
        "stroke-linecap": "round",
        "stroke-linejoin": "round",
      }),
    );
  }

  const tickIndices: number[] = [];
  days.forEach((d, idx) => {
    if (d.weekday === 0 || idx === 0) {
      const prev = tickIndices[tickIndices.length - 1];
      if (prev === undefined || idx - prev >= 4) tickIndices.push(idx);
    }
  });
  const lastTick = tickIndices[tickIndices.length - 1] ?? 0;
  if (days.length - 1 - lastTick >= 4) tickIndices.push(days.length - 1);

  for (const idx of tickIndices) {
    const d = days[idx]!;
    const cx = pad.left + slotW * idx + slotW / 2;
    svg.appendChild(
      svgEl("line", {
        x1: cx,
        x2: cx,
        y1: pad.top + plotH,
        y2: pad.top + plotH + 5,
        stroke: "var(--border-strong)",
        "stroke-width": 1,
      }),
    );
    const lbl = svgEl("text", {
      x: cx,
      y: pad.top + plotH + 20,
      "text-anchor": "middle",
      class: "axis-text tabular",
    });
    lbl.textContent = d.label;
    svg.appendChild(lbl);
  }

  days.forEach((d, idx) => {
    const hit = svgEl("rect", {
      x: pad.left + slotW * idx,
      y: pad.top,
      width: slotW,
      height: plotH + 24,
      fill: "transparent",
    });
    hit.addEventListener("mouseenter", (evt) => showTooltip(evt as MouseEvent, buildDayTooltipHtml(d)));
    hit.addEventListener("mousemove", (evt) => moveTooltip(evt as MouseEvent));
    hit.addEventListener("mouseleave", hideTooltip);
    svg.appendChild(hit);
  });
}

function renderModelMix(view: DashboardSlice): void {
  const mInfo = view.models;
  const sortKey = state.modelSort;
  const items: ModelItem[] = mInfo.items.slice().sort((a, b) => b[sortKey] - a[sortKey]);

  const list = byId("model-list");
  list.innerHTML = "";
  if (!items.length) {
    const empty = document.createElement("div");
    empty.className = "callout-note";
    empty.style.marginTop = "0";
    empty.textContent = "No labeled model calls for this source and window yet.";
    list.appendChild(empty);
    byId("model-sub").textContent = "No labeled calls recorded.";
    byId("model-note").textContent = "Model shares appear once calls carry model tags.";
    return;
  }

  const maxMetric = Math.max(...items.map((x) => x[sortKey]));
  for (const item of items) {
    const val = item[sortKey];
    const pct =
      sortKey === "total"
        ? item.share_pct
        : sortKey === "non_cached"
          ? item.non_cached_share_pct
          : sortKey === "output"
            ? item.output_share_pct
            : item.cost_share_pct;
    const widthPct = maxMetric > 0 && val > 0 ? Math.max(2, (val / maxMetric) * 100) : 0;

    const row = document.createElement("div");
    row.className = "model-row";
    const meta = document.createElement("div");
    meta.className = "model-meta";

    const nameWrap = document.createElement("span");
    nameWrap.className = "model-name-wrap";
    for (const src of item.sources) {
      nameWrap.appendChild(sourcePill(src));
    }
    const name = document.createElement("span");
    name.className = "model-name";
    name.textContent = item.model;
    name.title = item.model;
    nameWrap.appendChild(name);

    const stats = document.createElement("span");
    stats.className = "model-stats tabular";
    if (sortKey === "cost_usd") {
      stats.textContent =
        (item.is_priced ? `${fmtUsd(item.cost_usd)} (${pct.toFixed(1)}%)` : "n/a") +
        ` · ${fmtCompact(item.total)} · ${fmtInt(item.calls)}${item.calls === 1 ? " call" : " calls"}`;
    } else {
      stats.textContent =
        `${fmtCompact(val)} (${pct.toFixed(1)}%) · ` +
        (item.is_priced ? `${fmtUsd(item.cost_usd)} · ` : "") +
        `${fmtInt(item.calls)}${item.calls === 1 ? " call · " : " calls · "}` +
        `${item.cache_hit_pct.toFixed(0)}% cache`;
    }
    meta.appendChild(nameWrap);
    meta.appendChild(stats);

    const track = document.createElement("div");
    track.className = "progress-track";
    const fill = document.createElement("div");
    fill.className = "progress-fill";
    fill.style.width = `${widthPct.toFixed(1)}%`;
    if (sortKey === "output") fill.style.background = "var(--output-fill)";
    else if (sortKey === "non_cached") fill.style.background = "var(--fresh-fill)";
    else if (sortKey === "cost_usd") fill.style.background = "var(--emerald-mid)";
    track.appendChild(fill);

    row.appendChild(meta);
    row.appendChild(track);
    list.appendChild(row);
  }

  const sinceLabel = mInfo.labeled_since_utc
    ? `since ${fmtDateShort(mInfo.labeled_since_utc)} `
    : "";
  byId("model-sub").textContent =
    `Labeled turns ${sinceLabel}(${fmtCompact(mInfo.labeled_total)} tokens · ${fmtUsd(mInfo.priced_cost_total)} est.).`;

  if (mInfo.unlabeled_calls === 0) {
    byId("model-note").textContent =
      "100% of calls in this scope carry model tags (including any compaction calls with model metadata).";
  } else {
    const stampStr = mInfo.labeled_since_utc
      ? mInfo.labeled_since_utc.replace("T", " ").replace("Z", " UTC")
      : "later transcripts";
    byId("model-note").textContent =
      `Model stamping began ${stampStr}. Earlier unlabeled turns and untagged compaction checkpoints ` +
      `(${fmtCompact(mInfo.unlabeled_total)} across ${fmtInt(mInfo.unlabeled_calls)} calls) are excluded from model share percentages.`;
  }
}

function renderSubagentAndEfficiency(view: DashboardSlice): void {
  const s = view.summary;
  byId("overall-sub-pill").textContent = `${s.subagent_share_pct.toFixed(1)}% subagent overall`;

  const subBars = byId("subagent-bars");
  subBars.innerHTML = "";
  if (!view.weekly.length) {
    const empty = document.createElement("div");
    empty.className = "card-sub";
    empty.textContent = "No weekly breakdown yet.";
    subBars.appendChild(empty);
  }
  for (const w of view.weekly) {
    const row = document.createElement("div");
    row.className = "sub-row tabular";
    const lbl = document.createElement("span");
    lbl.style.color = "var(--muted)";
    lbl.textContent = w.short_week + (w.is_partial ? "*" : "");
    const track = document.createElement("div");
    track.className = "sub-track";
    const rDiv = document.createElement("div");
    rDiv.className = "sub-root";
    rDiv.style.width = `${Math.max(0, 100 - w.subagent_share_pct).toFixed(2)}%`;
    const cDiv = document.createElement("div");
    cDiv.className = "sub-child";
    cDiv.style.width = `${w.subagent_share_pct.toFixed(2)}%`;
    track.appendChild(rDiv);
    track.appendChild(cDiv);
    const pct = document.createElement("span");
    pct.style.textAlign = "right";
    pct.style.fontWeight = "600";
    pct.textContent = `${w.subagent_share_pct.toFixed(1)}%`;
    row.appendChild(lbl);
    row.appendChild(track);
    row.appendChild(pct);
    subBars.appendChild(row);
  }

  const statsEl = byId("efficiency-stats");
  statsEl.innerHTML = "";
  const items = [
    { label: "Median / Call", val: fmtCompact(s.median_tokens_per_call) },
    { label: "Mean / Call", val: fmtCompact(s.avg_tokens_per_call) },
    { label: "Calls / Session", val: s.avg_calls_per_conv.toFixed(1) },
    { label: "Compaction", val: `${fmtInt(s.checkpoint.calls)} (${fmtCompact(s.checkpoint.total)})` },
  ];
  for (const it of items) {
    const box = document.createElement("div");
    box.className = "mini-stat";
    const l = document.createElement("div");
    l.className = "mini-stat-label";
    l.textContent = it.label;
    const v = document.createElement("div");
    v.className = "mini-stat-val tabular";
    v.textContent = it.val;
    box.appendChild(l);
    box.appendChild(v);
    statsEl.appendChild(box);
  }
}

function renderHeatmap(view: DashboardSlice): void {
  const isCost = state.mode === "cost";
  const isAll = state.mode === "all";
  const grid = isCost
    ? view.heatmap.cost
    : isAll
      ? view.heatmap.total
      : view.heatmap.non_cached;
  const callGrid = view.heatmap.calls;
  const dayNames = ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"];

  let maxCell = 0;
  let peakDay = 0;
  let peakHour = 0;
  for (let r = 0; r < 7; r++) {
    for (let c = 0; c < 24; c++) {
      const val = grid[r]?.[c] ?? 0;
      if (val > maxCell) {
        maxCell = val;
        peakDay = r;
        peakHour = c;
      }
    }
  }

  byId("heat-sub").textContent =
    maxCell > 0
      ? `Peak hour: ${dayNames[peakDay]} ${String(peakHour).padStart(2, "0")}:00 UTC (` +
        (isCost ? `${fmtUsd(maxCell)} est.` : `${fmtCompact(maxCell)} tokens`) +
        ")."
      : "No activity recorded in this scope.";

  const svg = document.getElementById("heatmap-chart") as SVGSVGElement | null;
  if (!svg) return;
  svg.innerHTML = "";

  const padL = 34;
  const padT = 18;
  const cellW = 18;
  const cellH = 16;
  const gap = 2.5;

  for (let c = 0; c < 24; c += 3) {
    const x = padL + c * (cellW + gap) + cellW / 2;
    const lbl = svgEl("text", {
      x,
      y: 12,
      "text-anchor": "middle",
      class: "axis-text tabular",
      style: "font-size: 9.5px;",
    });
    lbl.textContent = String(c).padStart(2, "0");
    svg.appendChild(lbl);
  }

  const colorFor = (val: number): string => {
    if (val <= 0 || maxCell <= 0) return "var(--heat-0)";
    const ratio = val / maxCell;
    if (ratio < 0.15) return "var(--heat-1)";
    if (ratio < 0.4) return "var(--heat-2)";
    if (ratio < 0.7) return "var(--heat-3)";
    return "var(--heat-4)";
  };

  for (let r = 0; r < 7; r++) {
    const y = padT + r * (cellH + gap);
    const dlbl = svgEl("text", {
      x: padL - 6,
      y: y + cellH / 2 + 3.5,
      "text-anchor": "end",
      class: "axis-text",
      style: "font-size: 10px;",
    });
    dlbl.textContent = dayNames[r] ?? "";
    svg.appendChild(dlbl);

    for (let c = 0; c < 24; c++) {
      const val = grid[r]?.[c] ?? 0;
      const calls = callGrid[r]?.[c] ?? 0;
      const rect = svgEl("rect", {
        x: padL + c * (cellW + gap),
        y,
        width: cellW,
        height: cellH,
        rx: 3,
        fill: colorFor(val),
      });
      rect.addEventListener("mouseenter", (evt) => {
        const hh = String(c).padStart(2, "0");
        showTooltip(
          evt as MouseEvent,
          `<div class="tt-title">${dayNames[r]} ${hh}:00-${hh}:59 UTC</div>` +
            `<div class="tt-row"><span>${isCost ? "Est. Cost" : isAll ? "All Tokens" : "Non-Cached"}</span><strong>${isCost ? fmtUsd(val) : fmtCompact(val)}</strong></div>` +
            `<div class="tt-row"><span>Calls</span><strong>${fmtInt(calls)}</strong></div>`,
        );
      });
      rect.addEventListener("mousemove", (evt) => moveTooltip(evt as MouseEvent));
      rect.addEventListener("mouseleave", hideTooltip);
      svg.appendChild(rect);
    }
  }
}

function renderWeeklyTable(view: DashboardSlice): void {
  const tbody = document.querySelector("#weekly-table tbody");
  const tfoot = document.querySelector("#weekly-table tfoot");
  if (!tbody || !tfoot) return;
  tbody.innerHTML = "";
  tfoot.innerHTML = "";

  for (const w of view.weekly) {
    const tr = document.createElement("tr");
    tr.className = `clickable tabular${state.selectedWeek === w.week ? " selected-row" : ""}`;
    let costTd: string;
    if (w.priced_tokens === 0) {
      costTd = '<td class="mono" style="color: var(--subtle);">n/a</td>';
    } else if (w.priced_pct < 99) {
      costTd = `<td class="mono" title="${escHtml(`${w.priced_pct.toFixed(1)}% priced`)}">${fmtUsd(w.cost_usd)}~</td>`;
    } else {
      costTd = `<td class="mono">${fmtUsd(w.cost_usd)}</td>`;
    }
    tr.innerHTML =
      `<td class="mono">${escHtml(w.week)}${w.is_partial ? "*" : ""}</td>` +
      `<td class="left mono">${escHtml(w.label)}</td>` +
      `<td class="mono">${fmtInt(w.convs)}</td>` +
      `<td class="mono">${fmtInt(w.calls)}</td>` +
      `<td class="mono"><strong>${fmtCompact(w.total)}</strong></td>` +
      `<td class="mono">${fmtCompact(w.fresh_in)}</td>` +
      `<td class="mono">${fmtCompact(w.cache_read)}</td>` +
      `<td class="mono">${fmtCompact(w.output)}</td>` +
      `<td class="mono">${fmtCompact(w.non_cached)}</td>` +
      costTd +
      `<td class="mono">${w.cache_hit_pct.toFixed(1)}%</td>` +
      `<td class="mono">${w.subagent_share_pct.toFixed(1)}%</td>`;
    tr.addEventListener("click", () => toggleWeekFilter(w.week));
    tbody.appendChild(tr);
  }

  const s = view.summary;
  const m = view.meta;
  const footRange = m.earliest_utc
    ? `${fmtDateShort(m.earliest_utc)} to ${fmtDateShort(m.latest_utc)}`
    : "No calls";
  const trFoot = document.createElement("tr");
  trFoot.className = "tabular";
  trFoot.innerHTML =
    `<td class="mono">Total</td>` +
    `<td class="left mono">${escHtml(footRange)}</td>` +
    `<td class="mono">${fmtInt(m.conversations_count)}</td>` +
    `<td class="mono">${fmtInt(s.calls)}</td>` +
    `<td class="mono">${fmtCompact(s.total)}</td>` +
    `<td class="mono">${fmtCompact(s.fresh_in)}</td>` +
    `<td class="mono">${fmtCompact(s.cache_read)}</td>` +
    `<td class="mono">${fmtCompact(s.output)}</td>` +
    `<td class="mono">${fmtCompact(s.non_cached)}</td>` +
    `<td class="mono" title="${escHtml(`${s.priced_pct.toFixed(1)}% of all tokens priced`)}">${fmtUsd(s.cost_usd)}</td>` +
    `<td class="mono">${s.cache_hit_pct.toFixed(1)}%</td>` +
    `<td class="mono">${s.subagent_share_pct.toFixed(1)}%</td>`;
  tfoot.appendChild(trFoot);
}

function renderConversationsTable(view: DashboardSlice): void {
  const q = state.convSearch.trim().toLowerCase();
  const rows: TopConversationItem[] = view.top_conversations.filter((c) => {
    if (!q) return true;
    const srcLabel = c.source === "opencode" ? "oc opencode" : "agy antigravity";
    return (
      c.title.toLowerCase().includes(q) ||
      c.id.toLowerCase().includes(q) ||
      c.primary_model.toLowerCase().includes(q) ||
      srcLabel.includes(q)
    );
  });

  const key = state.convSortKey;
  const dir = state.convSortDir;
  rows.sort((a, b) => {
    const av = a[key];
    const bv = b[key];
    if (typeof av === "string" && typeof bv === "string") {
      return av.localeCompare(bv) * dir;
    }
    return (Number(av) - Number(bv)) * dir;
  });

  byId("conv-sub").textContent =
    `Showing ${rows.length} of ${view.top_conversations.length} top sessions by tokens and est. cost.`;

  const tbody = document.querySelector("#conv-table tbody");
  if (!tbody) return;
  tbody.innerHTML = "";
  for (const c of rows) {
    const tr = document.createElement("tr");
    tr.className = "tabular";

    const tdTitle = document.createElement("td");
    tdTitle.className = "left conv-title-cell";
    tdTitle.title = `${c.title} (${c.id})`;
    const wrap = document.createElement("span");
    wrap.className = "conv-title-wrap";
    wrap.appendChild(sourcePill(c.source));
    const titleSpan = document.createElement("span");
    titleSpan.className = "conv-title-text";
    titleSpan.textContent = c.title;
    wrap.appendChild(titleSpan);
    tdTitle.appendChild(wrap);

    const tdDepth = document.createElement("td");
    tdDepth.className = "left";
    const depthPill = document.createElement("span");
    depthPill.className = `pill ${c.depth > 0 ? "pill-sub" : "pill-neutral"}`;
    depthPill.textContent = c.depth === 0 ? "Root" : `Sub L${c.depth}`;
    tdDepth.appendChild(depthPill);

    const tdModel = document.createElement("td");
    tdModel.className = "left";
    const modPill = document.createElement("span");
    modPill.className = "pill pill-neutral";
    modPill.textContent = c.primary_model;
    tdModel.appendChild(modPill);

    const tdDate = document.createElement("td");
    tdDate.className = "mono";
    tdDate.textContent = c.last_date;

    const tdCalls = document.createElement("td");
    tdCalls.className = "mono";
    tdCalls.textContent = fmtInt(c.calls);

    const tdTot = document.createElement("td");
    tdTot.className = "mono";
    const strongTot = document.createElement("strong");
    strongTot.textContent = fmtCompact(c.total);
    tdTot.appendChild(strongTot);

    const tdNc = document.createElement("td");
    tdNc.className = "mono";
    tdNc.textContent = fmtCompact(c.non_cached);

    const tdOut = document.createElement("td");
    tdOut.className = "mono";
    tdOut.textContent = fmtCompact(c.output);

    const tdCost = document.createElement("td");
    tdCost.className = "mono";
    if (c.priced_tokens === 0) {
      tdCost.style.color = "var(--subtle)";
      tdCost.textContent = "n/a";
    } else {
      tdCost.textContent = fmtUsd(c.cost_usd) + (c.priced_pct < 99 ? "~" : "");
      if (c.priced_pct < 99) tdCost.title = `${c.priced_pct.toFixed(1)}% priced`;
    }

    const tdCache = document.createElement("td");
    tdCache.className = "mono";
    tdCache.textContent = `${c.cache_hit_pct.toFixed(1)}%`;

    tr.append(tdTitle, tdDepth, tdModel, tdDate, tdCalls, tdTot, tdNc, tdOut, tdCost, tdCache);
    tbody.appendChild(tr);
  }
}

function renderAll(view: DashboardSlice): void {
  if (state.selectedWeek && !view.weekly.some((w) => w.week === state.selectedWeek)) {
    state.selectedWeek = null;
  }
  renderHeader(view);
  renderKPIs(view);
  renderWeeklyChart(view);
  renderDailyChart(view);
  renderModelMix(view);
  renderSubagentAndEfficiency(view);
  renderHeatmap(view);
  renderWeeklyTable(view);
  renderConversationsTable(view);
}

function toggleWeekFilter(weekKey: string): void {
  if (!currentSlice) return;
  state.selectedWeek = state.selectedWeek === weekKey ? null : weekKey;
  renderWeeklyChart(currentSlice);
  renderDailyChart(currentSlice);
  renderWeeklyTable(currentSlice);
}

function showError(msg: string | null): void {
  const banner = byId("error-banner");
  if (!msg) {
    banner.textContent = "";
    banner.classList.add("hidden");
  } else {
    banner.textContent = msg;
    banner.classList.remove("hidden");
  }
}

function applyPayload(data: DashboardPayload): void {
  const slice = getActiveSlice(data, state.source);
  if (!slice) {
    showError(`Telemetry source "${state.source}" is missing from the current snapshot.`);
    return;
  }
  if (state.selectedWeek && !slice.weekly.some((w) => w.week === state.selectedWeek)) {
    state.selectedWeek = null;
  }
  currentSlice = slice;
  showError(null);
  renderAll(slice);
}

async function fetchWindowData(win: WindowFilter, forceReload = false): Promise<void> {
  if (!forceReload) {
    const cached = payloadCache.get(win);
    if (cached) {
      activeController?.abort();
      activeController = null;
      activeRequestSeq += 1;
      applyPayload(cached);
      return;
    }
  }

  activeController?.abort();
  const controller = new AbortController();
  activeController = controller;
  const reqSeq = ++activeRequestSeq;

  try {
    const resp = await fetch(buildApiDataUrl(win), {
      cache: "no-store",
      signal: controller.signal,
    });
    if (!resp.ok) {
      throw new Error(`Failed loading telemetry (${resp.status})`);
    }
    const data = (await resp.json()) as DashboardPayload;
    if (reqSeq !== activeRequestSeq) {
      return;
    }
    payloadCache.set(win, data);
    applyPayload(data);
  } catch (err) {
    if (err instanceof DOMException && err.name === "AbortError") {
      return;
    }
    if (reqSeq !== activeRequestSeq) {
      return;
    }
    throw err;
  } finally {
    if (activeController === controller) {
      activeController = null;
    }
  }
}

function wireEvents(): void {
  byId("theme-toggle").addEventListener("click", () => {
    const isDark = document.documentElement.getAttribute("data-theme") === "dark";
    const next = isDark ? "light" : "dark";
    localStorage.setItem("ag-token-dashboard-theme", next);
    applyTheme(next);
  });

  const refreshBtn = byId<HTMLButtonElement>("refresh-data-btn");
  refreshBtn.addEventListener("click", async () => {
    refreshBtn.disabled = true;
    refreshBtn.textContent = "Refreshing...";
    try {
      const resp = await fetch("/api/refresh", { method: "POST" });
      if (!resp.ok) {
        throw new Error(`HTTP ${resp.status}`);
      }
      payloadCache.clear();
      await fetchWindowData(state.window, true);
      refreshBtn.textContent = "Refresh";
    } catch (err) {
      refreshBtn.textContent = "Refresh failed";
      showError(`Refresh failed: ${err instanceof Error ? err.message : String(err)}`);
      setTimeout(() => {
        refreshBtn.textContent = "Refresh";
      }, 2500);
    } finally {
      refreshBtn.disabled = false;
    }
  });

  document.querySelectorAll<HTMLButtonElement>("[data-window]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const win = btn.getAttribute("data-window") as WindowFilter | null;
      if (!win) return;
      state.window = win;
      document
        .querySelectorAll<HTMLButtonElement>("[data-window]")
        .forEach((b) => b.classList.toggle("active", b === btn));
      void fetchWindowData(win).catch((err) => {
        showError(`Failed switching window: ${err instanceof Error ? err.message : String(err)}`);
      });
    });
  });

  document.querySelectorAll<HTMLButtonElement>("[data-source]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const src = btn.getAttribute("data-source") as SourceFilter | null;
      if (!src) return;
      state.source = src;
      document
        .querySelectorAll<HTMLButtonElement>("[data-source]")
        .forEach((b) => b.classList.toggle("active", b === btn));
      const cached = payloadCache.get(state.window);
      if (!cached) {
        void fetchWindowData(state.window).catch((err) => {
          showError(`Failed switching source: ${err instanceof Error ? err.message : String(err)}`);
        });
        return;
      }
      applyPayload(cached);
    });
  });

  document.querySelectorAll<HTMLButtonElement>("[data-mode]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const mode = btn.getAttribute("data-mode") as MetricMode | null;
      if (!mode || !currentSlice) return;
      state.mode = mode;
      document
        .querySelectorAll<HTMLButtonElement>("[data-mode]")
        .forEach((b) => b.classList.toggle("active", b === btn));
      renderKPIs(currentSlice);
      renderWeeklyChart(currentSlice);
      renderDailyChart(currentSlice);
      renderHeatmap(currentSlice);
    });
  });

  byId("week-filter-chip").addEventListener("click", () => {
    if (!currentSlice) return;
    state.selectedWeek = null;
    renderWeeklyChart(currentSlice);
    renderDailyChart(currentSlice);
    renderWeeklyTable(currentSlice);
  });

  document.querySelectorAll<HTMLButtonElement>("[data-model-sort]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const sortKey = btn.getAttribute("data-model-sort") as ModelSortKey | null;
      if (!sortKey || !currentSlice) return;
      state.modelSort = sortKey;
      document
        .querySelectorAll<HTMLButtonElement>("[data-model-sort]")
        .forEach((b) => b.classList.toggle("active", b === btn));
      renderModelMix(currentSlice);
    });
  });

  byId<HTMLInputElement>("conv-search").addEventListener("input", (evt) => {
    if (!currentSlice) return;
    state.convSearch = (evt.target as HTMLInputElement).value;
    renderConversationsTable(currentSlice);
  });

  document.querySelectorAll<HTMLTableCellElement>("#conv-table th.sortable").forEach((th) => {
    th.addEventListener("click", () => {
      const key = th.getAttribute("data-sort") as ConvSortKey | null;
      if (!key || !currentSlice) return;
      if (state.convSortKey === key) {
        state.convSortDir = state.convSortDir === 1 ? -1 : 1;
      } else {
        state.convSortKey = key;
        state.convSortDir = key === "title" ? 1 : -1;
      }
      renderConversationsTable(currentSlice);
    });
  });

  byId("copy-cmd").addEventListener("click", () => {
    const text = byId("refresh-cmd").textContent ?? "";
    const btn = byId("copy-cmd");
    if (navigator.clipboard?.writeText) {
      void navigator.clipboard.writeText(text).then(() => {
        btn.textContent = "Copied";
        setTimeout(() => {
          btn.textContent = "Copy";
        }, 1500);
      });
    }
  });
}

initTheme();
wireEvents();
void fetchWindowData(state.window).catch((err) => {
  byId("header-subtitle").textContent = "Unable to load telemetry data.";
  showError(`Failed loading telemetry: ${err instanceof Error ? err.message : String(err)}`);
});
