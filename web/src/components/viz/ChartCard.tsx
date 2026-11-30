import { useState, type ReactNode } from "react";

export interface LegendItem {
  label: string;
  color: string;
  kind?: "line" | "box";
}

/** A titled chart with a legend (always, for 2+ series), and a Chart/Table switch so every value is reachable without hovering. */
export function ChartCard({
  title,
  subtitle,
  legend,
  chart,
  table,
  stale,
  icon,
}: {
  title: string;
  subtitle?: string;
  legend?: LegendItem[];
  chart: ReactNode;
  table: ReactNode;
  stale?: boolean;
  icon?: ReactNode;
}) {
  const [view, setView] = useState<"chart" | "table">("chart");
  return (
    <section
      className="viz-root rounded-xl border-2 border-ink p-4 shadow-pop transition-opacity"
      style={{ background: "var(--viz-surface)", opacity: stale ? 0.6 : 1 }}
      aria-label={title}
    >
      <header className="mb-2 flex items-start justify-between gap-3">
        <div className="min-w-0">
          <h3 className="flex items-center gap-1.5 text-sm font-semibold" style={{ color: "var(--viz-text)" }}>
            {icon}
            {title}
          </h3>
          {subtitle && (
            <p className="text-xs" style={{ color: "var(--viz-text-3)" }}>
              {subtitle}
            </p>
          )}
        </div>
        <div role="group" aria-label={`${title} view`} className="flex shrink-0 gap-1.5 text-xs">
          {(["chart", "table"] as const).map((v) => (
            <button
              key={v}
              aria-pressed={view === v}
              onClick={() => setView(v)}
              className={`pop rounded-full border-2 border-ink px-2.5 py-0.5 font-extrabold capitalize ${
                view === v ? "bg-ink text-white" : "bg-sun text-ink"
              }`}
            >
              {v}
            </button>
          ))}
        </div>
      </header>
      {legend && legend.length >= 2 && (
        <ul className="mb-2 flex flex-wrap gap-x-4 gap-y-1 text-xs" style={{ color: "var(--viz-text-2)" }}>
          {legend.map((l) => (
            <li key={l.label} className="flex items-center gap-1.5">
              <span
                aria-hidden
                className={l.kind === "box" ? "inline-block size-3 rounded-sm border-2 border-ink" : "inline-block h-0.5 w-3.5 rounded-full"}
                style={{ background: l.color }}
              />
              {l.label}
            </li>
          ))}
        </ul>
      )}
      {view === "chart" ? chart : <div className="max-h-64 overflow-auto">{table}</div>}
    </section>
  );
}

export function DataTable({ head, rows }: { head: string[]; rows: (string | number)[][] }) {
  return (
    <table className="w-full text-left text-xs tabular-nums" style={{ color: "var(--viz-text-2)" }}>
      <thead className="sticky top-0" style={{ background: "var(--viz-surface)", color: "var(--viz-text-3)" }}>
        <tr>
          {head.map((h) => (
            <th key={h} className="px-2 py-1 font-medium">
              {h}
            </th>
          ))}
        </tr>
      </thead>
      <tbody>
        {rows.map((r, i) => (
          <tr key={i} className="border-t" style={{ borderColor: "var(--viz-grid)" }}>
            {r.map((c, j) => (
              <td key={j} className="px-2 py-1" style={j === 0 ? { color: "var(--viz-text-3)" } : undefined}>
                {c}
              </td>
            ))}
          </tr>
        ))}
      </tbody>
    </table>
  );
}

export function EmptyChart({ children }: { children: ReactNode }) {
  return (
    <div className="grid h-32 place-items-center text-xs" style={{ color: "var(--viz-text-3)" }}>
      {children}
    </div>
  );
}
