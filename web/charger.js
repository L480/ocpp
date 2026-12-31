import { tabs, redraw, h, get, post, patch, put, del, act, toast, dialog, confirmBox, field, menu, chip, empty, dt } from './lib.js';
import { icon } from './icons.js';
import { connector, statusChip } from './panel.js';
import { chargerURL, applyToast } from './format.mjs';
import { hooksCard } from './hooks.js';

// what the charger has of its maximum current
const STORED = { applied: ['stored in the charger', 'ok'], pending: ['not confirmed yet', 'gray'], rejected: ['rejected by the charger', 'warn'], not_supported: ['not supported', 'gray'] };
const maxFact = (c) => (c.max_current == null ? 'none' : [`${c.max_current} A`, STORED[c.max_current_state] ? chip(...STORED[c.max_current_state]) : null]);

const ok = (s) => /^(in sync)$/.test(s) ? 'ok' : /^(pending|not supported)/.test(s) ? 'gray' : /^sent/.test(s) ? 'warn' : 'bad';

export async function render(root) {
  const draw = (user = true) => redraw(root, 'page', user, () => Promise.all([get('/charge-points'), get('/unknown-charge-points')]), ([cps, unknown]) => [
    tabs('Settings', 'charger', h('button', { class: cps.length ? 'btn' : 'btn primary', 'data-testid': 'cp-add', text: 'Add charger', onclick: () => addCharger('', draw) })),
    unknown.length ? h('div', { class: 'card' }, h('h2', { text: 'Unknown chargers' }), h('p', { class: 'sub', text: 'These chargers tried to connect but have not been added yet.' }),
      h('div', { class: 'list' }, unknown.map((u) => h('div', { class: 'item' }, h('span', { class: 't mono', text: u.id }), h('span', { class: 'r sub', text: dt(u.last_seen) }),
        h('span', { class: 's' }, u.remote_addr, `${u.count}×`,
          h('span', { class: 'row' },
            h('button', { class: 'btn small', text: 'Add', onclick: () => addCharger(u.id, draw) }),
            h('button', { class: 'btn small', text: 'Dismiss', onclick: async () => { if (await act(() => del('/unknown-charge-points/' + encodeURIComponent(u.id)))) draw(); } }))))))) : null,
    cps.length ? cps.map((cp) => section(cp, draw)) : h('div', { class: 'card' }, empty('No charger yet.'))]);
  await draw();
  return { poll: null };
}

async function addCharger(known, reload) {
  const id = h('input', { value: known, placeholder: 'e.g. WB1', maxlength: 48, 'data-testid': 'cp-new-id' });
  const name = h('input', { placeholder: 'e.g. Garage', maxlength: 80, 'data-testid': 'cp-new-name' });
  if (await dialog('Add charger', h('div', { class: 'stack' }, field('Charge point ID', id, 'Exactly as entered in the charger'), field('Name', name)), 'Add', async () => {
    await post('/charge-points', { id: id.value, name: name.value });
    toast('Charger added');
  })) reload();
}

async function editCharger(cp, reload) {
  const name = h('input', { value: cp.name, maxlength: 80, 'data-testid': 'cp-name' });
  const pass = h('input', { type: 'password', autocomplete: 'new-password', placeholder: cp.has_password ? 'unchanged' : 'none', 'data-testid': 'cp-pass' });
  const drop = h('input', { type: 'checkbox', onchange: () => { pass.disabled = drop.checked; } });
  const max = h('input', { type: 'number', min: 6, max: 80, step: 1, inputmode: 'numeric', placeholder: 'none', value: cp.max_current ?? '', 'data-testid': 'cp-max' });
  if (await dialog('Edit ' + (cp.name || cp.id), h('div', { class: 'stack' }, field('Name', name), field('Password', pass, 'Optional. The charger sends it as HTTP Basic auth.'),
    field('Maximum current (A)', max, 'No session can draw more. This does not replace the limit set by your electrician.'),
    cp.has_password ? h('label', { class: 'check' }, drop, 'Remove the password') : null), 'Save', async () => {
    const b = {};
    if (name.value !== cp.name) b.name = name.value;
    const m = max.value.trim() === '' ? null : Number(max.value);
    if (m !== (cp.max_current ?? null)) b.max_current = m;
    if (drop.checked) b.password = '';
    else if (pass.value) b.password = pass.value;
    if (!Object.keys(b).length) return;
    await patch('/charge-points/' + cp.id, b);
    toast('Saved');
  })) reload();
}

// what to enter in the charger
function connection(cp) {
  const conn = chargerURL(location.hostname, document.body.dataset.ocppPort || '8887');
  const setting = (label, value, id) => h('div', { class: 'connection' }, h('span', { class: 'label', text: label }), h('span', { class: 'mono', 'data-testid': id, text: value }));
  return h('div', { class: 'stack' },
    h('p', { class: 'sub', text: 'Enter these values in the settings of the charger.' + (cp.has_password ? '' : ' A password is optional.') }),
    setting('Server URL', conn.url, 'server-url'), setting('Charge point ID', cp.id), setting('Password', cp.has_password ? '••••••••' : 'none'),
    conn.hint ? h('p', { class: 'sub', 'data-testid': 'server-url-hint', text: conn.hint }) : null);
}

async function configDialog(cp) {
  const box = h('div', { class: 'stack config wide' });
  const load = (refresh) => redraw(box, 'cfg-' + cp.id, true, () => get(`/charge-points/${cp.id}/config${refresh ? '?refresh=1' : ''}`), (c) => {
    const diff = c.recommended.filter((r) => r.status !== 'ok');
    return [
      h('div', { class: 'row between' }, h('h3', { text: 'Recommended settings' }), h('span', { class: 'sub', text: c.fetched_at ? 'read ' + dt(c.fetched_at) : 'not read yet' })),
      h('div', { class: 'scroll' }, h('table', {}, h('thead', {}, h('tr', {}, ['Setting', 'Current value', 'Recommended', ''].map((t) => h('th', { text: t })))),
        h('tbody', {}, c.recommended.map((r) => h('tr', { title: r.why }, h('td', { class: 'mono', text: r.key }), h('td', { class: 'mono', text: r.current || '–' }), h('td', { class: 'mono', text: r.want }), h('td', {}, chip(r.status === 'ok' ? 'ok' : r.status, r.status === 'ok' ? 'ok' : 'warn'))))))),
      h('div', { class: 'row end' },
        h('button', { class: 'btn small', 'data-testid': 'cfg-read', text: 'Read from charger', onclick: () => act(() => load(true)) }),
        h('button', { class: 'btn small', 'data-testid': 'cfg-apply', disabled: !diff.length || !cp.online, text: 'Apply recommended', onclick: async () => {
          if (await confirmBox('Apply recommended settings?', `${diff.length} setting${diff.length > 1 ? 's' : ''} will be changed on the charger. Everything else stays the same.`, 'Apply', false, async () => { const t = applyToast((await post(`/charge-points/${cp.id}/apply-recommended`))?.results); toast(t.text, t.kind); })) act(() => load(true));
        } })),
      c.keys.length ? h('h3', { text: 'All settings' }) : null,
      h('div', { class: 'scroll' }, h('table', {}, h('tbody', {}, c.keys.map((k) => h('tr', {}, h('td', { class: 'mono', text: k.key }),
        h('td', { class: 'mono', text: k.value }), h('td', {}, k.readonly ? chip('read only', 'gray') : h('button', { class: 'btn small', text: 'Change', onclick: () => change(k) })))))))];
  });
  async function change(k) {
    const v = h('input', { class: 'mono', value: k.value });
    if (await dialog('Change ' + k.key, field('Value', v), 'Change', async () => {
      const r = await put(`/charge-points/${cp.id}/config`, { key: k.key, value: v.value });
      toast('Charger answered: ' + r.status, r.status === 'Accepted' ? 'ok' : 'err');
    })) act(() => load(true));
  }
  if (await act(() => load(false))) await dialog('OCPP configuration', box, 'Close', undefined, false, null);
}

async function logDialog(cp) {
  const l = await act(() => get(`/charge-points/${cp.id}/log?limit=40`));
  if (l) await dialog('Recent OCPP messages', h('div', { class: 'stack wide' }, l.length ? l.map((m) => h('div', {}, h('div', { class: 'sub', text: `${dt(m.ts)} ${m.dir} ${m.action}` }), h('pre', { text: m.payload }))) : empty('No messages yet.')), 'Close', undefined, false, null);
}

// Out of service or back: what the charger answers is what the person gets told
async function service(cp, out, reload) {
  const title = cp.name || cp.id;
  if (out) {
    if (await act(() => post(`/charge-points/${cp.id}/availability`, { type: 'operative' }), 'Back in service')) reload();
    return;
  }
  const text = 'Nobody can start charging until you put the charger back into service.' + (cp.session ? ' The running session continues, the charger is out of service once it ends.' : '');
  if (await confirmBox('Take ' + title + ' out of service?', text, 'Take out of service', false, async () => {
    const r = await post(`/charge-points/${cp.id}/availability`, { type: 'inoperative' });
    toast(r.status === 'Scheduled' ? 'Out of service after this session' : 'Out of service');
  })) reload();
}

function section(cp, reload) {
  const title = cp.name || cp.id;
  const status = h('div', { class: 'row', 'data-testid': 'live-' + cp.id });
  const drawStatus = () => redraw(status, 'live-' + cp.id, true, () => get('/charge-points/' + cp.id), (c) => [
    c.online ? chip('online', 'ok') : chip('offline', 'bad'), statusChip(connector(c)?.status, c.online)]);
  drawStatus();
  const run = (label, path, body, msg) => h('button', { class: 'btn small', 'data-testid': 'cmd-' + path, text: label, onclick: async () => { if (await act(() => post(`/charge-points/${cp.id}/${path}`, body), msg)) drawStatus(); } });
  const list = cp.list_status || 'pending';
  const outOfService = cp.out_of_service || connector(cp)?.status === 'Unavailable';
  const facts = [['Model', [cp.vendor, cp.model].filter(Boolean).join(' ') || '–'], ['Firmware', cp.firmware || '–'], ['Serial', cp.serial || '–'],
    ['Last seen', cp.last_seen_at ? dt(cp.last_seen_at) : 'never'], ['Address', cp.remote_addr || '–'], ['Card list', [chip(list, ok(list)), `version ${cp.list_version}`]]];
  return h('div', { class: 'column', 'data-testid': 'charger-' + cp.id },
    h('div', { class: 'card' },
      h('div', { class: 'row identity' },
        h('span', { class: 'avatar', 'aria-hidden': 'true' }, icon('bolt')),
        h('div', {}, h('b', { text: title }), cp.name ? h('div', { class: 'sub mono', text: cp.id }) : null),
        status,
        menu('Actions for ' + title, [
          { text: 'Edit', id: 'cp-edit', onclick: () => editCharger(cp, reload) },
          { text: 'Connection', id: 'cp-connection', onclick: () => dialog('Connection', connection(cp), 'Close', undefined, false, null) },
          { text: 'OCPP configuration', id: 'cp-config', onclick: () => configDialog(cp) },
          { text: 'Recent messages', id: 'cp-log', onclick: () => logDialog(cp) },
          { text: outOfService ? 'Put back into service' : 'Take out of service', id: 'cp-service', onclick: () => service(cp, outOfService, reload) },
          { text: 'Reset', onclick: async () => {
            const t = h('select', {}, h('option', { value: 'soft', text: 'Soft (restart software)' }), h('option', { value: 'hard', text: 'Hard (power cycle)' }));
            if (await dialog('Reset charger', field('Type', t), 'Reset', async () => { await post(`/charge-points/${cp.id}/reset`, { type: t.value }); toast('Reset sent'); }, true)) drawStatus();
          } },
          { text: 'Delete', danger: true, onclick: async () => {
            if (await confirmBox('Delete ' + title + '?', 'Only chargers without sessions can be deleted.', 'Delete', true, async () => { await del('/charge-points/' + cp.id); toast('Deleted'); })) reload();
          } }])),
      cp.last_seen_at ? [
        h('dl', { class: 'specs' }, facts.map(([k, v]) => h('div', {}, h('dt', { class: 'label', text: k }), h('dd', {}, v))),
          h('div', {}, h('dt', { class: 'label', text: 'Maximum current' }), h('dd', { 'data-testid': 'max-current' }, maxFact(cp)))),
        /^sent/.test(list) ? h('p', { class: 'sub', 'data-testid': 'list-warning', text: 'The charger accepted the list but did not confirm its version. Cards may not work offline; check the recommended settings.' }) : null,
        h('div', { class: 'commands' }, run('Sync card list', 'sync-list', {}, 'Card list sent'), run('Request status', 'trigger', { message: 'StatusNotification' }, 'Requested'),
          run('Clear cache', 'clear-cache', {}, 'Cache cleared'), run('Unlock connector', 'unlock', { connector: 1 }, 'Unlocked'),
          cp.smart_charging ? h('button', { class: 'btn small', 'data-testid': 'cmd-check-limit', text: 'Check current limit', onclick: async () => {
            const r = await act(() => post(`/charge-points/${cp.id}/check-limit`, { connector: 1 }));
            if (r) toast(r.limit == null ? 'The charger did not report a limit' : `The charger reports a limit of ${r.limit} A`);
          } }) : null),
      ] : connection(cp)),
    hooksCard(cp));
}
