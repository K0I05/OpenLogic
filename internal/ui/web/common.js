// Helpers shared by the master and slave windows.
export const token = new URLSearchParams(location.search).get("t") || "";
export const $ = (q, r = document) => r.querySelector(q);

// el("div.cls", {onclick, title}, ...children) builds elements. Text is always
// inserted as text, never as HTML.
export function el(spec, props = {}, ...kids) {
  const [tag, ...cls] = spec.split(".");
  const e = document.createElement(tag || "div");
  if (cls.length) e.className = cls.join(" ");
  for (const [k, v] of Object.entries(props)) {
    if (v === undefined || v === null) continue;
    if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else if (k in e && k !== "list") e[k] = v;
    else e.setAttribute(k, v);
  }
  e.append(...kids.flat().filter((x) => x !== null && x !== undefined && x !== false));
  return e;
}

// fill replaces the content of e, skipping parts that do not apply.
export const fill = (e, ...kids) => e.replaceChildren(...kids.flat().filter((x) => x !== null && x !== undefined && x !== false));

// keepTyping runs a redraw and puts back the text and focus of the field that
// the user is typing in.
export function keepTyping(box, redraw) {
  const a = document.activeElement, name = box.contains(a) && a.getAttribute("aria-label");
  const typing = name && a.matches("input:not([type=checkbox])") ? [a.value, a.selectionStart, a.selectionEnd] : null;
  redraw();
  const b = name && box.querySelector(`[aria-label="${CSS.escape(name)}"]`);
  if (!b) return;
  b.focus();
  if (typing) { b.value = typing[0]; b.setSelectionRange(typing[1], typing[2]); }
}

export const options = (pairs, value) => pairs.map(([v, t]) => el("option", { value: v, selected: String(v) === String(value) }, t));
export const select = (pairs, value, onchange, props = {}) => el("select", { ...props, onchange: (e) => onchange(e.target.value) }, options(pairs, value));
export const field = (label, control) => el("label.f", {}, label, control);
export const check = (label, checked, onchange, props = {}) => el("label.c", props, el("input", { type: "checkbox", checked, onchange: (e) => onchange(e.target.checked, e) }), label);

let toastTimer;
export function toast(text) {
  $(".toast")?.remove();
  document.body.append(el("div.toast", { role: "status" }, text));
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => $(".toast")?.remove(), 6000);
}

export async function call(name, body = {}) {
  const r = await fetch("/api/" + name, { method: "POST", headers: { "X-Token": token, "Content-Type": "application/json" }, body: typeof body === "string" ? body : JSON.stringify(body) });
  const v = await r.json().catch(() => ({ error: "The program did not understand the request." }));
  if (!r.ok) throw new Error(v.error || r.statusText);
  return v;
}
// act runs a call and shows any error as a message.
export async function act(name, body) {
  try { return await call(name, body); } catch (e) { toast(sentence(e.message)); return undefined; }
}
export const sentence = (s) => { s = String(s || ""); s = s.charAt(0).toUpperCase() + s.slice(1); return /[.!?]$/.test(s) ? s : s + "."; };

export async function state() {
  const r = await fetch("/api/state", { headers: { "X-Token": token } });
  if (!r.ok) throw new Error(await r.text());
  return r.json();
}

// listen follows the program's updates and calls again() after a reconnect.
export function listen(onmsg, again) {
  const src = new EventSource("/api/events?t=" + encodeURIComponent(token));
  let opened = false, timer;
  src.onopen = () => { clearTimeout(timer); $(".offline")?.remove(); if (opened) again(); opened = true; };
  src.onmessage = (e) => onmsg(JSON.parse(e.data));
  src.onerror = () => {
    clearTimeout(timer);
    timer = setTimeout(() => {
      if ($(".offline")) return;
      document.body.append(el("div.offline", {}, el("div", {}, el("h2", {}, "The program is not running"), el("p", {}, "Start it again. It restores this session and opens a new window."))));
    }, 2500);
  };
}

export function debounce(f, ms) { let t; return (...a) => { clearTimeout(t); t = setTimeout(() => f(...a), ms); }; }

export function download(path) {
  const a = el("a", { href: `/api/${path}?t=${encodeURIComponent(token)}`, download: "" });
  document.body.append(a); a.click(); a.remove();
}
// saveText downloads text that the page already has.
export function saveText(name, text) {
  const url = URL.createObjectURL(new Blob([text], { type: "text/csv" }));
  const a = el("a", { href: url, download: name });
  document.body.append(a); a.click(); a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}
export function openFile(onload, accept = ".json,application/json") {
  const i = el("input", { type: "file", accept });
  i.onchange = async () => {
    if (!i.files[0]) return;
    const b = await i.files[0].arrayBuffer();
    let text;
    // Excel saves plain CSV in the Windows code page, which matters for units such as °C.
    try { text = new TextDecoder("utf-8", { fatal: true }).decode(b); } catch { text = new TextDecoder("windows-1252").decode(b); }
    onload(text, i.files[0].name);
  };
  i.click();
}

// Addresses, mirrored from the program so that switching notation is instant.
const digit = (fc) => ({ 1: 0, 5: 0, 15: 0, 2: 1, 4: 3 }[fc] ?? 4);
export function format(a, notation, fc) {
  if (notation === "one") return String(a + 1);
  if (notation === "modicon") return digit(fc) + String(a + 1).padStart(a + 1 > 9999 ? 5 : 4, "0");
  return String(a);
}
export function parse(s, notation, fc) {
  s = String(s).trim();
  if (/^0x[0-9a-f]+$/i.test(s)) return parseInt(s, 16);
  if (!/^\d+$/.test(s)) return null;
  const v = Number(s);
  if (notation === "one") return v - 1;
  if (notation !== "modicon") return v;
  const base = s.length >= 6 ? 100000 : 10000;
  if (Math.floor(v / base) !== digit(fc) || v % base < 1) return null;
  return (v % base) - 1;
}
// tableOf tells which read function a Modicon number belongs to.
export function tableOf(s) {
  s = String(s).trim();
  if (!/^\d{5,6}$/.test(s)) return null;
  return { 0: 1, 1: 2, 3: 4, 4: 3 }[s[0]] ?? null;
}

export const NOTATIONS = [["zero", "0-based address"], ["one", "1-based number"], ["modicon", "40001 style"]];
export const TABLES = [[1, "Coils (01)"], [2, "Discrete inputs (02)"], [3, "Holding registers (03)"], [4, "Input registers (04)"]];
export const ORDERS = [["ABCD", "AB CD, standard"], ["CDAB", "CD AB, low word first"], ["BADC", "BA DC, bytes swapped"], ["DCBA", "DC BA, both swapped"]];
export const TYPES = [["u16", "Unsigned 16"], ["i16", "Signed 16"], ["hex16", "Hex 16"], ["bin16", "Binary 16"], ["bcd16", "BCD 16"], ["u32", "Unsigned 32"], ["i32", "Signed 32"], ["f32", "Float 32"], ["hex32", "Hex 32"], ["bcd32", "BCD 32"], ["u64", "Unsigned 64"], ["i64", "Signed 64"], ["f64", "Float 64"], ["text", "Text"]];
const BAUDS = [300, 600, 1200, 2400, 4800, 9600, 14400, 19200, 38400, 57600, 115200, 230400, 460800, 921600];

// serialFields builds the port settings shared by master and slave.
export function serialFields(s, ports, changed, refresh) {
  const set = (k, num) => (v) => { s[k] = num ? Number(v) : v; changed(); };
  const known = ports.map((p) => [p.name, p.label]);
  const list = el("datalist", { id: "ports" }, options(known));
  const port = el("input.w150", { value: s.port, placeholder: "COM3 or /dev/ttyUSB0", onchange: (e) => set("port")(e.target.value.trim()) });
  port.setAttribute("list", "ports");
  const baud = el("input.w60", { value: s.baud, inputMode: "numeric", onchange: (e) => set("baud", true)(e.target.value) });
  baud.setAttribute("list", "bauds");
  const rts = el("button", { type: "button", onclick: () => rtsDialog(s, changed) }, s.rts ? "RTS: on send" : "RTS: off");
  return [
    field("Serial port", port), list,
    el("button", { type: "button", title: "Look for serial ports again", onclick: refresh }, "Refresh"),
    field("Baud", baud), el("datalist", { id: "bauds" }, options(BAUDS.map((b) => [b, b]))),
    field("Data bits", select([[8, 8], [7, 7]], s.dataBits, set("dataBits", true), { className: "w40" })),
    field("Parity", select([["none", "None"], ["even", "Even"], ["odd", "Odd"], ["mark", "Mark"], ["space", "Space"]], s.parity, set("parity"))),
    field("Stop bits", select([["1", "1"], ["1.5", "1.5"], ["2", "2"]], s.stopBits, set("stopBits"), { className: "w40" })),
    rts,
  ];
}
function rtsDialog(s, changed) {
  ask("RTS control", "Some RS-485 converters and radios need the RTS line raised while sending.", [
    { key: "rts", label: "Raise RTS while sending", kind: "check" },
    { key: "rtsBefore", label: "Wait before sending (ms)", kind: "number" },
    { key: "rtsAfter", label: "Hold after sending (ms)", kind: "number" },
  ], s, (v) => { Object.assign(s, v); changed(); });
}

// ask shows a small form and passes the edited values on.
export function ask(title, text, fields, values, done, extra = []) {
  const out = {};
  const controls = fields.map((f) => {
    const v = values[f.key];
    out[f.key] = v;
    if (f.kind === "check") return check(f.label, !!v, (x) => { out[f.key] = x; });
    if (f.kind === "select") return field(f.label, select(f.options, v ?? "", (x) => { out[f.key] = x; }));
    return field(f.label, el("input", { value: v ?? "", type: f.kind === "number" ? "number" : "text", step: "any", oninput: (e) => { out[f.key] = f.kind === "number" ? Number(e.target.value) || 0 : e.target.value; } }));
  });
  const d = el("dialog", { onclose: () => d.remove() }, el("form", { onsubmit: (e) => { e.preventDefault(); d.close(); done(out); } },
    el("h2", {}, title), text && el("p.soft", {}, text), controls,
    el("div.row", {}, el("button.main", { type: "submit" }, "Apply"), el("button", { type: "button", onclick: () => d.close() }, "Cancel"), extra.map((b) => el("button", { type: "button", onclick: () => { d.close(); b.run(); } }, b.text)))));
  document.body.append(d);
  d.showModal();
}

export function tabs(root, list, start) {
  const bar = el("div.tabs", { role: "tablist" }), body = el("div.scroll");
  const show = (id) => {
    for (const [k, , node] of list) { node.hidden = k !== id; }
    for (const b of bar.children) b.setAttribute("aria-selected", b.dataset.id === id);
  };
  for (const [id, text, node] of list) {
    const b = el("button", { role: "tab", type: "button", onclick: () => show(id) }, text);
    b.dataset.id = id; bar.append(b); body.append(node);
  }
  root.append(bar, body);
  show(start);
  return show;
}

// Traffic dock.
export class Traffic {
  constructor(root) {
    this.max = 1000; this.follow = true; this.paused = false; this.pick = null; this.entries = [];
    this.strip = el("div.strip", {}, el("span.hint", {}, "Select a frame below to see what each byte means."));
    this.log = el("div.log", { onscroll: () => { this.follow = this.log.scrollTop + this.log.clientHeight > this.log.scrollHeight - 30; } });
    this.count = el("span.soft.num");
    const dock = el("section.face.dock", {},
      el("div.head", {}, el("h2", {}, "Traffic"), this.count, el("span.grow"),
        check("Only problems", false, (on) => { this.only = on; this.redraw(); }),
        check("Pause", false, (on) => { this.paused = on; if (!on) this.redraw(); }),
        el("button", { onclick: () => download("traffic.csv") }, "Export CSV"),
        el("button", { onclick: async () => { await act("clear-traffic"); this.entries = []; this.redraw(); } }, "Clear"),
        el("button.plain", { onclick: (e) => { const s = dock.classList.toggle("small"); e.target.textContent = s ? "Show" : "Hide"; } }, "Hide")),
      el("div.split", {}, this.strip, this.log));
    root.replaceWith(dock);
  }
  line(e) {
    const t = new Date(e.time);
    const time = t.toLocaleTimeString("en-GB") + "." + String(t.getMilliseconds()).padStart(3, "0");
    const d = el("div" + (e.bad ? ".bad" : "") + (e.dir === "note" ? ".note-line" : ""), {},
      el("span.time", {}, time), el("span", {}, { tx: "Sent", rx: "Received", note: "" }[e.dir]), el("span.hex", {}, e.hex), el("span.why", { title: e.note }, e.note));
    if (e.dir !== "note") d.onclick = () => this.select(e, d);
    return d;
  }
  visible(e) { return !this.only || e.bad; }
  add(list, skipped = 0) {
    if (skipped) list = [{ dir: "note", time: list[0]?.time ?? new Date(), hex: "", note: `${skipped} frames not shown here. The export has them.` }, ...list];
    this.entries.push(...list);
    if (this.entries.length > this.max) this.entries.splice(0, this.entries.length - this.max);
    if (this.paused) return;
    this.log.append(...list.filter((e) => this.visible(e)).map((e) => this.line(e)));
    while (this.log.childElementCount > this.max) this.log.firstChild.remove();
    this.done();
  }
  redraw() { this.log.replaceChildren(...this.entries.filter((e) => this.visible(e)).map((e) => this.line(e))); this.follow = true; this.done(); }
  done() { this.count.textContent = this.entries.length ? `${this.entries.length} newest entries` : ""; if (this.follow) this.log.scrollTop = this.log.scrollHeight; }
  async select(e, d) {
    this.log.querySelector("[aria-selected]")?.removeAttribute("aria-selected");
    d.setAttribute("aria-selected", "true");
    const parts = await act("explain", { seq: e.seq });
    if (parts) this.strip.replaceChildren(...parts.map((p) => el("div.block.k-" + p.kind, {}, el("div.hex", {}, p.hex), el("div.is", {}, el("b", {}, p.name), p.meaning))));
  }
}
