import { useRef, useState } from "react";
import { hhmm, hhmmss } from "../../format";
import { niceCountMax, spreadIndices } from "./scales";
import { useWidth } from "./useWidth";
import { EmptyChart } from "./ChartCard";

export interface ColumnSeries {
  key: string;
  label: string;
  color: string;
  values: number[];
}

/**
 * Stacked columns over time. Columns are at most 28px wide, grow from one
 * ink baseline, are pastel with a 2px ink outline (the outline separates stacked
 * segments). Hovering a column lifts it and lists every series' value.
 */
export function ColumnChart({
  times,
  series,
  height = 170,
  ariaLabel,
  emptyText = "Nothing happened in this window.",
}: {
  times: number[];
  series: ColumnSeries[];
  height?: number;
  ariaLabel: string;
  emptyText?: string;
}) {
  const wrap = useRef<HTMLDivElement>(null);
  const width = useWidth(wrap);
  const [hover, setHover] = useState<number | null>(null);

  const m = { l: 40, r: 8, t: 10, b: 22 };
  const iw = Math.max(40, width - m.l - m.r);
  const ih = height - m.t - m.b;
  const n = times.length;
  const totals = times.map((_, i) => series.reduce((a, s) => a + (s.values[i] ?? 0), 0));
  const maxTotal = Math.max(0, ...totals);

  if (n < 2 || maxTotal === 0) return <EmptyChart>{emptyText}</EmptyChart>;

  const max = niceCountMax(maxTotal);
  const slot = iw / n;
  const colW = Math.min(28, slot * 0.7);
  const y = (v: number) => m.t + ih - (v / max) * ih;
  const xTicks = spreadIndices(n, Math.max(2, Math.min(5, Math.floor(iw / 90))));

  const onKey = (e: React.KeyboardEvent) => {
    if (e.key === "ArrowLeft") setHover((h) => Math.max(0, (h ?? n) - 1));
    else if (e.key === "ArrowRight") setHover((h) => Math.min(n - 1, (h ?? -1) + 1));
    else if (e.key === "Escape") setHover(null);
    else return;
    e.preventDefault();
  };
  const cx = (i: number) => m.l + slot * i + slot / 2;
  const flip = hover !== null && cx(hover) > width - 190;

  return (
    <div ref={wrap} className="relative" style={{ height }}>
      <svg
        width={width}
        height={height}
        role="img"
        aria-label={ariaLabel}
        tabIndex={0}
        onKeyDown={onKey}
        onFocus={() => hover === null && setHover(n - 1)}
        onBlur={() => setHover(null)}
        onPointerLeave={() => setHover(null)}
        style={{ display: "block", outline: "none" }}
      >
        {[0, 0.5, 1].map((f) => (
          <g key={f}>
            <line x1={m.l} x2={m.l + iw} y1={y(f * max)} y2={y(f * max)} stroke="var(--viz-grid)" strokeWidth={1} />
            <text x={m.l - 8} y={y(f * max) + 4} textAnchor="end" fontSize={11} fill="var(--viz-text-3)" className="tabular-nums">
              {Math.round(f * max)}
            </text>
          </g>
        ))}
        <line x1={m.l} x2={m.l + iw} y1={y(0)} y2={y(0)} stroke="var(--color-ink)" strokeWidth={2} />
        {xTicks.map((i, k) => (
          <text
            key={i}
            x={cx(i)}
            y={height - 6}
            fontSize={11}
            fill="var(--viz-text-3)"
            textAnchor={k === 0 ? "start" : k === xTicks.length - 1 ? "end" : "middle"}
            className="tabular-nums"
          >
            {hhmm(times[i])}
          </text>
        ))}

        {times.map((_, i) => {
          let below = 0; // stack height so far
          const parts = series.filter((s) => (s.values[i] ?? 0) > 0);
          return (
            <g key={i} opacity={hover === null || hover === i ? 1 : 0.55}>
              {parts.map((s, k) => {
                const v = s.values[i];
                const top = y(below + v);
                const bottom = y(below);
                below += v;
                void k;
                const h = Math.max(3, bottom - top);
                const yy = bottom - h;
                const x0 = cx(i) - colW / 2;
                // pastel fill + 2px ink outline: the outline carries the 3:1 contrast, the fill carries identity
                return <rect key={s.key} x={x0} y={yy} width={colW} height={h} fill={s.color} stroke="var(--color-ink)" strokeWidth={2} strokeLinejoin="round" />;
              })}
              {/* the hit target is the whole slot, taller than the mark */}
              <rect
                x={m.l + slot * i}
                y={m.t}
                width={slot}
                height={ih}
                fill="transparent"
                onPointerMove={() => setHover(i)}
              />
            </g>
          );
        })}
      </svg>

      {hover !== null && (
        <div
          role="status"
          className="pointer-events-none absolute top-2 z-10 min-w-36 rounded-lg border-2 border-ink px-2.5 py-2 text-xs shadow-pop"
          style={{
            left: flip ? undefined : cx(hover) + 14,
            right: flip ? width - cx(hover) + 14 : undefined,
            background: "var(--viz-tooltip)",
          }}
        >
          <div className="mb-1 tabular-nums" style={{ color: "var(--viz-text-3)" }}>
            {hhmmss(times[hover])}
          </div>
          {series.map((s) => (
            <div key={s.key} className="flex items-center gap-2">
              <span aria-hidden className="inline-block size-2.5 rounded-sm border-2 border-ink" style={{ background: s.color }} />
              <span className="font-semibold tabular-nums" style={{ color: "var(--viz-text)" }}>
                {s.values[hover] ?? 0}
              </span>
              <span style={{ color: "var(--viz-text-2)" }}>{s.label}</span>
            </div>
          ))}
          {series.length > 1 && (
            <div className="mt-1 border-t pt-1 tabular-nums" style={{ borderColor: "var(--viz-grid)", color: "var(--viz-text-2)" }}>
              {totals[hover]} total
            </div>
          )}
        </div>
      )}
    </div>
  );
}
