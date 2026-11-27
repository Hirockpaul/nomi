import { useEffect, useMemo, useState, type ReactNode } from "react";
import { monitorApi, type Monitor, type MonitorComputer } from "../api";
import { usePoll } from "../hooks";
import { bytes, clock, duration, hhmmss, pct } from "../format";
import { ChartCard, DataTable, EmptyChart } from "../components/viz/ChartCard";
import { LineChart, type LineSeries } from "../components/viz/LineChart";
import { ColumnChart } from "../components/viz/ColumnChart";
import { Meter, StatusIcon, StatusLabel, type Tone } from "../components/viz/status";
import { Panel } from "../components/ui";

const WINDOWS = [
  { sec: 900, label: "15 min" },
  { sec: 3600, label: "1 hour" },
  { sec: 21600, label: "6 hours" },
];

// ---- colors follow the entity: a computer keeps its series slot (1-4) for as long as it exists
const SLOT_KEY = "nomi.viz.slots";
function useSlots(names: string[]): Record<string, number> {
  const [slots, setSlots] = useState<Record<string, number>>(() => {
    try {
      return JSON.parse(localStorage.getItem(SLOT_KEY) ?? "{}") as Record<string, number>;
    } catch {
      return {};
    }
  });
  useEffect(() => {
    const next: Record<string, number> = {};
    for (const n of names) if (slots[n] !== undefined) next[n] = slots[n];
    const used = new Set(Object.values(next));
    for (const n of names) {
      if (next[n] !== undefined) continue;
      for (let i = 0; i < 4; i++) {
        if (!used.has(i)) {
          next[n] = i;
          used.add(i);
          break;
        }
      }
    }
    if (JSON.stringify(next) !== JSON.stringify(slots)) {
      setSlots(next);
      localStorage.setItem(SLOT_KEY, JSON.stringify(next));
    }
  }, [names.join("|")]); // eslint-disable-line react-hooks/exhaustive-deps
  return slots;
}

const seriesColor = (slot: number) => `var(--series-${slot + 1})`;
const pct0 = (v: number) => `${Math.round(v)}%`;

function Tile({ label, value, sub, tone, toneLabel, meter }: { label: string; value: ReactNode; sub?: ReactNode; tone?: Tone; toneLabel?: string; meter?: { value: number; max: number } }) {
  return (
    <div className="viz-root rounded-xl border border-slate-800 p-4" style={{ background: "var(--viz-surface)" }}>
      <div className="text-xs" style={{ color: "var(--viz-text-2)" }}>
        {label}
      </div>
      <div className="mt-1 text-3xl font-semibold tracking-tight" style={{ color: "var(--viz-text)" }}>
        {value}
      </div>
      {tone && toneLabel && (
        <div className="mt-1 inline-flex items-center gap-1.5 text-xs" style={{ color: "var(--viz-text)" }}>
          <StatusIcon tone={tone} size={13} />
          {toneLabel}
        </div>
      )}
      {meter && (
        <div className="mt-2">
          <Meter value={meter.value} max={meter.max} label={label} />
        </div>
      )}
      {sub && (
        <div className="mt-1.5 text-xs" style={{ color: "var(--viz-text-3)" }}>
          {sub}
        </div>
      )}
    </div>
  );
}

function ComputersPanel({ rows }: { rows: MonitorComputer[] }) {
  if (rows.length === 0) return <div className="px-4 py-8 text-center text-sm text-slate-500">No computers yet.</div>;
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-left text-sm">
        <thead className="text-xs text-slate-500">
          <tr>
            <th className="px-4 py-2 font-medium">Computer</th>
            <th className="px-2 py-2 font-medium">State</th>
            <th className="px-2 py-2 font-medium">CPU</th>
            <th className="w-44 px-2 py-2 font-medium">Memory</th>
            <th className="whitespace-nowrap px-4 py-2 text-right font-medium">Data disk</th>
          </tr>
        </thead>
        <tbody className="divide-y divide-slate-800/70">
          {rows.map((c) => (
            <tr key={c.name} className={c.running ? "" : "text-slate-500"}>
              <td className="px-4 py-2 font-medium">{c.name}</td>
              <td className="px-2 py-2">
                <StatusLabel tone={c.running ? "good" : "neutral"}>{c.state}</StatusLabel>
              </td>
              <td className="px-2 py-2 tabular-nums">{c.running ? pct(c.cpu) : "—"}</td>
              <td className="px-2 py-2">
                {c.running && c.mem_limit > 0 ? (
                  <div className="viz-root space-y-1">
                    <Meter value={c.mem_bytes} max={c.mem_limit} label={`${c.name} memory`} />
                    <div className="text-xs tabular-nums text-slate-400">
                      {bytes(c.mem_bytes)} of {bytes(c.mem_limit)}
                    </div>
                  </div>
                ) : (
                  "—"
                )}
              </td>
              <td className="whitespace-nowrap px-4 py-2 text-right tabular-nums">{bytes(c.disk_bytes)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

const resultTone = (r: string): Tone =>
  r === "denied" || r === "rejected" || r === "timeout" ? "critical" : r === "approval_requested" ? "warning" : r === "approved" ? "good" : "neutral";

function SecurityPanel({ events }: { events: Monitor["security"] }) {
  if (events.length === 0) return <div className="px-4 py-8 text-center text-sm text-slate-500">No blocked actions or decisions in this window.</div>;
  return (
    <div className="max-h-96 overflow-auto">
      <table className="w-full text-left text-sm">
        <thead className="sticky top-0 bg-slate-900 text-xs text-slate-500">
          <tr>
            <th className="px-4 py-2 font-medium">Time</th>
            <th className="px-2 py-2 font-medium">Result</th>
            <th className="px-2 py-2 font-medium">Computer</th>
            <th className="px-2 py-2 font-medium">Action</th>
            <th className="px-4 py-2 font-medium">Detail</th>
          </tr>
        </thead>
        <tbody className="divide-y divide-slate-800/70">
          {events.map((e, i) => (
            <tr key={i}>
              <td className="whitespace-nowrap px-4 py-1.5 font-mono text-xs tabular-nums text-slate-400">{clock(e.time)}</td>
              <td className="whitespace-nowrap px-2 py-1.5">
                <StatusLabel tone={resultTone(e.result)}>{e.result.replace("_", " ")}</StatusLabel>
              </td>
              <td className="px-2 py-1.5 text-slate-300">{e.agent ?? "—"}</td>
              <td className="whitespace-nowrap px-2 py-1.5">
                {e.action} <span className="text-xs text-slate-500">({e.actor})</span>
              </td>
              <td className="w-full max-w-0 truncate px-4 py-1.5 font-mono text-xs text-slate-400" title={e.detail}>
                {e.detail}
                {e.count > 1 && <span className="ml-2 rounded bg-slate-800 px-1.5 py-0.5 text-slate-300">×{e.count}</span>}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export default function MonitorPage() {
  const [win, setWin] = useState<number>(() => {
    const v = Number(localStorage.getItem("nomi.window"));
    return WINDOWS.some((w) => w.sec === v) ? v : 3600;
  });
  const mon = usePoll(() => monitorApi.monitor(win), 5000, [win], true, true);
  const d = mon.data;
  const names = useMemo(() => (d ? Object.keys(d.series.computers) : []), [d]);
  const slots = useSlots(names);
  const stale = mon.fetching && d !== null;

  const pick = (sec: number) => {
    setWin(sec);
    localStorage.setItem("nomi.window", String(sec));
  };

  if (mon.error && !d) return <div role="alert" className="rounded-xl border border-red-800 bg-red-950/50 p-4 text-sm text-red-200">{mon.error.message}</div>;
  if (!d) return <div className="px-4 py-10 text-center text-sm text-slate-500">Loading…</div>;

  const t = d.series.times;
  const charted = names.filter((n) => slots[n] !== undefined).sort((a, b) => slots[a] - slots[b]);
  const hidden = names.length - charted.length;
  const compSeries = (pick: "cpu" | "mem_bytes"): LineSeries[] =>
    charted.map((n) => ({ key: n, label: n, color: seriesColor(slots[n]), values: d.series.computers[n][pick] }));
  const compLegend = charted.map((n) => ({ label: n, color: seriesColor(slots[n]) }));

  const running = d.computers.filter((c) => c.running).length;
  const hostMemPct = d.host.mem_total ? (d.host.mem_used / d.host.mem_total) * 100 : 0;
  const diskUsed = d.host.disk_total - d.host.disk_free;
  const fmtCpu = (v: number) => (v < 10 ? `${v.toFixed(1)}%` : `${Math.round(v)}%`);

  const seriesTable = (label: string, vals: (number | null)[], f: (v: number) => string) => (
    <DataTable head={["Time", label]} rows={t.map((ms, i) => [hhmmss(ms), vals[i] === null ? "—" : f(vals[i] as number)])} />
  );
  const multiTable = (list: LineSeries[], f: (v: number) => string) => (
    <DataTable head={["Time", ...list.map((s) => s.label)]} rows={t.map((ms, i) => [hhmmss(ms), ...list.map((s) => (s.values[i] === null ? "—" : f(s.values[i] as number)))])} />
  );
  const a = d.activity;
  const actTable = (
    <DataTable
      head={["Time", "Agent actions", "Admin actions", "Network requests"]}
      rows={a.times.map((ms, i) => [hhmmss(ms), a.agent[i], a.admin[i], a.network[i]])}
    />
  );
  const blockedTable = <DataTable head={["Time", "Blocked"]} rows={a.times.map((ms, i) => [hhmmss(ms), a.blocked[i]])} />;

  return (
    <div className="space-y-5" aria-busy={stale}>
      {/* one filter row, above everything it scopes */}
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <div role="radiogroup" aria-label="Time window" className="flex rounded-lg border border-slate-800 text-sm">
          {WINDOWS.map((w) => (
            <button
              key={w.sec}
              role="radio"
              aria-checked={win === w.sec}
              onClick={() => pick(w.sec)}
              className={`px-3 py-1.5 first:rounded-l-lg last:rounded-r-lg ${win === w.sec ? "bg-slate-700 text-white" : "text-slate-400 hover:bg-slate-800"}`}
            >
              {w.label}
            </button>
          ))}
        </div>
        <p className="text-xs text-slate-500">
          nomid {d.daemon.version} · {d.daemon.runtime} runtime · up {duration(d.daemon.uptime_seconds)} · network {d.daemon.egress ? "through the egress proxy" : "disabled"} · updated {hhmmss(Date.parse(d.generated_at))}
        </p>
        {d.sampler_error && (
          <p role="status" className="inline-flex items-center gap-1.5 text-xs text-amber-300">
            <StatusIcon tone="warning" /> Some measurements are unavailable: {d.sampler_error}
          </p>
        )}
      </div>

      {/* headline numbers */}
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-6" style={{ opacity: stale ? 0.6 : 1 }}>
        <Tile label="Computers running" value={<>{running}<span className="text-lg font-normal text-slate-500"> of {d.computers.length}</span></>} sub={d.computers.length === 0 ? "none created yet" : `${d.computers.length - running} stopped`} />
        <Tile label="Waiting for you" value={d.totals.pending_approvals} tone={d.totals.pending_approvals > 0 ? "warning" : "good"} toneLabel={d.totals.pending_approvals > 0 ? "needs a decision" : "nothing waiting"} sub="approval requests" />
        <Tile label="Blocked" value={d.totals.blocked} tone={d.totals.blocked > 0 ? "critical" : "good"} toneLabel={d.totals.blocked > 0 ? "review below" : "nothing blocked"} sub={`in the last ${WINDOWS.find((w) => w.sec === win)?.label}`} />
        <Tile label="Host memory" value={pct(hostMemPct)} meter={{ value: d.host.mem_used, max: d.host.mem_total }} sub={`${bytes(d.host.mem_used)} of ${bytes(d.host.mem_total)}`} />
        <Tile label="Disk free" value={bytes(d.host.disk_free)} meter={{ value: diskUsed, max: d.host.disk_total }} sub={`of ${bytes(d.host.disk_total)} (data directory)`} />
        <Tile label="Audit log" value={d.audit.events.toLocaleString()} tone={d.audit.ok ? "good" : "critical"} toneLabel={d.audit.ok ? "chain intact" : "CHAIN BROKEN"} sub={d.audit.ok ? "events, hash chain verified" : d.audit.error} />
      </div>

      <div className="grid gap-5 lg:grid-cols-2">
        <ChartCard
          title="Host CPU"
          subtitle={`all cores · load ${d.host.load1.toFixed(2)}`}
          stale={stale}
          chart={<LineChart times={t} series={[{ key: "cpu", label: "Host CPU", color: "var(--series-1)", values: d.series.host_cpu }]} format={pct0} yMax={100} area ariaLabel="Host CPU use over time" />}
          table={seriesTable("Host CPU", d.series.host_cpu, fmtCpu)}
        />
        <ChartCard
          title="Host memory"
          subtitle="share of RAM in use"
          stale={stale}
          chart={<LineChart times={t} series={[{ key: "mem", label: "Host memory", color: "var(--series-1)", values: d.series.host_mem }]} format={pct0} yMax={100} area ariaLabel="Host memory use over time" />}
          table={seriesTable("Host memory", d.series.host_mem, fmtCpu)}
        />
        <ChartCard
          title="Computers: CPU"
          subtitle={`percent of one core${hidden > 0 ? ` · showing ${charted.length} of ${names.length}` : ""}`}
          legend={compLegend}
          stale={stale}
          chart={charted.length ? <LineChart times={t} series={compSeries("cpu")} format={fmtCpu} tickFormat={pct0} minMax={10} ariaLabel="CPU use of each computer over time" /> : <EmptyChart>No computer has been running in this window.</EmptyChart>}
          table={multiTable(compSeries("cpu"), fmtCpu)}
        />
        <ChartCard
          title="Computers: memory"
          subtitle="memory in use"
          legend={compLegend}
          stale={stale}
          chart={charted.length ? <LineChart times={t} series={compSeries("mem_bytes")} format={(v) => bytes(Math.round(v))} tickFormat={(v) => bytes(Math.round(v))} minMax={64 << 20} ariaLabel="Memory use of each computer over time" /> : <EmptyChart>No computer has been running in this window.</EmptyChart>}
          table={multiTable(compSeries("mem_bytes"), (v) => bytes(Math.round(v)))}
        />
        <ChartCard
          title="Activity"
          subtitle={`events per ${duration(a.step_seconds)} · ${d.totals.agent_actions} agent actions, ${d.totals.network_allowed} network requests`}
          legend={[
            { label: "Agent actions", color: "var(--series-1)", kind: "box" },
            { label: "Admin actions", color: "var(--series-2)", kind: "box" },
            { label: "Network requests", color: "var(--series-3)", kind: "box" },
          ]}
          stale={stale}
          chart={
            <ColumnChart
              times={a.times}
              ariaLabel="Events over time by kind"
              series={[
                { key: "agent", label: "Agent actions", color: "var(--series-1)", values: a.agent },
                { key: "admin", label: "Admin actions", color: "var(--series-2)", values: a.admin },
                { key: "network", label: "Network requests", color: "var(--series-3)", values: a.network },
              ]}
            />
          }
          table={actTable}
        />
        <ChartCard
          title="Blocked"
          icon={<StatusIcon tone="critical" />}
          subtitle="policy denials, rejected approvals, refused network requests"
          stale={stale}
          chart={<ColumnChart times={a.times} ariaLabel="Blocked actions over time" emptyText="Nothing was blocked in this window." series={[{ key: "blocked", label: "Blocked", color: "var(--status-critical)", values: a.blocked }]} />}
          table={blockedTable}
        />
      </div>

      <div className="grid gap-5 xl:grid-cols-5">
        <Panel title="Computers" className="xl:col-span-2">
          <ComputersPanel rows={d.computers} />
        </Panel>
        <Panel title="Blocked actions and decisions" className="xl:col-span-3">
          <SecurityPanel events={d.security} />
        </Panel>
      </div>
    </div>
  );
}
