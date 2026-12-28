import { icon } from './icons.js';
import { pagehead, measured, redraw, clear, h, get, post, patch, del, act, toast, dialog, confirmBox, field, inlineForm, chip, empty, kwh, ctkwh, dt, app, F } from './lib.js';

const today = () => F.dateOnly(new Date().toISOString(), app.tz);

// editable price history of one scope: "from – to, price, label"
// inherit says what applies when this scope has no price of its own: { text, price_e4 }; changed redraws the page, whose
// other histories show what they inherit from this one
export function priceHistory(scope, ref, { inherit = null, changed = null } = {}) {
  const box = h('div', { class: 'stack', 'data-testid': 'prices-' + scope + (ref ? '-' + ref : '') });
  const draw = (user = true) => redraw(box, 'prices-' + scope + ref, user, () => get(`/prices?scope=${scope}&ref=${ref}`), (l) => {
    const end = (p) => (p.valid_to ? F.dateOnly(new Date(Date.parse(p.valid_to) - 1000).toISOString(), app.tz) : 'now');
    return [
      l.length ? h('div', { class: 'list' }, l.map((p) => h('div', { class: 'item', 'data-testid': 'price-row' },
        h('span', { class: 't' }, `${F.dateOnly(p.valid_from, app.tz)} – ${end(p)}`), h('span', { class: 'r num', text: p.price_e4 == null ? 'no override' : ctkwh(p.price_e4) }),
        h('span', { class: 's' }, p.label || '',
          h('span', { class: 'row' },
            h('button', { class: 'btn small', text: 'Edit', onclick: () => edit(p) }),
            h('button', { class: 'btn small danger', text: 'Delete', onclick: () => remove(p) }))))))
        : scope === 'default' ? empty('No price yet.') : h('p', { class: 'sub' }, inherit ? `Using ${inherit.text}${inherit.price_e4 != null ? ': ' + ctkwh(inherit.price_e4) : ''}.` : 'Using the default price.'),
      form()];
  });
  const again = () => (changed || draw)();
  async function remove(p) {
    if (await confirmBox('Delete price entry?', 'Sessions that are already on a statement keep their price. Unbilled sessions will use the previous entry.', 'Delete', true, async () => { await del('/prices/' + p.id); toast('Deleted'); })) again();
  }
  async function edit(p) {
    // a start that is not local midnight keeps its time; the dialog never changes what it did not touch
    const midnight = F.isLocalMidnight(p.valid_from, app.tz);
    const origFrom = midnight ? F.dateOnly(p.valid_from, app.tz) : F.toLocalInput(p.valid_from, app.tz, true);
    const price = h('input', { value: p.price_e4 == null ? '' : F.ct(p.price_e4), inputmode: 'decimal', placeholder: 'ct/kWh' });
    const from = h('input', { type: midnight ? 'date' : 'datetime-local', step: midnight ? null : 1, value: origFrom });
    const label = h('input', { value: p.label, maxlength: 80 });
    const ok = await dialog('Edit price entry', h('div', { class: 'stack' }, field('Price (ct/kWh)', price, scope !== 'default' ? 'Empty ends the override' : ''), field('Valid from', from), field('Label', label),
      h('p', { class: 'sub', text: 'Billed sessions keep their frozen price.' })), 'Save', async () => {
      const e4 = price.value.trim() === '' && scope !== 'default' ? null : F.parsePriceCt(price.value);
      if (e4 === null && price.value.trim() !== '' || price.value.trim() === '' && scope === 'default') throw new Error('Enter the price like 34,36');
      const when = !midnight && from.value.length === 16 ? from.value + ':00' : from.value;
      const diff = F.formDiff({ price_e4: p.price_e4, valid_from: origFrom, label: p.label }, { price_e4: e4, valid_from: when, label: label.value });
      if (diff.valid_from !== undefined && !midnight) diff.valid_from = F.fromLocalInput(when, app.tz, p.valid_from);
      if (!Object.keys(diff).length) return;
      await patch('/prices/' + p.id, diff);
      toast('Saved');
    });
    if (ok) again();
  }
  function form() {
    const price = h('input', { inputmode: 'decimal', placeholder: '34,36', 'data-testid': 'price-input', 'data-keep': 'pi-' + scope + ref });
    const from = h('input', { type: 'date', value: today(), 'data-testid': 'price-from', 'data-keep': 'pf-' + scope + ref });
    const label = h('input', { placeholder: 'e.g. New supplier', maxlength: 80, 'data-testid': 'price-label', 'data-keep': 'pl-' + scope + ref });
    const save = async (e4) => {
      const b = { scope, ref_id: ref, price_e4: e4, valid_from: from.value, label: label.value };
      if (from.value < today()) { // back-dated: show what would change first
        const pv = await act(() => post('/prices?dry_run=1', b));
        if (!pv) return;
        const msg = pv.changed
          ? `${pv.changed} unbilled session${pv.changed > 1 ? 's' : ''} will be recalculated: ${F.euro(pv.old_cents)} € becomes ${F.euro(pv.new_cents)} €. Sessions on statements never change.`
          : 'No unbilled session is affected. Sessions on statements never change.';
        if (await confirmBox('Price starts in the past', msg, 'Save price', false, async () => { await post('/prices', b); toast('Price saved'); })) { clear(price, label, from); again(); }
        return;
      }
      if (await act(() => post('/prices', b), 'Price saved')) { clear(price, label, from); again(); }
    };
    return [
      inlineForm([field('New price (ct/kWh)', price), field('Valid from', from), field('Label', label)],
        h('button', { class: scope === 'default' ? 'btn primary' : 'btn', 'data-testid': 'price-save', text: 'Add price', onclick: () => {
          const e4 = F.parsePriceCt(price.value);
          if (e4 == null) { toast('Enter the price like 34,36 (ct per kWh)', 'err'); return; }
          save(e4);
        } }),
        scope !== 'default' ? h('button', { class: 'btn', text: scope === 'card' ? 'End card price' : 'End person price', title: inherit ? 'From then on ' + inherit.text + ' applies' : '', onclick: () => save(null) }) : null),
      scope !== 'default' && inherit ? h('p', { class: 'sub', text: `Ending it from the chosen day on means ${inherit.text} applies${inherit.price_e4 != null ? ' (' + ctkwh(inherit.price_e4) + ' now)' : ''}.` }) : null];
  }
  draw();
  return box;
}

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

async function cardEdit(c, people, reload) {
  const label = h('input', { value: c.label, maxlength: 80 });
  const person = h('select', {}, people.map((p) => h('option', { value: p.id, text: p.name })));
  person.value = c.person_id;
  const until = h('input', { type: 'date', value: c.valid_until ? F.lastDay(c.valid_until, app.tz) : '' });
  const ok = await dialog('Edit card', h('div', { class: 'stack' }, field('Label', label), field('Person', person), field('Valid until', until, 'Empty means no end date'),
    h('p', { class: 'sub mono', text: c.uid })), 'Save', async () => {
    const diff = F.formDiff({ label: c.label, person_id: c.person_id, valid_until: c.valid_until ? F.lastDay(c.valid_until, app.tz) : null }, { label: label.value, person_id: Number(person.value), valid_until: until.value || null });
    if (!Object.keys(diff).length) return;
    await patch('/cards/' + c.id, diff);
    toast('Saved');
  });
  if (ok) reload();
}

async function personEdit(p, reload, extra) {
  const name = h('input', { value: p.name, maxlength: 80, 'data-testid': 'pe-name' });
  const note = h('input', { value: p.note, maxlength: 500 });
  const limit = h('input', { value: p.monthly_limit_wh ? F.kwh3(p.monthly_limit_wh) : '', inputmode: 'decimal', placeholder: 'none' });
  const active = h('input', { type: 'checkbox', checked: p.active });
  const x = extra ? extra.fields(p) : { nodes: [], body: () => ({}) };
  const ok = await dialog('Edit ' + p.name, h('div', { class: 'stack' }, field('Name', name), field('Note', note), field('Monthly limit (kWh)', limit, 'Charging stops when reached. Empty means no limit.'),
    h('label', { class: 'check' }, active, 'Active (cards of inactive people are refused)'), ...x.nodes), 'Save', async () => {
    const lim = limit.value.trim() ? F.parseKWh(limit.value) : null;
    if (limit.value.trim() && lim == null) throw new Error('Limit like 150 or 150,5');
    const orig = { name: p.name, note: p.note, active: p.active, monthly_limit_wh: p.monthly_limit_wh || null, email: p.email || '', monthly_mail: !!p.monthly_mail };
    const body = F.formDiff(orig, { name: name.value, note: note.value, active: active.checked, monthly_limit_wh: lim, ...x.body() });
    if (!Object.keys(body).length) return;
    await patch('/people/' + p.id, body);
    toast('Saved');
  });
  if (ok) reload();
}

// email address and the monthly-mail switch of a person
const mailExtra = {
  fields(p) {
    const email = h('input', { type: 'email', value: p.email || '', placeholder: 'name@example.org', maxlength: 200, 'data-testid': 'pe-email' });
    const monthly = h('input', { type: 'checkbox', checked: p.monthly_mail, 'data-testid': 'pe-monthly' });
    return { nodes: [field('Email', email, 'Used for statement mails.'), h('label', { class: 'check' }, monthly, 'Send the statement by mail every month')], body: () => ({ email: email.value.trim(), monthly_mail: monthly.checked }) };
  },
  chips: (p) => (p.monthly_mail ? chip('monthly mail', 'gray') : null),
};

export async function render(root, args, extra = mailExtra) {
  const draw = (user = true) => redraw(root, 'page', user, () => Promise.all([get('/people'), get('/cards'), get('/rejected-tags'), get('/people?archived=1'), get('/prices?scope=default&ref=0')]), ([people, cards, rejected, all, defaults]) => {
    const now = Date.now(); // the default price that applies today
    const def = (defaults.find((x) => Date.parse(x.valid_from) <= now) || {}).price_e4;
    const archived = all.filter((p) => p.archived_at);
    const newName = h('input', { placeholder: 'Name', maxlength: 80, 'data-testid': 'new-person-name', 'data-keep': 'new-person-name' });
    const addPerson = async () => {
      if (await act(() => post('/people', { name: newName.value }), 'Person added')) { clear(newName); draw(); }
    };
    const left = h('div', { class: 'column' },
      rejected.length ? h('div', { class: 'card', 'data-testid': 'rejected' }, h('h2', { text: 'Unknown cards' }), h('p', { class: 'sub', text: 'Held to the reader but not known yet. Assign one to a person to let it charge.' }),
        h('div', { class: 'list' }, rejected.map((t) => h('div', { class: 'item' }, h('span', { class: 't mono', text: t.uid }), h('span', { class: 'r sub', text: dt(t.last_seen) }),
          h('span', { class: 's' }, `${t.count}×`, t.charge_point,
            h('span', { class: 'row' },
              people.length ? h('button', { class: 'btn small', 'data-testid': 'assign', text: 'Assign…', onclick: () => assignDialog(t, people, draw) }) : 'Add a person first',
              h('button', { class: 'btn small', text: 'Dismiss', onclick: async () => { if (await act(() => del('/rejected-tags/' + encodeURIComponent(t.uid)))) draw(); } }))))))) : null,
      people.length ? people.map((p) => personCard(p, cards.filter((c) => c.person_id === p.id), people, draw, extra, def)) : h('div', { class: 'card' }, empty('No people yet.')));
    const add = h('div', { class: 'card' }, h('h2', { text: 'Add a person' }), h('div', { class: 'row single' }, h('div', { class: 'grow' }, newName), h('button', { class: 'btn primary', 'data-testid': 'add-person', text: 'Add', onclick: addPerson })));
    const price = h('div', { class: 'card' }, h('h2', { text: 'Default price' }), h('p', { class: 'sub', text: 'Used when neither the person nor the card has its own price. Old sessions keep the price that was valid when they started.' }), def != null ? measured(ctkwh(def)) : null, priceHistory('default', 0, { changed: draw }));
    const archivedCard = archived.length ? h('div', { class: 'card' }, h('h2', { text: 'Archived' }), h('div', { class: 'list' }, archived.map((p) => h('div', { class: 'item' }, h('span', { class: 't', text: p.name }),
        h('span', { class: 's' }, h('span', { class: 'row' },
          h('button', { class: 'btn small', text: 'Unarchive', 'data-testid': 'unarchive', onclick: async () => { if (await act(() => patch('/people/' + p.id, { archived: false }), 'Restored')) draw(); } }))))))) : null;
    return [pagehead('People & cards'), h('div', { class: 'split' }, left, h('div', { class: 'column' }, add, price)), archivedCard];
  });
  await draw();
}

function personCard(p, cards, people, reload, extra, def) {
  const dflt = { text: 'the default price', price_e4: def ?? null };
  const viaPerson = p.price_e4 != null ? { text: `the price of ${p.name}`, price_e4: p.price_e4 } : dflt;
  const uid = h('input', { placeholder: 'Card number (UID)', class: 'mono', 'data-testid': 'card-uid-' + p.id, 'data-keep': 'card-uid-' + p.id });
  const lab = h('input', { placeholder: 'Label', maxlength: 80, 'data-testid': 'card-label-' + p.id, 'data-keep': 'card-label-' + p.id });
  return h('div', { class: 'card', 'data-testid': 'person-' + p.name },
    h('div', { class: 'row identity' },
      h('span', { class: 'avatar', 'aria-hidden': 'true', text: Array.from(p.name)[0]?.toUpperCase() }),
      h('div', {}, h('b', { text: p.name }), p.note ? h('div', { class: 'sub', text: p.note }) : null),
      viaPerson.price_e4 != null ? h('span', { class: 'sub num', text: ctkwh(viaPerson.price_e4) }) : null,
      h('div', { class: 'row' }, !p.active ? chip('inactive', 'bad') : null, p.monthly_limit_wh ? chip('limit ' + kwh(p.monthly_limit_wh), 'gray') : null, extra ? extra.chips(p) : null,
        h('button', { class: 'btn ghost small', text: 'Edit', 'data-testid': 'edit-person', onclick: () => personEdit(p, reload, extra) }),
        h('button', { class: 'btn ghost small danger', text: 'Archive', onclick: async () => {
          if (await confirmBox('Archive ' + p.name + '?', 'Their cards stop working. Sessions and statements are kept.', 'Archive', true, async () => { await patch('/people/' + p.id, { archived: true }); toast('Archived'); })) reload();
        } }))),
    h('h3', { text: 'Cards' }),
    cards.length ? h('div', { class: 'list cards' }, cards.map((c) => h('div', { class: 'item', 'data-testid': 'card-row' },
      h('span', { class: 't' }, icon('card', 18), c.label || 'Card', ' ', h('span', { class: 'mono sub', text: c.uid })), h('span', { class: 'r' }, c.status === 'blocked' ? chip('blocked', 'bad') : chip('active', 'ok'),
        c.kind === 'digital' ? chip('digital', 'gray') : null),
      h('span', { class: 's' }, c.valid_until ? 'until ' + F.lastDay(c.valid_until, app.tz) : null,
        h('span', { class: 'row' },
          h('button', { class: 'btn small', text: c.status === 'blocked' ? 'Unblock' : 'Block', 'data-testid': 'toggle-card', onclick: async () => { if (await act(() => patch('/cards/' + c.id, { status: c.status === 'blocked' ? 'active' : 'blocked' }))) reload(); } }),
          h('button', { class: 'btn small', text: 'Edit', onclick: () => cardEdit(c, people, reload) }),
          h('button', { class: 'btn small danger', text: 'Archive', onclick: async () => { if (await confirmBox('Archive card?', 'It stops working. Its sessions stay.', 'Archive', true, () => patch('/cards/' + c.id, { archived: true }))) reload(); } })),
        h('details', { 'data-open': 'price-card' + c.id }, h('summary', { text: 'Price' }), priceHistory('card', c.id, { inherit: viaPerson, changed: reload })))))) : empty('No cards yet.'),
    inlineForm([field('New card', uid), field('Label', lab)],
      h('button', { class: 'btn', text: 'Digital card', onclick: async () => { const c = await act(() => post('/cards/digital', { person_id: p.id, label: lab.value || 'Remote start' })); if (c) { toast('Created ' + c.uid); clear(lab); reload(); } } }),
      h('button', { class: 'btn', 'data-testid': 'add-card', text: 'Add card', onclick: async () => { if (await act(() => post('/cards', { uid: uid.value, label: lab.value, person_id: p.id }), 'Card added')) { clear(uid, lab); reload(); } } })),
    h('details', { class: 'separate', 'data-open': 'price-person' + p.id }, h('summary', { text: `Price for ${p.name}` }), h('p', { class: 'sub', text: 'Overrides the default price for all cards of this person.' }), priceHistory('person', p.id, { inherit: dflt, changed: reload })));
}
