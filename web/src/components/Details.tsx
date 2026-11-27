import { useState } from "react";
import { api, type Agent } from "../api";
import { usePoll } from "../hooks";
import { bytes, dateTime } from "../format";
import { Button, Empty, Panel, StateDot } from "./ui";

export function Details({ agent, onChanged }: { agent: Agent; onChanged: () => void }) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const { data: full } = usePoll(() => api.agent(agent.name), 5000, [agent.name]);
  const { data: cps } = usePoll(() => api.checkpoints(agent.name), 8000, [agent.name]);

  const act = async (a: "start" | "stop" | "restart") => {
    setBusy(true);
    setErr(null);
    try {
      await api.lifecycle(agent.name, a);
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
      onChanged();
    }
  };
  const running = agent.state === "running";
  const rows: [string, string][] = [
    ["Runtime", agent.runtime],
    ["Image", agent.image],
    ["Created", dateTime(agent.created_at)],
    ["Disk", full?.disk_bytes != null ? `${bytes(full.disk_bytes)} (workspace + browser)` : "…"],
  ];

  return (
    <div className="space-y-4">
      <Panel title="Computer">
        <div className="space-y-3 p-4">
          <div className="flex items-center gap-2 text-sm">
            <StateDot state={agent.state} />
            <span className="font-medium capitalize">{agent.state}</span>
          </div>
          <div className="flex flex-wrap gap-2">
            <Button tone="primary" disabled={busy || running} onClick={() => act("start")}>
              Start
            </Button>
            <Button disabled={busy || !running} onClick={() => act("restart")}>
              Restart
            </Button>
            <Button tone="danger" disabled={busy || !running} onClick={() => act("stop")}>
              Stop
            </Button>
          </div>
          {err && <p role="alert" className="text-sm text-red-400">{err}</p>}
          <dl className="grid grid-cols-[5.5rem_1fr] gap-x-3 gap-y-1.5 text-sm">
            {rows.map(([k, v]) => (
              <div key={k} className="contents">
                <dt className="text-slate-500">{k}</dt>
                <dd className="break-all text-slate-300">{v}</dd>
              </div>
            ))}
          </dl>
        </div>
      </Panel>
      <Panel title="Checkpoints">
        {cps === null ? (
          <Empty>Loading…</Empty>
        ) : cps.length === 0 ? (
          <Empty>
            None yet. Create one with <code className="text-slate-300">nomi checkpoint {agent.name}</code>.
          </Empty>
        ) : (
          <ul className="divide-y divide-slate-800/70">
            {[...cps].reverse().map((c) => (
              <li key={c.id} className="px-4 py-2 text-sm">
                <div className="flex items-baseline justify-between gap-2">
                  <span className="font-mono text-slate-200">{c.id}</span>
                  <span className="text-xs text-slate-500">{bytes(c.archive_bytes)}</span>
                </div>
                <div className="text-xs text-slate-500">
                  {dateTime(c.created_at)}
                  {c.note ? ` · ${c.note}` : ""}
                </div>
              </li>
            ))}
          </ul>
        )}
      </Panel>
    </div>
  );
}
