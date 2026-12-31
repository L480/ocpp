import { tabs, measured, redraw, clear, h, get, post, put, patch, del, act, toast, dialog, confirmBox, field, inlineForm, empty, money, perKwh, app, F } from './lib.js';

export const currentPrice = (entries) => {
  const now = Date.now();
  return entries.find((p) => Date.parse(p.valid_from) <= now);
};

export async function render(root) {
  const box = h('div', { class: 'pair', 'data-testid': 'prices-default' });
  const dyn = h('div', {});
  const pay = h('div', {});
  await Promise.all([drawDefault(box), drawTariff(dyn), drawPayment(pay)]);
  await redraw(root, 'page', true, async () => null, () => [
    tabs('Settings', 'prices'), dyn, box,
    h('p', { class: 'sub' }, 'People and cards can have a custom price. Choose Price in their menu under ', h('a', { href: '#/people', text: 'People & cards' }), '.'),
    pay,
    h('div', { class: 'card', 'data-testid': 'currency' }, h('h2', { text: 'Currency' }),
      h('div', { class: 'row between' }, h('span', {}, `${app.currency.name} (${app.currency.code})`, h('div', { class: 'sub', text: `Amounts are shown as ${money(633)}, prices in ${app.currency.unit}.` })),
        h('button', { class: 'btn', 'data-testid': 'currency-change', text: 'Change', onclick: () => currencyDialog(() => render(root)) })))]);
}

// "14:15" while the rate ends today, else with the date
const until = (iso) => (F.dateOnly(iso, app.tz) === F.dateOnly(new Date().toISOString(), app.tz) ? F.datetime(iso, app.tz).slice(11) : F.datetime(iso, app.tz));

// The dynamic price another system sends through the API; the card exists only while it is in use.
function drawTariff(box) {
  const draw = () => redraw(box, 'prices-tariff', true, () => get('/tariff'), (t) => !t.active ? null : h('div', { class: 'card', 'data-testid': 'tariff' },
    h('h2', { text: 'Dynamic price' }),
    h('p', { class: 'sub', text: 'Sent by another system through the API. It replaces the default price, but custom prices for people and cards still apply.' }),
    t.current ? h('div', { class: 'row' }, measured(perKwh(t.current.price_e4), 'tariff-now'),
      h('span', { class: 'sub', 'data-testid': 'tariff-until' }, `until ${until(t.current.end)}` + (t.until ? ` · prices known until ${F.datetime(t.until, app.tz)}` : '')))
      : h('p', { 'data-testid': 'tariff-none', text: 'There is no price for the current time, so the default price applies.' }),
    h('div', { class: 'row end' }, h('button', { class: 'btn danger', 'data-testid': 'tariff-remove', text: 'Remove', onclick: async () => {
      if (await confirmBox('Remove the dynamic price?', 'From now on, the default price applies. Energy charged until now keeps its dynamic price.', 'Remove', true, async () => { await del('/tariff'); toast('Removed'); })) draw();
    } }))));
  return draw();
}

// Where statements are paid to; with it, open statements in euros get a QR code that fills in the bank transfer.
function drawPayment(box) {
  const draw = () => redraw(box, 'prices-payment', true, () => get('/payment'), (p) => h('div', { class: 'card', 'data-testid': 'payment' },
    h('h2', { text: 'Payment' }),
    p.iban ? h('dl', { class: 'bank', 'data-testid': 'payment-facts' }, [['Account holder', p.name], ['IBAN', groups(p.iban)], p.bic ? ['BIC', p.bic] : null].filter(Boolean).map(([k, v]) => h('div', {}, h('dt', { text: k }), h('dd', { class: k === 'IBAN' ? 'mono' : '', text: v }))))
      : h('p', { class: 'sub', text: 'Add your bank details and open statements get a QR code that fills in the bank transfer, on the statement page and in its PDF.' }),
    app.currency.code !== 'EUR' ? h('p', { class: 'sub', 'data-testid': 'payment-euro', text: 'The QR code only works with euros.' }) : null,
    h('div', { class: 'row end' },
      p.iban ? h('button', { class: 'btn danger', 'data-testid': 'payment-remove', text: 'Remove', onclick: async () => {
        if (await confirmBox('Remove the bank details?', 'Statements get no QR code until you add them again.', 'Remove', true, async () => { await put('/payment', { name: '', iban: '', bic: '' }); toast('Removed'); })) draw();
      } }) : null,
      h('button', { class: 'btn', 'data-testid': 'payment-edit', text: p.iban ? 'Change' : 'Add bank details', onclick: () => paymentDialog(p, draw) }))));
  return draw();
}

const groups = (iban) => iban.replace(/(.{4})(?=.)/g, '$1 ');

async function paymentDialog(p, reload) {
  const name = h('input', { value: p.name || '', maxlength: 70, autocomplete: 'off', 'data-testid': 'pay-name' });
  const iban = h('input', { value: groups(p.iban || ''), autocomplete: 'off', spellcheck: 'false', class: 'mono', 'data-testid': 'pay-iban' });
  const bic = h('input', { value: p.bic || '', maxlength: 11, autocomplete: 'off', spellcheck: 'false', placeholder: 'optional', 'data-testid': 'pay-bic' });
  const ok = await dialog('Bank details', h('div', { class: 'stack' }, field('Account holder', name), field('IBAN', iban), field('BIC', bic, 'Only needed for banks that ask for it.')), 'Save', async () => {
    await put('/payment', { name: name.value, iban: iban.value, bic: bic.value });
    toast('Saved');
  });
  if (ok) reload();
}

async function currencyDialog(reload) {
  const c = await act(() => get('/currency'));
  if (!c) return;
  const sel = h('select', { 'data-testid': 'currency-select' }, c.currencies.map((k) => h('option', { value: k.code, text: `${k.name} (${k.code})`, selected: k.code === c.code })));
  const ok = await dialog('Change currency', h('div', { class: 'stack' }, field('Currency', sel),
    h('p', { class: 'sub', text: 'Amounts are not converted. All prices, sessions and statements, including older ones, keep their numbers and show the new currency.' })), 'Save', async () => {
    app.currency = await put('/currency', { code: sel.value });
    toast('Currency saved');
  });
  if (ok) reload();
}

const today = () => F.dateOnly(new Date().toISOString(), app.tz);

// Saves a new entry. A start in the past first shows what it changes; false if the user steps back.
async function savePrice(b) {
  if (b.valid_from < today()) {
    const pv = await post('/prices?dry_run=1', b);
    const msg = pv.changed
      ? `${pv.changed} unbilled session${pv.changed > 1 ? 's' : ''} will be recalculated: ${money(pv.old_cents)} becomes ${money(pv.new_cents)}. Sessions on a statement never change.`
      : 'No unbilled sessions are affected. Sessions on a statement never change.';
    if (!await confirmBox('This price starts in the past', msg, 'Save price', false, () => post('/prices', b))) return false;
  } else await post('/prices', b);
  toast('Price saved');
  return true;
}

function inputs() {
  return {
    price: h('input', { inputmode: 'decimal', placeholder: '34.36', 'data-testid': 'price-input', 'data-keep': 'price-input' }),
    from: h('input', { type: 'date', value: today(), 'data-testid': 'price-from', 'data-keep': 'price-from' }),
    label: h('input', { placeholder: 'e.g. New supplier', maxlength: 80, 'data-testid': 'price-label', 'data-keep': 'price-label' }),
  };
}

// entries of one scope: "from – to, price, label"
function history(l, scope, again) {
  const end = (p) => (p.valid_to ? F.dateOnly(new Date(Date.parse(p.valid_to) - 1000).toISOString(), app.tz) : 'now');
  return h('div', { class: 'list' }, l.map((p) => h('div', { class: 'item', 'data-testid': 'price-row' },
    h('span', { class: 't' }, `${F.dateOnly(p.valid_from, app.tz)} – ${end(p)}`), h('span', { class: 'r num', text: p.price_e4 == null ? 'no custom price' : perKwh(p.price_e4) }),
    h('span', { class: 's' }, p.label || '',
      h('span', { class: 'row' },
        h('button', { class: 'btn small', text: 'Edit', onclick: () => edit(p, scope, again) }),
        h('button', { class: 'btn small danger', text: 'Delete', onclick: () => remove(p, again) }))))));
}

function drawDefault(box) {
  const draw = () => redraw(box, 'prices-default', true, () => get('/prices?scope=default&ref=0'), (l) => {
    const price = currentPrice(l), f = inputs();
    return [
      h('div', { class: 'card' }, h('h2', { text: 'Default price' }),
        h('p', { class: 'sub', text: 'Used when neither the person nor the card has a custom price. Sessions keep the price that applied when they started.' }),
        price ? h('div', { class: 'row' }, measured(perKwh(price.price_e4)),
          h('span', { class: 'sub' }, 'since ' + F.dateOnly(price.valid_from, app.tz) + (price.label ? ' · ' + price.label : ''))) : null,
        l.length ? history(l, 'default', draw) : empty('No price yet.')),
      h('div', { class: 'card' }, h('h2', { text: 'Add a price' }),
        inlineForm([field(`New price (${app.currency.unit})`, f.price), field('Valid from', f.from), field('Label', f.label)],
          h('button', { class: 'btn primary', 'data-testid': 'price-save', text: 'Add price', onclick: async () => {
            const e4 = F.parsePriceCt(f.price.value);
            if (e4 == null) { toast(`Enter the price as a number, for example 34.36 (${app.currency.unit})`, 'err'); return; }
            if (await act(() => savePrice({ scope: 'default', ref_id: 0, price_e4: e4, valid_from: f.from.value, label: f.label.value }))) { clear(...Object.values(f)); draw(); }
          } })))];
  });
  return draw();
}

// The price of a person or a card in a dialog. inherit says what applies without one: { text, price_e4 }
export async function priceDialog(title, scope, ref, inherit, reload) {
  const f = inputs();
  const box = h('div', { class: 'stack', 'data-testid': 'prices-' + scope + '-' + ref });
  const other = inherit.text + (inherit.price_e4 != null ? ` (${perKwh(inherit.price_e4)})` : '');
  let own = false, changed = false;
  const draw = () => redraw(box, 'prices-' + scope + ref, true, () => get(`/prices?scope=${scope}&ref=${ref}`), (l) => {
    own = l.length > 0 && l[0].price_e4 != null;
    return [
      currentPrice(l)?.price_e4 == null ? h('p', { class: 'sub', text: `Currently using ${other}.` }) : null,
      l.length ? history(l, scope, () => { changed = true; return draw(); }) : null,
      h('div', { class: 'form separate' }, field(`New price (${app.currency.unit})`, f.price), field('Valid from', f.from), field('Label', f.label)),
      own ? h('p', { class: 'sub', text: `Leave the price empty to go back to ${other}.` }) : null];
  });
  if (!await act(draw)) return;
  const saved = await dialog(title, box, 'Add price', async () => {
    const e4 = F.parsePriceCt(f.price.value), ends = own && f.price.value.trim() === '';
    if (e4 == null && !ends) throw new Error('Enter the price as a number, for example 34.36');
    return savePrice({ scope, ref_id: ref, price_e4: ends ? null : e4, valid_from: f.from.value, label: f.label.value });
  }, false, 'Close');
  if (saved || changed) reload();
}

async function remove(p, again) {
  if (await confirmBox('Delete price entry?', 'Sessions that are already on a statement keep their price. Unbilled sessions will use the previous entry.', 'Delete', true, async () => { await del('/prices/' + p.id); toast('Deleted'); })) again();
}

async function edit(p, scope, again) {
  // a start that is not local midnight keeps its time; the dialog never changes what it did not touch
  const midnight = F.isLocalMidnight(p.valid_from, app.tz);
  const origFrom = midnight ? F.dateOnly(p.valid_from, app.tz) : F.toLocalInput(p.valid_from, app.tz, true);
  const price = h('input', { value: p.price_e4 == null ? '' : F.ct(p.price_e4), inputmode: 'decimal', placeholder: app.currency.unit });
  const from = h('input', { type: midnight ? 'date' : 'datetime-local', step: midnight ? null : 1, value: origFrom });
  const label = h('input', { value: p.label, maxlength: 80 });
  const ok = await dialog('Edit price entry', h('div', { class: 'stack' }, field(`Price (${app.currency.unit})`, price, scope !== 'default' ? 'Leave empty to end the custom price' : ''), field('Valid from', from), field('Label', label),
    h('p', { class: 'sub', text: 'Sessions that are already billed keep their price.' })), 'Save', async () => {
    const e4 = price.value.trim() === '' && scope !== 'default' ? null : F.parsePriceCt(price.value);
    if (e4 === null && price.value.trim() !== '' || price.value.trim() === '' && scope === 'default') throw new Error('Enter the price as a number, for example 34.36');
    const when = !midnight && from.value.length === 16 ? from.value + ':00' : from.value;
    const diff = F.formDiff({ price_e4: p.price_e4, valid_from: origFrom, label: p.label }, { price_e4: e4, valid_from: when, label: label.value });
    if (diff.valid_from !== undefined && !midnight) diff.valid_from = F.fromLocalInput(when, app.tz, p.valid_from);
    if (!Object.keys(diff).length) return;
    await patch('/prices/' + p.id, diff);
    toast('Saved');
  });
  if (ok) again();
}
