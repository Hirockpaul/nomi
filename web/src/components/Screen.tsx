import { useEffect, useRef, useState } from "react";
import { api, type Agent } from "../api";
import { ago } from "../format";
import { Button, Panel } from "./ui";

const REFRESH_MS = 2000;

export function Screen({ agent, now, onStart }: { agent: Agent; now: number; onStart: () => void }) {
  const [live, setLive] = useState(true);
  const [url, setUrl] = useState<string | null>(null);
  const [at, setAt] = useState<string | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const urlRef = useRef<string | null>(null);

  const running = agent.state === "running";

  useEffect(() => {
    setUrl(null);
    setAt(null);
    setErr(null);
  }, [agent.name]);

  useEffect(() => {
    if (!running || !live) return;
    let stop = false;
    let timer: ReturnType<typeof setTimeout>;
    const tick = async () => {
      if (stop) return;
      if (document.visibilityState === "visible") {
        try {
          const next = await api.screenshot(agent.name);
          if (stop) {
            URL.revokeObjectURL(next);
            return;
          }
          if (urlRef.current) URL.revokeObjectURL(urlRef.current);
          urlRef.current = next;
          setUrl(next);
          setAt(new Date().toISOString());
          setErr(null);
        } catch (e) {
          if (!stop) setErr((e as Error).message);
        }
      }
      if (!stop) timer = setTimeout(tick, REFRESH_MS);
    };
    void tick();
    return () => {
      stop = true;
      clearTimeout(timer);
    };
  }, [agent.name, running, live]);

  useEffect(
    () => () => {
      if (urlRef.current) URL.revokeObjectURL(urlRef.current);
    },
    [],
  );

  return (
    <Panel
      title="Live computer"
      right={
        <div className="flex items-center gap-3 text-xs text-slate-400">
          {running && at && <span className="tabular-nums">updated {ago(at, now)}</span>}
          <label className="flex items-center gap-1.5">
            <input type="checkbox" checked={live} onChange={(e) => setLive(e.target.checked)} className="accent-emerald-500" />
            Live
          </label>
        </div>
      }
    >
      <div className="p-3">
        <div className="relative aspect-[16/10] w-full overflow-hidden rounded-lg border border-slate-800 bg-black">
          {running && url ? (
            <img src={url} alt={`Screen of ${agent.name}`} className="size-full object-contain" />
          ) : (
            <div className="grid size-full place-items-center p-6 text-center">
              {running ? (
                <p className="text-sm text-slate-500">{err ? err : "Waiting for the first frame…"}</p>
              ) : (
                <div className="space-y-3">
                  <p className="text-sm text-slate-400">
                    {agent.name} is <strong>{agent.state}</strong>.
                  </p>
                  <Button tone="primary" onClick={onStart}>
                    Start computer
                  </Button>
                </div>
              )}
            </div>
          )}
          {running && err && url && (
            <div role="status" className="absolute inset-x-0 bottom-0 bg-red-950/90 px-3 py-1.5 text-xs text-red-200">
              {err}
            </div>
          )}
        </div>
        {running && !live && <p className="mt-2 text-xs text-slate-500">Live view is paused.</p>}
      </div>
    </Panel>
  );
}
