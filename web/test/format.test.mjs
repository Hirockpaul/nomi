import test from "node:test";
import assert from "node:assert/strict";
import { bytes, until, ago, duration, pct } from "../src/format.ts";

test("bytes uses binary units and sensible precision", () => {
  assert.equal(bytes(0), "0 B");
  assert.equal(bytes(1023), "1023 B");
  assert.equal(bytes(1024), "1.0 KiB");
  assert.equal(bytes(1536), "1.5 KiB");
  assert.equal(bytes(10 * 1024 * 1024), "10 MiB");
  assert.equal(bytes(5 * 1024 ** 4), "5.0 TiB");
  assert.equal(bytes(5000 * 1024 ** 4), "5000 TiB"); // never an undefined unit
});

test("durations never go negative and roll over units", () => {
  assert.equal(duration(-5), "0s");
  assert.equal(duration(59.6), "1m");
  assert.equal(duration(3661), "1h 1m");
  assert.equal(duration(90061), "1d 1h");
  const now = Date.parse("2026-01-01T00:10:00Z");
  assert.equal(until("2026-01-01T00:11:05Z", now), "1m 5s");
  assert.equal(until("2025-12-31T00:00:00Z", now), "0s"); // already expired
  assert.equal(ago("2026-01-01T00:09:58Z", now), "just now");
  assert.equal(ago("2026-01-01T00:09:00Z", now), "1m ago");
  assert.equal(ago("2026-01-01T07:10:00Z", now), "just now"); // clock skew: future is not "-7h ago"
});

test("percent keeps a decimal only for small values", () => {
  assert.equal(pct(0), "0.0%");
  assert.equal(pct(9.96), "10.0%");
  assert.equal(pct(55.4), "55%");
});
