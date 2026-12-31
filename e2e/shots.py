"""Sets up fictional demo data and takes the screenshots for the docs.

Start the server (with SMTP pointing at fakesmtp), then fakewallbox with
  -seed 8 -seed-cards 04A1B2C3,04D4E5F6,04778899 -power 11040
and run (needs playwright and pillow)
  python3 shots.py http://127.0.0.1:18080 --control http://127.0.0.1:18090 --smtp http://127.0.0.1:2580 --out DIR
"""
import argparse, datetime, email, email.policy, html, io, json, threading, time, urllib.request
from http.server import BaseHTTPRequestHandler, HTTPServer
from PIL import Image, ImageDraw
from playwright.sync_api import sync_playwright

ap = argparse.ArgumentParser()
ap.add_argument("base")
ap.add_argument("--control", default="http://127.0.0.1:18090")
ap.add_argument("--smtp", default="http://127.0.0.1:2580", help="fakesmtp HTTP address")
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
    for n, addr in [("Anna", "anna@example.org"), ("Ben", "ben@example.org"), ("Clara", "")]:
        p = api("POST", "/people", {"name": n})
        api("PATCH", f"/people/{p['id']}", {"email": addr, "monthly_email": bool(addr)})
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
    api("PUT", "/email/settings", {"schedule": {"enabled": True, "day": 1, "time": "08:00"}, "bcc": ["archive@example.org"]})
    api("POST", f"/statements/{sts['Ben']['id']}/email")
    api("POST", "/email/test", {"to": "me@example.org"})
    ev = ["session.completed", "limit.reached", "charge_point.offline", "charge_point.online", "card.rejected"]
    api("POST", "/notifications/channels", {"name": "Notifications inbox", "type": "email", "enabled": True, "persons": "all", "events": ev[:2] + ["statement.created"], "config": {"to": ["notify@example.org"]}})
    ch = api("POST", "/notifications/channels", {"name": "Home Assistant", "type": "webhook", "enabled": True, "persons": "all", "events": ev,
                                                  "config": {"url": f"http://127.0.0.1:{args.hook_port}/api/webhook/plugkeeper", "secret": "demo-secret"}})
    api("POST", f"/notifications/channels/{ch['id']}/test")

# The demo charge has only just started, so its duration and energy are scaled up in the answer the page gets
# (a screenshot of "0:00 h" says nothing). Everything else is real data.
# 16 A on three phases is 11.04 kW
def live(route):
    r = route.fetch()
    d = r.json()
    for cp in d.get("charge_points", [d]):
        x = cp.get("session")
        if x:
            x["duration_s"], x["energy_wh"] = 47 * 60 + 12, 8240
            x["power_w"] = x.get("power_w") or 11040
            x["amount_cents"] = round(x["energy_wh"] * 2890 / 100000)
    route.fulfill(response=r, json=d)


# The link page of a card with a charging schedule that is closed, whatever the time of day is.
def closed(route):
    r = route.fetch()
    d = r.json()
    d["current"] = {"limit": 0, "chosen": None, "default": 16, "highest": 16, "schedule": {"from": "22:00", "to": "06:00"},
                    "ignore_schedule": False, "changes_at": None, "state": ""}
    route.fulfill(response=r, json=d)


def save(png, name, line):
    """Rounded corners and a thin border, then the 256 most used colours exactly: a third of the size (Pillow's quantize shifts white)."""
    img = Image.open(io.BytesIO(png)).convert("RGB")
    w, h = img.size
    ImageDraw.Draw(img).rounded_rectangle((0, 0, w - 1, h - 1), RADIUS, outline=line, width=2)
    mask = Image.new("L", (w * 4, h * 4))
    ImageDraw.Draw(mask).rounded_rectangle((0, 0, w * 4 - 1, h * 4 - 1), RADIUS * 4, fill=255)
    img.putalpha(mask.resize((w, h), Image.Resampling.LANCZOS))
    colours = [c for _, c in sorted(img.getcolors(w * h), reverse=True)]
    top = colours[:256]
    index = {c: i for i, c in enumerate(top)}
    for c in colours[256:]:
        index[c] = min(range(len(top)), key=lambda i: sum((x - y) ** 2 for x, y in zip(c, top[i])))
    out = Image.frombytes("P", img.size, bytes(index[c] for c in img.getdata()))
    out.putpalette([v for c in top for v in c[:3]])
    out.save(f"{args.out}/{name}.png", optimize=True, transparency=bytes(c[3] for c in top))


def shoot(name, path, size, tile=False, handler=live, before=None, phone=False):
    for scheme in ("light", "dark"):
        ctx = b.new_context(viewport={"width": size[0], "height": size[1]}, color_scheme=scheme, locale="en-GB",
                            timezone_id="Europe/Berlin", device_scale_factor=2, is_mobile=phone, has_touch=phone)
        pg = ctx.new_page()
        for url in ("**/api/v1/overview", "**/charge/status"):
            pg.route(url, handler)
        pg.goto(BASE + "/" + path)
        pg.wait_for_load_state("networkidle")
        if before:
            before(pg)
        if tile:  # only the content, without the bars at the top and bottom
            pg.evaluate("for (const id of ['topbar', 'tabbar']) document.getElementById(id).style.display = 'none'")
        pg.wait_for_timeout(1500)
        clip = None
        if phone:  # down to the bottom of the panel, no empty space below it
            box = pg.get_by_test_id("charge").bounding_box()
            clip = {"x": 0, "y": 0, "width": size[0], "height": min(size[1], box["y"] + box["height"] + 16)}
        save(pg.screenshot(clip=clip), f"{name}-{scheme}", LINE[scheme])
        ctx.close()


def until(fn):
    for _ in range(60):
        if fn():
            return
        time.sleep(0.5)
    raise SystemExit("timeout")


def session():
    return api("GET", "/overview")["charge_points"][0].get("session")


TILE, RADIUS, LINE = (600, 514), 24, {"light": "#d6e4ea", "dark": "#1d3640"}
with sync_playwright() as pw:
    b = pw.chromium.launch()
    # a charge in progress
    if not session():
        call("GET", args.control + "/plug?uid=04A1B2C3")
        time.sleep(8)
    until(session)
    api("POST", "/charge-points/WB1/current", {"max_current": 16})
    time.sleep(1)
    shoot("hero", "#/", (1280, 860))
    call("GET", args.control + "/unplug")
    until(lambda: not session())
    # the page behind a charging link
    card = api("POST", "/cards/digital", {"person_id": people["Anna"], "label": "Phone"})
    token = api("POST", f"/cards/{card['id']}/link", {})["token"]
    call("GET", args.control + "/plug")
    api("PATCH", f"/cards/{card['id']}", {"max_current": 16})
    api("POST", "/charge-points/WB1/start", {"connector": 1, "card_id": card["id"], "max_current": 16})
    until(session)
    time.sleep(8)
    api("POST", "/charge-points/WB1/stop-after", {"stop_after_wh": 20000})
    shoot("link", "charge/#" + token, (390, 640), phone=True)
    call("GET", args.control + "/unplug")
    until(lambda: not session())
    # waiting for the schedule: no session, the car is plugged in
    night = api("POST", "/cards/digital", {"person_id": people["Anna"], "label": "Night"})  # no charge of its own yet
    api("PATCH", f"/cards/{night['id']}", {"max_current": 16, "schedule": {"from": "22:00", "to": "06:00"}})
    night_token = api("POST", f"/cards/{night['id']}/link", {})["token"]
    call("GET", args.control + "/plug")
    time.sleep(2)
    shoot("schedule", "charge/#" + night_token, (TILE[0], 420), handler=closed)
    call("GET", args.control + "/unplug")
    shoot("sessions", "#/sessions", TILE, tile=True)
    ben = next(s for s in api("GET", "/statements") if s["person_name"] == "Ben" and s["status"] == "open")
    shoot("statement", f"#/billing/{ben['id']}", TILE, tile=True)
    call("GET", args.control + "/tap?uid=04C7D8E9")  # a card nobody knows yet
    until(lambda: api("GET", "/rejected-tags"))
    fob = next(c for c in api("GET", "/cards") if c["uid"] == "04A1B2C3")
    api("PATCH", f"/cards/{fob['id']}", {"max_current": 16, "default_current": 10, "schedule": {"from": "22:00", "to": "06:00"}})
    shoot("cards", "#/people", (TILE[0], 560), tile=True)  # the small line of the card needs the room

    # the start dialog with a card and 10 A, without the warning about the unknown card behind it
    api("DELETE", "/rejected-tags/04C7D8E9")
    def start_dialog(pg):
        pg.get_by_test_id("start").click()
        pg.get_by_test_id("start-card").select_option(label="Anna · Blue fob")
        pg.get_by_test_id("start-current").select_option("10")
    call("GET", args.control + "/plug")
    time.sleep(2)
    shoot("current", "#/", TILE, tile=True, before=start_dialog)
    call("GET", args.control + "/unplug")

    # a running charge that stops after 20 kWh
    call("GET", args.control + "/plug")
    time.sleep(1)
    api("POST", "/charge-points/WB1/start", {"connector": 1, "card_id": fob["id"], "max_current": 16, "ignore_schedule": True, "stop_after_wh": 20000})
    until(session)
    time.sleep(3)
    shoot("stop-after", "#/", TILE, tile=True)
    call("GET", args.control + "/unplug")
    until(lambda: not session())

    # the email as it arrives; it looks the same in light and dark
    raw = next(m["raw"] for m in call("GET", args.smtp + "/messages") if "[Test]" not in m["subject"])
    msg = email.message_from_string(raw, policy=email.policy.default)
    pg = b.new_page(viewport={"width": TILE[0], "height": TILE[1]}, device_scale_factor=2)
    head = "".join(f"<div>{k}: {html.escape(msg[k])}</div>" for k in ("From", "To"))
    pg.set_content(f"""<body style="margin:0;padding:16px;background:#e8eef1;font:14px/1.6 'Liberation Sans',sans-serif">
      <div style="background:#fff;border-radius:10px;padding:20px 24px;height:{TILE[1] - 72}px">
      <div style="border-bottom:1px solid #d6e4ea;padding-bottom:12px;color:#4a6270"><b style="font-size:19px;color:#0b2a36">{html.escape(msg["Subject"])}</b>{head}</div>
      {msg.get_body(("html",)).get_content()}</div></body>""")
    save(pg.screenshot(), "email", LINE["light"])
    b.close()
print("done")
