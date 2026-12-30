<h1 align="center"><img src="web/logo.svg" width="36" height="36" align="absmiddle" alt=""> Plugkeeper</h1>

<p align="center">
A lightweight backend for your own wallbox. <b>Native OCPP 1.6</b>, no Modbus, no vendor API.<br>
RFID cards, a gapless charging log, price history and a REST API. One container, nothing else.
</p>

<p align="center">
<a href="https://github.com/L480/plugkeeper/actions/workflows/ci.yml"><img src="https://github.com/L480/plugkeeper/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
<a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="License"></a>
</p>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/hero-dark.png">
  <img src="docs/assets/hero-light.png" alt="The overview with the running charge, this month and the energy per month">
</picture>

## Quick start

```sh
docker compose -f https://github.com/L480/plugkeeper.git up -d
```

Open `http://<server-ip>:8080`, add your charger and enter the URL it shows you.

<details>
<summary><b>Supported chargers</b> (a selection)</summary>

Plugkeeper supports every charger that speaks OCPP 1.6J. The following ones do, the list may be incomplete.

The charger has to let you enter your own server with `ws://`. Plugkeeper itself is tested with the Vestel EVC04. The others come from the lists of [evcc](https://docs.evcc.io/en/chargers/ocpp-1-6j-compatible), the [Home Assistant OCPP integration](https://github.com/lbbrhzn/ocpp/blob/main/docs/supported-devices.md), [SteVe](https://github.com/steve-community/steve/wiki/Charging-Station-Compatibility) and [OCPP.Core](https://github.com/dallmann-consulting/OCPP.Core) or from the manufacturer's documentation and have not been tried with Plugkeeper. Some need a recent firmware or have OCPP switched off at first.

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

Is yours missing or not working? [Open an issue](https://github.com/L480/plugkeeper/issues).

</details>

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

- **Works offline**: chargers authorize from their own card list while the backend is away (*Settings → Charger*, then in the **⋯ menu** *OCPP configuration → Apply recommended*) and replay what they queued, with the original times.
- **Prices with history**: per kWh as default, for a person or a card, in euros, Swiss francs, US dollars and other currencies. A new electricity provider only applies from its start date, old sessions keep their price.
- **REST API** for everything, e.g. all sessions of a card in a period ([docs/api.md](docs/api.md)).
- **Charging links** have a path of their own, the only one that has to be reachable without your login ([docs/api.md](docs/api.md#charging-links)).
- **Start hooks**: another system starts a charge with one HTTP call and a token that can only use one card on one connector ([docs/api.md](docs/api.md#start-hooks)).
- **Notifications and metrics**: email or signed webhook ([docs/notifications.md](docs/notifications.md)), Prometheus [metrics](docs/metrics.md).
- **Vendor neutral**: plain OCPP 1.6, tested with a Vestel EVC04 ([docs/ocpp.md](docs/ocpp.md)). Coming from another service? See [docs/migration.md](docs/migration.md).
- **Small and phone-friendly**: a 20 MB image that idles under 10 MB RAM, a UI for desktop and phone, light and dark.

<sub>All pictures show fictional demo data.</sub>

## API

Everything the UI does is also there for other systems, like your home automation. Three examples:

### List the sessions of a card

```sh
curl 'http://127.0.0.1:8080/api/v1/sessions?card=04A1B2C3&from=2026-11-01&to=2026-11-30'
```

All sessions of a card in a period plus totals, as JSON (shortened):
```json
{ "items": [{ "id": 62672759, "uid": "04A1B2C3", "person_name": "Anna", "started_at": "2026-11-26T20:28:00Z",
              "energy_wh": 6155, "price_e4": 2890, "amount_cents": 178, "state": "completed", "billed": true }],
  "totals": { "count": 2, "energy_wh": 18392, "amount_cents": 532 } }
```

### Start a charge

```sh
curl -X POST http://127.0.0.1:8080/api/v1/charge-points/WB1/start -d '{"card_id": 1}'
```

`WB1` is the id of the charger, `GET /api/v1/cards` lists the cards with their `id`. The session is billed to the person of that card.

### Stop the running charge

```sh
curl -X POST http://127.0.0.1:8080/api/v1/charge-points/WB1/stop
```

Start and stop answer `{"ok": true}` once the charger has accepted the command.

More in [docs/api.md](docs/api.md).

## Statements by email

Set `SMTP_HOST` and `SMTP_FROM` (plus `SMTP_USERNAME`/`SMTP_PASSWORD`), switch on *Monthly email* for a person and pick a day under *Settings → Email → Schedule*.
The statement arrives as an HTML table you can restyle with a Jinja2 template. Failures show up on the overview and as a metric. Details in [docs/email.md](docs/email.md).

## Security

- The UI and API have **no login**, and `docker-compose.yml` opens them to your whole network. For anything beyond that put them behind your own access layer (SSO proxy, VPN) and publish the port as `127.0.0.1:8080:8080`: Docker bypasses host firewalls like ufw. Whoever reaches them can send email through your SMTP account.
- The charger port speaks plain `ws://`: keep it on your LAN, never forward it to the internet. Threat model: [SECURITY.md](SECURITY.md).

## License

[MIT](LICENSE). Contributions: [CONTRIBUTING.md](CONTRIBUTING.md).
