import { useMemo, useState } from "react";
import { api, type AuditEvent } from "../api";
import { usePoll } from "../hooks";
import { clock } from "../format";
import { Badge, Empty, Panel, resultTone } from "./ui";

type Filter = "all" | "agent" | "decisions" | "network" | "admin";

// Avatar fill per actor; white initial on the darker fills, always with the actor name in the subtitle.
const avatar: Record<string, string> = {
  agent: "bg-[#c2410c]",
  admin: "bg-[#1d5fd1]",
  egress: "bg-[#0f7a55]",
  system: "bg-[#7c3aed]",
};

const filters: { id: Filter; label: string; test: (e: AuditEvent) => boolean }[] = [
  { id: "all", label: "All", test: () => true },
  { id: "agent", label: "Agent actions", test: (e) => e.actor === "agent" && e.action !== "network" },
  {
    id: "decisions",
    label: "Blocked & approvals",
    test: (e) => ["denied", "rejected", "timeout", "approval_requested", "approved"].includes(e.result) && e.actor !== "egress",
  },
  { id: "network", label: "Network", test: (e) => e.actor === "egress" },
  { id: "admin", label: "Admin", test: (e) => e.actor === "admin" || e.actor === "system" },
];

export function Activity({ agent }: { agent: string }) {
  const [filter, setFilter] = useState<Filter>("agent");
  const { data, error } = usePoll(() => api.audit(agent, 300), 2000, [agent]);

  const rows = useMemo(() => {
    const test = filters.find((f) => f.id === filter)!.test;
    return (data ?? []).filter(test).reverse().slice(0, 150);
  }, [data, filter]);

  return (
    <Panel
      title="Activity"
      right={
        <div className="flex flex-wrap gap-1" role="tablist" aria-label="Activity filter">
          {filters.map((f) => (
            <button
              key={f.id}
              role="tab"
              aria-selected={filter === f.id}
              onClick={() => setFilter(f.id)}
              className={`pop rounded-full border-2 border-ink px-2.5 py-0.5 text-xs font-extrabold ${filter === f.id ? "bg-ink text-white" : "bg-sun text-ink"}`}
            >
              {f.label}
            </button>
          ))}
        </div>
      }
    >
      {error ? (
        <Empty>{error.message}</Empty>
      ) : data === null ? (
        <Empty>Loading…</Empty>
      ) : rows.length === 0 ? (
        <Empty>Nothing here yet for this filter.</Empty>
      ) : (
        <div className="max-h-[28rem] overflow-auto">
          <p className="px-4 pb-1 pt-3 text-xs font-bold text-slate-500">Recent events</p>
          <ul>
            {rows.map((e) => (
              <li key={e.seq} className={`flex items-center gap-3 px-4 py-2.5 ${e.actor === "egress" && e.result === "allowed" ? "opacity-70" : ""}`}>
                <span
                  aria-hidden
                  title={e.actor}
                  className={`grid size-9 shrink-0 place-items-center rounded-full border-2 border-ink text-sm font-extrabold text-white ${avatar[e.actor] ?? "bg-slate-600"}`}
                >
                  {(e.actor[0] ?? "?").toUpperCase()}
                </span>
                <div className="min-w-0 flex-1">
                  <p className="truncate text-sm font-extrabold">{e.action}</p>
                  <p className="truncate font-mono text-xs text-slate-400" title={e.detail}>
                    {e.actor}
                    {e.detail ? ` · ${e.detail}` : ""}
                  </p>
                </div>
                <div className="flex shrink-0 flex-col items-end gap-1">
                  <span className="font-mono text-[10px] font-bold tabular-nums text-slate-500">{clock(e.time)}</span>
                  <Badge tone={resultTone(e.result)}>{e.result.replace("_", " ")}</Badge>
                </div>
              </li>
            ))}
          </ul>
        </div>
      )}
    </Panel>
  );
}
