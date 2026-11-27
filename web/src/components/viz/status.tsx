import type { ReactNode } from "react";

/** Status is never color alone: every status color ships with an icon and a label. */
export type Tone = "good" | "warning" | "critical" | "neutral";

const color: Record<Tone, string> = {
  good: "var(--status-good)",
  warning: "var(--status-warning)",
  critical: "var(--status-critical)",
  neutral: "var(--viz-text-3)",
};

export function StatusIcon({ tone, size = 14 }: { tone: Tone; size?: number }) {
  const c = color[tone];
  const common = { width: size, height: size, viewBox: "0 0 16 16", fill: "none", stroke: c, strokeWidth: 1.8, strokeLinecap: "round", strokeLinejoin: "round", "aria-hidden": true } as const;
  switch (tone) {
    case "good":
      return (
        <svg {...common}>
          <circle cx="8" cy="8" r="6.2" />
          <path d="M5 8.3l2 2 4-4.2" />
        </svg>
      );
    case "warning":
      return (
        <svg {...common}>
          <path d="M8 2.2l6 10.6H2z" />
          <path d="M8 6.6v3" />
          <path d="M8 11.4v.1" />
        </svg>
      );
    case "critical":
      return (
        <svg {...common}>
          <path d="M8 1.8l5.6 2v4.1c0 3-2.3 5.2-5.6 6.3C4.7 13.1 2.4 10.9 2.4 7.9V3.8z" />
          <path d="M6 6l4 4M10 6l-4 4" />
        </svg>
      );
    default:
      return (
        <svg {...common}>
          <circle cx="8" cy="8" r="2.4" />
        </svg>
      );
  }
}

export function StatusLabel({ tone, children }: { tone: Tone; children: ReactNode }) {
  return (
    <span className="inline-flex items-center gap-1" style={{ color: "var(--viz-text)" }}>
      <StatusIcon tone={tone} />
      {children}
    </span>
  );
}

/** A ratio against a limit: a thin same-ramp track with a fill. */
export function Meter({ value, max, label }: { value: number; max: number; label: string }) {
  const frac = max > 0 ? Math.min(1, value / max) : 0;
  const high = frac >= 0.9;
  return (
    <div
      role="meter"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={max}
      aria-valuenow={value}
      className="h-1.5 w-full overflow-hidden rounded-full"
      style={{ background: "var(--seq-track)" }}
    >
      <div className="h-full rounded-full" style={{ width: `${(frac * 100).toFixed(1)}%`, background: high ? "var(--status-critical)" : "var(--seq-fill)" }} />
    </div>
  );
}
