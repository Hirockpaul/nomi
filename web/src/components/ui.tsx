import type { ReactNode } from "react";

export function Panel({ title, right, children, className = "" }: { title: string; right?: ReactNode; children: ReactNode; className?: string }) {
  return (
    <section className={`rounded-xl border border-slate-800 bg-slate-900/60 ${className}`}>
      <header className="flex items-center justify-between gap-3 border-b border-slate-800 px-4 py-2.5">
        <h2 className="text-sm font-semibold tracking-wide text-slate-300">{title}</h2>
        {right}
      </header>
      {children}
    </section>
  );
}

const dot: Record<string, string> = {
  running: "bg-emerald-400",
  stopped: "bg-slate-500",
  created: "bg-sky-400",
};

export function StateDot({ state }: { state: string }) {
  return <span className={`inline-block size-2 rounded-full ${dot[state] ?? "bg-slate-500"}`} aria-hidden />;
}

type Tone = "neutral" | "good" | "bad" | "warn" | "info";
const tones: Record<Tone, string> = {
  neutral: "bg-slate-800 text-slate-300",
  good: "bg-emerald-950 text-emerald-300 ring-1 ring-emerald-900",
  bad: "bg-red-950 text-red-300 ring-1 ring-red-900",
  warn: "bg-amber-950 text-amber-300 ring-1 ring-amber-800",
  info: "bg-sky-950 text-sky-300 ring-1 ring-sky-900",
};

export function Badge({ tone = "neutral", children }: { tone?: Tone; children: ReactNode }) {
  return <span className={`inline-block rounded-md px-1.5 py-0.5 text-xs font-medium ${tones[tone]}`}>{children}</span>;
}

export function resultTone(result: string): Tone {
  switch (result) {
    case "denied":
    case "rejected":
    case "timeout":
    case "error":
      return "bad";
    case "approval_requested":
      return "warn";
    case "approved":
      return "good";
    default:
      return "neutral";
  }
}

export function Button({
  tone = "neutral",
  className = "",
  ...props
}: { tone?: "neutral" | "primary" | "danger" } & React.ButtonHTMLAttributes<HTMLButtonElement>) {
  const t = {
    neutral: "border-slate-700 bg-slate-800 text-slate-200 hover:bg-slate-700",
    primary: "border-emerald-600 bg-emerald-600 text-white hover:bg-emerald-500",
    danger: "border-red-700 bg-transparent text-red-300 hover:bg-red-950",
  }[tone];
  return (
    <button
      {...props}
      className={`rounded-lg border px-3 py-1.5 text-sm font-medium transition-colors disabled:opacity-40 ${t} ${className}`}
    />
  );
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="px-4 py-8 text-center text-sm text-slate-500">{children}</div>;
}
