import { useMemo, useState } from "react";
import { AnimatedMetricText } from "./AnimatedMetricText";
import type { Preferences } from "./types";

export interface SpeedSample {
  t: number; // unix ms
  up: number; // bytes/sec
  down: number; // bytes/sec
}

type PeriodKey = "1m" | "5m" | "30m" | "3h";

const PERIODS: Array<{ key: PeriodKey; label: string; seconds: number }> = [
  { key: "1m", label: "1 min", seconds: 60 },
  { key: "5m", label: "5 min", seconds: 300 },
  { key: "30m", label: "30 min", seconds: 1800 },
  { key: "3h", label: "3 hours", seconds: 10800 }
];

const UNIT_META: Record<Preferences["speedUnit"], { divisor: number; suffix: string }> = {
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

function formatRate(bps: number, unit: Preferences["speedUnit"], precision: number): string {
  const meta = UNIT_META[unit] ?? UNIT_META.mib_s;
  const val = bps / meta.divisor;
  return `${val.toFixed(Math.max(0, Math.min(4, precision)))} ${meta.suffix}`;
}

function niceCeiling(value: number): number {
  if (value <= 0) return 10;
  const exp = Math.pow(10, Math.floor(Math.log10(value)));
  const frac = value / exp;
  let nice = 10;
  if (frac <= 1) nice = 1;
  else if (frac <= 2) nice = 2;
  else if (frac <= 2.5) nice = 2.5;
  else if (frac <= 5) nice = 5;
  return nice * exp;
}

interface Props {
  samples: SpeedSample[];
  speedUnit: Preferences["speedUnit"];
  speedPrecision: number;
  animateNumbers?: boolean;
  grouping?: boolean;
}

export function SpeedGraph({ samples, speedUnit, speedPrecision, animateNumbers = false, grouping = true }: Props) {
  const [period, setPeriod] = useState<PeriodKey>("5m");
  const [showUp, setShowUp] = useState(true);
  const [showDown, setShowDown] = useState(true);
  const [hoverIdx, setHoverIdx] = useState<number | null>(null);

  const meta = UNIT_META[speedUnit] ?? UNIT_META.mib_s;
  const periodSec = PERIODS.find((p) => p.key === period)?.seconds ?? 300;
  const latest = samples[samples.length - 1] ?? { t: Date.now(), up: 0, down: 0 };

  const buckets = useMemo(() => {
    const now = latest.t || Date.now();
    const start = now - periodSec * 1000;
    const bucketCount = 150;
    const stepMs = (periodSec * 1000) / bucketCount;
    const out: SpeedSample[] = Array.from({ length: bucketCount }, (_, i) => ({
      t: Math.round(start + (i + 0.5) * stepMs),
      up: 0,
      down: 0
    }));
    for (const s of samples) {
      if (s.t < start || s.t > now + 1000) continue;
      const idx = Math.min(bucketCount - 1, Math.max(0, Math.floor((s.t - start) / stepMs)));
      if (s.up > out[idx].up) out[idx].up = s.up;
      if (s.down > out[idx].down) out[idx].down = s.down;
    }
    return out;
  }, [samples, periodSec, latest.t]);

  const maxUnitVal = useMemo(() => {
    let peak = 0;
    for (const b of buckets) {
      if (showUp && b.up > peak) peak = b.up;
      if (showDown && b.down > peak) peak = b.down;
    }
    return niceCeiling(peak / meta.divisor);
  }, [buckets, showUp, showDown, meta.divisor]);

  const W = 720;
  const H = 220;
  const padL = 74;
  const padR = 14;
  const padT = 14;
  const padB = 26;
  const plotW = W - padL - padR;
  const plotH = H - padT - padB;

  const toX = (i: number) => padL + (i / (buckets.length - 1)) * plotW;
  const toY = (bps: number) => {
    const unitVal = bps / meta.divisor;
    const ratio = Math.min(1, Math.max(0, unitVal / maxUnitVal));
    return padT + plotH - ratio * plotH;
  };

  const upPoints = buckets.map((b, i) => `${toX(i).toFixed(1)},${toY(b.up).toFixed(1)}`).join(" ");
  const downPoints = buckets.map((b, i) => `${toX(i).toFixed(1)},${toY(b.down).toFixed(1)}`).join(" ");
  const yTicks = [0, 0.25, 0.5, 0.75, 1];
  const hovered = hoverIdx !== null ? buckets[hoverIdx] : null;

  return (
    <section className="panel speed-graph-panel" aria-label="Global speed graph">
      <div className="speed-graph-toolbar">
        <div className="speed-legend">
          <label className="speed-toggle">
            <input type="checkbox" checked={showUp} onChange={(e) => setShowUp(e.target.checked)} />
            <span className="legend-dot up" />
            <span>Total Upload:</span>
            <strong className="num">
              <AnimatedMetricText text={formatRate(latest.up, speedUnit, speedPrecision)} enabled={animateNumbers} grouping={grouping} />
            </strong>
          </label>
          <label className="speed-toggle">
            <input type="checkbox" checked={showDown} onChange={(e) => setShowDown(e.target.checked)} />
            <span className="legend-dot down" />
            <span>Total Download:</span>
            <strong className="num">
              <AnimatedMetricText text={formatRate(latest.down, speedUnit, speedPrecision)} enabled={animateNumbers} grouping={grouping} />
            </strong>
          </label>
        </div>
        <label className="speed-period">
          Period:
          <select value={period} onChange={(e) => setPeriod(e.target.value as PeriodKey)}>
            {PERIODS.map((p) => (
              <option key={p.key} value={p.key}>
                {p.label}
              </option>
            ))}
          </select>
        </label>
      </div>

      <div className="speed-chart-box">
        <svg
          className="speed-chart-svg"
          viewBox={`0 0 ${W} ${H}`}
          preserveAspectRatio="none"
          onMouseMove={(e) => {
            const rect = e.currentTarget.getBoundingClientRect();
            const relX = ((e.clientX - rect.left) / rect.width) * W;
            const idx = Math.round(((relX - padL) / plotW) * (buckets.length - 1));
            if (idx >= 0 && idx < buckets.length) setHoverIdx(idx);
            else setHoverIdx(null);
          }}
          onMouseLeave={() => setHoverIdx(null)}
        >
          {yTicks.map((t) => {
            const y = padT + plotH * (1 - t);
            const val = maxUnitVal * t;
            const label = val >= 100 ? val.toFixed(0) : val >= 10 ? val.toFixed(1) : val.toFixed(2);
            return (
              <g key={t}>
                <line x1={padL} y1={y} x2={W - padR} y2={y} stroke="var(--border)" strokeDasharray="3 3" />
                <text x={padL - 8} y={y + 4} textAnchor="end" fontSize="11" fill="var(--text-muted)">
                  {label} {meta.suffix}
                </text>
              </g>
            );
          })}

          {[0, 0.25, 0.5, 0.75, 1].map((t) => {
            const x = padL + plotW * t;
            const secAgo = Math.round(periodSec * (1 - t));
            const label =
              secAgo === 0
                ? "Now"
                : secAgo >= 3600
                  ? `-${(secAgo / 3600).toFixed(1)}h`
                  : secAgo >= 60
                    ? `-${Math.round(secAgo / 60)}m`
                    : `-${secAgo}s`;
            return (
              <g key={t}>
                <line x1={x} y1={padT} x2={x} y2={padT + plotH} stroke="var(--border)" strokeDasharray="3 3" />
                <text x={x} y={H - 6} textAnchor="middle" fontSize="11" fill="var(--text-muted)">
                  {label}
                </text>
              </g>
            );
          })}

          {showUp && (
            <polyline fill="none" stroke="#4f8bff" strokeWidth="2" strokeLinejoin="round" points={upPoints} />
          )}
          {showDown && (
            <polyline fill="none" stroke="#22c55e" strokeWidth="2" strokeLinejoin="round" points={downPoints} />
          )}

          {hoverIdx !== null && (
            <line
              x1={toX(hoverIdx)}
              y1={padT}
              x2={toX(hoverIdx)}
              y2={padT + plotH}
              stroke="var(--text-muted)"
              strokeWidth="1"
            />
          )}
        </svg>

        {hovered && (
          <div className="speed-tooltip num">
            <span>{new Date(hovered.t).toLocaleTimeString()}</span>
            <span>Up: {formatRate(hovered.up, speedUnit, speedPrecision)}</span>
            <span>Down: {formatRate(hovered.down, speedUnit, speedPrecision)}</span>
          </div>
        )}
      </div>
    </section>
  );
}
