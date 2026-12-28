# Statement mails

Statements can be mailed to the person they are for, by hand (*Send by mail* on a statement) or on a schedule (*Settings → Mail → Schedule*).
The mail contains the statement as an HTML table, with a plain-text version derived from it.

## SMTP settings

From the container environment only. Nothing is stored in the database, and user name and password are never shown by the UI or the API.

| Variable | Default | |
|---|---|---|
| `SMTP_HOST` | | Required |
| `SMTP_PORT` | `587` (`465` for `tls`, `25` for `none`) | |
| `SMTP_USERNAME`, `SMTP_PASSWORD` | | Optional. Refused over an unencrypted connection |
| `SMTP_FROM` | | Required, e.g. `Plugkeeper <noreply@example.org>` |
| `SMTP_SECURITY` | `starttls` | `starttls` (mandatory, no fallback), `tls` (implicit TLS) or `none` (trusted local relay only) |

The server certificate is always verified. Timeouts are 30 seconds. Without `SMTP_HOST` and `SMTP_FROM` *Settings → Mail* says what is missing.

## Schedule

*Settings → Mail → Schedule*: on/off (off by default), day of month 1–28 and time in the configured time zone (default: day 1, 08:00).
A run bills **everything up to the end of the previous month** for every person with an email address and *Monthly mail* switched on, creates the statement and mails it.

* Persons without sessions to bill get nothing. Sessions that need a review or have no price are left out and the mail says so.
* One statement mail per person and month, even after a restart or a crash in the middle of a run.
* After downtime only the latest missed run is made up. Switching the schedule on or changing it never runs a past month.
* Daylight saving: a time that does not exist runs at the next valid minute, a time that happens twice runs once.
* *Dry run* prepares recipients in the same order as the next run. Each provisional statement reserves its meter ranges for the rest of the preview. The entire preview then rolls back.

## The mail text

*Settings → Mail → Mail text* is a Jinja2 template for subject and HTML body, with a live preview (fictional data) and *Reset to default*.
An error shows with its line number, and a template that does not render cannot be saved. Unknown variables are errors.

```
{{ person.name }}  {{ statement.period }}  {{ statement.number }}  {{ statement.total|money }}  {{ statement.energy_kwh|kwh }}
{% for s in sessions %}{{ s.date }} {{ s.start }}–{{ s.end }} {{ s.card }} {{ s.energy_kwh|kwh }} {{ s.amount|money }}{% endfor %}
{% if skipped_sessions %}{{ skipped_sessions }} sessions are not included yet{% endif %}
```

Variables: `person.name`, `person.email`, `statement.{number,total,energy_kwh,session_count,period,period_start,period_end,created_at,paid}`,
`month`, `month_iso`, `skipped_sessions`, and `sessions` with `date`, `start`, `end`, `duration`, `energy_kwh`, `price_ct`, `amount`, `card`, `charge_point`.
`statement.period` names the months the sessions are in (`February 2026`, `January – February 2026`); `month` is only the month of the period end.
The default text says a paid statement is paid and shows no amount due. If payment changes between rendering and queueing a mail or saving a retry, the worker renders it again before sending. A mail that is still waiting (queued, failed or unknown) is rendered again when it is sent or retried after the statement was marked paid or unpaid; one that is being sent right now may go out as it is. Sessions left out are described as earlier sessions up to the cut-off date.
Money is in **cents** (`6.33 €` = `633`), use the `money` filter. Filters: `money`, `kwh`, `date`, `datetime`, `tojson`.
Values are HTML-escaped. The renderer has no file or network access, and rendering is limited in time and size.

## Delivery

Mails go through a queue in the database. A temporary error (network, `4xx`) is retried with growing pauses for up to 24 hours;
a permanent one (`5xx`, bad credentials, refused recipient) stops at once with a warning on the overview and a *Retry* button.
If the server stops while a mail is being sent, that mail is shown as *unknown* and **not** sent again automatically, because it may already have arrived.
Check the delivery log under *Billing → Sent mails*, then *Retry* or *Dismiss*.

## BCC

*BCC* in the schedule card takes up to 10 addresses that get a copy of every statement mail (scheduled and manual), never of test mails.
Addresses are validated, duplicates and the recipient itself are removed. BCC addresses are only added to the SMTP envelope, never to the message.
If the server refuses a BCC address but accepts the main recipient, the mail is sent and the log shows a warning.
If the main recipient is refused, nothing is sent.

## Metrics

`plugkeeper_mails_total`, `plugkeeper_mails_unresolved`, `plugkeeper_mail_send_errors_total` and friends, with ready alert rules, in [metrics.md](metrics.md).
