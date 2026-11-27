/** Round a maximum up to a "nice" 1/2/5 x 10^k value with a little headroom. */
export function niceMax(v: number, min = 1): number {
  const target = Math.max(v * 1.1, min);
  const exp = Math.pow(10, Math.floor(Math.log10(target)));
  for (const m of [1, 2, 5, 10]) {
    if (m * exp >= target) return m * exp;
  }
  return 10 * exp;
}

/** Maximum for count axes: even, so the middle tick is a whole number. */
export function niceCountMax(v: number): number {
  const steps = [4, 6, 8, 10, 20, 40, 60, 100, 200, 400, 600, 1000, 2000, 4000, 10000];
  for (const s of steps) if (s >= v) return s;
  return Math.ceil(v / 1000) * 1000;
}

/** n evenly spaced indices over [0, len-1] (at most len). */
export function spreadIndices(len: number, n: number): number[] {
  if (len <= 0) return [];
  if (len <= n) return Array.from({ length: len }, (_, i) => i);
  return Array.from({ length: n }, (_, k) => Math.round((k * (len - 1)) / (n - 1)));
}

/** Nudge label y-positions apart so they never overlap (keeps their order). */
export function separate(ys: number[], gap: number, lo: number, hi: number): number[] {
  const order = ys.map((y, i) => ({ y, i })).sort((a, b) => a.y - b.y);
  for (let k = 1; k < order.length; k++) {
    if (order[k].y - order[k - 1].y < gap) order[k].y = order[k - 1].y + gap;
  }
  const over = order.length ? order[order.length - 1].y - hi : 0;
  if (over > 0) for (const o of order) o.y -= over;
  for (const o of order) o.y = Math.max(lo, o.y);
  const out = new Array<number>(ys.length);
  for (const o of order) out[o.i] = o.y;
  return out;
}
