import { tabs, redraw, clear, h, get, post, patch, put, del, act, toast, dialog, confirmBox, field, inlineForm, chip, dt } from './lib.js';
import { connector, statusChip } from './overview.js';
import { chargerURL } from './format.mjs';
import { hooksCard } from './hooks.js';

const ok = (s) => /^(in sync)$/.test(s) ? 'ok' : /^(pending|not supported)/.test(s) ? 'gray' : /^sent/.test(s) ? 'warn' : 'bad';

export async function render(root) {
  const draw = (user = true) => redraw(root, 'page', user, () => Promise.all([get('/charge-points'), get('/unknown-charge-points')]), ([cps, unknown]) => {
    const id = h('input', { placeholder: 'e.g. WB1', maxlength: 48, 'data-testid': 'cp-new-id', 'data-keep': 'cp-new-id' });
    const name = h('input', { placeholder: 'e.g. Garage', maxlength: 80, 'data-testid': 'cp-new-name', 'data-keep': 'cp-new-name' });
    return [
      tabs('Settings', 'charger'),
      unknown.length ? h('div', { class: 'card' }, h('h2', { text: 'Unknown chargers' }), h('p', { class: 'sub', text: 'These tried to connect but are not set up. Add one to accept it.' }),
        h('div', { class: 'list' }, unknown.map((u) => h('div', { class: 'item' }, h('span', { class: 't mono', text: u.id }), h('span', { class: 'r sub', text: dt(u.last_seen) }),
          h('span', { class: 's' }, u.remote_addr, `${u.count}×`,
            h('span', { class: 'row' },
              h('button', { class: 'btn small', text: 'Add', onclick: () => { id.value = u.id; id.focus(); } }),
              h('button', { class: 'btn small', text: 'Dismiss', onclick: async () => { if (await act(() => del('/unknown-charge-points/' + encodeURIComponent(u.id)))) draw(); } }))))))) : null,
      cps.map((cp) => section(cp, draw, cps.length > 1)),
      h('div', { class: 'card' }, h('h2', { text: 'Add a charger' }), inlineForm([field('Charge point ID', id, 'Exactly as entered in the charger'), field('Name', name)],
        h('button', { class: 'btn primary', 'data-testid': 'cp-add', text: 'Add', onclick: async () => {
          if (await act(() => post('/charge-points', { id: id.value, name: name.value }), 'Charger added')) { clear(id, name); draw(); }
        } })))];
  });
  await draw();
  return { poll: null };
}

function section(cp, reload, multiple) {
  const conn = chargerURL(location.hostname, document.body.dataset.ocppPort || '8887');
  const status = h('div', { class: 'row', 'data-testid': 'live-' + cp.id });
  const drawStatus = () => redraw(status, 'live-' + cp.id, true, () => get('/charge-points/' + cp.id), (c) => [
    c.online ? chip('online', 'ok') : chip('offline', 'bad'), statusChip(connector(c)?.status, c.online)]);
  drawStatus();
  const cfg = h('div', { class: 'stack config' });
  const run = (label, path, body, msg) => h('button', { class: 'btn small', 'data-testid': 'cmd-' + path, text: label, onclick: async () => { if (await act(() => post(`/charge-points/${cp.id}/${path}`, body), msg || 'Done')) drawStatus(); } });
  async function settings(refresh) {
    const c = await act(() => get(`/charge-points/${cp.id}/config${refresh ? '?refresh=1' : ''}`));
    if (!c) return;
    const diff = c.recommended.filter((r) => r.status !== 'ok');
    await redraw(cfg, 'cfg-' + cp.id, true, async () => c, () => [
      h('div', { class: 'row between' }, h('h3', { text: 'Recommended settings' }), h('span', { class: 'sub', text: c.fetched_at ? 'read ' + dt(c.fetched_at) : 'not read yet' })),
      h('div', { class: 'scroll' }, h('table', {}, h('thead', {}, h('tr', {}, ['Setting', 'Now', 'Wanted', ''].map((t) => h('th', { text: t })))),
        h('tbody', {}, c.recommended.map((r) => h('tr', { title: r.why }, h('td', { class: 'mono', text: r.key }), h('td', { class: 'mono', text: r.current || '–' }), h('td', { class: 'mono', text: r.want }), h('td', {}, chip(r.status === 'ok' ? 'ok' : r.status, r.status === 'ok' ? 'ok' : 'warn'))))))),
      h('div', { class: 'row end' },
        h('button', { class: 'btn small', 'data-testid': 'cfg-read', text: 'Read from charger', onclick: () => settings(true) }),
        h('button', { class: 'btn small primary', 'data-testid': 'cfg-apply', disabled: !diff.length || !cp.online, text: 'Apply recommended', onclick: async () => {
          if (await confirmBox('Apply recommended settings?', `${diff.length} setting${diff.length > 1 ? 's' : ''} will be changed on the charger. Nothing else is touched.`, 'Apply', false, async () => { await post(`/charge-points/${cp.id}/apply-recommended`); toast('Settings applied'); })) settings(true);
        } })),
      h('details', {}, h('summary', { text: `All settings (${c.keys.length})` }), h('div', { class: 'scroll' }, h('table', {}, h('tbody', {}, c.keys.map((k) => h('tr', {}, h('td', { class: 'mono', text: k.key }),
        h('td', { class: 'mono', text: k.value }), h('td', {}, k.readonly ? chip('read only', 'gray') : h('button', { class: 'btn small', text: 'Change', onclick: () => change(k) }))))))))]);
  }
  async function change(k) {
    const v = h('input', { class: 'mono', value: k.value });
    const okd = await dialog('Change ' + k.key, field('Value', v), 'Change', async () => {
      const r = await put(`/charge-points/${cp.id}/config`, { key: k.key, value: v.value });
      toast('Charger answered: ' + r.status, r.status === 'Accepted' ? 'ok' : 'err');
    });
    if (okd) settings(true);
  }
  const log = h('div');
  const pass = h('input', { type: 'password', autocomplete: 'new-password', placeholder: cp.has_password ? 'unchanged' : 'none', 'data-testid': 'cp-pass-' + cp.id, 'data-keep': 'cp-pass-' + cp.id });
  const setting = (label, value, id) => h('div', { class: 'connection' },
    h('span', { class: 'label', text: label }), h('span', { class: 'mono', 'data-testid': id, text: value }));
  return h('div', { class: 'column', 'data-testid': 'charger-' + cp.id },
    multiple ? h('h2', { text: cp.name || cp.id }) : null,
    h('div', { class: 'split charger' },
    h('div', { class: 'column' },
    h('div', { class: 'card' },
      h('h2', { text: 'Connection' }),
      h('p', { class: 'sub', text: 'Enter these values in the charger.' + (cp.has_password ? '' : ' A password is optional.') }),
      setting('Server URL', conn.url, 'server-url'), setting('Charge point ID', cp.id), setting('Password', cp.has_password ? '••••••••' : 'none'),
      conn.hint ? h('p', { class: 'sub', 'data-testid': 'server-url-hint', text: conn.hint }) : null),
    hooksCard(cp),
    h('div', { class: 'card' }, h('h2', { text: 'OCPP configuration' }), cfg, h('button', { class: 'btn small', 'data-testid': 'cfg-show', text: 'Show settings', onclick: (e) => { e.target.remove(); settings(false); } }))),
    h('div', { class: 'column' },
    h('div', { class: 'card' }, h('h2', { text: 'Charger data' }),
      h('table', {}, h('tbody', {},
        h('tr', {}, h('th', { text: 'Status' }), h('td', {}, status)),
        [['Model', [cp.vendor, cp.model].filter(Boolean).join(' ') || '–'], ['Firmware', cp.firmware || '–'], ['Serial', cp.serial || '–'], ['Last seen', cp.last_seen_at ? dt(cp.last_seen_at) : 'never'], ['Address', cp.remote_addr || '–']]
          .map(([k, v]) => h('tr', {}, h('th', { text: k }), h('td', { text: v }))),
        h('tr', {}, h('th', { text: 'Card list' }), h('td', {}, chip(cp.list_status || 'pending', ok(cp.list_status || 'pending')), ` version ${cp.list_version}`, /^sent/.test(cp.list_status || '') ? h('div', { class: 'sub', 'data-testid': 'list-warning', text: 'The charger accepted the list but did not confirm its version. Cards may not work offline; check the recommended settings.' }) : null)))),
      h('div', { class: 'commands' }, run('Sync card list', 'sync-list', {}, 'Card list sent'), run('Request status', 'trigger', { message: 'StatusNotification' }, 'Requested'),
        run('Clear cache', 'clear-cache', {}, 'Cache cleared'), run('Unlock connector', 'unlock', { connector: 1 }, 'Unlocked'),
        h('button', { class: 'btn small', text: 'Reset…', onclick: async () => {
          const t = h('select', {}, h('option', { value: 'soft', text: 'Soft (restart software)' }), h('option', { value: 'hard', text: 'Hard (power cycle)' }));
          if (await dialog('Reset charger', field('Type', t), 'Reset', async () => { await post(`/charge-points/${cp.id}/reset`, { type: t.value }); toast('Reset sent'); }, true)) drawStatus();
        } }))),
    h('div', { class: 'card' }, h('h2', { text: 'Name and password' }), inlineForm([field('Name', h('input', { value: cp.name, id: 'cpn-' + cp.id, maxlength: 80, 'data-keep': 'cp-name-' + cp.id })), field('Password', pass, 'Optional. The charger sends it as HTTP Basic auth.')],
      h('button', { class: 'btn primary', text: 'Save', onclick: async () => {
        const b = { name: document.getElementById('cpn-' + cp.id).value };
        if (pass.value) b.password = pass.value;
        if (await act(() => patch('/charge-points/' + cp.id, b), 'Saved')) { clear(pass, document.getElementById('cpn-' + cp.id)); reload(); }
      } })),
      h('div', { class: 'row separate' },
        cp.has_password ? h('button', { class: 'btn small danger', text: 'Remove password', onclick: async () => { if (await act(() => patch('/charge-points/' + cp.id, { password: '' }), 'Password removed')) reload(); } }) : null,
        h('button', { class: 'btn small danger', text: 'Delete charger', onclick: async () => {
          if (await confirmBox('Delete ' + (cp.name || cp.id) + '?', 'Only possible while it has no sessions.', 'Delete', true, async () => { await del('/charge-points/' + cp.id); toast('Deleted'); })) reload();
        } }))),
    h('div', { class: 'card' }, h('details', { ontoggle: async (e) => {
      if (!e.target.open) return;
      const l = await act(() => get(`/charge-points/${cp.id}/log?limit=40`));
      if (l) await redraw(log, 'log-' + cp.id, true, async () => l, () => l.map((m) => h('div', {}, h('div', { class: 'sub', text: `${dt(m.ts)} ${m.dir} ${m.action}` }), h('pre', { text: m.payload }))));
    } }, h('summary', { text: 'Recent OCPP messages' }), log)))));
}
