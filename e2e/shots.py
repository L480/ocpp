"""Sets up fictional demo data and takes the screenshots for the docs.

Start the server (with SMTP pointing at fakesmtp), then fakewallbox with
  -seed 8 -seed-cards 04A1B2C3,04D4E5F6,04778899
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
def live(route):
    r = route.fetch()
    d = r.json()
    for cp in d.get("charge_points", [d]):
        x = cp.get("session")
        if x:
            x["duration_s"], x["energy_wh"] = 47 * 60 + 12, 8240
            x["power_w"] = x.get("power_w") or 10900
            x["amount_cents"] = round(x["energy_wh"] * 2890 / 100000)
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


def shoot(name, path, size, tile=False):
    for scheme in ("light", "dark"):
        ctx = b.new_context(viewport={"width": size[0], "height": size[1]}, color_scheme=scheme, locale="en-GB",
                            timezone_id="Europe/Berlin", device_scale_factor=2)
        pg = ctx.new_page()
        for url in ("**/api/v1/overview", "**/charge/status"):
            pg.route(url, live)
        pg.goto(BASE + "/" + path)
        pg.wait_for_load_state("networkidle")
        if tile:  # only the content, without the bars at the top and bottom
            pg.evaluate("for (const id of ['topbar', 'tabbar']) document.getElementById(id).style.display = 'none'")
        pg.wait_for_timeout(1500)
        save(pg.screenshot(), f"{name}-{scheme}", LINE[scheme])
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
    shoot("hero", "#/", (1280, 860))
    call("GET", args.control + "/unplug")
    until(lambda: not session())
    # the page behind a charging link
    card = api("POST", "/cards/digital", {"person_id": people["Anna"], "label": "Anna's phone"})
    token = api("POST", f"/cards/{card['id']}/link", {})["token"]
    call("GET", args.control + "/plug")
    api("POST", "/charge-points/WB1/start", {"connector": 1, "card_id": card["id"]})
    until(session)
    time.sleep(8)
    shoot("link", "charge/#" + token, (TILE[0], 340))
    call("GET", args.control + "/unplug")
    until(lambda: not session())
    api("PATCH", f"/cards/{card['id']}", {"archived": True})
    shoot("sessions", "#/sessions", TILE, tile=True)
    ben = next(s for s in api("GET", "/statements") if s["person_name"] == "Ben" and s["status"] == "open")
    shoot("statement", f"#/billing/{ben['id']}", TILE, tile=True)
    call("GET", args.control + "/tap?uid=04C7D8E9")  # a card nobody knows yet
    until(lambda: api("GET", "/rejected-tags"))
    shoot("cards", "#/people", TILE, tile=True)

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
