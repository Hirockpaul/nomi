import test from "node:test";
import assert from "node:assert/strict";
import { api, ApiError, describeAuthError } from "../src/api.ts";

function mockFetch(handler) {
  const calls = [];
  globalThis.fetch = async (url, init) => {
    calls.push({ url: String(url), init });
    return handler(String(url), init);
  };
  return calls;
}
const jsonRes = (status, body) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

test("requests carry the session cookie and nothing else is added", async () => {
  const calls = mockFetch(() => jsonRes(200, []));
  await api.agents();
  assert.equal(calls[0].init.credentials, "same-origin");
  assert.equal(calls[0].init.headers, undefined, "the page must not set an Authorization header: the dashboard server adds it");
});

test("agent names are encoded into the URL path", async () => {
  const calls = mockFetch(() => jsonRes(200, {}));
  await api.agent("../../auth/passwd?x=1#");
  assert.equal(calls[0].url, "/api/v1/agents/..%2F..%2Fauth%2Fpasswd%3Fx%3D1%23");
  await api.audit("a b&c", 50);
  assert.equal(calls[1].url, "/api/v1/audit?limit=50&agent=a%20b%26c");
  await api.decide("ab/cd", true);
  assert.equal(calls[2].url, "/api/v1/approvals/ab%2Fcd/approve");
});

test("errors keep the daemon's message and status", async () => {
  mockFetch(() => jsonRes(403, { error: "not available from the dashboard" }));
  await assert.rejects(api.agents(), (e) => e instanceof ApiError && e.status === 403 && e.message === "not available from the dashboard");

  mockFetch(() => new Response("<html>bad gateway</html>", { status: 502, statusText: "Bad Gateway" }));
  await assert.rejects(api.agents(), (e) => e instanceof ApiError && e.status === 502 && e.message === "Bad Gateway");

  mockFetch(() => { throw new TypeError("fetch failed"); });
  await assert.rejects(api.agents(), (e) => e instanceof ApiError && e.status === 0);
});

test("a signed-out 401 offers sign-in; an unreachable daemon does not", () => {
  const out = describeAuthError(new ApiError(401, "not signed in"));
  assert.equal(out.signIn, true);
  assert.match(out.text, /passphrase/);
  assert.match(out.text, /nomi dashboard/);
  const down = describeAuthError(new ApiError(0, "x"));
  assert.equal(down.signIn, false);
  assert.match(down.text, /nomid running/);
});
