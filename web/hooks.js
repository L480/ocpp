// Start hooks of one charger: another system starts a charge with one HTTP call.
import { h, redraw, get, post, patch, del, act, toast, dialog, confirmBox, field, chip, empty, dt } from './lib.js';

const WORDS = { started: 'started', already_started: 'already started', busy: 'busy', not_plugged_in: 'not plugged in', card_refused: 'card refused', rejected: 'charger rejected it', offline: 'charger offline', error: 'error' };

async function showToken(hook, token) {
  const cmd = `curl -X POST -H 'Authorization: Bearer ${token}' ${location.origin}/hooks/start/${hook.id}`;
  const pre = h('pre', { 'data-testid': 'hook-curl', text: cmd });
  const copy = h('button', { class: 'btn small', 'data-testid': 'hook-copy', text: 'Copy', onclick: async () => {
    try {
      await navigator.clipboard.writeText(cmd);
      toast('Copied');
    } catch {
      const r = document.createRange();
      r.selectNodeContents(pre);
      getSelection().removeAllRanges();
      getSelection().addRange(r);
      toast('Press Ctrl+C to copy');
    }
  } });
  await dialog('Token for ' + hook.name, h('div', { class: 'stack' }, h('p', { text: 'Copy it now, it is not shown again.' }), pre, h('div', { class: 'row end' }, copy)), 'Done', async () => {}, false, true);
}

async function editHook(cp, hook, multi, reload) {
  const cards = (await get('/cards?archived=1')).filter((k) => !k.archived_at || (hook && k.id === hook.card_id));
  if (!cards.length) { toast('No active cards yet. Add a person and a card first.', 'err'); return; }
  const name = h('input', { value: hook ? hook.name : '', maxlength: 60, 'data-testid': 'hook-name' });
  const sel = h('select', { 'data-testid': 'hook-card' }, cards.map((k) => h('option', { value: k.id, text: `${k.person_name} · ${k.label || k.uid}` + (k.archived_at ? ' (archived)' : '') })));
  if (hook) sel.value = hook.card_id;
  const conn = h('input', { type: 'number', min: 1, value: hook ? hook.connector : 1, 'data-testid': 'hook-connector' });
  const enabled = h('input', { type: 'checkbox', checked: hook ? hook.enabled : true, 'data-testid': 'hook-enabled' });
  let made;
  const submit = async () => {
    if (!hook) {
      made = await post('/start-hooks', { name: name.value, charge_point: cp.id, connector: multi ? Number(conn.value) : 1, card_id: Number(sel.value) });
      return;
    }
    const b = {};
    if (name.value.trim() !== hook.name) b.name = name.value;
    if (Number(sel.value) !== hook.card_id) b.card_id = Number(sel.value);
    if (multi && Number(conn.value) !== hook.connector) b.connector = Number(conn.value);
    if (enabled.checked !== hook.enabled) b.enabled = enabled.checked;
    if (Object.keys(b).length) await patch('/start-hooks/' + hook.id, b);
  };
  const body = h('div', { class: 'stack' }, field('Name', name, 'Shown in the change log, e.g. the system that calls it.'), field('Card', sel, 'The charge is booked to this card.'), multi ? field('Connector', conn) : null,
    hook ? h('label', { class: 'check' }, enabled, 'Enabled') : null);
  if (await dialog(hook ? 'Edit start hook' : 'Add start hook', body, 'Save', submit)) {
    if (made) await showToken(made, made.token);
    reload();
  }
}

export function hooksCard(cp) {
  const box = h('div', { class: 'card', 'data-testid': 'hooks-' + cp.id });
  const multi = (cp.connectors || []).filter((k) => k.id > 0).length > 1;
  const draw = () => redraw(box, 'hooks-' + cp.id, true, async () => (await get('/start-hooks')).filter((x) => x.charge_point === cp.id), (hooks) => [
    h('div', { class: 'row between' }, h('h2', { text: 'Start hooks' }), h('button', { class: 'btn small', 'data-testid': 'hook-add', text: 'Add start hook', onclick: () => editHook(cp, null, multi, draw) })),
    h('p', { class: 'sub', text: 'Another system can start a charge with one of the cards, with one HTTP call. Each hook has its own token.' }),
    hooks.length ? h('div', { class: 'list' }, hooks.map((k) => h('div', { class: 'item', 'data-testid': 'hook-row' },
      h('span', { class: 't', text: k.name }), h('span', { class: 'r' }, k.broken ? chip(k.broken, 'bad') : k.enabled ? chip('on', 'ok') : chip('off', 'gray')),
      h('span', { class: 's' }, `${k.person_name} · ${k.card_label || k.card_uid}`, multi ? `connector ${k.connector}` : null,
        k.last_used_at ? `${dt(k.last_used_at)}: ${WORDS[k.last_result] || k.last_result}` : 'never called',
        h('span', { class: 'row' },
          h('button', { class: 'btn small', 'data-testid': 'hook-edit', text: 'Edit', onclick: () => editHook(cp, k, multi, draw) }),
          h('button', { class: 'btn small', 'data-testid': 'hook-rotate', text: 'New token', onclick: async () => {
            let r;
            if (await confirmBox('New token?', 'The old token stops working at once.', 'New token', true, async () => { r = await post(`/start-hooks/${k.id}/rotate`); })) { await showToken(r, r.token); draw(); }
          } }),
          h('button', { class: 'btn small danger', 'data-testid': 'hook-delete', text: 'Delete', onclick: async () => {
            if (await confirmBox('Delete start hook?', `“${k.name}” stops working.`, 'Delete', true, async () => { await del('/start-hooks/' + k.id); toast('Deleted'); })) draw();
          } })))))) : empty('No start hooks yet.')]);
  draw();
  return box;
}
