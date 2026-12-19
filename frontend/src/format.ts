import type { Preferences } from "./types";

const FIXED_SIZE_UNITS: Record<string, { div: number; label: string; isBytes?: boolean }> = {
  b: { div: 1, label: "B", isBytes: true },
  kib: { div: 1024, label: "KiB" },
  mib: { div: 1024 * 1024, label: "MiB" },
  gib: { div: 1024 * 1024 * 1024, label: "GiB" },
  kb: { div: 1000, label: "kB" },
  mb: { div: 1000 * 1000, label: "MB" },
  gb: { div: 1000 * 1000 * 1000, label: "GB" }
};

export const SPEED_UNIT_META: Record<Preferences["speedUnit"], { divisor: number; suffix: string }> = {
  b_s: { divisor: 1, suffix: "B/s" },
  kib_s: { divisor: 1024, suffix: "KiB/s" },
  mib_s: { divisor: 1024 * 1024, suffix: "MiB/s" },
  gib_s: { divisor: 1024 * 1024 * 1024, suffix: "GiB/s" },
  kb_s: { divisor: 1000, suffix: "kB/s" },
  mb_s: { divisor: 1000 * 1000, suffix: "MB/s" },
  gb_s: { divisor: 1000 * 1000 * 1000, suffix: "GB/s" },
  kbps: { divisor: 125, suffix: "kbps" },
  mbps: { divisor: 125000, suffix: "Mbps" },
  gbps: { divisor: 125000000, suffix: "Gbps" }
};

function applyGrouping(numStr: string, grouping: boolean): string {
  if (!grouping) return numStr;
  const [intPart, fracPart] = numStr.split(".");
  const grouped = intPart.replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  return fracPart !== undefined ? `${grouped}.${fracPart}` : grouped;
}

export function formatSize(
  bytes: number,
  prefs?: Pick<Preferences, "unitSystem" | "sizeUnit" | "bytePrecision" | "localeGrouping">
): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "—";
  const precision = prefs?.bytePrecision ?? 2;
  const grouping = prefs?.localeGrouping ?? true;
  const sizeUnit = prefs?.sizeUnit ?? "auto";
  let div = 1;
  let label = "B";
  let isBytes = false;
  if (sizeUnit !== "auto" && FIXED_SIZE_UNITS[sizeUnit]) {
    ({ div, label, isBytes = false } = FIXED_SIZE_UNITS[sizeUnit]);
  } else {
    const base = prefs?.unitSystem === "si" ? 1000 : 1024;
    const units = prefs?.unitSystem === "si" ? ["B", "kB", "MB", "GB", "TB"] : ["B", "KiB", "MiB", "GiB", "TiB"];
    let idx = 0;
    let val = bytes;
    while (idx < units.length - 1 && val >= base) {
      val /= base;
      idx++;
    }
    div = Math.pow(base, idx);
    label = units[idx];
    isBytes = idx === 0;
  }
  const numStr = isBytes ? String(Math.round(bytes)) : (bytes / div).toFixed(precision);
  return `${applyGrouping(numStr, grouping)} ${label}`;
}

export function formatSpeed(
  bps: number,
  prefs?: Pick<Preferences, "speedUnit" | "speedPrecision" | "localeGrouping">
): string {
  const unit = prefs?.speedUnit ?? "mib_s";
  const precision = Math.max(0, Math.min(4, prefs?.speedPrecision ?? 2));
  const grouping = prefs?.localeGrouping ?? true;
  const meta = SPEED_UNIT_META[unit] ?? SPEED_UNIT_META.mib_s;
  const numStr = (bps / meta.divisor).toFixed(precision);
  return `${applyGrouping(numStr, grouping)} ${meta.suffix}`;
}
