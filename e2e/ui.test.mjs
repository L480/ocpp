import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { createGuard } from '../web/guard.mjs';
import { amount, applyToast, avgPrice, ct, currentRule, currentOptions, pausedBySchedule, phaseRows, scheduleText, daysText, nextStartText, startText, formDiff, sessionPatch, signedKwh, isLocalMidnight, chargerURL, statusText, powerSeconds, chargingSeconds, stopAfterOptions, timeNear } from '../web/format.mjs';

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

test('a time has its date only when it is on another day', () => {
  const tz = 'Europe/Berlin';
  assert.equal(timeNear('2026-11-03T18:40:00Z', '2026-11-03T16:40:00Z', tz), '19:40');
  assert.equal(timeNear('2026-11-13T05:12:00Z', '2026-11-12T21:40:00Z', tz), '2026-11-13 06:12');
  assert.equal(timeNear('2026-11-12T21:40:00Z', '2026-11-13T05:12:00Z', tz), '2026-11-12 22:40');
  assert.equal(timeNear('2026-11-12T23:10:00Z', '2026-11-12T22:50:00Z', tz), '2026-11-13 00:10'); // one UTC day, two local days
  assert.equal(timeNear('2026-11-13T00:10:00Z', '2026-11-12T23:10:00Z', tz), '01:10'); // two UTC days, one local day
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

test('a card gets the lowest of its default and both maxima', () => {
  assert.deepEqual(currentRule(null, null, null), { highest: 32, default: null });
  assert.deepEqual(currentRule(16, 10, null), { highest: 16, default: 10 });
  assert.deepEqual(currentRule(16, null, 12), { highest: 12, default: 12 });
  assert.deepEqual(currentRule(null, 20, 16), { highest: 16, default: 16 });
  assert.deepEqual(currentRule(null, null, 63), { highest: 63, default: 63 });
  assert.deepEqual(currentRule(40, null, null), { highest: 32, default: 32 });
});

test('the current select offers the default, the highest down to 6 A, and shows a pause', () => {
  const o = currentOptions({ highest: 16, default: 10, chosen: null });
  assert.equal(o.selected, '');
  assert.deepEqual(o.options.slice(0, 3).map((x) => x.text), ['Default (10 A)', '16 A', '15 A']);
  assert.equal(o.options.at(-1).text, '6 A');
  assert.equal(o.options.length, 12);
  assert.equal(currentOptions({ highest: 32, default: null, chosen: null }).options[0].text, 'No limit');
  const p = currentOptions({ highest: 16, default: 10, chosen: 0 });
  assert.equal(p.selected, '0');
  assert.equal(p.options.at(-1).text, 'Paused');
  const low = currentOptions({ highest: 12, default: null, chosen: 16 }); // the maximum was lowered later
  assert.equal(low.selected, '16');
  assert.equal(low.options[1].text, '16 A');
});

test('paused by the schedule is not a pause the user asked for', () => {
  const base = { limit: 0, chosen: null, schedule: { from: '22:00', to: '06:00' }, ignore_schedule: false };
  assert.equal(pausedBySchedule(base), true);
  assert.equal(pausedBySchedule({ ...base, chosen: 0 }), false);
  assert.equal(pausedBySchedule({ ...base, ignore_schedule: true }), false);
  assert.equal(pausedBySchedule({ ...base, limit: 10 }), false);
  assert.equal(pausedBySchedule({ ...base, schedule: null }), false);
  assert.equal(pausedBySchedule(undefined), false);
  assert.equal(pausedBySchedule({ ...base, state: 'rejected' }), false); // the car keeps charging
  assert.equal(scheduleText(base.schedule), '22:00 to 06:00');
});

const phased = {
  phases: [{ phase: 'L1', current_ma: 16100, voltage_mv: 229400 }, { phase: 'L2', current_ma: 16000, voltage_mv: null }, { phase: 'L3', current_ma: null, voltage_mv: 231000 }],
  meter_values: [{ current_ma: [15800, 16300, null], voltage_mv: [226000, null, 233000] }, { current_ma: [16100, 16000, null], voltage_mv: [229400, null, 231000] }],
};

test('phase rows of a running charge show now and the peak', () => {
  const r = phaseRows(phased, true);
  assert.deepEqual(r[0], { phase: 'L1', main: '16.1 A · 229 V', small: 'up to 16.1 A · 226 to 229 V' });
  assert.equal(r[1].main, '16.0 A');
  assert.equal(r[1].small, 'up to 16.3 A');
  assert.deepEqual([r[2].main, r[2].small], ['231 V', '231 to 233 V']);
});

test('phase rows of a finished charge show the peak and the voltage range', () => {
  const r = phaseRows(phased, false);
  assert.deepEqual(r[0], { phase: 'L1', main: 'up to 16.1 A', small: '226 to 229 V' });
  assert.deepEqual(r[2], { phase: 'L3', main: '–', small: '231 to 233 V' });
  assert.deepEqual(phaseRows({}, true), []);
});

test('the stop after select offers 5 to 100 kWh above what is charged and keeps a value from the API', () => {
  const o = stopAfterOptions({ charged: 0, chosen: null });
  assert.equal(o.selected, '');
  assert.deepEqual(o.options.slice(0, 3), [{ value: '', text: 'No limit' }, { value: '5000', text: '5 kWh' }, { value: '10000', text: '10 kWh' }]);
  assert.equal(o.options.length, 21);
  assert.equal(o.options.at(-1).text, '100 kWh');
  const part = stopAfterOptions({ charged: 12300, chosen: null }); // only what is still ahead
  assert.deepEqual(part.options.slice(0, 3).map((x) => x.value), ['', '15000', '20000']);
  assert.equal(stopAfterOptions({ charged: 15000, chosen: null }).options[1].value, '20000', 'what is charged exactly is not ahead');
  const api = stopAfterOptions({ charged: 0, chosen: 12500 });
  assert.equal(api.selected, '12500');
  assert.deepEqual(api.options.slice(2, 4).map((x) => x.text), ['10 kWh', '12.50 kWh']);
  const low = stopAfterOptions({ charged: 30000, chosen: 20000 }); // set earlier, below what is charged
  assert.equal(low.selected, '20000');
  assert.equal(low.options[1].text, '20 kWh');
  assert.equal(stopAfterOptions({ charged: 0, chosen: 200000 }).options.at(-1).text, '200 kWh');
  assert.equal(stopAfterOptions({ chosen: 100 }).options[1].text, '0.10 kWh');
});

test('the stop after select shows what the whole charge costs, approximately when it is a forecast', () => {
  const money = (c) => (c < 0 ? '-' : '') + (Math.abs(c) / 100).toFixed(2) + ' €';
  const costs = { approx: false, items: [{ energy_wh: 5000, amount_cents: 124 }, { energy_wh: 20000, amount_cents: 496 }, { energy_wh: 12500, amount_cents: -3 }] };
  const exact = stopAfterOptions({ charged: 0, chosen: 12500, costs, money });
  assert.deepEqual(exact.options.map((o) => o.text).slice(0, 5), ['No limit', '5 kWh (1.24 €)', '10 kWh', '12.50 kWh (-0.03 €)', '15 kWh']);
  assert.equal(exact.options.find((o) => o.value === '20000').text, '20 kWh (4.96 €)');
  const approx = stopAfterOptions({ charged: 0, costs: { ...costs, approx: true }, money });
  assert.equal(approx.options[1].text, '5 kWh (≈ 1.24 €)');
  assert.equal(approx.options[2].text, '10 kWh', 'an amount without an item has no price');
  assert.equal(approx.options[0].text, 'No limit');
  assert.equal(stopAfterOptions({ costs: { approx: false, items: [] }, money }).options[1].text, '5 kWh');
  assert.equal(stopAfterOptions({ costs: null }).options[1].text, '5 kWh');
});

test('negative amounts and prices keep their sign and two decimals', () => {
  assert.equal(amount(-5), '-0.05');
  assert.equal(amount(-1234), '-12.34');
  assert.equal(ct(-500), '-5.00');
  assert.equal(ct(2841), '28.41');
});

test('an unavailable charger reads out of service, a mismatch is not a pause by the schedule', () => {
  assert.equal(statusText.Unavailable, 'Out of service');
  const base = { limit: 0, chosen: null, schedule: { from: '22:00', to: '06:00' }, ignore_schedule: false };
  assert.equal(pausedBySchedule({ ...base, state: 'mismatch' }), false);
  assert.equal(pausedBySchedule({ ...base, state: 'applied' }), true);
});

test('the days of a schedule read as a short text', () => {
  assert.equal(daysText(undefined), '');
  assert.equal(daysText([]), '');
  assert.equal(daysText(['mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun']), '');
  assert.equal(daysText(['mon', 'tue', 'wed', 'thu', 'fri']), 'Mon to Fri');
  assert.equal(daysText(['mon', 'wed']), 'Mon, Wed');
  assert.equal(daysText(['mon', 'tue']), 'Mon, Tue');
  assert.equal(daysText(['fri', 'mon', 'tue', 'wed']), 'Mon to Wed, Fri');
  assert.equal(daysText(['sat', 'sun']), 'Sat, Sun');
  assert.equal(scheduleText({ from: '22:00', to: '06:00' }), '22:00 to 06:00');
  assert.equal(scheduleText({ from: '22:00', to: '06:00', days: ['mon', 'tue', 'wed', 'thu', 'fri'] }), 'Mon to Fri 22:00 to 06:00');
  assert.equal(scheduleText({ from: '10:00', to: '11:00', days: ['mon', 'wed'] }), 'Mon, Wed 10:00 to 11:00');
});

test('the next start shows the weekday only when it is more than a day away', () => {
  const now = Date.parse('2026-11-25T12:00:00Z'); // Wednesday
  assert.equal(nextStartText('2026-11-25T21:00:00Z', now, 'Europe/Berlin'), '22:00');
  assert.equal(nextStartText('2026-11-26T10:30:00Z', now, 'Europe/Berlin'), '11:30'); // 22 h ahead
  assert.equal(nextStartText('2026-11-30T09:00:00Z', now, 'Europe/Berlin'), 'Mon 10:00');
  assert.equal(nextStartText('2026-11-26T12:00:00Z', now, 'Europe/Berlin'), 'Thu 13:00'); // exactly 24 h
  const schedule = { from: '22:00', to: '06:00' };
  assert.equal(startText({ schedule, changes_at: '2026-11-25T21:00:00Z' }, now, 'Europe/Berlin'), 'Start at 22:00');
  assert.equal(startText({ schedule, changes_at: '2026-11-30T09:00:00Z' }, now, 'Europe/Berlin'), 'Start Mon 10:00');
  assert.equal(startText({ schedule }, now, 'Europe/Berlin'), 'Start at 22:00');
});

test('the average price only divides by energy that has a price', () => {
  assert.equal(avgPrice(300, 10000), '30.00');
  assert.equal(avgPrice(300, 0), null);
  assert.equal(avgPrice(0, 5000), '0.00');
});

test('apply recommended names the settings the charger refused', () => {
  const r = (key, status) => ({ key, status });
  assert.deepEqual(applyToast([r('A', 'Accepted')]), { text: 'Settings applied', kind: 'ok' });
  assert.deepEqual(applyToast([r('A', 'Accepted'), r('MeterValueSampleInterval', 'Rejected'), r('B', 'NotSupported')]),
    { text: 'The charger refused: MeterValueSampleInterval, B', kind: 'err' });
  assert.equal(applyToast([r('A', 'RebootRequired')]).text, 'Settings applied. Restart the charger to finish.');
  assert.equal(applyToast([r('A', 'RebootRequired'), r('B', 'Rejected')]).text, 'The charger refused: B. Restart the charger to finish.');
  assert.equal(applyToast(undefined).kind, 'ok');
});
