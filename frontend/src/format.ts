import type { DashboardPayload, DashboardSlice, SourceFilter, WindowFilter } from "./types";

export function formatWindowLabel(win: WindowFilter): string {
  switch (win) {
    case "7d":
      return "Last 7d";
    case "30d":
      return "Last 30d";
    case "90d":
      return "Last 90d";
    case "all":
      return "All time";
  }
}

export function buildApiDataUrl(win: WindowFilter): string {
  return `/api/data?window=${encodeURIComponent(win)}`;
}

export function getActiveSlice(
  payload: DashboardPayload,
  source: SourceFilter,
): DashboardSlice | null {
  if (source === "all") return payload;
  return payload.sources?.[source] ?? null;
}

export function fmtCompact(n: number): string {
  const abs = Math.abs(n);
  if (abs >= 1e9) return `${(n / 1e9).toFixed(2)}B`;
  if (abs >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (abs >= 1e3) return `${(n / 1e3).toFixed(1)}K`;
  return String(Math.round(n));
}

export function fmtInt(n: number): string {
  return Math.round(n).toLocaleString("en-US");
}

export function fmtUsd(n: number): string {
  const num = Number(n) || 0;
  const abs = Math.abs(num);
  if (abs === 0) return "$0.00";
  if (abs < 0.01) return `${num < 0 ? "-$" : "$"}${abs.toFixed(4)}`;
  return `${num < 0 ? "-$" : "$"}${abs.toLocaleString("en-US", {
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  })}`;
}

export function fmtUsdShort(n: number): string {
  const num = Number(n) || 0;
  const abs = Math.abs(num);
  const sign = num < 0 ? "-" : "";
  if (abs === 0) return "$0";
  if (abs >= 1e6) return `${sign}$${(abs / 1e6).toFixed(2)}M`;
  if (abs >= 1e3) return `${sign}$${(abs / 1e3).toFixed(2)}K`;
  if (abs >= 100) return `${sign}$${Math.round(abs)}`;
  if (abs >= 10) return `${sign}$${abs.toFixed(1).replace(/\.0$/, "")}`;
  if (abs >= 0.1) return `${sign}$${abs.toFixed(2)}`;
  return `${sign}$${abs.toFixed(3)}`;
}

export function fmtDateShort(isoUtc: string): string {
  if (!isoUtc) return "";
  const d = new Date(isoUtc);
  if (Number.isNaN(d.getTime())) return isoUtc;
  const mon = d.toLocaleString("en-US", { month: "short", timeZone: "UTC" });
  return `${mon} ${d.getUTCDate()}, ${d.getUTCFullYear()}`;
}
