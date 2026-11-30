import { useEffect, useRef, useState } from "react";
import { api, screenUrl, type Agent } from "../api";
import { ago } from "../format";
import { MascotShow } from "./Mascot";
import { Button, Panel } from "./ui";

const REFRESH_MS = 2000;

export function Screen({ agent, now, onStart }: { agent: Agent; now: number; onStart: () => void }) {
  const [live, setLive] = useState(true);
  const [url, setUrl] = useState<string | null>(null);
  const [at, setAt] = useState<string | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const urlRef = useRef<string | null>(null);
  // "stream": the daemon pushes pictures (about 5 per second); "poll": one
  // screenshot every 2 s. Streaming is tried first and polling is the fallback.
  const [mode, setMode] = useState<"stream" | "poll">("stream");
  const [streaming, setStreaming] = useState(false);
  const [visible, setVisible] = useState(document.visibilityState === "visible");

  const running = agent.state === "running";

  useEffect(() => {
    setUrl(null);
    setAt(null);
    setErr(null);
    setMode("stream");
    setStreaming(false);
  }, [agent.name]);

  useEffect(() => {
    const on = () => setVisible(document.visibilityState === "visible");
    document.addEventListener("visibilitychange", on);
    return () => document.removeEventListener("visibilitychange", on);
  }, []);

  useEffect(() => {
    if (!running || !live || mode !== "poll") return;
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
  }, [agent.name, running, live, mode]);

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
          {running && live && mode === "stream" && streaming && (
            <span className="flex items-center gap-1.5 text-emerald-400">
              <span className="size-2 rounded-full bg-emerald-400" aria-hidden="true" />
              Streaming
            </span>
          )}
          {running && live && mode === "poll" && at && <span className="tabular-nums">snapshot {ago(at, now)}</span>}
          <label className="flex items-center gap-1.5">
            <input type="checkbox" checked={live} onChange={(e) => setLive(e.target.checked)} className="accent-emerald-500" />
            Live
          </label>
        </div>
      }
    >
      <div className="p-3">
        <div className="relative aspect-[16/10] w-full overflow-hidden rounded-lg border border-slate-800 bg-black">
          {running && live && mode === "stream" && visible ? (
            <img
              key={agent.name}
              src={screenUrl(agent.name)}
              alt={`Live screen of ${agent.name}`}
              className="size-full object-contain"
              onLoad={() => {
                setStreaming(true);
                setErr(null);
              }}
              onError={() => {
                // the stream could not start (or dropped): fall back to snapshots
                setStreaming(false);
                setMode("poll");
              }}
            />
          ) : running && url && mode === "poll" ? (
            <img src={url} alt={`Screen of ${agent.name}`} className="size-full object-contain" />
          ) : (
            <div className="grid size-full place-items-center bg-cream p-6 text-center text-ink">
              {running ? (
                <div className="flex flex-col items-center gap-2">
                  <MascotShow size={96} />
                  <p className="text-sm font-semibold">{err ? err : "Waiting for the first frame…"}</p>
                </div>
              ) : (
                <div className="flex flex-col items-center gap-3">
                  <MascotShow size={120} />
                  <p className="text-sm">
                    {agent.name} is <strong className="font-extrabold">{agent.state}</strong>.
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
        {running && live && mode === "poll" && (
          <p className="mt-2 text-xs text-slate-500">
            Live streaming is not available here, showing a snapshot every {REFRESH_MS / 1000} s.{" "}
            <button type="button" className="underline" onClick={() => setMode("stream")}>
              Try streaming again
            </button>
          </p>
        )}
      </div>
    </Panel>
  );
}
