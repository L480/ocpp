// Pure formatting and parsing helpers (no DOM), shared by the UI and the node tests.
// Fixed, locale independent formats: 2026-12-27 14:05, 18.42 kWh, 6.33 €, 34.36 ct/kWh.

const dec = (v, scale) => {
  const neg = v < 0;
  v = Math.abs(v);
  const p = 10 ** scale;
  const s = String(Math.floor(v / p)) + (scale ? '.' + String(v % p).padStart(scale, '0') : '');
  return neg ? '-' + s : s;
};

export const kwh = (wh) => dec(Math.floor((wh + 5) / 10), 2);
export const kwh3 = (wh) => dec(wh, 3);
export const amount = (cents) => dec(cents, 2);
// average price per kWh in the currency's small unit; none without priced energy
export const avgPrice = (cents, pricedWh) => (pricedWh > 0 ? (cents * 1000 / pricedWh).toFixed(2) : null);
// toast for the answers of "apply recommended"; RebootRequired is accepted, but takes effect after a restart
export function applyToast(results = []) {
  const refused = results.filter((r) => r.status !== 'Accepted' && r.status !== 'RebootRequired').map((r) => r.key);
  const restart = results.some((r) => r.status === 'RebootRequired') ? '. Restart the charger to finish.' : '';
  return refused.length ? { text: 'The charger refused: ' + refused.join(', ') + restart, kind: 'err' } : { text: 'Settings applied' + restart, kind: 'ok' };
}
export const ct = (e4) => dec(e4, 2);
export const duration = (sec) => `${Math.floor(sec / 3600)}:${String(Math.floor((sec % 3600) / 60)).padStart(2, '0')}`;

function parts(iso, tz) {
  const f = new Intl.DateTimeFormat('en-GB', {
    timeZone: tz, hourCycle: 'h23', year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', second: '2-digit', timeZoneName: 'longOffset',
  });
  const o = {};
  for (const p of f.formatToParts(new Date(iso))) o[p.type] = p.value;
  return o;
}

// 2026-12-27 14:05 in the given zone
export function datetime(iso, tz) {
  if (!iso) return '';
  const p = parts(iso, tz);
  return `${p.year}-${p.month}-${p.day} ${p.hour}:${p.minute}`;
}

// 14:05, with the date in front unless ref is on the same day: the end of a session next to its start, or a time compared to now
export function timeNear(iso, ref, tz) {
  const t = datetime(iso, tz);
  return t.slice(0, 10) === dateOnly(ref, tz) ? t.slice(11) : t;
}

export const dateOnly = (iso, tz) => datetime(iso, tz).slice(0, 10);

// a card is valid until the end of this day: the stored instant is the exclusive start of the next one
export const lastDay = (iso, tz) => dateOnly(new Date(Date.parse(iso) - 1).toISOString(), tz);

// 2026-12-27T14:05:00+01:00 in the given zone (CSV)
export function isoLocal(iso, tz) {
  if (!iso) return '';
  const p = parts(iso, tz);
  let off = (p.timeZoneName || '').replace('GMT', '');
  if (off === '') off = '+00:00';
  return `${p.year}-${p.month}-${p.day}T${p.hour}:${p.minute}:${p.second}${off}`;
}

// "34,36" or "34.36" (hundredths per kWh) with up to 2 decimals -> price_e4, or null when invalid
export function parsePriceCt(s) {
  const m = /^\s*(\d{1,4})(?:[.,](\d{1,2}))?\s*(?:ct(?:\/kwh)?)?\s*$/i.exec(String(s));
  if (!m) return null;
  return Number(m[1]) * 100 + Number((m[2] || '').padEnd(2, '0') || 0);
}

// "12,5" kWh with up to 3 decimals -> Wh, or null
export function parseKWh(s) {
  const m = /^\s*(\d{1,7})(?:[.,](\d{1,3}))?\s*(?:kwh)?\s*$/i.exec(String(s));
  if (!m) return null;
  return Number(m[1]) * 1000 + Number((m[2] || '').padEnd(3, '0') || 0);
}

// "+1.20" / "−0.50": energy that changed after billing can go either way
export const signedKwh = (wh) => (wh < 0 ? '\u2212' : '+') + kwh(Math.abs(wh));

// keys of cur whose value differs from orig; forms send nothing else
export function formDiff(orig, cur) {
  const out = {};
  for (const k of Object.keys(cur)) if (JSON.stringify(cur[k]) !== JSON.stringify(orig[k])) out[k] = cur[k];
  return out;
}

export const isLocalMidnight = (iso, tz) => toLocalInput(iso, tz, true).endsWith('T00:00:00');

export const reviewText = {
  start_ts: 'start time implausible', stop_ts: 'end time implausible', estimated: 'end estimated, stop message missing',
  pending: 'saved changes need confirmation', negative: 'meter reading decreased', 'lower-stop': 'end reading lower than an earlier reading', 'no-meter-start': 'start reading missing', 'no-meter-stop': 'end reading missing', 'late-energy': 'energy arrived after billing, check the end reading', relative: 'meter counted per session, converted', extended: 'energy after the end added', orphan: 'stop without a start', 'changed-after-review': 'values changed since you confirmed them', overlap: 'overlaps a neighbouring session (its end or a billed one)', implausible: 'more than 200 kWh in one session',
};

export const stopReason = {
  Local: 'stopped at the charger', Remote: 'stopped remotely', EVDisconnected: 'car unplugged', EmergencyStop: 'emergency stop',
  PowerLoss: 'power loss', HardReset: 'hard reset', SoftReset: 'soft reset', Reboot: 'reboot', DeAuthorized: 'card rejected',
  UnlockCommand: 'connector unlocked', Other: 'other',
};

// SuspendedEV is the normal end of every charge until the car is unplugged, so it must not look like a fault
export const statusText = { SuspendedEV: 'Car full or paused', SuspendedEVSE: 'Paused by charger', Unavailable: 'Out of service' };

// How long the shown power has been flowing: the whole session, or while paused only the pause ("0.0 kW for 2:55 h" would be wrong)
export function powerSeconds(session, connector, now) {
  const paused = connector?.status?.startsWith('Suspended') && Date.parse(connector.since);
  return paused ? Math.max(0, Math.floor((now - paused) / 1000)) : session.duration_s;
}

// The session's time without its pauses (car full, limit reached, not started yet). Only 5 minutes or more without new energy
// count as a pause: a meter with coarse steps does not move with every sample
export function chargingSeconds(x) {
  const start = Date.parse(x.started_at), end = start + x.duration_s * 1000;
  const points = (x.meter_values || []).map((m) => ({ t: Date.parse(m.ts), wh: m.energy_wh, w: m.power_w }))
    .filter((p) => p.wh >= 0 && p.t > start && p.t < end);
  let wh = x.meter_start_wh ?? points[0]?.wh ?? 0, since = start, last = start, paused = 0;
  const close = () => { if (last - since >= 300e3) paused += last - since; };
  for (const p of [...points, { t: end, wh: x.meter_stop_wh ?? points.at(-1)?.wh ?? wh }]) {
    if (p.wh > wh || p.w > 100) {
      close();
      since = p.t;
      wh = Math.max(wh, p.wh);
    }
    last = p.t;
  }
  close();
  return Math.round(x.duration_s - paused / 1000);
}

// value for <input type="datetime-local"> in the given zone; with seconds when asked (step="1" inputs)
export function toLocalInput(iso, tz, seconds = false) {
  if (!iso) return '';
  const p = parts(iso, tz);
  return `${p.year}-${p.month}-${p.day}T${p.hour}:${p.minute}` + (seconds ? ':' + p.second : '');
}

const offsetMs = (t, tz) => {
  const p = parts(new Date(t).toISOString(), tz);
  return Date.UTC(+p.year, +p.month - 1, +p.day, +p.hour, +p.minute, +p.second) - Math.floor(t / 1000) * 1000;
};

// "2026-12-27T14:05" or "...:05:30" in the given zone -> UTC ISO string. A local time that happens twice (clocks going
// back) is ambiguous: the offset of `original` (the instant the field showed before) decides, else the first one.
export function fromLocalInput(local, tz, original) {
  const m = /^(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d)(?::(\d\d))?$/.exec(local);
  if (!m) return null;
  const naive = Date.UTC(+m[1], +m[2] - 1, +m[3], +m[4], +m[5], +(m[6] || 0));
  const want = local;
  const cands = [];
  for (const o of new Set([offsetMs(naive - 86400000, tz), offsetMs(naive + 86400000, tz)])) {
    const t = naive - o;
    if (offsetMs(t, tz) === o && toLocalInput(new Date(t).toISOString(), tz, local.length > 16) === want) cands.push(t);
  }
  cands.sort((a, b) => a - b);
  let t;
  if (cands.length === 2 && original) {
    const o0 = offsetMs(Date.parse(original), tz);
    t = cands.find((c) => offsetMs(c, tz) === o0) ?? cands[0];
  } else if (cands.length) {
    t = cands[0];
  } else { // inside the gap of the spring change: the clock jumps forward, so use the offset from before it
    t = naive - offsetMs(naive - 86400000, tz);
  }
  return new Date(t).toISOString();
}

// The fields of a session edit the user really changed; everything else stays as the server has it.
export function sessionPatch(x, f, tz) {
  const b = {};
  if ((f.person ? Number(f.person) : null) !== (x.person_id ?? null)) b.person_id = f.person ? Number(f.person) : null;
  if (f.note !== x.note) b.note = f.note;
  if (f.fix) {
    const sec = (v) => (v && v.length === 16 ? v + ':00' : v); // browsers leave out zero seconds
    const start = sec(f.start), stop = sec(f.stop);
    const corrected = (k) => k in (x.reported || {}); // only a correction can be dropped by clearing its field
    for (const [k, txt, now] of [['meter_start_wh', f.m0, x.meter_start_wh], ['meter_stop_wh', f.m1, x.meter_stop_wh]]) {
      const v = txt === '' ? null : parseKWh(txt);
      if (txt !== '' && v == null) { b.invalid = true; continue; }
      if (v === null && now != null) { if (corrected(k)) b[k] = null; else b.required = true; continue; }
      if (v !== (now ?? null) && !(v == null && now == null)) b[k] = v;
    }
    if (start !== toLocalInput(x.started_at, tz, true)) { if (start) b.started_at = fromLocalInput(start, tz, x.started_at) || undefined; else if (corrected('started_at')) b.started_at = ''; else b.required = true; }
    if (stop !== toLocalInput(x.stopped_at, tz, true)) { if (stop) b.stopped_at = fromLocalInput(stop, tz, x.stopped_at) || undefined; else if (corrected('stopped_at')) b.stopped_at = ''; else b.required = true; }
  }
  return b;
}

export const priceSource = { card: 'card price', person: 'person price', default: 'default price', tariff: 'dynamic price, average', statement: 'frozen on the statement' };

// The address to type into the charger: the browser's own host only if it is a private, non-loopback IP address;
// behind a name or a proxy the server cannot know which address the charger reaches it on.
export function chargerURL(hostname, port) {
  const v4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(hostname);
  const [a, b] = v4 ? [Number(v4[1]), Number(v4[2])] : [-1, -1];
  const privateIP = v4 && v4.slice(1).every((n) => Number(n) <= 255) && (a === 10 || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168));
  return privateIP ? { url: `ws://${hostname}:${port}`, hint: '' }
    : { url: `ws://<LAN address of this host>:${port}`, hint: 'Use the address of the machine this runs on in your network; this page was opened through another name.' };
}

// What a card gets on a charger, the same rule as the server: the highest it may draw and what applies without a choice.
export function currentRule(cardMax, cardDefault, chargerMax) {
  const set = [cardDefault, cardMax, chargerMax].filter((v) => v != null);
  const highest = Math.min(chargerMax ?? 32, cardMax ?? 80);
  return { highest, default: set.length ? Math.min(highest, ...set) : null };
}

// The options of a current select: "" is what applies without a choice, then the highest down to 6 A. A chosen value that
// is out of the range (0 = paused, or a maximum lowered later) stays selectable so the select shows the truth.
export function currentOptions({ highest, default: dflt, chosen = null }) {
  const out = [{ value: '', text: dflt != null ? `Default (${dflt} A)` : 'No limit' }];
  const list = [];
  for (let a = highest; a >= 6; a--) list.push(a);
  if (chosen != null && !list.includes(chosen)) list.push(chosen);
  list.sort((a, b) => b - a);
  for (const a of list) out.push({ value: String(a), text: a === 0 ? 'Paused' : `${a} A` });
  return { options: out, selected: chosen == null ? '' : String(chosen) };
}

// The options of the "stop after" select: no limit, then 5 to 100 kWh in steps of 5, only above what is charged already.
// A value that was set through the API stays selectable. Values are Wh. costs is the server's {approx, items: [{energy_wh,
// amount_cents}]}: what the whole charge costs if it stops there, shown behind the amount; money formats cents.
export const wholeKwh = (wh) => (wh % 1000 === 0 ? wh / 1000 : kwh(wh)) + ' kWh';
export function stopAfterOptions({ charged = 0, chosen = null, costs = null, money = amount }) {
  const list = [];
  for (let k = 5; k <= 100; k += 5) if (k * 1000 > charged) list.push(k * 1000);
  if (chosen != null && !list.includes(chosen)) list.push(chosen);
  list.sort((a, b) => a - b);
  const price = (wh) => {
    const c = costs?.items?.find((i) => i.energy_wh === wh);
    return c ? ` (${costs.approx ? '≈ ' : ''}${money(c.amount_cents)})` : '';
  };
  const text = (wh) => wholeKwh(wh) + price(wh);
  return { options: [{ value: '', text: 'No limit' }, ...list.map((wh) => ({ value: String(wh), text: text(wh) }))], selected: chosen == null ? '' : String(chosen) };
}

// Held back by the card's schedule: the limit is 0 although nobody asked for a pause. A charger that refuses it keeps charging.
export const pausedBySchedule = (c) => !!c && c.limit === 0 && c.chosen !== 0 && !!c.schedule && !c.ignore_schedule && !['rejected', 'not_supported', 'mismatch'].includes(c.state);

// Phase readings of a session as rows. x.phases are the last readings, x.meter_values the history; a running charge shows the
// current reading and the highest so far, a finished one only the highest.
export function phaseRows(x, running) {
  const mv = x.meter_values || [];
  const rows = [];
  for (const p of x.phases || []) {
    const i = Number(p.phase.slice(1)) - 1;
    const cur = [p.current_ma, ...mv.map((m) => (m.current_ma || [])[i])].filter((v) => v != null);
    const volt = [p.voltage_mv, ...mv.map((m) => (m.voltage_mv || [])[i])].filter((v) => v != null);
    const a = (ma) => (ma / 1000).toFixed(1) + ' A';
    const v = (mv_) => Math.round(mv_ / 1000);
    const range = volt.length ? (v(Math.min(...volt)) === v(Math.max(...volt)) ? `${v(Math.max(...volt))} V` : `${v(Math.min(...volt))} to ${v(Math.max(...volt))} V`) : null;
    const top = cur.length ? 'up to ' + a(Math.max(...cur)) : null;
    if (running) {
      rows.push({ phase: p.phase, main: [p.current_ma != null ? a(p.current_ma) : null, p.voltage_mv != null ? v(p.voltage_mv) + ' V' : null].filter(Boolean).join(' · ') || '–', small: [top, range].filter(Boolean).join(' · ') });
    } else {
      rows.push({ phase: p.phase, main: top || '–', small: range || '' });
    }
  }
  return rows;
}

export const DAYS = ['mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun'];
const dayName = (d) => d[0].toUpperCase() + d.slice(1);

// Mon to Fri, Mon, Wed: runs of three or more days are shortened; no days or all seven give ''
export function daysText(days) {
  const on = DAYS.filter((d) => (days || []).includes(d));
  if (!on.length || on.length === 7) return '';
  const out = [];
  for (let i = 0; i < on.length;) {
    let j = i;
    while (j + 1 < on.length && DAYS.indexOf(on[j + 1]) === DAYS.indexOf(on[j]) + 1) j++;
    if (j - i >= 2) out.push(`${dayName(on[i])} to ${dayName(on[j])}`);
    else for (let k = i; k <= j; k++) out.push(dayName(on[k]));
    i = j + 1;
  }
  return out.join(', ');
}

export const scheduleText = (s) => [daysText(s.days), `${s.from} to ${s.to}`].filter(Boolean).join(' ');

// The start button while the schedule is closed: "Start at 22:00" or, more than a day ahead, "Start Fri 22:00".
export function startText(cur, now, tz) {
  const t = cur.changes_at ? nextStartText(cur.changes_at, now, tz) : cur.schedule.from;
  return (/^\d/.test(t) ? 'Start at ' : 'Start ') + t;
}

// The next start of a schedule from changes_at: the time, with the weekday when it is not within the next 24 hours.
export function nextStartText(iso, now, tz) {
  const time = datetime(iso, tz).slice(11);
  const ahead = Date.parse(iso) - now;
  if (ahead < 24 * 3600e3) return time;
  return new Date(iso).toLocaleDateString('en', { weekday: 'short', timeZone: tz }) + ' ' + time;
}
