# Prometheus metrics

`GET /metrics` on the UI port (`:8080`), text format. All series exist from the start (at 0), and the email and notification
counters are derived from the database, so they survive restarts.

```yaml
scrape_configs:
  - job_name: plugkeeper
    static_configs: [{ targets: ["plugkeeper:8080"] }]
```

A host name without a dot (`plugkeeper`, a container or LAN short name) and any IP address pass the host check; a name with a dot must be in `ALLOWED_HOSTS`.

| Metric | Labels | Meaning |
|---|---|---|
| `plugkeeper_build_info` | `version` | Always 1 |
| `plugkeeper_charge_point_connected` | `charge_point` | 1 while the charger has an open connection |
| `plugkeeper_charge_point_last_seen_timestamp_seconds` | `charge_point` | Last message, ping answer or disconnect |
| `plugkeeper_connector_status` | `charge_point`, `connector`, `status` | 1 for the current OCPP status |
| `plugkeeper_connector_error` | `charge_point`, `connector`, `error_code` | 1 while an error is reported |
| `plugkeeper_session_active`, `plugkeeper_session_power_watts`, `plugkeeper_session_energy_wh` | `charge_point`, `connector` | The running session |
| `plugkeeper_session_current_limit_amperes` | `charge_point`, `connector` | What the car may draw now, `0` while paused. Missing if the session has no limit |
| `plugkeeper_session_current_limit_applied` | `charge_point`, `connector` | 1 if the charger has accepted that limit and reports no higher one, otherwise 0 (pending, rejected, not supported or a mismatch) |
| `plugkeeper_session_phase_current_amperes`, `plugkeeper_session_phase_voltage_volts` | `charge_point`, `connector`, `phase` (`L1`, `L2`, `L3`) | Last reading of the running session, for the phases the charger reports |
| `plugkeeper_energy_wh_total`, `plugkeeper_sessions_total` | `person` | Finished sessions that are not ignored, including estimated and confirmed ones (`person=""` is unassigned) |
| `plugkeeper_sessions_needs_review` | | Unbilled, not ignored sessions with an open review (including `overlap`). Unassigned sessions and gaps are not counted here; the overview shows them separately |
| `plugkeeper_sessions_late_energy` | | Billed sessions whose energy differs from what the statement billed (energy arrived after billing) |
| `plugkeeper_unattributed_energy_wh_total` | `charge_point` | Energy detected without a session (meter gaps) |
| `plugkeeper_rejected_cards_total` | | Presentations of rejected cards |
| `plugkeeper_start_hook_calls_total` | `result` (`started`, `already_started`, `busy`, `not_plugged_in`, `card_refused`, `rejected`, `offline`, `error`) | Authenticated [start hook](api.md#start-hooks) calls; failed tokens are not counted |
| `plugkeeper_emails_total` | `kind` (`scheduled`, `manual`, `test`), `result` (`sent`, `failed`) | Emails that ended for good. An email that failed and succeeds on *Retry* counts once in each |
| `plugkeeper_email_send_errors_total` | | Every failed attempt, temporary ones included |
| `plugkeeper_emails_unresolved` | `state` (`pending`, `failed`, `unknown`) | Statement emails that need attention; back to 0 after a successful retry or *Dismiss* |
| `plugkeeper_email_last_success_timestamp_seconds` | | 0 = never |
| `plugkeeper_email_next_run_timestamp_seconds` | | Absent while the schedule is off |
| `plugkeeper_email_last_due_timestamp_seconds` | | Latest scheduled run time that has passed |
| `plugkeeper_email_last_completed_timestamp_seconds` | | Same time once that run has happened, else 0 |
| `plugkeeper_email_configured` | | 1 when SMTP is configured |
| `plugkeeper_notifications_total` | `channel_type` (`email`, `webhook`), `result` | Notification deliveries that ended for good |
| `plugkeeper_notifications_unresolved` | `channel_type` | Pending, failed or unknown deliveries |

Channel names, URLs and people are never used as labels of email or notification metrics.

## Alert rules

```yaml
groups:
  - name: plugkeeper
    rules:
      - alert: PlugkeeperChargerDisconnected
        expr: plugkeeper_charge_point_connected == 0
        for: 15m
        labels: { severity: warning }
        annotations:
          summary: "Charger {{ $labels.charge_point }} has been disconnected for 15 minutes"
      - alert: PlugkeeperEmailNeedsAttention
        expr: plugkeeper_emails_unresolved{state=~"failed|unknown"} > 0
        labels: { severity: warning }
        annotations:
          summary: "A statement email failed or is in an unknown state (open Billing → Sent emails)"
      - alert: PlugkeeperScheduledEmailRunOverdue
        expr: (time() - plugkeeper_email_last_due_timestamp_seconds > 3600) and (plugkeeper_email_last_completed_timestamp_seconds < plugkeeper_email_last_due_timestamp_seconds)
        labels: { severity: warning }
        annotations:
          summary: "The scheduled statement run is more than an hour late"
```

The rules were checked with `promtool check rules`.
