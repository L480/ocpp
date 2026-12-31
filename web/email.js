// Billing emails: schedule, template editor with live preview, delivery log.
import { icon } from './icons.js';
import { tabs, h, redraw, ui, get, post, put, act, field, inlineForm, chip, empty, dt, money, toast, confirmBox, app } from './lib.js';

export const stateChip = (s) => chip({ sent: 'sent', pending: 'waiting', sending: 'sending', failed: 'failed', unknown: 'unknown', dismissed: 'dismissed', expired: 'expired' }[s] || s,
  { sent: 'ok', pending: 'warn', sending: 'warn', failed: 'bad', unknown: 'bad', dismissed: 'gray', expired: 'gray' }[s]);

export const VARS_STATEMENT = [
  ['person.name, person.email', 'Who is billed'],
  ['person.details', 'Details on statements, as entered for this person'],
  ['statement.number, statement.total, statement.energy_kwh', 'Number, total in cents, energy'],
  ['statement.session_count, statement.period_start, statement.period_end', 'Number of sessions, start and end of the period'],
  ['statement.period, statement.paid, statement.created_at', 'Months of the sessions, e.g. "January – February 2026"; true once it is paid; creation time'],
  ['statement.record_only', 'True if the statements of this person are for the record only'],
  ['month, month_iso', 'Month of the period end, e.g. "November 2026" and "2026-11"'],
  ['sessions', 'List: date, start, end (with the date if it is another day), duration, energy_kwh, price_ct, amount (cents), card, charge_point'],
  ['skipped_sessions', 'Sessions not included yet (review or no price)'],
  ['payment', 'Bank transfer (none without a payment QR code): holder, iban, reference and qr, the address of the image'],
  ['currency.code, currency.unit', 'e.g. EUR and ct/kWh, as chosen under Settings → Prices'],
  ['Filters', '{{ x|money }} cents → 6.33 €, {{ x|kwh }} → 18.42 kWh, {{ x|date }}, {{ x|datetime }}, |tojson'],
];

// subject + body editor with a live preview; used for statement emails and for notification channels
export function templateEditor({ scope, subject, body, defaults, vars, extra }) {
  const subj = h('input', { value: subject, 'data-testid': 'tpl-subject', maxlength: 300 });
  const text = h('textarea', { rows: 14, spellcheck: 'false', 'data-testid': 'tpl-body' });
  text.value = body;
  const err = h('div', { class: 'err', role: 'alert', 'data-testid': 'tpl-error' });
  const frame = h('iframe', { class: 'preview', sandbox: '', title: 'Preview', 'data-testid': 'tpl-preview' });
  const psub = h('div', { class: 'sub', 'data-testid': 'tpl-preview-subject' });
  let timer = 0;
  const key = 'preview-' + scope + Math.random();
  const preview = async () => {
    const t = ui.begin(true, key);
    let r;
    try {
      r = await post('/email/preview', { scope, subject: subj.value, body: text.value, ...(extra ? extra() : {}) });
    } catch (e) { r = { error: e.message }; }
    ui.paint(t, () => {
      if (r.error) { err.textContent = (r.line ? `Line ${r.line}: ` : '') + r.error; return; }
      err.textContent = '';
      psub.textContent = 'Subject: ' + r.subject;
      frame.src = '/api/v1/email/preview/' + r.token;
    });
  };
  const later = () => { clearTimeout(timer); timer = setTimeout(preview, 400); };
  subj.addEventListener('input', later);
  text.addEventListener('input', later);
  setTimeout(preview, 0);
  const node = h('div', { class: 'stack editor' }, h('div', { class: 'stack' }, field('Subject', subj), field('Body (HTML, Jinja2)', text),
    h('details', {}, h('summary', { text: 'Available variables' }), h('table', { class: 'vars' }, h('tbody', {}, vars.map(([k, d]) => h('tr', {}, h('td', { class: 'mono', text: k }), h('td', { class: 'sub', text: d }))))),
      h('p', { class: 'sub', text: 'Example: {{ statement.total|money }} or {% for s in sessions %}…{% endfor %}. Unknown variables cause an error, so you can spot typos right away.' })),
    err), h('div', { class: 'stack' }, psub, frame));
  return {
    node, preview, subject: () => subj.value, body: () => text.value,
    reset: () => { subj.value = defaults.subject; text.value = defaults.body; preview(); },
  };
}

export async function render(root) {
  // each card redraws on its own: an action never throws away what is typed in another one
  const schedule = h('div', { class: 'card' });
  const text = h('div', { class: 'card' });
  let refresh = () => {}; // the preview shows what the switches do
  const drawSchedule = () => redraw(schedule, 'schedule', true, () => get('/email/settings'), (set) => {
    const sc = set.schedule;
    const on = h('input', { type: 'checkbox', checked: sc.enabled, 'data-testid': 'sch-on' });
    const day = h('select', { 'data-testid': 'sch-day' }, Array.from({ length: 28 }, (_, i) => h('option', { value: i + 1, text: String(i + 1), selected: sc.day === i + 1 })));
    const time = h('input', { type: 'time', value: sc.time, 'data-testid': 'sch-time' });
    const bcc = h('input', { value: (set.bcc || []).join(', '), placeholder: 'optional, comma separated', 'data-testid': 'bcc', inputmode: 'email' });
    const attach = h('input', { type: 'checkbox', checked: set.attach_pdf, 'data-testid': 'sch-pdf' });
    const code = h('input', { type: 'checkbox', checked: set.payment_qr, 'data-testid': 'sch-qr' });
    const dry = h('div', { 'data-testid': 'dry' });
    const smtp = set.smtp;
    const saveSettings = async () => {
      if (await act(() => put('/email/settings', { bcc: bcc.value.split(',').map((x) => x.trim()).filter(Boolean), schedule: { enabled: on.checked, day: Number(day.value), time: time.value }, attach_pdf: attach.checked, payment_qr: code.checked }), 'Saved')) { drawSchedule(); refresh(); }
    };
    const dryRun = async () => {
      const r = await act(() => get('/email/dry-run'));
      if (!r) return;
      await redraw(dry, 'dry', true, async () => r, () => r.items.length ? h('div', { class: 'list' }, h('p', { class: 'sub', text: 'The next run would send:' }), r.items.map((i) => h('div', { class: 'item' }, h('span', { class: 't', text: `${i.person} <${i.email}>` }), h('span', { class: 'r num', text: money(i.amount_cents) }), h('span', { class: 's', text: `${i.sessions} sessions` }))))
        : empty('The next run has nothing to send.'));
    };
    return [h('h2', { text: 'Schedule' }),
      !smtp.configured ? h('div', { class: 'banner bad', 'data-testid': 'smtp-missing' }, h('span', { text: 'Email is not configured. Set ' + smtp.missing.join(', ') + ' in the container environment.' })) : null,
      h('p', { class: 'sub', text: smtp.configured ? `Sending from ${smtp.from} via ${smtp.host}:${smtp.port} (${smtp.security}).` : 'People with “Monthly email” turned on get their statement automatically.' }),
      h('label', { class: 'check' }, on, 'Send statements automatically'),
      h('label', { class: 'check' }, attach, 'Attach the statement as a PDF'),
      h('label', { class: 'check' }, code, 'Show a payment QR code in the email'),
      h('p', { class: 'sub', text: 'The QR code needs your bank details under Settings → Prices and only appears on open statements in euros.' }),
      h('div', { class: 'form' }, field('Day of month', day, 'Bills everything up to the end of the previous month.'), field('Time (' + app.tz + ')', time), field('BCC', bcc, 'Up to 10 addresses that receive a copy of every statement email.')),
      set.next_run ? h('p', { 'data-testid': 'next-run' }, 'Next run: ', h('b', { text: dt(set.next_run) })) : h('p', { class: 'sub', text: 'Automatic sending is off.' }),
      h('div', { class: 'row end' }, h('button', { class: 'btn', text: 'Dry run', 'data-testid': 'dry-run', onclick: dryRun }), h('button', { class: 'btn primary', text: 'Save', 'data-testid': 'sch-save', onclick: saveSettings })), dry];
  });
  const drawText = () => redraw(text, 'text', true, () => Promise.all([get('/email/template'), get('/email/settings')]), ([tpl, set]) => {
    const editor = templateEditor({ scope: 'statement', subject: tpl.subject, body: tpl.body, defaults: { subject: tpl.default_subject, body: tpl.default_body }, vars: VARS_STATEMENT });
    refresh = editor.preview;
    const to = h('input', { type: 'email', placeholder: 'you@example.org', 'data-testid': 'test-to', 'data-keep': 'test-to' });
    return [h('h2', { text: 'Email text' }), h('p', { class: 'sub', text: 'The email contains the statement as a table. The preview uses fictional data.' }), editor.node,
      h('div', { class: 'row end' },
        h('button', { class: 'btn', text: 'Reset to default', 'data-testid': 'tpl-reset', onclick: async () => {
          if (await confirmBox('Reset the email text?', 'This replaces your changes with the default text.', 'Reset', true, async () => { await post('/email/template/reset'); toast('Reset'); })) drawText();
        } }),
        h('button', { class: 'btn primary', text: 'Save text', 'data-testid': 'tpl-save', onclick: () => act(() => put('/email/template', { subject: editor.subject(), body: editor.body() }), 'Saved') })),
      inlineForm([field('Send a test email to', to)], h('button', { class: 'btn', text: 'Send test email', 'data-testid': 'test-send', disabled: !set.smtp.configured, onclick: async () => {
        const d = await act(() => post('/email/test', { to: to.value, subject: editor.subject(), body: editor.body() }));
        if (d) { toast(d.state === 'sent' ? 'Test email sent' : 'Test email: ' + (d.last_error || d.state), d.state === 'sent' ? 'ok' : 'err'); }
      } }))];
  });
  await Promise.all([drawSchedule(), drawText()]);
  await redraw(root, 'page', true, async () => null, () => [tabs('Settings', 'email'), schedule, text]);
}

export async function sent(root) {
  const draw = () => redraw(root, 'page', true, () => get('/email/log'), (log) => [
    tabs('Billing', 'email'), h('div', { class: 'card' }, h('h2', { text: 'Delivery log' }),
      h('p', { class: 'sub' }, 'You can change the schedule and email text under ', h('a', { href: '#/settings/email', text: 'Settings → Email' }), '.'),
      deliveryList(log, draw, '/email'))]);
  await draw();
}

// list of deliveries with retry / dismiss for the ones that need attention
export function deliveryList(items, reload, base) {
  if (!items.length) return empty('Nothing sent yet.');
  return h('div', { class: 'list', 'data-testid': 'log' }, items.map((d) => h('div', { class: 'item', 'data-testid': 'log-row' },
    h('span', { class: 't', text: d.type === 'webhook' ? (d.channel_name || 'Webhook') + ' · ' + (d.event_type || 'test') : `${d.recipient} · ${d.subject}` }), h('span', { class: 'r' }, stateChip(d.state)),
    h('span', { class: 's' }, dt(d.sent_at || d.created_at), d.trigger !== 'event' ? d.trigger : null, d.attempts > 1 ? `${d.attempts} attempts` : null,
      d.bcc && d.bcc.length ? 'BCC ' + d.bcc.length : null, d.attach_pdf ? 'with PDF' : null, d.http_status ? 'HTTP ' + d.http_status : null,
      d.last_error && d.state !== 'sent' ? h('span', { class: 'err', text: d.last_error }) : null, d.warning ? h('span', { class: 'row sub' }, icon('warn', 16), d.warning) : null,
      d.state === 'unknown' ? h('span', { class: 'sub', text: 'The server stopped while sending. It may or may not have arrived.' }) : null,
      h('span', { class: 'row' },
        ['failed', 'unknown', 'expired'].includes(d.state) ? h('button', { class: 'btn small', text: 'Retry', 'data-testid': 'log-retry', onclick: async () => { if (await act(() => post(`${base}/${d.id}/retry`, {}), 'Queued')) reload(); } }) : null,
        ['failed', 'unknown', 'pending', 'expired'].includes(d.state) ? h('button', { class: 'btn small', text: 'Dismiss', 'data-testid': 'log-dismiss', onclick: async () => { if (await act(() => post(`${base}/${d.id}/dismiss`, {}), 'Dismissed')) reload(); } }) : null)))));
}
