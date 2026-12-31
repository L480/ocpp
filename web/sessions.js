import { icon } from './icons.js';
import { pagehead, tile, back, monthName, redraw, ui, h, get, post, patch, act, confirmBox, toast, field, chip, empty, kwh, money, perKwh, dt, span, qs, allSessions, download, app, F } from './lib.js';
import { sessionsCSV, fileName } from './csv.mjs';
import { powerChart } from './chart.js';

const stateChip = (x) => (x.ignored ? chip('ignored', 'gray') : x.state === 'active' ? chip('running', 'ok') : x.state === 'estimated' ? chip('end estimated', 'warn') : null);

export function sessionRow(x) {
  const [day, time] = dt(x.started_at).split(' ');
  return h('a', { class: 'record', href: '#/sessions/' + x.id, 'data-testid': 'session-row' },
    h('span', { class: 'stamp' }, day, h('span', { class: 'sub', text: ' ' + time })),
    h('span', { class: 'person', text: x.person_name || 'Unassigned' }),
    h('span', { class: x.card_label ? '' : 'mono', text: x.card_label || x.uid }),
    h('span', { class: 'num', text: F.duration(x.duration_s) + ' h' }),
    h('span', { class: 'num energy', text: kwh(x.energy_wh) }),
    h('span', { class: 'num', text: x.amount_cents != null ? money(x.amount_cents) : 'no price' }),
    h('span', { class: 'row' }, stateChip(x), x.needs_review ? chip('review', 'warn') : null,
      x.statement_number ? chip(x.statement_number, 'gray mono') : null), icon('next', 16));
}

const FILTERS = ['person', 'card_uid', 'from', 'to', 'state', 'billed', 'review'];

export async function list(root, query) {
  const rt = Number(root.dataset.route);
  const page = { poll: null };
  const f = {};
  for (const k of FILTERS) f[k] = query.get(k) || '';
  await redraw(root, 'page', true, () => Promise.all([get('/people?archived=1'), get('/cards?archived=1'), get(`/sessions?${qs(f)}&limit=50&offset=0`)]), ([people, cards, first]) => {
    const box = h('div', { class: 'card filter-card' });
    const totalsEl = h('div', { class: 'totals', 'data-testid': 'totals' });
    const listEl = h('div', { class: 'records', 'data-testid': 'session-list' });
    const more = h('button', { class: 'btn', text: 'Load more', hidden: true });
    let shown = 0;
    let month;
    const header = h('div', { class: 'record labels', 'aria-hidden': 'true' },
      ['Start', 'Person', 'Card', 'Duration', 'Energy', 'Amount', 'Status'].map((text, i) =>
        h('span', { class: i >= 3 && i <= 5 ? 'num' : '', text })));
    const count = chip('0', 'gray');
    const toggle = h('button', { class: 'btn filter-toggle', 'aria-controls': 'filters',
      'aria-expanded': String(!!qs(f)), onclick: () => toggle.setAttribute('aria-expanded', String(toggle.getAttribute('aria-expanded') !== 'true')) },
      icon('filter', 18), 'Filters', count, icon('next', 16));
    const reset = h('button', { class: 'btn ghost', text: 'Clear filters', onclick: () => {
      for (const k of FILTERS) f[k] = box.querySelector('[data-testid="f-' + k + '"]').value = '';
      reload();
    } });

    const opt = (v, t) => h('option', { value: v, text: t });
    const sel = (k, opts) => { const s = h('select', { 'data-testid': 'f-' + k, onchange: () => { f[k] = s.value; reload(); } }, opts); s.value = f[k]; return s; };
    const inp = (k, type) => h('input', { type, value: f[k], 'data-testid': 'f-' + k, onchange: (e) => { f[k] = e.target.value; reload(); } });
    const query_ = () => qs(f);

    function fill(r, append) {
      if (!append) { listEl.replaceChildren(header); month = null; shown = 0; }
      count.textContent = Object.values(f).filter(Boolean).length;
      count.hidden = reset.hidden = !qs(f);
      r.items.forEach((x) => {
        const key = dt(x.started_at).slice(0, 7);
        if (key !== month) listEl.append(h('div', { class: 'month', text: monthName(key) }));
        month = key;
        listEl.append(sessionRow(x));
      });
      shown += r.items.length;
      if (!shown) listEl.append(empty('No sessions match.'));
      more.hidden = shown >= r.totals.count;
      totalsEl.replaceChildren(...[['Sessions', String(r.totals.count)], ['Energy', kwh(r.totals.energy_wh)], ['Amount', money(r.totals.amount_cents)]].map(([l, v]) => tile(l, v)));
    }
    async function load(append, user) {
      const t = ui.begin(user, 'list', rt);
      let r;
      try { r = await get(`/sessions?${query_()}&limit=50&offset=${append ? shown : 0}`); } catch (e) { ui.end(t); throw e; } // or the refreshes stay held back
      ui.paint(t, () => fill(r, append));
    }
    function reload() {
      history.replaceState(null, '', '#/sessions' + (query_() ? '?' + query_() : ''));
      return load(false, true).catch((e) => toast(e.message, 'err'));
    }
    more.onclick = () => load(true, true).catch((e) => toast(e.message, 'err')); // the button stays usable

    box.append(toggle, h('div', { id: 'filters', class: 'form filters' },
      field('Person', sel('person', [opt('', 'Everyone'), opt('none', 'Unassigned'), ...people.map((p) => opt(p.id, p.name))])),
      field('Card', sel('card_uid', [opt('', 'All cards'), ...cards.map((c) => opt(c.uid, `${c.person_name} · ${c.label || c.uid}`))])),
      field('From', inp('from', 'date')), field('To', inp('to', 'date')),
      field('State', sel('state', [opt('', 'Any'), opt('active', 'Running'), opt('completed', 'Completed'), opt('estimated', 'End estimated'), opt('ignored', 'Ignored')])),
      field('Billing', sel('billed', [opt('', 'Any'), opt('0', 'Not billed'), opt('1', 'Billed')])),
      field('Review', sel('review', [opt('', 'Any'), opt('1', 'Needs review')]))));
    box.append(reset);
    const csv = h('button', { class: 'btn', 'data-testid': 'csv', onclick: async () => {
      const r = await act(() => allSessions(query_()));
      if (r) download(fileName('sessions', f.from, f.to), sessionsCSV(r.items, app.tz, app.currency));
    } }, icon('download', 18), 'Download CSV');
    fill(first, false);
    page.poll = () => (shown <= 50 ? load(false, false) : null);
    return [pagehead('Sessions', csv), totalsEl, box, h('div', { class: 'card' }, listEl, h('div', { class: 'row end' }, more))];
  });
  return page;
}

const REVIEW_LABEL = 'Save and mark as reviewed';

const REPORTED = { started_at: 'start', stopped_at: 'end', meter_start_wh: 'meter start', meter_stop_wh: 'meter end' };
function reportedText(k, v) {
  const val = v == null ? 'nothing' : k.endsWith('_at') ? dt(v) : F.kwh3(v) + ' kWh';
  return `${REPORTED[k]}: ${val}`;
}

export async function detail(root, id) {
  let running = false;
  let keep = null; // person and note typed but not saved: "Use reported values" keeps them through its redraw
  const draw = (user) => redraw(root, 'page', user, async () => { const [x, people] = await Promise.all([get('/sessions/' + id), get('/people?archived=1')]); return { x, people }; }, ({ x, people }) => {
    const fact = (k, v) => [h('dt', { text: k }), h('dd', {}, v)];
    running = x.state === 'active';
    const review = !running && x.needs_review && !x.ignored;
    // an archived person stays selectable on their own sessions, or saving would unassign it
    const personSel = h('select', { 'data-testid': 'e-person' }, h('option', { value: '', text: 'Unassigned' }), people.filter((p) => !p.archived_at || p.id === x.person_id).map((p) => h('option', { value: p.id, text: p.archived_at ? p.name + ' (archived)' : p.name })));
    personSel.value = x.person_id || '';
    const note = h('input', { value: x.note, maxlength: 500, 'data-testid': 'e-note' });
    const startIn = h('input', { type: 'datetime-local', value: F.toLocalInput(x.started_at, app.tz, true), step: 1 });
    const stopIn = h('input', { type: 'datetime-local', value: F.toLocalInput(x.stopped_at, app.tz, true), step: 1 });
    const m0 = h('input', { value: x.meter_start_wh != null ? F.kwh3(x.meter_start_wh) : '', inputmode: 'decimal' });
    const m1 = h('input', { value: x.meter_stop_wh != null ? F.kwh3(x.meter_stop_wh) : '', inputmode: 'decimal' });
    const edits = () => F.sessionPatch(x, { person: personSel.value, note: note.value, fix: !running, m0: m0.value, m1: m1.value, start: startIn.value, stop: stopIn.value }, app.tz);
    const onError = (e) => { if (e.status === 409) draw(true); }; // somebody else changed it: show the current state
    const send = async (extra, ok) => {
      const b = { ...edits(), ...extra, version: x.version };
      if (b.invalid) { toast('Meter readings can have up to 3 decimals, for example 12345.678', 'err'); return; }
      if (b.required) { toast('Start, end and meter readings are required. Clear a corrected field to go back to the value reported by the charger.', 'err'); return; }
      const r = await act(() => patch('/sessions/' + id, b), ok, onError);
      if (!r) return;
      // an edit that gives an implausible total is saved but stays open: say so right away
      if (r.needs_review && (b.reviewed || Object.keys(b).some((k) => k !== 'version')) && (r.review_reasons || []).includes('implausible')) toast(`Saved, but ${kwh(r.energy_wh)} looks implausible. Confirm it again if it is correct.`, 'err');
      draw(true);
    };
    const save = async () => {
      if (!Object.keys(edits()).length) { toast('Nothing changed'); return; }
      await send({}, 'Saved');
    };
    // one button for the review: it confirms the data as shown, or saves the edits and marks them reviewed
    const confirmBtn = h('button', { class: 'btn primary', 'data-testid': 'e-confirm', text: 'Confirm as is', onclick: () => send({ reviewed: true }, 'Confirmed') });
    const sync = () => { confirmBtn.textContent = Object.keys(edits()).length ? REVIEW_LABEL : 'Confirm as is'; };
    const form = h('div', { class: 'form' }, field('Person', personSel), field('Note', note),
      running ? null : [field('Start', startIn), field('End', stopIn), field('Meter start (kWh)', m0), field('Meter end (kWh)', m1)]);
    if (keep) {
      personSel.value = keep.person;
      note.value = keep.note;
      keep = null;
      sync();
    }
    form.addEventListener('input', sync);
    form.addEventListener('change', sync);
    const reasons = (x.review_reasons || []).map((c) => chip(F.reviewText[c] || c, 'warn'));
    const charging = F.chargingSeconds(x);
    const power = powerChart(x.meter_values || [], app.tz);
    const rows = F.phaseRows(x, running);
    const phases = rows.length ? rows : null;
    return [
      back('Sessions'),
      pagehead(`Session ${dt(x.started_at)}`, null,
        h('div', { class: 'row' }, stateChip(x), reasons, x.statement_number ? h('a', { class: 'chip gray mono', href: '#/billing/' + x.statement_id, text: 'Statement ' + x.statement_number }) : null)),
      h('div', { class: 'tiles four' },
        tile('Energy', kwh(x.energy_wh), x.energy_wh && charging ? `avg ${(x.energy_wh * 3.6 / charging).toFixed(1)} kW` : null, 'd-energy'),
        tile('Amount', x.amount_cents != null ? money(x.amount_cents) : '–', x.billed ? 'billed' : x.ignored ? 'not billed' : 'not billed yet', 'd-amount'),
        tile('Duration', F.duration(x.duration_s) + ' h', [x.stopped_at ? h('div', { 'data-testid': 'd-span' }, span(F.timeNear(x.started_at, x.stopped_at, app.tz), F.timeNear(x.stopped_at, x.started_at, app.tz))) : 'since ' + F.timeNear(x.started_at, new Date().toISOString(), app.tz),
          charging < x.duration_s ? h('div', { 'data-testid': 'd-charging', text: `${F.duration(charging)} h charging` }) : null]),
        tile('Price', x.price_e4 != null ? perKwh(x.price_e4) : 'none set',
          x.price_e4 != null ? F.priceSource[x.price_source] || x.price_source : null, 'd-price')),
      h('div', { class: 'pair' }, h('div', { class: 'column' },
      power ? h('div', { class: 'card' }, h('h2', { text: 'Power' }), power) : null,
      x.billed ? h('div', { class: 'card' }, h('p', { class: 'sub', text: 'This session is on a statement and cannot be changed. Cancel the statement first to edit it.' })) :
        x.ignored ? h('div', { class: 'card' }, h('p', { class: 'sub', text: 'This session is ignored and will not be billed. Restore it to edit or bill it.' }),
          h('div', { class: 'row end' }, h('button', { class: 'btn primary', 'data-testid': 'e-restore', text: 'Restore', onclick: async () => {
            if (await act(() => post(`/sessions/${id}/restore`, { version: x.version }), 'Restored', onError)) draw(true);
          } }))) :
        h('div', { class: 'card' }, h('h2', { text: review ? 'Review and correct' : 'Edit' }), x.overlap_note ? h('p', { class: 'err', 'data-testid': 'e-overlap', text: 'This session ' + x.overlap_note + '. Correct the readings or cancel the statement. Confirming does not resolve this.' }) : null, form,
          h('div', { class: 'row end' },
            x.reported ? h('button', { class: 'btn', 'data-testid': 'e-reported', text: 'Use reported values', onclick: async () => {
              if (await confirmBox('Use the reported values?', 'Your corrections to the times and readings are discarded. The person and note are kept.', 'Use reported values', false, async () => { try { await post(`/sessions/${id}/use-reported`, { version: x.version }); } catch (e) { onError(e); throw e; } toast('Reported values restored'); })) { keep = { person: personSel.value, note: note.value }; draw(true); }
            } }) : null,
            !running ? h('button', { class: 'btn', 'data-testid': 'e-ignore', text: 'Ignore session', onclick: async () => {
              if (await confirmBox('Ignore this session?', 'It will not count towards energy or billing. You can restore it later, and the raw messages are kept.', 'Ignore', false, async () => { try { await post(`/sessions/${id}/ignore`, { version: x.version }); } catch (e) { onError(e); throw e; } toast('Ignored'); })) draw(true);
            } }) : null,
            h('button', { class: review ? 'btn' : 'btn primary', 'data-testid': 'e-save', onclick: save, text: review ? 'Save without confirming' : 'Save' }), review ? confirmBtn : null))),
      h('div', { class: 'column' },
        h('div', { class: 'card' }, h('dl', { class: 'facts' },
            fact('Person', x.person_name || 'Unassigned'), fact('Card', [x.card_label && x.card_label + ' ', h('span', { class: 'mono', text: x.uid })]),
            fact('Charger', `${x.charge_point_name || x.charge_point} (connector ${x.connector})`),
            fact('Start', dt(x.started_at)), fact('End', x.stopped_at ? dt(x.stopped_at) : 'running'),
            fact('Meter', `${x.meter_start_wh != null ? F.kwh3(x.meter_start_wh) : '?'} → ${x.meter_stop_wh != null ? F.kwh3(x.meter_stop_wh) : x.last_meter_wh != null ? F.kwh3(x.last_meter_wh) : '?'} kWh`),
            x.last_meter_wh != null && x.meter_stop_wh != null && x.last_meter_wh > x.meter_stop_wh + 100 ? fact('Highest reading', h('span', { 'data-testid': 'd-highest', text: F.kwh3(x.last_meter_wh) + ' kWh' })) : null,
            x.late_energy_wh ? fact('Energy after billing', h('span', { 'data-testid': 'd-late', text: `${F.signedKwh(x.late_energy_wh)} kWh since the statement was created. If you cancel it, check the end reading.` })) : null,
            ...Object.entries(x.reported || {}).map(([k, v]) => fact('Reported by the charger', h('span', { 'data-testid': 'd-reported-' + k, text: reportedText(k, v) }))),
            running && x.current && x.current.limit != null ? fact('Maximum current', h('span', { 'data-testid': 'd-current', text: x.current.limit === 0 ? 'Paused' : x.current.limit + ' A' })) : null,
            x.stop_after_wh != null ? fact('Stop after', h('span', { 'data-testid': 'd-stop-after', text: kwh(x.stop_after_wh) })) : null,
            x.stop_reason ? fact('Ended by', F.stopReason[x.stop_reason] || x.stop_reason) : null,
            x.gap_before_wh ? fact('Gap before', `${kwh(x.gap_before_wh)} used since the previous session`) : null)),
      phases ? h('div', { class: 'card', 'data-testid': 'phases' }, h('h2', { text: 'Phases' }), h('div', { class: 'list' }, phases.map((r) => h('div', { class: 'item', 'data-testid': 'phase-' + r.phase },
        h('span', { class: 't', text: r.phase }), h('span', { class: 'r num', text: r.main }), r.small ? h('span', { class: 's', text: r.small }) : null)))) : null,
      (x.changes || []).length ? h('div', { class: 'card' }, h('h2', { text: 'Changes' }), h('div', { class: 'list' }, x.changes.map((c) => h('div', { class: 'item' },
        h('span', { class: 't', text: c.action }), h('span', { class: 'r sub', text: dt(c.ts) }), h('span', { class: 's', text: c.actor || '' }))))) : null,
      (x.messages || []).length ? h('div', { class: 'card' }, h('details', {}, h('summary', { text: 'Raw OCPP messages' }), x.messages.map((m) => h('div', {}, h('div', { class: 'sub', text: `${dt(m.ts)} ${m.dir} ${m.action}` }), h('pre', { text: m.payload }))))) : null))];
  });
  await draw(true);
  return { poll: () => (running ? draw(false) : null) };
}
