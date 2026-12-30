# Switching from another OCPP backend

1. Add the charger under *Settings → Charger* with the **same charge point ID** the charger already uses.
2. Add your people and cards (*People & cards*). Card numbers are the UIDs the charger reports. The quickest way to collect them is to hold each card up to the reader: it then appears under *Unknown cards*.
3. Enter your electricity price and its start date (*Settings → Prices*).
4. In the charger's settings, change the server URL to `ws://<host>:8887/<ChargePointId>`, and the password if you use one. Leave everything else as it is.
5. Once the charger is connected, open *OCPP configuration* in its **⋯ menu** (*Settings → Charger*). *Apply recommended* turns on the local card list and offline authorization.
6. Plug in a car and tap a card. The running session appears under *Sessions*.

The history of your old service is not imported. Export it there first if you still need it.
To switch back, change the URL back to the old one.
