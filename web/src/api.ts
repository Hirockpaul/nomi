import type { InputEvent } from "./control";

export type AgentState = "created" | "running" | "stopped";

export interface Agent {
  name: string;
  state: AgentState;
  runtime: string;
  image: string;
  workspace: string;
  created_at: string;
  disk_bytes?: number;
}

export interface Checkpoint {
  id: string;
  note?: string;
  created_at: string;
  archive_bytes: number;
}

export interface AuditEvent {
  seq: number;
  time: string;
  actor: string;
  agent?: string;
  action: string;
  result: string;
  detail?: string;
  approval?: string;
}

/** State of a person's take-over of a computer (the agent is paused while active). */
export interface Takeover {
  active: boolean;
  since?: string;
  idle_seconds_left?: number;
  limit_seconds_left?: number;
}

export interface Pending {
  id: string;
  agent: string;
  action: string;
  summary: string;
  reason: string;
  requested_at: string;
  expires_at: string;
}

export interface DaemonStatus {
  version: string;
  uptime_seconds: number;
  /** "required" once an administrator passphrase is set; "legacy" before. */
  auth?: string;
}

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

/** What to show when the daemon refuses us or cannot be reached. */
export function describeAuthError(e: ApiError): { text: string; signIn: boolean } {
  if (e.status === 401) {
    // The signed-out page cannot know which sign-in mode the daemon is in, so it offers both.
    return {
      text: "You are signed out. Sign in with your administrator passphrase, or, if none is set, run `nomi dashboard` in a terminal and open the link it prints.",
      signIn: true,
    };
  }
  return { text: "Cannot reach the Nomi daemon. Is nomid running?", signIn: false };
}

/** Ends the session on the daemon, then goes to the sign-in page. */
export async function signOut(): Promise<void> {
  try {
    await fetch("/logout", { method: "POST", credentials: "same-origin", redirect: "manual" });
  } finally {
    window.location.assign("/login");
  }
}

async function request(method: string, path: string, body?: unknown, keepalive = false): Promise<Response> {
  let res: Response;
  try {
    res = await fetch(path, {
      method,
      credentials: "same-origin",
      keepalive,
      ...(body === undefined ? {} : { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }),
    });
  } catch {
    throw new ApiError(0, "Cannot reach the Nomi daemon");
  }
  if (!res.ok) {
    let msg = res.statusText;
    try {
      msg = ((await res.json()) as { error?: string }).error ?? msg;
    } catch {
      /* body was not JSON */
    }
    throw new ApiError(res.status, msg);
  }
  return res;
}

const json = async <T,>(method: string, path: string, body?: unknown, keepalive = false) =>
  (await request(method, path, body, keepalive)).json() as Promise<T>;
const enc = encodeURIComponent;

/** URL of the live (MJPEG) view of a computer; an <img> can show it directly. */
export const screenUrl = (n: string, fps = 5, quality = 55) =>
  `/api/v1/agents/${enc(n)}/screen?fps=${fps}&quality=${quality}`;

export const api = {
  status: () => json<DaemonStatus>("GET", "/api/v1/status"),
  agents: () => json<Agent[]>("GET", "/api/v1/agents"),
  agent: (n: string) => json<Agent>("GET", `/api/v1/agents/${enc(n)}`),
  checkpoints: (n: string) => json<Checkpoint[]>("GET", `/api/v1/agents/${enc(n)}/checkpoints`),
  lifecycle: (n: string, a: "start" | "stop" | "restart") => json<Agent>("POST", `/api/v1/agents/${enc(n)}/${a}`),
  screenshot: async (n: string) => URL.createObjectURL(await (await request("POST", `/api/v1/agents/${enc(n)}/screenshot`)).blob()),
  takeoverStatus: (n: string) => json<Takeover>("GET", `/api/v1/agents/${enc(n)}/takeover`),
  /** keepalive lets the release still go out while the page is closing. */
  takeover: (n: string, active: boolean, keepalive = false) =>
    json<Takeover>("POST", `/api/v1/agents/${enc(n)}/takeover`, { active }, keepalive),
  input: (n: string, events: InputEvent[]) => json<{ done: number }>("POST", `/api/v1/agents/${enc(n)}/input`, { events }),
  audit: (agent: string | null, limit: number) =>
    json<AuditEvent[]>("GET", `/api/v1/audit?limit=${limit}${agent ? `&agent=${enc(agent)}` : ""}`),
  approvals: () => json<Pending[]>("GET", "/api/v1/approvals"),
  decide: (id: string, approve: boolean) => json<unknown>("POST", `/api/v1/approvals/${enc(id)}/${approve ? "approve" : "deny"}`),
};

export interface MonitorComputer {
  name: string;
  state: string;
  running: boolean;
  cpu: number;
  mem_bytes: number;
  mem_limit: number;
  disk_bytes: number;
}

export interface MonitorSeries {
  times: number[];
  step_seconds: number;
  host_cpu: (number | null)[];
  host_mem: (number | null)[];
  computers: Record<string, { cpu: (number | null)[]; mem_bytes: (number | null)[]; mem_limit: number }>;
}

export interface MonitorActivity {
  step_seconds: number;
  times: number[];
  agent: number[];
  admin: number[];
  network: number[];
  blocked: number[];
}

export interface SecurityEvent {
  time: string;
  actor: string;
  agent?: string;
  action: string;
  result: string;
  detail?: string;
  count: number;
}

export interface Monitor {
  generated_at: string;
  window_seconds: number;
  daemon: { version: string; uptime_seconds: number; runtime: string; egress: boolean };
  host: { cpu: number; mem_total: number; mem_used: number; load1: number; disk_total: number; disk_free: number };
  sampler_error?: string;
  computers: MonitorComputer[];
  series: MonitorSeries;
  activity: MonitorActivity;
  security: SecurityEvent[];
  totals: { pending_approvals: number; blocked: number; agent_actions: number; network_allowed: number };
  audit: { ok: boolean; events: number; checked_at: string; error?: string };
}

export const monitorApi = {
  monitor: (windowSeconds: number) => json<Monitor>("GET", `/api/v1/monitor?window=${windowSeconds}`),
};
