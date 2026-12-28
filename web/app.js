import { h, $, get, app, toast, ui } from './lib.js';
import { icon, logo } from './icons.js';
import * as overview from './overview.js';
import * as sessions from './sessions.js';
import * as billing from './billing.js';
import * as people from './people.js';
import * as charger from './charger.js';
import * as mail from './mail.js';
import * as notifications from './notifications.js';

const NAV = [['', 'Overview', 'home'], ['sessions', 'Sessions', 'bolt'], ['billing', 'Billing', 'receipt'], ['people', 'People & cards', 'users'], ['notifications', 'Notifications', 'bell'], ['charger', 'Charger', 'plug']];

let page = null; // {poll}

function parse() {
  const raw = location.hash.replace(/^#\/?/, '');
  const [path, q] = raw.split('?');
  const parts = path.split('/').filter(Boolean);
  return { name: parts[0] || '', rest: parts.slice(1), query: new URLSearchParams(q || '') };
}

function drawNav(active) {
  $('#badges').replaceChildren(h('a', { href: '#/notifications', 'aria-label': 'Notifications',
    'data-testid': 'tab-notifications', 'aria-current': active === 'notifications' ? 'page' : null }, icon('bell')));
  const items = NAV.map(([k, t, i]) => ({ k, t, i }));
  $('#nav').replaceChildren(h('div', { class: 'navlist' }, items.map(({ k, t, i }) => h('a', { class: 'navitem' + (k === active ? ' active' : ''), 'aria-current': k === active ? 'page' : null, href: '#/' + k, 'data-testid': 'nav-' + (k || 'overview') }, icon(i, 20), t))),
    h('p', { class: 'sub' }, 'v' + app.version));
  $('#tabbar').replaceChildren(...items.filter(({ k }) => k !== 'notifications').map(({ k, t, i }) => h('a', { class: k === active ? 'active' : '', 'aria-current': k === active ? 'page' : null, href: '#/' + k, 'data-testid': 'tab-' + (k || 'overview') }, icon(i, 20), h('span', { text: t.replace(' & cards', '') }))));
}

async function route() {
  const my = ui.newRoute();
  const r = parse();
  const known = NAV.some(([k]) => k === r.name);
  const name = known ? r.name : '';
  const title = name === 'sessions' && r.rest.length ? 'Session' :
    name === 'billing' && r.rest.length ? (r.rest[0] === 'mail' ? 'Mails' : 'Statement') : NAV.find(([k]) => k === name)[1];
  document.title = title + ' · Plugkeeper';
  drawNav(name);
  // every route gets its own container, so a slow poll of the page we left can't draw over the new one
  const view = h('div', { id: 'view', 'data-route': my });
  $('#view').replaceWith(view);
  page = null;
  try {
    let p;
    if (name === 'sessions') p = r.rest[0] ? await sessions.detail(view, r.rest[0]) : await sessions.list(view, r.query);
    else if (name === 'billing') p = r.rest[0] === 'mail' ? await mail.render(view) : r.rest[0] ? await billing.detail(view, r.rest[0]) : await billing.list(view, r.query);
    else if (name === 'people') p = await people.render(view, r.rest);
    else if (name === 'notifications') p = await notifications.render(view);
    else if (name === 'charger') p = await charger.render(view);
    else p = await overview.render(view);
    if (my === ui.route()) page = p || null;
  } catch (e) {
    if (my === ui.route()) { view.replaceChildren(h('div', { class: 'card' }, h('p', { class: 'err', text: e.message }), h('button', { class: 'btn', text: 'Try again', onclick: route }))); }
  }
  window.scrollTo(0, 0);
}

async function main() {
  $('#skip').onclick = (event) => { event.preventDefault(); $('#main').focus(); };
  for (const id of ['brandTop', 'brandSide']) $('#' + id).replaceChildren(logo(), h('span', { text: 'Plugkeeper' }));
  try {
    const m = await get('/meta');
    app.tz = m.tz;
    app.version = m.version;
    document.body.dataset.ocppPort = m.ocpp_port;
  } catch (e) { toast(e.message, 'err'); }
  addEventListener('hashchange', route);
  document.addEventListener('input', (e) => { if (e.target.closest('#view')) { ui.touch(); e.target.dataset.typed = '1'; } });
  setInterval(() => {
    if (document.visibilityState !== 'visible' || !page || !page.poll) return;
    // the guard drops the redraw if the user is in or has changed a field, or has left the page
    Promise.resolve(page.poll()).catch(() => {});
  }, 5000);
  route();
}
main();
