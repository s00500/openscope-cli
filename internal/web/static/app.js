// OpenScope web UI. The server owns the device; this page shows what the
// device reports and sends what you ask for. It never assumes a value the
// device has not reported: keys light up from the state read back, and a
// blinking amber light is a change still on its way.

const $ = (s, el = document) => el.querySelector(s);
const $$ = (s, el = document) => [...el.querySelectorAll(s)];

// Glass colours (the same in both page themes, like the device's LCD).
const C = {
  ch1: '#f5c542', ch2: '#3fd0e0', trig: '#f08a3c', gen: '#7fdc95', genDim: '#3e6b4b',
  stale: '#4d5a64', ink: '#d3dce3', dim: '#74838f',
  grid: 'rgba(150,185,210,0.28)', gridStrong: 'rgba(150,185,210,0.45)',
};

const MODE_LABEL = { scope: 'Scope', meter: 'Meter', siggen: 'Generator', settings: 'Settings' };
const SECTION_LABEL = { system: 'System', scope: 'Scope', meter: 'Meter', siggen: 'Generator' };
const FUNC_KEY = { dcv: 'DC V', acv: 'AC V', dcma: 'DC mA', dca: 'DC A', acma: 'AC mA', aca: 'AC A', ohm: 'Ω', continuity: 'Continuity', diode: 'Diode', cap: 'Capacitance', temp: 'Temperature' };
const FUNC_LONG = { dcv: 'DC voltage', acv: 'AC voltage', dcma: 'DC current (mA)', dca: 'DC current (A)', acma: 'AC current (mA)', aca: 'AC current (A)', ohm: 'Resistance', continuity: 'Continuity', diode: 'Diode test', cap: 'Capacitance', temp: 'Temperature' };
const WAVE_LABEL = { sine: 'Sine', square: 'Square', sawtooth: 'Sawtooth', 'half-wave': 'Half-wave', 'full-wave': 'Full-wave', step: 'Step', 'rev-step': 'Reverse step', 'exp-rise': 'Exp rise', 'exp-fall': 'Exp fall', dc: 'DC', 'multi-tone': 'Multi-tone', sinc: 'Sinc', lorentz: 'Lorentz' };
const DUTY_WAVES = new Set(['square', 'sawtooth']);
const DPAD = new Set(['UP', 'DOWN', 'LEFT', 'RIGHT', 'OK']);

// Shapes for the generator sketch, one period over x in [0, 1), y in [0, 1].
const TAU = 2 * Math.PI;
const SHAPES = {
  sine: x => 0.5 + 0.5 * Math.sin(TAU * x),
  square: (x, d) => (x < d ? 1 : 0),
  sawtooth: (x, d) => (d >= 1 ? x : d <= 0 ? 1 - x : x < d ? x / d : 1 - (x - d) / (1 - d)),
  'half-wave': x => Math.max(0, Math.sin(TAU * x)),
  'full-wave': x => Math.abs(Math.sin(TAU * x)),
  step: x => Math.min(4, Math.floor(x * 5)) / 4,
  'rev-step': x => 1 - Math.min(4, Math.floor(x * 5)) / 4,
  'exp-rise': x => (1 - Math.exp(-5 * x)) / (1 - Math.exp(-5)),
  'exp-fall': x => Math.exp(-5 * x),
  dc: () => 1,
  'multi-tone': x => 0.5 + (Math.sin(TAU * x) + 0.5 * Math.sin(3 * TAU * x) + 0.25 * Math.sin(5 * TAU * x)) / 3.5,
  sinc: x => { const t = (x - 0.5) * 6 * Math.PI; return ((t === 0 ? 1 : Math.sin(t) / t) + 0.22) / 1.22; },
  lorentz: x => 1 / (1 + ((x - 0.5) * 12) ** 2),
};

const S = {
  params: new Map(),
  buttons: [],
  link: { ok: false, port: '', error: 'connecting' },
  streamUp: false,
  status: null,
  st: null,
  cap: null,
  capTimes: [],
  capAt: 0,
  noWave: '',
  meter: null,
  mlog: [],
  mhist: [],
  mKey: '',
  pendingMode: '',
  view: { divs: 10, autofit: false, frozen: false, sel: 0, hover: null },
  shot: { url: null, auto: false, busy: false, timer: 0 },
};

// ─── small helpers ───────────────────────────────────────────────────

const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
// The device texts say "us" and "uV"; the page can say µs and µV.
const pretty = s => String(s ?? '').replace(/(\d)u([sV])\b/g, '$1µ$2');
// Capitalize a message unless it starts with a setting name such as sg.freq.
const sentence = s => {
  s = pretty(s);
  const first = s.split(' ')[0];
  return /[./]/.test(first) ? s : s.charAt(0).toUpperCase() + s.slice(1);
};
const signed = n => (n > 0 ? '+' : n < 0 ? '−' : '') + Math.abs(n);
const ROWS_PER_DIV = 26; // LCD rows per division, the unit of chN.position
const posText = rows => `${rows > 0 ? '+' : rows < 0 ? '−' : ''}${Math.abs(rows / ROWS_PER_DIV).toFixed(1)} div`;
function fmtVolts(v) {
  const a = Math.abs(v), sign = v > 0 ? '+' : v < 0 ? '−' : '';
  if (a === 0) return '0 V';
  if (a < 1e-3) return `${sign}${+(a * 1e6).toPrecision(3)} µV`;
  if (a < 1) return `${sign}${+(a * 1e3).toPrecision(3)} mV`;
  return `${sign}${+a.toPrecision(3)} V`;
}
const sig = (v, p = 5) => String(+Number(v).toPrecision(p));

function fmtSec(s) {
  const a = Math.abs(s);
  if (a === 0) return '0 s';
  const sign = s < 0 ? '−' : '+';
  const [v, u] = a < 1e-6 ? [a * 1e9, 'ns'] : a < 1e-3 ? [a * 1e6, 'µs'] : a < 1 ? [a * 1e3, 'ms'] : [a, 's'];
  return `${sign}${+v.toPrecision(3)} ${u}`;
}

function throttle(fn, ms) {
  let last = 0, timer = 0, args;
  return (...a) => {
    args = a;
    const now = performance.now();
    if (now - last >= ms) {
      last = now;
      fn(...args);
    } else if (!timer) {
      timer = setTimeout(() => { timer = 0; last = performance.now(); fn(...args); }, ms - (now - last));
    }
  };
}

function b64(s) {
  const bin = atob(s);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

function stamp(d = new Date()) {
  const p = n => String(n).padStart(2, '0');
  return `${d.getFullYear()}${p(d.getMonth() + 1)}${p(d.getDate())}-${p(d.getHours())}${p(d.getMinutes())}${p(d.getSeconds())}`;
}

function download(name, text) {
  const url = URL.createObjectURL(new Blob([text], { type: 'text/csv' }));
  const a = document.createElement('a');
  a.href = url;
  a.download = name;
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 2000);
}

const store = {
  get(k, d) { try { const v = localStorage.getItem('openscope.' + k); return v === null ? d : JSON.parse(v); } catch { return d; } },
  set(k, v) { try { localStorage.setItem('openscope.' + k, JSON.stringify(v)); } catch { /* private window */ } },
};

// ─── device values ───────────────────────────────────────────────────

const val = n => S.st?.values?.[n];
const pend = n => S.st?.pending?.[n];
const target = n => pend(n) ?? val(n);
const meta = n => S.params.get(n);
const same = (v, want) => v != null && (String(v.v) === want || String(v.n) === want);

function whyNot(name) {
  const p = meta(name);
  if (!p) return 'unknown setting';
  if (!p.writable) return 'reported, not settable';
  if (!S.link.ok || !S.st) return 'no device';
  if (p.needs_mode && p.needs_mode !== S.st.mode) return `needs ${MODE_LABEL[p.needs_mode] ?? p.needs_mode} mode`;
  return '';
}

function setEnabled(el, name) {
  if (el.dataset.title === undefined) el.dataset.title = el.title || '';
  const why = whyNot(name);
  el.disabled = !!why;
  el.title = why ? [el.dataset.title, `Unavailable: ${why}`].filter(Boolean).join('. ') : el.dataset.title;
}

const pendText = (name, f = v => v.t) => {
  const p = pend(name);
  return p ? ` <span class="pend">→ ${esc(pretty(f(p)))}…</span>` : '';
};

// ─── talking to the server ───────────────────────────────────────────

async function api(path, body) {
  let r;
  try {
    r = await fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body ?? {}) });
  } catch {
    toast('The server is not answering. Is openscope web still running?', false);
    return null;
  }
  if (!r.ok) {
    let msg = `${r.status} ${r.statusText}`;
    try { msg = (await r.json()).error || msg; } catch { /* not JSON */ }
    toast(msg, false);
    return null;
  }
  return r;
}

const setParam = (name, value) => api('api/set', { name, value: String(value) });
const stepParam = (name, step) => api('api/set', { name, step });

function switchMode(m) {
  if (S.st?.mode === m) return;
  S.pendingMode = m;
  renderModes();
  setParam('mode', m).then(r => {
    if (!r) { S.pendingMode = ''; renderModes(); }
  });
}

function connect() {
  const es = new EventSource('api/events');
  es.onopen = () => { S.streamUp = true; renderLink(); };
  es.onerror = () => { S.streamUp = false; renderLink(); };
  const on = (name, fn) => es.addEventListener(name, e => {
    try { fn(JSON.parse(e.data)); } catch (err) { console.error(name, err); }
  });
  on('hello', onHello);
  on('link', l => { S.link = l; renderLink(); renderPanels(); renderAll(); });
  on('status', s => { S.status = s; renderStatus(); });
  on('state', onState);
  on('capture', onCapture);
  on('nowave', n => { S.noWave = n.reason; renderScopeMeas(); drawSoon(); });
  on('meter', onMeter);
  on('result', r => {
    toast(r.msg, r.ok);
    if (!r.ok && S.pendingMode && /^(mode|not sent)/.test(r.msg)) { S.pendingMode = ''; renderModes(); }
  });
}

// ─── events ──────────────────────────────────────────────────────────

function onHello(h) {
  S.params = new Map(h.params.map(p => [p.name, p]));
  S.buttons = h.buttons;
  buildMeterKeys();
  buildWaveKeys();
  buildDeviceKeys();
  buildSelects();
  buildTable();
  renderAll();
}

function onState(st) {
  const before = S.st?.mode;
  S.st = st;
  if (S.pendingMode && st.mode === S.pendingMode) S.pendingMode = '';
  if (before !== st.mode) renderPanels();
  renderAll();
}

function onCapture(c) {
  S.noWave = '';
  S.capTimes.push(performance.now());
  if (S.capTimes.length > 20) S.capTimes.shift();
  S.capAt = Date.now();
  if (S.view.frozen) return;
  for (const w of c.waves) w.data = b64(w.samples);
  S.cap = c;
  renderScopeMeas();
  drawSoon();
}

function onMeter(r) {
  const repeat = S.meter?.update_count === r.update_count; // replayed after a reconnect
  S.meter = r;
  if (repeat) { renderMeter(); return; }
  const key = `${val('meter.function')?.v}|${r.unit}`;
  if (key !== S.mKey) { S.mKey = key; S.mhist = []; }
  S.mlog.push({ at: new Date(), r });
  if (S.mlog.length > 200000) S.mlog.shift();
  if (r.result === 'normal') {
    S.mhist.push(r.value);
    if (S.mhist.length > 300) S.mhist.shift();
  }
  renderMeter();
  drawSoon();
}

// ─── building the dynamic keys ───────────────────────────────────────

function buildMeterKeys() {
  const p = meta('meter.function');
  $('#meter-funcs').innerHTML = (p?.values ?? []).map(v =>
    `<button class="key" data-set="meter.function" data-value="${esc(v)}" title="${esc(FUNC_LONG[v] ?? v)}"><i class="led"></i>${esc(FUNC_KEY[v] ?? v)}</button>`).join('');
}

function shapePoints(f, w = 52, h = 20, periods = 2, duty = 0.5) {
  const pts = [];
  for (let i = 0; i <= 96; i++) {
    const x = i / 96;
    const y = f((x * periods) % 1 || (i === 96 ? 0.9999 : 0), duty);
    pts.push(`${(x * w).toFixed(1)},${(h - 2 - y * (h - 4)).toFixed(1)}`);
  }
  return pts.join(' ');
}

function buildWaveKeys() {
  const p = meta('sg.wave');
  $('#wavegrid').innerHTML = (p?.values ?? []).map(v => {
    const f = SHAPES[v];
    const svg = f ? `<svg viewBox="0 0 52 20" aria-hidden="true"><polyline points="${shapePoints(f)}"/></svg>` : '';
    return `<button class="key wave" data-set="sg.wave" data-value="${esc(v)}"><i class="led"></i>${svg}<span>${esc(WAVE_LABEL[v] ?? v)}</span></button>`;
  }).join('');
}

function buildDeviceKeys() {
  $('#fkeys').innerHTML = S.buttons.filter(b => !DPAD.has(b)).map(b =>
    `<button class="key" data-press="${esc(b)}">${esc(b)}</button>`).join('');
}

function buildSelects() {
  for (const el of $$('[data-select]')) {
    const p = meta(el.dataset.select);
    el.innerHTML = (p?.values ?? []).map(v => `<option value="${esc(v)}">${esc(v)}</option>`).join('');
  }
}

function inputValue(p, v) {
  if (!v) return '';
  if (p.kind === 'hex') return v.t;
  if (p.kind === 'float') return sig(v.n, 7);
  return String(v.n);
}

function buildTable() {
  const tbl = $('#settings-table');
  $$('tbody', tbl).forEach(b => b.remove());
  const bySection = new Map();
  for (const p of S.params.values()) {
    if (!bySection.has(p.section)) bySection.set(p.section, []);
    bySection.get(p.section).push(p);
  }
  for (const [section, ps] of bySection) {
    const body = document.createElement('tbody');
    body.innerHTML = `<tr><th colspan="3" scope="colgroup">${esc(SECTION_LABEL[section] ?? section)}</th></tr>` + ps.map(p => {
      let editor;
      if (!p.writable) editor = `<span data-show="${esc(p.name)}"></span>`;
      else if (p.kind === 'bool') editor = `<button class="key" data-toggle="${esc(p.name)}"><i class="led"></i><span data-show="${esc(p.name)}"></span></button>`;
      else if (p.kind === 'enum') editor = `<select data-select="${esc(p.name)}" aria-label="${esc(p.name)}">${p.values.map(v => `<option value="${esc(v)}">${esc(v)}</option>`).join('')}</select>`;
      else editor = `<input data-input="${esc(p.name)}" aria-label="${esc(p.name)}" autocomplete="off" spellcheck="false" inputmode="${p.kind === 'hex' ? 'text' : 'decimal'}"><span data-show-pend="${esc(p.name)}"></span>`;
      const range = p.min != null ? `${p.kind === 'hex' ? '0x' + p.min.toString(16).padStart(2, '0').toUpperCase() : p.min} to ${p.kind === 'hex' ? '0x' + p.max.toString(16).padStart(2, '0').toUpperCase() : p.max}` : '';
      const notes = [p.writable ? '' : 'read-only', p.needs_mode ? `needs ${MODE_LABEL[p.needs_mode]} mode` : '', p.unit, p.help || range].filter(Boolean).join('; ');
      return `<tr data-row="${esc(p.name)}" class="${p.writable ? '' : 'muted'}"><td class="name">${esc(p.name)}</td><td class="val">${editor}</td><td class="notes">${esc(notes)}</td></tr>`;
    }).join('');
    tbl.append(body);
  }
}

// ─── rendering ───────────────────────────────────────────────────────

function renderAll() {
  renderModes();
  renderBindings();
  renderScope();
  renderMeterSide();
  renderGen();
  renderGenOn();
  if ($('#all-settings').open) renderTable();
  drawSoon();
}

function renderPanels() {
  const m = S.st ? S.st.mode : 'none';
  const panels = $$('.panel');
  const known = panels.some(p => p.dataset.for === m);
  for (const p of panels) p.hidden = p.dataset.for !== (known ? m : 'none');
  if (!known || m === 'none') {
    $('#none-msg').textContent = S.st ? `The device reports a mode this page does not know (${m}).`
      : S.link.ok ? 'Reading the device…' : 'Waiting for the scope. Plug it in and switch it on; this page connects by itself.';
  }
  drawSoon();
}

function renderModes() {
  for (const el of $$('[data-mode]')) {
    const m = el.dataset.mode;
    el.classList.toggle('on', S.st?.mode === m);
    el.classList.toggle('pending', S.pendingMode === m && S.st?.mode !== m);
    el.disabled = !S.link.ok || !S.st;
  }
}

function renderBindings() {
  for (const el of $$('[data-set]')) {
    const n = el.dataset.set, want = el.dataset.value;
    const is = same(val(n), want);
    el.classList.toggle('on', is);
    el.classList.toggle('pending', same(pend(n), want) && !is);
    setEnabled(el, n);
  }
  for (const el of $$('[data-toggle]')) {
    const n = el.dataset.toggle;
    el.classList.toggle('on', val(n)?.v === true);
    el.classList.toggle('pending', !!pend(n));
    setEnabled(el, n);
  }
  for (const el of $$('[data-step]')) setEnabled(el, el.dataset.step);
  for (const el of $$('[data-select]')) {
    const n = el.dataset.select;
    setEnabled(el, n);
    const t = target(n);
    if (t && document.activeElement !== el) el.value = String(t.v);
  }
  for (const el of $$('[data-range]')) {
    const n = el.dataset.range;
    setEnabled(el, n);
    const t = target(n);
    if (t && !(performance.now() - (el._touched ?? 0) < 700)) el.value = t.n;
  }
  for (const el of $$('[data-show]')) {
    const n = el.dataset.show;
    el.innerHTML = esc(pretty(val(n)?.t ?? 'not reported')) + pendText(n);
  }
}

function renderLink() {
  const l = S.link;
  const up = S.streamUp && l.ok;
  $('#link').classList.toggle('ok', up);
  $('#link-text').textContent = !S.streamUp ? 'Server offline' : l.ok ? 'Connected' : 'No device';
  const banner = $('#banner');
  let msg = '';
  if (!S.streamUp) msg = 'Lost the connection to openscope web. This page reconnects when the server is back.';
  else if (!l.ok && l.error && l.error !== 'connecting') msg = sentence(l.error);
  banner.hidden = !msg;
  banner.textContent = msg;
  renderWhere();
  renderModes();
}

function renderWhere() {
  const fw = S.status?.fw_version;
  $('#where').textContent = S.link.port ? (fw ? `${fw} on ${S.link.port}` : S.link.port) : 'looking for the scope';
}

function renderStatus() {
  const s = S.status;
  renderWhere();
  if (!s) return;
  const b = $('#battery');
  b.hidden = false;
  // On USB power the firmware cannot measure the cell (the pin reads the
  // supply), and the level it keeps is from before USB came on: no level then.
  const usb = s.power === 'usb', known = s.power === 'battery';
  const pct = known ? Math.max(0, Math.min(100, s.battery_pct)) : 0;
  b.classList.toggle('usb', usb);
  $('#battery-text').textContent = usb ? 'USB' : known ? `${pct}%` : '--';
  $('#battery-fill').setAttribute('width', String(17 * pct / 100));
  b.classList.toggle('low', s.battery_critical || (known && pct < 15));
  b.title = [
    usb ? 'on USB power: the battery is not measured while USB powers the scope'
      : known ? `battery ${s.battery_mv} mV` : 'battery not measured yet',
    s.battery_critical ? 'battery critical' : '',
    `up ${s.uptime}`, `USB: ${s.usb_tx_stalls} stalls, ${s.usb_heals} self-heals`,
  ].filter(Boolean).join(', ');
}

function renderGenOn() {
  const el = $('#gen-on');
  const on = val('sg.output')?.v === true && S.st?.mode !== 'siggen';
  el.hidden = !on;
  if (on) el.textContent = `Generator on: ${WAVE_LABEL[val('sg.wave')?.v] ?? ''} ${val('sg.freq')?.t ?? ''}, ${val('sg.amp')?.t ?? ''}`;
}

// scope

function splitDiv(t) {
  const i = t.indexOf('/div');
  if (i < 0) return [t, ''];
  return [pretty(t.slice(0, i + 4)), pretty(t.slice(i + 4).trim())];
}

function renderScope() {
  if (!S.st) return;
  const running = val('running')?.v !== false;
  const rs = $('#runstate');
  rs.textContent = running ? 'RUN' : 'STOP';
  rs.classList.toggle('stop', !running);
  $('#runkey').classList.toggle('off', !running);

  const [tbMain, tbSub] = splitDiv(S.st.timebase);
  $('#tb-main').textContent = tbMain;
  $('#tb-sub').innerHTML = esc(tbSub) + pendText('timebase');
  $('#head-h').innerHTML = `H ${esc(tbMain)} <span class="head-dim">${esc(tbSub)}</span>` + pendText('timebase');

  const up = n => (val(n)?.t ?? '?').toUpperCase();
  const edge = val('trig.edge')?.v === 'falling' ? '↓' : '↑';
  const lvl = val('trig.level'), tv = val('trig.volts'), code = val('trig.code');
  // Volts at the probe tip where the firmware can say them (EXP-89), as the
  // LCD's popup; the level and register code otherwise.
  const lvlText = tv ? fmtVolts(tv.n) : lvl ? signed(lvl.n) : '?';
  $('#head-trig').innerHTML = `Trig ${esc(up('trig.mode'))} ${edge} ${esc(up('trig.source'))} <span class="head-dim">${tv ? '' : 'level '}${esc(lvlText)}</span>` + pendText('trig.level', v => signed(v.n));
  $('#trig-level').innerHTML = esc(lvl ? lvlText : '--') + pendText('trig.level', v => `level ${signed(v.n)}`);
  $('#trig-code').textContent = lvl && code ? (tv ? `level ${signed(lvl.n)}, code ${code.t}` : `code ${code.t}, no volts on this range`) : '';

  const view = val('view');
  $('#head-view').textContent = view && view.v !== 'time' ? `device view: ${view.t}` : '';

  for (let c = 0; c < 2; c++) {
    const text = S.st.vdiv[c];
    const k = text.indexOf(' (');
    const main = k > 0 ? text.slice(0, k) : text;
    const sub = k > 0 ? text.slice(k + 1) : '';
    $(`[data-vdiv="${c}"]`).textContent = pretty(main);
    $(`[data-vdiv-sub="${c}"]`).innerHTML = esc(pretty(sub)) + pendText(`ch${c + 1}.vdiv`, v => `range ${v.n}`);
    const pos = val(`ch${c + 1}.position`);
    $(`[data-pos="${c}"]`).innerHTML = (pos ? posText(pos.n) : 'not reported') + pendText(`ch${c + 1}.position`, v => posText(v.n));
  }
  renderView();
  renderScopeMeas();
}

function renderView() {
  for (const el of $$('[data-divs]')) el.classList.toggle('on', +el.dataset.divs === S.view.divs);
  $('#autofit').classList.toggle('on', S.view.autofit);
  $('#freeze').classList.toggle('on', S.view.frozen);
  $('#head-frozen').hidden = !S.view.frozen;
  for (const g of $$('.chan')) g.classList.toggle('sel', +g.dataset.ch === S.view.sel);
}

// A capture taken at a timebase or range that is no longer in force (or is
// about to change) is drawn dimmed and marked.
function stale(w) {
  const vk = `ch${w.channel + 1}.vdiv`;
  if (pend('timebase') || pend(vk)) return true;
  const tb = val('timebase.hw') ?? val('timebase');
  if (tb && tb.n !== w.timebase_idx) return true;
  const vd = val(vk);
  return !!(vd && vd.n !== w.vdiv_idx);
}

function renderScopeMeas() {
  const el = $('#scope-meas');
  if (!S.cap || S.noWave) {
    el.innerHTML = '<div class="meas stale">No measurements</div>';
    return;
  }
  el.innerHTML = S.cap.waves.map(w => {
    const m = w.meas, st = stale(w);
    return `<div class="meas c${w.channel}${st ? ' stale' : ''}">` +
      `<span>CH${w.channel + 1}</span>` +
      `<span title="${esc(m.amp_note)}">${esc(pretty(m.amp))}</span>` +
      `<span title="${esc(m.freq_note)}">${esc(pretty(m.freq))}</span>` +
      `<span class="dim" title="${esc(m.level_note)}">${esc(pretty(m.level))}</span>` +
      (m.clipped ? '<span class="clip">Clipped</span>' : '') +
      (st ? '<span class="dim">previous setting</span>' : '') +
      '</div>';
  }).join('');
}

function tick() {
  const n = S.capTimes.length;
  let rate = '';
  if (n >= 2 && performance.now() - S.capTimes[n - 1] < 3000) {
    const dt = (S.capTimes[n - 1] - S.capTimes[0]) / 1000;
    if (dt > 0) rate = `${((n - 1) / dt).toFixed(1)} captures/s`;
  }
  $('#head-rate').textContent = rate;
  let age = '';
  if (S.st?.mode === 'scope' && !S.noWave && S.capAt && val('running')?.v !== false) {
    const s = (Date.now() - S.capAt) / 1000;
    if (s > 2) age = `no new capture for ${Math.round(s)} s`;
  }
  $('#head-age').textContent = age;
}

// meter

function renderMeterSide() {
  const fn = val('meter.function')?.v;
  $('#meter-func').textContent = FUNC_LONG[fn] ?? '';
}

function renderMeter() {
  const r = S.meter;
  if (!r) return;
  const v = $('#meter-value');
  v.textContent = r.display || '--';
  v.classList.toggle('odd', r.result !== 'normal');
  $('#meter-unit').textContent = r.unit;
  const flags = [];
  if (r.ac) flags.push('<span class="flag">AC</span>');
  if (r.autorange) flags.push('<span class="flag">Auto</span>');
  if (r.hold) flags.push('<span class="flag">Hold</span>');
  if (val('meter.rel')?.v === true) flags.push('<span class="flag">Rel</span>');
  if (r.result !== 'normal') flags.push(`<span class="flag warn">${esc(sentence(r.result))}</span>`);
  $('#meter-flags').innerHTML = flags.join('');

  const h = S.mhist;
  let stats = '';
  if (h.length) {
    let lo = Infinity, hi = -Infinity, sum = 0;
    for (const x of h) { lo = Math.min(lo, x); hi = Math.max(hi, x); sum += x; }
    const u = esc(r.unit);
    stats = `<span>Min<b>${sig(lo)} ${u}</b></span><span>Max<b>${sig(hi)} ${u}</b></span><span>Average<b>${sig(sum / h.length)} ${u}</b></span><span>Readings<b>${h.length}</b></span>`;
  }
  $('#meter-stats').innerHTML = stats + `<span>Update<b>#${r.update_count}</b></span>`;
  const first = S.mlog[0]?.at;
  $('#meter-log-note').textContent = S.mlog.length
    ? `${S.mlog.length} reading${S.mlog.length === 1 ? '' : 's'} since ${first.toLocaleTimeString()}. The device's raw BCD is kept next to each value.`
    : 'No readings yet.';
  $('#meter-save').disabled = !S.mlog.length;
  $('#meter-clear').disabled = !S.mlog.length;
}

// generator

function renderGen() {
  if (!S.st) return;
  const wave = val('sg.wave')?.v;
  const on = val('sg.output')?.v === true;
  const gs = $('#gen-state');
  gs.textContent = on ? 'ON' : 'OFF';
  gs.classList.toggle('stop', !on);
  $('#gen-wave').innerHTML = esc(WAVE_LABEL[wave] ?? wave ?? '') + pendText('sg.wave', v => WAVE_LABEL[v.v] ?? v.t);
  const act = val('sg.freq.actual');
  $('#gen-actual').textContent = on && act && act.n > 0 ? `the timer produces ${act.t}` : '';
  $('#gen-freq').innerHTML = esc(val('sg.freq')?.t ?? '--') + pendText('sg.freq');
  $('#gen-amp').innerHTML = esc(val('sg.amp')?.t ?? '--') + pendText('sg.amp');
  $('#gen-duty').innerHTML = esc(val('sg.duty')?.t ?? '--') + pendText('sg.duty');
  $('#gen-duty-read').hidden = !DUTY_WAVES.has(wave);
  $('#amp-val').innerHTML = esc(val('sg.amp')?.t ?? '--') + pendText('sg.amp');
  $('#duty-val').innerHTML = esc(val('sg.duty')?.t ?? '--') + pendText('sg.duty');
  $('#out-text').textContent = on ? 'Output on' : 'Output off';
  const duty = $('[data-range="sg.duty"]');
  if (!DUTY_WAVES.has(wave)) { duty.disabled = true; duty.title = 'Duty applies to square and sawtooth'; }
  const fi = $('#freq-input');
  if (document.activeElement !== fi) fi.value = val('sg.freq') ? sig(val('sg.freq').n, 7) : '';
  fi.disabled = !!whyNot('sg.freq');
  $('#freq-up').disabled = $('#freq-down').disabled = fi.disabled;
}

// settings table

function renderTable() {
  for (const row of $$('#settings-table tr[data-row]')) {
    const n = row.dataset.row;
    const p = meta(n), v = val(n);
    row.classList.toggle('absent', !v);
    const input = $('[data-input]', row);
    if (input) {
      setEnabled(input, n);
      if (document.activeElement !== input) input.value = inputValue(p, v);
      $('[data-show-pend]', row).innerHTML = pendText(n);
    }
  }
  const unk = S.st?.unknown ?? [];
  const note = $('#unknown-keys');
  note.hidden = !unk.length;
  note.textContent = unk.length ? `The firmware also reports ${unk.length} key${unk.length === 1 ? '' : 's'} this tool does not know (${unk.join(' ')}); a newer openscope-cli may show them.` : '';
}

// ─── drawing ─────────────────────────────────────────────────────────

let drawQueued = false;
function drawSoon() {
  if (drawQueued) return;
  drawQueued = true;
  requestAnimationFrame(() => {
    drawQueued = false;
    drawScope();
    drawMeter();
    drawGen();
  });
}

function fit(cv) {
  const r = cv.getBoundingClientRect(), d = window.devicePixelRatio || 1;
  const w = Math.max(1, Math.round(r.width * d)), h = Math.max(1, Math.round(r.height * d));
  if (cv.width !== w || cv.height !== h) { cv.width = w; cv.height = h; }
  const ctx = cv.getContext('2d');
  ctx.clearRect(0, 0, w, h);
  return { ctx, W: w, H: h, d };
}

const visible = el => el.offsetParent !== null;

// A graticule as on a bench scope: dotted division lines, a ticked centre
// cross, and a frame.
function graticule(ctx, W, H, nx, ny, d) {
  ctx.fillStyle = C.grid;
  const sub = 5, dot = Math.max(1, d);
  for (let i = 1; i < nx; i++) {
    const x = Math.round(i * (W - 1) / nx);
    for (let j = 0; j <= ny * sub; j++) ctx.fillRect(x, Math.round(j * (H - 1) / (ny * sub)), dot, dot);
  }
  for (let j = 1; j < ny; j++) {
    const y = Math.round(j * (H - 1) / ny);
    for (let i = 0; i <= nx * sub; i++) ctx.fillRect(Math.round(i * (W - 1) / (nx * sub)), y, dot, dot);
  }
  ctx.fillStyle = C.gridStrong;
  const tick = 4 * d;
  const cy = Math.round((H - 1) / 2);
  for (let i = 0; i <= nx * sub; i++) ctx.fillRect(Math.round(i * (W - 1) / (nx * sub)), cy - tick / 2, dot, tick);
  if (nx % 2 === 0) {
    const cx = Math.round((W - 1) / 2);
    for (let j = 0; j <= ny * sub; j++) ctx.fillRect(cx - tick / 2, Math.round(j * (H - 1) / (ny * sub)), tick, dot);
  }
  ctx.strokeStyle = C.gridStrong;
  ctx.lineWidth = d;
  ctx.strokeRect(d / 2, d / 2, W - d, H - d);
}

function dashed(ctx, x0, y0, x1, y1, color, d) {
  ctx.save();
  ctx.strokeStyle = color;
  ctx.lineWidth = d;
  ctx.setLineDash([4 * d, 4 * d]);
  ctx.beginPath();
  ctx.moveTo(x0, y0);
  ctx.lineTo(x1, y1);
  ctx.stroke();
  ctx.restore();
}

// The samples shown: the record around the trigger point for a time-ordered
// record, else from the end of the record-head defect.
function win(w) {
  const span = S.view.divs * 32, n = w.data.length, hs = w.head_skip;
  let start = w.time_ordered ? 512 - span / 2 : hs;
  if (start < hs) start = hs;
  let end = start + span;
  if (end > n) { end = n; start = Math.max(hs, end - span); }
  return [start, end];
}

function trace(ctx, data, s, e, y, W, color, d) {
  const n = e - s;
  if (n < 2) return;
  ctx.save();
  ctx.strokeStyle = color;
  ctx.lineWidth = 1.6 * d;
  ctx.lineJoin = 'round';
  ctx.shadowColor = color;
  ctx.shadowBlur = 7 * d;
  ctx.beginPath();
  if (n <= W) {
    for (let i = 0; i < n; i++) {
      const x = i * (W - 1) / (n - 1), yy = y(data[s + i]);
      if (i) ctx.lineTo(x, yy); else ctx.moveTo(x, yy);
    }
  } else {
    // more samples than pixels: the min/max envelope of each column
    ctx.moveTo(0, y(data[s]));
    for (let x = 0; x < W; x++) {
      const i0 = s + Math.floor(x * n / W), i1 = Math.min(e, Math.max(i0 + 1, s + Math.floor((x + 1) * n / W)));
      let lo = 255, hi = 0;
      for (let i = i0; i < i1; i++) { lo = Math.min(lo, data[i]); hi = Math.max(hi, data[i]); }
      ctx.lineTo(x, y(hi));
      ctx.lineTo(x, y(lo));
    }
  }
  ctx.stroke();
  ctx.restore();
}

// The LCD's vertical geometry (scope_ui.c): the plot spans rows 18..224, eight
// divisions of 25.75 rows, centre row 121; traces stop above the readout rows
// at 193, and with both channels on the bands meet at row 105.
const LCD = { top: 18, h: 206, mid: 121, traceBot: 193, traceMid: 105 };

// Channel c's map from a record count to an LCD row, as the device builds it
// (chan_map_prep + scope_vmap.c). Both channels on: CH1 in the top band, CH2
// in the bottom one, otherwise the whole plot. True scale (graticule true and
// a calibrated range): 256 counts per 206 rows with the channel's 0 V (count
// 128 without a zero) on the middle of its band. Otherwise the device's
// autofit of the record into the band, its zoom capped at 4x. Position then
// moves it up, and may cross into the other band.
function lcdMap(c, w) {
  const n = `ch${c + 1}`;
  const split = val('ch1.enabled')?.v !== false && val('ch2.enabled')?.v !== false;
  const top = split && c ? LCD.traceMid + 1 : LCD.top;
  const bot = split && !c ? LCD.traceMid - 1 : LCD.traceBot;
  const pos = val(`${n}.position`)?.n ?? 0;
  const fixed = !S.view.autofit && val('graticule')?.v === 'true' && (val(`${n}.uv_per_div`)?.n ?? 0) > 0;
  if (fixed || !w) {
    const z = val(`${n}.zero`);
    const centre = z ? Math.round(z.n) : 128;
    const mid = split ? Math.trunc((top + bot) / 2) : LCD.mid;
    return v => mid - (v - centre) * LCD.h / 256 - pos;
  }
  const [s, e] = win(w);
  let mn = 255, mx = 0;
  for (let i = s; i < e; i++) { mn = Math.min(mn, w.data[i]); mx = Math.max(mx, w.data[i]); }
  const h = Math.max(4, bot - top - 3);
  const minSpan = Math.max(8, Math.trunc(h * 256 / (LCD.h * 4)));
  let lo = mn, span = mx - mn;
  if (span < minSpan) {
    const k = mn + mx - minSpan;
    lo = k >= 0 ? Math.trunc(k / 2) : -Math.trunc((1 - k) / 2);
    span = minSpan;
  }
  return v => (bot - 2) - (v - lo) * h / span - pos;
}

// A record count as volts at the probe tip: needs the channel's zero (EXP-89)
// and a measured gain, else false.
function absVolts(w, count) {
  const z = val(`ch${w.channel + 1}.zero`);
  if (!z || !w.uv_per_div || !w.counts_per_div) return false;
  const probe = val(`ch${w.channel + 1}.probe`)?.v === 'x10' ? 10 : 1;
  return (count - z.n) * (w.uv_per_div / 1e6 / w.counts_per_div) * probe;
}

// The channel's 0 V tab on the left edge, as on a bench scope. Off screen it
// sits at the edge and points the way to its zero.
function zeroMarker(ctx, c, yy, H, d) {
  const color = c ? C.ch2 : C.ch1, h = 7 * d, w = 13 * d;
  ctx.save();
  ctx.fillStyle = color;
  if (yy < h || yy > H - h) {
    const down = yy > H - h, ye = down ? H - 2 * d : 2 * d;
    ctx.beginPath();
    ctx.moveTo(3 * d, ye - (down ? h : -h)); ctx.lineTo(3 * d + w, ye - (down ? h : -h)); ctx.lineTo(3 * d + w / 2, ye);
    ctx.fill();
  } else {
    ctx.beginPath();
    ctx.moveTo(0, yy - h); ctx.lineTo(w, yy - h); ctx.lineTo(w + h, yy); ctx.lineTo(w, yy + h); ctx.lineTo(0, yy + h);
    ctx.fill();
    ctx.fillStyle = '#0c1720';
    label(ctx, String(c + 1), w / 2, yy, '#0c1720', d, 'center', 'middle');
  }
  ctx.restore();
}

function drawScope() {
  const cv = $('#scope-canvas');
  if (!visible(cv)) return;
  const { ctx, W, H, d } = fit(cv);
  graticule(ctx, W, H, S.view.divs, 8, d);

  const msg = $('#scope-msg'), readout = $('#scope-readout');
  const reason = S.noWave || (!S.cap ? 'Waiting for the first capture.' : '');
  msg.hidden = !reason;
  msg.textContent = reason ? sentence(reason) : '';
  if (reason) { readout.hidden = true; return; }

  const waves = S.cap.waves;
  // The LCD's own map, in LCD rows, drawn onto the page: rows 18..224 are
  // its eight divisions, so a trace sits where the device draws it.
  const toY = row => (row - LCD.top) / LCD.h * (H - 1);
  const maps = [0, 1].map(c => lcdMap(c, waves.find(w => w.channel === c)));
  const yc = c => v => toY(maps[c](v));
  const ref = waves[0];
  const [s0, e0] = win(ref);

  // trigger level, at (code - 28) in record units as on the LCD
  const code = val('trig.code');
  const src = val('trig.source')?.v === 'ch2' ? 1 : 0;
  if (code) {
    const yy = yc(src)(code.n - 28);
    if (yy >= 0 && yy < H) {
      dashed(ctx, 0, yy, W, yy, C.trig, d);
      ctx.fillStyle = C.trig;
      ctx.beginPath();
      ctx.moveTo(W - 1, yy); ctx.lineTo(W - 9 * d, yy - 6 * d); ctx.lineTo(W - 9 * d, yy + 6 * d);
      ctx.fill();
    }
  }
  // the hardware trigger point (index 512) of a time-ordered record
  if (ref.time_ordered && 512 >= s0 && 512 < e0) {
    const x = (512 - s0) * (W - 1) / (e0 - s0 - 1);
    dashed(ctx, x, 0, x, H, C.trig, d);
    ctx.fillStyle = C.trig;
    ctx.beginPath();
    ctx.moveTo(x, 9 * d); ctx.lineTo(x - 6 * d, 0); ctx.lineTo(x + 6 * d, 0);
    ctx.fill();
  }
  for (const w of [...waves].sort((a, b) => b.channel - a.channel)) {
    const [s, e] = win(w);
    trace(ctx, w.data, s, e, yc(w.channel), W, stale(w) ? C.stale : w.channel ? C.ch2 : C.ch1, d);
  }
  for (let c = 0; c < 2; c++) {
    const z = val(`ch${c + 1}.zero`);
    if (z && val(`ch${c + 1}.enabled`)?.v !== false) zeroMarker(ctx, c, yc(c)(z.n), H, d);
  }

  const hv = S.view.hover;
  if (hv == null) { readout.hidden = true; return; }
  const x = hv * (W - 1);
  ctx.fillStyle = 'rgba(211,220,227,0.35)';
  ctx.fillRect(Math.round(x), 0, Math.max(1, d), H);
  const idx = Math.round(s0 + hv * (e0 - s0 - 1));
  let when = `sample ${idx}`;
  if (ref.time_ordered && ref.sample_rate_hz > 0) when = `t ${fmtSec((idx - 512) / ref.sample_rate_hz)}`;
  const parts = [`<span>${esc(when)}</span>`];
  let counts = false;
  for (const w of waves) {
    const [s, e] = win(w);
    const i = Math.round(s + hv * (e - s - 1));
    const v = !stale(w) && absVolts(w, w.data[i]);
    if (v === false) counts = true;
    parts.push(`<span class="r-c${w.channel}">CH${w.channel + 1} ${v === false ? w.data[i] : fmtVolts(v)}</span>`);
  }
  if (counts) parts.push('<span class="r-dim">counts</span>');
  readout.innerHTML = parts.join(' ');
  readout.hidden = false;
}

function label(ctx, text, x, y, color, d, align = 'left', base = 'top') {
  ctx.font = `700 ${11 * d}px "DIN Alternate", Bahnschrift, system-ui, sans-serif`;
  ctx.fillStyle = color;
  ctx.textAlign = align;
  ctx.textBaseline = base;
  ctx.fillText(text, x, y);
}

function drawMeter() {
  const cv = $('#meter-canvas');
  if (!visible(cv)) return;
  const { ctx, W, H, d } = fit(cv);
  ctx.fillStyle = C.grid;
  for (let j = 0; j <= 4; j++) {
    const yy = Math.round(j * (H - 1) / 4);
    for (let x = 0; x < W; x += 6 * d) ctx.fillRect(x, yy, d, d);
  }
  const h = S.mhist;
  if (h.length < 2) {
    const why = S.meter && S.meter.result !== 'normal' ? `Only readings in range are charted (this one is ${S.meter.result}).` : 'The chart fills as readings arrive.';
    label(ctx, why, W / 2, H / 2, C.dim, d, 'center', 'middle');
    return;
  }
  let lo = Math.min(...h), hi = Math.max(...h);
  const pad = (hi - lo) * 0.15 || Math.abs(hi) * 0.05 || 1;
  lo -= pad; hi += pad;
  const N = 300;
  const px = i => (W - 1) * (i + N - h.length) / (N - 1);
  const py = v => (hi - v) / (hi - lo) * (H - 1);
  ctx.save();
  ctx.strokeStyle = '#e8eef2';
  ctx.lineWidth = 1.5 * d;
  ctx.shadowColor = 'rgba(180,220,245,0.6)';
  ctx.shadowBlur = 6 * d;
  ctx.beginPath();
  h.forEach((v, i) => (i ? ctx.lineTo(px(i), py(v)) : ctx.moveTo(px(i), py(v))));
  ctx.stroke();
  ctx.restore();
  const u = S.meter?.unit ?? '';
  label(ctx, `${sig(hi - pad)} ${u}`, 4 * d, 4 * d, C.dim, d);
  label(ctx, `${sig(lo + pad)} ${u}`, 4 * d, H - 4 * d, C.dim, d, 'left', 'bottom');
}

function drawGen() {
  const cv = $('#gen-canvas');
  if (!visible(cv)) return;
  const { ctx, W, H, d } = fit(cv);
  const top = 12 * d, bot = H - 16 * d, vmax = 3;
  const vy = v => bot - (v / vmax) * (bot - top);
  ctx.fillStyle = C.grid;
  for (let v = 0; v <= vmax; v += 0.5) {
    const yy = Math.round(vy(v));
    for (let x = 0; x < W; x += 6 * d) ctx.fillRect(x, yy, d, d);
  }
  for (let i = 1; i < 10; i++) {
    const x = Math.round(i * (W - 1) / 10);
    for (let yy = top; yy < bot; yy += 6 * d) ctx.fillRect(x, yy, d, d);
  }
  label(ctx, '3 V', 4 * d, top - 10 * d, C.dim, d);
  label(ctx, '0 V', 4 * d, bot + 3 * d, C.dim, d);
  label(ctx, 'sketch of the shape, not a capture', W - 4 * d, bot + 3 * d, C.dim, d, 'right');

  const wave = target('sg.wave')?.v, f = SHAPES[wave];
  const amp = target('sg.amp')?.n ?? 0;
  const duty = (target('sg.duty')?.n ?? 50) / 100;
  const on = val('sg.output')?.v === true;
  if (!f) return;
  const color = on ? C.gen : C.genDim;
  const periods = 2.5;
  ctx.save();
  ctx.strokeStyle = color;
  ctx.lineWidth = 2 * d;
  ctx.lineJoin = 'round';
  if (on) { ctx.shadowColor = color; ctx.shadowBlur = 8 * d; }
  ctx.beginPath();
  for (let x = 0; x <= W; x += d) {
    const ph = ((x / W) * periods) % 1;
    const yy = vy(f(ph, duty) * amp);
    if (x) ctx.lineTo(x, yy); else ctx.moveTo(x, yy);
  }
  ctx.stroke();
  ctx.restore();
  if (amp > 0) {
    const ya = vy(amp);
    dashed(ctx, 0, ya, W, ya, 'rgba(127,220,149,0.35)', d);
    label(ctx, `${sig(amp, 3)} V`, W - 4 * d, ya - 3 * d, color, d, 'right', 'bottom');
  }
}

// ─── downloads ───────────────────────────────────────────────────────

function saveCapture() {
  if (!S.cap) { toast('No capture to save yet.', false); return; }
  const rows = ['frame_id,channel,index,count,sample_rate_hz,uv_per_div,counts_per_div,head_skip,time_ordered'];
  for (const w of S.cap.waves) {
    const pre = `${w.frame_id},CH${w.channel + 1},`;
    const post = `,${w.sample_rate_hz},${w.uv_per_div},${w.counts_per_div},${w.head_skip},${w.time_ordered}`;
    w.data.forEach((v, i) => rows.push(`${pre}${i},${v}${post}`));
  }
  download(`openscope-capture-${stamp()}.csv`, rows.join('\n') + '\n');
}

function saveMeterLog() {
  const q = s => (/[",\n]/.test(s) ? `"${String(s).replace(/"/g, '""')}"` : s);
  const rows = ['time,update_count,value,unit,display,raw_bcd,decimal_pos,result,ac,autorange,hold,submode'];
  for (const { at, r } of S.mlog) {
    rows.push([at.toISOString(), r.update_count, r.value, q(r.unit), q(r.display), r.raw_bcd, r.decimal_pos, r.result, r.ac, r.autorange, r.hold, r.submode].join(','));
  }
  download(`openscope-meter-${stamp()}.csv`, rows.join('\n') + '\n');
}

// ─── screenshot and device keys ──────────────────────────────────────

async function takeShot() {
  if (S.shot.busy) return;
  S.shot.busy = true;
  const btn = $('#shot');
  btn.disabled = true;
  btn.textContent = 'Taking screenshot…';
  const r = await api('api/screenshot', { scale: 2 });
  S.shot.busy = false;
  btn.disabled = false;
  btn.textContent = 'Take screenshot';
  if (!r) return;
  const blob = await r.blob();
  if (S.shot.url) URL.revokeObjectURL(S.shot.url);
  S.shot.url = URL.createObjectURL(blob);
  const img = $('#lcd-img');
  img.src = S.shot.url;
  img.hidden = false;
  $('#lcd-empty').hidden = true;
  const save = $('#shot-save');
  save.href = S.shot.url;
  save.download = `openscope-${stamp()}.png`;
  save.setAttribute('aria-disabled', 'false');
}

async function press(button, el) {
  el.classList.add('flash');
  setTimeout(() => el.classList.remove('flash'), 180);
  const r = await api('api/press', { button });
  if (r && S.shot.auto) {
    clearTimeout(S.shot.timer);
    S.shot.timer = setTimeout(takeShot, 450);
  }
}

// ─── status line ─────────────────────────────────────────────────────

let toastTimer = 0;
function toast(msg, ok = true) {
  const el = $('#status');
  el.textContent = sentence(msg);
  el.classList.toggle('err', !ok);
  el.classList.add('show');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => el.classList.remove('show'), ok ? 3500 : 8000);
}

// ─── input ───────────────────────────────────────────────────────────

function saveView() {
  store.set('view', { divs: S.view.divs, autofit: S.view.autofit, sel: S.view.sel });
  store.set('shotAuto', S.shot.auto);
}

function setDivs(dir) {
  const steps = [10, 20, 28];
  const i = Math.max(0, Math.min(2, steps.indexOf(S.view.divs) + dir));
  S.view.divs = steps[i];
  saveView();
  renderView();
  drawSoon();
}

function toggleView(k) {
  S.view[k] = !S.view[k];
  saveView();
  renderView();
  drawSoon();
}

function bindRange(el) {
  const name = el.dataset.range;
  const send = throttle(v => setParam(name, v), 120);
  el.addEventListener('input', () => { el._touched = performance.now(); send(el.value); });
}

function bindInputs() {
  document.addEventListener('click', e => {
    const el = e.target.closest('button, a.key');
    if (!el) return;
    if (el.getAttribute('aria-disabled') === 'true') { e.preventDefault(); return; }
    if (el.disabled) return;
    if (e.detail > 0 && el.matches('.key') && !el.closest('form[method="dialog"]')) el.blur(); // keep shortcuts working after a mouse click
    const d = el.dataset;
    if (d.set !== undefined) setParam(d.set, d.value);
    else if (d.toggle) stepParam(d.toggle, 1);
    else if (d.step) stepParam(d.step, +d.delta);
    else if (d.mode) switchMode(d.mode);
    else if (d.press) press(d.press, el);
    else if (d.divs) { S.view.divs = +d.divs; saveView(); renderView(); drawSoon(); }
  });

  document.addEventListener('change', e => {
    const el = e.target.closest('[data-select]');
    if (el) setParam(el.dataset.select, el.value);
  });

  document.addEventListener('keydown', e => {
    const el = e.target.closest?.('[data-input]');
    if (!el) return;
    if (e.key === 'Enter') { setParam(el.dataset.input, el.value); el.blur(); }
    if (e.key === 'Escape') el.blur();
  });

  $$('[data-range]').forEach(bindRange);

  $('#autofit').addEventListener('click', () => toggleView('autofit'));
  $('#freeze').addEventListener('click', () => toggleView('frozen'));
  $('#save-capture').addEventListener('click', saveCapture);
  $('#help-open').addEventListener('click', () => $('#help').showModal());
  $('#meter-reset').addEventListener('click', () => api('api/action', { action: 'meter-reset' }));
  $('#meter-save').addEventListener('click', saveMeterLog);
  $('#meter-clear').addEventListener('click', () => { S.mlog = []; S.mhist = []; renderMeter(); drawSoon(); });
  $('#save-flash').addEventListener('click', () => api('api/action', { action: 'save' }));
  $('#shot').addEventListener('click', takeShot);
  $('#shot-auto').addEventListener('click', () => {
    S.shot.auto = !S.shot.auto;
    $('#shot-auto').classList.toggle('on', S.shot.auto);
    saveView();
  });
  $('#all-settings').addEventListener('toggle', () => { if ($('#all-settings').open) renderTable(); });
  for (const g of $$('.chan')) g.addEventListener('pointerdown', () => { S.view.sel = +g.dataset.ch; saveView(); renderView(); });

  $('#freq-form').addEventListener('submit', e => {
    e.preventDefault();
    const v = $('#freq-input').value.trim();
    if (v) setParam('sg.freq', v);
    $('#freq-input').blur();
  });
  const decade = k => {
    const cur = target('sg.freq')?.n;
    if (!cur) return;
    const next = Math.min(50000, Math.max(1, Math.round(cur * k)));
    if (next === Math.round(cur)) { toast('sg.freq is already at its limit', false); return; }
    setParam('sg.freq', next);
  };
  $('#freq-up').addEventListener('click', () => decade(10));
  $('#freq-down').addEventListener('click', () => decade(0.1));

  const plot = $('#plot');
  plot.addEventListener('pointermove', e => {
    const r = plot.getBoundingClientRect();
    S.view.hover = Math.max(0, Math.min(1, (e.clientX - r.left) / r.width));
    drawSoon();
  });
  plot.addEventListener('pointerleave', () => { S.view.hover = null; drawSoon(); });

  // The live view's keys, while nothing that takes typing has focus.
  document.addEventListener('keydown', e => {
    if (e.metaKey || e.ctrlKey || e.altKey || $('#help').open) return;
    const t = e.target;
    if (t.closest?.('input, select, textarea')) return;
    if (t.closest?.('button, a, summary') && (e.key === ' ' || e.key === 'Enter')) return;
    const ch = `ch${S.view.sel + 1}`;
    const global = {
      '?': () => $('#help').showModal(),
      S: takeShot,
      m: () => switchMode('scope'),
    };
    const scope = {
      ' ': () => stepParam('running', 1),
      ArrowLeft: () => stepParam('timebase', -1),
      ArrowRight: () => stepParam('timebase', 1),
      ArrowUp: () => stepParam(e.shiftKey ? `${ch}.position` : `${ch}.vdiv`, e.shiftKey ? 13 : 1),
      ArrowDown: () => stepParam(e.shiftKey ? `${ch}.position` : `${ch}.vdiv`, e.shiftKey ? -13 : -1),
      x: () => { S.view.sel = 1 - S.view.sel; saveView(); renderView(); },
      1: () => stepParam('ch1.enabled', 1),
      2: () => stepParam('ch2.enabled', 1),
      c: () => setParam(`${ch}.coupling`, target(`${ch}.coupling`)?.v === 'ac' ? 'dc' : 'ac'),
      p: () => stepParam(`${ch}.probe`, 1),
      t: () => stepParam('trig.mode', 1),
      e: () => stepParam('trig.edge', 1),
      s: () => stepParam('trig.source', 1),
      '[': () => stepParam('trig.level', -5),
      ']': () => stepParam('trig.level', 5),
      '+': () => setDivs(1), '=': () => setDivs(1),
      '-': () => setDivs(-1), _: () => setDivs(-1),
      z: () => toggleView('autofit'),
      f: () => toggleView('frozen'),
    };
    const fn = global[e.key] ?? (S.st?.mode === 'scope' ? scope[e.key] : null);
    if (!fn) return;
    e.preventDefault();
    fn();
  });

  new ResizeObserver(drawSoon).observe(document.body);
  window.matchMedia?.('(resolution: 1dppx)').addEventListener?.('change', drawSoon);
}

// ─── start ───────────────────────────────────────────────────────────

function start() {
  const v = store.get('view', {});
  if ([10, 20, 28].includes(v.divs)) S.view.divs = v.divs;
  S.view.autofit = !!v.autofit;
  S.view.sel = v.sel === 1 ? 1 : 0;
  S.shot.auto = !!store.get('shotAuto', false);
  $('#shot-auto').classList.toggle('on', S.shot.auto);
  bindInputs();
  renderView();
  renderPanels();
  renderLink();
  connect();
  setInterval(tick, 500);
}

start();
