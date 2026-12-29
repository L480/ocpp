# Contributing

Small, readable changes. No new dependencies without a good reason; the three direct ones are `modernc.org/sqlite`, `github.com/coder/websocket` and the minijinja Go port.

## Checks (same as CI)

```sh
gofmt -l .            # must print nothing
go vet ./...
go test ./...                 # every seed of the property tests
go test -race -short ./...    # the race detector with a smaller sample
node --test e2e/csv.test.mjs      # CSV helpers
```

Money is always integer cents, prices integer 1/10000 of the currency, energy integer Wh. Nothing may be acknowledged to a charger before it is committed.
Add a test for every bug fix, the OCPP and billing code is what matters most.

## Try it with a fake charger

```sh
DATA_DIR=./data go run . &                          # UI on :8080, charger port :8887
go run ./cmd/fakewallbox -server ws://127.0.0.1:8887 -id WB1 -control 127.0.0.1:18090 -seed 6 -seed-cards 04A1B2C3,04D4E5F6
go run ./cmd/fakesmtp &                               # catches emails on :2525, lists them on :2580/messages
```

Then open <http://127.0.0.1:8080>, add the charger `WB1`, the cards and a price. `curl 127.0.0.1:18090/plug?uid=04A1B2C3` plugs a car in.
`SMTP_HOST=127.0.0.1 SMTP_PORT=2525 SMTP_SECURITY=none SMTP_FROM=plugkeeper@example.org` points the backend at `fakesmtp`.
`WEB_DIR=web` serves the UI from disk while you edit it.

## Browser tests and screenshots

`e2e/e2e.py` drives the UI with Playwright against a running server and `fakewallbox` (desktop and phone size, see `.github/workflows/ci.yml`).
`e2e/shots.py` creates fictional demo data and takes the screenshots in `docs/assets` (start with an empty database).

Data in tests, docs and screenshots is fictional: `example.org`, `192.168.1.x`, made-up names.
