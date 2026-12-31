# REST API

JSON over HTTP under `/api/v1`. The API has no authentication of its own, so put it behind your reverse proxy (see [SECURITY.md](../SECURITY.md)).
Everything the UI can do is available here. Errors are `{"error": "message"}` with a 4xx/5xx status. Times are RFC 3339 in UTC;
`from`/`to` accept a date (`2026-11-01`, interpreted in the configured time zone, `to` includes the whole day) or an RFC 3339 time. A session belongs to the day it started, also in statements and monthly totals.

## All sessions of a card in a period

```sh
curl 'http://127.0.0.1:8080/api/v1/sessions?card=04A1B2C3&from=2026-11-01&to=2026-11-30'
```

`card` is the card id or its UID. An unknown card is a `404`. The answer lists the sessions (newest first) plus totals for the whole filter:

```json
{
  "items": [
    {
      "id": 62672759, "charge_point": "WB1", "uid": "04A1B2C3", "person_name": "Anna", "card_label": "Blue fob",
      "started_at": "2026-11-26T20:28:00Z", "stopped_at": "2026-11-26T21:01:19Z",
      "energy_wh": 6155, "duration_s": 1999, "state": "completed", "needs_review": false,
      "price_e4": 2890, "amount_cents": 178, "billed": true, "statement_number": "2026-003"
    }
  ],
  "totals": { "count": 2, "energy_wh": 18392, "amount_cents": 532, "no_price": 0, "review": 0, "duration_s": 5998 },
  "limit": 100, "offset": 0
}
```

(Fields shortened. `price_e4` is the price in 1/10000 of the [currency](#people-cards-prices) per kWh: 2890 = 28.90 ct/kWh.)

## Sessions

| | |
|---|---|
| `GET /sessions` | Filters: `card_uid` (exact UID), `card_id` (card id), `card` (UID, or the id if no card has that UID), `person` (id, or `none` for unassigned), `charge_point`, `from`, `to`, `state` (`active`, `completed`, `estimated`, `ignored`), `billed` (`true`/`false`), `review` (`true`/`false`), `limit` (max 1000), `offset` |
| `GET /sessions/{id}` | One session with its meter readings and a `version`. `reported` lists the values a correction replaces (`started_at`, `stopped_at`, `meter_start_wh`, `meter_stop_wh`) as the charger reported them (`null`: nothing reported), `overlap_note` says which neighbour a hard `overlap` collides with |
| `PATCH /sessions/{id}` | `version` (required, from the detail), `person_id`, `note`, `meter_start_wh`, `meter_stop_wh`, `started_at`, `stopped_at`, `reviewed: true` (confirm the values as they are, together with the fields sent). Only `reviewed: true` closes an open review. A plain save keeps it open even if the correction removes the last reason (`pending`). When no review is open, a time or meter edit confirms the new values. A correction cannot be negative (400). A value edit that yields `implausible` is saved but the review stays open, also with `reviewed: true`; confirming again without value changes closes it. Any finished session that is not on a statement can be corrected, also after its review was closed; a running one takes person and note. Confirming needs both meter readings and both times, in order (400 names what is missing), and no overlap with the next session. Sessions on a statement are read-only; cancelling the statement makes them correctable again |
| `POST /sessions/{id}/ignore` | `{version}`. Take a finished session that is not on a statement out of the books ("not ours", no energy, not billed); works without complete data and also for sessions that need no review. Audited |
| `POST /sessions/{id}/use-reported` | `{version}`. Drop the corrections of times and readings (person and note stay); confirms nothing, the review is as the reported values make it. Audited |
| `POST /sessions/{id}/restore` | `{version}`. Take an ignored session back. `PATCH` and `ignore` on an ignored session answer 409 "Restore the session first" |

`version` covers everything the page showed: the stored facts (start, every stop, every reading), the corrections, the owner, the next session's start where it limits this one, and the price with its source. If any of it changed since the detail was read, `PATCH` and `ignore` answer **409** ("The session has changed, please check it again"); the check runs inside the write transaction.

`review_reasons` lists why a session needs review: `start_ts`, `stop_ts`, `estimated`, `negative`, `orphan`, `relative`, `extended`, `lower-stop`, `no-meter-start`, `no-meter-stop`, `late-energy`, `implausible` (more than 200 kWh in one session), `overlap` (the end is above the start of a later session that began at a higher reading, or the session starts below the frozen end of a billed session since the register last restarted; a confirmation cannot close it, cancel the statement or correct the numbers. Two sessions with the same start reading are an ordinary review). `changed-after-review` appears when facts changed after a review was confirmed. A session with missing or unordered values never has a closed review. `late_energy_wh` is the difference (can be negative) between what the statement billed and what the facts say now (kept for the case the statement is cancelled); `last_meter_wh` is the highest reading seen.

Money is integer cents, energy integer Wh, prices integer 1/10000 of the currency. With a fixed price `amount_cents = round_half_up(energy_wh × price_e4 / 100000)` per session.
A session without a price has `amount_cents: null`. A fixed price is the one valid when the session **started**, looked up card → person → default. `price_source` says which one (`card`, `person`, `default`, `tariff` or, on a statement, `statement`). With a [dynamic price](#dynamic-prices), `price_e4` is the average price and `amount_cents` the total, rounded once.

## People, cards, prices

| | |
|---|---|
| `GET /people`, `POST /people` | `{name, note, email, monthly_email, monthly_limit_wh, record_only, statement_details}`; with `record_only`, statements have no bank details, QR code or payment status, for example as proof for an employer; `statement_details` (up to 300 characters and 5 lines) is shown below the name on new statements |
| `PATCH /people/{id}` | Same fields plus `active`, `archived`. Archiving answers 409 while the person has unbilled or running sessions |
| `DELETE /people/{id}` | Only for a person without any session or statement (`deletable` in `GET /people`), otherwise 409. Their cards, prices and the start hooks and charging links that use the cards go too |
| `GET /cards`, `POST /cards` | `{uid, label, person_id, valid_until, assign_earlier}`; `valid_until` as a date (`2026-01-31`) is valid through that whole local day, stored as the next local midnight; `assign_earlier` also gives the person the earlier unassigned sessions of this card |
| `POST /cards/digital` | A card number for remote start from the UI (no physical card) |
| `POST /cards/{id}/link`, `DELETE /cards/{id}/link` | Create or replace, and remove the [charging link](#charging-links) of a digital card |
| `PATCH /cards/{id}` | `label`, `person_id`, `status` (`active`/`blocked`), `valid_until`, `archived`, and for the [current](#change-the-current): `max_current` (6 to 80 A, the most this card can ever draw), `default_current` (not above `max_current`) and `schedule` (`{"from": "22:00", "to": "06:00", "enforced": false, "days": ["mon", "tue"]}`, local time, may cross midnight; with `enforced` no session can skip it; `days` is optional, `mon` to `sun`, and means the days a window starts on: `fri` with 22:00 to 06:00 ends on Saturday morning. Without `days`, or with all seven, the schedule applies every day and responses omit `days`; an empty list, an unknown day or a duplicate returns `400`). `null` removes a value |
| `GET /rejected-tags`, `DELETE /rejected-tags/{uid}` | Unknown cards that were presented |
| `GET /prices?scope=default\|person\|card&ref=<id>` | Price history of a scope |
| `POST /prices` | `{scope, ref_id, price_e4, valid_from, label}`. `price_e4: null` ends a person/card override. Add `?dry_run=1` to see which unbilled sessions would change |
| `PATCH /prices/{id}`, `DELETE /prices/{id}` | Edit or remove an entry |
| `GET /currency`, `PUT /currency` | `{code}`, e.g. `CHF`; `GET` also lists the `currencies` there are. One for everything, default `EUR`. It only changes how numbers are shown, nothing is converted |

Old prices stay in the history, so changing the electricity provider only affects sessions that start from the new `valid_from`.
Sessions on a statement keep their price forever.

## Dynamic prices

Use this if your electricity price changes during the day, for example with Tibber or aWATTar. Another system sends the prices to Plugkeeper, and every kWh is billed at the price in effect when it was charged. Plugkeeper doesn't fetch prices itself.

* Card and person prices take precedence. For all other sessions, energy charged while a dynamic price is known is billed at that price, and the rest at the default price that was valid when the session started. If there is no default price either, the session has no price and can't be billed until you send the missing prices or set a default.
* Plugkeeper uses the meter readings to work out when the energy was charged. If readings are missing because the backend was down, the energy is spread evenly over the gap.
* `price_source` is `tariff`, `price_e4` is the average price and `amount_cents` the total, rounded once. Statements freeze both values, and statement emails show the average as well (`price_ct`).
* You can send prices late or for the past: unbilled sessions are recalculated immediately. Sessions on a statement never change. If you cancel the statement, they are recalculated with the prices known at that point.
* Send the final price per kWh, including all taxes and fees. Plugkeeper adds nothing.

| | |
|---|---|
| `PUT /tariff` | `{"rates": [{"start": …, "end": …, "value": 0.2841}, …]}`, the same format as evcc's `GET /api/tariff/grid`. Returns `{"ok": true, "changed": 3, "until": "…"}` |
| `GET /tariff?from=&to=` | `active`, `current` (the current rate or `null`), `until` (the end of the last known rate) and `rates`, starting with the current one or at `from`, up to `to`. You can send the response back with `PUT` |
| `DELETE /tariff?from=` | Stops using dynamic prices. Removes all rates that start at `from` (default: now) or later and shortens the one in effect at that time. Earlier rates are kept for the sessions they belong to |

* `value` is required: the price per kWh in the main unit of the currency (`0.2841` is 28.41 ct), from -10 to 1000 and stored with four decimals. Negative prices are allowed.
* `start` and `end` are RFC 3339 times. `end` must be after `start`, by no more than 31 days. If you leave it out, the price lasts until the next one starts, and the last one lasts as long as the one before it. A single price needs an `end`.
* You can send up to 1000 rates per call, in any order but without overlaps. Unknown fields are ignored.
* New prices replace the stored ones for the same period, even if the intervals differ (hourly and quarter-hourly, for example). All other prices are kept. Sending the same prices again changes nothing and returns `"changed": 0`. Otherwise, each call adds one entry to the change log.
* While dynamic prices are in use, the current one replaces the default price on the overview and in *People & cards*. If there is no price for the current time, the default price applies and the overview shows a warning (`tariff_missing` under `warnings` in `GET /overview`).

Send the prices once an hour, for example with cron. With evcc:

```sh
curl -s http://evcc:7070/api/tariff/grid | curl -X PUT http://127.0.0.1:8080/api/v1/tariff -d @-
```

With Tibber, which only has start times:

```sh
curl -s https://api.tibber.com/v1-beta/gql -H "Authorization: Bearer $TIBBER_TOKEN" -H 'Content-Type: application/json' \
  -d '{"query":"{viewer{homes{currentSubscription{priceInfo(resolution:QUARTER_HOURLY){today{startsAt total} tomorrow{startsAt total}}}}}}"}' |
  jq '{rates: [.data.viewer.homes[0].currentSubscription.priceInfo | .today[], .tomorrow[] | {start: .startsAt, value: .total}]}' |
  curl -X PUT http://127.0.0.1:8080/api/v1/tariff -d @-
```

Tibber's `total` covers energy and taxes. If it doesn't include your grid fees, add them in the filter, for example `value: (.total + 0.09)`.

## Statements

| | |
|---|---|
| `GET /statements`, `GET /statements/{id}` | List, or one statement with its frozen lines. `person_name` and `person_details` are the ones from when it was created |
| `POST /statements/preview` | `{person_id, end_date}`: what `POST /statements` would take right now: it runs the same code and rolls it back. The `hash` covers the lines that are taken; `excluded_review` counts those left out |
| `POST /statements` | Same body: bills all unbilled sessions that started up to and including `end_date`, even if they ended the next day |
| `POST /statements/{id}/paid`, `/unpaid`, `/cancel` | Cancelling frees the sessions again |
| `POST /statements/{id}/email` | Queue the statement email to the person |
| `GET /statements/{id}/pdf` | The statement as a PDF (A4, `application/pdf`, shown inline). It includes a QR code for the bank transfer if `payment-qr` has one |
| `GET /statements/{id}/payment-qr` | That QR code as SVG. 404 if the statement is paid or cancelled, has no amount due or isn't in euros, if the person has `record_only` set, or if no bank details are saved |
| `GET/PUT /payment` | Bank details `{name, iban, bic}`: the account holder (1 to 70 characters), the IBAN (spaces and lower case are fine, the check digits are verified) and an optional BIC. Sending all three empty removes them |

`POST /statements` takes `{person_id, end_date, hash}`; with the hash of the preview it answers 409 only if the lines are not the ones of that preview. Sessions that need a review or have no price are left out and reported.

## Chargers

`GET/POST /charge-points`, `GET/PATCH/DELETE /charge-points/{id}`, `GET /charge-points/{id}/log`, and the commands
`POST /charge-points/{id}/{start|stop|current|stop-after|check-limit|unlock|reset|availability|clear-cache|sync-list|trigger|apply-recommended}`;
`GET/PUT /charge-points/{id}/config`. `GET /overview` is what the start page shows. `GET /changes` is a cheap change counter for polling.

`PATCH /charge-points/{id}` takes `name`, `password` and `max_current` (6 to 80 A, `null` for none), which no session on this charger can exceed. `smart_charging` in `GET /charge-points` tells you whether the charger supports current limits. `max_current_state` says whether the charger holds that maximum: `""` (none set), `pending` (also while offline), `applied`, `rejected` or `not_supported`. `out_of_service` is what was last asked of the charger with `availability`.

### Start and stop a charge

```sh
curl -X POST http://127.0.0.1:8080/api/v1/charge-points/WB1/start -d '{"card_id": 1, "max_current": 10}'
curl -X POST http://127.0.0.1:8080/api/v1/charge-points/WB1/stop
```

* `start` takes the `card_id` (the `id` in `GET /cards`) and an optional `connector` (default 1). The session belongs to the person of that card.
* `max_current` is optional: the most the car may draw, in amps per phase. `0` starts the session paused. Without it, the default of the card applies. A value above the maximum of the card or charger is a `400`.
* `ignore_schedule: true` charges right away, even outside the card's charging schedule. Both options need a charger that supports the OCPP Smart Charging profile, see [docs/ocpp.md](ocpp.md#current-and-schedule).
* `stop_after_wh` is optional too: the energy in Wh (100 to 200000) after which the charge stops, see [Stop after](#stop-after-x-kwh). It needs no Smart Charging.
* `stop` ends the running session of connector 1, or of the `connector` or `session_id` in the body.
* `{"ok": true}` means that the charger accepted the command. The session appears in `GET /sessions?state=active` when the charger reports its start.
* `409` with the reason: the charger is offline or rejects the command, the card is blocked, no session is running. `404`: unknown charger or card.

### Change the current

```sh
curl -X POST http://127.0.0.1:8080/api/v1/charge-points/WB1/current -d '{"max_current": 8}'
```

The session keeps running with the new value. This lets your home automation follow solar power or electricity prices.

* `max_current`: from 6 up to what the card and charger allow. `0` pauses the session, `null` returns to the card's default. Leave it out to keep the current value.
* `ignore_schedule`: `true` skips the card's schedule for this session only, `false` follows it again. If the schedule is `enforced`, `true` is a `400`. Send at least one of the two fields, an empty body is a `400`.
* It applies to the running session of connector 1, or of the `connector` or `session_id` in the body.
* The answer is `{"ok": true, "current": {...}}`. `current` contains `limit` (what the car may draw now, `0` while paused, `null` without a limit), `chosen`, `default`, `highest`, `schedule`, `ignore_schedule`, `changes_at` (when the schedule starts or ends next) and `state`: `pending` (not yet confirmed by the charger), `applied`, `rejected`, `not_supported` or `mismatch` (accepted, but the charger reports a higher limit), and `reported` (the limit the charger says it applies, `null` if unknown).
  You also find it on the running session in `GET /charge-points`, `GET /overview` and `GET /sessions/{id}`.
* `409` with the reason: no session is running, or the charger is offline, does not support current limits or rejected the value. `400`: the value is not allowed.
* Avoid pausing and resuming every few minutes. Frequent switching wears out the charger's contactor, and some cars stop responding after too many pauses.

If the charger reports current and voltage per phase, `GET /sessions/{id}` has the last reading in `phases` (`phase`, `current_ma`, `voltage_mv`), and each entry of `meter_values` has `current_ma` and `voltage_mv` for L1 to L3.

### Stop after x kWh

```sh
curl -X POST http://127.0.0.1:8080/api/v1/charge-points/WB1/stop-after -d '{"stop_after_wh": 20000}'
```

The backend stops the running session with the first meter reading at or above the value. Only the backend stores it, nothing is sent to the charger, so it works while the charger is offline and needs no Smart Charging.

* `stop_after_wh`: 100 to 200000 Wh, `null` removes it. Leave it out and you get a `400`. A value not above what the session has already charged is a `400` too. `connector` and `session_id` work as for `stop`. `current` does not take it.
* It is `stop_after_wh` on a running session in `GET /charge-points`, `GET /overview` and in the detail of any session that had one.

In the UI, the list shows the total cost next to each amount. The API returns the same figures:

* `stop_after_costs` is part of every charger with a running session in `GET /overview`, `GET /charge-points` and `GET /charge-points/{id}`: `{"approx": true, "items": [{"energy_wh": 20000, "amount_cents": 496}, …]}`. Each item is the cost of the **entire** session if it stops at that amount, including the energy charged so far. The list covers 5 to 100 kWh in steps of 5, starting above the energy already charged, plus the session's own `stop_after_wh`. Amounts without a known price are left out. If no price is known at all, the object is missing.
* `GET /charge-points/{id}/costs?card_id=1&max_current=10&ignore_schedule=true` returns the same for a session that would start now with this card. `max_current` and `ignore_schedule` are optional and validated as for `start`. If no price is known, the response is `{"approx": false, "items": []}`.
* With a fixed price, the amounts are exact (`approx: false`). With a [dynamic price](#dynamic-prices), the remaining cost is a forecast. It assumes that the car keeps charging at its current power (otherwise the card's usual power, or 11 kW) and takes the current limit and the schedule into account. If the price for a certain time isn't known yet, the forecast uses the price at the same time the day before, or else the default price.

### Check the limit and out of service

* `POST /charge-points/{id}/check-limit` (optional `connector`, default 1) asks the charger which limit it applies now: `{"ok": true, "limit": 16}`, or `null` if it reports none. `409` if it can't tell. Only for chargers with Smart Charging.
* `availability` with `{"type": "inoperative"}` takes the charger out of service, `{"type": "operative"}` puts it back ([details](ocpp.md#out-of-service)). The answer has the charger's `status` (`Accepted` or `Scheduled`).

These calls need access to the whole API. For a system that should only reach one card, use a [start hook](#start-hooks) or, for a digital card, a [charging link](#charging-links), which can also stop.

## Start hooks

Let another system start a charge with one HTTP call, for example a home automation that knows a car was just plugged in. A hook is one token for one connector of one charger and one card; it is safe to call more than once.

```
POST /hooks/start/{id}
Authorization: Bearer <token>
```

The body is ignored; the caller cannot choose the card or the charger. The route is on the UI port, outside `/api/v1`, and keeps the host check, the body limit and the cross-origin check.

| Situation | Answer |
|---|---|
| Connector is `Preparing` or `Available`, card allowed, charger accepts | `200 {"result":"started"}` |
| Session with this card already running, or a start sent less than 60 s ago | `200 {"result":"already_started"}`, nothing is sent |
| Session with another card running, or another card started less than 60 s ago | `409 {"result":"busy"}` |
| Any other status, e.g. `Finishing` or `Faulted` | `409 {"result":"not_plugged_in"}` |
| Card or person blocked, card expired, monthly limit reached | `409 {"result":"card_refused"}` |
| Charger rejects the command | `409 {"result":"rejected"}` |
| Charger offline or no answer | `503 {"result":"offline"}` |
| Unknown id, wrong token or disabled hook | `401 {"result":"unauthorized"}`, always the same answer |
| More than 10 failed tokens for an id within a minute | `429 {"result":"rate_limited"}`, `Retry-After: 60`; a valid token still passes |
| Internal failure | `500 {"result":"error"}` |

* Management: `GET/POST /start-hooks` (`name`, `charge_point`, optional `connector`, `card_id`), `PATCH/DELETE /start-hooks/{id}`, `POST /start-hooks/{id}/rotate`. Creating and rotating answer with the `token`, once; it is stored only as a hash. Changes and calls (actor `hook:<name>`) are in the change log.
* Nothing is queued: a refused call never starts a charge later. Retry `409 not_plugged_in` and `503`, for example every 10 s for 2 minutes.
* `Finishing` (a charge ended, the cable is still in) is refused, so a late retry does not restart a car that is done.
* `started` means that the charger accepted the command. The session appears with its `StartTransaction`, as for any other start.
* A start hook does not prove which car is connected: whoever holds the token starts a charge on that card.
* `Available` is accepted because not every charger reports a car on the cable before a card is used (seen on a Vestel EVC04). Without a car the charger gives up after its `ConnectionTimeOut`, so call the hook when the car is plugged in; the next start is sent 60 s later at the earliest.
* A reverse proxy can expose only `/hooks/` to the caller; its host name must be in `ALLOWED_HOSTS`.
* Archiving the card or its person keeps the hook listed as broken and calls answer `card_refused`. Deleting the charger deletes its hooks, so their calls answer `401` and a charger added later under the same id does not bring the old tokens back.

## Charging links

Let a person start and stop their own charges from the phone, without a login: *People & cards*, then *Create charging link* in the **⋯ menu** of a digital card. The page shows the charger, the person and card, the energy and cost of the charge until the car is unplugged, a button to start or stop and, if the charger supports it, a choice of the maximum current.

```
https://plugkeeper.example.org/charge/#<token>
```

`POST /cards/{id}/link` creates the link, or replaces it: the old one stops at once. It takes an optional `charge_point` (needed with more than one charger) and answers with the `token`, once; only its hash is stored. `GET /cards` shows the `link` of a card with `last_used_at`.
A link uses connector 1 and ends when the card moves to another person, is archived or its charger is deleted.

A reverse proxy can expose only `/charge/`: everything a link needs is there, and everything else has to stay behind your login.

The page uses these calls, with `Authorization: Bearer <token>`. Only `start`, `current` and `stop-after` take a body, a JSON object of up to 1 KiB. Anything invalid is a `400 {"result":"invalid"}`. The token is in the fragment of the address, so it is never part of a request line.

| | |
|---|---|
| `GET /charge/status` | `charger`, `person` (whose card it is, empty while `busy`), `card`, `online`, `status`, `since`, `session` (`energy_wh`, `power_w`, `duration_s`, `amount_cents`, and `stop_after_wh` if set) of this card, `ended` (the same for its charge that is over, until the charger reports that the car is gone), `busy` (another card charges, no details), `refused` (why the card cannot start), `wait_s` (the charger's `ConnectionTimeOut`), `currency`, `tz` (the time zone of the schedule), `current` ([as above](#change-the-current), for the running session or for one started now; missing while `busy` or if the charger does not support Smart Charging), `stop_after_costs` ([as above](#stop-after-x-kwh), for the running charge or a start now; missing while `busy` or without a price), `price` (what a kWh costs now with this card: `price_e4`, and `dynamic` if it is the current [dynamic price](#dynamic-prices); missing while a session is running or without a price). The query `max_current=10` is the current the page has picked: the prices are for it. A value that isn't allowed is ignored |
| `POST /charge/start` | Optional body `{"max_current": 10, "ignore_schedule": true, "stop_after_wh": 20000}`. `200 started` or `already_started`, `400 invalid`, `409 busy`, `card_refused` or `rejected`, `429 wait` (3 s after a command, 30 s after a start), `503 offline` |
| `POST /charge/current` | Body `{"max_current": 8}` (`null` returns to the default), `{"ignore_schedule": true}` or both. `200 changed`, `400 invalid`, `409 not_running` or `rejected`, `429 wait`, `503 offline` |
| `POST /charge/stop-after` | Body `{"stop_after_wh": 20000}` (`null` removes it, the field is required). `200 changed`, `400 invalid`, `409 not_running`. Not slowed down: it only stores a value |
| `POST /charge/stop` | No body. `200 stopped`, `409 not_running` (also for the session of another card) or `rejected`, `429 wait`, `503 offline` |

A link can't pause a session: `max_current: 0` and `ignore_schedule: false` are `invalid`, because switching on and off repeatedly wears out the contactor of the charger.
Every unknown, replaced or removed token gets the same `401 {"result":"unauthorized"}`. Commands that reach the charger are in the change log of the card (actor `charging link`).

A start does not need a connected car: OCPP has no reliable sign for it, some chargers stay `Available` until a card is used. Without a car the charger gives up after its `ConnectionTimeOut` and the page says that nothing started.

## Email and notifications

See [email.md](email.md) and [notifications.md](notifications.md).

| | |
|---|---|
| `GET/PUT /email/settings` | Schedule (`enabled`, `day` 1–28, `time` `HH:MM`), `bcc`, `attach_pdf` (attach the statement as a PDF, default `false`) and `payment_qr` (show the payment QR code in the email, default `false`) |
| `GET /email/dry-run` | What the next scheduled run would send |
| `GET/PUT /email/template`, `POST /email/template/reset` | Subject and body (Jinja2) |
| `POST /email/preview`, `POST /email/test` | Render with sample data, send a test email |
| `GET /email/log`, `POST /email/{id}/retry`, `POST /email/{id}/dismiss` | Delivery log and its actions |
| `GET/POST /notifications/channels`, `GET/PUT/DELETE /notifications/channels/{id}`, `POST …/{id}/test` | Channels. `persons` is `"all"` or a non-empty list of person ids; it is required on create, and absent on update keeps the stored filter (an empty list is 400, so an empty filter can only be stored with `"all"`); `cp_ids` absent keeps the stored filter. The type and the server (scheme, host, port) of a webhook cannot change after creation (400, create a new channel); deleting is permanent for the channel but its deliveries stay in the log |
| `GET /notifications/deliveries`, `POST …/{id}/retry`, `POST …/{id}/dismiss` | Delivery log |
| `GET /events?type=&from=&to=&limit=` | The event history |

## Health and metrics

`GET /healthz` (`ok`, or 503 when the database is unreachable) and `GET /metrics`, see [metrics.md](metrics.md). Both are also on the UI port only, never on the charger port.

## Version

`GET /api/v1/meta` has the running `version`, the time zone `tz`, the `ocpp_port`, the `currency` and `update`: `null`, or `{"version": "0.10.0", "url": "https://github.com/L480/plugkeeper/releases/tag/v0.10.0"}` when GitHub has a newer release. The backend asks `api.github.com` once at start and then every 24 hours, only for release builds, and never with data about your installation. Set `UPDATE_CHECK=false` to turn it off.
