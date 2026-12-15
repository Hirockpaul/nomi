// Take-over mode: turning what a person does on the live screen (pointer,
// wheel, keys, paste) into the input events the daemon accepts. Pure functions,
// no DOM access, so they can be tested with Node. The daemon and the computer
// validate everything again; this only has to be correct and economical.

export type InputType = "move" | "down" | "up" | "click" | "scroll" | "text" | "key";

export interface InputEvent {
  type: InputType;
  x?: number;
  y?: number;
  button?: number;
  steps?: number;
  text?: string;
  key?: string;
}

/** Limits the daemon enforces (internal/guest/input.go). */
export const MAX_BATCH = 64;
export const MAX_TEXT = 512;
export const MAX_SCROLL = 20;

export interface Box {
  left: number;
  top: number;
  width: number;
  height: number;
}

/**
 * Maps a pointer position (page coordinates) to a position on the computer's
 * display. The picture is shown with object-fit: contain, so it may be
 * letterboxed; a position in the bars (or before the first picture arrived,
 * natW/natH = 0) maps to null.
 */
export function mapPoint(clientX: number, clientY: number, box: Box, natW: number, natH: number): { x: number; y: number } | null {
  if (!(natW > 0) || !(natH > 0) || !(box.width > 0) || !(box.height > 0)) return null;
  const scale = Math.min(box.width / natW, box.height / natH);
  const w = natW * scale;
  const h = natH * scale;
  const x = (clientX - box.left - (box.width - w) / 2) / scale;
  const y = (clientY - box.top - (box.height - h) / 2) / scale;
  if (x < 0 || y < 0 || x >= natW || y >= natH) return null;
  return { x: Math.floor(x), y: Math.floor(y) };
}

/** DOM pointer button (0 left, 1 middle, 2 right) to the daemon's (1, 2, 3). */
export function mouseButton(domButton: number): number {
  return domButton === 1 ? 2 : domButton === 2 ? 3 : 1;
}

/** Scroll steps for a wheel event: positive scrolls down. Never 0, never beyond MAX_SCROLL. */
export function wheelSteps(deltaY: number, deltaMode: number): number {
  if (deltaY === 0 || !Number.isFinite(deltaY)) return 0;
  const lines = deltaMode === 1 ? Math.abs(deltaY) : Math.abs(deltaY) / 40; // 0 = pixels, 1 = lines
  const n = Math.min(MAX_SCROLL, Math.max(1, Math.round(lines)));
  return deltaY < 0 ? -n : n;
}

const NAMED: Record<string, string> = {
  Enter: "Return",
  Backspace: "BackSpace",
  Tab: "Tab",
  Escape: "Escape",
  Delete: "Delete",
  ArrowLeft: "Left",
  ArrowRight: "Right",
  ArrowUp: "Up",
  ArrowDown: "Down",
  Home: "Home",
  End: "End",
  PageUp: "Page_Up",
  PageDown: "Page_Down",
};

export interface KeyLike {
  key: string;
  ctrlKey: boolean;
  altKey: boolean;
  metaKey: boolean;
  shiftKey: boolean;
}

/**
 * What a key press should send, or null when it should not be forwarded.
 * Printable characters become text. Paste (Ctrl/Cmd+V) returns null on purpose:
 * the page's own paste event carries the text, and the computer has no clipboard
 * of the person's to paste from.
 */
export function keyToEvent(e: KeyLike): InputEvent | null {
  const isChar = [...e.key].length === 1;
  const command = e.ctrlKey || e.metaKey;
  if (isChar && !command && !e.altKey) return { type: "text", text: e.key };
  const mods = [command ? "ctrl" : "", e.shiftKey && !isChar ? "shift" : "", e.altKey ? "alt" : ""].filter(Boolean);
  let name: string | undefined;
  if (isChar) {
    if (!/^[A-Za-z0-9]$/.test(e.key)) return null; // symbols with ctrl/alt are not forwarded
    if (command && e.key.toLowerCase() === "v") return null;
    name = e.key.toLowerCase();
  } else if (NAMED[e.key]) {
    name = NAMED[e.key];
    if (e.shiftKey && !mods.includes("shift")) mods.push("shift");
  } else if (/^F([1-9]|1[0-2])$/.test(e.key)) {
    name = e.key;
  } else {
    return null;
  }
  return { type: "key", key: [...mods, name].join("+") };
}

/** Text from a paste, minus control characters, in pieces the daemon accepts. */
export function pasteEvents(text: string): InputEvent[] {
  const clean = [...text].filter((c) => !/\p{Cc}/u.test(c));
  const out: InputEvent[] = [];
  for (let i = 0; i < clean.length; i += MAX_TEXT) out.push({ type: "text", text: clean.slice(i, i + MAX_TEXT).join("") });
  return out;
}

/**
 * Shrinks a run of events before sending: neighbouring text events become one,
 * and a pointer move directly followed by another move keeps only the last.
 * Order is otherwise untouched. Then splits into batches of at most MAX_BATCH.
 */
export function batches(events: InputEvent[]): InputEvent[][] {
  const merged: InputEvent[] = [];
  for (const e of events) {
    const prev = merged[merged.length - 1];
    if (e.type === "move" && prev?.type === "move") {
      merged[merged.length - 1] = e;
    } else if (e.type === "text" && prev?.type === "text" && [...(prev.text ?? "")].length + [...(e.text ?? "")].length <= MAX_TEXT) {
      merged[merged.length - 1] = { type: "text", text: (prev.text ?? "") + (e.text ?? "") };
    } else {
      merged.push(e);
    }
  }
  const out: InputEvent[][] = [];
  for (let i = 0; i < merged.length; i += MAX_BATCH) out.push(merged.slice(i, i + MAX_BATCH));
  return out;
}
