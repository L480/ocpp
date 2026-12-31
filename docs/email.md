# Statement emails

You can email a statement to its person manually (*Send by email* on a statement) or on a schedule (*Settings → Email → Schedule*).
The email contains the statement as an HTML table, with a plain-text version derived from it.

## SMTP settings

SMTP is configured through environment variables only. Nothing is stored in the database, and the UI and API never show the username or password.

| Variable | Default | |
|---|---|---|
| `SMTP_HOST` | | Required |
| `SMTP_PORT` | `587` (`465` for `tls`, `25` for `none`) | |
| `SMTP_USERNAME`, `SMTP_PASSWORD` | | Optional. Refused over an unencrypted connection |
| `SMTP_FROM` | | Required, e.g. `Plugkeeper <noreply@example.org>` |
| `SMTP_SECURITY` | `starttls` | `starttls` (mandatory, no fallback), `tls` (implicit TLS) or `none` (trusted local relay only) |

The server certificate is always verified. Timeouts are 30 seconds. Without `SMTP_HOST` and `SMTP_FROM` *Settings → Email* says what is missing.

## Schedule

*Settings → Email → Schedule*: on/off (off by default), day of month 1–28 and time in the configured time zone (default: day 1, 08:00).
A run bills **everything up to the end of the previous month** for every person with an email address and *Monthly email* switched on, creates the statement and emails it.

* People without sessions to bill get no email. Sessions that need review or have no price are left out, and the email says so.
* One statement email per person and month, even after a restart or a crash in the middle of a run.
* After downtime, only the most recent missed run is caught up. Switching the schedule on or changing it never runs a past month.
* Daylight saving: a time that does not exist runs at the next valid minute, a time that happens twice runs once.
* *Dry run* prepares recipients in the same order as the next run. Each provisional statement reserves its meter ranges for the rest of the preview. The entire preview then rolls back.

## The email text

*Settings → Email → Email text* is a Jinja2 template for subject and HTML body, with a live preview (fictional data) and *Reset to default*.
Errors are shown with their line number, and a template that does not render cannot be saved. Unknown variables are errors.

```
{{ person.name }}  {{ statement.period }}  {{ statement.number }}  {{ statement.total|money }}  {{ statement.energy_kwh|kwh }}
{% for s in sessions %}{{ s.date }} {{ s.start }}–{{ s.end }} {{ s.card }} {{ s.energy_kwh|kwh }} {{ s.amount|money }}{% endfor %}
{% if skipped_sessions %}{{ skipped_sessions }} sessions are not included yet{% endif %}
```

Variables: `person.name`, `person.email`, `person.details`, `statement.{number,total,energy_kwh,session_count,period,period_start,period_end,created_at,paid,record_only}`,
`month`, `month_iso`, `skipped_sessions`, `payment` ([only with a QR code](#payment-qr-code)), `currency.{code,unit}` (`EUR`, `ct/kWh`), and `sessions` with `date`, `start`, `end` (only the time, or date and time if the session ended on another day), `duration`, `energy_kwh`, `price_ct` (the average with a [dynamic price](api.md#dynamic-prices)), `amount`, `card`, `charge_point`.
`statement.period` names the months the sessions are in (`February 2026`, `January – February 2026`); `month` is only the month of the period end.
The default text says a paid statement is paid and shows no amount due. If payment changes between rendering and queueing an email or saving a retry, the worker renders it again before sending. An email that is still waiting (queued, failed or unknown) is rendered again when it is sent or retried after the statement was marked paid or unpaid; one that is being sent right now may go out as it is. Sessions left out are described as earlier sessions up to the cut-off date.
Money is in **cents** (`6.33 €` = `633`), use the `money` filter, it follows the currency under *Settings → Prices*. Filters: `money`, `kwh`, `date`, `datetime`, `tojson`.
Values are HTML-escaped. The renderer has no file or network access, and rendering is limited in time and size.

## Delivery

Emails go through a queue in the database. A temporary error (network, `4xx`) is retried with growing pauses for up to 24 hours;
a permanent one (`5xx`, bad credentials, refused recipient) stops at once with a warning on the overview and a *Retry* button.
If the server stops while an email is being sent, that email is shown as *unknown* and **not** sent again automatically, because it may already have arrived.
Check the delivery log under *Billing → Sent emails*, then *Retry* or *Dismiss*.

## PDF

*Attach the statement as a PDF* in the schedule card adds the statement as a PDF to every statement email, scheduled or manual, and the test email gets a sample.
The PDF is generated when the email is sent, so a retry leaves out the payment details if the statement has been paid in the meantime. The PDF never says whether a statement is open or paid, but a cancelled one is marked as cancelled. If the PDF can't be created, the delivery log shows the reason and the email is not sent.
The log shows *with PDF*. The same PDF is under *Download PDF* on a statement.

*Details on statements* (*People & cards → Edit* in the **⋯ menu** of the person) adds up to five lines below the name, for example an employee number or an address. A statement keeps the details it was created with. To change them, cancel it and create a new one.

## Payment QR code

An open statement in euros has a QR code for the bank transfer (EPC standard, used by most banking apps in the euro area) when *Settings → Prices → Payment* has an account holder and an IBAN.
The code holds the amount and the reference *Statement 2026-001*. There is no QR code on paid or cancelled statements, on statements in other currencies or if there is no amount due.

The statement page and the PDF always show it. *Show a payment QR code in the email* in the schedule card also puts it into the email itself, below the text and together with the bank details. It works with and without the PDF.
To place it elsewhere in your own email text, use `payment`:

```
{% if payment %}{{ payment.holder }}, {{ payment.iban }}, {{ payment.reference }} <img src="{{ payment.qr }}" width="200" height="200">{% endif %}
```

For someone who doesn't pay you, for example because the statement is proof for their employer, turn on *Statements are for the record only* (*People & cards → Edit* in the **⋯ menu** of the person). Their statements then have no bank details or QR code, and the default email text doesn't mention whether they are paid. In your own email text, check `statement.record_only`.

The preview and the test email use fictional sessions but your real bank details, so you can check the code with your banking app.

## BCC

*BCC* in the schedule card takes up to 10 addresses that get a copy of every statement email (scheduled and manual), never of test emails.
Addresses are validated, duplicates and the recipient itself are removed. BCC addresses are only added to the SMTP envelope, never to the message.
If the server refuses a BCC address but accepts the main recipient, the email is sent and the log shows a warning.
If the main recipient is refused, nothing is sent.

## Metrics

`plugkeeper_emails_total`, `plugkeeper_emails_unresolved`, `plugkeeper_email_send_errors_total` and friends, with ready alert rules, in [metrics.md](metrics.md).
