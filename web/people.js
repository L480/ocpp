import { priceDialog, currentPrice } from './prices.js';
import { icon } from './icons.js';
import { pagehead, redraw, clear, h, get, post, patch, del, act, toast, dialog, secretDialog, confirmBox, field, menu, chip, empty, kwh, perKwh, dt, app, F } from './lib.js';

async function assignDialog(t, people, reload) {
  const sel = h('select', { 'data-testid': 'as-person' }, people.map((p) => h('option', { value: p.id, text: p.name })));
  const label = h('input', { placeholder: 'e.g. Blue fob', maxlength: 80, 'data-testid': 'as-label' });
  const earlier = h('input', { type: 'checkbox', 'data-testid': 'as-earlier' });
  const ok = await dialog('Assign card ' + t.uid, h('div', { class: 'stack' }, field('Person', sel), field('Label', label),
    t.sessions ? h('label', { class: 'check' }, earlier, `Also assign the ${t.sessions} earlier session${t.sessions > 1 ? 's' : ''} of this card`) : null), 'Assign', async () => {
    await post('/cards', { uid: t.uid, label: label.value, person_id: Number(sel.value), assign_earlier: earlier.checked });
    toast('Card added');
  });
  if (ok) reload();
}

async function addCard(p, reload) {
  const uid = h('input', { class: 'mono', placeholder: 'e.g. 04A1B2C3', 'data-testid': 'card-uid' });
  const label = h('input', { placeholder: 'e.g. Blue fob', maxlength: 80, 'data-testid': 'card-label' });
  const number = field('Card number (UID)', uid, 'Or hold the card up to the reader and it appears under Unknown cards.');
  const digital = h('input', { type: 'checkbox', 'data-testid': 'card-digital', onchange: () => { number.hidden = digital.checked; } });
  const ok = await dialog('Add card for ' + p.name, h('div', { class: 'stack' }, field('Label', label), number,
    h('label', { class: 'check' }, digital, 'Digital card, to start charging without a physical card')), 'Add card', async () => {
    if (digital.checked) toast('Created ' + (await post('/cards/digital', { person_id: p.id, label: label.value || 'Remote start' })).uid);
    else { await post('/cards', { uid: uid.value, label: label.value, person_id: p.id }); toast('Card added'); }
  });
  if (ok) reload();
}

async function cardEdit(c, people, reload) {
  const label = h('input', { value: c.label, maxlength: 80 });
  const person = h('select', {}, people.map((p) => h('option', { value: p.id, text: p.name })));
  person.value = c.person_id;
  const until = h('input', { type: 'date', value: c.valid_until ? F.lastDay(c.valid_until, app.tz) : '' });
  const ok = await dialog('Edit card', h('div', { class: 'stack' }, field('Label', label), field('Person', person), field('Valid until', until, 'Leave empty for no end date'),
    h('p', { class: 'sub mono', text: c.uid })), 'Save', async () => {
    const diff = F.formDiff({ label: c.label, person_id: c.person_id, valid_until: c.valid_until ? F.lastDay(c.valid_until, app.tz) : null }, { label: label.value, person_id: Number(person.value), valid_until: until.value || null });
    if (!Object.keys(diff).length) return;
    await patch('/cards/' + c.id, diff);
    toast('Saved');
  });
  if (ok) reload();
}

// a select of whole amperes for the card: None, then 32 down to 6; a stored value above 32 stays selectable
function ampSelect(value, id) {
  const list = Array.from({ length: 27 }, (_, i) => 32 - i);
  if (value != null && !list.includes(value)) list.unshift(value);
  const sel = h('select', { 'data-testid': id }, h('option', { value: '', text: 'None' }), list.map((a) => h('option', { value: a, text: a + ' A' })));
  sel.value = value == null ? '' : String(value);
  return sel;
}

async function currentDialog(c, reload) {
  const dflt = ampSelect(c.default_current, 'cc-default'), max = ampSelect(c.max_current, 'cc-max');
  const from = h('input', { type: 'time', value: c.schedule?.from || '', 'data-testid': 'cc-from', 'aria-label': 'From' });
  const to = h('input', { type: 'time', value: c.schedule?.to || '', 'data-testid': 'cc-to', 'aria-label': 'To' });
  const enforced = h('input', { type: 'checkbox', checked: c.schedule?.enforced, 'data-testid': 'cc-enforced' });
  const on = new Set(c.schedule?.days?.length ? c.schedule.days : F.DAYS);
  const days = h('div', { class: 'days', role: 'group', 'aria-label': 'Days', 'data-testid': 'cc-days' }, F.DAYS.map((d) => {
    const b = h('button', { type: 'button', 'data-testid': 'cc-day-' + d, text: d[0].toUpperCase() + d.slice(1), 'aria-pressed': String(on.has(d)),
      onclick: () => { if (on.has(d)) on.delete(d); else on.add(d); b.setAttribute('aria-pressed', String(on.has(d))); } });
    return b;
  }));
  const usable = () => { for (const b of days.children) b.disabled = !from.value; };
  from.addEventListener('input', usable);
  usable();
  const num = (sel) => (sel.value === '' ? null : Number(sel.value));
  const ok = await dialog('Current and schedule', h('div', { class: 'stack' },
    field('Default current', dflt, 'Used when no other current is chosen.'),
    field('Maximum current', max, 'The card can never draw more, not even through its charging link.'),
    h('div', { class: 'form' }, field('Schedule from', from), field('Until', to)),
    h('p', { class: 'sub', text: 'Outside this time the car waits. Leave both empty to charge at any time.' }),
    h('div', { class: 'field' }, h('span', { text: 'Days' }), days, h('small', { class: 'sub', text: 'For overnight charging, select the day charging starts.' })),
    h('label', { class: 'check' }, enforced, 'Always follow the schedule, without “Charge now”')), 'Save', async () => {
    if (!!from.value !== !!to.value) throw new Error('Set both times or leave both empty');
    if (from.value && !on.size) throw new Error('Choose at least one day');
    const schedule = from.value ? { from: from.value, to: to.value, enforced: enforced.checked, ...(on.size < 7 ? { days: F.DAYS.filter((d) => on.has(d)) } : {}) } : null;
    const was = { default_current: c.default_current, max_current: c.max_current, schedule: c.schedule ? { from: c.schedule.from, to: c.schedule.to, enforced: c.schedule.enforced, ...(c.schedule.days?.length ? { days: c.schedule.days } : {}) } : null };
    const diff = F.formDiff(was, { default_current: num(dflt), max_current: num(max), schedule });
    if (!Object.keys(diff).length) return;
    await patch('/cards/' + c.id, diff);
    toast('Saved');
  });
  if (ok) reload();
}

// also replaces the link a card already has
async function createLink(c, reload) {
  const cps = await act(() => get('/charge-points'));
  if (!cps) return;
  if (!cps.length) { toast('Add a charger first.', 'err'); return; }
  const cp = h('select', { 'data-testid': 'link-charger' }, cps.map((k) => h('option', { value: k.id, text: k.name || k.id })));
  if (c.link) cp.value = c.link.charge_point;
  let made;
  const ok = await dialog(c.link ? 'New charging link?' : 'Create charging link', h('div', { class: 'stack' },
    h('p', { text: c.link ? 'The old link stops working immediately.' : `Anyone with this link can start and stop charging with “${c.label || c.uid}” and choose the current, without logging in. Nothing else is possible.` }),
    cps.length > 1 ? field('Charger', cp) : null), c.link ? 'New link' : 'Create link', async () => { made = await post(`/cards/${c.id}/link`, { charge_point: cp.value }); });
  if (!ok) return;
  await secretDialog('Charging link', 'Copy it now. It will not be shown again, but you can create a new link at any time.', `${location.origin}/charge/#${made.token}`, 'link');
  reload();
}

const linkItems = (c, reload) => (c.kind !== 'digital' ? [] : [
  { text: c.link ? 'New charging link' : 'Create charging link', id: 'link-create', onclick: () => createLink(c, reload) },
  c.link && { text: 'Remove charging link', id: 'link-remove', onclick: async () => {
    if (await confirmBox('Remove charging link?', 'The link stops working immediately. The card is kept.', 'Remove', true, async () => { await del(`/cards/${c.id}/link`); toast('Removed'); })) reload();
  } }].filter(Boolean));

// the small line of a card: 10 A, at most 16 A · 22:00 to 06:00
const currentText = (c) => [[c.default_current != null ? c.default_current + ' A' : '', c.max_current != null ? 'at most ' + c.max_current + ' A' : ''].filter(Boolean).join(', '),
  c.schedule ? (c.schedule.enforced ? 'only ' : '') + F.scheduleText(c.schedule) : ''].filter(Boolean).join(' · ');

const linkText = (c) => (c.link ? 'charging link, ' + (c.link.last_used_at ? 'last used ' + dt(c.link.last_used_at) : 'not used yet') : '');

async function deletePerson(p, reload) {
  if (await confirmBox('Delete ' + p.name + '?', 'This person has no sessions or statements. Their cards, prices, start hooks and charging links are deleted too.', 'Delete', true, async () => { await del('/people/' + p.id); toast('Deleted'); })) reload();
}

async function personEdit(p, reload, extra) {
  const name = h('input', { value: p.name, maxlength: 80, 'data-testid': 'pe-name' });
  const note = h('input', { value: p.note, maxlength: 500 });
  const limit = h('input', { value: p.monthly_limit_wh ? F.kwh3(p.monthly_limit_wh) : '', inputmode: 'decimal', placeholder: 'none' });
  const active = h('input', { type: 'checkbox', checked: p.active });
  const x = extra ? extra.fields(p) : { nodes: [], body: () => ({}) };
  const ok = await dialog('Edit ' + p.name, h('div', { class: 'stack' }, field('Name', name), field('Note', note), field('Monthly limit (kWh)', limit, 'Charging stops when the limit is reached. Leave empty for no limit.'),
    h('label', { class: 'check' }, active, 'Active (cards of inactive people are rejected)'), ...x.nodes), 'Save', async () => {
    const lim = limit.value.trim() ? F.parseKWh(limit.value) : null;
    if (limit.value.trim() && lim == null) throw new Error('Enter the limit as a number, for example 150 or 150.5');
    const orig = { name: p.name, note: p.note, active: p.active, monthly_limit_wh: p.monthly_limit_wh || null, email: p.email || '', monthly_email: !!p.monthly_email, record_only: !!p.record_only, statement_details: p.statement_details || '' };
    const body = F.formDiff(orig, { name: name.value, note: note.value, active: active.checked, monthly_limit_wh: lim, ...x.body() });
    if (!Object.keys(body).length) return;
    await patch('/people/' + p.id, body);
    toast('Saved');
  });
  if (ok) reload();
}

// email address and the monthly-email switch of a person
const emailExtra = {
  fields(p) {
    const email = h('input', { type: 'email', value: p.email || '', placeholder: 'name@example.org', maxlength: 200, 'data-testid': 'pe-email' });
    const monthly = h('input', { type: 'checkbox', checked: p.monthly_email, 'data-testid': 'pe-monthly' });
    const record = h('input', { type: 'checkbox', checked: p.record_only, 'data-testid': 'pe-record' });
    const details = h('textarea', { class: 'plain', rows: 3, maxlength: 300, value: p.statement_details || '', 'data-testid': 'pe-details' });
    return { nodes: [field('Email', email, 'Used for statement emails.'), h('label', { class: 'check' }, monthly, 'Email the statement every month'),
      h('div', {}, h('label', { class: 'check' }, record, 'Statements are for the record only'), h('p', { class: 'sub', text: 'No bank details, QR code or payment status in the email and PDF, for example as proof for an employer.' })),
      field('Details on statements', details, 'For example an employee number or an address. Shown on new statements and in their PDFs.')], body: () => ({ email: email.value.trim(), monthly_email: monthly.checked, record_only: record.checked, statement_details: details.value.trim() }) };
  },
  chips: (p) => (p.monthly_email ? chip('monthly email', 'gray') : null),
};

export async function render(root, args, extra = emailExtra) {
  const draw = (user = true) => redraw(root, 'page', user, () => Promise.all([get('/people'), get('/cards'), get('/rejected-tags'), get('/people?archived=1'), get('/prices?scope=default&ref=0'), get('/tariff')]), ([people, cards, rejected, all, defaults, tariff]) => {
    const def = currentPrice(defaults)?.price_e4;
    const dyn = tariff.active && tariff.current ? tariff.current.price_e4 : null; // a dynamic price replaces the default one while a rate applies
    const inherited = dyn != null ? { text: 'the dynamic price', price_e4: dyn } : { text: 'the default price', price_e4: def ?? null };
    const archived = all.filter((p) => p.archived_at);
    const newName = h('input', { placeholder: 'Name of a new person', 'aria-label': 'Name of a new person', maxlength: 80, 'data-testid': 'new-person-name', 'data-keep': 'new-person-name' });
    const addPerson = async () => {
      if (await act(() => post('/people', { name: newName.value }), 'Person added')) { clear(newName); draw(); }
    };
    const cardsList = [
      rejected.length ? h('div', { class: 'card', 'data-testid': 'rejected' }, h('h2', { text: 'Unknown cards' }), h('p', { class: 'sub', text: 'These cards were held up to the reader but do not belong to anyone yet. Assign one to a person so it can charge.' }),
        h('div', { class: 'list' }, rejected.map((t) => h('div', { class: 'item' }, h('span', { class: 't mono', text: t.uid }), h('span', { class: 'r sub', text: dt(t.last_seen) }),
          h('span', { class: 's' }, `${t.count}×`, t.charge_point,
            h('span', { class: 'row' },
              people.length ? h('button', { class: 'btn small', 'data-testid': 'assign', text: 'Assign', onclick: () => assignDialog(t, people, draw) }) : 'Add a person first',
              h('button', { class: 'btn small', text: 'Dismiss', onclick: async () => { if (await act(() => del('/rejected-tags/' + encodeURIComponent(t.uid)))) draw(); } }))))))) : null,
      people.length ? people.map((p) => personCard(p, cards.filter((c) => c.person_id === p.id), people, draw, extra, inherited)) : h('div', { class: 'card' }, empty('No people yet.'))];
    const add = h('div', { class: 'row add-person' }, newName, h('button', { class: 'btn primary', 'data-testid': 'add-person', text: 'Add person', onclick: addPerson }));
    const price = h('p', { class: 'sub', 'data-testid': 'price-line' }, dyn != null ? 'Dynamic price ' + perKwh(dyn) + ' right now' : def != null ? 'Default price ' + perKwh(def) : 'No default price set', ' ',
      h('a', { href: '#/settings/prices', text: dyn != null ? 'Show' : def != null ? 'Change' : 'Set price' }));
    const archivedCard = archived.length ? h('div', { class: 'card' }, h('h2', { text: 'Archived' }), h('div', { class: 'list' }, archived.map((p) => h('div', { class: 'item' }, h('span', { class: 't', text: p.name }),
        h('span', { class: 's' }, h('span', { class: 'row' },
          h('button', { class: 'btn small', text: 'Unarchive', 'data-testid': 'unarchive', onclick: async () => { if (await act(() => patch('/people/' + p.id, { archived: false }), 'Restored')) draw(); } }),
          p.deletable ? h('button', { class: 'btn small danger', text: 'Delete', onclick: () => deletePerson(p, draw) }) : null)))))) : null;
    return [pagehead('People & cards', add, null, price), cardsList, archivedCard];
  });
  await draw();
}

function personCard(p, cards, people, reload, extra, dflt) {
  const viaPerson = p.price_e4 != null ? { text: `the price of ${p.name}`, price_e4: p.price_e4 } : dflt;
  return h('div', { class: 'card', 'data-testid': 'person-' + p.name },
    h('div', { class: 'row identity' },
      h('span', { class: 'avatar', 'aria-hidden': 'true', text: Array.from(p.name)[0]?.toUpperCase() }),
      h('div', {}, h('b', { text: p.name }), ' ', viaPerson.price_e4 != null ? h('span', { class: 'sub num', text: perKwh(viaPerson.price_e4) }) : null, p.note ? h('div', { class: 'sub', text: p.note }) : null),
      h('div', { class: 'row' }, !p.active ? chip('inactive', 'bad') : null, p.monthly_limit_wh ? chip('limit ' + kwh(p.monthly_limit_wh), 'gray') : null, extra ? extra.chips(p) : null),
      menu('Actions for ' + p.name, [
        { text: 'Edit', id: 'edit-person', onclick: () => personEdit(p, reload, extra) },
        { text: 'Add card', id: 'add-card', onclick: () => addCard(p, reload) },
        { text: 'Price', id: 'price-person', onclick: () => priceDialog('Price for ' + p.name, 'person', p.id, dflt, reload) },
        p.deletable ? { text: 'Delete', id: 'delete-person', danger: true, onclick: () => deletePerson(p, reload) } : { text: 'Archive', id: 'archive-person', danger: true, onclick: async () => {
          if (await confirmBox('Archive ' + p.name + '?', 'Their cards stop working. Sessions and statements are kept.', 'Archive', true, async () => { await patch('/people/' + p.id, { archived: true }); toast('Archived'); })) reload();
        } }])),
    cards.length ? h('div', { class: 'list cards' }, cards.map((c) => h('div', { class: 'item', 'data-testid': 'card-row' },
      h('span', { class: 't' }, icon('card', 18), c.label || 'Card', ' ', h('span', { class: 'mono sub', text: c.uid })), h('span', { class: 'r' }, c.kind === 'digital' ? chip('digital', 'gray') : null,
        c.status === 'blocked' ? chip('blocked', 'bad') : chip('active', 'ok')),
      h('span', { class: 's' }, [c.price_e4 != null ? 'custom price ' + perKwh(c.price_e4) : '', c.valid_until ? 'until ' + F.lastDay(c.valid_until, app.tz) : '', currentText(c), linkText(c)].filter(Boolean).join(' · ') || null,
        h('span', { class: 'row' }, menu('Actions for ' + (c.label || 'card ' + c.uid), [
          { text: 'Edit', id: 'edit-card', onclick: () => cardEdit(c, people, reload) },
          { text: 'Price', id: 'price-card', onclick: () => priceDialog('Price for ' + (c.label || c.uid), 'card', c.id, viaPerson, reload) },
          { text: 'Current and schedule', id: 'current-card', onclick: () => currentDialog(c, reload) },
          ...linkItems(c, reload),
          { text: c.status === 'blocked' ? 'Unblock' : 'Block', id: 'toggle-card', onclick: async () => { if (await act(() => patch('/cards/' + c.id, { status: c.status === 'blocked' ? 'active' : 'blocked' }))) reload(); } },
          { text: 'Archive', danger: true, onclick: async () => { if (await confirmBox('Archive card?', 'The card stops working. Its sessions are kept.', 'Archive', true, () => patch('/cards/' + c.id, { archived: true }))) reload(); } }])))))) : h('div', { class: 'row between' }, h('span', { class: 'sub', text: 'No cards yet.' }),
      h('button', { class: 'btn small', text: 'Add card', onclick: () => addCard(p, reload) })));
}
