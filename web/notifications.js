// Notification channels (email, webhook), the delivery log and recent events.
import { icon } from './icons.js';
import { tabs, h, redraw, get, post, put, del, act, dialog, confirmBox, field, inlineForm, chip, empty, dt, toast } from './lib.js';
import { templateEditor, deliveryList, stateChip } from './email.js';

const VARS_EVENT = [
  ['event.type, event.summary', 'What happened, in one sentence'],
  ['event.occurred_at, event.recorded_at, event.late', 'Times (RFC 3339) and whether it was reported late'],
  ['event.charge_point, event.connector, event.person, event.card', 'Where and who (card label)'],
  ['event.session', 'id, start, end, energy_kwh, amount_cents, price_ct_kwh, currency, reason (empty for other events)'],
  ['event.detail', 'Extra values of some events, e.g. detail.kwh'],
  ['Filters', '{{ x|money }}, {{ x|kwh }}, {{ x|date }}, {{ x|datetime }}, {{ x|tojson }}'],
];

const TYPES = [['email', 'Email'], ['webhook', 'Webhook']];

async function editChannel(c, people, cps, eventTypes, reload) {
  const isNew = !c;
  c = c || { name: '', type: 'email', enabled: true, events: [], person_ids: [], cp_ids: [], config: {} };
  c.person_ids = c.person_ids || [];
  c.cp_ids = c.cp_ids || [];
  const name = h('input', { value: c.name, maxlength: 60, 'data-testid': 'ch-name' });
  const type = h('select', { 'data-testid': 'ch-type', disabled: !isNew }, TYPES.map(([k, t]) => h('option', { value: k, text: t, selected: c.type === k })));
  const enabled = h('input', { type: 'checkbox', checked: c.enabled });
  const evs = eventTypes.map((t) => [t, h('input', { type: 'checkbox', checked: c.events.includes(t), 'data-testid': 'ev-' + t })]);
  // stored ids that are not in the list (archived or removed) stay visible and stay selected until the user unchecks them
  const pickers = (known, stored) => [...known, ...stored.filter((k) => !known.includes(k))].map((k) => [k, h('input', { type: 'checkbox', checked: stored.includes(k) })]);
  const pp = pickers(people.map((p) => p.id), c.person_ids);
  const cc = pickers(cps.map((p) => p.id), c.cp_ids);
  const personName = (id) => { const p = people.find((q) => q.id === id); return p ? (p.archived_at ? p.name + ' (archived)' : p.name) : `Unknown person #${id}`; };
  const who = h('select', { 'data-testid': 'ch-who' }, h('option', { value: 'all', text: 'Everyone' }), h('option', { value: 'only', text: 'Only these people' }));
  who.value = c.person_ids.length ? 'only' : 'all';
  const to = h('input', { value: (c.config.to || []).join(', '), placeholder: 'a@example.org, b@example.org', 'data-testid': 'ch-to' });
  const bcc = h('input', { value: (c.config.bcc || []).join(', '), placeholder: 'optional' });
  const url = h('input', { value: c.config.url || '', placeholder: 'https://example.org/hook', 'data-testid': 'ch-url', inputmode: 'url' });
  const ctype = h('input', { value: c.config.content_type || '', placeholder: 'application/json' });
  const wbody = h('textarea', { rows: 6, spellcheck: 'false', placeholder: 'Leave empty to send the event as JSON, or use Jinja2, e.g. {"text": {{ event.summary|tojson }}}', 'data-testid': 'ch-body' });
  wbody.value = c.config.body || '';
  const hdrs = h('textarea', { rows: 3, spellcheck: 'false', placeholder: c.config.header_names && c.config.header_names.length ? 'Stored: ' + c.config.header_names.join(', ') + ' (values are hidden). Enter lines to replace them all.' : 'Authorization: Bearer …' });
  const secret = h('input', { type: 'password', autocomplete: 'new-password', placeholder: c.config.secret_set ? 'set (hidden), type to replace' : 'optional signing secret' });
  const clearSecret = h('input', { type: 'checkbox' });
  const emailBox = h('div', { class: 'stack' });
  const hookBox = h('div', { class: 'stack' });
  let editor = null;
  const firstEvent = () => (evs.find(([, i]) => i.checked) || [eventTypes[0]])[0];
  const mount = () => {
    const email = type.value === 'email';
    emailBox.hidden = !email;
    hookBox.hidden = email;
    if (email && !editor) {
      editor = templateEditor({ scope: 'event', subject: c.config.subject || '', body: c.config.body || '', defaults: { subject: '', body: '' }, vars: VARS_EVENT, extra: () => ({ event_type: firstEvent() }) });
      emailBox.append(field('To', to, 'Separate addresses with commas.'), field('BCC', bcc), h('p', { class: 'sub', text: 'Leave subject and body empty to use the default text.' }), editor.node);
    }
  };
  type.addEventListener('change', mount);
  hookBox.append(field('URL', url, isNew ? 'http or https. Private network addresses are allowed.' : 'The server (scheme, host, port) cannot be changed. Create a new channel to use a different one.'), field('Content type', ctype, 'Leave empty for application/json.'), field('Body template (optional)', wbody),
    field('Extra headers (one per line)', hdrs), field('Signing secret', secret), h('label', { class: 'check' }, clearSecret, 'Remove the stored secret'));
  const list = (title, items, label) => h('details', {}, h('summary', { text: title }), h('div', { class: 'checks' }, items.map(([k, i]) => h('label', { class: 'check' }, i, label(k)))));
  const body = h('div', { class: 'stack' }, field('Name', name), field('Type', type), h('label', { class: 'check' }, enabled, 'Enabled'),
    list('Events', evs, (k) => k), field('Sessions and statements of', who), list('People', pp, personName),
    cps.length > 1 || c.cp_ids.length ? list('Only for these chargers (none selected = all)', cc, (k) => (cps.find((p) => p.id === k) || {}).name || k) : null, emailBox, hookBox);
  body.addEventListener('input', () => { if (editor) editor.preview(); });
  const peopleBox = body.querySelectorAll('details')[1];
  const showPeople = () => { peopleBox.hidden = who.value === 'all'; };
  who.addEventListener('change', showPeople);
  showPeople();
  mount();
  const split = (v) => v.split(',').map((x) => x.trim()).filter(Boolean);
  const originOf = (v) => { try { return new URL(v).origin; } catch { return ''; } };
  const submit = async () => {
    const config = type.value === 'email'
      ? { to: split(to.value), bcc: split(bcc.value), subject: editor.subject(), body: editor.body() }
      : { url: url.value, content_type: ctype.value, body: wbody.value };
    if (type.value === 'webhook') {
      if (!isNew && originOf(url.value) !== originOf(c.config.url || '')) throw new Error('The server of a channel cannot be changed. Create a new channel instead.');
      if (hdrs.value.trim()) {
        config.headers = {};
        for (const line of hdrs.value.split('\n').map((l) => l.trim()).filter(Boolean)) {
          const i = line.indexOf(':');
          if (i < 1) throw new Error('Enter headers as “Name: value”');
          config.headers[line.slice(0, i).trim()] = line.slice(i + 1).trim();
        }
      }
      if (secret.value) config.secret = secret.value;
      else if (clearSecret.checked) config.secret = '';
    }
    const payload = { name: name.value, type: type.value, enabled: enabled.checked, events: evs.filter(([, i]) => i.checked).map(([k]) => k), config };
    // the filters are only sent when they changed, so an edit of something else never rewrites them
    const picked = (l) => l.filter(([, i]) => i.checked).map(([k]) => k);
    const same = (a, b) => JSON.stringify([...a].sort()) === JSON.stringify([...b].sort());
    const chosen = who.value === 'all' ? [] : picked(pp);
    if (who.value === 'only' && !chosen.length) throw new Error('Choose at least one person, or “Everyone”');
    if (isNew || !same(chosen, c.person_ids)) payload.persons = who.value === 'all' ? 'all' : chosen;
    if (!same(picked(cc), c.cp_ids)) payload.cp_ids = picked(cc);
    await (isNew ? post('/notifications/channels', payload) : put('/notifications/channels/' + c.id, payload));
    toast('Saved');
  };
  if (await dialog(isNew ? 'New channel' : 'Edit channel', body, 'Save', submit)) reload();
}

export async function render(root) {
  // each card redraws on its own: an action never throws away what is typed in another one
  const channels = h('div', { class: 'card' });
  const offline = h('div', { class: 'card' });
  const deliveries = h('div', { class: 'card' });
  const events = h('div', { class: 'card' });
  const add = h('button', { class: 'btn primary', text: 'Add channel', 'data-testid': 'ch-add' });
  const drawChannels = () => redraw(channels, 'channels', true, () => Promise.all([get('/notifications/channels'), get('/notifications/settings'), get('/people?archived=1'), get('/charge-points')]), ([chs, set, people, cps]) => {
    add.onclick = () => editChannel(null, people, cps, set.event_types, drawChannels);
    return [h('div', { class: 'row between' }, h('h2', { text: 'Channels' }), add),
    h('p', { class: 'sub', text: 'Get an email or webhook call when something happens. Delivery runs in the background and never slows down the charger.' }),
    h('p', { class: 'sub', text: 'Filtering by person only affects session and statement events. Charger, card and email events are always delivered.' }),
    chs.length ? h('div', { class: 'list', 'data-testid': 'channels' }, chs.map((c) => h('div', { class: 'item', 'data-testid': 'channel-row' },
      h('span', { class: 't row' }, icon(c.type === 'webhook' ? 'webhook' : 'email', 20), c.name), h('span', { class: 'r' }, c.enabled ? chip(c.type, 'ok') : chip('off · ' + c.type, 'gray')),
      h('span', { class: 's' }, `${c.events.length} event${c.events.length === 1 ? '' : 's'}`,
        h('span', { class: 'row' },
          h('button', { class: 'btn small', text: 'Send test', 'data-testid': 'ch-test', onclick: async () => {
            const d = await act(() => post(`/notifications/channels/${c.id}/test`));
            if (d) { toast(d.state === 'sent' ? 'Test delivered' : 'Test: ' + (d.last_error || d.state), d.state === 'sent' ? 'ok' : 'err'); drawDeliveries(); }
          } }),
          h('button', { class: 'btn small', text: 'Edit', 'data-testid': 'ch-edit', onclick: () => editChannel(c, people, cps, set.event_types, drawChannels) }),
          h('button', { class: 'btn small danger', text: 'Delete', onclick: async () => { if (await confirmBox('Delete channel?', `“${c.name}” stops receiving events.`, 'Delete', true, async () => { await del('/notifications/channels/' + c.id); toast('Deleted'); })) drawChannels(); } })))))) : empty('No channels yet.')];
  });
  const drawOffline = () => redraw(offline, 'offline', true, () => get('/notifications/settings'), (set) => {
    const minutes = h('input', { type: 'number', min: 1, max: 1440, value: set.offline_minutes, 'data-testid': 'offline-min' });
    return [h('h2', { text: 'Charger offline' }), inlineForm([field('Report after (minutes)', minutes, 'Shorter interruptions, such as a nightly restart, are not reported.')],
      h('button', { class: 'btn primary', text: 'Save', onclick: async () => { if (await act(() => put('/notifications/settings', { offline_minutes: Number(minutes.value) }), 'Saved')) drawOffline(); } }))];
  });
  const drawDeliveries = () => redraw(deliveries, 'deliveries', true, () => get('/notifications/deliveries?limit=50'), (dels) => [h('h2', { text: 'Deliveries' }), deliveryList(dels, drawDeliveries, '/notifications/deliveries')]);
  const drawEvents = () => redraw(events, 'events', true, () => get('/events?limit=8'), (evs) => [h('h2', { text: 'Recent events' }), evs.length ? h('div', { class: 'list timeline' }, evs.map((e) => h('div', { class: 'item' }, h('span', { class: 't', text: e.summary }),
    h('span', { class: 's' }, dt(e.occurred_at), e.type, e.late ? chip('late', 'gray') : null)))) : empty('No events yet.')]);
  await Promise.all([drawChannels(), drawOffline(), drawDeliveries(), drawEvents()]);
  await redraw(root, 'page', true, async () => null, () => [tabs('Settings', 'notifications'),
    h('div', { class: 'split' }, channels, offline, deliveries, events)]);
}
export { stateChip };
