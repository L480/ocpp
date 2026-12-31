// Shared UI helpers: DOM builder, API client, toasts, dialogs.
import { icon } from './icons.js';
import * as F from './format.mjs';
import { createGuard } from './guard.mjs';

export const app = { tz: 'UTC', version: '', update: null, stop: [], currency: { code: 'EUR', name: 'Euro', money: '# €', unit: 'ct/kWh' } };
export { F };

export const ui = createGuard(() => !!document.querySelector('dialog[open], #view input:focus, #view select:focus, #view textarea:focus'));

export function h(tag, props, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue;
    if (k === 'class') e.className = v;
    else if (k === 'text') e.textContent = v;
    else if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k === 'value') e.value = v;
    else if (v === true) e.setAttribute(k, '');
    else e.setAttribute(k, v);
  }
  // text next to other nodes in a flex row would merge into one item; keep each piece its own box
  if (props && /(^| )s( |$)/.test(props.class || '')) kids = kids.flat(Infinity).map((k) => (typeof k === 'string' ? h('span', { text: k }) : k));
  add(e, kids);
  return e;
}

function add(e, kids) {
  for (const k of kids.flat(Infinity)) {
    if (k == null || k === false) continue;
    e.append(k instanceof Node ? k : document.createTextNode(String(k)));
  }
}

export const $ = (sel, root = document) => root.querySelector(sel);

export async function api(method, path, body) {
  const r = await fetch('/api/v1' + path, {
    method,
    headers: body === undefined ? {} : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const t = await r.text();
  let j = null;
  try { j = t ? JSON.parse(t) : null; } catch { /* not JSON */ }
  if (!r.ok) throw Object.assign(new Error((j && j.error) || `Request failed (HTTP ${r.status})`), { status: r.status });
  return j;
}
export const get = (p) => api('GET', p);
export const post = (p, b = {}) => api('POST', p, b);
export const patch = (p, b) => api('PATCH', p, b);
export const put = (p, b) => api('PUT', p, b);
export const del = (p) => api('DELETE', p);

export function toast(msg, kind = 'ok') {
  const t = h('div', { class: 'toast ' + kind, role: kind === 'err' ? 'alert' : 'status' }, icon(kind === 'err' ? 'warn' : 'check'), msg);
  const box = $('#toasts');
  box.append(t);
  if (box.matches(':popover-open')) box.hidePopover();
  box.showPopover(); // above an open dialog
  setTimeout(() => t.remove(), kind === 'err' ? 7000 : 3500);
}

// run an action, show errors as toast, return its result or undefined; onError sees the failure (e.g. to reload on 409)
export async function act(fn, okMsg, onError) {
  try {
    const r = await fn();
    if (okMsg) toast(okMsg);
    return r === undefined ? true : r;
  } catch (e) {
    toast(e.message, 'err');
    if (onError) onError(e);
    return undefined;
  }
}

// A dialog stays open until its request worked: submit() runs on the OK button, a failure shows inside the dialog and the
// input stays; it also stays when submit() resolves to false. Resolves true after success, false on cancel (cancelText null
// leaves the button out; Escape still cancels).
let dialogs = 0;
export function dialog(title, body, okText, submit = async () => {}, danger = false, cancelText = 'Cancel') {
  return new Promise((resolve) => {
    const id = 'dialog-title-' + ++dialogs; // a dialog can open another one
    const d = h('dialog', { class: 'dlg', 'aria-labelledby': id, 'data-testid': 'dialog' });
    const err = h('p', { class: 'err', role: 'alert', hidden: true, 'data-testid': 'dlg-error' });
    const close = (v) => { d.close(); d.remove(); resolve(v); };
    const ok = h('button', { class: 'btn ' + (danger ? 'danger' : 'primary'), 'data-testid': 'dlg-ok', text: okText, onclick: async () => {
      ok.disabled = true;
      err.hidden = true;
      try { if (await submit() !== false) return close(true); } catch (e) { err.textContent = e.message; err.hidden = false; }
      ok.disabled = false;
    } });
    d.append(h('h2', { id, text: title }), h('div', { class: 'stack dialog-body' }, body, err), h('div', { class: 'row end' }, cancelText && h('button', { class: 'btn', 'data-testid': 'dlg-cancel', onclick: () => close(false), text: cancelText }), ok));
    d.addEventListener('cancel', () => { d.remove(); resolve(false); });
    document.body.append(d);
    d.showModal();
  });
}

export const confirmBox = (title, text, okText = 'OK', danger = false, submit) => dialog(title, h('p', { text }), okText, submit, danger);

// shows a text that is not shown again, with a copy button
export function secretDialog(title, text, secret, id) {
  const pre = h('pre', { 'data-testid': id + '-secret', text: secret });
  const copy = h('button', { class: 'btn small', 'data-testid': id + '-copy', text: 'Copy', onclick: async () => {
    try {
      await navigator.clipboard.writeText(secret);
      toast('Copied');
    } catch {
      const r = document.createRange();
      r.selectNodeContents(pre);
      getSelection().removeAllRanges();
      getSelection().addRange(r);
      toast('Press Ctrl+C to copy');
    }
  } });
  return dialog(title, h('div', { class: 'stack' }, h('p', { text }), pre, h('div', { class: 'row end' }, copy)), 'Done', async () => {}, false, null);
}

export const dt = (iso) => F.datetime(iso, app.tz);
// from – to, breaking only at the dash
export const span = (from, to) => [h('span', { class: 'nowrap', text: from + ' –' }), ' ', h('span', { class: 'nowrap', text: to })];
export const kwh = (wh) => F.kwh(wh) + ' kWh';
export const money = (c) => (c < 0 ? '-' : '') + app.currency.money.replace('#', F.amount(Math.abs(c)));
export const perKwh = (e4) => F.ct(e4) + ' ' + app.currency.unit;

export function field(label, input, hint) {
  return h('label', { class: 'field' }, h('span', { text: label }), input, hint && h('small', { class: 'sub', text: hint }));
}

export function inlineForm(fields, ...buttons) {
  return h('div', { class: 'form inline' }, fields, h('div', { class: 'row end' }, buttons));
}

// "..." button with the actions of one row; items: {text, onclick, danger, id}
export function menu(label, items) {
  const pop = h('div', { class: 'menu', popover: 'auto', role: 'menu', 'aria-label': label }, items.map((i) =>
    h('button', { type: 'button', role: 'menuitem', class: i.danger ? 'danger' : '', 'data-testid': i.id, text: i.text, onclick: () => { pop.hidePopover(); i.onclick(); } })));
  const btn = h('button', { type: 'button', class: 'btn ghost more', 'aria-label': label, 'aria-haspopup': 'menu', 'aria-expanded': 'false', 'data-testid': 'menu' }, icon('more'));
  btn.popoverTargetElement = pop; // the browser closes it on Escape and on a click elsewhere
  pop.addEventListener('beforetoggle', (e) => {
    if (e.newState !== 'open') return;
    const r = btn.getBoundingClientRect(), up = innerHeight - r.bottom < items.length * 44 + 80; // room above the tab bar
    pop.style.right = document.documentElement.clientWidth - r.right + 'px';
    pop.style.top = scrollY + (up ? r.top - 4 : r.bottom + 4) + 'px';
    pop.style.translate = up ? '0 -100%' : '';
  });
  pop.addEventListener('toggle', (e) => {
    btn.setAttribute('aria-expanded', String(e.newState === 'open'));
    if (e.newState === 'open') pop.firstElementChild.focus({ preventScroll: true });
  });
  pop.addEventListener('keydown', (e) => {
    const all = [...pop.children], step = { ArrowDown: 1, ArrowUp: -1 }[e.key];
    if (e.key === 'Tab') pop.hidePopover();
    if (!step) return;
    e.preventDefault();
    all[(all.indexOf(document.activeElement) + step + all.length) % all.length].focus();
  });
  return [btn, pop];
}

export const chip = (text, kind = '') => h('span', { class: 'chip ' + kind, text });

export function empty(text) { return h('p', { class: 'sub empty' }, icon('empty', 24), text); }

// triggers a browser download of a text file
export function download(name, text) {
  const a = h('a', { href: URL.createObjectURL(new Blob([text], { type: 'text/csv;charset=utf-8' })), download: name });
  document.body.append(a);
  a.click();
  setTimeout(() => { URL.revokeObjectURL(a.href); a.remove(); }, 1000);
}

// all pages of a sessions query (the API caps a page at 1000)
export async function allSessions(query) {
  const out = [];
  let totals;
  for (let off = 0; ; off += 1000) {
    const r = await get(`/sessions?${query}&limit=1000&offset=${off}`);
    totals = r.totals;
    out.push(...r.items);
    if (r.items.length < 1000 || out.length >= r.totals.count) break;
  }
  return { items: out, totals };
}

export function qs(o) {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(o)) if (v !== '' && v != null && v !== false) p.set(k, v === true ? '1' : v);
  return p.toString();
}

// Holds the height meanwhile: WebKit lays out a query container (#view) before its new children have boxes, the page is short
// for that moment and jumps to the top.
export function swap(target, ...nodes) {
  target.style.minHeight = target.offsetHeight + 'px';
  target.replaceChildren(...nodes);
  void target.offsetHeight; // the new content is laid out before the height is let go
  target.style.minHeight = '';
}

// The only way a page replaces content after a request: load first, then build the nodes directly before they go in,
// and only if the user is still on this page, nothing newer started and no field is being edited (guard.mjs).
export async function redraw(target, key, user, load, build) {
  const view = target.closest && target.closest('[data-route]'); // a page of an earlier route keeps its own number
  const t = ui.begin(user, key, view ? Number(view.dataset.route) : ui.route());
  let data;
  try { data = await load(); } catch (e) { ui.end(t); throw e; }
  return ui.paint(t, () => {
    // fields marked data-keep keep what the user typed, whichever action redraws the page. The values wait in the view, so a
    // field that a nested redraw builds later (a price form inside a card) finds them too; leaving the page drops them.
    const kept = (target.closest('#view') || target)._kept ||= new Map();
    target.querySelectorAll('[data-keep][data-typed]').forEach((e) => kept.set(e.dataset.keep, e.value));
    const open = [...target.querySelectorAll('details[data-open][open]')].map((d) => d.dataset.open); // a redraw closes nothing the user opened
    swap(target, ...[build(data)].flat(Infinity).filter((k) => k != null && k !== false));
    target.querySelectorAll('details[data-open]').forEach((d) => { if (open.includes(d.dataset.open)) d.open = true; });
    target.querySelectorAll('[data-keep]').forEach((e) => { if (kept.has(e.dataset.keep)) { e.value = kept.get(e.dataset.keep); e.dataset.typed = '1'; kept.delete(e.dataset.keep); } });
  });
}

// a field of an action clears itself once the action worked, so the redraw does not bring its text back
export function clear(...inputs) { inputs.forEach((i) => { i.value = ''; delete i.dataset.typed; (i.closest('#view') || {})._kept?.delete(i.dataset.keep); }); }

export function pagehead(title, actions, badges, sub) {
  return h('div', { class: 'pagehead' }, h('div', {},
    h('div', { class: 'row' }, h('h1', {}, title), badges), sub), actions);
}

const sections = {
  Billing: [['', 'Statements', 'statements'], ['email', 'Sent emails']],
  Settings: [['charger', 'Charger'], ['prices', 'Prices'], ['email', 'Email', 'email-settings'], ['notifications', 'Notifications']],
};

export function tabs(section, active, actions) {
  return [pagehead(section, actions), h('nav', { class: 'tabs', 'aria-label': section },
    sections[section].map(([key, text, id = key]) => h('a', {
      href: '#/' + section.toLowerCase() + (key ? '/' + key : ''), text, 'data-testid': 'tab-' + id,
      'aria-current': key === active ? 'page' : null,
    })))];
}

export const back = (label) => h('a', { class: 'back', href: '#/' + label.toLowerCase() }, icon('back', 18), label);
export const monthName = (key) => new Date(key + '-01T12:00Z').toLocaleString('en', { month: 'long', year: 'numeric', timeZone: 'UTC' });

export function measured(value, id) {
  const [number, unit] = String(value).split(' ');
  return h('div', { class: 'measure', 'data-testid': id }, number, unit && h('span', {}, ' ' + unit));
}

export function tile(label, value, sub, id) {
  return h('div', { class: 'card tile' }, h('span', { class: 'label', text: label }),
    measured(value, id), sub && h('div', { class: 'sub' }, sub));
}
