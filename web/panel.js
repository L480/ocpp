// The panel of one charger: on the overview and behind a charging link.
import { h, chip, measured, kwh, dt, F, field } from './lib.js';

export const statusChip = (s, online) => chip(F.statusText[s] || s || 'Unknown', !online ? 'gray' : { Available: 'ok', Charging: 'ok', Preparing: '', SuspendedEV: 'gray', SuspendedEVSE: 'warn', Finishing: '', Faulted: 'bad', Unavailable: 'gray' }[s] || 'gray');

export const connector = (cp) => cp.connectors?.find((k) => k.id === 1) || cp.connectors?.[0];

// A select for the current. rule: {highest, default, chosen}; onchange gets the number, null for the default and 0 for a pause.
// It lets go of the focus after a change, or the refresh of the page would wait for it.
export function currentSelect(rule, onchange, id = 'current') {
  const { options, selected } = F.currentOptions(rule);
  const sel = h('select', { 'data-testid': id, 'aria-label': 'Maximum current', onchange: () => { sel.blur(); onchange(sel.value === '' ? null : Number(sel.value)); } },
    options.map((o) => h('option', { value: o.value, text: o.text })));
  sel.value = selected;
  return sel;
}

// cp: name, online, seen, session; c: the connector (status, since)
// opt: owner(session), idle, title, chip (false: none), start(), stop(session), details(session), waiting (text on the disabled button),
// ended (a session that is over but still shown),
// change(body) sends a change of the running current ({max_current} or {ignore_schedule: true}); pick() the current that a
// start would use; schedule (idle: the text of a closed schedule), startText, now() starts at once and ignores the schedule
export function chargerPanel(cp, c, opt) {
  const x = cp.session;
  const body = [];
  const cur = x && x.current;
  const asleep = F.pausedBySchedule(cur);
  const start = () => (cp.online && opt.start ? h('div', { class: 'row end' }, h('button', { class: 'btn start', 'data-testid': 'start', disabled: !!opt.waiting, text: opt.waiting || opt.startText || 'Start charging', onclick: opt.start })) : null);
  const begin = () => [opt.pick, opt.schedule && h('div', { class: 'sub', 'data-testid': 'schedule', text: opt.schedule }), start(),
    opt.schedule && opt.now && cp.online ? h('div', { class: 'row end' }, h('button', { class: 'btn ghost', 'data-testid': 'start-now', disabled: !!opt.waiting, text: 'Charge now', onclick: opt.now })) : null];
  if (!x && opt.ended) {
    body.push(h('div', { class: 'row between readings', 'data-testid': 'ended' },
      h('div', {}, measured(kwh(opt.ended.energy_wh)), h('div', { class: 'sub' }, opt.owner(opt.ended))),
      h('div', { class: 'r sub', text: 'finished after ' + F.duration(opt.ended.duration_s) + ' h' })), begin());
  } else if (x) {
    body.push(h('div', { class: 'row between readings' },
      h('div', {}, measured(kwh(x.energy_wh), 'live-kwh'), h('div', { class: 'sub' }, opt.owner(x))),
      h('div', { class: 'r' }, measured(x.power_w != null ? (x.power_w / 1000).toFixed(1) + ' kW' : '– kW', 'live-kw'), h('div', { class: 'sub', text: 'for ' + F.duration(F.powerSeconds(x, c, Date.now())) + ' h' }))));
    if (cur && (opt.change || cur.state === 'not_supported')) {
      if (opt.change) body.push(asleep
        ? h('div', { class: 'row between', 'data-testid': 'paused' }, h('span', { text: 'Paused until ' + cur.schedule.from }),
          cur.schedule.enforced ? null : h('button', { class: 'btn small', 'data-testid': 'charge-now', text: 'Charge now', onclick: () => opt.change({ ignore_schedule: true }) }))
        : field('Maximum current', currentSelect({ highest: cur.highest, default: cur.default, chosen: cur.chosen }, (v) => opt.change({ max_current: v }))));
      const note = cur.state === 'rejected' ? 'The charger rejected this current.'
        : cur.state === 'not_supported' ? 'This charger does not support current limits.'
        : cur.schedule && !cur.ignore_schedule && !asleep && cur.limit > 0 && cur.changes_at ? 'Pauses at ' + cur.schedule.to : null;
      if (note) body.push(h('div', { class: 'sub', 'data-testid': 'current-note', text: note }));
    }
    body.push(h('div', { class: 'row end' },
      opt.details ? h('a', { class: 'btn ghost', href: opt.details(x), text: 'Details' }) : null,
      h('button', { class: 'btn danger', 'data-testid': 'stop', disabled: !cp.online || !!opt.waiting, text: opt.waiting || 'Stop charging', onclick: () => opt.stop(x) })));
  } else {
    const status = c?.status || 'Unknown';
    body.push(h('div', { class: 'idle' }, !cp.online ? 'Charger is offline' : opt.title ||
      ({ Available: 'Ready to charge', Preparing: 'Car plugged in', Finishing: 'Charge finished' }[status] || status),
      h('div', { class: 'sub' }, opt.idle)), begin());
  }
  return h('div', { class: 'card panel', 'data-testid': opt.id },
    h('div', { class: 'row between' },
      h('div', { class: 'live' }, h('span', { class: 'led ' + (cp.online ? (c?.status === 'Charging' ? 'on pulse' : 'on') : 'off') }), h('b', { text: cp.name }), h('span', { class: 'sub', text: cp.online ? 'online' : 'offline' + (cp.seen ? ', last seen ' + dt(cp.seen) : '') })),
      opt.chip ?? (asleep ? chip('Waiting', 'gray') : cp.online || c ? statusChip(c && c.status, cp.online) : null)),
    body);
}
