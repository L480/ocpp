"""Browser end-to-end test against a running server and fakewallbox.

python3 e2e.py http://127.0.0.1:18080 --control http://127.0.0.1:18090 [--smtp http://127.0.0.1:2580] [--shots DIR]
"""
import argparse, hashlib, hmac, json, re, sys, threading, time, urllib.error, urllib.request
from http.server import BaseHTTPRequestHandler, HTTPServer
from playwright.sync_api import sync_playwright, expect

ap = argparse.ArgumentParser()
ap.add_argument("base")
ap.add_argument("--control", default="http://127.0.0.1:18090")
ap.add_argument("--smtp", default="", help="fakesmtp HTTP address; email steps are skipped when empty")
ap.add_argument("--shots", default="")
ap.add_argument("--hook-port", type=int, default=18099)
ap.add_argument("--views", default="desktop,phone")
args = ap.parse_args()
BASE = args.base.rstrip("/")
failures = []
CUR = {}
LAST_HOOK_START = [0.0]


def http(method, url, body=None):
    req = urllib.request.Request(url, method=method, data=None if body is None else json.dumps(body).encode(), headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=15) as r:
        t = r.read()
        return json.loads(t) if t else None


def api(method, path, body=None):
    return http(method, BASE + "/api/v1" + path, body)


def hook_call(hook_id, token=None):
    """POST /hooks/start/<id>; returns (status, JSON body)."""
    req = urllib.request.Request(f"{BASE}/hooks/start/{hook_id}", method="POST", data=b"", headers={"Authorization": f"Bearer {token}"} if token else {})
    try:
        with urllib.request.urlopen(req, timeout=15) as r:
            return r.status, json.loads(r.read())
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read())


def wb(path):
    return http("GET", args.control + path)


def until(fn, what, timeout=25):
    end = time.time() + timeout
    last = None
    while time.time() < end:
        try:
            last = fn()
            if last:
                return last
        except Exception as e:  # not there yet
            last = e
        time.sleep(0.25)
    raise AssertionError(f"timeout waiting for {what} (last: {last})")


def step(name):
    def deco(fn):
        def run(*a, **k):
            try:
                fn(*a, **k)
                print("PASS", name, flush=True)
            except Exception as e:
                failures.append(name)
                if args.shots and "pg" in CUR:
                    CUR["pg"].screenshot(path=f"{args.shots}/FAIL-{name.replace(' ', '_').replace(':', '')[:60]}.png", full_page=True)
                line = [f.lineno for f in __import__("traceback").extract_tb(e.__traceback__) if f.filename.endswith("e2e.py")][-1]
                print("FAIL", name, f"(line {line}, in flight: {sorted(CUR.get('inflight', []))}) -", " | ".join(l.strip() for l in str(e).splitlines()[:6])[:700], flush=True)
        return run
    return deco


# ---- local webhook receiver ----
hooks = []


class Hook(BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get("Content-Length", 0))
        hooks.append((dict(self.headers), self.rfile.read(n)))
        self.send_response(204)
        self.end_headers()

    def log_message(self, *a):
        pass


srv = HTTPServer(("127.0.0.1", args.hook_port), Hook)
threading.Thread(target=srv.serve_forever, daemon=True).start()


def today():
    import datetime, zoneinfo
    return datetime.datetime.now(zoneinfo.ZoneInfo("Europe/Berlin")).strftime("%Y-%m-%d")


def sessions_of(uid):
    return api("GET", f"/sessions?card={uid}")


def charge(pg, uid, seconds=4):
    """A full session driven from the charger side: tap, plug in, charge, unplug."""
    wb("/plug?uid=" + uid)
    until(lambda: wb("/state")["charging"], "charging")
    time.sleep(seconds)
    wb("/unplug")
    until(lambda: not wb("/state")["charging"], "stopped")


def ocpp_calls(port, cp, calls):
    """Minimal OCPP-J client (stdlib only): connect as charger `cp`, send the calls in order, return the answers."""
    import base64, os, socket, struct
    s = socket.create_connection(("127.0.0.1", int(port)), timeout=10)
    s.sendall((f"GET /{cp} HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
               f"Sec-WebSocket-Key: {base64.b64encode(os.urandom(16)).decode()}\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: ocpp1.6\r\n\r\n").encode())
    buf = b""
    while b"\r\n\r\n" not in buf:
        buf += s.recv(4096)
    head, buf = buf.split(b"\r\n\r\n", 1)
    assert b" 101 " in head.split(b"\r\n")[0], head

    def need(n):
        nonlocal buf
        while len(buf) < n:
            buf += s.recv(4096)
        out, buf = buf[:n], buf[n:]
        return out

    def send(text):
        data, mask = text.encode(), os.urandom(4)
        ln = bytes([0x80 | len(data)]) if len(data) < 126 else bytes([0x80 | 126]) + struct.pack(">H", len(data))
        s.sendall(b"\x81" + ln + mask + bytes(b ^ mask[i % 4] for i, b in enumerate(data)))

    out = []
    for i, (action, payload) in enumerate(calls):
        send(json.dumps([2, f"e2e{i}", action, payload]))
        while True:
            h = need(2)
            n = h[1] & 0x7F
            if n == 126:
                n = struct.unpack(">H", need(2))[0]
            data = need(n)
            if h[0] & 0x0F == 1:
                m = json.loads(data)
                if m[0] in (3, 4) and m[1] == f"e2e{i}":  # the server's own calls (GetConfiguration …) are not answered here
                    out.append(m)
                    break
    s.close()
    return out


def run(pw, kind, tag, vp):
    ctx = pw.new_context(viewport=vp, locale="en-GB", timezone_id="Europe/Berlin", accept_downloads=True)
    pg = ctx.new_page()
    errors = []
    pg.on("console", lambda m: errors.append(m.text) if m.type == "error" else None)
    pg.on("pageerror", lambda e: errors.append(str(e)))
    pg.on("response", lambda r: errors.append(f"HTTP {r.status} {r.url}") if r.status >= 400 and "/api/" in r.url and r.request.method == "GET" else None)
    pg.set_default_timeout(10000)
    CUR['pg'] = pg
    inflight = CUR['inflight'] = set()
    pg.on("request", lambda r: inflight.add(r.method + " " + r.url))
    for ev in ("requestfinished", "requestfailed"):
        pg.on(ev, lambda r: inflight.discard(r.method + " " + r.url))
    expect.set_options(timeout=10000)
    def go(route):
        url = f"{BASE}/#/{route}"
        pg.reload() if pg.url == url else pg.goto(url)  # the same address again is not a navigation
        pg.wait_for_load_state("networkidle")
    shot = lambda n: args.shots and pg.screenshot(path=f"{args.shots}/{kind}-{n}.png", full_page=True)
    name, uid, uid2 = f"Eve {tag}", f"04E2E{tag}01", f"04E2E{tag}02"

    def selects_layout(a, b):
        """The two selects of a charge: equal columns, stacked on phone widths."""
        if vp["width"] < 640:
            assert abs(a["x"] - b["x"]) < 2 and abs(a["width"] - b["width"]) < 2 and b["y"] > a["y"] + a["height"] - 2, (a, b)
        else:
            assert abs(a["width"] - b["width"]) < 2 and abs(a["y"] - b["y"]) < 2, (a, b)

    def priced(n):
        """The text of an option with its price: 5 kWh (1.72 €)"""
        return re.compile(rf"^{n} kWh \((≈ )?-?\d+\.\d\d €\)$")

    @step(f"{kind}: charger and default price set up")
    def setup():
        go("settings/charger")
        if not api("GET", "/charge-points"):
            pg.get_by_test_id("cp-add").click()
            pg.get_by_test_id("cp-new-id").fill("WB1")
            pg.get_by_test_id("cp-new-name").fill("Garage")
            pg.get_by_test_id("dlg-ok").click()
        until(lambda: api("GET", "/charge-points")[0]["last_seen_at"], "charger connected")
        go("settings/prices")
        if not api("GET", "/prices?scope=default&ref=0"):
            box = pg.get_by_test_id("prices-default")
            box.get_by_test_id("price-input").fill("34,36")
            box.get_by_test_id("price-from").fill("2025-01-01")
            box.get_by_test_id("price-save").click()
            pg.get_by_test_id("dlg-ok").click()  # "price starts in the past" confirmation
            until(lambda: api("GET", "/prices?scope=default&ref=0"), "price saved")
        shot("prices")

    @step(f"{kind}: add person with email, add card")
    def person():
        go("people")
        pg.get_by_test_id("new-person-name").fill(name)
        pg.get_by_test_id("add-person").click()
        card = pg.get_by_test_id(f"person-{name}")
        expect(card).to_be_visible()
        card.get_by_test_id("menu").first.click()
        card.get_by_test_id("add-card").click()
        pg.get_by_test_id("card-label").fill("Blue fob")
        pg.get_by_test_id("dlg-ok").click()  # no number yet: the dialog stays with its input
        expect(pg.get_by_test_id("dlg-error")).to_be_visible()
        expect(pg.get_by_test_id("card-label")).to_have_value("Blue fob")
        pg.get_by_test_id("card-uid").fill(uid)
        pg.get_by_test_id("dlg-ok").click()
        expect(card.get_by_test_id("card-row")).to_have_count(1)
        card.get_by_test_id("menu").first.click()
        card.get_by_test_id("edit-person").click()
        pg.get_by_test_id("pe-email").fill(f"eve{tag}@example.org")
        pg.get_by_test_id("pe-monthly").check()
        pg.get_by_test_id("dlg-ok").click()
        until(lambda: [p for p in api("GET", "/people") if p["name"] == name and p["email"]], "email saved")

    @step(f"{kind}: remote start, live values, stop, session listed")
    def remote():
        wb("/plug")
        until(lambda: wb("/state")["plugged"], "plugged")
        go("")
        pg.get_by_test_id("start").click()
        pg.get_by_test_id("start-card").select_option(label=f"{name} · Blue fob")
        pg.get_by_test_id("dlg-ok").click()
        until(lambda: wb("/state")["charging"], "remote start")
        expect(pg.get_by_test_id("live-kw")).to_be_visible(timeout=15000)
        shot("overview-charging")
        time.sleep(7)  # past the provisional power-loss stop fakewallbox sends after 3 simulated minutes
        pg.get_by_test_id("stop").click()
        if pg.get_by_test_id("dlg-ok").count():
            pg.get_by_test_id("dlg-ok").click()
        until(lambda: not wb("/state")["charging"], "remote stop")
        wb("/unplug")
        r = until(lambda: [s for s in sessions_of(uid)["items"] if s["state"] == "completed"], "completed session")
        assert r[0]["energy_wh"] > 100, r[0]
        go("sessions")
        expect(pg.get_by_test_id("session-row").first).to_be_visible()

    @step(f"{kind}: unknown card is listed, assign it, then it charges")
    def unknown():
        res = wb("/tap?uid=" + uid2)
        assert "result" in res
        go("people")
        row = pg.get_by_test_id("rejected")
        expect(row).to_contain_text(uid2)
        row.get_by_test_id("assign").first.click()
        pg.get_by_test_id("as-person").select_option(label=name)
        pg.get_by_test_id("as-label").fill("Keyring")
        pg.get_by_test_id("dlg-ok").click()
        until(lambda: [c for c in api("GET", "/cards") if c["uid"] == uid2], "card assigned")
        time.sleep(2)  # local list sync
        charge(pg, uid2)
        until(lambda: [s for s in sessions_of(uid2)["items"] if s["state"] == "completed"], "session of the assigned card")

    @step(f"{kind}: blocked card is refused, unblocked works again")
    def block():
        go("people")
        card = pg.get_by_test_id(f"person-{name}")
        row = card.get_by_test_id("card-row").filter(has_text=uid2)
        row.get_by_test_id("menu").click()
        expect(row.get_by_test_id("toggle-card")).to_be_in_viewport(ratio=1)
        pg.keyboard.press("Escape")
        expect(row.get_by_test_id("toggle-card")).to_be_hidden()
        row.get_by_test_id("menu").click()
        row.get_by_test_id("toggle-card").click()
        until(lambda: [c for c in api("GET", "/cards") if c["uid"] == uid2 and c["status"] == "blocked"], "blocked")
        time.sleep(2)
        before = sessions_of(uid2)["totals"]["count"]
        wb("/plug?uid=" + uid2)
        time.sleep(2)
        wb("/unplug")
        assert sessions_of(uid2)["totals"]["count"] == before, "a blocked card started a session"
        go("people")
        row.get_by_test_id("menu").click()
        row.get_by_test_id("toggle-card").click()
        until(lambda: [c for c in api("GET", "/cards") if c["uid"] == uid2 and c["status"] == "active"], "unblocked")

    @step(f"{kind}: price per person changes new sessions only")
    def price():
        pid = [p for p in api("GET", "/people") if p["name"] == name][0]["id"]
        before = sessions_of(uid)["items"]
        old = before[0]
        # The UI only takes whole days and today's earlier sessions are unbilled, so start the price right after the last session through the API.
        # (The fake charger's clock runs ahead of real time, so its own timestamps are used.)
        end = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(__import__("calendar").timegm(time.strptime(old["stopped_at"], "%Y-%m-%dT%H:%M:%SZ")) + 2))
        api("POST", "/prices", {"scope": "person", "ref_id": pid, "price_e4": 2000, "valid_from": end, "label": "Special"})
        go("people")
        card = pg.get_by_test_id(f"person-{name}")
        card.get_by_test_id("menu").first.click()
        card.get_by_test_id("price-person").click()
        expect(pg.get_by_test_id(f"prices-person-{pid}")).to_contain_text("20.00")
        shot("price-dialog")
        pg.get_by_test_id("dlg-cancel").click()
        time.sleep(2)
        charge(pg, uid)
        known = {s["id"] for s in before}
        new = until(lambda: [s for s in sessions_of(uid)["items"] if s["state"] == "completed" and s["id"] not in known], "new session")[0]
        items = sessions_of(uid)["items"]
        assert new["price_e4"] == 2000, new["price_e4"]
        same = [s for s in items if s["id"] == old["id"]][0]
        assert same["price_e4"] == old["price_e4"], f"old session repriced: {old['started_at']} {old['price_e4']} -> {same['price_e4']}, new start {new['started_at']}"
        go(f"sessions/{new['id']}")
        expect(pg.get_by_test_id("d-price")).to_contain_text("20.00")

    @step(f"{kind}: statement create, CSV, paid, cancel")
    def statement():
        go("billing")
        pg.get_by_test_id("new-person").select_option(label=name)
        pg.get_by_test_id("new-end").fill(today())
        pg.get_by_test_id("new-preview-btn").click()
        pg.get_by_test_id("new-create").click()
        expect(pg.get_by_test_id("st-total")).to_be_visible()
        total = pg.get_by_test_id("st-total").inner_text()
        shot("statement")
        with pg.expect_download() as d:
            pg.get_by_test_id("st-csv").click()
        dl = d.value
        assert dl.suggested_filename.startswith("statement_") and dl.suggested_filename.endswith(".csv"), dl.suggested_filename
        data = open(dl.path(), "rb").read()
        assert data.startswith(b"\xef\xbb\xbf"), "BOM missing"
        assert b",Total " not in data and b"Total " in data and total.replace(" €", "").encode() in data, f"CSV lacks the total row or {total}"
        pg.get_by_test_id("st-paid").click()
        expect(pg.get_by_text("paid").first).to_be_visible()
        pg.get_by_test_id("st-unpaid").click()
        pg.get_by_test_id("st-cancel").click()
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("dialog")).to_have_count(0)
        expect(pg.get_by_text("cancelled").first).to_be_visible()
        # the sessions are free again
        assert api("GET", f"/sessions?card={uid}&billed=0")["totals"]["count"] >= 1

    @step(f"{kind}: bank details, QR code and PDF of a statement")
    def payment():
        go("settings/prices")
        pg.get_by_test_id("payment-edit").click()
        pg.get_by_test_id("pay-name").fill("Anna Beispiel")
        pg.get_by_test_id("pay-iban").fill("DE89 3704 0044 0532 0130 01")  # wrong check digits
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("dialog")).to_contain_text("IBAN")
        pg.get_by_test_id("pay-iban").fill("DE89 3704 0044 0532 0130 00")
        pg.get_by_test_id("pay-bic").fill("cobadeffxxx")
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("payment-facts")).to_contain_text("DE89 3704 0044 0532 0130 00")
        shot("payment-card")
        assert api("GET", "/payment")["iban"] == "DE89370400440532013000"
        st = api("POST", "/statements", {"person_id": [p for p in api("GET", "/people") if p["name"] == name][0]["id"], "end_date": today()})
        go(f"billing/{st['id']}")
        expect(pg.get_by_test_id("st-qr")).to_be_visible()
        pg.wait_for_function("(() => { const i = document.querySelector('[data-testid=st-qr]'); return i && i.complete && i.naturalWidth > 0; })()")
        shot("statement-qr")
        svg = urllib.request.urlopen(BASE + f"/api/v1/statements/{st['id']}/payment-qr", timeout=15).read()
        assert svg.startswith(b"<svg ") and b"#000" in svg, svg[:40]
        with pg.expect_download() as d:
            pg.get_by_test_id("st-pdf").click()
        assert d.value.suggested_filename == f"statement-{st['number']}.pdf", d.value.suggested_filename
        assert open(d.value.path(), "rb").read(5) == b"%PDF-"
        pg.get_by_test_id("st-paid").click()
        expect(pg.get_by_test_id("st-qr")).to_have_count(0)
        pg.get_by_test_id("st-unpaid").click()
        expect(pg.get_by_test_id("st-qr")).to_be_visible()
        # for the record only: no bank details on the statement
        go("people")
        card = pg.get_by_test_id(f"person-{name}")
        card.get_by_test_id("menu").first.click()
        card.get_by_test_id("edit-person").click()
        pg.get_by_test_id("pe-record").check()
        shot("person-edit")
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("dialog")).to_have_count(0)
        go(f"billing/{st['id']}")
        expect(pg.get_by_test_id("st-pdf")).to_be_visible()
        expect(pg.get_by_test_id("st-qr")).to_have_count(0)
        api("PATCH", f"/people/{st['person_id']}", {"record_only": False})
        go(f"billing/{st['id']}")
        expect(pg.get_by_test_id("st-qr")).to_be_visible()
        api("POST", f"/statements/{st['id']}/cancel")
        go(f"billing/{st['id']}")
        expect(pg.get_by_test_id("st-qr")).to_have_count(0)
        # everything else in this run goes without bank details
        go("settings/prices")
        pg.get_by_test_id("payment-remove").click()
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("payment-edit")).to_contain_text("Add bank details")
        assert api("GET", "/payment")["iban"] == ""

    @step(f"{kind}: a session past midnight, details on statements")
    def overnight():
        pid = [p for p in api("GET", "/people") if p["name"] == name][0]["id"]
        go("people")
        card = pg.get_by_test_id(f"person-{name}")
        card.get_by_test_id("menu").first.click()
        card.get_by_test_id("edit-person").click()
        pg.get_by_test_id("pe-details").fill("1\n2\n3\n4\n5\n6")
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("dialog")).to_contain_text("5 lines")
        pg.get_by_test_id("pe-details").fill("Employee 4711\nMusterstraße 1, 12345 Musterstadt")
        shot("person-details")
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("dialog")).to_have_count(0)
        st = api("POST", "/statements", {"person_id": pid, "end_date": today()})
        sid = st["items"][0]["session_id"]
        start, stop = "2026-11-12T21:40:00Z", "2026-11-13T05:12:00Z"

        def moved(end):
            def handler(route):
                r = route.fetch()
                d = r.json()
                x = d["items"][0] if "items" in d else d
                x["started_at"], x["stopped_at"] = start, end
                if "meter_values" in d:
                    d["duration_s"] = 27120
                    d["meter_values"] = [{"ts": f"2026-11-{12 + (22 + h) // 24}T{(22 + h) % 24:02}:00:00Z", "power_w": 3600, "energy_wh": 1000 * h} for h in range(7)]
                route.fulfill(response=r, json=d)
            return handler

        def view(end):
            for url in (f"**/api/v1/statements/{st['id']}", f"**/api/v1/sessions/{sid}"):
                pg.unroute(url)
                pg.route(url, moved(end))
        view(stop)
        go(f"billing/{st['id']}")
        expect(pg.get_by_test_id("lines")).to_contain_text(re.compile(r"2026-11-12 \d\d:40 – 2026-11-13 \d\d:12"))
        expect(pg.get_by_test_id("st-details")).to_have_text("Employee 4711\nMusterstraße 1, 12345 Musterstadt")
        box = pg.get_by_test_id("lines").evaluate("t => [t.parentElement.scrollWidth, t.parentElement.clientWidth]")
        assert box[0] <= box[1], f"the lines are wider than the card: {box}"
        shot("statement-overnight")
        go(f"sessions/{sid}")
        expect(pg.get_by_test_id("d-span")).to_have_text(re.compile(r"^2026-11-12 \d\d:40 – 2026-11-13 \d\d:12$"))
        expect(pg.get_by_test_id("power-chart")).to_contain_text(re.compile(r"2026-11-1[23] \d\d:00.*2026-11-13 \d\d:00"))
        sw = pg.evaluate("document.documentElement.scrollWidth")
        assert sw <= vp["width"], f"session: scrollWidth {sw} > {vp['width']}"
        shot("session-overnight")
        view("2026-11-12T22:10:00Z")  # still the same day
        go(f"sessions/{sid}")
        expect(pg.get_by_test_id("d-span")).to_have_text(re.compile(r"^\d\d:40 – \d\d:10$"))
        for url in (f"**/api/v1/statements/{st['id']}", f"**/api/v1/sessions/{sid}"):
            pg.unroute(url)
        api("POST", f"/statements/{st['id']}/cancel")
        api("PATCH", f"/people/{pid}", {"statement_details": ""})

    @step(f"{kind}: sessions CSV download in the browser")
    def sessions_csv():
        go("sessions")
        with pg.expect_download() as d:
            pg.get_by_test_id("csv").click()
        assert d.value.suggested_filename.startswith("sessions_"), d.value.suggested_filename
        assert open(d.value.path(), "rb").read().startswith(b"\xef\xbb\xbf")

    if args.smtp:
        @step(f"{kind}: email text edit, preview, test email arrives")
        def email():
            http("DELETE", args.smtp + "/messages")
            go("settings/email")
            subj = pg.get_by_test_id("tpl-subject")
            subj.fill(f"[{tag}] Charging {{{{ month }}}}")
            expect(pg.get_by_test_id("tpl-preview-subject")).to_contain_text(f"[{tag}] Charging November 2026", timeout=8000)
            pg.get_by_test_id("tpl-body").fill("<p>Hello {{ person.name }}</p>{{ broken")
            expect(pg.get_by_test_id("tpl-error")).not_to_be_empty(timeout=8000)
            pg.get_by_test_id("tpl-body").fill("<p>Hello {{ person.name }}</p><table><tr><td>{{ statement.total|money }}</td></tr></table>")
            expect(pg.get_by_test_id("tpl-error")).to_be_empty(timeout=8000)
            pg.get_by_test_id("tpl-save").click()
            until(lambda: api("GET", "/email/template")["subject"].startswith(f"[{tag}]"), "template saved")
            expect(pg.get_by_test_id("tpl-reset")).to_be_visible()
            pg.wait_for_timeout(800)  # the page redraws after saving
            pg.get_by_test_id("test-to").fill("me@example.org")
            pg.get_by_test_id("test-send").click()
            m = until(lambda: [x for x in http("GET", args.smtp + "/messages") if "[Test]" in x["subject"]], "test email")
            assert m[0]["to"] == ["me@example.org"], m[0]["to"]
            shot("email")

        @step(f"{kind}: test email and saving the schedule keep an edited email text")
        def keep_text():
            go("settings/email")
            pg.get_by_test_id("tpl-subject").fill(f"[{tag}] unsaved subject")
            pg.get_by_test_id("test-to").fill("me@example.org")
            n = len(http("GET", args.smtp + "/messages"))
            pg.get_by_test_id("test-send").click()
            until(lambda: len(http("GET", args.smtp + "/messages")) > n, "test email")
            pg.get_by_test_id("sch-save").click()
            expect(pg.get_by_text("Saved").first).to_be_visible()
            pg.wait_for_timeout(800)
            expect(pg.get_by_test_id("tpl-subject")).to_have_value(f"[{tag}] unsaved subject")
            expect(pg.get_by_test_id("test-to")).to_have_value("me@example.org")

        @step(f"{kind}: schedule saved with next run, BCC, statement emailed to the person")
        def emailing():
            http("DELETE", args.smtp + "/messages")
            go("settings/email")
            pg.get_by_test_id("sch-on").check()
            pg.get_by_test_id("sch-day").select_option("5")
            pg.get_by_test_id("sch-time").fill("09:30")
            pg.get_by_test_id("bcc").fill("audit@example.org")
            pg.get_by_test_id("sch-save").click()
            expect(pg.get_by_test_id("next-run")).to_be_visible()
            pg.get_by_test_id("dry-run").click()
            expect(pg.get_by_test_id("dry")).to_be_visible()
            s = api("GET", "/email/settings")
            assert s["schedule"]["day"] == 5 and s["bcc"] == ["audit@example.org"], s
            st = api("POST", "/statements", {"person_id": [p for p in api("GET", "/people") if p["name"] == name][0]["id"], "end_date": today()})
            go(f"billing/{st['id']}")
            pg.get_by_test_id("st-email").click()
            pg.get_by_test_id("dlg-ok").click()
            m = until(lambda: [x for x in http("GET", args.smtp + "/messages") if "[Test]" not in x["subject"]], "statement email")
            assert sorted(m[0]["to"]) == sorted([f"eve{tag}@example.org", "audit@example.org"]), m[0]["to"]
            assert "audit@example.org" not in m[0]["raw"].lower().split("\n\n")[0], "BCC address in the headers"
            assert f"{st['total_cents'] // 100}.{st['total_cents'] % 100:02d} €".encode() in __import__("quopri").decodestring(m[0]["raw"].encode()), "total not in the email"
            go("billing/email")
            expect(pg.get_by_test_id("log-row").first).to_contain_text("sent")
            api("POST", f"/statements/{st['id']}/cancel")
            api("PUT", "/email/settings", {"schedule": {"enabled": False, "day": 1, "time": "08:00"}, "bcc": []})

        @step(f"{kind}: the statement email carries the PDF and the payment QR code when switched on")
        def attach_pdf():
            http("DELETE", args.smtp + "/messages")
            api("PUT", "/payment", {"name": "Anna Beispiel", "iban": "DE89370400440532013000", "bic": ""})
            go("settings/email")
            pg.get_by_test_id("sch-pdf").check()
            pg.get_by_test_id("sch-qr").check()
            pg.get_by_test_id("sch-save").click()
            until(lambda: (lambda s: s["attach_pdf"] and s["payment_qr"])(api("GET", "/email/settings")), "switches saved")
            expect(pg.frame_locator("[data-testid=tpl-preview]").get_by_alt_text("QR code for the bank transfer")).to_be_visible()  # the preview follows the switch
            assert pg.frame_locator("[data-testid=tpl-preview]").get_by_alt_text("QR code for the bank transfer").evaluate("e => e.complete && e.naturalWidth") > 200, "the image does not load"
            shot("email-payment-qr")
            st = api("POST", "/statements", {"person_id": [p for p in api("GET", "/people") if p["name"] == name][0]["id"], "end_date": today()})
            go(f"billing/{st['id']}")
            pg.get_by_test_id("st-email").click()
            pg.get_by_test_id("dlg-ok").click()
            m = until(lambda: [x for x in http("GET", args.smtp + "/messages") if "[Test]" not in x["subject"]], "statement email with PDF")
            import email as mailpkg, email.policy
            msg = mailpkg.message_from_string(m[0]["raw"], policy=email.policy.default)
            assert msg.get_content_type() == "multipart/mixed", msg.get_content_type()
            parts = [x for x in msg.iter_attachments()]
            assert len(parts) == 1 and parts[0].get_filename() == f"statement-{st['number']}.pdf", [x.get_filename() for x in parts]
            assert parts[0].get_content()[:5] == b"%PDF-", parts[0].get_content()[:5]
            img = [x for x in msg.walk() if x.get_content_type() == "image/png"]
            page = [x for x in msg.walk() if x.get_content_type() == "text/html"][0].get_content()
            assert len(img) == 1 and f'src="cid:{img[0]["Content-ID"].strip("<>")}"' in page and "data:" not in page, page[-900:]
            assert "DE89 3704 0044 0532 0130 00" in page and f"Statement {st['number']}" in page, page[-900:]
            go("billing/email")
            expect(pg.get_by_test_id("log-row").first).to_contain_text("with PDF")
            api("POST", f"/statements/{st['id']}/cancel")
            api("PUT", "/email/settings", {"attach_pdf": False, "payment_qr": False})
            api("PUT", "/payment", {"name": "", "iban": "", "bic": ""})

    @step(f"{kind}: webhook channel receives a signed event")
    def webhook():
        del hooks[:]
        go("settings/notifications")
        pg.get_by_test_id("ch-add").click()
        pg.get_by_test_id("ch-name").fill(f"hook {tag}")
        pg.get_by_test_id("ch-type").select_option("webhook")
        pg.get_by_test_id("ch-url").fill(f"http://127.0.0.1:{args.hook_port}/hook")
        pg.locator("dialog summary", has_text="Events").click()
        pg.get_by_test_id("ev-session.completed").check()
        pg.get_by_test_id("ev-charge_point.free").check()
        expect(pg.get_by_test_id("ev-car.done")).to_be_attached()
        pg.locator("dialog input[type=password]").fill("s3cret")
        pg.get_by_test_id("dlg-ok").click()
        ch = until(lambda: [c for c in api("GET", "/notifications/channels") if c["name"] == f"hook {tag}"], "channel saved")[0]
        assert ch["config"]["secret_set"] and "s3cret" not in json.dumps(ch), ch
        pg.get_by_test_id("channel-row").filter(has_text=f"hook {tag}").get_by_test_id("ch-test").click()
        until(lambda: hooks, "test delivery")
        del hooks[:]
        charge(pg, uid)
        h, body = until(lambda: next((x for x in hooks if json.loads(x[1]).get("person") == name and json.loads(x[1])["type"] == "session.completed"), None), "event delivery", timeout=240)  # completion is announced once the end is stable for 2 minutes
        h = {k.lower(): v for k, v in h.items()}
        ev = json.loads(body)
        assert ev["type"] == "session.completed" and ev["person"] == name and ev["session"]["energy_wh"] > 0, ev
        ts = h["x-plugkeeper-timestamp"]
        sig = "sha256=" + hmac.new(b"s3cret", ts.encode() + b"." + body, hashlib.sha256).hexdigest()
        assert h["x-plugkeeper-signature"] == sig, "bad signature"
        # the charger was available for more than a minute by now: free for the next car, about nobody
        free = json.loads(until(lambda: next((x for x in hooks if json.loads(x[1])["type"] == "charge_point.free"), None), "free event")[1])
        assert free["charge_point"] == "WB1" and not free.get("person") and not free.get("card") and not free.get("session"), free
        assert free["summary"].endswith(" is available again."), free
        go("settings/notifications")
        expect(pg.get_by_test_id("log-row").first).to_contain_text("sent")
        shot("notifications")
        api("DELETE", f"/notifications/channels/{ch['id']}")

    @step(f"{kind}: save and confirm a review separately, refuse a stale page")
    def review():
        cp, tx = f"RV{tag}", 9000 + sum(map(ord, tag)) % 900
        api("POST", "/charge-points", {"id": cp, "name": "Review test"})
        # a stop without a start, sent as a charger would (the browser cannot do this: the charger port refuses a browser Origin)
        r = ocpp_calls(api("GET", "/meta")["ocpp_port"], cp, [
            ("BootNotification", {"chargePointVendor": "x", "chargePointModel": "y"}),
            ("StopTransaction", {"transactionId": tx, "meterStop": 5000, "timestamp": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "idTag": uid})])
        assert r[-1][0] == 3, r
        found = until(lambda: [x for x in api("GET", f"/sessions?charge_point={cp}&review=true")["items"]], "session in review")
        sid = found[0]["id"]
        go(f"sessions/{sid}")
        btn = pg.get_by_test_id("e-confirm")
        expect(btn).to_have_text("Confirm as is")
        pg.get_by_label("Meter start (kWh)").fill("4.000")
        expect(btn).to_have_text("Save and mark as reviewed")
        pg.get_by_label("Meter start (kWh)").fill("")
        expect(btn).to_have_text("Confirm as is")
        # a page that went stale is refused and reloaded
        pg.get_by_label("Meter start (kWh)").fill("4.000")
        d = api("GET", f"/sessions/{sid}")
        api("PATCH", f"/sessions/{sid}", {"version": d["version"], "note": "changed elsewhere"})
        btn.click()
        expect(pg.get_by_text("The session has changed").first).to_be_visible()
        expect(pg.get_by_test_id("e-note")).to_have_value("changed elsewhere")
        errors.clear()  # the browser logged the expected 409
        pg.get_by_label("Meter start (kWh)").fill("4.000")
        pg.get_by_test_id("e-save").click()
        expect(btn).to_have_text("Confirm as is")
        saved = api("GET", f"/sessions/{sid}")
        assert saved["needs_review"] and saved["meter_start_wh"] == 4000, saved
        btn.click()
        x = until(lambda: [y for y in [api("GET", f"/sessions/{sid}")] if not y["needs_review"]], "review closed")[0]
        assert x["energy_wh"] == 1000 and x["meter_start_wh"] == 4000, x

    def fake_session(cp, start_wh, stop_wh, ago_h):
        """A finished session sent as a charger would."""
        t0 = time.time() - ago_h * 3600
        iso = lambda t: time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(t))
        port = api("GET", "/meta")["ocpp_port"]
        r = ocpp_calls(port, cp, [("BootNotification", {"chargePointVendor": "x", "chargePointModel": "y"}),
                                  ("StartTransaction", {"connectorId": 1, "idTag": uid, "meterStart": start_wh, "timestamp": iso(t0)})])
        txid = r[-1][2]["transactionId"]
        ocpp_calls(port, cp, [("BootNotification", {"chargePointVendor": "x", "chargePointModel": "y"}),
                              ("StopTransaction", {"transactionId": txid, "meterStop": stop_wh, "timestamp": iso(t0 + 1800), "idTag": uid})])
        return until(lambda: [x for x in api("GET", f"/sessions?charge_point={cp}")["items"] if x["id"] == txid], "session")[0]["id"]

    @step(f"{kind}: ignore and restore a session, an implausible edit stays open")
    def ignore_restore():
        cp = f"IG{tag}"
        api("POST", "/charge-points", {"id": cp, "name": "Ignore test"})
        a = fake_session(cp, 100000, 105000, 5)
        go(f"sessions/{a}")
        pg.get_by_test_id("e-ignore").click()
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("e-restore")).to_be_visible()
        expect(pg.get_by_test_id("e-save")).to_have_count(0)
        go("sessions?state=ignored")
        expect(pg.get_by_test_id("session-row").filter(has_text="ignored")).not_to_have_count(0)
        go(f"sessions/{a}")
        pg.get_by_test_id("e-restore").click()
        expect(pg.get_by_test_id("e-save")).to_be_visible()
        # a value edit that makes the total implausible is saved, but nothing closes the review
        pg.get_by_label("Meter end (kWh)").fill("400.000")
        pg.get_by_test_id("e-save").click()
        expect(pg.get_by_text("looks implausible").first).to_be_visible()
        x = api("GET", f"/sessions/{a}")
        assert x["needs_review"] and "implausible" in x["review_reasons"] and x["meter_stop_wh"] == 400000, x
        pg.get_by_test_id("e-confirm").click()
        until(lambda: not api("GET", f"/sessions/{a}")["needs_review"], "confirmed")

    @step(f"{kind}: a dialog stays open with its error and its input")
    def dialog_error():
        go("settings/prices")
        pg.get_by_test_id("prices-default").get_by_test_id("price-row").first.get_by_text("Edit").click()
        box = pg.get_by_test_id("dialog").get_by_placeholder("ct/kWh")
        box.fill("not a price")
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("dlg-error")).to_contain_text("Enter the price")
        expect(box).to_have_value("not a price")
        pg.get_by_test_id("dlg-cancel").click()
        expect(pg.get_by_test_id("dialog")).to_have_count(0)

    def open_price(row, item):
        row.get_by_test_id("menu").first.click()
        row.get_by_test_id(item).click()
        d = pg.get_by_test_id("dialog").first
        expect(d).to_be_visible()
        return d

    @step(f"{kind}: a card gets its custom price in a dialog, an empty price ends it again")
    def price_card():
        import re
        go("people")
        person = pg.get_by_test_id(f"person-{name}")
        row = person.get_by_test_id("card-row").first
        cid = [c for c in api("GET", "/cards") if c["uid"] == uid][0]["id"]
        d = open_price(row, "price-card")
        expect(d).to_contain_text(re.compile(r"Currently using the (price of .+|default price) \(\d"))
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("dlg-error")).to_contain_text("Enter the price")
        pg.get_by_test_id("price-input").fill("19,99")
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("dialog")).to_have_count(0)
        expect(row).to_contain_text("custom price 19.99")
        # a start in the past asks first; stepping back keeps the dialog and its input
        open_price(row, "price-card")
        pg.get_by_test_id("price-input").fill("18")
        pg.get_by_test_id("price-from").fill("2025-03-01")
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("dialog")).to_have_count(2)
        pg.get_by_test_id("dlg-cancel").last.click()
        expect(pg.get_by_test_id("dialog")).to_have_count(1)
        expect(pg.get_by_test_id("price-input")).to_have_value("18")
        assert len(api("GET", f"/prices?scope=card&ref={cid}")) == 1
        # empty ends the override
        pg.get_by_test_id("price-input").fill("")
        pg.get_by_test_id("price-from").fill(today())
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("dialog")).to_have_count(0)
        expect(row).not_to_contain_text("custom price")
        # deleting entries redraws the open dialog and the page behind it
        d = open_price(row, "price-card")
        expect(d.get_by_test_id("price-row")).to_have_count(2)
        expect(d).to_contain_text(re.compile(r"Currently using the (price of .+|default price) \(\d"))
        while (n := d.get_by_test_id("price-row").count()):
            d.get_by_test_id("price-row").first.get_by_text("Delete").click()
            pg.get_by_test_id("dlg-ok").last.click()
            expect(d.get_by_test_id("price-row")).to_have_count(n - 1)
        pg.get_by_test_id("dlg-cancel").click()

    @step(f"{kind}: a new price of a person shows on the page and in the dialogs of the cards that inherit it, typed input elsewhere stays")
    def price_inherit():
        pid = [p for p in api("GET", "/people") if p["name"] == name][0]["id"]
        for x in api("GET", f"/prices?scope=person&ref={pid}"):
            api("DELETE", f"/prices/{x['id']}")
        go("people")
        person = pg.get_by_test_id(f"person-{name}")
        pg.get_by_test_id("new-person-name").fill("Unfinished name")  # unfinished, must survive
        open_price(person, "price-person")
        pg.get_by_test_id("price-input").fill("40")
        pg.get_by_test_id("dlg-ok").click()
        expect(person).to_contain_text("40.00 ct/kWh")
        expect(pg.get_by_test_id("new-person-name")).to_have_value("Unfinished name")
        expect(open_price(person.get_by_test_id("card-row").first, "price-card")).to_contain_text(f"Currently using the price of {name} (40.00")
        pg.get_by_test_id("dlg-cancel").click()

    @step(f"{kind}: the currency changes everywhere and converts nothing")
    def currency():
        def change(code, sample):
            go("settings/prices")
            pg.get_by_test_id("currency-change").click()
            pg.get_by_test_id("currency-select").select_option(code)
            shot("currency-dialog")
            pg.get_by_test_id("dlg-ok").click()
            expect(pg.get_by_test_id("currency")).to_contain_text(sample)
        cents = api("GET", "/sessions")["totals"]["amount_cents"]
        change("USD", "$6.33")
        expect(pg.get_by_test_id("prices-default")).to_contain_text("¢/kWh")
        shot("prices-usd")
        pg.reload()
        expect(pg.get_by_test_id("currency")).to_contain_text("$6.33")
        go("sessions")
        expect(pg.locator("#view")).to_contain_text(f"${cents // 100}.{cents % 100:02d}")
        assert "€" not in pg.locator("#view").inner_text()
        change("CHF", "6.33 CHF")
        change("EUR", "6.33 €")
        assert api("GET", "/sessions")["totals"]["amount_cents"] == cents

    @step(f"{kind}: a person who never charged can be deleted with their cards, the others only archived")
    def delete_person():
        go("people")
        pg.get_by_test_id("new-person-name").fill(f"Other {tag}")
        pg.get_by_test_id("add-person").click()
        other = pg.get_by_test_id(f"person-Other {tag}")
        other.get_by_test_id("menu").first.click()
        other.get_by_test_id("add-card").click()
        pg.get_by_test_id("card-digital").check()
        expect(pg.get_by_test_id("card-uid")).to_be_hidden()
        pg.get_by_test_id("dlg-ok").click()
        expect(other.get_by_test_id("card-row")).to_have_count(1)
        shot("people")
        other.get_by_test_id("menu").first.click()
        other.get_by_test_id("delete-person").click()
        pg.get_by_test_id("dlg-ok").click()
        expect(other).to_have_count(0)
        assert not [c for c in api("GET", "/cards?archived=1") if c["person_name"] == f"Other {tag}"]
        person = pg.get_by_test_id(f"person-{name}")
        expect(person.get_by_test_id("archive-person")).to_have_count(1)
        expect(person.get_by_test_id("delete-person")).to_have_count(0)

    @step(f"{kind}: a cleared field drops its correction, a required one is refused, a note saves during a review")
    def clear_and_save():
        cp = f"CL{tag}"
        api("POST", "/charge-points", {"id": cp, "name": "Clear test"})
        a = fake_session(cp, 300000, 305000, 3)
        go(f"sessions/{a}")
        pg.get_by_label("Meter end (kWh)").fill("304.000")
        pg.get_by_test_id("e-save").click()
        expect(pg.get_by_test_id("d-reported-meter_stop_wh")).to_contain_text("305.000")
        pg.get_by_label("Meter end (kWh)").fill("")  # the correction goes, the reported value is back
        pg.get_by_test_id("e-save").click()
        expect(pg.get_by_test_id("d-reported-meter_stop_wh")).to_have_count(0)
        assert api("GET", f"/sessions/{a}")["meter_stop_wh"] == 305000
        pg.get_by_label("Meter start (kWh)").fill("")  # nothing to drop: refused without a request
        pg.get_by_test_id("e-save").click()
        expect(pg.get_by_text("are required").first).to_be_visible()
        assert api("GET", f"/sessions/{a}")["meter_start_wh"] == 300000
        # a review that stays open still lets person and note be saved
        go(f"sessions/{a}")
        pg.get_by_label("Meter end (kWh)").fill("600.000")
        pg.get_by_test_id("e-save").click()
        expect(pg.get_by_text("looks implausible").first).to_be_visible()
        pg.get_by_test_id("e-note").fill("checked later")
        pg.get_by_test_id("e-save").click()
        until(lambda: api("GET", f"/sessions/{a}")["note"] == "checked later", "note saved")
        x = api("GET", f"/sessions/{a}")
        assert x["needs_review"], x
        expect(pg.get_by_test_id("e-confirm")).to_be_visible()

    @step(f"{kind}: reported values are shown next to a correction and one button takes them back")
    def use_reported():
        cp = f"UR{tag}"
        api("POST", "/charge-points", {"id": cp, "name": "Reported test"})
        a = fake_session(cp, 200000, 205000, 4)
        go(f"sessions/{a}")
        pg.get_by_label("Meter end (kWh)").fill("204.000")
        pg.get_by_test_id("e-save").click()
        expect(pg.get_by_test_id("d-reported-meter_stop_wh")).to_contain_text("205.000")
        pg.get_by_test_id("e-note").fill("Unsaved note")
        pg.get_by_test_id("e-reported").click()
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("d-reported-meter_stop_wh")).to_have_count(0)
        expect(pg.get_by_test_id("e-note")).to_have_value("Unsaved note")
        assert api("GET", f"/sessions/{a}")["note"] == "", "the note was saved"
        x = api("GET", f"/sessions/{a}")
        assert x["meter_stop_wh"] == 205000 and not x["reported"], x

    @step(f"{kind}: start hook starts a charge once, every refusal is answered, the token is shown once")
    def start_hook():
        import re
        cards = {c["uid"]: c["id"] for c in api("GET", "/cards")}
        server_status = lambda: (api("GET", "/charge-points")[0]["connectors"] or [{}])[0].get("status")
        made = []
        time.sleep(max(0, 61 - (time.time() - LAST_HOOK_START[0])))  # an earlier start is remembered for 60 s
        try:
            go("settings/charger")
            pg.get_by_test_id("hooks-WB1").get_by_test_id("hook-add").click()
            pg.get_by_test_id("hook-name").fill(f"Car {tag}")
            pg.get_by_test_id("hook-card").select_option(label=f"{name} · Blue fob")
            pg.get_by_test_id("dlg-ok").click()
            curl = pg.get_by_test_id("hook-secret")
            expect(curl).to_contain_text("/hooks/start/")
            m = re.search(r"Bearer (\S+)' \S+/hooks/start/(\d+)", curl.inner_text())
            token, hid = m.group(1), int(m.group(2))
            made.append(hid)
            assert token not in json.dumps(api("GET", "/start-hooks")), "token in the hook list"
            sw = pg.evaluate("document.documentElement.scrollWidth")
            assert sw <= vp["width"], f"token dialog: scrollWidth {sw} > {vp['width']}"
            shot("start-hook-token")
            pg.get_by_test_id("hook-copy").click()
            expect(pg.get_by_text(re.compile("Copied|Press Ctrl\\+C to copy")).first).to_be_visible()
            pg.get_by_test_id("dlg-ok").click()
            expect(pg.get_by_test_id("dialog")).to_have_count(0)
            row = pg.get_by_test_id("hooks-WB1").get_by_test_id("hook-row").filter(has_text=f"Car {tag}")
            expect(row).to_contain_text("never called")
            other = api("POST", "/start-hooks", {"name": f"Bike {tag}", "charge_point": "WB1", "card_id": cards[uid2]})
            made.append(other["id"])

            # unauthenticated calls look the same
            bodies = {json.dumps(hook_call(i, t)) for i, t in [(hid, "wrong"), (hid, None), (999999, token)]}
            assert bodies == {'[401, {"result": "unauthorized"}]'}, bodies

            # a car without a card; the charger refuses the command
            wb("/plug")
            until(lambda: server_status() == "Preparing", "Preparing on the server")
            wb("/refuse-start?on=1")
            assert hook_call(hid, token) == (409, {"result": "rejected"})
            wb("/refuse-start?on=0")
            assert not wb("/state")["charging"]
            # a blocked card
            api("PATCH", f"/cards/{cards[uid]}", {"status": "blocked"})
            assert hook_call(hid, token) == (409, {"result": "card_refused"})
            api("PATCH", f"/cards/{cards[uid]}", {"status": "active"})
            # offline, and nothing starts after the charger is back
            wb("/offline")
            until(lambda: not api("GET", "/charge-points")[0]["online"], "charger offline")
            assert hook_call(hid, token) == (503, {"result": "offline"})
            wb("/online")
            until(lambda: api("GET", "/charge-points")[0]["online"], "charger online")
            time.sleep(3)
            assert not wb("/state")["charging"], "a refused call started a charge later"
            # a finished session with the cable still in is not started again
            until(lambda: server_status() == "Preparing", "Preparing again")
            api("POST", "/charge-points/WB1/start", {"connector": 1, "card_id": cards[uid]})
            until(lambda: wb("/state")["charging"], "start from the UI")
            time.sleep(7)  # past the provisional power-loss stop
            sid = until(lambda: [x for x in sessions_of(uid)["items"] if x["state"] == "active"], "running session")[0]["id"]
            api("POST", "/charge-points/WB1/stop", {"session_id": sid})
            until(lambda: not wb("/state")["charging"], "stopped")
            until(lambda: server_status() == "Finishing" and not [x for x in sessions_of(uid)["items"] if x["state"] == "active"], "Finishing and the session closed")
            got = hook_call(hid, token)
            assert got == (409, {"result": "not_plugged_in"}), got

            # plug in again, this time the charger does not report the car: the hook starts it once
            wb("/unplug")
            until(lambda: server_status() == "Available", "Available after the car left")
            wb("/plug?quiet=1")
            time.sleep(1)
            assert server_status() == "Available" and wb("/state")["plugged"]
            known = {x["id"] for x in sessions_of(uid)["items"]}
            assert hook_call(hid, token) == (200, {"result": "started"})
            LAST_HOOK_START[0] = time.time()
            x = until(lambda: [y for y in sessions_of(uid)["items"] if y["id"] not in known and y["state"] == "active"], "session of the hook")[0]
            assert x["card_label"] == "Blue fob" and x["person_name"] == name, x
            assert hook_call(hid, token) == (200, {"result": "already_started"})
            other_token = api("POST", f"/start-hooks/{other['id']}/rotate")["token"]
            assert hook_call(other["id"], other_token) == (409, {"result": "busy"})
            assert len([y for y in sessions_of(uid)["items"] if y["id"] not in known]) == 1
            time.sleep(7)
            api("POST", "/charge-points/WB1/stop", {"session_id": x["id"]})
            until(lambda: not wb("/state")["charging"], "stopped by the test")

            # the row shows the last result; a reload shows no token
            go("settings/charger")
            expect(pg.get_by_test_id("hooks-WB1").get_by_test_id("hook-row").filter(has_text=f"Car {tag}")).to_contain_text("already started")
            expect(pg.get_by_test_id("hooks-WB1").get_by_test_id("hook-row").filter(has_text=f"Bike {tag}")).to_contain_text("busy")
            sw = pg.evaluate("document.documentElement.scrollWidth")
            assert sw <= vp["width"], f"hook rows: scrollWidth {sw} > {vp['width']}"
            assert token not in pg.content() and other_token not in pg.content(), "token on the page"
            shot("start-hook")
            # a new token replaces the old one at once
            pg.get_by_test_id("hooks-WB1").get_by_test_id("hook-row").filter(has_text=f"Car {tag}").get_by_test_id("hook-rotate").click()
            pg.get_by_test_id("dlg-ok").click()
            new = re.search(r"Bearer (\S+)'", pg.get_by_test_id("hook-secret").inner_text()).group(1)
            pg.get_by_test_id("dlg-ok").click()
            assert new != token and hook_call(hid, token)[0] == 401
        finally:
            wb("/refuse-start?on=0")
            wb("/online")
            wb("/unplug")
            for i in made:
                try:
                    api("DELETE", f"/start-hooks/{i}")
                except Exception:
                    pass

    @step(f"{kind}: charging link: start and stop one's own charge, nothing else, replace and remove the link")
    def charging_link():
        import re
        time.sleep(max(0, 31 - (time.time() - LAST_HOOK_START[0])))  # no start by a link within 30 s of the last one
        pid = [p for p in api("GET", "/people") if p["name"] == name][0]["id"]
        dig = api("POST", "/cards/digital", {"person_id": pid, "label": f"Phone {tag}"})
        go("people")
        row = pg.get_by_test_id(f"person-{name}").get_by_test_id("card-row").filter(has_text=dig["uid"])
        fob = pg.get_by_test_id(f"person-{name}").get_by_test_id("card-row").filter(has_text=uid)
        fob.get_by_test_id("menu").click()
        expect(fob.get_by_test_id("toggle-card")).to_be_visible()
        expect(fob.get_by_test_id("link-create")).to_have_count(0)  # only digital cards can have one
        pg.keyboard.press("Escape")

        def new_link():
            row.get_by_test_id("menu").click()
            row.get_by_test_id("link-create").click()
            pg.get_by_test_id("dlg-ok").click()
            url = pg.get_by_test_id("link-secret").inner_text().strip()
            assert re.fullmatch(re.escape(BASE) + r"/charge/#[\w-]{43}", url), url
            sw = pg.evaluate("document.documentElement.scrollWidth")
            assert sw <= vp["width"], f"link dialog: scrollWidth {sw} > {vp['width']}"
            shot("charging-link-dialog")
            pg.get_by_test_id("dlg-ok").click()
            expect(row).to_contain_text("not used yet")
            return url
        url = new_link()
        shot("charging-link-card")

        # somebody else's browser: no cookies, no history
        octx = pw.new_context(viewport=vp, locale="en-GB", timezone_id="Europe/Berlin")
        o = octx.new_page()
        seen, oerr = [], []
        o.on("request", lambda q: seen.append(q))
        o.on("console", lambda m: oerr.append(m.text) if m.type == "error" else None)
        o.on("pageerror", lambda e: oerr.append(str(e)))
        oshot = lambda n: args.shots and o.screenshot(path=f"{args.shots}/{kind}-link-{n}.png", full_page=True)
        try:
            wb("/unplug")
            o.goto(url)
            expect(o.get_by_test_id("start")).to_be_visible()
            expect(o.get_by_test_id("charge")).to_contain_text("Ready to charge")
            expect(o.get_by_test_id("who")).to_have_text(f"{name} · Phone {tag}")
            # the price is there before the start, the rest of the choices only on request
            expect(o.get_by_test_id("price")).to_have_text(re.compile(r"^\d+\.\d\d ct/kWh( right now)?$"))
            expect(o.get_by_test_id("advanced")).to_contain_text("Advanced settings")
            expect(o.get_by_test_id("pick-current")).to_be_hidden()
            expect(o.get_by_test_id("pick-stop-after")).to_be_hidden()
            expect(o.get_by_test_id("advanced-chosen")).to_have_text("")
            oshot("idle")
            wb("/plug")
            expect(o.get_by_test_id("charge")).to_contain_text("Car plugged in")
            expect(o.get_by_test_id("who")).to_have_text(f"{name} · Phone {tag}")
            held = []  # the start is held back until both are checked, or a quick charger is faster
            o.route("**/charge/start", lambda r: held.append(r))
            o.get_by_test_id("start").click()
            expect(o.get_by_test_id("start")).to_be_disabled()
            expect(o.get_by_test_id("charge").locator(".chip")).to_have_count(0)
            for _ in range(50):
                if held: break
                o.wait_for_timeout(100)
            held[0].continue_()
            o.unroute("**/charge/start")
            expect(o.get_by_test_id("live-kwh")).to_be_visible(timeout=15000)
            x = until(lambda: [y for y in sessions_of(dig["uid"])["items"] if y["state"] == "active"], "session of the link")[0]
            assert x["person_name"] == name, x
            time.sleep(7)  # past the provisional power-loss stop
            expect(o.get_by_test_id("cost")).to_have_text(re.compile(r"^\d+\.\d\d €$"))
            expect(o.get_by_test_id("price")).to_have_count(0)
            expect(o.get_by_test_id("stop-after")).to_be_hidden()
            expect(o.get_by_test_id("charge")).to_contain_text(f"{name} · Phone {tag}")
            oshot("charging")
            sw = o.evaluate("document.documentElement.scrollWidth")
            assert sw <= vp["width"], f"link page: scrollWidth {sw} > {vp['width']}"
            o.get_by_test_id("stop").click()
            until(lambda: not wb("/state")["charging"], "stopped by the link")
            expect(o.get_by_test_id("start")).to_be_visible(timeout=15000)
            # the cost stays until the car is unplugged
            expect(o.get_by_test_id("ended")).to_contain_text("finished after")
            expect(o.get_by_test_id("charge").locator(".chip")).to_have_text("finished")
            expect(o.get_by_test_id("cost")).to_have_text(re.compile(r"^\d+\.\d\d €$"))
            oshot("ended")
            wb("/unplug")
            expect(o.get_by_test_id("charge")).to_contain_text("Ready to charge", timeout=15000)
            expect(o.get_by_test_id("cost")).to_have_count(0)

            # the other card charges: the link only says so and cannot stop it
            wb("/unplug")
            wb("/plug?uid=" + uid)
            until(lambda: wb("/state")["charging"], "charge with the other card")
            expect(o.get_by_test_id("charge")).to_contain_text("In use", timeout=15000)
            expect(o.get_by_test_id("stop")).to_have_count(0)
            assert "Blue fob" not in o.content() and name not in o.content(), "the link tells who charges"
            oshot("busy")
            time.sleep(7)
            wb("/unplug")

            # nothing but the page and its three calls, and the token never in an address
            origin, token = url.split("/charge/#")
            paths = {q.url.replace(origin, "") for q in seen}
            assert all(p.startswith("/charge/") for p in paths), paths
            assert not [q.url for q in seen if token in q.url.split("#")[0]], "token in an address"
            assert all(token not in (q.headers.get("referer") or "") for q in seen), "token in a referrer"
            assert not oerr, oerr

            # a new link replaces the old one at once, removing it ends that one too
            go("people")
            expect(row).to_contain_text("last used")
            url2 = new_link()
            expect(o.get_by_test_id("invalid")).to_be_visible(timeout=15000)
            oshot("invalid")
            o.goto(url2)
            expect(o.get_by_test_id("charge")).to_be_visible()
            # a late 401 of the old link must not end the new one that was opened in the same tab
            old = url.split("#")[1]
            o.route("**/charge/status", lambda r: (time.sleep(1), r.continue_()) if old in (r.request.headers.get("authorization") or "") else r.continue_())
            o.evaluate("""([a, b]) => { location.hash = a; setTimeout(() => { location.hash = b; }, 100); }""", [old, url2.split("#")[1]])
            o.wait_for_timeout(2500)
            expect(o.get_by_test_id("charge")).to_be_visible()
            row.get_by_test_id("menu").click()
            row.get_by_test_id("link-remove").click()
            pg.get_by_test_id("dlg-ok").click()
            expect(row).not_to_contain_text("charging link,")
            expect(o.get_by_test_id("invalid")).to_be_visible(timeout=15000)
        finally:
            octx.close()
            wb("/unplug")

    import datetime, zoneinfo
    began = datetime.datetime.now(zoneinfo.ZoneInfo("Europe/Berlin"))  # once, so that a new minute does not change what is expected

    def berlin(hours):
        return (began + datetime.timedelta(hours=hours)).strftime("%H:%M")

    @step(f"{kind}: the current is chosen on a card, at the start, while charging and behind a link")
    def current():
        import re
        fob = lambda: pg.get_by_test_id(f"person-{name}").get_by_test_id("card-row").filter(has_text=uid)
        card_id = [c for c in api("GET", "/cards") if c["uid"] == uid][0]["id"]
        wb("/unplug")
        # current and voltage per phase come with the recommended reading list; the test charger sends what it is told to
        api("PUT", "/charge-points/WB1/config", {"key": "MeterValuesSampledData", "value": "Energy.Active.Import.Register,Power.Active.Import,Current.Import,Voltage"})
        # the card dialog: default, maximum and no schedule
        go("people")
        fob().get_by_test_id("menu").click()
        fob().get_by_test_id("current-card").click()
        expect(pg.get_by_test_id("dialog")).to_contain_text("Current and schedule")
        expect(pg.get_by_test_id("dialog")).to_contain_text("The card can never draw more, not even through its charging link.")
        pg.get_by_test_id("cc-max").select_option("16")
        pg.get_by_test_id("cc-default").select_option("10")
        pg.get_by_test_id("cc-from").fill("22:00")
        pg.get_by_test_id("dlg-ok").click()  # only one time set
        expect(pg.get_by_test_id("dlg-error")).to_contain_text("Set both times")
        pg.get_by_test_id("cc-from").fill("")
        sw = pg.evaluate("document.documentElement.scrollWidth")
        assert sw <= vp["width"], f"card dialog: scrollWidth {sw} > {vp['width']}"
        shot("card-current-dialog")
        pg.get_by_test_id("dlg-ok").click()
        expect(fob()).to_contain_text("10 A, at most 16 A")
        c = [c for c in api("GET", "/cards") if c["uid"] == uid][0]
        assert (c["max_current"], c["default_current"], c["schedule"]) == (16, 10, None), c
        # a charger maximum below the card's is the lower limit
        go("settings/charger")
        box = pg.get_by_test_id("charger-WB1")
        box.get_by_test_id("menu").first.click()
        box.get_by_test_id("cp-edit").click()
        pg.get_by_test_id("cp-max").fill("12")
        pg.get_by_test_id("dlg-ok").click()
        until(lambda: api("GET", "/charge-points")[0]["max_current"] == 12, "charger maximum saved")

        # start with a choice
        wb("/plug")
        until(lambda: wb("/state")["plugged"], "plugged")
        go("")
        pg.get_by_test_id("start").click()
        pg.get_by_test_id("start-card").select_option(label=f"{name} · Blue fob")
        expect(pg.get_by_test_id("start-current")).to_have_value("")
        expect(pg.get_by_test_id("start-current").locator("option").first).to_have_text("Default (10 A)")
        expect(pg.get_by_test_id("start-current").locator("option").nth(1)).to_have_text("12 A")  # the charger's maximum is below the card's
        expect(pg.get_by_test_id("start-now")).to_be_hidden()  # no schedule
        pg.get_by_test_id("start-current").select_option("8")
        shot("start-current-dialog")
        pg.get_by_test_id("dlg-ok").click()
        until(lambda: wb("/state")["charging"], "start with a current")
        until(lambda: wb("/state")["limit_a"] == 8, "profile of 8 A")
        expect(pg.get_by_test_id("live-kw")).to_be_visible(timeout=15000)
        expect(pg.get_by_test_id("current")).to_have_value("8", timeout=15000)
        # change it while the car charges
        pg.get_by_test_id("current").select_option("")
        until(lambda: wb("/state")["limit_a"] == 10, "back to the default")
        expect(pg.get_by_test_id("current")).to_have_value("")
        pg.get_by_test_id("current").select_option("11")
        until(lambda: wb("/state")["limit_a"] == 11, "11 A")
        expect(pg.get_by_test_id("current")).not_to_be_focused()
        sw = pg.evaluate("document.documentElement.scrollWidth")
        assert sw <= vp["width"], f"overview: scrollWidth {sw} > {vp['width']}"
        shot("overview-current")
        # the phases show up in the session
        time.sleep(4)
        pg.get_by_role("link", name="Details").click()
        expect(pg.get_by_test_id("phases")).to_be_visible(timeout=15000)
        expect(pg.get_by_test_id("phase-L1")).to_contain_text(re.compile(r"\d+\.\d A · 2\d\d V"))
        expect(pg.get_by_test_id("d-current")).to_have_text("11 A")
        shot("session-phases")
        go("")
        pg.get_by_test_id("stop").click()
        until(lambda: not wb("/state")["charging"], "stop")
        wb("/unplug")
        done = [x for x in sessions_of(uid)["items"] if x["state"] == "completed"][0]
        pg.goto(f"{BASE}/#/sessions/{done['id']}")
        expect(pg.get_by_test_id("phase-L1")).to_contain_text("up to")
        expect(pg.get_by_test_id("d-current")).to_have_count(0)
        shot("session-phases-finished")

        # a schedule that is closed now: the charge waits, "Charge now" lets it go
        api("PATCH", f"/charge-points/WB1", {"max_current": None})
        api("PATCH", f"/cards/{card_id}", {"schedule": {"from": berlin(1), "to": berlin(2)}})
        wb("/plug")
        until(lambda: wb("/state")["plugged"], "plugged")
        go("")
        pg.get_by_test_id("start").click()
        pg.get_by_test_id("start-card").select_option(label=f"{name} · Blue fob")
        expect(pg.get_by_test_id("start-now")).to_be_visible()
        expect(pg.get_by_test_id("dialog")).to_contain_text(f"Charge now, ignore the schedule ({berlin(1)} to {berlin(2)})")
        shot("start-schedule-dialog")
        pg.get_by_test_id("dlg-ok").click()
        until(lambda: wb("/state")["charging"], "start outside the schedule")
        until(lambda: wb("/state")["limit_a"] == 0, "waiting for the schedule")
        expect(pg.get_by_test_id("paused")).to_contain_text(f"Paused until {berlin(1)}", timeout=15000)
        expect(pg.get_by_test_id("cp-WB1").locator(".chip")).to_have_text("Waiting")
        shot("overview-paused")
        pg.get_by_test_id("charge-now").click()
        until(lambda: wb("/state")["limit_a"] == 10, "charge now")
        expect(pg.get_by_test_id("current")).to_have_value("", timeout=15000)
        pg.get_by_test_id("stop").click()
        until(lambda: not wb("/state")["charging"], "stop")
        wb("/unplug")
        # a card that always follows its schedule has no "Charge now"
        go("people")
        fob().get_by_test_id("menu").click()
        fob().get_by_test_id("current-card").click()
        pg.get_by_test_id("cc-enforced").check()
        shot("card-schedule-enforced")
        pg.get_by_test_id("dlg-ok").click()
        expect(fob()).to_contain_text(f"only {berlin(1)} to {berlin(2)}")
        wb("/plug")
        until(lambda: wb("/state")["plugged"], "plugged")
        go("")
        pg.get_by_test_id("start").click()
        pg.get_by_test_id("start-card").select_option(label=f"{name} · Blue fob")
        expect(pg.get_by_test_id("start-now")).to_be_hidden()
        pg.get_by_test_id("dlg-ok").click()
        until(lambda: wb("/state")["limit_a"] == 0, "waiting for the enforced schedule")
        expect(pg.get_by_test_id("paused")).to_contain_text(f"Paused until {berlin(1)}", timeout=15000)
        expect(pg.get_by_test_id("charge-now")).to_have_count(0)
        try:
            api("POST", "/charge-points/WB1/current", {"ignore_schedule": True})
            raise AssertionError("skipped an enforced schedule")
        except AssertionError:
            raise
        except Exception as e:
            assert "400" in str(e), e
        pg.get_by_test_id("stop").click()
        until(lambda: not wb("/state")["charging"], "stop")
        wb("/unplug")
        api("PATCH", f"/cards/{card_id}", {"schedule": None, "max_current": None, "default_current": None})

        # behind a link: choose a current before the start, change it afterwards
        time.sleep(max(0, 31 - (time.time() - LAST_HOOK_START[0])))
        pid = [p for p in api("GET", "/people") if p["name"] == name][0]["id"]
        dig = api("POST", "/cards/digital", {"person_id": pid, "label": f"Link {tag}"})
        api("PATCH", f"/cards/{dig['id']}", {"max_current": 16, "schedule": {"from": berlin(1), "to": berlin(2)}})
        link = api("POST", f"/cards/{dig['id']}/link", {"charge_point": "WB1"})
        octx = pw.new_context(viewport=vp, locale="en-GB", timezone_id="Europe/Berlin")
        o = octx.new_page()
        oshot = lambda n: args.shots and o.screenshot(path=f"{args.shots}/{kind}-link-{n}.png", full_page=True)
        try:
            wb("/plug")
            until(lambda: wb("/state")["plugged"], "plugged")
            o.goto(f"{BASE}/charge/#{link['token']}")
            expect(o.get_by_test_id("schedule")).to_have_text(f"Scheduled from {berlin(1)} to {berlin(2)}")
            expect(o.get_by_test_id("start")).to_have_text(f"Start at {berlin(1)}")  # the server's time zone, not UTC
            expect(o.get_by_test_id("pick-current").locator("option").first).to_have_text("Default (16 A)")
            o.get_by_test_id("advanced").locator("summary").click()
            o.get_by_test_id("pick-current").select_option("12")
            o.wait_for_timeout(6000)  # the choice survives the refresh of the page
            expect(o.get_by_test_id("pick-current")).to_have_value("12")
            expect(o.get_by_test_id("pick-current")).to_be_visible()  # and so does the open section
            oshot("schedule")
            sw = o.evaluate("document.documentElement.scrollWidth")
            assert sw <= vp["width"], f"link page: scrollWidth {sw} > {vp['width']}"
            o.get_by_test_id("start-now").click()
            LAST_HOOK_START[0] = time.time()
            until(lambda: wb("/state")["limit_a"] == 12, "link start with 12 A")
            expect(o.get_by_test_id("live-kwh")).to_be_visible(timeout=15000)
            expect(o.get_by_test_id("current")).to_have_value("12")
            expect(o.get_by_test_id("current")).to_be_hidden()
            expect(o.get_by_test_id("advanced-chosen")).to_have_text("12 A")
            o.get_by_test_id("advanced").locator("summary").click()
            expect(o.get_by_test_id("current").locator("option[value='0']")).to_have_count(0)  # a link cannot pause
            time.sleep(3.5)  # the link allows one command per 3 s
            o.get_by_test_id("current").select_option("9")
            until(lambda: wb("/state")["limit_a"] == 9, "link change to 9 A")
            expect(o.get_by_test_id("current")).not_to_be_focused()
            oshot("current")
            sw = o.evaluate("document.documentElement.scrollWidth")
            assert sw <= vp["width"], f"link page running: scrollWidth {sw} > {vp['width']}"
            time.sleep(7)
            o.get_by_test_id("stop").click()
            until(lambda: not wb("/state")["charging"], "stopped by the link")
        finally:
            octx.close()
            wb("/unplug")
            api("DELETE", f"/cards/{dig['id']}/link")

    def toast_has(text):
        expect(pg.locator(".toast").filter(has_text=text).first).to_be_visible()

    @step(f"{kind}: stop after is chosen at the start and changed while charging, a limit the charger does not keep shows a note")
    def stop_after():
        card = [c for c in api("GET", "/cards") if c["uid"] == uid][0]
        api("PATCH", f"/cards/{card['id']}", {"max_current": 10})
        wb("/ignore-profile?on=1")  # the charger accepts the 10 A and keeps charging at 32 A
        wb("/plug")
        until(lambda: wb("/state")["plugged"], "plugged")
        go("")
        pg.get_by_test_id("start").click()
        pg.get_by_test_id("start-card").select_option(label=f"{name} · Blue fob")
        sel = pg.get_by_test_id("start-stop-after")
        expect(sel.locator("option")).to_have_count(21)
        expect(sel.locator("option").first).to_have_text("No limit")
        expect(sel.locator("option").nth(1)).to_have_text(priced(5))  # the price of the whole charge, exact without a dynamic price
        expect(sel.locator("option").last).to_have_text(priced(100))
        expect(sel.locator("option").nth(1)).not_to_contain_text("≈")
        selects_layout(pg.get_by_test_id("start-current").bounding_box(), sel.bounding_box())
        sel.select_option("20000")
        sw = pg.evaluate("document.documentElement.scrollWidth")
        assert sw <= vp["width"], f"start dialog: scrollWidth {sw} > {vp['width']}"
        shot("start-stop-after-dialog")
        pg.get_by_test_id("dlg-ok").click()
        until(lambda: wb("/state")["charging"], "start with stop after")
        until(lambda: (api("GET", "/charge-points")[0]["session"] or {}).get("stop_after_wh") == 20000, "stop after stored")
        expect(pg.get_by_test_id("stop-after")).to_have_value("20000", timeout=15000)
        selects_layout(pg.get_by_test_id("current").bounding_box(), pg.get_by_test_id("stop-after").bounding_box())
        expect(pg.get_by_test_id("stop-after").locator("option").nth(1)).to_contain_text(" kWh (", timeout=15000)  # the price list follows the running charge
        sw = pg.evaluate("document.documentElement.scrollWidth")
        assert sw <= vp["width"], f"overview: scrollWidth {sw} > {vp['width']}"
        shot("overview-stop-after")
        # the profile is accepted, but the charger reports more: first asked again, then a note
        expect(pg.get_by_test_id("current-note")).to_have_text("The charger accepted 10 A but reports 32 A.", timeout=60000)
        shot("overview-mismatch")
        wb("/ignore-profile?on=0")
        # change it while it charges: only values above what is charged are offered
        pg.get_by_test_id("stop-after").select_option("10000")
        until(lambda: (api("GET", "/charge-points")[0]["session"] or {}).get("stop_after_wh") == 10000, "stop after changed")
        expect(pg.get_by_test_id("stop-after")).not_to_be_focused()
        assert wb("/state")["charging"]
        until(lambda: not wb("/state")["charging"], "stopped by the energy", timeout=120)
        wb("/unplug")
        done = [x for x in sessions_of(uid)["items"] if x["state"] == "completed"][0]
        assert 10000 <= done["energy_wh"] < 13000, done["energy_wh"]
        assert done["stop_reason"] == "Remote", done["stop_reason"]
        pg.goto(f"{BASE}/#/sessions/{done['id']}")
        expect(pg.get_by_test_id("d-stop-after")).to_have_text("10.00 kWh", timeout=15000)
        shot("session-stop-after")
        api("PATCH", f"/cards/{card['id']}", {"max_current": None})

    @step(f"{kind}: stop after on the page behind a charging link")
    def stop_after_link():
        time.sleep(max(0, 31 - (time.time() - LAST_HOOK_START[0])))
        pid = [p for p in api("GET", "/people") if p["name"] == name][0]["id"]
        dig = api("POST", "/cards/digital", {"person_id": pid, "label": f"Stop {tag}"})
        link = api("POST", f"/cards/{dig['id']}/link", {"charge_point": "WB1"})
        octx = pw.new_context(viewport=vp, locale="en-GB", timezone_id="Europe/Berlin")
        o = octx.new_page()
        oshot = lambda n: args.shots and o.screenshot(path=f"{args.shots}/{kind}-link-{n}.png", full_page=True)
        try:
            wb("/plug")
            until(lambda: wb("/state")["plugged"], "plugged")
            o.goto(f"{BASE}/charge/#{link['token']}")
            o.get_by_test_id("advanced").locator("summary").click()
            sel = o.get_by_test_id("pick-stop-after")
            expect(sel.locator("option").nth(1)).to_have_text(priced(5))
            selects_layout(o.get_by_test_id("pick-current").bounding_box(), sel.bounding_box())
            sel.select_option("20000")
            o.wait_for_timeout(6000)  # the choice survives the refresh of the page
            expect(sel).to_have_value("20000")
            sel.focus()  # opened and closed without a change: the page goes on refreshing
            o.wait_for_timeout(6000)
            with o.expect_request("**/charge/status**", timeout=6000):
                sel.blur()
            oshot("stop-after")
            sw = o.evaluate("document.documentElement.scrollWidth")
            assert sw <= vp["width"], f"link page: scrollWidth {sw} > {vp['width']}"
            o.get_by_test_id("start").click()
            LAST_HOOK_START[0] = time.time()
            until(lambda: wb("/state")["charging"], "link start with stop after")
            expect(o.get_by_test_id("stop-after")).to_have_value("20000", timeout=15000)
            expect(o.get_by_test_id("advanced-chosen")).to_have_text("stops after 20 kWh")
            expect(o.get_by_test_id("advanced-chosen")).to_be_visible()
            oshot("stop-after-closed")
            o.get_by_test_id("advanced").locator("summary").click()
            expect(o.get_by_test_id("advanced-chosen")).to_be_hidden()
            time.sleep(3.5)
            o.get_by_test_id("stop-after").select_option("10000")
            until(lambda: (api("GET", "/charge-points")[0]["session"] or {}).get("stop_after_wh") == 10000, "link changed stop after")
            expect(o.get_by_test_id("stop-after")).not_to_be_focused()
            o.get_by_test_id("stop-after").select_option("")
            until(lambda: (api("GET", "/charge-points")[0]["session"] or {}).get("stop_after_wh") is None, "link removed stop after")
            oshot("stop-after-charging")
            sw = o.evaluate("document.documentElement.scrollWidth")
            assert sw <= vp["width"], f"link page running: scrollWidth {sw} > {vp['width']}"
            time.sleep(3.5)
            o.get_by_test_id("stop").click()
            until(lambda: not wb("/state")["charging"], "stopped by the link")
        finally:
            octx.close()
            wb("/unplug")
            api("DELETE", f"/cards/{dig['id']}/link")

    @step(f"{kind}: the maximum current of the charger is shown as stored in it")
    def charger_max():
        go("settings/charger")
        box = pg.get_by_test_id("charger-WB1")
        expect(box.get_by_test_id("max-current")).to_have_text("none")
        box.get_by_test_id("menu").first.click()
        box.get_by_test_id("cp-edit").click()
        pg.get_by_test_id("cp-max").fill("16")
        pg.get_by_test_id("dlg-ok").click()
        until(lambda: api("GET", "/charge-points")[0]["max_current"] == 16, "maximum saved")
        until(lambda: wb("/state")["limit_a"] == 16, "the maximum is in the charger", timeout=40)  # the sweep sends it within 15 s
        until(lambda: api("GET", "/charge-points")[0]["max_current_state"] == "applied", "maximum applied")
        go("settings/charger")
        expect(box.get_by_test_id("max-current")).to_contain_text("16 A")
        expect(box.get_by_test_id("max-current")).to_contain_text("stored in the charger")
        box.get_by_test_id("cmd-check-limit").click()
        toast_has("The charger reports a limit of 16 A")
        sw = pg.evaluate("document.documentElement.scrollWidth")
        assert sw <= vp["width"], f"charger page: scrollWidth {sw} > {vp['width']}"
        shot("settings-charger")
        box.get_by_test_id("menu").first.click()
        box.get_by_test_id("cp-edit").click()
        pg.get_by_test_id("cp-max").fill("")
        pg.get_by_test_id("dlg-ok").click()
        until(lambda: wb("/state")["limit_a"] is None, "the maximum is removed from the charger", timeout=40)
        go("settings/charger")
        expect(box.get_by_test_id("max-current")).to_have_text("none")
        box.get_by_test_id("cmd-check-limit").click()
        toast_has("The charger reports a limit of 32 A")

    @step(f"{kind}: the charger is taken out of service and put back")
    def out_of_service():
        card = [c for c in api("GET", "/cards") if c["uid"] == uid][0]
        pid = [p for p in api("GET", "/people") if p["name"] == name][0]["id"]
        dig = api("POST", "/cards/digital", {"person_id": pid, "label": f"Out {tag}"})
        link = api("POST", f"/cards/{dig['id']}/link", {"charge_point": "WB1"})
        octx = pw.new_context(viewport=vp, locale="en-GB", timezone_id="Europe/Berlin")
        o = octx.new_page()
        box = pg.get_by_test_id("charger-WB1")

        def service(label, dialog_text=None, toast_text=""):
            go("settings/charger")
            box.get_by_test_id("menu").first.click()
            expect(box.get_by_test_id("cp-service")).to_have_text(label)
            box.get_by_test_id("cp-service").click()
            if dialog_text:
                expect(pg.get_by_test_id("dialog")).to_contain_text("Nobody can start charging until you put the charger back into service.")
                if dialog_text == "running":
                    expect(pg.get_by_test_id("dialog")).to_contain_text("The running session continues, the charger is out of service once it ends.")
                else:
                    expect(pg.get_by_test_id("dialog")).not_to_contain_text("running session")
                shot("out-of-service-dialog" + ("-running" if dialog_text == "running" else ""))
                pg.get_by_test_id("dlg-ok").click()
            toast_has(toast_text)

        try:
            wb("/plug")
            until(lambda: wb("/state")["plugged"], "plugged")
            service("Take out of service", "idle", "Out of service")
            until(lambda: wb("/state")["unavailable"], "the charger is unavailable")
            assert api("GET", "/charge-points")[0]["out_of_service"]
            go("")
            panel = pg.get_by_test_id("cp-WB1")
            expect(panel).to_contain_text("Out of service", timeout=15000)
            expect(panel.get_by_test_id("start")).to_have_count(0)
            expect(panel.get_by_test_id("start-current")).to_have_count(0)
            shot("overview-out-of-service")
            o.goto(f"{BASE}/charge/#{link['token']}")
            expect(o.get_by_test_id("charge")).to_contain_text("This charger is out of service.")
            expect(o.get_by_test_id("start")).to_have_count(0)
            expect(o.get_by_test_id("pick-stop-after")).to_have_count(0)
            oshot = lambda n: args.shots and o.screenshot(path=f"{args.shots}/{kind}-link-{n}.png", full_page=True)
            oshot("out-of-service")
            service("Put back into service", None, "Back in service")
            until(lambda: not wb("/state")["unavailable"], "the charger is back")
            assert not api("GET", "/charge-points")[0]["out_of_service"]
            go("")
            expect(pg.get_by_test_id("cp-WB1").get_by_test_id("start")).to_be_visible(timeout=15000)
            # while a car charges the charger goes out of service when it is done
            wb("/tap?uid=" + uid)
            until(lambda: wb("/state")["charging"], "charging")
            until(lambda: api("GET", "/charge-points")[0]["session"], "the session is recorded")
            service("Take out of service", "running", "Out of service after this session")
            assert api("GET", "/charge-points")[0]["out_of_service"] and not wb("/state")["unavailable"]
            go("")
            expect(pg.get_by_test_id("out-note")).to_have_text("Out of service after this session", timeout=15000)
            shot("overview-out-after-session")
            wb("/unplug")
            until(lambda: not wb("/state")["charging"], "session ended")
            until(lambda: wb("/state")["unavailable"], "out of service after the session")
            service("Put back into service", None, "Back in service")
            until(lambda: not wb("/state")["unavailable"], "the charger is back")
        finally:
            octx.close()
            wb("/unplug")
            api("POST", "/charge-points/WB1/availability", {"type": "operative"})
            api("DELETE", f"/cards/{dig['id']}/link")

    @step(f"{kind}: the footer links to the repository and offers a newer release, the link page shows neither")
    def footer():
        go("")
        link = pg.locator("[data-testid=repo-link]:visible")
        expect(link).to_have_count(1)
        expect(link).to_have_text("GitHub")
        expect(link).to_have_attribute("href", "https://github.com/L480/plugkeeper")
        expect(link).to_have_attribute("target", "_blank")
        expect(link).to_have_attribute("rel", "noopener noreferrer")
        expect(pg.locator("[data-testid=update]")).to_have_count(0)
        shot("footer")

        def meta(route):
            r = route.fetch()
            d = r.json()
            d["version"] = "0.9.0"
            d["update"] = {"version": "0.10.0", "url": "https://github.com/L480/plugkeeper/releases/tag/v0.10.0"}
            route.fulfill(response=r, json=d)
        pg.route("**/api/v1/meta", meta)
        try:
            go("")
            up = pg.locator("[data-testid=update]:visible")
            expect(up).to_have_text("v0.10.0 is available")
            expect(up).to_have_attribute("href", "https://github.com/L480/plugkeeper/releases/tag/v0.10.0")
            expect(up).to_have_attribute("rel", "noopener noreferrer")
            expect(pg.locator("[data-testid=repo-link]:visible").locator("xpath=..")).to_contain_text("v0.9.0 · GitHub")
            shot("footer-update")
        finally:
            pg.unroute("**/api/v1/meta", meta)
            pg.reload()
            pg.wait_for_load_state("networkidle")
        dig = api("POST", "/cards/digital", {"person_id": [p for p in api("GET", "/people") if p["name"] == name][0]["id"], "label": f"Foot {tag}"})
        tok = api("POST", f"/cards/{dig['id']}/link", {"charge_point": "WB1"})["token"]
        o = pw.new_context(viewport=vp, locale="en-GB", timezone_id="Europe/Berlin").new_page()
        try:
            o.route("**/api/v1/meta", meta)
            o.goto(f"{BASE}/charge/#{tok}")
            expect(o.get_by_test_id("charge")).to_be_visible()
            expect(o.locator("body")).not_to_contain_text("GitHub")
            expect(o.locator("body")).not_to_contain_text("is available")
        finally:
            o.context.close()
            api("DELETE", f"/cards/{dig['id']}/link")

    @step(f"{kind}: the charger page shows a usable server URL")
    def server_url():
        go("settings/charger")
        box = pg.get_by_test_id("charger-WB1")
        for item in ("cp-config", "cp-log"):
            box.get_by_test_id("menu").first.click()
            box.get_by_test_id(item).click()
            expect(pg.get_by_test_id("dialog").locator("table, pre").first).to_be_visible()
            shot(item)
            pg.get_by_test_id("dlg-ok").click()
        box.get_by_test_id("menu").first.click()
        box.get_by_test_id("cp-connection").click()
        expect(pg.get_by_test_id("server-url").first).to_contain_text("ws://")
        host = pg.evaluate("location.hostname")
        txt = pg.get_by_test_id("server-url").first.inner_text()
        if host in ("127.0.0.1", "localhost"):
            assert "<LAN address of this host>" in txt, txt
            expect(pg.get_by_test_id("server-url-hint").first).to_be_visible()

    @step(f"{kind}: a schedule is limited to days, the toggles fit and are easy to hit")
    def schedule_days():
        pname, puid = f"Days {tag}", f"04D2D{tag}"
        pid = api("POST", "/people", {"name": pname})["id"]
        api("POST", "/cards", {"uid": puid, "label": "Days fob", "person_id": pid})
        row = lambda: pg.get_by_test_id(f"person-{pname}").get_by_test_id("card-row").filter(has_text=puid)
        go("people")
        row().get_by_test_id("menu").click()
        row().get_by_test_id("current-card").click()
        expect(pg.get_by_test_id("cc-day-mon")).to_be_disabled()  # no schedule yet
        pg.get_by_test_id("cc-from").fill("22:00")
        pg.get_by_test_id("cc-to").fill("06:00")
        for d in ("mon", "tue", "wed", "thu", "fri", "sat", "sun"):
            expect(pg.get_by_test_id(f"cc-day-{d}")).to_have_attribute("aria-pressed", "true")
            box = pg.get_by_test_id(f"cc-day-{d}").bounding_box()
            assert box["height"] >= 44 and box["width"] >= (40 if vp["width"] < 640 else 44), (d, box)
        assert pg.evaluate("document.documentElement.scrollWidth") <= vp["width"], "days: sideways scroll"
        for d in ("sat", "sun"):
            pg.get_by_test_id(f"cc-day-{d}").click()
        shot("card-days-dialog")
        pg.get_by_test_id("dlg-ok").click()
        expect(row()).to_contain_text("Mon to Fri 22:00 to 06:00")
        c = [c for c in api("GET", "/cards") if c["uid"] == puid][0]
        assert c["schedule"]["days"] == ["mon", "tue", "wed", "thu", "fri"], c
        # all days on again: the list is gone
        row().get_by_test_id("menu").click()
        row().get_by_test_id("current-card").click()
        pg.get_by_test_id("cc-day-sat").click()
        pg.get_by_test_id("cc-day-sun").click()
        pg.get_by_test_id("dlg-ok").click()
        expect(row()).to_contain_text("22:00 to 06:00")
        expect(row()).not_to_contain_text("Mon")
        c = [c for c in api("GET", "/cards") if c["uid"] == puid][0]
        assert "days" not in c["schedule"], c
        # no day at all is refused in the dialog
        row().get_by_test_id("menu").click()
        row().get_by_test_id("current-card").click()
        for d in ("mon", "tue", "wed", "thu", "fri", "sat", "sun"):
            pg.get_by_test_id(f"cc-day-{d}").click()
        pg.get_by_test_id("dlg-ok").click()
        expect(pg.get_by_test_id("dlg-error")).to_contain_text("Choose at least one day")
        pg.get_by_test_id("dlg-cancel").click() if pg.get_by_test_id("dlg-cancel").count() else pg.keyboard.press("Escape")

    @step(f"{kind}: a dynamic price is sent through the API, shown, priced into the stop after list and removed")
    def dynamic_price():
        import datetime
        dname, duid = f"Dyn {tag}", f"04D1A{tag}"
        pg.reload()  # an earlier step left a dialog open
        pid = api("POST", "/people", {"name": dname})["id"]
        api("POST", "/cards", {"uid": duid, "label": "Dyn fob", "person_id": pid})
        time.sleep(2)  # local list sync
        iso = lambda h: (datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(hours=h)).strftime("%Y-%m-%dT%H:%M:%SZ")
        # the fake charger's clock runs ahead of real time (up to 20 h), so the rates reach far into the future
        first = iso(-2)
        rates = {"rates": [{"start": first, "end": iso(30), "value": 0.10, "note": "ignored"}, {"start": iso(30), "end": iso(54), "value": 0.50}]}
        r = api("PUT", "/tariff", rates)
        assert r["ok"] and r["changed"] == 2, r
        assert api("PUT", "/tariff", rates)["changed"] == 0
        try:
            go("settings/prices")
            box = pg.get_by_test_id("tariff")
            expect(box).to_be_visible()
            expect(box.get_by_test_id("tariff-now")).to_have_text("10.00 ct/kWh")
            expect(box.get_by_test_id("tariff-until")).to_contain_text("prices known until")
            shot("prices-dynamic")
            go("people")
            expect(pg.get_by_test_id("price-line")).to_contain_text("Dynamic price 10.00 ct/kWh right now")
            wb("/plug")
            until(lambda: wb("/state")["plugged"], "plugged")
            go("")
            pg.get_by_test_id("start").click()
            pg.get_by_test_id("start-card").select_option(label=f"{dname} · Dyn fob")
            sel = pg.get_by_test_id("start-stop-after")
            expect(sel.locator("option").nth(1)).to_have_text(re.compile(r"^5 kWh \(≈ 0\.\d\d €\)$"))
            expect(sel.locator("option").first).to_have_text("No limit")
            sel.select_option("5000")
            pg.get_by_test_id("start-card").select_option(label=f"{name} · Blue fob")  # another card: the texts change, the choice stays
            expect(sel).to_have_value("5000")
            pg.get_by_test_id("start-card").select_option(label=f"{dname} · Dyn fob")
            expect(sel.locator("option").nth(1)).to_contain_text("≈")
            selects_layout(pg.get_by_test_id("start-current").bounding_box(), sel.bounding_box()) if pg.get_by_test_id("start-current").count() else None
            shot("start-dialog-dynamic")
            sel.select_option("")
            pg.get_by_test_id("dlg-ok").click()
            until(lambda: wb("/state")["charging"], "start with a dynamic price")
            expect(pg.get_by_test_id("stop-after").locator("option").nth(1)).to_contain_text("≈", timeout=15000)
            time.sleep(4)
            pg.get_by_test_id("stop").click()
            if pg.get_by_test_id("dlg-ok").count():
                pg.get_by_test_id("dlg-ok").click()
            until(lambda: not wb("/state")["charging"], "stopped")
            wb("/unplug")
            done = until(lambda: [x for x in sessions_of(duid)["items"] if x["state"] == "completed"], "completed session")[0]
            assert done["price_source"] == "tariff" and done["price_e4"] == 1000 and done["energy_wh"] > 0, done
            go(f"sessions/{done['id']}")
            expect(pg.get_by_test_id("d-price").locator("xpath=..")).to_contain_text("dynamic price, average")
            # remove it
            go("settings/prices")
            pg.get_by_test_id("tariff-remove").click()
            expect(pg.get_by_test_id("dialog")).to_contain_text("From now on, the default price applies. Energy charged until now keeps its dynamic price.")
            pg.get_by_test_id("dlg-ok").click()
            expect(pg.get_by_test_id("tariff")).to_have_count(0)
            assert not api("GET", "/tariff")["active"]
            go("people")
            expect(pg.get_by_test_id("price-line")).to_contain_text("Default price")
            # sent again, then removed with an early start: nothing is left and the session is on the default price
            api("PUT", "/tariff", rates)
            assert api("GET", "/tariff")["active"]
            api("DELETE", "/tariff?from=" + first)
            t = api("GET", "/tariff?from=" + first)
            assert not t["active"] and t["rates"] == [] and t["until"] is None, t
            assert api("GET", f"/sessions/{done['id']}")["price_source"] == "default"
        finally:
            api("DELETE", "/tariff?from=" + first)
            wb("/unplug")

    @step(f"{kind}: five navigation links")
    def navigation():
        go("settings/notifications")
        expect(pg.get_by_test_id("tab-notifications")).to_have_attribute("aria-current", "page")
        nav = pg.locator("nav[aria-label=Main]:visible a:not(.update):not([data-testid=repo-link])")
        expect(nav).to_have_text(["Overview", "Sessions", "Billing", "People & cards" if kind == "desktop" else "People", "Settings"])

    @step(f"{kind}: every page renders without console errors or sideways scroll")
    def pages():
        for r in ["", "sessions", "billing", "billing/email", "people", "settings", "settings/charger", "settings/prices", "settings/email", "settings/notifications"]:
            go(r)
            pg.wait_for_timeout(300)
            sw = pg.evaluate("document.documentElement.scrollWidth")
            assert sw <= vp["width"], f"{r or 'overview'}: scrollWidth {sw} > {vp['width']}"
        assert not errors, errors

    for f in (setup, person, remote, unknown, block, price, statement, payment, overnight, sessions_csv):
        f()
    if args.smtp:
        email()
        keep_text()
        emailing()
        attach_pdf()
    webhook()
    review()
    ignore_restore()
    dialog_error()
    price_card()
    price_inherit()
    currency()
    delete_person()
    use_reported()
    clear_and_save()
    start_hook()
    charging_link()
    current()
    stop_after()
    stop_after_link()
    charger_max()
    out_of_service()
    footer()
    server_url()
    navigation()
    pages()
    dynamic_price()
    schedule_days()
    shot("overview")
    ctx.close()


@step("phone: a refresh keeps the scroll position in WebKit")
def scroll_position(pw):
    b = pw.webkit.launch()
    pg = CUR["pg"] = b.new_context(viewport={"width": 390, "height": 500}, has_touch=True, is_mobile=True).new_page()
    pg.goto(BASE + "/")
    pg.wait_for_load_state("networkidle")
    pg.wait_for_timeout(500)
    y = pg.evaluate("() => { scrollTo(0, document.documentElement.scrollHeight); return scrollY }")
    assert y > 100, f"nothing to scroll: {y}"
    for _ in range(2):
        with pg.expect_response("**/api/v1/overview"):
            pass
        pg.wait_for_timeout(300)
        now = pg.evaluate("scrollY")
        assert abs(now - y) < 2, f"scrolled from {y} to {now}"
    b.close()


with sync_playwright() as pw:
    b = pw.chromium.launch()
    stamp = str(int(time.time()))[-5:]
    if "desktop" in args.views:
        run(b, "desktop", stamp + "A", {"width": 1280, "height": 900})
    if "phone" in args.views:
        run(b, "phone", stamp + "B", {"width": 360, "height": 780})
        scroll_position(pw)
    b.close()

if failures:
    print(f"\n{len(failures)} FAILED:", *failures, sep="\n  ")
    sys.exit(1)
print("\nall steps passed")
