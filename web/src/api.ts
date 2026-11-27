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
}

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message);
  }
}

async function request(method: string, path: string): Promise<Response> {
  let res: Response;
  try {
    res = await fetch(path, { method, credentials: "same-origin" });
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

const json = async <T,>(method: string, path: string) => (await request(method, path)).json() as Promise<T>;
const enc = encodeURIComponent;

export const api = {
  status: () => json<DaemonStatus>("GET", "/api/v1/status"),
  agents: () => json<Agent[]>("GET", "/api/v1/agents"),
  agent: (n: string) => json<Agent>("GET", `/api/v1/agents/${enc(n)}`),
  checkpoints: (n: string) => json<Checkpoint[]>("GET", `/api/v1/agents/${enc(n)}/checkpoints`),
  lifecycle: (n: string, a: "start" | "stop" | "restart") => json<Agent>("POST", `/api/v1/agents/${enc(n)}/${a}`),
  screenshot: async (n: string) => URL.createObjectURL(await (await request("POST", `/api/v1/agents/${enc(n)}/screenshot`)).blob()),
  audit: (agent: string | null, limit: number) =>
    json<AuditEvent[]>("GET", `/api/v1/audit?limit=${limit}${agent ? `&agent=${enc(agent)}` : ""}`),
  approvals: () => json<Pending[]>("GET", "/api/v1/approvals"),
  decide: (id: string, approve: boolean) => json<unknown>("POST", `/api/v1/approvals/${enc(id)}/${approve ? "approve" : "deny"}`),
};
