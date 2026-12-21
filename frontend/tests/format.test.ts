import { describe, expect, test } from "bun:test";
import {
  buildApiDataUrl,
  fmtCompact,
  fmtDateShort,
  fmtInt,
  fmtUsd,
  fmtUsdShort,
  formatWindowLabel,
  getActiveSlice,
} from "../src/format";
import type { DashboardPayload, DashboardSlice } from "../src/types";

describe("frontend formatting helpers", () => {
  test("formats compact token counts", () => {
    expect(fmtCompact(4_595_991_887)).toBe("4.60B");
    expect(fmtCompact(12_340_000)).toBe("12.3M");
    expect(fmtCompact(9_400)).toBe("9.4K");
    expect(fmtCompact(42)).toBe("42");
  });

  test("formats USD values and integer counts", () => {
    expect(fmtUsd(0)).toBe("$0.00");
    expect(fmtUsd(0.0042)).toBe("$0.0042");
    expect(fmtUsd(1573.3137)).toBe("$1,573.31");
    expect(fmtUsdShort(1573.31)).toBe("$1.57K");
    expect(fmtUsdShort(120)).toBe("$120");
    expect(fmtUsdShort(12.0)).toBe("$12");
    expect(fmtUsdShort(0.49)).toBe("$0.49");
    expect(fmtInt(34044)).toBe("34,044");
  });

  test("formats UTC dates and handles missing input", () => {
    expect(fmtDateShort("")).toBe("");
    expect(fmtDateShort("2026-12-20T19:39:14Z")).toBe("Dec 20, 2026");
  });

  test("selects active source slice safely", () => {
    const agySlice = { meta: { source: "antigravity" } } as DashboardSlice;
    const ocSlice = { meta: { source: "opencode" } } as DashboardSlice;
    const payload = {
      meta: { source: "all" },
      sources: { antigravity: agySlice, opencode: ocSlice },
    } as DashboardPayload;
    expect(getActiveSlice(payload, "all")).toBe(payload);
    expect(getActiveSlice(payload, "antigravity")).toBe(agySlice);
    expect(getActiveSlice(payload, "opencode")).toBe(ocSlice);
  });

  test("formats window labels and builds API URLs", () => {
    expect(formatWindowLabel("7d")).toBe("Last 7d");
    expect(formatWindowLabel("30d")).toBe("Last 30d");
    expect(formatWindowLabel("90d")).toBe("Last 90d");
    expect(formatWindowLabel("all")).toBe("All time");
    expect(buildApiDataUrl("7d")).toBe("/api/data?window=7d");
    expect(buildApiDataUrl("30d")).toBe("/api/data?window=30d");
    expect(buildApiDataUrl("all")).toBe("/api/data?window=all");
  });
});
