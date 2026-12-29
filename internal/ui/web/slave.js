import { $, el, fill, keepTyping, select, field, check, toast, act, call, sentence, state, listen, debounce, download, openFile, format, parse, tableOf, serialFields, ask, tabs, Traffic, NOTATIONS, TABLES, ORDERS, TYPES } from "./common.js";

let S, current;
const traffic = new Traffic($("#traffic"));
const block = () => S.config.blocks.find((b) => b.id === current);
const isBits = (fc) => fc <= 2;

async function pushNow() { try { await call("config", S.config); return true; } catch (e) { toast(sentence(e.message)); return false; } }
const push = debounce(pushNow, 200);

function drawTop() {
  fill($(".top"), el("h1", {}, S.name), el("span.soft", {}, S.version), el("span.grow"),
    el("button", { onclick: () => openFile(async (t) => { if (await act("load", t)) reload(); }) }, "Open"),
    el("button", { onclick: async () => { if (await pushNow()) download("config.json"); } }, "Save"));
}

function drawLink() {
  const c = S.config.connection, st = S.status, off = st.state === "stopped";
  const edit = () => { push(); drawLink(); };
  const kind = c.kind + ":" + c.mode;
  const parts = [
    field("Listen on", select([["serial:rtu", "Serial, RTU"], ["serial:ascii", "Serial, ASCII"], ["tcp:tcp", "Network, Modbus TCP"], ["tcp:rtu", "Network, RTU over TCP"], ["tcp:ascii", "Network, ASCII over TCP"]], kind, (v) => {
      [c.kind, c.mode] = v.split(":");
      if (c.kind === "serial") { c.serial.dataBits = c.mode === "ascii" ? 7 : 8; c.serial.parity = c.mode === "ascii" ? "even" : "none"; }
      edit();
    })),
    ...(c.kind === "serial" ? serialFields(c.serial, S.ports, edit, async () => { const p = await act("ports"); if (p) { S.ports = p; drawLink(); toast(p.length ? "Serial ports found: " + p.map((x) => x.label).join(", ") : "No serial ports found. Check that the adapter is plugged in and its driver is installed."); } })
      : [field("Port", el("input.w60", { value: c.port, inputMode: "numeric", onchange: (e) => { c.port = Number(e.target.value); push(); } })),
        field("Reachable from", select([["", "The whole network"], ["127.0.0.1", "This computer only"]], c.host, (v) => { c.host = v; push(); }))]),
  ];
  const lamp = { running: "ok", starting: "warn" }[st.state] || (st.message ? "bad" : "");
  const who = st.clients?.length ? `, ${st.clients.length} connected` : "";
  fill($(".link"), el("fieldset", { disabled: !off, style: "display:contents" }, parts),
    field("Answers as unit", el("input.w90", { value: S.config.units, placeholder: "all", title: "A number, a list such as 1, 5-10, or all", onchange: (e) => { S.config.units = e.target.value.trim(); push(); } })),
    c.mode !== "tcp" && el("button", { type: "button", onclick: () => ask("Connection options", "", [{ key: "wide", label: "Two-byte unit IDs (up to 65535)", kind: "check" }, { key: "echo", label: "Ignore echo of sent bytes", kind: "check" }], c, (v) => { Object.assign(c, v); push(); }), disabled: !off }, "More"),
    off ? el("button.main", { type: "submit" }, "Start slave") : el("button", { type: "button", onclick: () => act("stop") }, "Stop slave"),
    el("div.state", { role: "status", title: (st.clients || []).join("\n") }, el("span.lamp" + (lamp ? "." + lamp : "")), el("span", {}, st.state === "running" ? `Running on ${st.message}${who}` : st.message ? sentence(st.message) : "Stopped")));
}
$(".link").onsubmit = async (e) => { e.preventDefault(); document.activeElement?.blur(); if (await pushNow()) act("start"); };

// ---- Blocks -----------------------------------------------------------------
function drawBlocks() {
  fill($("#blocks"), el("div.head", {}, el("h2", {}, "Data blocks")),
    el("div.scroll", {}, el("ul.list", { role: "listbox", "aria-label": "Data blocks" }, S.config.blocks.map((b) => {
      const li = el("li", { role: "option", tabIndex: 0, onclick: () => pick(b.id), onkeydown: (e) => { if (e.target === li && (e.key === "Enter" || e.key === " ")) { e.preventDefault(); pick(b.id); } } },
        el("input", { type: "checkbox", checked: b.enabled, title: "Block exists in the device", onclick: (e) => e.stopPropagation(), onchange: (e) => { b.enabled = e.target.checked; push(); } }),
        el("span"), el("b", {}, b.name || "Unnamed block"), el("small", {}, `${TABLES[b.fc - 1][1]}, from ${b.address}`));
      li.setAttribute("aria-selected", b.id === current);
      return li;
    }))),
    el("div.head", { style: "border-top:1px solid var(--line);border-bottom:0" }, el("button", { onclick: add }, "Add block"), block() && el("button", { onclick: remove }, "Remove")));
}
function add() {
  const id = "b" + Date.now().toString(36), n = S.config.notation;
  const used = S.config.blocks.filter((b) => b.fc === 3).map((b) => (parse(b.address, n, 3) ?? 0) + (S.cells[b.id]?.length || b.items.length) * 4);
  S.config.blocks.push({ id, name: "New block", enabled: true, fc: 3, address: format(used.length ? Math.ceil(Math.max(...used) / 100) * 100 : 0, n, 3), units: "", reg32: false, order: "ABCD", type: "u16", readOnly: false, items: Array.from({ length: 10 }, () => ({ value: "0" })) });
  S.cells[id] = [];
  push(); pick(id);
}
function remove() {
  const i = S.config.blocks.findIndex((b) => b.id === current);
  S.config.blocks.splice(i, 1);
  push(); pick(S.config.blocks[Math.max(0, i - 1)]?.id);
}
function pick(id) { current = id; drawBlocks(); drawBlock(); }

function drawBlock() {
  const b = block(), root = $("#data");
  if (!b) { fill(root, el("p.empty", {}, "A block is a run of coils or registers that masters can read. Add one to begin.")); return; }
  const bits = isBits(b.fc), n = S.config.notation, inputOnly = b.fc === 2 || b.fc === 4;
  const set = (k, num) => (v) => { b[k] = num ? Number(v) : v; push(); drawBlocks(); };
  const start = parse(b.address, n, b.fc);
  const form = el("form.row", { style: "padding:8px 10px", onsubmit: (e) => { e.preventDefault(); document.activeElement?.blur(); } },
    field("Name", el("input.w150", { value: b.name, onchange: (e) => set("name")(e.target.value) })),
    field("Table", select(TABLES, b.fc, (v) => { const a = parse(b.address, n, b.fc); const was = isBits(b.fc); b.fc = Number(v); if (a !== null) b.address = format(a, n, b.fc); if (was !== isBits(b.fc)) { b.type = was ? "u16" : "bit"; b.items.forEach((i) => { delete i.type; delete i.signal; }); } push(); drawBlocks(); drawBlock(); })),
    field("Start", el("input.w90" + (start === null ? ".invalid" : ""), { value: b.address, onchange: (e) => { b.address = e.target.value.trim(); const fc = n === "modicon" && tableOf(b.address); if (fc && isBits(fc) === bits) b.fc = fc; push(); drawBlocks(); drawBlock(); } })),
    field("Addresses as", select(NOTATIONS, n, (v) => { for (const q of S.config.blocks) { const a = parse(q.address, n, q.fc); if (a !== null) q.address = format(a, v, q.fc); } S.config.notation = v; push(); drawBlocks(); drawBlock(); })),
    field("Values", el("input.w60", { value: b.items.length, inputMode: "numeric", onchange: (e) => {
      const k = Math.max(1, Math.min(10000, Number(e.target.value) || 1));
      b.items.length = Math.min(b.items.length, k);
      while (b.items.length < k) b.items.push({ value: "0" });
      push(); drawBlock();
    } })),
    !bits && field("Type", select(TYPES, b.type, (v) => { b.type = v; push(); drawBlock(); })),
    !bits && b.type === "text" && field("Characters", el("input.w60", { value: b.chars || 2, inputMode: "numeric", onchange: (e) => set("chars", true)(e.target.value) })),
    !bits && field("Byte order", select(ORDERS, b.order, set("order"))),
    field("Only for units", el("input.w60", { value: b.units, placeholder: "all", onchange: (e) => set("units")(e.target.value.trim()) })),
    !bits && check("32-bit registers", b.reg32, (on) => { b.reg32 = on; if (on && ["u16", "i16"].includes(b.type)) b.type = "f32"; push(); drawBlock(); }, { title: "Enron Modbus: every register holds 4 bytes" }),
    !inputOnly && check("Read only", b.readOnly, set("readOnly")));
  fill(root, form, el("div.scroll", { id: "values" }));
  drawCells(true);
}

const SIGNALS = [["", "Fixed"], ["noise", "Noise"], ["ramp", "Ramp"], ["sine", "Sine wave"], ["random", "Random"], ["counter", "Counter"], ["toggle", "Toggle"]];
const signalName = (g) => (SIGNALS.find((s) => s[0] === (g?.kind || "")) || SIGNALS[0])[1];

function drawCells(rebuild) {
  const b = block(), box = $("#values"), cells = b && S.cells[b.id];
  if (!box || !cells) return;
  const bits = isBits(b.fc);
  const shape = b.id + cells.map((c) => c.address + c.type).join() + JSON.stringify(b.items.map((i) => [i.type, i.signal]));
  if (rebuild || box.shape !== shape) {
    box.rows = cells.slice(0, b.items.length).map((c, i) => {
      const it = b.items[i];
      const value = el("input", { "aria-label": "Value at " + c.address, onchange: async (e) => { if ((await act("value", { block: b.id, item: i, value: e.target.value })) === undefined) e.target.value = S.cells[b.id][i].value; e.target.blur(); }, onkeydown: (e) => { if (e.key === "Escape") { e.target.value = S.cells[b.id][i].value; e.target.blur(); } } });
      const vcell = el("td.v", {}, value), hex = bits ? null : el("td.h");
      const tr = el("tr", {}, el("td.a", {}, c.address),
        el("td", {}, el("input", { value: it.name || "", placeholder: "Add a name", "aria-label": "Name of " + c.address, onchange: (e) => { it.name = e.target.value.trim(); push(); } })),
        !bits && el("td", {}, select([["", "As block"], ...TYPES], it.type || "", (v) => { it.type = v; push(); }, { "aria-label": "Type of " + c.address })),
        vcell, hex, el("td", {}, el("button.plain", { onclick: () => signal(b, i, bits) }, signalName(it.signal))));
      return { tr, value, vcell, hex };
    });
    keepTyping(box, () => box.replaceChildren(el("table", {}, el("thead", {}, el("tr", {}, ["Address", "Name", ...(bits ? [] : ["Type"]), "Value", ...(bits ? [] : ["Bytes"]), "Signal"].map((h) => el("th", {}, h)))), el("tbody", {}, box.rows.map((r) => r.tr)))));
    box.shape = shape;
  }
  box.rows.forEach((r, i) => {
    const c = cells[i];
    if (document.activeElement !== r.value && r.value.value !== c.value) {
      if (r.seen && !b.items[i].signal) { r.vcell.classList.remove("changed"); void r.vcell.offsetWidth; r.vcell.classList.add("changed"); }
      r.value.value = c.value;
    }
    r.seen = true;
    if (r.hex) { r.hex.textContent = c.hex; r.hex.title = c.hex; }
  });
}
function signal(b, i, bits) {
  const it = b.items[i], g = it.signal || {};
  const kinds = bits ? SIGNALS.filter((s) => ["", "toggle", "random"].includes(s[0])) : SIGNALS;
  const apply = (v, all) => { for (const t of all ? b.items : [it]) { if (v.kind) t.signal = { ...v }; else delete t.signal; } push(); drawCells(true); };
  let last = null;
  ask(`Signal at ${S.cells[b.id][i].address}`, bits ? "Toggle is on for half of each period. Random picks a new state each period." : "Noise varies around the entered value. The other signals run between low and high. A counter takes one step each period.", [
    { key: "kind", label: "Signal", kind: "select", options: kinds },
    ...(bits ? [] : [{ key: "min", label: "Low", kind: "number" }, { key: "max", label: "High", kind: "number" }, { key: "pct", label: "Noise, plus or minus (%)", kind: "number" }]),
    { key: "period", label: "Period (seconds)", kind: "number" },
    { key: "all", label: "Use for every value in this block", kind: "check" },
  ], { kind: g.kind || "", min: g.min ?? 0, max: g.max ?? 100, pct: g.pct ?? 5, period: g.period ?? 10, all: false }, ({ all, ...v }) => { last = v; apply(v, all); });
}

// ---- Side panel -------------------------------------------------------------
const reqBox = el("div.pad"), faultBox = el("div.pad"), idBox = el("div.pad");
function drawActivity() {
  const r = S.last, c = S.count;
  fill(reqBox, 
    r ? el("div.pad", { style: "padding:0" }, el("h3", {}, r.summary), el("p.soft", {}, "Received at " + new Date(r.time).toLocaleTimeString()), r.checks.map((k) => el("div.check", {}, el("span.lamp." + (k.ok ? "ok" : "bad")), k.name + (k.ok ? "" : ": no"))), el("p", {}, el("b", {}, sentence(r.result))))
      : el("p.soft", {}, "No request yet. Start the slave, then read it from a master. Each request is checked here step by step."),
    el("h3", {}, "Since the last reset"),
    el("dl", {}, [["Requests for us", c.requests], ["Answered", c.answered], ["Refused", c.exceptions], ["For other units", c.otherUnits], ["Unreadable", c.damaged], ["Deliberate faults", c.faults]].flatMap(([a, b]) => [el("dt", {}, a), el("dd", {}, String(b))])),
    el("div.row", {}, el("button", { onclick: () => act("reset-stats") }, "Reset counters")));
}
function drawFaults() {
  const f = S.config.faults;
  const num = (k, label) => field(label, el("input.w60", { value: f[k], inputMode: "numeric", onchange: (e) => { f[k] = Math.max(0, Number(e.target.value) || 0); push(); } }));
  fill(faultBox, el("p.soft", {}, "Make the slave misbehave on purpose, to see how a master copes."),
    check("Faults are on", f.on, (on) => { f.on = on; push(); drawFaults(); }),
    f.on ? el("div.note.warn", {}, "This slave is misbehaving on purpose.") : "",
    el("div.row", {}, num("delayMs", "Delay (ms)"), num("jitterMs", "Random extra (ms)")),
    el("h3", {}, "Chance per request (%)"),
    el("div.row", {}, num("drop", "No reply"), num("damage", "Damaged reply"), num("exception", "Refusal")),
    field("Refuse with", select([[1, "1, illegal function"], [2, "2, illegal data address"], [3, "3, illegal data value"], [4, "4, device failure"], [5, "5, acknowledge"], [6, "6, device busy"], [10, "10, gateway path unavailable"], [11, "11, gateway target silent"]], f.code || 6, (v) => { f.code = Number(v); push(); })));
}
function drawIdentity() {
  const d = S.config.identity;
  const t = (k, label) => field(label, el("input.full", { value: d[k], maxLength: 60, onchange: (e) => { d[k] = e.target.value; push(); } }));
  fill(idBox, el("p.soft", {}, "What the slave reports when a master asks for its identity (functions 43 and 17)."), t("vendor", "Vendor"), t("product", "Product"), t("revision", "Revision"));
}

function onmsg(m) {
  for (const [k, v] of Object.entries(m.topics || {})) {
    if (k === "status") { S.status = v; drawLink(); }
    else if (k === "activity") { S.last = v.last; S.count = v.count; drawActivity(); }
    else if (k.startsWith("block:")) { S.cells[v.id] = v.cells; if (v.id === current) drawCells(); }
  }
  if (m.traffic?.length) traffic.add(m.traffic, m.skipped);
}
async function reload() {
  S = await state();
  document.title = S.name;
  if (!block()) current = S.config.blocks[0]?.id;
  drawTop(); drawLink(); drawBlocks(); drawBlock(); drawActivity(); drawFaults(); drawIdentity();
  traffic.entries = S.traffic; traffic.redraw();
}
tabs($("#side"), [["req", "Last request", reqBox], ["faults", "Faults", faultBox], ["id", "Identity", idBox]], "req");
await reload();
listen(onmsg, reload);
