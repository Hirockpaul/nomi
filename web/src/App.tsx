import { useEffect, useState } from "react";
import { api, ApiError, describeAuthError, signOut } from "./api";
import { usePoll, useNow } from "./hooks";
import { Approvals } from "./components/Approvals";
import { Activity } from "./components/Activity";
import { Details } from "./components/Details";
import { Screen } from "./components/Screen";
import MonitorPage from "./pages/Monitor";
import { Empty, StateDot } from "./components/ui";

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
    <div className="mx-auto max-w-7xl space-y-5 px-4 py-5 sm:px-6">
      <header className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <h1 className="text-xl font-semibold tracking-tight text-white">Nomi</h1>
        <nav aria-label="Pages" className="ml-2 flex rounded-lg border border-slate-800 text-sm">
          {(["computers", "monitor"] as const).map((v) => (
            <button
              key={v}
              aria-current={view === v ? "page" : undefined}
              onClick={() => go(v)}
              className={`px-3 py-1 capitalize first:rounded-l-lg last:rounded-r-lg ${view === v ? "bg-slate-700 text-white" : "text-slate-400 hover:bg-slate-800"}`}
            >
              {v}
            </button>
          ))}
        </nav>
        <div className="ml-auto flex items-center gap-3 text-xs text-slate-500">
          {waiting.length > 0 && (
            <span className="rounded-full bg-amber-500 px-2 py-0.5 font-semibold text-slate-950">{waiting.length} waiting</span>
          )}
          <span>{fatal ? (fatal.status === 401 ? "signed out" : "daemon unreachable") : status.data ? `nomid ${status.data.version}` : "connecting…"}</span>
          {status.data?.auth === "required" && !fatal && (
            <button onClick={() => void signOut()} className="rounded border border-slate-700 px-2 py-0.5 text-slate-300 hover:bg-slate-800">
              Sign out
            </button>
          )}
        </div>
      </header>

      {fatal && (
        <div role="alert" className="rounded-xl border border-red-800 bg-red-950/50 p-4 text-sm text-red-200">
          {describeAuthError(fatal).text}
          {describeAuthError(fatal).signIn && (
            <>
              {" "}
              <a href="/login" className="font-semibold underline">
                Sign in
              </a>
            </>
          )}
        </div>
      )}

      <Approvals pending={waiting} now={now} onChanged={() => { void pending.reload(); void agents.reload(); }} />

      {view === "monitor" ? (
        <MonitorPage />
      ) : list.length === 0 && !fatal ? (
        agents.data === null ? (
          <Empty>Loading…</Empty>
        ) : (
          <div className="rounded-xl border border-dashed border-slate-700 p-10 text-center">
            <p className="text-slate-300">No agent computers yet.</p>
            <p className="mt-1 text-sm text-slate-500">
              Create one with <code className="text-slate-300">nomi agent create demo</code> and start it with{" "}
              <code className="text-slate-300">nomi agent start demo</code>.
            </p>
          </div>
        )
      ) : (
        agent && (
          <>
            <nav aria-label="Agents" className="flex flex-wrap gap-2">
              {list.map((a) => (
                <button
                  key={a.name}
                  onClick={() => setSelected(a.name)}
                  aria-current={a.name === agent.name}
                  className={`flex items-center gap-2 rounded-lg border px-3 py-1.5 text-sm transition-colors ${
                    a.name === agent.name
                      ? "border-sky-600 bg-sky-950/50 text-white"
                      : "border-slate-800 bg-slate-900 text-slate-300 hover:border-slate-600"
                  }`}
                >
                  <StateDot state={a.state} />
                  {a.name}
                  {waiting.some((p) => p.agent === a.name) && <span className="size-2 rounded-full bg-amber-400" title="Waiting for approval" />}
                </button>
              ))}
            </nav>

            <div className="grid gap-5 lg:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]">
              <div className="space-y-5">
                <Screen
                  agent={agent}
                  now={now}
                  onStart={() => void api.lifecycle(agent.name, "start").finally(() => void agents.reload())}
                />
                <Activity agent={agent.name} />
              </div>
              <Details agent={agent} onChanged={() => void agents.reload()} />
            </div>
          </>
        )
      )}
    </div>
  );
}
