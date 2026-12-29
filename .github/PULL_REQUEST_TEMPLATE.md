## What and why

<!-- What changes, and what problem it solves. -->

## Checks

- [ ] `gofmt -l .` is empty; `go vet ./...`, `go test ./...` and `go test -race -short ./...` pass
- [ ] `node --check web/app.js`
- [ ] E2E (`e2e/e2e.py`) against `cmd/fakewallbox`, if the UI or OCPP handling is affected
- [ ] Screenshots regenerated, if the look changes

## Invariants

- [ ] Nothing is acknowledged to the charger before it is committed to SQLite
- [ ] Money stays integer (cents, 1/10000 of the currency per kWh), no floats
- [ ] Billed sessions stay read-only
- [ ] No real names, card UIDs, host names or addresses in the diff

<!-- See CONTRIBUTING.md. -->
