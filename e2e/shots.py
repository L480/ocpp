"""Sets up fictional demo data and takes the screenshots for the docs.

Start the server (with SMTP pointing at fakesmtp), then fakewallbox with
  -seed 8 -seed-cards 04A1B2C3,04D4E5F6,04778899
and run
  python3 shots.py http://127.0.0.1:18080 --control http://127.0.0.1:18090 --out DIR
"""
import argparse, datetime, json, threading, time, urllib.request
from http.server import BaseHTTPRequestHandler, HTTPServer
from playwright.sync_api import sync_playwright

ap = argparse.ArgumentParser()
ap.add_argument("base")
ap.add_argument("--control", default="http://127.0.0.1:18090")
ap.add_argument("--out", required=True)
ap.add_argument("--hook-port", type=int, default=18098)
args = ap.parse_args()
BASE = args.base.rstrip("/")


def call(method, url, body=None):
    req = urllib.request.Request(url, method=method, data=None if body is None else json.dumps(body).encode(), headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=20) as r:
        t = r.read()
        return json.loads(t) if t else None


def api(method, path, body=None):
    return call(method, BASE + "/api/v1" + path, body)


class Hook(BaseHTTPRequestHandler):
    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length", 0)))
        self.send_response(204)
        self.end_headers()

    def log_message(self, *a):
        pass


threading.Thread(target=HTTPServer(("127.0.0.1", args.hook_port), Hook).serve_forever, daemon=True).start()

# --- demo data (all fictional) ---
if not api("GET", "/charge-points"):
    api("POST", "/charge-points", {"id": "WB1", "name": "Garage"})
    api("POST", "/prices", {"scope": "default", "price_e4": 3436, "valid_from": "2025-01-01", "label": "Utility A"})
    api("POST", "/prices", {"scope": "default", "price_e4": 2890, "valid_from": "2026-07-01", "label": "Utility B"})
    for n, mail in [("Anna", "anna@example.org"), ("Ben", "ben@example.org"), ("Clara", "")]:
        p = api("POST", "/people", {"name": n})
        api("PATCH", f"/people/{p['id']}", {"email": mail, "monthly_mail": bool(mail)})
    people = {p["name"]: p["id"] for p in api("GET", "/people")}
    api("PATCH", f"/people/{people['Clara']}", {"monthly_limit_wh": 120000})

print("waiting for the history from fakewallbox ...")
last, stable = -1, 0
while stable < 5:
    n = api("GET", "/sessions?limit=1")["totals"]["count"]
    stable = stable + 1 if n == last and n > 20 else 0
    last = n
    time.sleep(1)
print(last, "sessions")

people = {p["name"]: p["id"] for p in api("GET", "/people")}
# the cards are known only now, so they take over the sessions the charger replayed from before
for uid, label, who in [("04A1B2C3", "Blue fob", "Anna"), ("04D4E5F6", "Keyring", "Ben"), ("04778899", "White card", "Clara")]:
    if not [c for c in api("GET", "/cards") if c["uid"] == uid]:
        api("POST", "/cards", {"uid": uid, "label": label, "person_id": people[who], "assign_earlier": True})
today = datetime.date.today()
prev_end = (today.replace(day=1) - datetime.timedelta(days=1)).isoformat()
if not api("GET", "/statements"):
    d = lambda n: (today.replace(day=1) - datetime.timedelta(days=1) - datetime.timedelta(days=30 * n)).replace(day=1)
    oct_end = (today.replace(day=1) - datetime.timedelta(days=1)).replace(day=1) - datetime.timedelta(days=1)
    for n in ["Anna", "Ben"]:  # October, paid
        s_ = api("POST", "/statements", {"person_id": people[n], "end_date": oct_end.isoformat()})
        api("POST", f"/statements/{s_['id']}/paid")
    sts = {n: api("POST", "/statements", {"person_id": people[n], "end_date": prev_end}) for n in ["Anna", "Ben"]}
    api("PUT", "/mail/settings", {"schedule": {"enabled": True, "day": 1, "time": "08:00"}, "bcc": ["archive@example.org"]})
    api("POST", f"/statements/{sts['Ben']['id']}/mail")
    api("POST", "/mail/test", {"to": "me@example.org"})
    ev = ["session.completed", "limit.reached", "charge_point.offline", "charge_point.online", "card.rejected"]
    api("POST", "/notifications/channels", {"name": "Notifications inbox", "type": "email", "enabled": True, "persons": "all", "events": ev[:2] + ["statement.created"], "config": {"to": ["notify@example.org"]}})
    ch = api("POST", "/notifications/channels", {"name": "Home Assistant", "type": "webhook", "enabled": True, "persons": "all", "events": ev,
                                                  "config": {"url": f"http://127.0.0.1:{args.hook_port}/api/webhook/plugkeeper", "secret": "demo-secret"}})
    api("POST", f"/notifications/channels/{ch['id']}/test")

# a charge in progress for the hero screenshot
if not api("GET", "/overview")["charge_points"][0].get("session"):
    call("GET", args.control + "/plug?uid=04A1B2C3")
    time.sleep(8)

# The demo charge has only just started, so its duration and energy are scaled up in the answer the page gets
# (a screenshot of "0:00 h" says nothing). Everything else is real data.
def live(route):
    r = route.fetch()
    d = r.json()
    for cp in d.get("charge_points", []):
        x = cp.get("session")
        if x:
            x["duration_s"], x["energy_wh"] = 47 * 60 + 12, 8240
            x["power_w"] = x.get("power_w") or 10900
    route.fulfill(response=r, json=d)


with sync_playwright() as pw:
    b = pw.chromium.launch()
    for scheme in ["light", "dark"]:
        ctx = b.new_context(viewport={"width": 1280, "height": 860}, color_scheme=scheme, locale="en-GB", timezone_id="Europe/Berlin", device_scale_factor=1)
        pg = ctx.new_page()
        pg.route("**/api/v1/overview", live)
        pg.goto(f"{BASE}/#/")
        pg.wait_for_load_state("networkidle")
        pg.wait_for_timeout(1500)
        pg.screenshot(path=f"{args.out}/hero-{scheme}.png")
        ctx.close()
    ctx = b.new_context(viewport={"width": 390, "height": 844}, color_scheme="light", locale="en-GB", timezone_id="Europe/Berlin", device_scale_factor=2, is_mobile=True)
    pg = ctx.new_page()
    pg.route("**/api/v1/overview", live)
    pg.goto(f"{BASE}/#/")
    pg.wait_for_load_state("networkidle")
    pg.wait_for_timeout(1500)
    pg.screenshot(path=f"{args.out}/phone.png")
    b.close()
call("GET", args.control + "/unplug")
print("done")
