<h1 align="center"><img src="web/logo.svg" width="36" height="36" align="absmiddle" alt=""> Plugkeeper</h1>

<p align="center">
A lightweight OCPP 1.6 backend for your own wallbox.<br>
RFID cards, a gapless charging log, price history and a REST API. One container, SQLite, nothing else.
</p>

<p align="center">
<a href="https://github.com/L480/plugkeeper/actions/workflows/ci.yml"><img src="https://github.com/L480/plugkeeper/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
<a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="License"></a>
</p>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/hero-dark.png">
  <img src="docs/assets/hero-light.png" alt="The overview with the running charge, this month and the energy per month">
</picture>

## What you get

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/sessions-dark.png"><img align="right" width="54%" src="docs/assets/sessions-light.png" alt="List of charging sessions with person, card, energy, duration and cost"></picture>

### A log without gaps

Every session is stored before the charger gets its answer. Outages, restarts and repeated messages never lose or double an energy reading.

<br clear="both"><br>

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/cards-dark.png"><img align="left" width="54%" src="docs/assets/cards-light.png" alt="People and their cards, with an unknown card that can be assigned"></picture>

### Know who charged

Hold a new card to the reader and assign it with one click. Unknown cards don't charge, and a person can have a monthly kWh limit.

<br clear="both"><br>

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/link-dark.png"><img align="right" width="54%" src="docs/assets/link-light.png" alt="The page behind a charging link: energy, cost and power of the running charge and one button to stop it"></picture>

### Give someone a link

A private link starts and stops a charge with one card, right from the phone and without a login, and shows what it costs. It can do nothing else, and a new link replaces the old one at once.

<br clear="both"><br>

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/statement-dark.png"><img align="left" width="54%" src="docs/assets/statement-light.png" alt="A cost statement with five sessions, the price per kWh and the total"></picture>

### Bill it in two clicks

A statement per person with every session and the price that was valid on that day. Mark it as paid when the money is there.

<br clear="both"><br>

<picture><img align="right" width="54%" src="docs/assets/email.png" alt="The monthly email with the statement as a table"></picture>

### Or let it run by itself

Once a month everybody gets their statement by email, on the day you choose and in your own words if you like ([docs/email.md](docs/email.md)).

<br clear="both"><br>

### And behind it

- **Works offline**: chargers authorize from their own card list while the backend is away (*Settings → Charger → ⋯ → OCPP configuration → Apply recommended*) and replay what they queued, with the original times.
- **Prices with history**: per kWh as default, for a person or a card, in euros, Swiss francs, US dollars and other currencies. A new electricity provider only applies from its start date, old sessions keep their price.
- **REST API** for everything, e.g. all sessions of a card in a period ([docs/api.md](docs/api.md)).
- **Charging links** have a path of their own, the only one that has to be reachable without your login ([docs/api.md](docs/api.md#charging-links)).
- **Start hooks**: another system starts a charge with one HTTP call and a token that can only use one card on one connector ([docs/api.md](docs/api.md#start-hooks)).
- **Notifications and metrics**: email or signed webhook ([docs/notifications.md](docs/notifications.md)), Prometheus [metrics](docs/metrics.md).
- **Small and phone-friendly**: a 20 MB image that idles under 10 MB RAM, a UI for desktop and phone, light and dark.

<sub>All pictures show fictional demo data.</sub>

## Quick start

```yaml
services:
  plugkeeper:
    image: ghcr.io/l480/plugkeeper:latest
    restart: unless-stopped
    ports: ["127.0.0.1:8080:8080", "8887:8887"]   # UI behind your login, charger port on the LAN
    environment:
      TZ: Europe/Berlin
      ALLOWED_HOSTS: plugkeeper.example.org   # host names with a dot must be listed (blocks DNS rebinding); IPs and short names like plugkeeper work without
    volumes: ["plugkeeper-data:/data"]
    read_only: true
    cap_drop: [ALL]
volumes: { plugkeeper-data: }
```

Save it as `/opt/plugkeeper/compose.yaml`, run `docker compose up -d` from that directory and open <http://127.0.0.1:8080>. Add your charger under *Settings → Charger*, people and cards under *People & cards* and the default price under *Settings → Prices*. Then enter in the charger:
server URL `ws://<host>:8887`, charge point id `WB1` (whatever you added) and no password (or the one you set in the UI).
A charger without a field for the id takes it as part of the URL instead: `ws://<host>:8887/WB1`.

Tested with a Vestel EVC04. Coming from another service? See [docs/migration.md](docs/migration.md), charger details in [docs/ocpp.md](docs/ocpp.md).

## API

```sh
curl 'http://127.0.0.1:8080/api/v1/sessions?card=04A1B2C3&from=2026-11-01&to=2026-11-30'
```

All sessions of a card in a period plus totals, as JSON (shortened):
```json
{ "items": [{ "id": 62672759, "uid": "04A1B2C3", "person_name": "Anna", "started_at": "2026-11-26T20:28:00Z",
              "energy_wh": 6155, "price_e4": 2890, "amount_cents": 178, "state": "completed", "billed": true }],
  "totals": { "count": 2, "energy_wh": 18392, "amount_cents": 532 } }
```

More in [docs/api.md](docs/api.md).

## Statements by email

Set `SMTP_HOST` and `SMTP_FROM` (plus `SMTP_USERNAME`/`SMTP_PASSWORD`), switch on *Monthly email* for a person and pick a day under *Settings → Email → Schedule*.
The statement arrives as an HTML table you can restyle with a Jinja2 template. Failures show up on the overview and as a metric. Details in [docs/email.md](docs/email.md).

## Try it without a charger

From a clone of this repo, with the container running:

```sh
go run ./cmd/fakewallbox -server ws://127.0.0.1:8887 -id WB1 -seed 6 -seed-cards 04A1B2C3,04D4E5F6
```

It plays a charger with six months of history; add `WB1` and the cards in the UI first.

## Security

- The UI and API have **no login**: put them behind your own access layer (SSO proxy, VPN). Whoever reaches them can send email through your SMTP account.
- The charger port speaks plain `ws://`: keep it on your LAN, never forward it to the internet. Threat model: [SECURITY.md](SECURITY.md).

## License

[MIT](LICENSE). Contributions: [CONTRIBUTING.md](CONTRIBUTING.md).
