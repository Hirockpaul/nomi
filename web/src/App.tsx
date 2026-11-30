import { useEffect, useState } from "react";
import { api, ApiError, describeAuthError, signOut } from "./api";
import { usePoll, useNow } from "./hooks";
import { Approvals } from "./components/Approvals";
import { Activity } from "./components/Activity";
import { Details } from "./components/Details";
import { Screen } from "./components/Screen";
import MonitorPage from "./pages/Monitor";
import { Widget } from "./components/Widget";
import { Blob, type BlobMood } from "./components/Blob";
import { Logo } from "./components/Logo";
import { Empty, Panel, StateDot } from "./components/ui";

const KEY = "nomi.agent";

export default function App() {
  const now = useNow();
  const agents = usePoll(api.agents, 3000, []);
  const pending = usePoll(api.approvals, 1500, []);
  const status = usePoll(api.status, 10000, []);
  const [selected, setSelected] = useState<string | null>(() => localStorage.getItem(KEY));
  const [view, setView] = useState<"computers" | "monitor">(() => (location.hash === "#monitor" ? "monitor" : "computers"));
  const go = (v: "computers" | "monitor") => {
    setView(v);
    history.replaceState(null, "", v === "monitor" ? "#monitor" : "#");
  };

  const list = agents.data ?? [];
  const agent = list.find((a) => a.name === selected) ?? list[0] ?? null;
  const waiting = pending.data ?? [];

  useEffect(() => {
    if (agent) localStorage.setItem(KEY, agent.name);
  }, [agent?.name]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    document.title = waiting.length ? `(${waiting.length}) Approval needed · Nomi` : "Nomi";
  }, [waiting.length]);

  const fatal = [agents.error, pending.error].find((e) => e instanceof ApiError && (e.status === 401 || e.status === 0)) as ApiError | undefined;

  return (
    <div className="min-h-full">
      <header className="sticky top-0 z-10 border-b-2 border-ink bg-cream text-ink shadow-pop">
        <div className="mx-auto flex max-w-7xl flex-wrap items-center gap-x-4 gap-y-1 px-4 py-1.5 font-sans text-xs font-bold sm:px-6">
          <h1 className="flex items-center gap-1 text-base font-extrabold">
            <Logo size={42} className="-my-2.5" />
            Nomi
          </h1>
          <nav aria-label="Pages" className="flex gap-1">
            {(["computers", "monitor"] as const).map((v) => (
              <button
                key={v}
                aria-current={view === v ? "page" : undefined}
                onClick={() => go(v)}
                className={`rounded-md border-2 px-2 py-0.5 capitalize ${view === v ? "border-ink bg-sun" : "border-transparent hover:border-ink"}`}
              >
                {v}
              </button>
            ))}
          </nav>
          <span className="hidden font-normal sm:inline">{list.length ? `${list.filter((a) => a.state === "running").length} of ${list.length} awake` : ""}</span>
          <div className="ml-auto flex items-center gap-3">
            {waiting.length > 0 && (
              <span className="-rotate-3 rounded-full border-2 border-ink bg-tangerine px-2.5 py-0.5 shadow-pop">✦ {waiting.length} waiting</span>
            )}
            <span className="font-normal">{fatal ? (fatal.status === 401 ? "signed out" : "daemon unreachable") : status.data ? `nomid ${status.data.version}` : "connecting…"}</span>
            {status.data?.auth === "required" && !fatal && (
              <button onClick={() => void signOut()} className="pop rounded-full border-2 border-ink bg-white px-2 py-0.5">
                Sign out
              </button>
            )}
          </div>
        </div>
      </header>

      <div className="mx-auto max-w-7xl space-y-5 px-4 py-5 sm:px-6">
        {fatal && (
          <div role="alert" className="rounded-xl border-2 border-ink bg-blush p-4 text-sm font-bold text-ink shadow-pop-lg">
            {describeAuthError(fatal).text}
            {describeAuthError(fatal).signIn && (
              <>
                {" "}
                <a href="/login" className="underline">
                  Sign in
                </a>
              </>
            )}
          </div>
        )}

        <Approvals pending={waiting} now={now} onChanged={() => { void pending.reload(); void agents.reload(); }} />

        {view === "monitor" ? (
          <div className="rounded-3xl border-2 border-ink bg-sun p-4 shadow-pop-lg">
            <MonitorPage />
          </div>
        ) : list.length === 0 && !fatal ? (
          <Panel title="Welcome">
            {agents.data === null ? (
              <Empty>Loading…</Empty>
            ) : (
              <div className="flex flex-col items-center p-10 text-center">
                <Blob name="demo" mood="stopped" size={72} />
                <p className="mt-2 font-extrabold">Nothing awake here yet.</p>
                <p className="mt-1 text-sm text-slate-400">
                  Create one with <code className="text-slate-200">nomi agent create demo</code> and start it with{" "}
                  <code className="text-slate-200">nomi agent start demo</code>.
                </p>
              </div>
            )}
          </Panel>
        ) : (
          agent && (
            <div className="grid gap-5 lg:grid-cols-[minmax(0,1fr)_minmax(0,18rem)]">
              <div className="order-2 space-y-5 lg:order-1">
                <div className="grid gap-5 xl:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]">
                  <Screen
                    agent={agent}
                    now={now}
                    onStart={() => void api.lifecycle(agent.name, "start").finally(() => void agents.reload())}
                  />
                  <Details agent={agent} onChanged={() => void agents.reload()} />
                </div>
                <Activity agent={agent.name} />
              </div>

              <div className="order-1 space-y-4 lg:order-2">
                <Widget now={now} />
                <nav aria-label="Computers" className="flex flex-wrap gap-3 lg:grid lg:grid-cols-2">
                  {list.map((a) => (
                    <button
                      key={a.name}
                      onClick={() => setSelected(a.name)}
                      aria-current={a.name === agent.name}
                      className={`lift relative flex flex-col items-center gap-1 rounded-2xl border-2 p-2 font-sans text-xs font-bold text-ink ${
                        a.name === agent.name ? "border-ink bg-sun shadow-pop" : "border-transparent hover:border-ink hover:bg-cream"
                      }`}
                    >
                      <Blob name={a.name} size={48} mood={moodOf(a.state, waiting.some((p) => p.agent === a.name))} />
                      <span className="flex max-w-full items-center gap-1.5">
                        <StateDot state={a.state} />
                        <span className="truncate">{a.name}</span>
                      </span>
                      <span className="text-[10px] font-normal">{a.state}</span>
                      {waiting.some((p) => p.agent === a.name) && (
                        <span className="absolute -right-1 -top-1 grid size-5 place-items-center rounded-full border-2 border-ink bg-tangerine text-[10px]" title="Waiting for approval">
                          ?
                        </span>
                      )}
                    </button>
                  ))}
                </nav>
              </div>
            </div>
          )
        )}
      </div>
    </div>
  );
}

function moodOf(state: string, waiting: boolean): BlobMood {
  if (waiting) return "waiting";
  return state === "running" ? "running" : state === "created" ? "created" : "stopped";
}
