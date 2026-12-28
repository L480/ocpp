import { icon } from './icons.js';
import { pagehead, back, tile, redraw, h, get, post, act, toast, confirmBox, field, inlineForm, chip, empty, kwh, eur, ctkwh, dt, download, app, F } from './lib.js';
import { statementCSV, fileName } from './csv.mjs';

export const statusChip = (s) => chip({ open: 'open', paid: 'paid', cancelled: 'cancelled' }[s] || s, { open: 'warn', paid: 'ok', cancelled: 'gray' }[s]);

export function lastDayOfPreviousMonth() {
  const [y, m] = F.dateOnly(new Date().toISOString(), app.tz).split('-').map(Number);
  return new Date(Date.UTC(y, m - 1, 0)).toISOString().slice(0, 10);
}

export function tabs(active) {
  return h('div', { class: 'tabs' },
    ...[['', 'Statements'], ['mail', 'Mails']].map(([k, t]) => h('a', { href: '#/billing' + (k ? '/' + k : ''), 'aria-current': k === active ? 'page' : null, class: k === active ? 'active' : '', 'data-testid': 'tab-' + (k || 'statements'), text: t })));
}

function linesTable(items, total) {
  return h('div', { class: 'scroll' }, h('table', { 'data-testid': 'lines' },
    h('thead', {}, h('tr', {}, ['Start', 'Card', 'kWh', 'Price', 'Amount'].map((t, i) => h('th', { class: i > 1 ? 'r' : '', text: t })))),
    h('tbody', {}, items.map((i) => h('tr', {}, h('td', { class: 'num', text: dt(i.started_at) }), h('td', {}, i.card_label, i.late_energy_wh ? h('div', { class: 'sub', 'data-testid': 'late', text: `${F.signedKwh(i.late_energy_wh)} kWh after billing` }) : null), h('td', { class: 'r num', text: F.kwh(i.energy_wh) }),
      h('td', { class: 'r num', text: F.ct(i.price_e4) }), h('td', { class: 'r num', text: F.euro(i.amount_cents) }))),
    h('tr', { class: 'total' }, h('td', { text: 'Total' }), h('td'), h('td', { class: 'r num', text: F.kwh(total.wh) }), h('td'), h('td', { class: 'r num', text: F.euro(total.cents) })))));
}

export async function list(root, query) {
  await redraw(root, 'page', true, () => Promise.all([get('/people?archived=1'), get('/statements')]), ([people, sts]) => {
    const person = h('select', { 'data-testid': 'new-person' }, people.map((p) => h('option', { value: p.id, text: p.archived_at ? p.name + ' (archived)' : p.name })));
    if (query.get('new')) person.value = query.get('new');
    const end = h('input', { type: 'date', value: lastDayOfPreviousMonth(), 'data-testid': 'new-end' });
    const out = h('div', { class: 'stack', 'data-testid': 'new-preview' });
    // the statement is created with exactly what the preview showed: its inputs and the hash of its lines
    const reset = () => redraw(out, 'preview', true, async () => null, () => []);
    person.addEventListener('change', reset);
    end.addEventListener('input', reset);
    const preview = async () => {
      const params = { person_id: Number(person.value), end_date: end.value };
      await redraw(out, 'preview', true, async () => { try { return await post('/statements/preview', params); } catch (e) { toast(e.message, 'err'); return null; } }, (p) => {
        if (!p) return [];
        const warn = [];
        if (p.excluded_review) warn.push(h('div', { class: 'banner' }, h('span', { text: `${p.excluded_review} session${p.excluded_review > 1 ? 's' : ''} need a review first and are not included.` }), h('a', { href: '#/sessions?review=1', text: 'Review' })));
        if (p.excluded_no_price) warn.push(h('div', { class: 'banner' }, h('span', { text: `${p.excluded_no_price} session${p.excluded_no_price > 1 ? 's' : ''} without a price are not included.` }), h('a', { href: '#/people', text: 'Set a price' })));
        return [...warn, p.items.length ? [linesTable(p.items, { wh: p.total_wh, cents: p.total_cents }),
          h('div', { class: 'row end' }, h('button', { class: 'btn primary', 'data-testid': 'new-create', text: 'Create statement', onclick: async () => {
            const s = await act(() => post('/statements', { ...params, hash: p.hash }), 'Statement created');
            if (s) location.hash = '#/billing/' + s.id;
          } }))] : empty('Nothing to bill up to this date.')];
      });
    };
    if (query.get('new')) setTimeout(preview, 0);
    return [pagehead('Billing'), tabs(''),
      h('div', { class: 'card' }, h('h2', { text: 'New statement' }),
        people.length ? [inlineForm([field('Person', person), field('Sessions up to and including', end)], h('button', { class: 'btn', 'data-testid': 'new-preview-btn', onclick: preview, text: 'Preview' })), out] : empty('Add a person first.')),
      h('div', { class: 'card' }, h('h2', { text: 'Statements' }), sts.length ? h('div', { class: 'records statements', 'data-testid': 'statements' },
        h('div', { class: 'record labels', 'aria-hidden': 'true' },
          ['Number', 'Person', 'Up to', 'Sessions · kWh', 'Status', 'Amount'].map((text) => h('span', { class: text === 'Amount' ? 'num' : '', text }))),
        sts.map((s) => h('a', { class: 'record statement', href: '#/billing/' + s.id, 'data-testid': 'statement-row' },
          h('span', { class: 'mono', text: s.number }), h('span', { class: 'who', text: s.person_name }),
          h('span', {}, h('span', { class: 'prefix', text: 'up to ' }), s.period_end), h('span', { text: `${s.count} sessions · ${kwh(s.total_wh)}` }),
          statusChip(s.status), h('span', { class: 'num energy', text: eur(s.total_cents) }), icon('next', 16)))) : empty('No statements yet.'))];
  });
}

export async function detail(root, id) {
  const draw = (user) => redraw(root, 'page', user, () => get('/statements/' + id), (s) => {
    const act_ = (path, msg) => async () => { if (await act(() => post(`/statements/${id}/${path}`), msg)) draw(true); };
    return [
      back('Billing'),
      pagehead(['Statement ', h('span', { class: 'mono', text: s.number })],
      h('div', { class: 'row end' },
        h('button', { class: 'btn', 'data-testid': 'st-csv', text: 'Download CSV', onclick: () => download(fileName('statement', s.number), statementCSV(s, app.tz)) }),
        s.status !== 'cancelled' ? h('button', { class: 'btn', 'data-testid': 'st-mail', text: 'Send by mail', onclick: async () => {
          await confirmBox('Send by mail?', `${s.person_name} gets statement ${s.number} at their saved email address.`, 'Send', false, async () => {
            const d = await post(`/statements/${id}/mail`);
            toast(`Queued for ${d.recipient}`);
          });
        } }) : null,
        s.status === 'open' ? h('button', { class: 'btn primary', 'data-testid': 'st-paid', text: 'Mark as paid', onclick: act_('paid', 'Marked as paid') }) : null,
        s.status === 'paid' ? h('button', { class: 'btn', 'data-testid': 'st-unpaid', text: 'Mark as unpaid', onclick: act_('unpaid', 'Marked as unpaid') }) : null),
      statusChip(s.status), h('div', { class: 'sub' }, h('b', { text: s.person_name }), ` · Sessions up to ${s.period_end} · created ${dt(s.created_at)}`)),
      h('div', { class: 'totals' }, tile('Amount', eur(s.total_cents), null, 'st-total'), tile('Energy', kwh(s.total_wh)), tile('Sessions', s.count)),
      h('div', { class: 'card' },
        linesTable(s.items, { wh: s.total_wh, cents: s.total_cents }),
        s.status !== 'cancelled' ? h('div', { class: 'row separate' }, h('button', { class: 'btn small danger', 'data-testid': 'st-cancel', text: 'Cancel statement', onclick: async () => {
          if (await confirmBox('Cancel statement?', 'The sessions become unbilled again and can be put on a new statement. The statement stays in the list as cancelled.', 'Cancel statement', true, async () => { await post(`/statements/${id}/cancel`); toast('Statement cancelled'); })) draw(true);
        } })) : null)];
  });
  await draw(true);
}
