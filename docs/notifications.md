# Notifications

Under *Settings → Notifications*, configure email or webhook deliveries for events. Events are written to the database in the same transaction as the
change itself and delivered afterwards by a background worker, so a slow or unreachable target never delays a reply to the charger.
Deliveries use the same queue as the statement emails: retries with backoff for up to 24 hours (`Retry-After` is respected up to the rest of the delivery's 24 hours; a longer wait fails the delivery at once, with the reason), a log with *Retry*/*Dismiss*,
and metrics. After 24 hours a delivery is dropped as *expired* and stays listed.

Pruning the event log preserves the record of gaps and monthly limits already announced. A gap first seen during an operator edit stays silent on later charger messages.

A channel has a name, a type (email or webhook), the events it wants and a filter for people (*Everyone* or a list) and optionally for chargers. You can have several. A list keeps people who were archived since; editing a channel never widens it, only choosing *Everyone* does.
*Send test* sends a sample event through the real path.

## Events

| Event | When |
|---|---|
| `session.started` | A session started |
| `session.completed` | A session ended and its end has been stable for 2 minutes |
| `session.corrected` | The end or the energy of a finished session changed afterwards; `detail.previous_kwh` has the old value |
| `session.needs_review` | A session needs a review (estimated end, odd readings, energy after billing …), once per distinct state and transaction. A meter gap (`energy.unattributed`) or a missing price raises no such event; they show as warnings only |
| `card.rejected` | A card was refused. At most one per card and reason in 10 minutes. `card` is the UID here |
| `limit.reached` | A monthly limit was reached |
| `car.done` | A car has finished charging but is still plugged in: its connector has reported `SuspendedEV` for 10 minutes while no pause was asked for (neither a chosen 0 A nor a closed schedule), or its charge ended 10 minutes ago and the connector still reports `Finishing`. Needs a charger that reports one of these two statuses |
| `charge_point.offline` | No connection for the configured minutes (default 15, counted from process start, so restarts stay silent) |
| `charge_point.online` | Back again, only after an `offline` event was sent |
| `charge_point.error`, `charge_point.error_cleared` | The error code changed |
| `charge_point.free` | A connector has been available for a minute after its last charge ended, so the charger is free for the next car. Not about a person, so a channel limited to people gets it as well. With several connectors the event names the connector. Not sent while the charger is out of service |
| `charge_point.unknown` | An unknown charge point id tried to connect (once per id) |
| `energy.unattributed` | The meter ran without a session: announced once per session whenever the gap appears (a start, a late lower stop of the previous session, a replay), not for an operator's own edit |
| `statement.created` | A statement was created |
| `delivery.failed` | A delivery failed for good. Never sent through the failing channel itself, and never for tests |

`car.done` and `charge_point.free` are decided every 15 seconds, once per session. Neither is sent for an ignored session or one under 100 Wh, for a charger that is not connected, or when the moment passed more than 2 hours ago (for example because the backend was down).

An event that is reported after the fact (a charger replaying its queue) has `late: true`; `occurred_at` is when it happened, `recorded_at` when we learned of it.

```json
{
  "id": "evt_6b0696b36b248d257b7e", "type": "session.completed",
  "occurred_at": "2026-12-27T10:17:08Z", "recorded_at": "2026-12-27T10:17:09Z", "late": false,
  "charge_point": "WB1", "connector": 1, "person": "Anna", "card": "Blue fob",
  "session": { "id": 62672771, "start": "2026-12-27T09:41:08Z", "end": "2026-12-27T10:17:08Z",
               "energy_wh": 6588, "amount_cents": 190, "price_ct_kwh": 28.9, "currency": "EUR", "reason": "EVDisconnected" },
  "summary": "Anna charged 6.59 kWh on Garage (1.90 €)."
}
```

`price_ct_kwh` is the average price with a [dynamic price](api.md#dynamic-prices).

Some events add a `detail` object (for example `minutes`, `error_code`, `kwh`, `total`).

## Email channels

Recipients (and optional BCC), plus subject and body as Jinja2 templates with the same editor and preview as the statement email. Empty means the default text.
The variable is `event` with the fields above, plus the filters `money`, `kwh`, `date`, `datetime`, `tojson`.

## Webhook channels

`POST` to an `http`/`https` URL, 10 second timeout, redirects are not followed. `2xx` is success; `408`, `429`, `5xx` and network errors are retried; other `4xx` fail for good.
Only the status code and an error class are stored, never the response or the URL.

* Body: the event JSON, or your own Jinja2 template with a content type. A JSON content type must render valid JSON for **every** event type, which is checked when you save.
* Headers: optional extra headers (for example `Authorization`) and a signing secret. Both are write-only: the UI and the API only say that they are set.
* Every request carries `User-Agent: plugkeeper`, `X-Plugkeeper-Event`, `X-Plugkeeper-Delivery` (stable across retries), `X-Plugkeeper-Timestamp` (unix seconds) and, with a secret,
  `X-Plugkeeper-Signature: sha256=` + hex `HMAC-SHA256(secret, timestamp + "." + body)`.

Checking the signature (Python):

```python
import hmac, hashlib, time
def valid(secret: bytes, headers, body: bytes) -> bool:
    ts = headers["X-Plugkeeper-Timestamp"]
    want = "sha256=" + hmac.new(secret, ts.encode() + b"." + body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(want, headers["X-Plugkeeper-Signature"]) and abs(time.time() - int(ts)) < 600
```

Targets on your own network are allowed on purpose; see [SECURITY.md](../SECURITY.md).

### ntfy

URL `https://ntfy.example.org/`, content type `application/json`, body:

```
{"topic": "plugkeeper", "title": {{ event.type|tojson }}, "message": {{ event.summary|tojson }}, "tags": ["electric_plug"]}
```

### Home Assistant

Use the default body and the URL of a webhook trigger, `http://homeassistant.local:8123/api/webhook/<webhook_id>`:

```yaml
trigger:
  - platform: webhook
    webhook_id: plugkeeper
    allowed_methods: [POST]
    local_only: true
action:
  - service: notify.notify
    data:
      message: "{{ trigger.json.summary }}"
```

(The ntfy body was validated against every event type here. The Home Assistant snippet is the standard webhook trigger and was not run against a Home Assistant.)

## Start hooks are the other direction

Webhook channels are **outgoing**: Plugkeeper calls your system when something happens. A [start hook](api.md#start-hooks) is **incoming**: your system calls Plugkeeper to start a charge, with its own token (*Settings → Charger → Start hooks*).

```sh
curl -X POST -H 'Authorization: Bearer <token>' https://plugkeeper.example.org/hooks/start/3
```

## API and metrics

`/api/v1/notifications/channels`, `/api/v1/notifications/deliveries`, `/api/v1/events`: see [api.md](api.md).
`plugkeeper_notifications_total{channel_type,result}` and `plugkeeper_notifications_unresolved{channel_type}`: see [metrics.md](metrics.md).
Events and deliveries older than `LOG_DAYS` (default 90) are deleted.
Switching a channel off, like deleting it, dismisses what is queued for it; nothing leaves through a disabled channel, except an explicit channel test.

A channel's person filter applies to events about a session or statement (`session.*`, `statement.created`) and to `limit.reached` and `car.done`; charger, card and email events (`card.rejected`, `charge_point.*`, `energy.unattributed`, `delivery.failed`) are delivered whatever the filter says.
