// Two small SVG charts: a 12-month stacked bar per person and a power curve.
import { h, F, kwh } from './lib.js';

const NS = 'http://www.w3.org/2000/svg';
const el = (tag, attrs = {}, ...kids) => {
  const e = document.createElementNS(NS, tag);
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  e.append(...kids);
  return e;
};

function niceMax(v) {
  if (v <= 0) return 10;
  const p = 10 ** Math.floor(Math.log10(v));
  for (const m of [1, 2, 2.5, 5, 10]) if (v <= m * p) return m * p;
  return 10 * p;
}

// redraws the svg whenever the container width changes so text keeps its size
function responsive(build) {
  const box = h('div', { class: 'plot' });
  let w = 0;
  new ResizeObserver(() => {
    const nw = Math.round(box.clientWidth);
    if (!nw || nw === w) return;
    w = nw;
    box.replaceChildren(build(nw));
  }).observe(box);
  return box;
}

let tip;
function showTip(ev, lines) {
  if (!tip) { tip = h('div', { class: 'tip' }); document.body.append(tip); }
  tip.replaceChildren(...lines.map((l) => h('div', { text: l })));
  tip.hidden = false;
  const w = tip.offsetWidth;
  tip.style.left = Math.max(4, Math.min(innerWidth - w - 4, ev.clientX + 12)) + 'px';
  tip.style.top = Math.max(4, ev.clientY - tip.offsetHeight - 10) + 'px';
}
const hideTip = () => { if (tip) tip.hidden = true; };

const monthLabel = (k) => ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'][Number(k.slice(5)) - 1];

// months: {keys: ['2026-01', ...], people: [{person_id, name, energy_wh: [..12]}]}
export function personColor(months, id) {
  const slot = months.people.map((p) => p.person_id).filter(Boolean).sort((a, b) => a - b).indexOf(id);
  return 'c' + (slot < 0 || slot >= 7 ? 8 : slot + 1);
}

export function monthsChart(months) {
  const keys = months.keys;
  const slots = [];
  let other = null;
  const people = [...months.people].sort((a, b) => a.person_id - b.person_id);
  for (const p of people) {
    const cls = personColor(months, p.person_id);
    if (cls !== 'c8') slots.push({ name: p.name, cls, wh: p.energy_wh });
    else {
      other = other || { name: p.person_id === 0 ? 'Unassigned' : 'Other', cls: 'c8', wh: Array(keys.length).fill(0) };
      if (p.person_id !== 0) other.name = 'Other';
      p.energy_wh.forEach((v, i) => { other.wh[i] += v; });
    }
  }
  if (other) slots.push(other);
  const totals = keys.map((_, i) => slots.reduce((a, s) => a + s.wh[i], 0));
  const max = niceMax(Math.max(...totals) / 1000);
  const build = (W) => {
  const H = Math.round(Math.max(190, Math.min(260, W * 0.4))), L = 36, B = 24, T = 8, R = 6;
  const pw = W - L - R, ph = H - T - B, cw = pw / keys.length, bw = Math.min(34, cw - 8);
  const y = (kwhv) => T + ph - (kwhv / max) * ph;
  const svg = el('svg', { viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': 'Energy per month and person', 'data-testid': 'month-chart' });
  for (let i = 0; i <= 4; i++) {
    const v = (max / 4) * i;
    svg.append(el('line', { class: 'grid', x1: L, x2: W - R, y1: y(v), y2: y(v) }), el('text', { class: 'ax', x: L - 6, y: y(v) + 4, 'text-anchor': 'end' }, String(+v.toFixed(1))));
  }
  keys.forEach((k, i) => {
    const x = L + cw * i + (cw - bw) / 2;
    let acc = 0;
    const live = slots.map((s, si) => ({ s, si })).filter(({ s }) => s.wh[i] > 0);
    live.forEach(({ s }, n) => {
      const y0 = y(acc / 1000), y1 = y((acc + s.wh[i]) / 1000);
      acc += s.wh[i];
      const hh = Math.max(0, y0 - y1 - (n < live.length - 1 || live.length > 1 ? 2 : 0));
      const top = n === live.length - 1;
      if (hh <= 0) return;
      if (top && hh > 6) { // rounded data end
        const r = 4, yy = y1;
        svg.append(el('path', { class: 'seg ' + s.cls, d: `M${x},${yy + hh}V${yy + r}Q${x},${yy} ${x + r},${yy}H${x + bw - r}Q${x + bw},${yy} ${x + bw},${yy + r}V${yy + hh}Z` }));
      } else svg.append(el('rect', { class: 'seg ' + s.cls, x, y: y1 + (y0 - y1 - hh), width: bw, height: hh }));
    });
    svg.append(el('text', { class: 'ax', x: x + bw / 2, y: H - 7, 'text-anchor': 'middle' }, cw < 26 ? monthLabel(k)[0] : monthLabel(k)));
    const hit = el('rect', { x: L + cw * i, y: T, width: cw, height: ph + B, fill: 'transparent', 'data-month': k });
    const lines = () => [k, ...slots.filter((s) => s.wh[i] > 0).map((s) => `${s.name}: ${kwh(s.wh[i])}`), `Total: ${kwh(totals[i])}`];
    hit.addEventListener('pointermove', (ev) => showTip(ev, lines()));
    hit.addEventListener('pointerleave', hideTip);
    svg.append(hit);
  });
  return svg;
  };
  const legend = h('div', { class: 'legend' }, slots.map((s) => h('span', {}, h('i', { class: s.cls }), s.name)));
  const table = h('details', { 'data-open': 'chart' }, h('summary', { text: 'Show as table' }),
    h('div', { class: 'scroll' }, h('table', {},
      h('thead', {}, h('tr', {}, h('th', { text: 'Month' }), slots.map((s) => h('th', { class: 'r', text: s.name })), h('th', { class: 'r', text: 'Total' }))),
      h('tbody', {}, keys.map((k, i) => h('tr', {}, h('td', { text: k }), slots.map((s) => h('td', { class: 'r num', text: F.kwh(s.wh[i]) })), h('td', { class: 'r num', text: F.kwh(totals[i]) })))))));
  return h('div', { class: 'chart monthly' }, responsive(build), slots.length ? legend : null, table);
}

// points: [{ts, power_w, energy_wh}]
export function powerChart(points, tz) {
  const pts = points.filter((p) => p.power_w != null);
  if (pts.length < 2) return null;
  const t0 = Date.parse(pts[0].ts), t1 = Date.parse(pts[pts.length - 1].ts);
  const span = Math.max(1, t1 - t0);
  const max = niceMax(Math.max(...pts.map((p) => p.power_w)) / 1000);
  const build = (W) => {
  const H = 190, L = 36, B = 24, T = 8, R = 8;
  const x = (t) => L + ((t - t0) / span) * (W - L - R);
  const y = (kw) => T + (H - T - B) * (1 - kw / max);
  const svg = el('svg', { viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': 'Charging power over time', 'data-testid': 'power-chart' });
  for (let i = 0; i <= 4; i++) {
    const v = (max / 4) * i;
    svg.append(el('line', { class: 'grid', x1: L, x2: W - R, y1: y(v), y2: y(v) }), el('text', { class: 'ax', x: L - 6, y: y(v) + 4, 'text-anchor': 'end' }, String(+v.toFixed(1))));
  }
  const d = pts.map((p, i) => `${i ? 'L' : 'M'}${x(Date.parse(p.ts)).toFixed(1)},${y(p.power_w / 1000).toFixed(1)}`).join('');
  svg.append(el('path', { class: 'area', d: `${d}L${x(t1)},${y(0)}L${x(t0)},${y(0)}Z` }), el('path', { class: 'line', d }));
  const iso = (t) => new Date(t).toISOString();
  const from = F.dateOnly(iso(t0), tz) === F.dateOnly(iso(t1), tz) ? 11 : 0; // the date too when the charge runs past midnight
  const at = (t) => F.datetime(iso(t), tz).slice(from);
  svg.append(el('text', { class: 'ax', x: L, y: H - 7 }, at(t0)), el('text', { class: 'ax', x: W - R, y: H - 7, 'text-anchor': 'end' }, at(t1)), el('text', { class: 'ax', x: L, y: T + 2 }, 'kW'));
  const hit = el('rect', { x: L, y: T, width: W - L - R, height: H - T - B, fill: 'transparent' });
  hit.addEventListener('pointermove', (ev) => {
    const r = svg.getBoundingClientRect();
    const t = t0 + ((ev.clientX - r.left) / r.width * W - L) / (W - L - R) * span;
    const p = pts.reduce((a, b) => (Math.abs(Date.parse(b.ts) - t) < Math.abs(Date.parse(a.ts) - t) ? b : a));
    showTip(ev, [at(Date.parse(p.ts)), `${(p.power_w / 1000).toFixed(1)} kW`, kwh(p.energy_wh)]);
  });
  hit.addEventListener('pointerleave', hideTip);
  svg.append(hit);
  return svg;
  };
  return h('div', { class: 'chart' }, responsive(build));
}
