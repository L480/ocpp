<h1 align="center"><img src="web/logo.svg" width="36" height="36" align="absmiddle" alt=""> Plugkeeper</h1>

<p align="center">
<b>Share your wallbox. Know who charged and what it cost.</b><br>
A lightweight backend for your wallbox. <b>Native OCPP 1.6</b>, no Modbus, no vendor API.<br>
RFID cards, energy and current limits, charging schedules, a complete charging log, price history and a REST API. All in a single container.
</p>

<p align="center">
<a href="https://github.com/L480/plugkeeper/actions/workflows/ci.yml"><img src="https://github.com/L480/plugkeeper/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
<a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="License"></a>
</p>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/hero-dark.png">
  <img src="docs/assets/hero-light.png" alt="The overview with the current charging session, this month's usage and the energy per month">
</picture>

## Quick start

```sh
docker compose -f https://github.com/L480/plugkeeper.git up -d
```

Open `http://<server-ip>:8080` and add your charger. Then enter the URL shown there in the charger's own settings.

<details>
<summary><b>Supported chargers</b> (a selection)</summary>

Plugkeeper works with any charger that supports OCPP 1.6J and lets you enter your own server address (`ws://`). This list is a selection and may be incomplete.

Plugkeeper has been tested with the Vestel EVC04. The other models come from the lists of [evcc](https://docs.evcc.io/en/chargers/ocpp-1-6j-compatible), the [Home Assistant OCPP integration](https://github.com/lbbrhzn/ocpp/blob/main/docs/supported-devices.md), [SteVe](https://github.com/steve-community/steve/wiki/Charging-Station-Compatibility) and [OCPP.Core](https://github.com/dallmann-consulting/OCPP.Core) or from the manufacturer's documentation and have not been tested with Plugkeeper. Some need recent firmware or ship with OCPP turned off.

- **ABB**: Terra AC
- **ABL**: eMH2, eMH3, eM4 Single, eM4 Twin
- **Alfen**: Eve Mini, Eve Single S-line, Eve Single Pro-line
- **Alpha ESS**: Smile-G3-EVCT11
- **Autel**: MaxiCharger AC, AC Compact
- **Autoaid**: Intelligent Wallbox, Business Wallbox
- **Beny**: BCP series
- **cFos**: Power Brain
- **Charge Amps**: Halo, Luna
- **Compleo**: eBox smart (formerly innogy)
- **CTEK**: Chargestorm Connected 1 and 2
- **Delta**: AC Mini
- **Easee**: Home, Charge, Charge Lite, Charge Core
- **Elecq**: Home, Biz, Station
- **eledio**: go
- **EM2GO**: Duo Power, Pro Power
- **EN+**: AC EV Charger, Caro
- **enercab**: smart
- **EntraTek**: Power Dot Fix, Power Dot Pro 2
- **Etrel**: INCH Pro
- **EVBox**: Elvi
- **FastAmps**: Alpha 7
- **FoxESS**: A-series
- **Free2move eSolutions**: eProWallbox
- **Fronius**: Wattpilot
- **Garo**: Entity Pro
- **go-e**: Charger V3, CORE, PRO, Gemini, Gemini flex
- **Grizzl-E**: Mini Connect (OCPP can cost extra)
- **Growatt**: THOR
- **Hager**: witty one, witty plus, witty pro, witty park 2
- **Homecharge**: HC11L
- **Huawei**: SCharger-7KS-S0, SCharger-22KT-S0
- **Joint**: EVC10
- **Juice**: Charger me
- **Kathrein**: KWB-AC20, KWB-AC35, KWB-AC40, KWB-AC60
- **KEBA**: KeContact P30 x-series
- **Legrand**: Green'Up
- **Masterplug**: EVCM3T7
- **Mennekes**: AMTRON 4You, 4Business, Premium 11, Professional 22
- **Morek**: Smart AC Charger
- **NEcharge**: Pro
- **Ocular**: LTE Plus v3
- **OpenEVSE**: ESP32 firmware
- **Orbis**: Viaris
- **Ratio**: Solar
- **Rheidon**: PC200, PC200 Pro
- **Rolec**: EVO, WallPod
- **Schneider Electric**: Schneider Charge, EVlink Pro AC, EVlink Smart Wallbox
- **Simpson & Partners**: Home series
- **SmartEVSE**: v3
- **SolarEdge**: ONE EV Charger, ONE EV Charger Pro
- **SolaX**: X3-HAC
- **Sungrow**: AC011E, AC22E-01
- **SyncEV**: Compact
- **Teison**: Smart MINI
- **Teltonika**: TeltoCharge
- **Timxon**: EAW-A007S
- **Tinkerforge**: WARP2, WARP3, WARP4
- **Topdon**: PulseQ
- **V2C**: Trydan
- **Vestel**: EVC04 (tested with Plugkeeper)
- **Wallbe**: Pro Plus
- **Wallbox**: Pulsar Plus, Pulsar Max, Commander 2, Copper SB
- **Webasto**: Live, NEXT
- **Zaptec**: Go, Go 2, Pro

Is your charger missing or not working? [Open an issue](https://github.com/L480/plugkeeper/issues).

</details>

## What you get

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/sessions-dark.png"><img align="right" width="54%" src="docs/assets/sessions-light.png" alt="List of charging sessions with person, card, energy, duration and cost"></picture>

### Every session on record

Every session is saved before the charger gets a reply, so outages, restarts and repeated messages never lose or duplicate a reading. The details show the power curve and the current and voltage per phase.

<br clear="both"><br>

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/cards-dark.png"><img align="left" width="54%" src="docs/assets/cards-light.png" alt="People and their cards, with an unknown card that can be assigned"></picture>

### Know who charged

Hold a new card up to the reader, then assign it to a person with one click. Unknown cards can't charge, and you can set a monthly kWh limit for each person.

<br clear="both"><br>

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/link-dark.png"><img align="right" width="30%" src="docs/assets/link-light.png" alt="The page behind a charging link on a phone: energy, power and cost of the charging session, a button to stop it and a closed section with advanced settings"></picture>

### Share a charging link

A private link lets someone start and stop charging from their phone without logging in. They see the price per kWh before they start and the cost while charging. The current and *Stop after* are tucked away under *Advanced settings*. The link works for one card only, and creating a new link disables the old one immediately.

<br clear="both"><br>

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/stop-after-dark.png"><img align="left" width="54%" src="docs/assets/stop-after-light.png" alt="The panel of a running charge with a maximum current and the energy to stop after, 20 kWh, with the price of each amount in the list"></picture>

### Stop after 20 kWh

Choose how much to charge and the session ends by itself. Set it when you start, change it while the car is charging, or let the person with the charging link decide. The list shows the cost of each amount. It works with any charger, even without *Smart Charging*.

<br clear="both"><br>

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/current-dark.png"><img align="right" width="54%" src="docs/assets/current-light.png" alt="The start dialog with a card and a maximum current of 10 A"></picture>

### Set the charging speed

Pick the current when you start, or change it while the car is charging: on the overview, through a link or via the API. Each card can have its own default and a maximum that can't be exceeded. Your charger needs to support the OCPP *Smart Charging* profile.

<br clear="both"><br>

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/schedule-dark.png"><img align="left" width="54%" src="docs/assets/schedule-light.png" alt="The page behind a charging link: the car is plugged in and can start at 22:00 or right now"></picture>

### Charge when power is cheap

Give a card a schedule, for example 22:00 to 06:00, every day or on selected days. Plug in when you get home and the car charges overnight. In a hurry? *Charge now* skips the schedule, unless you turn that off for the card. The charger stores the schedule itself, so a running session sticks to it even while the backend is down.

<br clear="both"><br>

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/assets/statement-dark.png"><img align="right" width="54%" src="docs/assets/statement-light.png" alt="A statement with its sessions, the price per kWh, the total and a button to download it as a PDF"></picture>

### Create a statement in two clicks

One statement per person lists every session at the price that applied that day. Download it as a PDF, for example as proof for an employer, or mark it as paid once you have received the money.

<br clear="both"><br>

<picture><img align="left" width="54%" src="docs/assets/email.png" alt="The monthly email with the statement as a table"></picture>

### Or put it on autopilot

Once a month, everyone gets their statement by email, on the day you choose and in your own words if you like ([docs/email.md](docs/email.md)).

<br clear="both"><br>

### Under the hood

- **Works offline**: while the backend is down, chargers check cards against their own list, and later send everything they recorded with the original times. To turn this on, open *Settings → Charger*, then *OCPP configuration* in the **⋯ menu**, and click *Apply recommended*.
- **Price history**: set the price per kWh as a default, per person or per card, in euros, Swiss francs, US dollars and other currencies. A new price applies from its start date, and older sessions keep theirs.
- **Dynamic prices**: send prices from Tibber, evcc or any other source to the API, and every kWh is billed at the price in effect when it was charged ([docs/api.md](docs/api.md#dynamic-prices)).
- **REST API**: everything the UI can do ([docs/api.md](docs/api.md)).
- **Charging links**: they use a separate path, the only one that has to be reachable without your login ([docs/api.md](docs/api.md#charging-links)).
- **Start hooks**: let another system start charging with a single HTTP call. Each token works for one card on one connector only ([docs/api.md](docs/api.md#start-hooks)).
- **Notifications**: by email or signed webhook ([docs/notifications.md](docs/notifications.md)). Reminders tell you when a car has finished charging but is still plugged in, and when the charger is available again.
- **Statements as PDFs**: download them or attach them to the monthly email. A QR code pre-fills the bank transfer details (euros only), in the PDF and, if you like, in the email itself. For each person, you can leave out the payment details or add a few lines of text, such as an employee number.
- **Prometheus metrics**: including power, current and voltage of the running session ([docs/metrics.md](docs/metrics.md)).
- **Vendor neutral**: plain OCPP 1.6 ([docs/ocpp.md](docs/ocpp.md)). Switching from another backend? See [docs/migration.md](docs/migration.md).
- **Lightweight**: a 20 MB image that uses less than 10 MB of RAM when idle, with a UI for desktop and phone in light and dark mode.

## API

Everything the UI can do is also available to other systems, such as your home automation. Four examples:

### List a card's sessions

```sh
curl 'http://127.0.0.1:8080/api/v1/sessions?card=04A1B2C3&from=2026-11-01&to=2026-11-30'
```

Returns all sessions of the card in that period, plus totals, as JSON (shortened):

```json
{ "items": [{ "id": 62672759, "uid": "04A1B2C3", "person_name": "Anna", "started_at": "2026-11-26T20:28:00Z",
              "energy_wh": 6155, "price_e4": 2890, "amount_cents": 178, "state": "completed", "billed": true }],
  "totals": { "count": 2, "energy_wh": 18392, "amount_cents": 532 } }
```

### Start charging

```sh
curl -X POST http://127.0.0.1:8080/api/v1/charge-points/Wallbox1/start -d '{"card_id": 1, "stop_after_wh": 20000}'
```

`Wallbox1` is the ID of the charger, and `GET /api/v1/cards` lists the cards with their `id`. The session is billed to the person who owns the card.
`stop_after_wh` (ends the session after that much energy, here 20 kWh) and `max_current` (the most the car may draw, in amps per phase) are both optional.

### Change the current while charging

```sh
curl -X POST http://127.0.0.1:8080/api/v1/charge-points/Wallbox1/current -d '{"max_current": 8}'
```

The session keeps running with the new value. `0` pauses it, `null` returns to the card's default. This lets your home automation follow solar power or electricity prices.

### Stop charging

```sh
curl -X POST http://127.0.0.1:8080/api/v1/charge-points/Wallbox1/stop
```

All three calls return `"ok": true` once the charger has accepted the command.

See [docs/api.md](docs/api.md) for the full API.

## Statements by email

Set `SMTP_HOST` and `SMTP_FROM` (plus `SMTP_USERNAME`/`SMTP_PASSWORD`), turn on *Monthly email* for a person and pick a day under *Settings → Email → Schedule*.
The statement arrives as an HTML table, which you can customize with a Jinja2 template. Failed emails show up on the overview and in the metrics. See [docs/email.md](docs/email.md) for details.

## Security

- The UI and API have **no login**, and `docker-compose.yml` exposes them to your entire network. To make them reachable from outside, put them behind your own access layer (SSO proxy, VPN) and publish the port as `127.0.0.1:8080:8080`, because Docker bypasses host firewalls like ufw. Anyone who can reach them can also send email through your SMTP account.
- The charger port uses unencrypted `ws://`. Keep it on your LAN and never forward it to the internet. See [SECURITY.md](SECURITY.md) for the threat model.

## Which one is right for you?

| | Plugkeeper | [evcc](https://github.com/evcc-io/evcc) | [OCPP for Home Assistant](https://github.com/lbbrhzn/ocpp) | [SteVe](https://github.com/steve-community/steve) |
|---|---|---|---|---|
| **Best for** | **Sharing a wallbox and its costs** | **Solar power and dynamic prices** | **Home Assistant users** | **Managing many chargers** |
| Only approved cards can charge | ✅ | – | ✅ | ✅ |
| Monthly kWh limit per person | ✅ | – | – | – |
| Price per person or card | ✅ | – | – | – |
| Statement per person by email and as a PDF | ✅ | – | – | – |
| Charging links for guests, no login needed | ✅ | – | – | – |
| Cost of each session | ✅ | ✅ | – | – |
| Needs only OCPP, no Modbus or vendor API | ✅ | Depends on the charger | ✅ | ✅ |
| Charging with surplus solar power | [Through the API](#change-the-current-while-charging) | ✅ | With your own automations | Through the API |
| Charging when power is cheap | ✅ On a schedule or [through the API](#change-the-current-while-charging) | ✅ | With your own automations | With charging profiles |
| Chargers | OCPP 1.6 | Many brands, with or without OCPP | OCPP 1.6 and 2.0.1 | OCPP 1.2 to 1.6 |
| Runs as | One small container | One app or container | Home Assistant integration | Java app with MySQL or MariaDB |

You can use Plugkeeper and evcc side by side, as long as evcc connects to the charger through something other than OCPP, such as Modbus. Most chargers talk to only one OCPP backend at a time.

## License

[MIT](LICENSE). To contribute, see [CONTRIBUTING.md](CONTRIBUTING.md).
