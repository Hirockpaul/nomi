import type { ReactNode } from "react";

export function Panel({ title, right, children, className = "" }: { title: string; right?: ReactNode; children: ReactNode; className?: string }) {
  return (
    <section className={`light-surface overflow-hidden rounded-2xl border-2 border-ink bg-white shadow-pop-lg ${className}`}>
      <header className="flex items-center gap-3 border-b-2 border-ink bg-cream px-3 py-1.5 text-ink">
        <span aria-hidden className="flex gap-1.5">
          <span className="size-3 rounded-full border-2 border-ink bg-blush" />
          <span className="size-3 rounded-full border-2 border-ink bg-sun" />
        </span>
        <h2 className="flex-1 truncate text-center font-sans text-xs font-bold tracking-wide">{title}</h2>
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
  neutral: "bg-cream text-ink",
  good: "bg-mint text-ink",
  bad: "bg-blush text-ink",
  warn: "bg-sun text-ink",
  info: "bg-[#e4e2fb] text-ink",
};

export function Badge({ tone = "neutral", children }: { tone?: Tone; children: ReactNode }) {
  return <span className={`inline-block rounded-full border-[1.5px] border-ink px-2 py-0.5 text-xs font-bold ${tones[tone]}`}>{children}</span>;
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
  // Fill color = meaning; the label always says it too, so color is never alone.
  const t = {
    neutral: "bg-white text-ink",
    primary: "bg-sun text-ink",
    danger: "bg-ink text-white",
  }[tone];
  return (
    <button
      {...props}
      className={`pop rounded-full border-2 border-ink px-4 py-1 font-sans text-sm font-extrabold disabled:opacity-40 ${t} ${className}`}
    />
  );
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="px-4 py-8 text-center text-sm text-slate-500">{children}</div>;
}
