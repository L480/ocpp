# Moving from another OCPP backend

1. Add the charger under *Settings → Charger* with the **same charge point id** the charger already uses.
2. Add your people and cards (*People & cards*). Card numbers are the UIDs the charger reports. Unknown cards that were presented show up under *Unknown cards*, which is the quickest way to collect them.
3. Enter the electricity price (*Settings → Prices*) with the date it started. Add older prices with their own start dates if you want old sessions priced.
4. In the charger's settings change only the server URL (and password, if you use one) to `ws://<host>:8887/<ChargePointId>`. Leave the rest alone.
5. After the charger connected, open *OCPP configuration* in the **⋯ menu** of the charger (*Settings → Charger*). *Apply recommended* switches on the local card list and offline authorization.
6. Plug a car in and tap a card. The session appears under *Sessions*, running.

History from the old service is not imported. Keep its export (most services offer CSV) if you need it for old months.
Switching back is the same URL change, nothing is stored on the charger.
