import { useState } from "react";
import { api, type Pending } from "../api";
import { until } from "../format";
import { Badge, Button } from "./ui";

export function Approvals({ pending, now, onChanged }: { pending: Pending[]; now: number; onChanged: () => void }) {
  const [busy, setBusy] = useState<string | null>(null);
  const [err, setErr] = useState<string | null>(null);

  if (pending.length === 0) return null;

  const decide = async (id: string, approve: boolean) => {
    setBusy(id);
    setErr(null);
    try {
      await api.decide(id, approve);
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(null);
      onChanged();
    }
  };

  return (
    <section aria-label="Pending approvals" className="space-y-3">
      {pending.map((p) => (
        <div key={p.id} className="rounded-xl border border-amber-700/70 bg-amber-950/40 p-4 shadow-lg shadow-amber-950/30">
          <div className="flex flex-wrap items-center gap-2">
            <Badge tone="warn">Waiting for you</Badge>
            <span className="text-sm text-slate-200">
              Agent <strong className="font-semibold">{p.agent}</strong> wants to run <Badge tone="info">{p.action}</Badge>
            </span>
            <span className="ml-auto text-xs text-amber-300 tabular-nums">denied automatically in {until(p.expires_at, now)}</span>
          </div>
          <pre className="mt-3 max-h-40 overflow-auto whitespace-pre-wrap break-all rounded-lg bg-slate-950 p-3 font-mono text-sm text-slate-100">
            {p.summary || "(no details)"}
          </pre>
          <p className="mt-2 text-xs text-slate-400">{p.reason}</p>
          <div className="mt-3 flex gap-2">
            <Button tone="primary" disabled={busy === p.id} onClick={() => decide(p.id, true)}>
              Approve
            </Button>
            <Button tone="danger" disabled={busy === p.id} onClick={() => decide(p.id, false)}>
              Deny
            </Button>
          </div>
        </div>
      ))}
      {err && <p role="alert" className="text-sm text-red-400">{err}</p>}
    </section>
  );
}
