import { useCallback, useEffect, useRef, useState } from "react";

/** Runs fn now and every `ms` while the tab is visible. Calls never overlap. */
export function usePoll<T>(fn: () => Promise<T>, ms: number, deps: unknown[], enabled = true, keepPrevious = false) {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState<Error | null>(null);
  const [fetching, setFetching] = useState(false);
  const fnRef = useRef(fn);
  fnRef.current = fn;
  const busy = useRef(false);

  const run = useCallback(async () => {
    if (busy.current) return;
    busy.current = true;
    setFetching(true);
    try {
      setData(await fnRef.current());
      setError(null);
    } catch (e) {
      setError(e as Error);
    } finally {
      busy.current = false;
      setFetching(false);
    }
  }, []);

  useEffect(() => {
    if (!enabled) return;
    if (!keepPrevious) setData(null); // monitoring views hold the previous frame instead of flashing empty
    void run();
    const t = setInterval(() => {
      if (document.visibilityState === "visible") void run();
    }, ms);
    const onVis = () => document.visibilityState === "visible" && void run();
    document.addEventListener("visibilitychange", onVis);
    return () => {
      clearInterval(t);
      document.removeEventListener("visibilitychange", onVis);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ms, enabled, ...deps]);

  return { data, error, fetching, reload: run };
}

export function useNow(ms = 1000) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), ms);
    return () => clearInterval(t);
  }, [ms]);
  return now;
}
