import test from "node:test";
import assert from "node:assert/strict";
import { mapPoint, mouseButton, wheelSteps, keyToEvent, pasteEvents, batches, MAX_BATCH, MAX_TEXT } from "../src/control.ts";

const key = (k, mods = {}) => ({ key: k, ctrlKey: false, altKey: false, metaKey: false, shiftKey: false, ...mods });

test("mapPoint scales into the display and respects letterboxing", () => {
  const box = { left: 100, top: 50, width: 800, height: 500 };
  // a 1600x1000 display fills the 800x500 box exactly: scale 0.5
  assert.deepEqual(mapPoint(100, 50, box, 1600, 1000), { x: 0, y: 0 });
  assert.deepEqual(mapPoint(500, 300, box, 1600, 1000), { x: 800, y: 500 });
  assert.deepEqual(mapPoint(899, 549, box, 1600, 1000), { x: 1598, y: 998 });
  // a square 1000x1000 display in the same box: scale 0.5, bars 150px wide each side
  assert.equal(mapPoint(100 + 149, 300, box, 1000, 1000), null, "left bar");
  assert.deepEqual(mapPoint(100 + 150, 50, box, 1000, 1000), { x: 0, y: 0 });
  assert.equal(mapPoint(100 + 650, 300, box, 1000, 1000), null, "right bar");
  // outside the box, and before the first picture
  assert.equal(mapPoint(99, 100, box, 1600, 1000), null);
  assert.equal(mapPoint(500, 300, box, 0, 0), null);
  assert.equal(mapPoint(500, 300, { ...box, width: 0 }, 1600, 1000), null);
});

test("buttons and wheel", () => {
  assert.equal(mouseButton(0), 1);
  assert.equal(mouseButton(1), 2);
  assert.equal(mouseButton(2), 3);
  assert.equal(mouseButton(4), 1);
  assert.equal(wheelSteps(0, 0), 0);
  assert.equal(wheelSteps(100, 0), 3);
  assert.equal(wheelSteps(-100, 0), -3);
  assert.equal(wheelSteps(1, 0), 1, "a small movement is still one step");
  assert.equal(wheelSteps(100000, 0), 20, "never beyond what the daemon accepts");
  assert.equal(wheelSteps(3, 1), 3);
  assert.equal(wheelSteps(NaN, 0), 0);
});

test("printable keys become text, including non-ASCII", () => {
  assert.deepEqual(keyToEvent(key("a")), { type: "text", text: "a" });
  assert.deepEqual(keyToEvent(key("A", { shiftKey: true })), { type: "text", text: "A" });
  assert.deepEqual(keyToEvent(key(" ")), { type: "text", text: " " });
  assert.deepEqual(keyToEvent(key("@", { shiftKey: true })), { type: "text", text: "@" });
  assert.deepEqual(keyToEvent(key("é")), { type: "text", text: "é" });
  assert.deepEqual(keyToEvent(key("\u{1F600}")), { type: "text", text: "\u{1F600}" });
});

test("named keys, modifiers and function keys", () => {
  assert.deepEqual(keyToEvent(key("Enter")), { type: "key", key: "Return" });
  assert.deepEqual(keyToEvent(key("Backspace")), { type: "key", key: "BackSpace" });
  assert.deepEqual(keyToEvent(key("ArrowLeft", { shiftKey: true })), { type: "key", key: "shift+Left" });
  assert.deepEqual(keyToEvent(key("Tab", { shiftKey: true })), { type: "key", key: "shift+Tab" });
  assert.deepEqual(keyToEvent(key("PageDown")), { type: "key", key: "Page_Down" });
  assert.deepEqual(keyToEvent(key("a", { ctrlKey: true })), { type: "key", key: "ctrl+a" });
  assert.deepEqual(keyToEvent(key("a", { metaKey: true })), { type: "key", key: "ctrl+a" }, "Cmd acts as Ctrl");
  assert.deepEqual(keyToEvent(key("A", { ctrlKey: true, shiftKey: true })), { type: "key", key: "ctrl+a" });
  assert.deepEqual(keyToEvent(key("F5")), { type: "key", key: "F5" });
  assert.deepEqual(keyToEvent(key("x", { altKey: true })), { type: "key", key: "alt+x" });
});

test("keys that must not be forwarded", () => {
  assert.equal(keyToEvent(key("v", { ctrlKey: true })), null, "paste goes through the paste event");
  assert.equal(keyToEvent(key("V", { metaKey: true })), null);
  assert.equal(keyToEvent(key("Shift")), null);
  assert.equal(keyToEvent(key("Control", { ctrlKey: true })), null);
  assert.equal(keyToEvent(key("Meta", { metaKey: true })), null);
  assert.equal(keyToEvent(key("Dead")), null);
  assert.equal(keyToEvent(key("F13")), null);
  assert.equal(keyToEvent(key("%", { ctrlKey: true })), null, "symbols with ctrl are not forwarded");
  assert.equal(keyToEvent(key("Unidentified")), null);
});

test("pasted text loses control characters and is cut to size", () => {
  assert.deepEqual(pasteEvents("pass\r\nword\t1\u0000"), [{ type: "text", text: "password1" }]);
  assert.deepEqual(pasteEvents(""), []);
  const long = "a".repeat(MAX_TEXT * 2 + 5);
  const ev = pasteEvents(long);
  assert.equal(ev.length, 3);
  assert.ok(ev.every((e) => [...e.text].length <= MAX_TEXT));
  assert.equal(ev.map((e) => e.text).join(""), long);
  assert.equal(pasteEvents("\u{1F600}".repeat(MAX_TEXT + 1)).length, 2, "emoji count as one character each");
});

test("batches merges typing, drops stale moves, keeps order, and respects the limit", () => {
  const t = (s) => ({ type: "text", text: s });
  const mv = (x) => ({ type: "move", x, y: 0 });
  const click = { type: "click", x: 1, y: 1 };
  assert.deepEqual(batches([t("a"), t("b"), t("c")]), [[t("abc")]]);
  assert.deepEqual(batches([mv(1), mv(2), mv(3)]), [[mv(3)]]);
  assert.deepEqual(batches([t("a"), click, t("b")]), [[t("a"), click, t("b")]], "a click between keeps the order");
  assert.deepEqual(batches([mv(1), click, mv(2)]), [[mv(1), click, mv(2)]]);
  assert.deepEqual(batches([]), []);
  const many = Array.from({ length: MAX_BATCH * 2 + 1 }, () => click);
  const out = batches(many);
  assert.deepEqual(out.map((b) => b.length), [MAX_BATCH, MAX_BATCH, 1]);
  // text longer than the limit is not merged into one oversize event
  const half = "x".repeat(MAX_TEXT - 1);
  const two = batches([t(half), t("yy")]).flat();
  assert.equal(two.length, 2);
  assert.ok(two.every((e) => [...e.text].length <= MAX_TEXT));
});
