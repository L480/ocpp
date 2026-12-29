import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { createGuard } from '../web/guard.mjs';
import { formDiff, sessionPatch, signedKwh, isLocalMidnight, chargerURL, statusText, powerSeconds, chargingSeconds } from '../web/format.mjs';

test('a redraw of a page the user left is dropped', () => {
  const g = createGuard();
  g.newRoute();
  const t = g.begin(true);
  g.newRoute();
  let painted = false;
  assert.equal(g.paint(t, () => { painted = true; }), false);
  assert.equal(painted, false);
});

test('only the newest redraw of a region paints', () => {
  const g = createGuard();
  g.newRoute();
  const old = g.begin(false), fresh = g.begin(false);
  assert.equal(g.ok(old), false);
  assert.equal(g.ok(fresh), true);
  assert.equal(g.ok(g.begin(false, 'other')), true); // regions are independent
  assert.equal(g.ok(fresh), true);
});

test('a refresh never overwrites a field the user is in or has changed; an answer to the user does', () => {
  let focused = false;
  const g = createGuard(() => focused);
  g.newRoute();
  focused = true;
  assert.equal(g.ok(g.begin(false)), false);
  assert.equal(g.ok(g.begin(true)), true);
  focused = false;
  g.touch();
  assert.equal(g.ok(g.begin(false)), false);
  assert.equal(g.paint(g.begin(true), () => {}), true);
  assert.equal(g.isDirty(), false, 'a successful save resets the edit state');
  assert.equal(g.ok(g.begin(false)), true, 'live values continue');
});

test('the check happens when the DOM is touched, not when the request started', () => {
  let focused = false;
  const g = createGuard(() => focused);
  g.newRoute();
  const t = g.begin(false);
  focused = true; // the user clicked into a field while the request was running
  assert.equal(g.paint(t, () => assert.fail('painted')), false);
});

test('forms send only what changed', () => {
  assert.deepEqual(formDiff({ a: 1, b: 'x', c: null }, { a: 1, b: 'y', c: null }), { b: 'y' });
  assert.deepEqual(formDiff({ a: 1 }, { a: 1 }), {});
  assert.deepEqual(formDiff({ c: null }, { c: 5 }), { c: 5 });
});

const x = { person_id: 3, note: '', meter_start_wh: 1000, meter_stop_wh: 5000, started_at: '2026-03-10T10:00:00Z', stopped_at: '2026-03-10T11:00:00Z' };
const form = { person: '3', note: '', fix: true, m0: '1.000', m1: '5.000', start: '2026-03-10T11:00:00', stop: '2026-03-10T12:00:00' };

test('an untouched session form patches nothing', () => {
  assert.deepEqual(sessionPatch(x, form, 'Europe/Berlin'), {});
});

test('only the edited session field is sent', () => {
  assert.deepEqual(sessionPatch(x, { ...form, m1: '5.500' }, 'Europe/Berlin'), { meter_stop_wh: 5500 });
  assert.deepEqual(sessionPatch(x, { ...form, note: 'n' }, 'Europe/Berlin'), { note: 'n' });
});

test('late energy shows its sign', () => {
  assert.equal(signedKwh(1200), '+1.20');
  assert.equal(signedKwh(-500), '\u22120.50');
});

test('a price start with a time is not treated as midnight', () => {
  assert.equal(isLocalMidnight('2026-03-09T23:00:00Z', 'Europe/Berlin'), true);
  assert.equal(isLocalMidnight('2026-03-10T08:30:00Z', 'Europe/Berlin'), false);
});

// pages change the DOM after a request only through redraw() or ui.paint()
test('no page replaces content on its own', () => {
  const allowed = { 'sessions.js': 2, 'charge.js': 1 }; // inside the paint callback of the list; the brand of the link page
  for (const f of readdirSync('web').filter((n) => n.endsWith('.js') && !['lib.js', 'app.js', 'chart.js', 'icons.js'].includes(n))) {
    const src = readFileSync('web/' + f, 'utf8');
    assert.equal((src.match(/innerHTML|outerHTML|insertAdjacentHTML/g) || []).length, 0, f);
    assert.equal((src.match(/replaceChildren\(/g) || []).length, allowed[f] || 0, f);
    assert.equal((src.match(/\bshow\(/g) || []).length, 0, f);
    assert.equal((src.match(/\(done\) =>/g) || []).length, 0, f + ': dialogs run their request inside the dialog');
  }
});

test('every redraw holds the height of the page', () => {
  const lib = readFileSync('web/lib.js', 'utf8'), charge = readFileSync('web/charge.js', 'utf8');
  assert.equal((lib.match(/replaceChildren\(/g) || []).length, 1, 'only in swap()');
  assert.match(charge, /swap\(\$\('#view'\)/);
});

test('the link page asks the guard before it uses any answer', () => {
  const src = readFileSync('web/charge.js', 'utf8');
  const poll = src.slice(src.indexOf('async function poll'), src.indexOf('async function command'));
  assert.equal((poll.match(/await/g) || []).length, 1);
  for (const use of ['invalid()', 'state = r.body']) assert.ok(poll.indexOf('ui.ok(t)') < poll.indexOf(use) && poll.lastIndexOf('ui.ok(t)', poll.indexOf(use)) > 0, use);
});

test('a late redraw of a page the user left does not cancel the new page', () => {
  const g = createGuard();
  const old = g.newRoute();
  g.newRoute();
  const t = g.begin(true); // the new page
  g.begin(true, 'page', old); // a click handler of the old page answers late
  assert.equal(g.ok(t), true);
});

test('the charger URL names the host only for a private, non-loopback address', () => {
  assert.equal(chargerURL('192.168.1.20', '8887').url, 'ws://192.168.1.20:8887');
  assert.equal(chargerURL('10.0.0.5', '8887').hint, '');
  assert.equal(chargerURL('172.20.1.1', '8887').url, 'ws://172.20.1.1:8887');
  for (const h of ['localhost', '127.0.0.1', '::1', 'plugkeeper.example.org', '8.8.8.8', '172.32.0.1', '192.168.1.999']) {
    const r = chargerURL(h, '8887');
    assert.equal(r.url, 'ws://<LAN address of this host>:8887', h);
    assert.notEqual(r.hint, '', h);
  }
});

test('a background refresh never overtakes a redraw the user is waiting for', () => {
  const g = createGuard();
  g.newRoute();
  const user = g.begin(true); // an action finished and asks for the new state
  const poll = g.begin(false); // the 5 s refresh starts meanwhile and could answer first with the old state
  assert.equal(g.ok(poll), false);
  assert.equal(g.ok(user), true, 'the poll did not supersede the user redraw');
  assert.equal(g.paint(user, () => {}), true);
  assert.equal(g.ok(g.begin(false)), true, 'refreshes continue once it painted');
  const failed = g.begin(true);
  g.end(failed); // its request failed
  assert.equal(g.ok(g.begin(false)), true, 'a failed redraw does not hold the refreshes back');
});

test('every request that takes a guard ticket ends it when it fails', async () => {
  const { readFileSync, readdirSync } = await import('node:fs');
  for (const f of readdirSync(new URL('../web/', import.meta.url)).filter((n) => n.endsWith('.js'))) {
    const src = readFileSync(new URL('../web/' + f, import.meta.url), 'utf8');
    const begins = (src.match(/ui\.begin\(/g) || []).length;
    if (begins) assert.ok((src.match(/ui\.(end|paint)\(/g) || []).length >= begins, f + ': every ticket is painted or ended');
  }
  // the sessions list: the ticket of "Load more" ends on an error, the button stays usable
  const src = readFileSync(new URL('../web/sessions.js', import.meta.url), 'utf8');
  assert.match(src, /catch \(e\) \{ ui\.end\(t\); throw e; \}/);
  assert.match(src, /more\.onclick = \(\) => load\(true, true\)\.catch\(/);
});

test('clearing a corrected field drops the correction, clearing any other one is refused', async () => {
  const { sessionPatch } = await import('../web/format.mjs');
  const x = { person_id: null, note: '', meter_start_wh: 100000, meter_stop_wh: 105000, started_at: '2026-06-01T10:00:00.000Z', stopped_at: '2026-06-01T11:00:00.000Z', reported: { meter_stop_wh: 104000, stopped_at: null } };
  const f = { person: '', note: '', fix: true, m0: '100.000', m1: '105.000', start: '2026-06-01T12:00:00', stop: '2026-06-01T13:00:00' };
  assert.deepEqual(sessionPatch(x, f, 'Europe/Berlin'), {});
  assert.deepEqual(sessionPatch(x, { ...f, m1: '' }, 'Europe/Berlin'), { meter_stop_wh: null });
  assert.deepEqual(sessionPatch(x, { ...f, stop: '' }, 'Europe/Berlin'), { stopped_at: '' });
  assert.deepEqual(sessionPatch(x, { ...f, start: '' }, 'Europe/Berlin'), { required: true });
  assert.deepEqual(sessionPatch(x, { ...f, m0: '' }, 'Europe/Berlin'), { required: true });
  assert.deepEqual(sessionPatch({ ...x, reported: undefined }, { ...f, stop: '' }, 'Europe/Berlin'), { required: true });
});

test('every name a page script uses is defined (a typo only shows when the page draws)', async () => {
  const { readFileSync } = await import('node:fs');
  const src = readFileSync(new URL('../web/people.js', import.meta.url), 'utf8');
  const fn = /function personCard\(([^)]*)\) \{([\s\S]*?)\n\}\n/.exec(src);
  assert.ok(fn);
  assert.ok(!/changed: draw/.test(fn[2]), 'personCard has no draw, its redraw is called reload');
});

test('a full car is not shown as a warning', () => {
  assert.equal(statusText.SuspendedEV, 'Car full or paused');
  const src = readFileSync(new URL('../web/panel.js', import.meta.url), 'utf8');
  assert.match(src, /SuspendedEV: 'gray'/);
});

test('the time next to the power is the pause while the car takes nothing', () => {
  const x = { duration_s: 10500 }, now = Date.parse('2026-12-29T12:45:43Z'), since = '2026-12-29T12:37:43Z';
  assert.equal(powerSeconds(x, { status: 'SuspendedEV', since }, now), 480);
  assert.equal(powerSeconds(x, { status: 'SuspendedEV', since }, now - 3600e3), 0); // the browser's clock is behind
  assert.equal(powerSeconds(x, { status: 'Charging', since }, now), 10500);
  assert.equal(powerSeconds(x, { status: 'SuspendedEV', since: null }, now), 10500);
  assert.equal(powerSeconds(x, undefined, now), 10500);
});

test('the charging time leaves out the pauses of a session', () => {
  const at = (min) => new Date(Date.parse('2026-12-29T20:00:00Z') + min * 60e3).toISOString();
  const session = (min, points, stop) => ({ started_at: at(0), duration_s: min * 60, meter_start_wh: 0, meter_stop_wh: stop,
    meter_values: points.map(([m, energy_wh, power_w = null]) => ({ ts: at(m), energy_wh, power_w })) });
  // full after an hour, unplugged in the morning
  assert.equal(chargingSeconds(session(600, [[30, 5000], [60, 10000, 10000], [61, 10000, 0], [599, 10000, 0]], 10000)), 3600);
  // plugged in at 20:00, the car starts at 23:00
  assert.equal(chargingSeconds(session(240, [[1, 0], [180, 0, 0], [181, 180], [239, 10800]], 11000)), 3600);
  // still running and paused: no end reading yet
  assert.equal(chargingSeconds(session(90, [[60, 10000], [89, 10000, 0]], null)), 3600);
  // short stops and coarse meters are not pauses
  assert.equal(chargingSeconds(session(12, [[1, 100], [2, 100], [5, 100], [6, 200]], 400)), 720);
  assert.equal(chargingSeconds(session(20, [[5, 0, 1400], [10, 0, 1400], [15, 0, 1400]], 1000)), 1200);
  // nothing but start and end; no energy at all; a reading that was not reported
  assert.equal(chargingSeconds(session(60, [], 5000)), 3600);
  assert.equal(chargingSeconds(session(60, [], 0)), 0);
  assert.equal(chargingSeconds(session(60, [[30, -1]], 5000)), 3600);
});
