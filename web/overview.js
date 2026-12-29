import { icon } from './icons.js';
import { pagehead, measured, tile, monthName, redraw, h, get, post, act, toast, dialog, confirmBox, field, chip, empty, kwh, eur, dt, F } from './lib.js';
import { personColor, monthsChart } from './chart.js';

export const statusChip = (s, online) => chip(F.statusText[s] || s || 'Unknown', !online ? 'gray' : { Available: 'ok', Charging: 'ok', Preparing: '', SuspendedEV: 'gray', SuspendedEVSE: 'warn', Finishing: '', Faulted: 'bad', Unavailable: 'gray' }[s] || 'gray');

export const connector = (cp) => cp.connectors?.find((k) => k.id === 1) || cp.connectors?.[0];

function chargerCard(cp, reload) {
  const c = connector(cp);
  const x = cp.session;
  const body = [];
  if (x) {
    body.push(h('div', { class: 'row between readings' },
      h('div', {}, measured(kwh(x.energy_wh), 'live-kwh'), h('div', { class: 'sub', }, x.person_name || 'Unassigned', ' · ', x.card_label || h('span', { class: 'mono', text: x.uid }))),
      h('div', { class: 'r' }, measured(x.power_w != null ? (x.power_w / 1000).toFixed(1) + ' kW' : '– kW', 'live-kw'), h('div', { class: 'sub', text: 'for ' + F.duration(F.powerSeconds(x, c, Date.now())) + ' h' }))));
    body.push(h('div', { class: 'row end' },
      h('a', { class: 'btn ghost', href: '#/sessions/' + x.id, text: 'Details' }),
      h('button', { class: 'btn danger', 'data-testid': 'stop', disabled: !cp.online, text: 'Stop charging', onclick: async () => {
        if (await act(() => post(`/charge-points/${cp.id}/stop`, { session_id: x.id }), 'Stop requested')) reload();
      } })));
  } else {
    const status = c?.status || 'Unknown';
    body.push(h('div', { class: 'idle' }, !cp.online ? 'Charger is offline' :
      ({ Available: 'Ready to charge', Preparing: 'Car plugged in', Finishing: 'Charge finished' }[status] || status),
      h('div', { class: 'sub', text: 'Connector ' + (c?.id || 1) })));
    if (cp.online) body.push(h('div', { class: 'row end' }, h('button', { class: 'btn start', 'data-testid': 'start', text: 'Start charging', onclick: () => startDialog(cp, reload) })));
  }
  return h('div', { class: 'card panel', 'data-testid': 'cp-' + cp.id },
    h('div', { class: 'row between' },
      h('div', { class: 'live' }, h('span', { class: 'led ' + (cp.online ? (c?.status === 'Charging' ? 'on pulse' : 'on') : 'off') }), h('b', { text: cp.name || cp.id }), h('span', { class: 'sub', text: cp.online ? 'online' : 'offline' + (cp.last_seen_at ? ', last seen ' + dt(cp.last_seen_at) : '') })),
      cp.online || c ? statusChip(c && c.status, cp.online) : null),
    body);
}

async function startDialog(cp, reload) {
  const cards = (await get('/cards')).filter((k) => k.status === 'active' && k.person_id);
  if (!cards.length) { toast('No active cards yet. Add a person and a card first.', 'err'); return; }
  const sel = h('select', { 'data-testid': 'start-card' }, cards.map((k) => h('option', { value: k.id, text: `${k.person_name} · ${k.label || k.uid}` })));
  const ok = await dialog('Start charging', field('Card', sel), 'Start', async () => { await post(`/charge-points/${cp.id}/start`, { connector: 1, card_id: Number(sel.value) }); toast('Start requested'); });
  if (ok) reload();
}

const warnings = (w) => {
  const out = [];
  const add = (text, href, label, bad) => out.push(h('div', { class: 'notice' + (bad ? ' bad' : ''), 'data-testid': 'warning' }, icon('warn', 32), h('span', { text }), h('a', { class: 'btn small ghost', href, text: label })));
  if (w.email_unresolved) add(`${w.email_unresolved} email${w.email_unresolved > 1 ? 's need' : ' needs'} attention.`, '#/billing/email', 'Open emails', true);
  if (w.default_price_missing) add('No default price set: sessions cannot be billed.', '#/settings/prices', 'Set price');
  if (w.needs_review) add(`${w.needs_review} unbilled session${w.needs_review > 1 ? 's need' : ' needs'} a review (missing or odd data).`, '#/sessions?review=1', 'Review');
  if (w.gaps) add(`${F.kwh(w.gap_wh)} kWh were drawn between sessions without a recorded session.`, '#/sessions?billed=0', 'Show sessions');
  if (w.unassigned) add(`${w.unassigned} unbilled session${w.unassigned > 1 ? 's' : ''} without a person.`, '#/sessions?person=none', 'Assign');
  if (w.rejected_cards) add(`${w.rejected_cards} unknown card${w.rejected_cards > 1 ? 's were' : ' was'} refused.`, '#/people', 'Assign cards');
  if (w.unknown_charge_points) add('An unknown charger tried to connect.', '#/settings/charger', 'Show');
  return out.length ? h('div', { class: 'card attention' }, h('h2', { text: 'Needs attention' }), out) : null;
};

function bar(m, total, months) {
  const cls = m.limit_wh ? (m.energy_wh > m.limit_wh ? 'over' : null) : personColor(months, m.person_id);
  const i = h('i', { class: cls });
  i.style.width = Math.min(100, m.energy_wh * 100 / (m.limit_wh || total || 1)) + '%';
  return h('div', { class: 'bar' }, i);
}

const sum = (rows, key) => rows.reduce((v, row) => v + row[key], 0);
const sessions = (count) => count + (count === 1 ? ' session' : ' sessions');

export async function render(root) {
  const draw = (user) => redraw(root, 'page', user, () => get('/overview'), (o) => {
    const people = o.month.people;
    const energy = sum(people, 'energy_wh');
    const cost = sum(people, 'amount_cents');
    const previous = o.months.people.reduce((v, p) => v + p.energy_wh.at(-2), 0);
    return [
    pagehead('Overview'), warnings(o.warnings),
    h('div', { class: 'pair' },
      h('div', { class: 'panels' }, o.charge_points.length ? o.charge_points.map((cp) => chargerCard(cp, () => draw(true))) : h('div', { class: 'card' }, empty('No charger yet.'), h('a', { class: 'btn', href: '#/settings/charger', text: 'Add a charger' }))),
      h('div', { class: 'tiles' },
        tile('Energy this month', kwh(energy), sessions(sum(people, 'count'))),
        tile('Cost this month', eur(cost), energy ? 'avg ' + (cost * 1000 / energy).toFixed(2) + ' ct/kWh' : null),
        tile('Last month', kwh(previous), monthName(o.months.keys.at(-2))),
        tile('Not billed yet', eur(sum(o.unbilled, 'amount_cents')), sessions(sum(o.unbilled, 'count'))))),
    h('div', { class: 'pair' },
      h('div', { class: 'card' }, h('h2', { text: 'Energy per month' }), monthsChart(o.months)),
    h('div', { class: 'card', 'data-testid': 'this-month' }, h('h2', { text: 'This month' }),
      o.month.people.length ? h('div', { class: 'list' }, o.month.people.map((m) => h('div', { class: 'item' },
        h('span', { class: 't', text: m.name }), h('span', { class: 'r num', text: kwh(m.energy_wh) }),
        h('span', { class: 's' }, `${m.count} session${m.count === 1 ? '' : 's'} · ${eur(m.amount_cents)}` + (m.limit_wh ? ` · limit ${kwh(m.limit_wh)}` : '')),
        bar(m, energy, o.months)))) : empty('Nothing charged yet this month.'))),
    h('div', { class: 'card', 'data-testid': 'unbilled' }, h('h2', { text: 'Not billed yet' }),
      o.unbilled.length ? h('div', { class: 'list' }, o.unbilled.map((u) => h('div', { class: 'item unbilled' },
        h('span', { class: 't', text: u.name }), h('span', { class: 'r num', text: eur(u.amount_cents) }),
        h('span', { class: 's' }, `${u.count} session${u.count === 1 ? '' : 's'} · ${kwh(u.energy_wh)}`), u.no_price ? chip(`${u.no_price} no price`, 'warn') : null,
          h('a', { class: 'btn small ghost', href: '#/billing?new=' + u.person_id, text: 'Create statement' })))) : empty('Everything is billed.'))];
  });
  await draw(true);
  return { poll: () => draw(false) };
}
