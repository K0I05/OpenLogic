import { $, el, fill, keepTyping, options, select, field, check, toast, act, call, sentence, state, listen, debounce, download, saveText, openFile, format, parse, tableOf, serialFields, ask, tabs, Traffic, NOTATIONS, TABLES, ORDERS, TYPES } from "./common.js";

let S; // state from the program: config, status, results, ports
let current; // selected poll ID
const history = new Map(); // "poll/key" -> [{t, v}] for charted values
const charted = new Set();
const traffic = new Traffic($("#traffic"));
const poll = () => S.config.polls.find((p) => p.id === current);
const isList = (p) => p?.kind === "list";
const isBits = (fc) => fc === 1 || fc === 2 || fc === 5 || fc === 15;

const push = debounce(async () => {
  try { await call("config", S.config); $("#problem")?.remove(); } catch (e) { toast(sentence(e.message)); }
}, 200);
async function pushNow() { try { await call("config", S.config); return true; } catch (e) { toast(sentence(e.message)); return false; } }

// ---- Connection -------------------------------------------------------------
function drawTop() {
  const st = S.status;
  fill($(".top"), 
    el("h1", {}, S.name), el("span.soft", {}, S.version), el("span.grow"),
    check("Allow writes", st.unlock, (on) => act("unlock", { on }), { className: "c lock" + (st.unlock ? " open" : ""), title: "Writing changes values in the real device. It is off each time the program starts." }),
    el("button", { onclick: async () => { const on = !S.status.logDir; const dir = await act(on ? "start-log" : "stop-log"); if (on && dir) toast("Logging values to " + dir); } }, st.logDir ? "Stop logging" : "Log values to CSV"),
    el("button", { onclick: () => openFile(async (t) => { if (await act("load", t)) reload(); }) }, "Open"),
    el("button", { onclick: async () => { if (await pushNow()) download("config.json"); } }, "Save"),
  );
}

function drawLink() {
  const c = S.config.connection, st = S.status, off = st.state === "disconnected";
  const set = (k, num) => (v) => { c[k] = num ? Number(v) : v; push(); };
  const input = (k, cls, num) => el("input." + cls, { value: c[k], inputMode: num ? "numeric" : "text", onchange: (e) => set(k, num)(num ? e.target.value : e.target.value.trim()) });
  const parts = c.kind === "serial"
    ? [field("Framing", select([["rtu", "RTU"], ["ascii", "ASCII"]], c.mode, framing)),
      ...serialFields(c.serial, S.ports, () => { push(); drawLink(); }, refreshPorts)]
    : [field("Framing", select([["tcp", "Modbus TCP"], ["rtu", "RTU over TCP"], ["ascii", "ASCII over TCP"]], c.mode, framing)),
      field("IP address or host name", input("host", "w150")), field("Port", input("port", "w60", true))];
  function framing(v) {
    c.mode = v;
    if (c.kind === "serial") { c.serial.dataBits = v === "ascii" ? 7 : 8; c.serial.parity = v === "ascii" ? "even" : "none"; }
    push(); drawLink();
  }
  const box = el("fieldset", { disabled: !off, style: "display:contents" }, parts);
  const lamp = { connected: "ok", connecting: "warn" }[st.state] || (st.message ? "bad" : "");
  fill($(".link"), box, field("Timeout (ms)", input("timeoutMs", "w60", true)),
    el("button", { type: "button", onclick: advanced }, "More"),
    off ? el("button.main", { type: "submit" }, "Connect") : el("button", { type: "button", onclick: () => act("disconnect") }, "Disconnect"),
    el("div.state", { role: "status" }, el("span.lamp" + (lamp ? "." + lamp : "")), el("span", {}, st.state === "connected" ? "Connected to " + st.message : st.message ? sentence(st.message) : "Not connected")));
}
$(".link").onsubmit = async (e) => { e.preventDefault(); document.activeElement?.blur(); if (await pushNow()) act("connect"); };

async function refreshPorts() {
  const p = await act("ports");
  if (p) { S.ports = p; drawLink(); toast(p.length ? "Serial ports found: " + p.map((x) => x.label).join(", ") : "No serial ports found. Check that the adapter is plugged in and its driver is installed."); }
}

function advanced() {
  const c = S.config.connection;
  const f = [
    { key: "retries", label: "Retries after a failed read", kind: "number" },
    { key: "gapMs", label: "Pause between requests (ms)", kind: "number" },
    { key: "reconnect", label: "Reconnect automatically", kind: "check" },
  ];
  if (c.mode !== "tcp") f.push({ key: "wide", label: "Two-byte unit IDs (up to 65535)", kind: "check" }, { key: "echo", label: "Remove echo of sent bytes", kind: "check" });
  ask("Connection options", "", f, c, (v) => { Object.assign(c, v); push(); });
}

// ---- Poll list --------------------------------------------------------------
function lampFor(r) { return !r?.outcome ? "" : r.outcome === "ok" ? "ok" : r.outcome === "exception" ? "warn" : "bad"; }
function drawPolls() {
  const st = S.status;
  const list = el("ul.list", { role: "listbox", "aria-label": "Polls" }, S.config.polls.map((p) => {
    const r = S.results[p.id];
    const item = el("li", { role: "option", tabIndex: 0, onclick: () => pick(p.id), onkeydown: (e) => { if (e.target === item && (e.key === "Enter" || e.key === " ")) { e.preventDefault(); pick(p.id); } } },
      el("input", { type: "checkbox", checked: p.enabled, title: "Include in repeated polling", onclick: (e) => e.stopPropagation(), onchange: (e) => { p.enabled = e.target.checked; push(); } }),
      el("span.lamp" + (lampFor(r) ? "." + lampFor(r) : "")), el("b", {}, p.name || "Unnamed poll"),
      el("small", {}, r?.outcome ? (r.outcome === "ok" ? `${r.ms.toFixed(1)} ms, ${r.stats.ok} of ${r.stats.sent} answered` : sentence(r.message)) : isList(p) ? `Unit ${p.unit}, ${p.registers.length} registers` : `Unit ${p.unit}, from ${p.address}`));
    item.setAttribute("aria-selected", p.id === current);
    return item;
  }));
  fill($("#polls"), 
    el("div.head", {}, el("h2", {}, "Polls"), el("span.grow"),
      el("button" + (st.polling ? "" : ".main"), { disabled: !S.config.polls.length, onclick: async () => { if (!st.polling && !(await pushNow())) return; act("polling", { on: !st.polling }); } }, st.polling ? "Stop polling" : "Start polling")),
    el("div.scroll", {}, list),
    el("div.head", { style: "border-top:1px solid var(--line);border-bottom:0" }, el("button", { onclick: () => addPoll(), title: "Reads one range of registers or coils" }, "Add poll"), el("button", { onclick: () => addList(), title: "Reads registers that you choose and label" }, "Add register list"), el("button", { onclick: openList, title: "Opens a register list saved as a CSV file" }, "Open list"), poll() && el("button", { onclick: () => addPoll(poll()) }, "Duplicate"), poll() && el("button", { onclick: removePoll }, "Remove")));
}
function addPoll(from = {}) {
  const n = S.config.notation, id = "p" + Date.now().toString(36);
  const base = { unit: 1, fc: 3, address: format(0, n, 3), count: 10, reg32: false, order: "ABCD", type: "u16", intervalMs: 1000, enabled: true, name: "New poll" };
  const p = { ...base, ...structuredClone(from), id };
  if (from.id) p.name = from.name + " copy";
  S.config.polls.push(p);
  push(); pick(id);
  return p;
}
function removePoll() {
  const i = S.config.polls.findIndex((p) => p.id === current);
  const [gone] = S.config.polls.splice(i, 1);
  for (const k of [...charted]) if (k.startsWith(gone.id + "/")) { charted.delete(k); history.delete(k); }
  delete S.results[gone.id];
  push(); pick(S.config.polls[Math.max(0, i - 1)]?.id);
  drawTrends();
}
function pick(id) { current = id; drawPolls(); drawData(); }

// ---- Selected poll ----------------------------------------------------------
function drawData() {
  const root = $("#data"), p = poll();
  if (!p) { fill(root, el("p.empty", {}, "A poll reads a range of coils or registers. A register list reads the registers you choose, each with its own label. Add one to begin.")); return; }
  if (isList(p)) { drawList(root, p); return; }
  const bits = isBits(p.fc), n = S.config.notation;
  const set = (k, num, redraw) => (v) => { p[k] = num ? Number(v) : v; push(); if (redraw) drawData(); drawPolls(); };
  const start = parse(p.address, n, p.fc);
  const special = p.reg32 && (start === 32 || (start >= 701 && start <= 799));
  const addr = el("input.w90" + (start === null ? ".invalid" : ""), { value: p.address, onchange: (e) => {
    p.address = e.target.value.trim();
    const fc = n === "modicon" && tableOf(p.address);
    if (fc) p.fc = fc; // 30001 means input registers, and so on
    push(); drawData(); drawPolls();
  } });
  const form = el("form.row", { style: "padding:8px 10px", onsubmit: async (e) => { e.preventDefault(); document.activeElement?.blur(); if (await pushNow()) act("send", { id: p.id }); } },
    field("Name", el("input.w150", { value: p.name, onchange: (e) => set("name")(e.target.value) })),
    field("Unit ID", el("input.w40", { value: p.unit, inputMode: "numeric", onchange: (e) => set("unit", true)(e.target.value) })),
    field("Table", select(TABLES, p.fc, (v) => { const a = parse(p.address, n, p.fc); p.fc = Number(v); if (a !== null) p.address = format(a, n, p.fc); push(); drawData(); drawPolls(); })),
    field("Start", addr),
    notationField(),
    field(special && start !== 32 ? "Record" : "Count", el("input.w60", { value: p.count, inputMode: "numeric", onchange: (e) => set("count", true)(e.target.value) })),
    !bits && field("Show as", select(p.reg32 ? [...TYPES, ["event", "Enron event"]] : TYPES, p.type, set("type", false, true))),
    !bits && p.type === "text" && field("Characters", el("input.w60", { value: p.chars || 2, inputMode: "numeric", onchange: (e) => set("chars", true)(e.target.value) })),
    !bits && field("Byte order", select(ORDERS, p.order, set("order"))),
    field("Repeat (ms)", el("input.w60", { value: p.intervalMs, inputMode: "numeric", onchange: (e) => set("intervalMs", true)(e.target.value) })),
    !bits && check("32-bit registers", p.reg32, (on) => { p.reg32 = on; if (on && p.type === "u16") p.type = "f32"; push(); drawData(); }, { title: "Enron Modbus: every register holds 4 bytes" }),
    el("button.main", { type: "submit" }, "Read once"),
    !special && el("button", { type: "button", title: "Makes a register list from this range. If some registers have names, only those are used.", onclick: () => listFrom(p) }, "Make register list"));
  fill(root, form, el("div", { id: "outcome" }), el("div.scroll", { id: "values" }));
  drawResult(true);
}

function notationField() {
  const n = S.config.notation;
  return field("Addresses as", select(NOTATIONS, n, (v) => {
    for (const q of S.config.polls.flatMap((p) => [p, ...(p.registers || [])])) { const a = parse(q.address, n, q.fc); if (a !== null) q.address = format(a, v, q.fc); }
    const w = parse(W.address, n, W.fc);
    if (w !== null) W.address = format(w, v, W.fc);
    S.config.notation = v; drawWrite(); push(); drawData(); drawPolls();
  }));
}

function drawResult(rebuild) {
  const p = poll(), r = p && S.results[p.id], out = $("#outcome"), box = $("#values");
  if (!out) return;
  if (r && r.outcome && r.outcome !== "ok") {
    out.replaceChildren(el("div.note." + (lampFor(r) || "warn"), {}, el("b", {}, sentence(r.message)), r.hints?.length ? el("ul", {}, r.hints.map((h) => el("li", {}, h))) : null,
      r.rows?.length && !isList(p) ? el("p.soft", {}, "The values below are from " + new Date(r.rowsTime).toLocaleTimeString() + ".") : null));
  } else out.replaceChildren();
  if (isList(p)) { listValues(p, r); return; }
  const rows = r?.rows || [];
  if (!rows.length) { box.replaceChildren(el("p.empty", {}, r?.outcome === "ok" ? "The device answered with no data." : S.status.state === "connected" ? "Press \"Read once\", or start polling, to see values here." : "Connect, then read this poll to see values here.")); box.rows = null; return; }
  const shape = p.id + rows.map((x) => x.key + x.type + x.address + x.unit + (x.error ? "!" : "")).join();
  if (rebuild || box.shape !== shape || !box.rows) {
    const bits = isBits(p.fc);
    box.rows = rows.map((x) => rowFor(p, x, bits));
    keepTyping(box, () => box.replaceChildren(el("table", {}, el("thead", {}, el("tr", {}, ["Address", "Name", ...(bits ? [] : ["Type"]), "Value", ...(bits ? [] : ["Unit", "Bytes"]), "Chart", ""].map((h) => el("th", {}, h)))), el("tbody", {}, box.rows.map((x) => x.tr)))));
    box.shape = shape;
  }
  rows.forEach((x, i) => {
    const o = box.rows[i], v = x.error ? sentence(x.error) : x.value;
    if (o.value.textContent !== v) {
      if (o.seen) { o.value.classList.remove("changed"); void o.value.offsetWidth; o.value.classList.add("changed"); }
      o.value.textContent = v;
    }
    o.seen = true;
    if (o.hex && o.hex.textContent !== x.hex) { o.hex.textContent = x.hex; o.hex.title = x.hex; }
  });
}

function setField(p, key, v) {
  p.fields = p.fields || {};
  const f = { ...p.fields[key], ...v };
  for (const k of Object.keys(f)) if (f[k] === "" || f[k] === 0 || f[k] === undefined || (k === "scale" && f[k] === 1)) delete f[k];
  if (Object.keys(f).length) p.fields[key] = f; else delete p.fields[key];
  push();
}

function rowFor(p, x, bits) {
  const id = p.id + "/" + x.key, f = p.fields?.[x.key] || {};
  const value = el("td.v"), hex = bits ? null : el("td.h");
  const writable = p.fc === 1 || p.fc === 3;
  const tr = el("tr", {}, el("td.a", {}, x.address),
    el("td", {}, el("input", { value: f.name || "", placeholder: "Add a name", "aria-label": "Name of " + x.address, onchange: (e) => setField(p, x.key, { name: e.target.value.trim() }) })),
    !bits && el("td", {}, select([["", "As poll"], ...TYPES, ...(p.reg32 ? [["event", "Enron event"]] : [])], f.type || "", (v) => setField(p, x.key, { type: v }), { "aria-label": "Type of " + x.address })),
    value, !bits && el("td", {}, x.unit), hex,
    el("td", {}, chartBoxFor(id, x.address, x.num === null && !["u16", "i16", "f32", "bit"].includes(x.type))),
    el("td", { style: "white-space:nowrap" }, !bits && el("button.plain", { onclick: () => scaleDialog(p, x) }, "Scale"),
      writable && el("button.plain", { onclick: () => prefill(p, x, value.textContent) }, "Write")));
  return { tr, value, hex, seen: false };
}
function chartBoxFor(id, name, disabled) {
  return el("input", { type: "checkbox", checked: charted.has(id), disabled, "aria-label": "Chart " + name, onchange: (e) => {
    if (e.target.checked) { if (charted.size >= 6) { e.target.checked = false; toast("The chart shows up to 6 values. Remove one first."); return; } charted.add(id); history.set(id, history.get(id) || []); showTab("chart"); } else { charted.delete(id); history.delete(id); }
    drawTrends();
  } });
}
function scaleDialog(p, x) {
  const f = p.fields?.[x.key] || {};
  ask(`Register ${x.address}`, "The shown value is the raw value times the factor, plus the offset.", [
    { key: "scale", label: "Factor", kind: "number" }, { key: "offset", label: "Offset", kind: "number" }, { key: "unit", label: "Unit, such as °C or kPa" },
    ...((f.type || p.type) === "text" ? [{ key: "chars", label: "Characters", kind: "number" }] : []),
  ], { scale: f.scale || 1, offset: f.offset || 0, unit: f.unit || "", chars: f.chars || p.chars || 2 }, (v) => setField(p, x.key, v));
}

// ---- Register lists ---------------------------------------------------------
const SHORT_TABLES = [[3, "Holding"], [4, "Input"], [1, "Coil"], [2, "Discrete"]];
const SIZES = { u32: 4, i32: 4, f32: 4, hex32: 4, bcd32: 4, u64: 8, i64: 8, f64: 8 };
const sizeOf = (p, r) => (isBits(r.fc) ? 1 : Math.ceil((r.type === "text" ? r.chars || 2 : SIZES[r.type] || 2) / (p.reg32 ? 4 : 2)));
let lastID = 0;
const newID = () => "r" + Date.now().toString(36) + (lastID++).toString(36);

function addList(from = {}) {
  const p = addPoll({ kind: "list", name: "Register list", registers: [], ...from });
  if (!p.registers.length) addRegister(p);
}
function openList() {
  openFile(async (text, file) => {
    const p = await act("import-list", { text });
    if (p) addList({ ...p, name: file.replace(/\.[^.]*$/, "") });
  }, ".csv,text/csv");
}
async function saveList(p) {
  if (!(await pushNow())) return;
  const text = await act("export-list", { id: p.id });
  if (text) saveText((p.name.replace(/[<>:"/\\|?*]/g, "_").trim() || "registers") + ".csv", text);
}
function listFrom(p) {
  const bits = isBits(p.fc), n = S.config.notation, start = parse(p.address, n, p.fc);
  if (start === null) { toast("Correct the start address first."); return; }
  const all = [];
  for (let off = 0; off < p.count;) {
    const f = p.fields?.[bits ? off : off * (p.reg32 ? 2 : 1)] || {};
    const r = { id: newID(), label: f.name || "", fc: p.fc, address: format(start + off, n, p.fc), type: f.type || p.type, chars: f.type ? f.chars : p.chars, order: p.order, scale: f.scale, offset: f.offset, unit: f.unit };
    all.push(r);
    off += sizeOf(p, r);
  }
  const named = all.filter((r) => r.label);
  addList({ name: p.name + " list", unit: p.unit, reg32: p.reg32, intervalMs: p.intervalMs, registers: named.length ? named : all });
}
function addRegister(p) {
  const last = p.registers.at(-1), n = S.config.notation;
  const r = { id: newID(), label: "", fc: 3, address: format(0, n, 3), type: p.reg32 ? "f32" : "u16", order: "ABCD" };
  if (last) {
    const a = parse(last.address, n, last.fc);
    Object.assign(r, { fc: last.fc, type: last.type, order: last.order, chars: last.chars });
    r.address = format(a === null ? 0 : Math.min(a + sizeOf(p, last), 65535), n, r.fc);
  }
  p.registers.push(r);
  push(); drawData(); drawPolls();
  $("#values tbody tr:last-child input")?.focus();
}

function drawList(root, p) {
  const set = (k, num) => (e) => { p[k] = num ? Number(e.target.value) : e.target.value; push(); drawPolls(); };
  const form = el("form.row", { style: "padding:8px 10px", onsubmit: async (e) => { e.preventDefault(); document.activeElement?.blur(); if (await pushNow()) act("send", { id: p.id }); } },
    field("List name", el("input.w150", { value: p.name, onchange: set("name") })),
    field("Unit ID", el("input.w40", { value: p.unit, inputMode: "numeric", onchange: set("unit", true) })),
    notationField(),
    field("Repeat (ms)", el("input.w60", { value: p.intervalMs, inputMode: "numeric", onchange: set("intervalMs", true) })),
    check("32-bit registers", p.reg32, (on) => { p.reg32 = on; if (on) for (const r of p.registers) if (!SIZES[r.type] && r.type !== "text") r.type = "f32"; push(); drawData(); }, { title: "Enron Modbus: every register holds 4 bytes" }),
    el("button.main", { type: "submit" }, "Read once"),
    el("button", { type: "button", onclick: () => addRegister(p) }, "Add register"),
    el("button", { type: "button", title: "Saves the labels and settings to a CSV file, which a spreadsheet can edit", onclick: () => saveList(p) }, "Save list"));
  const box = el("div.scroll", { id: "values" });
  fill(root, form, el("div", { id: "outcome" }), box);
  box.rows = new Map(p.registers.map((r) => [r.id, registerRow(p, r)]));
  fill(box, p.registers.length
    ? el("table.registers", {}, el("thead", {}, el("tr", {}, ["Label", "Table", "Address", "Type", "Value", "Unit", "Chart", ""].map((h) => el("th", {}, h)))), el("tbody", {}, [...box.rows.values()].map((x) => x.tr)))
    : el("p.empty", {}, "This list has no registers. Press \"Add register\" to begin."));
  drawResult();
}

function registerRow(p, r) {
  const n = S.config.notation, bits = isBits(r.fc), id = p.id + "/" + r.id;
  const name = () => r.label || r.address;
  const set = (v) => { Object.assign(r, v); push(); };
  const value = el("td.v");
  const ok = parse(r.address, n, r.fc) !== null;
  const tr = el("tr", {},
    el("td", {}, el("input", { value: r.label, placeholder: "Add a label", "aria-label": "Label of " + r.address, onchange: (e) => set({ label: e.target.value.trim() }) })),
    el("td", {}, select(SHORT_TABLES, r.fc, (v) => {
      const a = parse(r.address, n, r.fc), fc = Number(v);
      set({ fc, address: a === null ? r.address : format(a, n, fc), type: isBits(fc) ? "bit" : r.type === "bit" ? (p.reg32 ? "f32" : "u16") : r.type }); drawData();
    }, { "aria-label": "Table of " + name() })),
    el("td.a", {}, el("input" + (ok ? "" : ".invalid"), { value: r.address, "aria-label": "Address of " + name(), onchange: (e) => {
      const address = e.target.value.trim(), fc = (n === "modicon" && tableOf(address)) || r.fc;
      set({ address, fc, type: isBits(fc) ? "bit" : r.type === "bit" ? "u16" : r.type }); drawData();
    } })),
    el("td", {}, bits ? "Bit" : select(TYPES, r.type, (v) => set({ type: v }), { "aria-label": "Type of " + name() })),
    value,
    el("td", {}, el("input.unit", { value: r.unit || "", "aria-label": "Unit of " + name(), onchange: (e) => set({ unit: e.target.value.trim() }) })),
    el("td", {}, chartBoxFor(id, name(), false)),
    el("td", { style: "white-space:nowrap" }, !bits && el("button.plain", { onclick: () => registerDialog(r, set) }, "Scale"),
      (r.fc === 1 || r.fc === 3) && el("button.plain", { onclick: () => {
        const x = S.results[p.id]?.rows?.find((q) => q.key === r.id);
        prefill({ unit: p.unit, fc: r.fc, reg32: p.reg32, order: r.order, fields: { [r.id]: r } }, { key: r.id, address: r.address, type: r.type, hex: x?.hex || Array((r.chars || 2) + ((r.chars || 2) % 2)).fill("00").join(" ") }, x?.value || "");
      } }, "Write"),
      el("button.plain", { title: "Remove this register", "aria-label": "Remove " + name(), onclick: () => {
        p.registers.splice(p.registers.indexOf(r), 1); charted.delete(id); history.delete(id); push(); drawData(); drawPolls(); drawTrends();
      } }, "✕")));
  return { tr, value };
}
function registerDialog(r, set) {
  ask(r.label || `Register ${r.address}`, "The shown value is the raw value times the factor, plus the offset.", [
    { key: "scale", label: "Factor", kind: "number" }, { key: "offset", label: "Offset", kind: "number" }, { key: "order", label: "Byte order", kind: "select", options: ORDERS },
    ...(r.type === "text" ? [{ key: "chars", label: "Characters", kind: "number" }] : []),
  ], { scale: r.scale || 1, offset: r.offset || 0, order: r.order, chars: r.chars || 2 }, set);
}
function listValues(p, r) {
  const box = $("#values");
  for (const x of r?.rows || []) {
    const o = box.rows?.get(x.key);
    if (!o) continue;
    const v = x.error ? sentence(x.error) : x.value;
    if (o.value.textContent !== v) {
      if (o.seen) { o.value.classList.remove("changed"); void o.value.offsetWidth; o.value.classList.add("changed"); }
      o.value.textContent = v;
    }
    o.value.classList.toggle("none", !!x.error);
    o.value.title = x.hex ? "Bytes " + x.hex : "";
    o.seen = true;
  }
}

// ---- Side panel -------------------------------------------------------------
function answerNote(a) {
  const ok = a.outcome === "ok" || a.outcome === "sent";
  return el("div.note." + (ok ? "ok" : a.outcome === "exception" ? "warn" : "bad"), {}, el("b", {}, sentence(a.message)), ok && a.ms ? ` ${a.ms.toFixed(1)} ms.` : "",
    a.lines?.length ? el("ul", {}, a.lines.map((l) => el("li", {}, l))) : null, a.hints?.length ? el("ul", {}, a.hints.map((h) => el("li", {}, h))) : null,
    a.request ? el("p", {}, "Sent ", el("code", {}, a.request)) : null, a.reply ? el("p", {}, "Received ", el("code", {}, a.reply)) : null);
}
async function run(out, name, body) {
  out.replaceChildren(el("p.soft", {}, "Waiting for the reply"));
  try { out.replaceChildren(answerNote(await call(name, body))); } catch (e) { out.replaceChildren(el("div.note.bad", {}, el("b", {}, sentence(e.message)))); }
}

const writeBox = el("div.pad"), chartBox = el("div.pad"), findBox = el("div.pad"), toolBox = el("div.pad"), statBox = el("div.pad");
let showTab;
const W = { unit: 1, fc: 0, address: "0", type: "u16", order: "ABCD", reg32: false, values: "0", chars: 0, and: "0xFFFF", or: "0x0000" };
const writeOut = el("div");
function drawWrite() {
  const bits = isBits(W.fc), mask = W.fc === 22;
  const set = (k, num, redraw) => (v) => { W[k] = num ? Number(v) : v; if (redraw) drawWrite(); };
  const input = (k, cls, num) => el("input." + cls, { value: W[k], oninput: (e) => set(k, num)(e.target.value) });
  fill(writeBox, el("form.pad", { style: "padding:0", onsubmit: (e) => {
    e.preventDefault();
    const values = W.type === "text" && !bits ? [W.values] : W.values.split(bits ? /[\s,;]+/ : /[\n,;]+/).map((s) => s.trim()).filter(Boolean);
    run(writeOut, "write", { ...W, notation: S.config.notation, values });
  } },
    el("div.row", {}, field("Unit ID", input("unit", "w40", true)),
      field("Function", select([[0, "Registers, automatic"], [6, "One register (06)"], [16, "Registers (16)"], [22, "Mask register (22)"], [5, "One coil (05)"], [15, "Coils (15)"]], W.fc, (v) => {
        const a = parse(W.address, S.config.notation, W.fc); W.fc = Number(v); if (a !== null) W.address = format(a, S.config.notation, W.fc); drawWrite();
      })), field("Start", input("address", "w90"))),
    !bits && !mask && el("div.row", {}, field("Type", select(TYPES, W.type, set("type", false, true))), field("Byte order", select(ORDERS, W.order, set("order"))),
      check("32-bit registers", W.reg32, set("reg32"))),
    mask ? el("div.row", {}, field("Keep bits (AND)", input("and", "w90")), field("Set bits (OR)", input("or", "w90")))
      : field(bits ? "Values, 1 or 0" : W.type === "text" ? "Text" : "Values, separated by commas or lines", el("textarea", { rows: 4, value: W.values, oninput: (e) => { W.values = e.target.value; } })),
    !S.status.unlock && el("div.note.warn", {}, "Turn on \"Allow writes\" at the top first. Writing changes the real device."),
    el("div.row", {}, el("button.main", { type: "submit", disabled: !S.status.unlock || S.status.state !== "connected" }, "Write to device"))), writeOut);
}
function prefill(p, x, shown) {
  Object.assign(W, { unit: p.unit, fc: isBits(p.fc) ? 5 : 0, address: x.address, reg32: p.reg32, order: p.order, values: shown });
  if (!isBits(p.fc)) {
    W.type = x.type; W.chars = x.type === "text" ? x.hex.split(" ").length : 0;
    const f = p.fields?.[x.key];
    if (f?.scale || f?.offset) { W.values = ""; writeOut.replaceChildren(el("div.note", {}, "This value is shown scaled. Enter the raw value the device should store.")); } else writeOut.replaceChildren();
  } else writeOut.replaceChildren();
  drawWrite(); showTab("write"); $("textarea", writeBox)?.select();
}

function drawTrends() {
  if (!charted.size) { chartBox.replaceChildren(el("p.soft", {}, "Tick \"Chart\" beside a value to draw it here. Each value gets its own scale.")); return; }
  const all = [...charted].flatMap((k) => history.get(k) || []).map((d) => d.t);
  const end = Math.max(...all), begin = Math.max(Math.min(...all), end - 300000), span = Math.max(end - begin, 1000);
  chartBox.replaceChildren(...[...charted].map((id) => {
    const [pid, key] = id.split("/"), p = S.config.polls.find((q) => q.id === pid), row = S.results[pid]?.rows?.find((x) => x.key === key);
    const d = (history.get(id) || []).filter((q) => q.t >= begin);
    let lo = Math.min(...d.map((q) => q.v)), hi = Math.max(...d.map((q) => q.v));
    if (!d.length) { lo = 0; hi = 1; } else if (lo === hi) { const w = Math.abs(lo) * 0.05 || 1; lo -= w; hi += w; }
    const X = (t) => ((t - begin) / span) * 300, Y = (v) => 80 - ((v - lo) / (hi - lo)) * 76;
    const ns = "http://www.w3.org/2000/svg", s = document.createElementNS(ns, "svg");
    s.setAttribute("viewBox", "0 0 300 84"); s.setAttribute("preserveAspectRatio", "none"); s.setAttribute("role", "img");
    const title = `${p?.name}, ${row?.name || row?.address || key}`;
    s.setAttribute("aria-label", "Trend of " + title);
    const mk = (n, a) => { const e = document.createElementNS(ns, n); for (const [k, v] of Object.entries(a)) e.setAttribute(k, v); s.append(e); return e; };
    for (const y of [4, 42, 80]) mk("line", { x1: 0, x2: 300, y1: y, y2: y });
    mk("path", { d: d.map((q, i) => (i ? "L" : "M") + X(q.t).toFixed(1) + " " + Y(q.v).toFixed(1)).join("") });
    const cross = mk("line", { class: "cross", y1: 0, y2: 84, x1: -9, x2: -9 });
    const now = el("b.num", {}, d.length ? fmt(d.at(-1).v) + (row?.unit ? " " + row.unit : "") : "");
    s.onpointermove = (e) => {
      if (!d.length) return;
      s.hover = true;
      const b = s.getBoundingClientRect(), t = begin + ((e.clientX - b.left) / b.width) * span;
      const q = d.reduce((a, c) => (Math.abs(c.t - t) < Math.abs(a.t - t) ? c : a));
      cross.setAttribute("x1", X(q.t)); cross.setAttribute("x2", X(q.t));
      now.textContent = `${fmt(q.v)} at ${new Date(q.t).toLocaleTimeString()}`;
    };
    s.onpointerleave = () => { s.hover = false; drawTrends(); };
    return el("div.trend", {}, el("header", {}, el("span", {}, title), now), s, el("div.scale", {}, el("span", {}, `Low ${fmt(d.length ? Math.min(...d.map((q) => q.v)) : 0)}`), el("span", {}, `last ${Math.round(span / 1000)} s`), el("span", {}, `High ${fmt(d.length ? Math.max(...d.map((q) => q.v)) : 0)}`)));
  }));
}
const fmt = (v) => Number(v.toPrecision(7)).toString();
const trendsSoon = (() => { let on; return () => { if (on) return; on = setTimeout(() => { on = null; if (!chartBox.hidden && ![...chartBox.querySelectorAll("svg")].some((s) => s.hover)) drawTrends(); }, 250); }; })();
function remember(r) {
  if (r.outcome !== "ok") return;
  const t = Date.parse(r.time);
  for (const x of r.rows || []) {
    const h = history.get(r.id + "/" + x.key);
    if (!h || x.num === null || h.at(-1)?.t === t) continue;
    h.push({ t, v: x.num });
    if (h.length > 3000) h.splice(0, h.length - 3000);
  }
}

const F = { kind: "units", from: 1, to: 32, fc: 3, address: "0", unit: 1, timeoutMs: 200, regFrom: 0, regTo: 999, bauds: [9600, 19200, 38400, 57600, 115200, 4800, 2400, 1200] };
const findOut = el("div");
function drawFind() {
  const serial = S.config.connection.kind === "serial";
  const set = (k, num) => (v) => { F[k] = num ? Number(v) : v; };
  const input = (k, cls) => el("input." + cls, { value: F[k], inputMode: "numeric", oninput: (e) => set(k, true)(e.target.value) });
  const kinds = [["units", "Devices (unit IDs)"], ["registers", "Readable addresses"], ...(serial ? [["serial", "Serial settings"]] : [])];
  const run = !!S.scan?.running;
  const forms = {
    units: () => [el("p.soft", {}, "Asks each unit ID for one value. A device that refuses the read still counts as found."),
      el("div.row", {}, field("From unit", input("from", "w60")), field("To unit", input("to", "w60")), field("Table", select(TABLES, F.fc, set("fc", true))))],
    registers: () => [el("p.soft", {}, "Finds which addresses exist by reading them. Addresses here are 0-based."),
      el("div.row", {}, field("Unit ID", input("unit", "w40")), field("Table", select(TABLES, F.fc, set("fc", true))), field("From", input("regFrom", "w60")), field("To", input("regTo", "w60")))],
    serial: () => [el("p.soft", {}, "Tries baud rates and parity until a device answers. Disconnect first."),
      el("div.row", {}, field("From unit", input("from", "w60")), field("To unit", input("to", "w60"))),
      field("Baud rates to try", el("input.full", { value: F.bauds.join(", "), onchange: (e) => { F.bauds = e.target.value.split(/[\s,;]+/).map(Number).filter((n) => n > 0); } }))],
  };
  fill(findBox, el("form.pad", { style: "padding:0", onsubmit: (e) => {
    e.preventDefault();
    const q = { ...F, notation: S.config.notation, address: format(0, S.config.notation, F.fc) };
    if (F.kind === "registers") { q.from = F.regFrom; q.to = F.regTo; }
    act("scan", q);
  } }, field("Look for", select(kinds, F.kind, (v) => { F.kind = v; drawFind(); })), forms[F.kind](),
    field("Wait per try (ms)", input("timeoutMs", "w60")),
    el("div.row", {}, run ? el("button", { type: "button", onclick: () => act("stop-scan") }, "Stop search") : el("button.main", { type: "submit" }, "Start search"))), findOut);
  drawScan();
}
function drawScan() {
  const s = S.scan;
  if (!s) { fill(findOut); return; }
  const use = (f) => {
    if (s.kind === "serial") { Object.assign(S.config.connection.serial, f.serial); push(); drawLink(); toast("Serial settings applied. Press Connect."); return; }
    const n = S.config.notation;
    const fc = F.fc;
    addPoll({ name: f.title, unit: f.unit, fc, address: format(f.from || 0, n, fc), count: s.kind === "registers" ? Math.min(f.to - f.from + 1, fc < 3 ? 2000 : 125) : 10 });
  };
  fill(findOut, s.running ? el("progress", { max: s.total || 1, value: s.done }) : "", el("p", {}, sentence(s.message || "Starting")),
    el("ul.found", {}, s.found.map((f) => el("li", {}, el("span", {}, el("b", {}, f.title), " ", f.detail), el("button", { onclick: () => use(f) }, s.kind === "serial" ? "Use" : "Add poll")))));
}

const idOut = el("div"), rawOut = el("div");
let toolUnit = 1, rawHex = "03 00 00 00 01";
function drawTools() {
  const unit = () => field("Unit ID", el("input.w40", { value: toolUnit, onchange: (e) => { toolUnit = Number(e.target.value); drawTools(); } }));
  fill(toolBox, 
    el("h3", {}, "Identify a device"), el("p.soft", {}, "Reads vendor, model and version where the device offers them (functions 43 and 17)."),
    el("form.row", { onsubmit: (e) => { e.preventDefault(); run(idOut, "identify", { unit: toolUnit }); } }, unit(), el("button", { type: "submit" }, "Identify")), idOut,
    el("h3", {}, "Send your own request"), el("p.soft", {}, "Type the function code and data in hexadecimal. The unit ID, header and checksum are added for you."),
    el("form.pad", { style: "padding:0", onsubmit: (e) => { e.preventDefault(); run(rawOut, "raw", { unit: toolUnit, hex: rawHex }); } },
      el("textarea.full", { rows: 2, value: rawHex, "aria-label": "Request bytes", oninput: (e) => { rawHex = e.target.value; } }), el("div.row", {}, unit(), el("button", { type: "submit" }, "Send request"))), rawOut);
}

function drawStats() {
  fill(statBox, ...S.config.polls.map((p) => {
    const s = S.results[p.id]?.stats || {};
    const ms = (v) => (s.ok ? v.toFixed(1) + " ms" : "none yet");
    return el("div", {}, el("h3", {}, p.name), el("dl", {}, [["Requests", s.sent || 0], ["Answered", s.ok || 0], ["Refused", s.exceptions || 0], ["No reply", s.timeouts || 0], ["Damaged or failed", s.errors || 0], ["Fastest", ms(s.minMs)], ["Average", ms(s.avgMs)], ["Slowest", ms(s.maxMs)]].flatMap(([a, b]) => [el("dt", {}, a), el("dd", {}, String(b))])));
  }), el("div.row", {}, el("button", { onclick: () => act("reset-stats") }, "Reset counters")));
}

// ---- Updates ----------------------------------------------------------------
function onmsg(m) {
  let list = false;
  for (const [k, v] of Object.entries(m.topics || {})) {
    if (k === "status") {
      const u = S.status.unlock !== v.unlock, c = S.status.state !== v.state;
      S.status = v; drawTop(); drawLink(); list = true;
      if (u || c) { drawWrite(); drawResult(); }
    } else if (k === "scan") {
      const was = S.scan?.running; S.scan = v;
      if (was !== v.running) drawFind(); else drawScan();
    } else if (k.startsWith("result:")) {
      if (!S.config.polls.some((p) => p.id === v.id)) continue;
      S.results[v.id] = v; remember(v); list = true;
      if (v.id === current) drawResult();
      trendsSoon();
      if (!statBox.hidden) drawStats();
    }
  }
  if (list && !$("#polls").contains(document.activeElement)) drawPolls(); else if (list) patchPolls();
  if (m.traffic?.length) traffic.add(m.traffic, m.skipped);
}
// patchPolls refreshes the list without taking the keyboard focus away.
function patchPolls() {
  const a = document.activeElement, i = [...$("#polls").querySelectorAll("button,input,li")].indexOf(a);
  drawPolls();
  $("#polls").querySelectorAll("button,input,li")[i]?.focus();
}

async function reload() {
  S = await state();
  document.title = S.name;
  S.config.polls = S.config.polls || [];
  if (!poll()) current = S.config.polls[0]?.id;
  drawTop(); drawLink(); drawPolls(); drawData(); drawWrite(); drawFind(); drawTools(); drawStats(); drawTrends();
  traffic.entries = S.traffic; traffic.redraw();
}
showTab = tabs($("#side"), [["write", "Write", writeBox], ["chart", "Chart", chartBox], ["find", "Find", findBox], ["tools", "Tools", toolBox], ["stats", "Counters", statBox]], "write");
$("#side .tabs").addEventListener("click", () => { drawStats(); drawTrends(); });
await reload();
listen(onmsg, reload);
