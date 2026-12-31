# OCPP and your charger

OCPP 1.6J (JSON over WebSocket, subprotocol `ocpp1.6`), central system role, vendor neutral. Core profile plus Local Auth List,
Remote Trigger and Smart Charging. Developed against a Vestel EVC04; nothing in the code depends on it.

## Connecting a charger

In the charger's OCPP settings:

| Setting | Value |
|---|---|
| Server URL | `ws://<host>:8887` (no TLS: the charger port is for your LAN). Most chargers, the EVC04 included, have a separate field for the ID |
| Charge point id | Any id; add the same one under *Settings → Charger* in the UI |
| Without an ID field | Add the ID to the URL instead: `ws://<host>:8887/<ChargePointId>` (no `/` at the end) |
| Password | Optional. If you set one in the UI, enter the same as HTTP Basic password (security profile 1) |

A charger with an unknown ID is rejected and listed under *Settings → Charger → Unknown chargers*. Click *Add* to accept it.
The charger port only serves WebSocket connections, never the UI or API. Don't expose it to the internet: with profile 1 the password is sent in clear text.

## What the server does

| Message | Behavior |
|---|---|
| `Authorize` | Known, active, not expired card of an active person under their monthly limit → `Accepted`, otherwise `Blocked`, `Expired` or `Invalid`. Unknown cards are remembered and listed |
| `StartTransaction` | Creates the session and answers with its id **after** it is written to disk. A repeated message returns the same session |
| `MeterValues` | Stored, used for the live view and the monthly limit. Current and voltage per phase are only shown and never affect billing |
| `StopTransaction` | Closes the session. Late or repeated messages are idempotent, energy is meter stop − meter start |
| `StatusNotification`, `Heartbeat`, `BootNotification` | Status, errors, clock. Nothing answers before the data is stored |
| `SendLocalList` | Pushed after every card change (full list, versioned) so the charger can authorize offline |
| `SetChargingProfile`, `ClearChargingProfile` | Sent to the charger to limit the current of a running session and to store the charger's maximum, see [Current and schedule](#current-and-schedule) |
| `GetCompositeSchedule` | Asked to check which limit the charger really applies, see [Current and schedule](#current-and-schedule) |
| `ChangeAvailability` | Takes the whole charger out of service and back, see [Out of service](#out-of-service) |

Lenient parsing: numbers sent as strings, unknown fields and different casing are accepted. Malformed messages get a `CallError`.

## Charging while the backend is down

Chargers queue transaction messages while offline and replay them with their original timestamps, so nothing is lost:

* a session that starts and ends during the outage appears with its real start and end;
* repeated messages (the charger did not see our answer) are recognized and change nothing;
* a charger that reboots its connection (`BootNotification`) does **not** end a session that keeps reporting meter values or `Charging`;
* if the stop message never arrives, the session is closed from the last meter reading and flagged *needs review*. That is a guess: any message with a later receive time (a reading, a stop) takes it back and the session runs again.

Cards are checked against the charger's local list while offline. That needs `LocalAuthListEnabled` and `LocalAuthorizeOffline` set to `true` on the charger;
*OCPP configuration → Apply recommended* in the **⋯ menu** of the charger (*Settings → Charger*) does that after you confirm, and nothing else is changed without a click.

## Current and schedule

A session can have a maximum current, and a card can have a charging schedule. Both need a charger that supports the Smart Charging profile (`SupportedFeatureProfiles`) with limits in amps.

What a car may draw is determined like this:

1. The maximum is the lower of the card's and the charger's maximum. If the charger has none, 32 A is the most you can choose.
2. If no current is chosen, the lowest of the card's default and both maximums applies. If none of them is set, there is no limit and nothing is sent to the charger.
3. A current chosen in the UI, through a charging link or the API replaces the default, but can't exceed the maximum. `0` pauses the session.
4. Outside the card's schedule the current is 0 and the car waits. *Charge now* (`ignore_schedule`) skips the schedule for this session, unless the card always has to follow it (`enforced`).

A schedule can be limited to some weekdays. A window belongs to the day it starts on, so a schedule for Friday from 22:00 to 06:00 ends on Saturday morning. The backend sends the charger a `TxProfile` that includes the schedule: 0 A until 22:00, then the chosen current until 06:00, and so on. With one day a week the profile can have a gap of several days, and the backend looks 8 days ahead. The charger keeps to it by itself, even while the backend is down.
The profile is sent again after every change, whenever the charger reconnects, and each time the schedule starts or ends. If the charger rejects a profile with several periods, it gets only the current one, and the next one when its time comes. In that case the schedule needs a running backend.
A limit that no longer applies is removed with `ClearChargingProfile`. If the charger answers `NotSupported`, nothing more is sent until it reconnects.

**The charger's maximum** (*Settings → Charger → Edit*) is also stored in the charger as a `TxDefaultProfile` (id 1000, connector 0, stack level 0). It is sent once per connection and again when you change it, and removed when you remove the maximum.
A session that starts while the backend is down still gets it, because the charger applies the profile to every new transaction. *Settings → Charger* shows whether the charger holds it (*stored in the charger*, *not confirmed yet*, *rejected by the charger*, *not supported*).

**Check of the limit.** *Applied* only means that the charger answered `Accepted`. About 5 s after that the backend asks with `GetCompositeSchedule` which limit applies now. A higher answer than wanted (by more than 0.5 A) is asked again after the next 15 s sweep, and a second one shows *The charger accepted 10 A but reports 16 A.* in the panel (`state` `mismatch`, `reported` in the API).
A lower limit is fine, the charger has its own. Nothing is sent again because of a mismatch. Chargers that answer in watts, reject the request, or don't know it are left alone. *Check current limit* in *Settings → Charger* asks once.

Good to know:

* **This is no safety feature.** It does not replace the limit your electrician set in the charger, or the fuse.
* A session that starts while the backend is down has the charger's maximum, if you set one, but no limit of its card and no schedule until the backend is back.
* The car may charge briefly before the first profile arrives.
* Some cars don't wake up after a long pause. Unplug and plug in again, or use *Charge now* from the start.
* So far this has only been tested with a simulated charger. The Vestel EVC04 reports support for it (limits in amps, up to 5 periods).

## Stop after x kWh

A charge can be set to stop after an energy, from 0.1 to 200 kWh: when you start it, or while it runs (UI, charging link or API). It needs no Smart Charging, but a running backend: it is the backend that watches the meter readings and sends `RemoteStopTransaction` with the first reading at or above the value.
The stop is exact to one meter reading, so the charger may go a little over. If the charger refuses the stop, it is asked again at most every 2 minutes with later readings, as with the monthly limit (no event `limit.reached` for it). Setting it sends nothing to the charger, so it also works while the charger is offline.

## Out of service

*Take out of service* in the **⋯ menu** of the charger (*Settings → Charger*) sends `ChangeAvailability` `Inoperative` for the whole charger. The charger reports `Unavailable`, which the UI reads as *Out of service*; nobody can start a charge until you put it back (`Operative`).
If a session runs, the charger answers `Scheduled`: the session continues and the charger goes out of service when it ends. Only what the charger accepted is remembered (`out_of_service`).

## Meter gaps

If the meter is higher at the next session start than at the last stop, the difference is shown as *energy without a session* (for example someone
charged during an outage with a card the charger accepted offline). It is never billed automatically.

## Monthly limit

A person can have a monthly kWh limit. When it is reached the running session gets one remote stop and the event `limit.reached` fires; new authorizations are refused until the next month.

## Vestel EVC04 notes

Tested with a Vestel EVC04 (firmware 3.187.0). What it needs and how the backend copes:

* **Local list version.** After every start `GetLocalListVersion` answers `-1` although the list feature is on. The backend writes `LocalAuthListEnabled=TRUE` once per connection and asks again; if the charger reports the setting off it is left alone and *Settings → Charger* shows a hint. After each `SendLocalList` the version is verified, only a matching version shows *in sync*, otherwise the same tab warns *sent, not confirmed by the charger*. After a timeout the version decides whether the list was applied.
* **Damaged message ids.** The firmware keeps ids in an unterminated buffer, a short id can come back with the tail of an older, longer one. Our ids are full UUIDv4 and an answer whose id merely starts with the id of the one call in flight is accepted (logged once per connection).
* **Log size.** `ClockAlignedDataInterval=10` makes it send readings for connector 0 and 1 every 10 s, also idle. Readings without a transaction and the periodic `CT-StationCurrentInformation` message (after the first per connection) are not logged; JSON is stored compacted; frames of sessions are kept 7 days, the readings are in `meter_values`. The recommended settings set `ClockAlignedDataInterval=0`.
* **Previous backend.** A `StopTransaction` replayed on the first connection that is older than the moment the charger was added here is not turned into a session. It is answered, its raw frame is kept and the charger's history shows *stop from a previous backend ignored*. Newer stops become a session that needs review, which can be closed with *Ignore session* (audited, no energy).
* Remote start without a car: `Preparing`, back to `Available` after 30 s. A soft reset takes about 160 s offline; a running session continues.
* `fakewallbox -vestel` reproduces all of this (`-damage-ids`, `-reset-wait` for the rest).

## Stops, readings and registers

* **How a session is derived.** The charger's messages are stored as facts and never changed: the start, every distinct stop, every reading (also `transactionData`). What you see is computed from them by one function, so the order of arrival and repeats make no difference. The final stop is the latest one (ties: the highest meter value). A stop more than 100 Wh below the highest reading closes the session with the reported value and the flag *lower-stop*; the highest reading stays visible and is not billed automatically. The EVC04 saves a `PowerLoss` snapshot as a `StopTransaction`, keeps charging and sends the real stop later: the later stop wins.
* **Readings after a stop.** A reading newer than the final stop and more than 100 Wh above it means the session runs on (*active* again, or, if a newer session or the lost-stop rule applies, ended at the highest reading and flagged *extended*). A session on a statement is frozen: nothing it shows changes, the facts only feed its raw energy; the difference between what the statement billed (the derivation before corrections) and what the facts say now is shown as *late energy* (positive or negative) on the session and the statement, with one `session.needs_review` event per statement. Cancelling the statement keeps it on the session and flags *late-energy*.
* **Session-relative registers.** If the first reading above 0 is more than 1000 Wh below `meterStart`, the charger counts per transaction: `meterStart` is added to its readings (decided once per session from all readings). A converted session always goes to review (*relative*); a charger that reports 0 as `meterStart` every time is not converted and its sessions are billable. A `meterStop` is read as absolute or relative, whichever is not below the highest reading, and goes to review if both or neither fit.
* **Stale status.** A `StatusNotification` older than the stored one is logged but not applied, unless the charger booted in between or the stored time is in the future.
* **Configuration.** `GetConfiguration` is sent without keys first; if that fails or times out, the keys we use are requested by name.
* `InternalError` is only answered for real storage failures: it makes this charger drop the connection.
* **Broken numbers.** A missing, `null`, non-numeric, `NaN` or absurd `meterStart`, `meterStop` or `transactionId` is stored, not rejected. No `meterStart` leaves the start empty (*no-meter-start*), no `meterStop` uses the last reading (*no-meter-stop*), a stop without transaction id is treated like a stop of an unknown id.
* **Identity.** Sessions are recognized by the charger's original values (connector, card, start time and meter as reported, or the original id and stop for stops without a start). Corrections in the UI never change them, so a replayed message is never a second session.
* **Delayed starts.** A `StartTransaction` that arrives after a later session on the same connector is inserted as history, ended at its last reading and bounded by the next session's meter start (*estimated*); its real stop replaces the estimate. NaN, infinite and negative samples and negative meter values are dropped like missing ones.
* **Readings without a transaction id are no facts.** They only feed the live display (power, kWh) of the one running session on exactly that connector, if their timestamp is within 5 minutes of now. They never change energy, end, estimate, limit or review. Connector 0 and idle chargers are ignored.
* **Unknown transaction ids.** Readings whose transaction id is unknown, `0` or negative are never attached to another session. They stay in the raw log (90 days) and are answered with success.
* **Stops with a placeholder id.** A `StopTransaction` with id `0`, `-1` or none is a fact of its own: charger, id, time, meter and card are its key, so a repeat is recognized before any session is looked for, also when the first one already closed the session.
* **The next session only limits this one where it cuts in.** Its start reading counts as a boundary only if it is above 0 and not below this session's own start; a register that restarts (0 at every start, or a count per transaction) is no boundary and no overlap. A confirmation is only reopened when the boundary lies below this session's highest value or end (more than 100 Wh), so a normal following charge never reopens a confirmed session.
* **Overlap.** A finished session that starts below the next session's start and ends more than 100 Wh above it is flagged *overlap* ("ends above the start of the next session"). Equal start readings are an ordinary review a confirmation closes. An ignored next session still ends the session before it but gives no boundary.
* **A register range is billed once, in both directions.** A session that starts (above 0) more than 100 Wh below the highest frozen end of a billed session on the same connector is flagged *overlap* too ("starts below the end of an already billed session (statement …)"), however many unbilled sessions lie between them. The mirror: a session that ends more than 100 Wh above the start of a later billed session that began inside it ("ends above the start of an already billed session (statement …)"), unless the register restarted in between, seen from that later session. Only sessions since the register last restarted count: the newest earlier session whose start reading is above this one's marks a restart, and the sessions before it are not compared. Sessions without a start reading or with a start of 0 neither block nor mark a restart; a charger that reports 0 for every start is never compared. An orphan has no connector and is compared with every connector of its charger. Only a non-ignored session strictly between the two on their known connector can mark a restart. An orphan never marks a restart, so two orphans have no restart marker. Overlap is not billed, whatever was confirmed before, and no confirmation closes it: cancel that statement or correct the numbers. Creating or cancelling a statement and inserting, moving, ignoring or restoring a session recheck affected unbilled sessions on the charger. A statement freezes its lines one by one, oldest first, each judged against everything frozen before it; the preview is that same run rolled back, so it offers exactly what creating takes.
* **Lost stop.** An open session is closed as lost 10 minutes after the connector turned `Available` since its start, after a reboot without readings, or, for a charge that ran offline (the status never changed, the replayed `Available` is newer than the start), 10 minutes after the replayed start arrived. After a reconnect, both availability checks wait 10 minutes for queued messages unless the connector has been continuously `Available` for at least an hour.
* **Charger gone.** An open session is closed as lost (*estimated*, needs review) when the charger sent nothing for 7 days; `last_seen_at` is written on every message (at most every 5 minutes), every answered ping and on disconnect. A later fact takes it back as usual.
* **Limit stop.** Requested, then retried at most every 2 minutes with later readings while the session is active, until the charger accepts; the limit is the one of the month the session started in. The event `limit.reached` fires once per person and month, whichever message pushed the total over the limit: a reading, the final stop or an offline replay. People over their limit are `Blocked` in the pushed local list; the list is pushed when a limit is reached, when a limit or the card assignment of a session changes, and at the start of a month.


## Card owners, corrections, events

* **Card ownership has a history.** A session belongs to the person who owned the card when it **started**, so an offline replay after a card was handed over bills the old owner. A session from before the first assignment stays unassigned; assigning an unknown card offers to assign its earlier sessions as well (only those that have no person, never a session that already belongs to someone; owner periods of a card cannot overlap). The owner is decided by the *corrected* start. A card used up to 5 minutes before its assignment (clock difference) belongs to the new owner if nobody owned it then. The card's name is part of that period: a rename belongs to the open period, a name given with a hand-over starts the new one, and sessions show the name from the same ownership period, including the clock allowance. Changing the session’s person keeps that card name. A card whose owner is archived is free again: it is listed under unknown cards and can be given to someone else at once.
* **Corrections** (person, note, start, end, meters) are stored next to the facts and work on every finished session that is not on a statement. *Save without confirming* keeps an open review pending. *Save and mark as reviewed* confirms the edited values. *Confirm as is* closes a review without changing a number and needs complete, ordered values. A review stays closed only while the facts it was based on (all starts, stops, readings and the next session's start) stay the same, otherwise the session is flagged *changed-after-review*. Editing uses the `version` of the session (see the API). A running session only takes person and note.
* **Billable** (preview, statements, overview and metrics use one rule): finished or estimated-and-reviewed, no open review, not ignored, both meter readings present and ordered, a person and a price.
* **Events.** `session.completed` is sent once the end has been stable for 2 minutes; a later change of the end or of more than 100 Wh sends `session.corrected` with the previous energy.