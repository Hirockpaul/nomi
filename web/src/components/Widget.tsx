import { monitorApi } from "../api";
import { usePoll } from "../hooks";
import { pct } from "../format";

function Bar({ label, value, color }: { label: string; value: number | null; color: string }) {
  const v = value === null ? 0 : Math.max(0, Math.min(100, value));
  return (
    <div className="flex items-center gap-2 font-sans text-[11px] font-bold">
      <span className="w-8">{label}</span>
      <div
        role="meter"
        aria-label={label}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={Math.round(v)}
        className="h-3 flex-1 overflow-hidden rounded-full border-2 border-ink bg-white"
      >
        <div className={`h-full ${color}`} style={{ width: `${v}%` }} />
      </div>
      <span className="w-10 text-right tabular-nums">{value === null ? "–" : pct(v)}</span>
    </div>
  );
}

/** Small "desktop widget": clock plus host CPU, memory and disk. Read-only. */
export function Widget({ now }: { now: number }) {
  const mon = usePoll(() => monitorApi.monitor(900), 5000, [], true, true);
  const h = mon.data?.host;
  const mem = h && h.mem_total ? (h.mem_used / h.mem_total) * 100 : null;
  const disk = h && h.disk_total ? ((h.disk_total - h.disk_free) / h.disk_total) * 100 : null;
  const time = new Date(now).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false });

  return (
    <aside aria-label="This machine" className="rounded-xl border-2 border-ink bg-cream p-3 text-ink shadow-pop-lg">
      <p className="text-center font-sans text-2xl font-bold tabular-nums">{time}</p>
      <div className="mt-2 space-y-1.5">
        <Bar label="cpu" value={h ? h.cpu : null} color="bg-sky" />
        <Bar label="ram" value={mem} color="bg-tangerine" />
        <Bar label="disk" value={disk} color="bg-mint" />
      </div>
      {mon.data && (
        <p className="mt-2 font-sans text-[11px] font-bold">
          audit {mon.data.audit.ok ? "✓ chain ok" : "✕ chain broken"}
        </p>
      )}
    </aside>
  );
}
