// The page behind a charging link: one panel, start and stop. The token is the fragment of the address and only leaves the
// browser as a header.
import { app, h, $, chip, empty, measured, toast, money, ui } from './lib.js';
import { logo } from './icons.js';
import { chargerPanel } from './panel.js';

const REFUSED = {
  busy: 'The charger is in use.', card_refused: 'This card cannot start a charge right now.', rejected: 'The charger rejected it.',
  offline: 'The charger does not answer.', wait: 'One moment, the charger is still busy with the last command.', not_running: 'No charge is running.',
};
const SLACK = 10e3; // for the messages on their way

let token, state, waiting = null, timer, dead = false;

class Invalid extends Error {}

async function call(method, what) {
  const r = await fetch('/charge/' + what, { method, headers: { Authorization: 'Bearer ' + token }, credentials: 'omit', cache: 'no-store' });
  if (r.status === 401) throw new Invalid();
  return { ok: r.ok, body: await r.json() };
}

function fill(...nodes) { $('#view').replaceChildren(...nodes.filter(Boolean)); }

function invalid() {
  dead = true;
  clearTimeout(timer);
  fill(h('div', { class: 'card', 'data-testid': 'invalid' }, empty('This link does not work anymore. Ask for a new one.')));
}

function draw(lost) {
  const s = state;
  if (!s) { if (lost) fill(h('div', { class: 'card' }, empty('No connection. Trying again.'))); return; }
  app.currency = s.currency;
  const c = { status: s.status, since: s.since };
  const starting = waiting?.what === 'start';
  const who = [s.person, s.card].filter(Boolean).join(' · ');
  const cannot = s.refused && `This card cannot start a charge: ${s.refused}.`;
  fill(chargerPanel({ name: s.charger, online: s.online && !lost, session: s.session }, c, {
    id: 'charge',
    owner: (x) => [x.amount_cents != null ? h('div', { class: 'cost' }, measured(money(x.amount_cents), 'cost')) : null, who, x === s.ended && cannot ? h('div', { text: cannot }) : null],
    title: s.busy ? 'In use' : waiting && 'Starting',
    chip: lost ? chip('no connection', 'gray') : s.busy ? chip('in use', 'gray') : starting ? false : s.ended || s.status === 'Finishing' ? chip('finished', 'gray') : null,
    ended: waiting ? null : s.ended,
    idle: s.busy ? 'Another card is charging.' : cannot || (waiting ? 'Waiting for the car.' : s.status === 'Available' ? 'Plug in the car, then start.' : who),
    waiting: waiting && (starting ? 'Starting' : 'Stopping'),
    start: s.busy || cannot ? null : () => command('start', s.wait_s * 1000 + SLACK),
    stop: () => command('stop', 2 * SLACK),
  }));
}

async function poll() {
  clearTimeout(timer);
  if (dead || document.visibilityState !== 'visible') return;
  const t = ui.begin();
  let lost = false;
  try {
    const r = await call('GET', 'status');
    if (!ui.ok(t)) return;
    if (r.ok) state = r.body; else lost = true;
  } catch (e) {
    if (!ui.ok(t)) return;
    if (e instanceof Invalid) return invalid();
    lost = true;
  }
  if (waiting && !lost) {
    if (state.busy || (waiting.what === 'start') === !!state.session) waiting = null;
    else if (Date.now() > waiting.until) {
      toast(waiting.what === 'start' ? 'Nothing started. Is the car plugged in?' : 'The charge is still running.', 'err');
      waiting = null;
    }
  }
  ui.paint(t, () => draw(lost));
  timer = setTimeout(poll, waiting ? 2000 : 5000);
}

async function command(what, wait) {
  const link = token;
  waiting = { what, until: Date.now() + wait };
  ui.end(ui.begin()); // an answer that is on its way shows the time before the command
  draw();
  try {
    const r = await call('POST', what);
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

function open() {
  ui.newRoute();
  token = location.hash.slice(1);
  state = waiting = null;
  dead = false;
  if (/^[\w-]{43}$/.test(token)) poll(); else invalid();
}

$('#brand').replaceChildren(logo(), h('span', { text: 'Plugkeeper' }));
addEventListener('hashchange', open);
document.addEventListener('visibilitychange', poll);
open();
