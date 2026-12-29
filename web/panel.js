// The panel of one charger: on the overview and behind a charging link.
import { h, chip, measured, kwh, dt, F } from './lib.js';

export const statusChip = (s, online) => chip(F.statusText[s] || s || 'Unknown', !online ? 'gray' : { Available: 'ok', Charging: 'ok', Preparing: '', SuspendedEV: 'gray', SuspendedEVSE: 'warn', Finishing: '', Faulted: 'bad', Unavailable: 'gray' }[s] || 'gray');

export const connector = (cp) => cp.connectors?.find((k) => k.id === 1) || cp.connectors?.[0];

// cp: name, online, seen, session; c: the connector (status, since)
// opt: owner(session), idle, title, chip (false: none), start(), stop(session), details(session), waiting (text on the disabled button),
// ended (a session that is over but still shown)
export function chargerPanel(cp, c, opt) {
  const x = cp.session;
  const body = [];
  const start = () => (cp.online && opt.start ? h('div', { class: 'row end' }, h('button', { class: 'btn start', 'data-testid': 'start', disabled: !!opt.waiting, text: opt.waiting || 'Start charging', onclick: opt.start })) : null);
  if (!x && opt.ended) {
    body.push(h('div', { class: 'row between readings', 'data-testid': 'ended' },
      h('div', {}, measured(kwh(opt.ended.energy_wh)), h('div', { class: 'sub' }, opt.owner(opt.ended))),
      h('div', { class: 'r sub', text: 'finished after ' + F.duration(opt.ended.duration_s) + ' h' })), start());
  } else if (x) {
    body.push(h('div', { class: 'row between readings' },
      h('div', {}, measured(kwh(x.energy_wh), 'live-kwh'), h('div', { class: 'sub' }, opt.owner(x))),
      h('div', { class: 'r' }, measured(x.power_w != null ? (x.power_w / 1000).toFixed(1) + ' kW' : '– kW', 'live-kw'), h('div', { class: 'sub', text: 'for ' + F.duration(F.powerSeconds(x, c, Date.now())) + ' h' }))));
    body.push(h('div', { class: 'row end' },
      opt.details ? h('a', { class: 'btn ghost', href: opt.details(x), text: 'Details' }) : null,
      h('button', { class: 'btn danger', 'data-testid': 'stop', disabled: !cp.online || !!opt.waiting, text: opt.waiting || 'Stop charging', onclick: () => opt.stop(x) })));
  } else {
    const status = c?.status || 'Unknown';
    body.push(h('div', { class: 'idle' }, !cp.online ? 'Charger is offline' : opt.title ||
      ({ Available: 'Ready to charge', Preparing: 'Car plugged in', Finishing: 'Charge finished' }[status] || status),
      h('div', { class: 'sub' }, opt.idle)), start());
  }
  return h('div', { class: 'card panel', 'data-testid': opt.id },
    h('div', { class: 'row between' },
      h('div', { class: 'live' }, h('span', { class: 'led ' + (cp.online ? (c?.status === 'Charging' ? 'on pulse' : 'on') : 'off') }), h('b', { text: cp.name }), h('span', { class: 'sub', text: cp.online ? 'online' : 'offline' + (cp.seen ? ', last seen ' + dt(cp.seen) : '') })),
      opt.chip ?? (cp.online || c ? statusChip(c && c.status, cp.online) : null)),
    body);
}
