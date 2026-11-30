import { useId, useMemo, useRef, useState } from "react";
import { hhmm, hhmmss } from "../../format";
import { niceMax, separate, spreadIndices } from "./scales";
import { useWidth } from "./useWidth";
import { EmptyChart } from "./ChartCard";

export interface LineSeries {
  key: string;
  label: string;
  color: string;
  values: (number | null)[]; // null = no data (gap)
}

interface Props {
  times: number[];
  series: LineSeries[];
  format: (v: number) => string;
  /** Fixed axis maximum (for percentages); otherwise derived from the data. */
  yMax?: number;
  height?: number;
  ariaLabel: string;
  /** Soft wash under the line (single series only). */
  area?: boolean;
  /** Smallest axis maximum when the data is tiny (avoids zooming into noise). */
  minMax?: number;
  /** Format for axis ticks (whole numbers read better than the tooltip's precise values). */
  tickFormat?: (v: number) => string;
}

/**
 * Time-series lines: 2px round lines, hairline solid grid, 8px end dots with a 2px
 * surface ring, selective direct labels at the line ends (up to 4 series), a
 * snapping crosshair, and one tooltip listing every series. Arrow keys move it.
 */
export function LineChart({ times, series, format, yMax, height = 190, ariaLabel, area, minMax = 1, tickFormat }: Props) {
  const wrap = useRef<HTMLDivElement>(null);
  const width = useWidth(wrap);
  const [hover, setHover] = useState<number | null>(null);
  const gid = useId().replace(/:/g, "");
  const wash = !!area && series.length === 1; // single-series wash: ink line, yellow gradient, orange marker

  const labelEnds = series.length >= 2 && series.length <= 4;
  const n = times.length;

  const hasData = series.some((s) => s.values.some((v) => v !== null));
  const max = useMemo(() => {
    if (yMax) return yMax;
    const vals = series.flatMap((s) => s.values).filter((v): v is number => v !== null);
    return niceMax(Math.max(0, ...vals), minMax);
  }, [series, yMax, minMax]);

  const tf = tickFormat ?? format;
  const ticks = [0, 0.25, 0.5, 0.75, 1].map((f) => f * max);
  // the left margin fits the longest tick label (11px text is about 6.6px per character)
  const widest = Math.max(...ticks.map((t) => tf(t).length));
  const m = { l: Math.max(40, Math.ceil(widest * 6.6) + 16), r: labelEnds ? 92 : 16, t: 10, b: 22 };
  const iw = Math.max(40, width - m.l - m.r);
  const ih = height - m.t - m.b;

  const x = (i: number) => m.l + (n <= 1 ? 0 : (i / (n - 1)) * iw);
  const y = (v: number) => m.t + ih - (Math.min(v, max) / max) * ih;

  if (!hasData || n < 2) return <EmptyChart>No data yet. Samples appear every few seconds.</EmptyChart>;

  const xTicks = spreadIndices(n, Math.max(2, Math.min(5, Math.floor(iw / 90))));

  // line segments: broken at gaps; a lone point becomes a dot
  const paths = series.map((s) => {
    const segs: string[] = [];
    const areas: string[] = [];
    const dots: [number, number][] = [];
    let cur: [number, number][] = [];
    const base = m.t + ih;
    const flush = () => {
      if (cur.length === 1) dots.push(cur[0]);
      else if (cur.length > 1) {
        const line = "M" + cur.map(([px, py]) => `${px.toFixed(1)},${py.toFixed(1)}`).join("L");
        segs.push(line);
        // the wash closes at this segment's own first and last points, never at the axis
        areas.push(`${line}L${cur[cur.length - 1][0].toFixed(1)},${base}L${cur[0][0].toFixed(1)},${base}Z`);
      }
      cur = [];
    };
    s.values.forEach((v, i) => (v === null ? flush() : cur.push([x(i), y(v)])));
    flush();
    return { s, d: segs.join(" "), area: areas.join(" "), dots };
  });

  const ends = series.map((s) => {
    for (let i = s.values.length - 1; i >= 0; i--) if (s.values[i] !== null) return { i, v: s.values[i] as number };
    return null;
  });
  const labelYs = labelEnds
    ? separate(ends.map((e) => (e ? y(e.v) : 0)), 14, m.t + 6, m.t + ih)
    : [];

  const onMove = (clientX: number, rect: DOMRect) => {
    const px = clientX - rect.left - m.l;
    setHover(Math.max(0, Math.min(n - 1, Math.round((px / iw) * (n - 1)))));
  };
  const onKey = (e: React.KeyboardEvent) => {
    if (e.key === "ArrowLeft") setHover((h) => Math.max(0, (h ?? n) - 1));
    else if (e.key === "ArrowRight") setHover((h) => Math.min(n - 1, (h ?? -1) + 1));
    else if (e.key === "Escape") setHover(null);
    else return;
    e.preventDefault();
  };

  const tipLeft = hover === null ? 0 : x(hover);
  const flip = tipLeft > width - 190;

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
        onPointerMove={(e) => onMove(e.clientX, e.currentTarget.getBoundingClientRect())}
        onPointerLeave={() => setHover(null)}
        style={{ display: "block", outline: "none" }}
      >
        {/* grid and y labels: hairline, solid, recessive */}
        {ticks.map((t) => (
          <g key={t}>
            <line x1={m.l} x2={m.l + iw} y1={y(t)} y2={y(t)} stroke="var(--viz-grid)" strokeWidth={1} />
            <text x={m.l - 8} y={y(t) + 4} textAnchor="end" fontSize={11} fill="var(--viz-text-3)" className="tabular-nums">
              {tf(t)}
            </text>
          </g>
        ))}
        {xTicks.map((i, k) => (
          <text
            key={i}
            x={x(i)}
            y={height - 6}
            fontSize={11}
            fill="var(--viz-text-3)"
            textAnchor={k === 0 ? "start" : k === xTicks.length - 1 ? "end" : "middle"}
            className="tabular-nums"
          >
            {hhmm(times[i])}
          </text>
        ))}

        <defs>
          <linearGradient id={gid} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0" stopColor="var(--color-sun)" stopOpacity={0.9} />
            <stop offset="1" stopColor="var(--color-sun)" stopOpacity={0.05} />
          </linearGradient>
        </defs>
        <line x1={m.l} x2={m.l + iw} y1={m.t + ih} y2={m.t + ih} stroke="var(--color-ink)" strokeWidth={2} />
        {wash && paths[0].area && <path d={paths[0].area} fill={`url(#${gid})`} />}
        {paths.map(({ s, d, dots }) => (
          <g key={s.key}>
            {d && <path d={d} fill="none" stroke={wash ? "var(--color-ink)" : s.color} strokeWidth={2} strokeLinejoin="round" strokeLinecap="round" />}
            {dots.map(([px, py], i) => (
              <circle key={i} cx={px} cy={py} r={4} fill={s.color} stroke="var(--viz-surface)" strokeWidth={2} />
            ))}
          </g>
        ))}

        {/* end dots (8px, with the 2px surface ring) and direct labels */}
        {ends.map((e, k) =>
          e ? (
            <g key={series[k].key}>
              <circle cx={x(e.i)} cy={y(e.v)} r={wash ? 5 : 4} fill={wash ? "var(--color-tangerine)" : series[k].color} stroke={wash ? "var(--color-ink)" : "var(--viz-surface)"} strokeWidth={2} />
              {labelEnds && (
                <text x={x(e.i) + 10} y={labelYs[k] + 4} fontSize={11} fill="var(--viz-text-2)">
                  {series[k].label.length > 12 ? series[k].label.slice(0, 11) + "…" : series[k].label}
                </text>
              )}
            </g>
          ) : null,
        )}

        {hover !== null && (
          <g pointerEvents="none">
            <line x1={x(hover)} x2={x(hover)} y1={m.t} y2={m.t + ih} stroke="var(--color-ink)" strokeWidth={1.5} strokeDasharray="2 3" />
            {series.map((s) =>
              s.values[hover] !== null ? (
                <circle key={s.key} cx={x(hover)} cy={y(s.values[hover] as number)} r={wash ? 5 : 4} fill={wash ? "var(--color-tangerine)" : s.color} stroke={wash ? "var(--color-ink)" : "var(--viz-surface)"} strokeWidth={2} />
              ) : null,
            )}
          </g>
        )}
      </svg>

      {hover !== null && (
        <div
          role="status"
          className="pointer-events-none absolute top-2 z-10 min-w-36 rounded-lg border-2 border-ink px-2.5 py-2 text-xs shadow-pop"
          style={{
            left: flip ? undefined : tipLeft + 12,
            right: flip ? width - tipLeft + 12 : undefined,
            background: "var(--viz-tooltip)",
          }}
        >
          <div className="mb-1 tabular-nums" style={{ color: "var(--viz-text-3)" }}>
            {hhmmss(times[hover])}
          </div>
          {series.map((s) => (
            <div key={s.key} className="flex items-center gap-2">
              <span aria-hidden className="inline-block h-0.5 w-3 rounded-full" style={{ background: s.color }} />
              <span className="font-semibold tabular-nums" style={{ color: "var(--viz-text)" }}>
                {s.values[hover] === null ? "no data" : format(s.values[hover] as number)}
              </span>
              <span style={{ color: "var(--viz-text-2)" }}>{s.label}</span>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
