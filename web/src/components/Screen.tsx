import { useEffect, useRef, useState } from "react";
import { api, screenUrl, type Agent } from "../api";
import { keyToEvent, mapPoint, mouseButton, pasteEvents, wheelSteps } from "../control";
import { ago } from "../format";
import { useTakeover } from "../useTakeover";
import { MascotShow } from "./Mascot";
import { Button, Panel } from "./ui";

const REFRESH_MS = 2000;
const MOVE_MS = 80; // at most this often a pointer move is sent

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
  const ctl = useTakeover(agent.name, running);
  const boxRef = useRef<HTMLDivElement>(null);
  const lastPos = useRef<{ x: number; y: number } | null>(null);
  const lastMove = useRef(0);

  // Where on the computer's display is the pointer? (null: outside the picture)
  const point = (e: { clientX: number; clientY: number }) => {
    const img = boxRef.current?.querySelector("img");
    if (!img) return null;
    const r = img.getBoundingClientRect();
    return mapPoint(e.clientX, e.clientY, { left: r.left, top: r.top, width: r.width, height: r.height }, img.naturalWidth, img.naturalHeight);
  };

  useEffect(() => {
    if (ctl.on) boxRef.current?.focus();
  }, [ctl.on]);

  // The wheel needs a non-passive listener so the page does not scroll as well.
  useEffect(() => {
    const el = boxRef.current;
    if (!el || !ctl.on) return;
    const onWheel = (e: WheelEvent) => {
      const p = point(e);
      const steps = wheelSteps(e.deltaY, e.deltaMode);
      if (!p || steps === 0) return;
      e.preventDefault();
      ctl.push({ type: "scroll", x: p.x, y: p.y, steps });
    };
    el.addEventListener("wheel", onWheel, { passive: false });
    return () => el.removeEventListener("wheel", onWheel);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ctl.on, ctl.push]);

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
          {running && live && !ctl.on && (
            <Button tone="primary" disabled={ctl.busy} onClick={() => void ctl.begin()}>
              Take over
            </Button>
          )}
          <label className="flex items-center gap-1.5">
            <input type="checkbox" checked={live} onChange={(e) => setLive(e.target.checked)} className="accent-emerald-500" />
            Live
          </label>
        </div>
      }
    >
      <div className="p-3">
        {ctl.on && (
          <div role="status" className="mb-2 flex flex-wrap items-center justify-between gap-2 rounded-lg border-2 border-ink bg-sun px-3 py-2 text-ink">
            <p className="text-sm">
              <strong className="font-extrabold">You are in control. The agent is paused.</strong> Click the screen, then type. What you type goes straight to the
              computer: Nomi records that you took control and for how long, never your keystrokes. Control ends after 5 minutes without input.
            </p>
            <Button tone="danger" disabled={ctl.busy} onClick={() => void ctl.release()}>
              Give back control
            </Button>
          </div>
        )}
        {(ctl.error || ctl.note) && (
          <p role="status" className={`mb-2 text-xs ${ctl.error ? "text-red-300" : "text-slate-400"}`}>
            {ctl.error ?? ctl.note}
          </p>
        )}
        <div
          ref={boxRef}
          tabIndex={ctl.on ? 0 : -1}
          aria-label={ctl.on ? `Controlling ${agent.name}: keyboard and mouse go to the computer` : undefined}
          className={`relative aspect-[16/10] w-full overflow-hidden rounded-lg border bg-black outline-none ${
            ctl.on ? "touch-none cursor-crosshair border-2 border-amber-400" : "border-slate-800"
          }`}
          onContextMenu={(e) => ctl.on && e.preventDefault()}
          onPointerDown={(e) => {
            if (!ctl.on) return;
            const p = point(e);
            if (!p) return;
            e.preventDefault();
            boxRef.current?.focus();
            boxRef.current?.setPointerCapture(e.pointerId);
            lastPos.current = p;
            ctl.push({ type: "down", x: p.x, y: p.y, button: mouseButton(e.button) });
          }}
          onPointerUp={(e) => {
            if (!ctl.on) return;
            const p = point(e) ?? lastPos.current; // released outside the picture: use the last place seen
            if (!p) return;
            e.preventDefault();
            ctl.push({ type: "up", x: p.x, y: p.y, button: mouseButton(e.button) });
          }}
          onPointerMove={(e) => {
            if (!ctl.on || e.timeStamp - lastMove.current < MOVE_MS) return;
            const p = point(e);
            if (!p) return;
            lastMove.current = e.timeStamp;
            // The browser also fires pointer moves when only the picture under a resting pointer
            // changed. Those are not the person doing anything: they must not count as activity.
            if (lastPos.current && lastPos.current.x === p.x && lastPos.current.y === p.y) return;
            lastPos.current = p;
            ctl.push({ type: "move", x: p.x, y: p.y });
          }}
          onKeyDown={(e) => {
            if (!ctl.on || e.nativeEvent.isComposing) return;
            const ev = keyToEvent(e);
            if (!ev) return; // includes Ctrl+V: the paste event below carries the text
            e.preventDefault();
            ctl.push(ev);
          }}
          onPaste={(e) => {
            if (!ctl.on) return;
            e.preventDefault();
            ctl.push(...pasteEvents(e.clipboardData.getData("text")));
          }}
        >
          {running && live && mode === "stream" && visible ? (
            <img
              key={agent.name}
              src={screenUrl(agent.name, ctl.on ? 8 : 5)}
              alt={`Live screen of ${agent.name}`}
              draggable={false}
              className="size-full select-none object-contain"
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
