import { useMemo, useState } from "react";
import { api, type AuditEvent } from "../api";
import { usePoll } from "../hooks";
import { clock } from "../format";
import { Badge, Empty, Panel, resultTone } from "./ui";

type Filter = "all" | "agent" | "decisions" | "network" | "admin";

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
              className={`rounded-md px-2 py-1 text-xs ${filter === f.id ? "bg-slate-700 text-white" : "text-slate-400 hover:bg-slate-800"}`}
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
          <table className="w-full text-left text-sm">
            <thead className="sticky top-0 bg-slate-900 text-xs text-slate-500">
              <tr>
                <th className="px-4 py-2 font-medium">Time</th>
                <th className="px-2 py-2 font-medium">Who</th>
                <th className="px-2 py-2 font-medium">Action</th>
                <th className="px-2 py-2 font-medium">Result</th>
                <th className="px-4 py-2 font-medium">Detail</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-slate-800/70">
              {rows.map((e) => (
                <tr key={e.seq} className={e.actor === "egress" && e.result === "allowed" ? "text-slate-500" : ""}>
                  <td className="whitespace-nowrap px-4 py-1.5 font-mono text-xs tabular-nums text-slate-400">{clock(e.time)}</td>
                  <td className="px-2 py-1.5 text-slate-400">{e.actor}</td>
                  <td className="whitespace-nowrap px-2 py-1.5 font-medium">{e.action}</td>
                  <td className="px-2 py-1.5">
                    <Badge tone={resultTone(e.result)}>{e.result.replace("_", " ")}</Badge>
                  </td>
                  <td className="max-w-0 truncate px-4 py-1.5 font-mono text-xs text-slate-400" title={e.detail}>
                    {e.detail}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Panel>
  );
}
