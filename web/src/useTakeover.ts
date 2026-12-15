import { useCallback, useEffect, useRef, useState } from "react";
import { api, ApiError } from "./api";
import { batches, type InputEvent } from "./control";

const FLUSH_MS = 40;
const STATUS_MS = 4000;
const ENDED = "Control ended: no input for a while, or the time limit was reached. The agent can work again.";

/**
 * A person taking control of a computer's display. While it is on, the agent is
 * paused by the daemon. Input is queued and sent in small batches, in order, one
 * request at a time. Leaving the page, switching computers or closing the tab
 * gives control back.
 */
export function useTakeover(name: string, running: boolean) {
  const [on, setOn] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [note, setNote] = useState<string | null>(null);
  const queue = useRef<InputEvent[]>([]);
  const sending = useRef(false);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const onRef = useRef(false);
  onRef.current = on;

  // Which computer, and is a take-over already active (for example after a reload)?
  useEffect(() => {
    setOn(false);
    setBusy(false);
    setError(null);
    setNote(null);
    queue.current = [];
    if (!running) return;
    let stop = false;
    api
      .takeoverStatus(name)
      .then((t) => !stop && setOn(t.active))
      .catch(() => {});
    return () => {
      stop = true;
    };
  }, [name, running]);

  // Notice when the daemon ends it (idle, time limit, computer stopped).
  useEffect(() => {
    if (!on) return;
    const id = setInterval(() => {
      api
        .takeoverStatus(name)
        .then((t) => {
          if (!t.active) {
            setOn(false);
            setNote(ENDED);
          }
        })
        .catch(() => {});
    }, STATUS_MS);
    return () => clearInterval(id);
  }, [on, name]);

  // Never leave a computer paused behind us.
  useEffect(() => {
    if (!on) return;
    const release = () => void api.takeover(name, false, true).catch(() => {});
    window.addEventListener("pagehide", release);
    return () => {
      window.removeEventListener("pagehide", release);
      release();
    };
  }, [on, name]);

  const flush = useCallback(async () => {
    if (sending.current || !onRef.current) return;
    sending.current = true;
    try {
      while (queue.current.length > 0 && onRef.current) {
        const events = queue.current.splice(0);
        for (const b of batches(events)) await api.input(name, b);
      }
    } catch (e) {
      queue.current = [];
      if (e instanceof ApiError && e.status === 409) {
        setOn(false);
        setNote(ENDED);
      } else {
        setError((e as Error).message);
      }
    } finally {
      sending.current = false;
    }
  }, [name]);

  const push = useCallback(
    (...events: InputEvent[]) => {
      if (!onRef.current) return;
      queue.current.push(...events);
      if (timer.current === null) {
        timer.current = setTimeout(() => {
          timer.current = null;
          void flush();
        }, FLUSH_MS);
      }
    },
    [flush],
  );

  const begin = useCallback(async () => {
    setBusy(true);
    setError(null);
    setNote(null);
    try {
      await api.takeover(name, true);
      setOn(true);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }, [name]);

  const release = useCallback(async () => {
    setBusy(true);
    queue.current = [];
    try {
      await api.takeover(name, false);
      setOn(false);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }, [name]);

  return { on, busy, error, note, begin, release, push };
}
