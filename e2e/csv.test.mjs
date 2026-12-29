import test from 'node:test';
import assert from 'node:assert/strict';
import { toCSV, guard, sessionsCSV, statementCSV, fileName } from '../web/csv.mjs';
import { kwh, amount, ct, parsePriceCt, parseKWh, datetime, isoLocal, duration } from '../web/format.mjs';

test('formats', () => {
  assert.equal(kwh(18420), '18.42');
  assert.equal(kwh(5), '0.01');
  assert.equal(amount(633), '6.33');
  assert.equal(amount(5), '0.05');
  assert.equal(ct(3436), '34.36');
  assert.equal(duration(3900), '1:05');
});

test('price and energy input accept comma and dot, 2 resp. 3 decimals', () => {
  assert.equal(parsePriceCt('34,36'), 3436);
  assert.equal(parsePriceCt('34.36 ct/kWh'), 3436);
  assert.equal(parsePriceCt('30'), 3000);
  assert.equal(parsePriceCt('30,5'), 3050);
  assert.equal(parsePriceCt('34,361'), null);
  assert.equal(parsePriceCt('abc'), null);
  assert.equal(parseKWh('12,5'), 12500);
  assert.equal(parseKWh('1.234'), 1234);
  assert.equal(parseKWh('1.2345'), null);
});

test('dates in the configured zone, with DST', () => {
  assert.equal(datetime('2026-12-27T13:05:00Z', 'Europe/Berlin'), '2026-12-27 14:05');
  assert.equal(datetime('2026-07-01T12:00:00Z', 'Europe/Berlin'), '2026-07-01 14:00');
  assert.equal(isoLocal('2026-12-27T13:05:00Z', 'Europe/Berlin'), '2026-12-27T14:05:00+01:00');
  assert.equal(isoLocal('2026-07-01T12:00:00Z', 'Europe/Berlin'), '2026-07-01T14:00:00+02:00');
  assert.equal(isoLocal('2026-07-01T12:00:00Z', 'UTC'), '2026-07-01T12:00:00+00:00');
  assert.equal(datetime('2026-03-31T22:00:00Z', 'Europe/Berlin'), '2026-04-01 00:00');
});

test('csv: BOM, CRLF, quoting, formula protection', () => {
  const out = toCSV(['a', 'b'], [['x,y', 'say "hi"'], ['=1+1', { n: '-2.5' }], ['line\nbreak', null]]);
  assert.ok(out.startsWith('\uFEFFa,b\r\n'));
  assert.equal(out, '\uFEFFa,b\r\n"x,y","say ""hi"""\r\n\'=1+1,-2.5\r\n"line\nbreak",\r\n');
  assert.equal(guard('@cmd'), "'@cmd");
  assert.equal(guard('+1'), "'+1");
  assert.equal(guard('-1'), "'-1");
  assert.equal(guard('plain'), 'plain');
});

const CHF = { code: 'CHF', unit: 'Rp./kWh' };

const item = (o) => ({ id: 1, person_name: 'Anna', card_label: 'Fob', charge_point_name: 'Garage', started_at: '2026-03-10T08:00:00Z', stopped_at: '2026-03-10T09:30:00Z', duration_s: 5400,
  meter_start_wh: 1000, meter_stop_wh: 19420, energy_wh: 18420, price_e4: 3436, amount_cents: 633, state: 'completed', statement_number: '', review_reasons: [], note: '', ...o });

test('sessions csv: decimal point, oldest first, untrusted text guarded', () => {
  const out = sessionsCSV([item({ id: 2, note: '=HYPERLINK("x")', person_name: '@evil' }), item({ id: 1 })], 'Europe/Berlin', CHF);
  const lines = out.split('\r\n');
  assert.equal(lines.length, 4);
  assert.match(lines[0], /,Price \(Rp\.\/kWh\),Amount \(CHF\),/);
  assert.match(lines[1], /^1,Anna,Fob,Garage,2026-03-10T09:00:00\+01:00,2026-03-10T10:30:00\+01:00,1:30,1.000,19.420,18.42,34.36,6.33,completed,,,$/);
  assert.match(lines[2], /,'@evil,/);
  assert.ok(lines[2].endsWith('"\'=HYPERLINK(""x"")"'));
});

test('statement csv: frozen lines and a total row', () => {
  const st = { number: '2026-001', count: 1, total_wh: 18420, total_cents: 633, items: [{ started_at: '2026-03-10T08:00:00Z', stopped_at: '2026-03-10T09:30:00Z', meter_start_wh: 1000, meter_stop_wh: 19420,
    energy_wh: 18420, price_e4: 3436, amount_cents: 633, card_label: 'Fob', charge_point_name: 'Garage' }] };
  const lines = statementCSV(st, 'Europe/Berlin', CHF).split('\r\n');
  assert.ok(lines[0].endsWith(',Price (Rp./kWh),Amount (CHF)'));
  assert.equal(lines[1], '2026-03-10T09:00:00+01:00,2026-03-10T10:30:00+01:00,1:30,Fob,Garage,1.000,19.420,18.42,34.36,6.33');
  assert.equal(lines[2], 'Total 2026-001 (1 sessions),,,,,,,18.42,,6.33');
});

test('file names', () => {
  assert.equal(fileName('sessions', '2026-01-01', '2026-03-31'), 'sessions_2026-01-01_2026-03-31.csv');
  assert.equal(fileName('sessions', '', ''), 'sessions_all_all.csv');
  assert.equal(fileName('statement', '2026-001'), 'statement_2026-001.csv');
  assert.equal(fileName('statement', '../../x'), 'statement_x.csv');
});

import { toLocalInput, fromLocalInput } from '../web/format.mjs';

test('datetime-local conversion in the configured zone', () => {
  assert.equal(toLocalInput('2026-12-27T13:05:00Z', 'Europe/Berlin'), '2026-12-27T14:05');
  assert.equal(fromLocalInput('2026-12-27T14:05', 'Europe/Berlin'), '2026-12-27T13:05:00.000Z');
  assert.equal(fromLocalInput('2026-07-01T14:00', 'Europe/Berlin'), '2026-07-01T12:00:00.000Z');
  assert.equal(fromLocalInput('2026-07-01T14:00', 'UTC'), '2026-07-01T14:00:00.000Z');
  assert.equal(fromLocalInput('nope', 'UTC'), null);
});

import { sessionPatch } from '../web/format.mjs';

// The review of a session must not move its times: seconds stay, unchanged fields are not sent, an ambiguous local
// time keeps the offset it had.
test('session edit: fall back (2026-10-25 in Berlin)', () => {
  const x = { person_id: null, note: '', meter_start_wh: 100000, meter_stop_wh: 105000, started_at: '2026-10-25T00:30:47.000Z', stopped_at: '2026-10-25T01:15:15.000Z' };
  assert.equal(toLocalInput(x.started_at, 'Europe/Berlin', true), '2026-10-25T02:30:47');
  assert.equal(toLocalInput(x.stopped_at, 'Europe/Berlin', true), '2026-10-25T02:15:15'); // the second 02:xx hour
  const f = { person: '', note: '', fix: true, m0: '100.000', m1: '105.000', start: '2026-10-25T02:30:47', stop: '2026-10-25T02:15:15' };
  assert.deepEqual(sessionPatch(x, { ...f, m1: '105.500' }, 'Europe/Berlin'), { meter_stop_wh: 105500 });
  // browsers drop zero seconds
  const y = { ...x, started_at: '2026-10-25T00:30:00.000Z' };
  assert.deepEqual(sessionPatch(y, { ...f, start: '2026-10-25T02:30' }, 'Europe/Berlin'), {});
  // an edited ambiguous time keeps the offset of the original
  assert.equal(sessionPatch(x, { ...f, stop: '2026-10-25T02:20:00' }, 'Europe/Berlin').stopped_at, '2026-10-25T01:20:00.000Z');
  assert.equal(sessionPatch(x, { ...f, start: '2026-10-25T02:40:00' }, 'Europe/Berlin').started_at, '2026-10-25T00:40:00.000Z');
  // an unambiguous time
  assert.equal(sessionPatch(x, { ...f, stop: '2026-10-25T03:15:15' }, 'Europe/Berlin').stopped_at, '2026-10-25T02:15:15.000Z');
});

test('session edit: spring forward (2026-03-29 in Berlin)', () => {
  const x = { person_id: 3, note: 'n', meter_start_wh: 0, meter_stop_wh: 5000, started_at: '2026-03-29T00:30:05.000Z', stopped_at: '2026-03-29T01:10:00.000Z' };
  assert.equal(toLocalInput(x.started_at, 'Europe/Berlin', true), '2026-03-29T01:30:05');
  assert.equal(toLocalInput(x.stopped_at, 'Europe/Berlin', true), '2026-03-29T03:10:00');
  const f = { person: '3', note: 'n', fix: true, m0: '0.000', m1: '5.000', start: '2026-03-29T01:30:05', stop: '2026-03-29T03:10:00' };
  assert.deepEqual(sessionPatch(x, f, 'Europe/Berlin'), {});
  assert.equal(sessionPatch(x, { ...f, stop: '2026-03-29T03:20:00' }, 'Europe/Berlin').stopped_at, '2026-03-29T01:20:00.000Z');
  // a time that does not exist moves to the first minute after the gap instead of failing
  assert.equal(sessionPatch(x, { ...f, stop: '2026-03-29T02:30:00' }, 'Europe/Berlin').stopped_at, '2026-03-29T01:30:00.000Z');
  assert.equal(fromLocalInput('2026-03-29T01:59:59', 'Europe/Berlin'), '2026-03-29T00:59:59.000Z');
  assert.equal(fromLocalInput('nope', 'UTC'), null);
});
