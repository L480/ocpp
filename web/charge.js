// The page behind a charging link: one panel, start and stop. The token is the fragment of the address and only leaves the
// browser as a header.
import { app, h, $, F, field, chip, empty, measured, swap, toast, money, perKwh, ui } from './lib.js';
import { logo } from './icons.js';
import { chargerPanel, currentSelect, stopAfterSelect, selects, advanced } from './panel.js';

const REFUSED = {
  busy: 'The charger is in use.', card_refused: 'This card cannot charge right now.', rejected: 'The charger rejected the request.', invalid: 'This value is not allowed.',
  offline: 'The charger does not answer.', wait: 'One moment, the charger is still processing the last request.', not_running: 'The car is not charging.',
};
const SLACK = 10e3; // for the messages on their way

let token, state, waiting = null, timer, polls = 0, dead = false, picked = null, pickedStop = null; // picked, pickedStop: the current and the energy to stop at for the next start

class Invalid extends Error {}

async function call(method, what, body) {
  const headers = { Authorization: 'Bearer ' + token };
  if (body) headers['Content-Type'] = 'application/json';
  const r = await fetch('/charge/' + what, { method, headers, body: body && JSON.stringify(body), credentials: 'omit', cache: 'no-store' });
  if (r.status === 401) throw new Invalid();
  return { ok: r.ok, body: await r.json() };
}

function fill(...nodes) { swap($('#view'), ...nodes.filter(Boolean)); }

function invalid() {
  dead = true;
  clearTimeout(timer);
  fill(h('div', { class: 'card', 'data-testid': 'invalid' }, empty('This link no longer works. Ask for a new one.')));
}

function draw(lost) {
  const s = state;
  if (!s) { if (lost) fill(h('div', { class: 'card' }, empty('No connection. Trying again.'))); return; }
  app.currency = s.currency;
  app.tz = s.tz;
  const c = { status: s.status, since: s.since };
  const starting = waiting?.what === 'start';
  const who = [s.person, s.card].filter(Boolean).join(' · ');
  const cur = s.current;
  const cannot = s.refused && `This card cannot charge: ${s.refused}.`;
  const out = s.status === 'Unavailable';
  const closed = !s.session && !s.busy && !cannot && !out && F.pausedBySchedule(cur);
  fill(chargerPanel({ name: s.charger, online: s.online && !lost, session: s.session && { ...s.session, current: cur }, stop_after_costs: s.stop_after_costs }, c, {
    id: 'charge',
    owner: (x) => [x.amount_cents != null ? h('div', { class: 'cost' }, measured(money(x.amount_cents), 'cost')) : null, who, x === s.ended && cannot ? h('div', { text: cannot }) : null],
    title: s.busy ? 'In use' : waiting && 'Starting',
    chip: lost ? chip('no connection', 'gray') : s.busy ? chip('in use', 'gray') : starting ? false : s.ended || s.status === 'Finishing' ? chip('finished', 'gray') : null,
    ended: waiting ? null : s.ended,
    idle: s.busy ? 'Another card is charging.' : [who && h('div', { 'data-testid': 'who', text: who }),
      out ? 'This charger is out of service.' : cannot || (waiting ? 'Waiting for the car.' : s.status === 'Available' ? 'Plug in the car, then start.' : null)],
    price: s.price && s.online && !lost && !cannot && !out ? perKwh(s.price.price_e4) + (s.price.dynamic ? ' right now' : '') : null,
    simple: true,
    waiting: waiting && (starting ? 'Starting' : 'Stopping'),
    pick: !s.session && !s.busy && !cannot && !waiting && !out
      ? advanced(selects(cur && field('Maximum current', currentSelect({ highest: cur.highest, default: cur.default, chosen: picked }, (v) => { picked = v; poll(); }, 'pick-current')),
        field('Stop after', stopAfterSelect(0, pickedStop, (v) => { pickedStop = v; poll(); }, 'pick-stop-after', s.stop_after_costs))), picked, pickedStop) : null,
    stopAfter: (v) => stopAfter(v),
    schedule: closed ? (cur.schedule.days ? 'Scheduled ' : 'Scheduled from ') + F.scheduleText(cur.schedule) : null,
    startText: closed ? F.startText(cur, Date.now(), app.tz) : null,
    now: closed && !cur.schedule.enforced ? () => command('start', s.wait_s * 1000 + SLACK, { ...choice(), ignore_schedule: true }) : null,
    change: cur ? (b) => change(b) : null,
    start: s.busy || cannot || out ? null : () => command('start', s.wait_s * 1000 + SLACK, choice()),
    stop: () => command('stop', 2 * SLACK),
  }));
}

async function poll() {
  clearTimeout(timer);
  if (dead || document.visibilityState !== 'visible') return;
  const t = ui.begin(), n = ++polls;
  const later = () => { if (n === polls && !dead) timer = setTimeout(poll, 2000); }; // a list is open: keep trying, unless a newer poll does
  let lost = false;
  try {
    const r = await call('GET', 'status' + (picked != null && !state?.session ? '?max_current=' + picked : '')); // the price list follows the current that is picked
    if (!ui.ok(t)) return later();
    if (r.ok) state = r.body; else lost = true;
  } catch (e) {
    if (!ui.ok(t)) return later();
    if (e instanceof Invalid) return invalid();
    lost = true;
  }
  if (waiting && !lost) {
    if (state.busy || (waiting.what === 'start') === !!state.session) waiting = null;
    else if (Date.now() > waiting.until) {
      toast(waiting.what === 'start' ? 'Charging did not start. Is the car plugged in?' : 'The car is still charging.', 'err');
      waiting = null;
    }
  }
  ui.paint(t, () => draw(lost));
  timer = setTimeout(poll, waiting ? 2000 : 5000);
}

async function command(what, wait, body) {
  const link = token;
  waiting = { what, until: Date.now() + wait };
  ui.end(ui.begin()); // an answer that is on its way shows the time before the command
  draw();
  try {
    const r = await call('POST', what, body);
    if (link !== token) return; // another link was opened in this tab
    if (!r.ok) {
      waiting = null;
      toast(REFUSED[r.body.result] || 'Something went wrong. Try again.', 'err');
    }
  } catch (e) {
    if (link !== token) return;
    if (e instanceof Invalid) return invalid();
    waiting = null;
    toast('No connection. Try again.', 'err');
  }
  poll();
}

const choice = () => (picked == null && pickedStop == null ? undefined : { ...(picked != null && { max_current: picked }), ...(pickedStop != null && { stop_after_wh: pickedStop }) });

// stop after of the running charge: only stored by the backend, so the answer comes with the call
async function stopAfter(v) {
  const link = token;
  try {
    const r = await call('POST', 'stop-after', { stop_after_wh: v });
    if (link !== token) return;
    if (r.ok) toast('Stop after changed');
    else toast(REFUSED[r.body.result] || 'Something went wrong. Try again.', 'err');
  } catch (e) {
    if (link !== token) return;
    if (e instanceof Invalid) return invalid();
    toast('No connection. Try again.', 'err');
  }
  poll();
}

// a change of the running current: no waiting for the charger, the answer comes with the call
async function change(body) {
  const link = token;
  try {
    const r = await call('POST', 'current', body);
    if (link !== token) return;
    if (r.ok) toast('Current changed');
    else toast(REFUSED[r.body.result] || 'Something went wrong. Try again.', 'err');
  } catch (e) {
    if (link !== token) return;
    if (e instanceof Invalid) return invalid();
    toast('No connection. Try again.', 'err');
  }
  poll();
}

function open() {
  ui.newRoute();
  token = location.hash.slice(1);
  state = waiting = picked = pickedStop = null;
  dead = false;
  if (/^[\w-]{43}$/.test(token)) poll(); else invalid();
}

$('#brand').replaceChildren(logo(), h('span', { text: 'Plugkeeper' }));
addEventListener('hashchange', open);
document.addEventListener('visibilitychange', poll);
open();
