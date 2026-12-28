import { tabs, measured, redraw, clear, h, get, post, patch, del, act, toast, dialog, confirmBox, field, inlineForm, empty, ctkwh, app, F } from './lib.js';

export const currentPrice = (entries) => {
  const now = Date.now();
  return entries.find((p) => Date.parse(p.valid_from) <= now);
};

export async function render(root) {
  const box = h('div', { class: 'pair', 'data-testid': 'prices-default' });
  await drawHistory(box, 'default', 0);
  await redraw(root, 'page', true, async () => null, () => [
    tabs('Settings', 'prices'), box,
    h('p', { class: 'sub' }, 'A person or a single card can have its own price: open ', h('a', { href: '#/people', text: 'People & cards' }), '.')]);
}

const today = () => F.dateOnly(new Date().toISOString(), app.tz);

export function priceHistory(scope, ref, options) {
  const box = h('div', { class: 'stack', 'data-testid': 'prices-' + scope + '-' + ref });
  drawHistory(box, scope, ref, options);
  return box;
}

// editable price history of one scope: "from – to, price, label"
// inherit says what applies when this scope has no price of its own: { text, price_e4 }; changed redraws the page, whose
// other histories show what they inherit from this one
function drawHistory(box, scope, ref, { inherit = null, changed = null } = {}) {
  const draw = (user = true) => redraw(box, 'prices-' + scope + ref, user, () => get(`/prices?scope=${scope}&ref=${ref}`), (l) => {
    const end = (p) => (p.valid_to ? F.dateOnly(new Date(Date.parse(p.valid_to) - 1000).toISOString(), app.tz) : 'now');
    const history = l.length ? h('div', { class: 'list' }, l.map((p) => h('div', { class: 'item', 'data-testid': 'price-row' },
        h('span', { class: 't' }, `${F.dateOnly(p.valid_from, app.tz)} – ${end(p)}`), h('span', { class: 'r num', text: p.price_e4 == null ? 'no override' : ctkwh(p.price_e4) }),
        h('span', { class: 's' }, p.label || '',
          h('span', { class: 'row' },
            h('button', { class: 'btn small', text: 'Edit', onclick: () => edit(p) }),
            h('button', { class: 'btn small danger', text: 'Delete', onclick: () => remove(p) }))))))
        : scope === 'default' ? empty('No price yet.') : h('p', { class: 'sub' }, inherit ? `Using ${inherit.text}${inherit.price_e4 != null ? ': ' + ctkwh(inherit.price_e4) : ''}.` : 'Using the default price.');
    if (scope !== 'default') return [history, form()];
    const price = currentPrice(l);
    return [
      h('div', { class: 'card' }, h('h2', { text: 'Default price' }),
        h('p', { class: 'sub', text: 'Used when neither the person nor the card has its own price. Old sessions keep the price that was valid when they started.' }),
        price ? h('div', { class: 'row' }, measured(ctkwh(price.price_e4)),
          h('span', { class: 'sub' }, 'since ' + F.dateOnly(price.valid_from, app.tz) + (price.label ? ' · ' + price.label : ''))) : null,
        history),
      h('div', { class: 'card' }, h('h2', { text: 'Add a price' }), form())];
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
  return draw();
}
