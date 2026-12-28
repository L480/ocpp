import { redraw, h, get, post, act, toast, dialog, confirmBox, field, chip, empty, kwh, eur, dt, F } from './lib.js';
import { monthsChart } from './chart.js';

const statusChip = (s) => chip(s || 'Unknown', { Available: 'ok', Charging: 'ok', Preparing: '', SuspendedEV: 'warn', SuspendedEVSE: 'warn', Finishing: '', Faulted: 'bad', Unavailable: 'gray' }[s] || 'gray');

export function chargerCard(cp, reload) {
  const c = (cp.connectors || []).find((k) => k.id === 1) || (cp.connectors || [])[0];
  const x = cp.session;
  const body = [];
  if (x) {
    body.push(h('div', { class: 'row between readings' },
      h('div', {}, h('div', { class: 'big', 'data-testid': 'live-kwh', text: kwh(x.energy_wh) }), h('div', { class: 'sub', text: `${x.person_name || 'Unassigned'} · ${x.card_label || x.uid}` })),
      h('div', { class: 'r' }, h('div', { class: 'big', 'data-testid': 'live-kw', text: x.power_w != null ? (x.power_w / 1000).toFixed(1) + ' kW' : '– kW' }), h('div', { class: 'sub', text: 'for ' + F.duration(x.duration_s) + ' h' }))));
    body.push(h('div', { class: 'row end' },
      h('a', { class: 'btn small', href: '#/sessions/' + x.id, text: 'Details' }),
      h('button', { class: 'btn danger small', 'data-testid': 'stop', disabled: !cp.online, text: 'Stop charging', onclick: async () => {
        if (await act(() => post(`/charge-points/${cp.id}/stop`, { session_id: x.id }), 'Stop requested')) reload();
      } })));
  } else if (cp.online) {
    body.push(h('div', { class: 'row end' }, h('button', { class: 'btn small', 'data-testid': 'start', text: 'Start charging…', onclick: () => startDialog(cp, reload) })));
  }
  return h('div', { class: 'card', 'data-testid': 'cp-' + cp.id },
    h('div', { class: 'row between' },
      h('div', { class: 'live' }, h('span', { class: 'led ' + (cp.online ? 'on' : 'off') }), h('b', { text: cp.name || cp.id }), h('span', { class: 'sub', text: cp.online ? 'online' : 'offline' + (cp.last_seen_at ? ', last seen ' + dt(cp.last_seen_at) : '') })),
      cp.online || c ? statusChip(c && c.status) : null),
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
  const add = (text, href, label, bad) => out.push(h('div', { class: 'banner' + (bad ? ' bad' : ''), 'data-testid': 'warning' }, h('span', { text }), h('a', { href, text: label })));
  if (w.mail_unresolved) add(`${w.mail_unresolved} mail${w.mail_unresolved > 1 ? 's' : ''} need attention.`, '#/billing/mail', 'Open mails', true);
  if (w.default_price_missing) add('No default price set: sessions cannot be billed.', '#/people', 'Set price');
  if (w.needs_review) add(`${w.needs_review} unbilled session${w.needs_review > 1 ? 's' : ''} need a review (missing or odd data).`, '#/sessions?review=1', 'Review');
  if (w.gaps) add(`${F.kwh(w.gap_wh)} kWh were drawn between sessions without a recorded session.`, '#/sessions?billed=0', 'Show sessions');
  if (w.unassigned) add(`${w.unassigned} unbilled session${w.unassigned > 1 ? 's' : ''} without a person.`, '#/sessions?person=none', 'Assign');
  if (w.rejected_cards) add(`${w.rejected_cards} unknown card${w.rejected_cards > 1 ? 's were' : ' was'} refused.`, '#/people', 'Assign cards');
  if (w.unknown_charge_points) add('An unknown charger tried to connect.', '#/charger', 'Show');
  return out;
};

const bar = (m) => { const i = h('i', { class: m.energy_wh > m.limit_wh ? 'over' : '' }); i.style.width = Math.min(100, Math.round(m.energy_wh * 100 / m.limit_wh)) + '%'; return h('div', { class: 'bar' }, i); };

export async function render(root) {
  const draw = (user) => redraw(root, 'page', user, () => get('/overview'), (o) => [
    h('h1', { text: 'Overview' }),
    ...warnings(o.warnings),
    o.charge_points.length ? o.charge_points.map((cp) => chargerCard(cp, () => draw(true))) : h('div', { class: 'card' }, empty('No charger yet.'), h('a', { class: 'btn', href: '#/charger', text: 'Add a charger' })),
    h('div', { class: 'card', 'data-testid': 'this-month' }, h('h2', { text: 'This month' }),
      o.month.people.length ? h('div', { class: 'list' }, o.month.people.map((m) => h('div', { class: 'item' },
        h('span', { class: 't', text: m.name }), h('span', { class: 'r num', text: kwh(m.energy_wh) }),
        h('span', { class: 's' }, `${m.count} session${m.count === 1 ? '' : 's'} · ${eur(m.amount_cents)}` + (m.limit_wh ? ` · limit ${kwh(m.limit_wh)}` : '')),
        m.limit_wh ? bar(m) : null))) : empty('Nothing charged yet this month.')),
    h('div', { class: 'card', 'data-testid': 'unbilled' }, h('h2', { text: 'Not billed yet' }),
      o.unbilled.length ? h('div', { class: 'list' }, o.unbilled.map((u) => h('div', { class: 'item' },
        h('span', { class: 't', text: u.name }), h('span', { class: 'r num', text: eur(u.amount_cents) }),
        h('span', { class: 's' }, `${u.count} session${u.count === 1 ? '' : 's'} · ${kwh(u.energy_wh)}`, u.no_price ? chip(`${u.no_price} no price`, 'warn') : null,
          h('span', { class: 'row' }, h('a', { class: 'btn small', href: '#/billing?new=' + u.person_id, text: 'Create statement' })))))) : empty('Everything is billed.')),
    h('div', { class: 'card' }, h('h2', { text: 'Energy per month' }), monthsChart(o.months))]);
  await draw(true);
  return { poll: () => draw(false) };
}
