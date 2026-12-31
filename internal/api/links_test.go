package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/notify"
	"github.com/L480/plugkeeper/internal/store"
)

type linkWB struct {
	fakeWB
	res   string
	calls []string
}

func (f *linkWB) StartByLink(_ context.Context, cp string, c store.Card, ch store.CurrentChange) (string, error) {
	f.changes = append(f.changes, ch)
	f.calls = append(f.calls, "start "+cp+" "+c.Label)
	return f.res, nil
}

func (f *linkWB) StopByLink(_ context.Context, cp string, c store.Card) (string, error) {
	f.calls = append(f.calls, "stop "+cp+" "+c.Label)
	return f.res, nil
}

type linkEnv struct {
	*env
	wb   *linkWB
	card store.Card
	tok  string
}

func newLinkEnv(t *testing.T) *linkEnv {
	t.Helper()
	loc, _ := time.LoadLocation("Europe/Berlin")
	st, err := store.Open(t.TempDir(), loc)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, st: st, now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	st.Now = func() time.Time { return e.now }
	wb := &linkWB{fakeWB: fakeWB{online: map[string]bool{"SECRET-CP-ID": true}}, res: store.HookStarted}
	api := &Server{St: st, WB: wb, AllowedHosts: []string{"plugkeeper.example.org"}, Notify: notify.New(st, email.Config{}, nil), Static: os.DirFS("../../web")}
	e.srv = httptest.NewServer(api.Handler())
	t.Cleanup(func() { e.srv.Close(); st.Close() })
	if err := st.CreateCP(bg, "SECRET-CP-ID", "Garage"); err != nil {
		t.Fatal(err)
	}
	p, _ := st.CreatePerson(bg, store.PersonIn{Name: "Anna"})
	c, err := st.CreateDigital(bg, p, "Remote")
	if err != nil {
		t.Fatal(err)
	}
	l := &linkEnv{env: e, wb: wb, card: c}
	l.tok = l.create()
	return l
}

func (e *linkEnv) create() string {
	e.t.Helper()
	var r struct {
		Token string `json:"token"`
	}
	if c := e.post("/api/v1/cards/"+itoa(e.card.ID)+"/link", map[string]any{}, &r); c != 201 || r.Token == "" {
		e.t.Fatalf("create: %d", c)
	}
	return r.Token
}

func (e *linkEnv) call(method, path, token string, hdr ...string) hookReply {
	e.t.Helper()
	return e.callBody(method, path, token, "", hdr...)
}

func (e *linkEnv) callBody(method, path, token, body string, hdr ...string) hookReply {
	e.t.Helper()
	req, err := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i] == "Host" {
			req.Host = hdr[i+1]
		} else {
			req.Header.Set(hdr[i], hdr[i+1])
		}
	}
	c := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	resp.Header.Del("Date")
	return hookReply{resp.StatusCode, resp.Header, string(b)}
}

// a proxy opens everything that starts with /charge/ to the internet: no route or file of the UI and API may be found there
func TestLinkPathReachesNothingElse(t *testing.T) {
	e := newLinkEnv(t)
	inner := []string{"index.html", "app.js", "people.js", "charge.html", "fonts/", "healthz", "metrics", "hooks/start/1", "start/1", "status/1", "robots.txt"}
	files, _ := os.ReadDir("../../web")
	for _, f := range files {
		if !slices.Contains(linkFiles, f.Name()) {
			inner = append(inner, f.Name())
		}
	}
	n := 0
	for _, f := range []string{"api.go", "notify.go"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`h\("[A-Z]+", "(/[^"]+)"`).FindAllStringSubmatch(string(src), -1) {
			inner = append(inner, "api/v1"+strings.NewReplacer("{id}", "1", "{uid}", "A").Replace(m[1]))
			n++
		}
	}
	if n < 50 {
		t.Fatalf("only %d routes found in the source", n)
	}
	for _, p := range inner {
		// a redirect is no way in: the browser then asks for an address the proxy protects
		for _, before := range []string{"", "../", "..%2f", "%2e%2e/", "%2e%2e%2f", "..%5c", "/", "%2f", "./", "x/../../", "x/..%2f..%2f", ";/../", "..;/"} {
			for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
				if r := e.call(method, "/charge/"+before+p, e.tok); r.code < 300 {
					t.Errorf("%s /charge/%s%s: %d %.80s", method, before, p, r.code, r.body)
				}
			}
		}
	}
	if len(e.wb.calls) != 0 {
		t.Fatalf("commands: %v", e.wb.calls)
	}
}

func TestLinkPageFilesAndHeaders(t *testing.T) {
	e := newLinkEnv(t)
	for _, p := range append([]string{""}, linkFiles...) {
		r := e.call("GET", "/charge/"+p, "")
		if r.code != 200 || len(r.body) == 0 {
			t.Errorf("%s: %d", p, r.code)
		}
		if got := r.hdr.Get("X-Robots-Tag"); got != "noindex, nofollow, noarchive" || r.hdr.Get("Referrer-Policy") != "no-referrer" || !strings.HasPrefix(r.hdr.Get("Content-Security-Policy"), "default-src 'none'; script-src 'self';") {
			t.Errorf("%s: headers %v", p, r.hdr)
		}
	}
	page := e.call("GET", "/charge/", "").body
	if !strings.Contains(page, "noindex") || regexp.MustCompile(`<script[^>]*>[^<]|style=|\son[a-z]+=`).MatchString(page) {
		t.Error("the page needs noindex and no inline code")
	}
	// all imports of the page are served
	for _, f := range linkFiles {
		if !strings.HasSuffix(f, "js") {
			continue
		}
		src, _ := os.ReadFile("../../web/" + f)
		for _, m := range regexp.MustCompile(`from '\./([^']+)'`).FindAllStringSubmatch(string(src), -1) {
			if e.call("GET", "/charge/"+m[1], "").code != 200 {
				t.Errorf("%s imports %s, which is not served", f, m[1])
			}
		}
	}
	if r := e.call("GET", "/charge/", "", "Host", "evil.example.com"); r.code != 403 {
		t.Errorf("foreign host: %d %s", r.code, r.body)
	}
}

func TestLinkTokens(t *testing.T) {
	e := newLinkEnv(t)
	old := e.tok
	if r := e.call("GET", "/charge/status", old); r.code != 200 {
		t.Fatal(r)
	}
	e.tok = e.create()
	refused := map[string]bool{}
	for _, tok := range []string{"", "wrong", old, strings.Repeat("A", 43)} {
		for method, path := range map[string]string{"GET": "/charge/status", "POST": "/charge/start"} {
			r := e.call(method, path, tok)
			b, _ := json.Marshal(r.hdr)
			refused[itoa(int64(r.code))+string(b)+r.body] = true
		}
	}
	if len(refused) != 1 || !strings.HasPrefix(func() (k string) {
		for k = range refused {
		}
		return
	}(), "401") {
		t.Fatalf("refusals differ: %v", refused)
	}
	// only the header counts, not the address or a cookie
	for _, r := range []hookReply{e.call("GET", "/charge/status?token="+e.tok, ""), e.call("GET", "/charge/status", "", "Cookie", "token="+e.tok)} {
		if r.code != 401 {
			t.Fatal(r)
		}
	}
	if len(e.wb.calls) != 0 {
		t.Fatalf("commands: %v", e.wb.calls)
	}
	if c, _ := e.do("DELETE", "/api/v1/cards/"+itoa(e.card.ID)+"/link", nil); c != 200 {
		t.Fatal(c)
	}
	if r := e.call("POST", "/charge/stop", e.tok); r.code != 401 {
		t.Fatal("a removed link works")
	}
}

func TestLinkCommands(t *testing.T) {
	e := newLinkEnv(t)
	for res, code := range map[string]int{store.HookStarted: 200, store.HookAlreadyStarted: 200, store.LinkStopped: 200, store.HookBusy: 409, store.HookCardRefused: 409,
		store.HookRejected: 409, store.LinkNotRunning: 409, store.LinkWait: 429, store.HookOffline: 503} {
		e.wb.res = res
		if r := e.call("POST", "/charge/start", e.tok); r.code != code || strings.TrimSpace(r.body) != `{"result":"`+res+`"}` {
			t.Errorf("%s: %d %s", res, r.code, r.body)
		}
	}
	e.wb.calls, e.wb.res = nil, store.LinkStopped
	e.call("GET", "/charge/stop", e.tok) // a link preview or prefetch never sends a command
	if r := e.call("POST", "/charge/stop", e.tok, "Origin", "https://evil.example.com", "Sec-Fetch-Site", "cross-site"); r.code != 403 {
		t.Errorf("cross-origin: %d", r.code)
	}
	if len(e.wb.calls) != 0 {
		t.Fatalf("commands: %v", e.wb.calls)
	}
	// a caller cannot pose as somebody else in the change log
	e.call("POST", "/charge/stop", e.tok, "Cf-Access-Authenticated-User-Email", "boss@example.org")
	if len(e.wb.calls) != 1 || e.wb.calls[0] != "stop SECRET-CP-ID Remote" {
		t.Fatalf("commands: %v", e.wb.calls)
	}
	l, err := e.st.Changes(bg, "card", itoa(e.card.ID), 100)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, c := range l {
		if strings.HasPrefix(c.Action, "link:st") {
			seen++
			if c.Actor != "charging link" {
				t.Errorf("actor %q", c.Actor)
			}
		}
	}
	if seen != 4 { // started, stopped, rejected above and the stop here: refusals write nothing
		t.Errorf("%d calls in the change log", seen)
	}
}

func TestLinkStatusTellsLittle(t *testing.T) {
	e := newLinkEnv(t)
	check := func(want ...string) string {
		t.Helper()
		r := e.call("GET", "/charge/status", e.tok)
		for _, w := range want {
			if !strings.Contains(r.body, w) {
				t.Errorf("%s: no %s", r.body, w)
			}
		}
		for _, leak := range []string{"SECRET-CP-ID", e.card.UID, "Bobcard", "1.2.3", "update"} {
			if strings.Contains(r.body, leak) {
				t.Errorf("%s: leaks %s", r.body, leak)
			}
		}
		return r.body
	}
	if err := e.st.SetStatus(bg, "SECRET-CP-ID", store.StatusIn{Connector: 1, Status: "Charging"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetConfig(bg, "SECRET-CP-ID", []store.ConfigKey{{Key: "ConnectionTimeOut", Value: "90"}}); err != nil {
		t.Fatal(err)
	}
	check(`"charger":"Garage"`, `"person":"Anna"`, `"card":"Remote"`, `"online":true`, `"session":null`, `"busy":false`, `"refused":""`, `"wait_s":90`, `"tz":"`+e.st.Loc.String()+`"`)
	if _, err := e.st.SetCurrency(bg, "XXX"); err == nil {
		t.Error("unknown currency accepted")
	}
	if _, err := e.st.SetCurrency(bg, "CHF"); err != nil {
		t.Fatal(err)
	}
	check(`"money":"# CHF"`)

	bob, _ := e.st.CreatePerson(bg, store.PersonIn{Name: "Bob"})
	if _, err := e.st.CreateCard(bg, "04D4E5F6", "Bobcard", "rfid", bob, nil, time.Time{}); err != nil {
		t.Fatal(err)
	}
	charge := func(uid string) {
		t.Helper()
		e.now = e.now.Add(time.Hour)
		if _, err := e.st.StartSession(bg, store.StartIn{CP: "SECRET-CP-ID", Connector: 1, UID: uid, MeterStart: 1000, TS: e.now, HasTS: true}); err != nil {
			t.Fatal(err)
		}
	}
	charge("04D4E5F6")
	check(`"busy":true`, `"person":""`, `"session":null`, `"status":""`, `"since":null`)
	charge(e.card.UID)
	check(`"busy":false`, `"session":{"energy_wh":0,"power_w":null,"duration_s":0,"amount_cents":null}`, `"status":"Charging"`)
	if _, err := e.st.AddPrice(bg, "default", 0, i64(3000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), ""); err != nil {
		t.Fatal(err)
	}
	check(`"amount_cents":0`)
	status := func(s string) {
		t.Helper()
		if err := e.st.SetStatus(bg, "SECRET-CP-ID", store.StatusIn{Connector: 1, Status: s, TS: e.now, HasTS: true}); err != nil {
			t.Fatal(err)
		}
	}
	x, _ := e.st.RunningSession(bg, "SECRET-CP-ID", 1)
	e.now = e.now.Add(time.Hour)
	if err := e.st.StopSession(bg, store.StopIn{CP: "SECRET-CP-ID", TxID: x.ID, MeterStop: 11000, TS: e.now, HasTS: true}); err != nil {
		t.Fatal(err)
	}
	ended := `"ended":{"energy_wh":10000,"power_w":null,"duration_s":3600,"amount_cents":300}`
	status("Finishing")
	check(`"busy":false`, `"session":null`, ended)
	e.now = e.now.Add(5 * time.Second)
	status("Preparing") // some chargers go on at once with the cable in
	check(ended)
	e.now = e.now.Add(time.Hour)
	check(ended)
	status("Available")
	check(`"ended":null`)
	status("Preparing") // the next car
	check(`"ended":null`)
	status("Finishing")
	check(ended)
	// the next owner of the card does not see what the one before charged
	if err := e.st.UpdateCard(bg, e.card.ID, store.CardPatch{PersonID: &bob}); err != nil {
		t.Fatal(err)
	}
	e.tok = e.create()
	check(`"person":"Bob"`, `"ended":null`)
}

func TestLinkStatusIsBusyForTheChargeOfThePreviousPerson(t *testing.T) {
	e := newLinkEnv(t)
	if _, err := e.st.StartSession(bg, store.StartIn{CP: "SECRET-CP-ID", Connector: 1, UID: e.card.UID, TS: e.now, HasTS: true}); err != nil {
		t.Fatal(err)
	}
	if r := e.call("GET", "/charge/status", e.tok); !strings.Contains(r.body, `"busy":false`) {
		t.Fatalf("own charge: %s", r.body)
	}
	e.now = e.now.Add(time.Hour)
	ben, _ := e.st.CreatePerson(bg, store.PersonIn{Name: "Ben"})
	if err := e.st.UpdateCard(bg, e.card.ID, store.CardPatch{PersonID: &ben}); err != nil {
		t.Fatal(err)
	}
	e.tok = e.create() // the hand-over removed the old link
	if r := e.call("GET", "/charge/status", e.tok); !strings.Contains(r.body, `"busy":true`) || !strings.Contains(r.body, `"session":null`) {
		t.Fatalf("after the hand-over: %s", r.body)
	}
}
