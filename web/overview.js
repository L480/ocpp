import { icon } from './icons.js';
import { app, pagehead, tile, monthName, redraw, h, get, post, act, toast, dialog, field, chip, empty, kwh, money, F } from './lib.js';
import { personColor, monthsChart } from './chart.js';
import { chargerPanel, connector, currentSelect, stopAfterSelect, setStopAfterCosts, selects } from './panel.js';

function chargerCard(cp, reload) {
  return chargerPanel({ ...cp, name: cp.name || cp.id, seen: cp.last_seen_at }, connector(cp), {
    id: 'cp-' + cp.id,
    owner: (x) => [x.person_name || 'Unassigned', ' · ', x.card_label || h('span', { class: 'mono', text: x.uid })],
    idle: 'Connector ' + (connector(cp)?.id || 1),
    details: (x) => '#/sessions/' + x.id,
    start: () => startDialog(cp, reload),
    change: cp.smart_charging ? async (b) => { await act(() => post(`/charge-points/${cp.id}/current`, { ...b, session_id: cp.session.id }), 'Current changed'); reload(); } : null,
    stopAfter: async (v) => { await act(() => post(`/charge-points/${cp.id}/stop-after`, { session_id: cp.session.id, stop_after_wh: v }), 'Stop after changed'); reload(); },
    stop: async (x) => { if (await act(() => post(`/charge-points/${cp.id}/stop`, { session_id: x.id }), 'Stop requested')) reload(); },
  });
}

async function startDialog(cp, reload) {
  const cards = (await get('/cards')).filter((k) => k.status === 'active' && k.person_id);
  if (!cards.length) { toast('No active cards yet. Add a person and a card first.', 'err'); return; }
  const sel = h('select', { 'data-testid': 'start-card' }, cards.map((k) => h('option', { value: k.id, text: `${k.person_name} · ${k.label || k.uid}` })));
  // the choice follows the card: its maximum and default decide what is offered
  let picked = null, stopAt = null;
  const pick = h('div', {});
  const now = h('input', { type: 'checkbox', 'data-testid': 'start-now' });
  const nowRow = h('label', { class: 'check' }, now);
  const card = () => cards.find((k) => k.id === Number(sel.value));
  // the prices behind the amounts follow the card, the current and "Charge now"; an answer to an older choice is dropped
  let asked = 0, stopSel = null;
  const prices = async () => {
    const n = ++asked, q = new URLSearchParams({ card_id: sel.value });
    if (smart && picked != null) q.set('max_current', picked);
    if (smart && card().schedule && now.checked) q.set('ignore_schedule', 'true');
    let costs = null;
    try { costs = await get(`/charge-points/${cp.id}/costs?${q}`); } catch { /* the options simply have no price */ }
    if (n === asked && stopSel.isConnected) setStopAfterCosts(stopSel, costs);
  };
  const draw = () => {
    const k = card(), r = F.currentRule(k.max_current, k.default_current, cp.max_current);
    picked = null;
    pick.textContent = '';
    pick.append(field('Maximum current', currentSelect({ ...r, chosen: null }, (v) => { picked = v; prices(); }, 'start-current')));
    now.checked = false;
    nowRow.textContent = '';
    nowRow.append(now, `Charge now, ignore the schedule (${F.scheduleText(k.schedule || { from: '', to: '' })})`);
    nowRow.hidden = !k.schedule || k.schedule.enforced;
  };
  const smart = cp.smart_charging;
  sel.addEventListener('change', () => { if (smart) draw(); prices(); });
  now.addEventListener('change', prices);
  if (smart) draw();
  const stop = field('Stop after', stopAfterSelect(0, null, (v) => { stopAt = v; }, 'start-stop-after'));
  stopSel = stop.querySelector('select');
  prices();
  const body = h('div', { class: 'stack' }, field('Card', sel), selects(smart ? pick : null, stop), smart ? nowRow : null);
  const ok = await dialog('Start charging', body, 'Start', async () => {
    const b = { connector: 1, card_id: Number(sel.value) };
    if (smart && picked != null) b.max_current = picked;
    if (stopAt != null) b.stop_after_wh = stopAt;
    if (smart && card().schedule && now.checked) b.ignore_schedule = true;
    await post(`/charge-points/${cp.id}/start`, b);
    toast('Start requested');
  });
  if (ok) reload();
}

const warnings = (w) => {
  const out = [];
  const add = (text, href, label, bad) => out.push(h('div', { class: 'notice' + (bad ? ' bad' : ''), 'data-testid': 'warning' }, icon('warn', 32), h('span', { text }), h('a', { class: 'btn small ghost', href, text: label })));
  if (w.email_unresolved) add(`${w.email_unresolved} email${w.email_unresolved > 1 ? 's need' : ' needs'} attention.`, '#/billing/email', 'Open emails', true);
  if (w.default_price_missing) add('No default price set: sessions cannot be billed.', '#/settings/prices', 'Set price');
  if (w.tariff_missing) add('There is no dynamic price for the current time, so the default price applies.', '#/settings/prices', 'Show prices');
  if (w.needs_review) add(`${w.needs_review} unbilled session${w.needs_review > 1 ? 's need' : ' needs'} review (missing or unusual data).`, '#/sessions?review=1', 'Review');
  if (w.gaps) add(`${F.kwh(w.gap_wh)} kWh were used without a recorded session.`, '#/sessions?billed=0', 'Show sessions');
  if (w.unassigned) add(`${w.unassigned} unbilled session${w.unassigned > 1 ? 's' : ''} without a person.`, '#/sessions?person=none', 'Assign');
  if (w.rejected_cards) add(`${w.rejected_cards} unknown card${w.rejected_cards > 1 ? 's were' : ' was'} rejected.`, '#/people', 'Assign cards');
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
    const avg = F.avgPrice(cost, sum(people, 'priced_wh'));
    const previous = o.months.people.reduce((v, p) => v + p.energy_wh.at(-2), 0);
    return [
    pagehead('Overview'), warnings(o.warnings),
    h('div', { class: 'pair' },
      h('div', { class: 'panels' }, o.charge_points.length ? o.charge_points.map((cp) => chargerCard(cp, () => draw(true))) : h('div', { class: 'card' }, empty('No charger yet.'), h('a', { class: 'btn', href: '#/settings/charger', text: 'Add a charger' }))),
      h('div', { class: 'tiles' },
        tile('Energy this month', kwh(energy), sessions(sum(people, 'count'))),
        tile('Cost this month', money(cost), avg ? 'avg ' + avg + ' ' + app.currency.unit : null),
        tile('Last month', kwh(previous), monthName(o.months.keys.at(-2))),
        tile('Not billed yet', money(sum(o.unbilled, 'amount_cents')), sessions(sum(o.unbilled, 'count'))))),
    h('div', { class: 'pair' },
      h('div', { class: 'card' }, h('h2', { text: 'Energy per month' }), monthsChart(o.months)),
    h('div', { class: 'card', 'data-testid': 'this-month' }, h('h2', { text: 'This month' }),
      o.month.people.length ? h('div', { class: 'list' }, o.month.people.map((m) => h('div', { class: 'item' },
        h('span', { class: 't', text: m.name }), h('span', { class: 'r num', text: kwh(m.energy_wh) }),
        h('span', { class: 's' }, `${m.count} session${m.count === 1 ? '' : 's'} · ${money(m.amount_cents)}` + (m.limit_wh ? ` · limit ${kwh(m.limit_wh)}` : '')),
        bar(m, energy, o.months)))) : empty('No charging yet this month.'))),
    h('div', { class: 'card', 'data-testid': 'unbilled' }, h('h2', { text: 'Not billed yet' }),
      o.unbilled.length ? h('div', { class: 'list' }, o.unbilled.map((u) => h('div', { class: 'item unbilled' },
        h('span', { class: 't', text: u.name }), h('span', { class: 'r num', text: money(u.amount_cents) }),
        h('span', { class: 's' }, `${u.count} session${u.count === 1 ? '' : 's'} · ${kwh(u.energy_wh)}`), u.no_price ? chip(`${u.no_price} no price`, 'warn') : null,
          h('a', { class: 'btn small ghost', href: '#/billing?new=' + u.person_id, text: 'Create statement' })))) : empty('Everything is billed.'))];
  });
  await draw(true);
  return { poll: () => draw(false) };
}
