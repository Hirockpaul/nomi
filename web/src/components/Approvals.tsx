import { useState } from "react";
import { api, type Pending } from "../api";
import { until } from "../format";
import { Button } from "./ui";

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
        <div key={p.id} className="pop-in overflow-hidden rounded-2xl border-2 border-ink bg-cream text-ink shadow-pop-lg">
          <div className="flex items-center gap-2 border-b-2 border-ink bg-sun px-3 py-1.5 font-sans text-xs font-bold">
            <span aria-hidden>?</span>
            <span>{p.agent} is asking · waiting for you</span>
            <span className="ml-auto tabular-nums">denied automatically in {until(p.expires_at, now)}</span>
          </div>
          <div className="p-4">
            <p className="text-sm">
              Agent <strong className="font-bold">{p.agent}</strong> wants to run{" "}
              <span className="rounded-md border-2 border-ink bg-white px-1.5 py-0.5 font-sans text-xs font-bold">{p.action}</span>
            </p>
            <pre className="mt-3 max-h-40 overflow-auto whitespace-pre-wrap break-all rounded-lg border-2 border-ink bg-ink p-3 font-mono text-sm text-cream">
              {p.summary || "(no details)"}
            </pre>
            <p className="mt-2 text-xs text-ink/70">{p.reason}</p>
            <div className="mt-3 flex gap-2">
              <Button tone="primary" disabled={busy === p.id} onClick={() => decide(p.id, true)}>
                ✓ Approve
              </Button>
              <Button tone="danger" disabled={busy === p.id} onClick={() => decide(p.id, false)}>
                ✕ Deny
              </Button>
            </div>
          </div>
        </div>
      ))}
      {err && <p role="alert" className="rounded-lg border-2 border-ink bg-blush px-3 py-1.5 text-sm font-bold text-ink">{err}</p>}
    </section>
  );
}
