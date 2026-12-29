// CSV built in the browser from the JSON API: RFC 4180, comma, decimal point, UTF-8 BOM, ISO dates.
import { kwh, kwh3, amount, ct, duration, isoLocal, reviewText } from './format.mjs';

// neutralise spreadsheet formulas in user-controlled text
export const guard = (s) => (/^[=+\-@]/.test(s) ? "'" + s : s);

const quote = (s) => (/[",\r\n]/.test(s) ? '"' + s.replace(/"/g, '""') + '"' : s);

// cells: strings are text (guarded), {n: '18.42'} are numbers
export function toCSV(header, rows) {
  const line = (r) => r.map((c) => (c == null ? '' : typeof c === 'object' ? c.n : quote(guard(String(c))))).join(',');
  return '\uFEFF' + [header.map(quote).join(','), ...rows.map(line)].join('\r\n') + '\r\n';
}

const num = (s) => (s == null ? '' : { n: s });
const opt = (v, f) => (v == null ? '' : { n: f(v) });

const sessionHeader = (cur) => ['ID', 'Person', 'Card', 'Charger', 'Start', 'End', 'Duration (h:mm)', 'Meter start (kWh)', 'Meter end (kWh)', 'Energy (kWh)',
  `Price (${cur.unit})`, `Amount (${cur.code})`, 'State', 'Statement', 'Review', 'Note'];

const stateText = { active: 'running', completed: 'completed', estimated: 'estimated' };

// items arrive newest first; the file reads oldest first
export function sessionsCSV(items, tz, cur) {
  const rows = [...items].reverse().map((x) => [
    { n: String(x.id) }, x.person_name, x.card_label, x.charge_point_name, isoLocal(x.started_at, tz), isoLocal(x.stopped_at, tz), duration(x.duration_s),
    opt(x.meter_start_wh, kwh3), opt(x.meter_stop_wh ?? (x.state === 'active' ? x.last_meter_wh : null), kwh3), num(kwh(x.energy_wh)),
    opt(x.price_e4, ct), opt(x.amount_cents, amount), stateText[x.state] || x.state, x.statement_number,
    (x.review_reasons || []).map((c) => reviewText[c] || c).join('; '), x.note,
  ]);
  return toCSV(sessionHeader(cur), rows);
}

const statementHeader = (cur) => ['Start', 'End', 'Duration (h:mm)', 'Card', 'Charger', 'Meter start (kWh)', 'Meter end (kWh)', 'Energy (kWh)', `Price (${cur.unit})`, `Amount (${cur.code})`];

// a statement is exported from its frozen lines, with a total row
export function statementCSV(st, tz, cur) {
  const rows = st.items.map((it) => [
    isoLocal(it.started_at, tz), isoLocal(it.stopped_at, tz), duration(it.stopped_at ? Math.round((Date.parse(it.stopped_at) - Date.parse(it.started_at)) / 1000) : 0),
    it.card_label, it.charge_point_name, opt(it.meter_start_wh, kwh3), opt(it.meter_stop_wh, kwh3), num(kwh(it.energy_wh)), num(ct(it.price_e4)), num(amount(it.amount_cents)),
  ]);
  rows.push([`Total ${st.number} (${st.count} sessions)`, '', '', '', '', '', '', num(kwh(st.total_wh)), '', num(amount(st.total_cents))]);
  return toCSV(statementHeader(cur), rows);
}

export function fileName(kind, a, b) {
  const safe = (s) => String(s || '').replace(/[^0-9A-Za-z_-]/g, '');
  if (kind === 'statement') return `statement_${safe(a)}.csv`;
  return `sessions_${safe(a) || 'all'}_${safe(b) || 'all'}.csv`;
}
