package store

import (
	"strings"
	"testing"
	"time"
)

func hookEnv(t *testing.T) (*env, int64) {
	e := newEnv(t)
	return e, e.card("04A1B2C3", e.person("Anna"))
}

func TestHookCreateValidation(t *testing.T) {
	e, card := hookEnv(t)
	h, tok, err := e.CreateHook(ctx, HookIn{Name: " Car ", CP: "CP1", CardID: card})
	e.must(err)
	if h.Name != "Car" || h.Connector != 1 || !h.Enabled || h.Broken != "" || h.CardUID != "04A1B2C3" || h.PersonName != "Anna" || len(tok) != 43 {
		t.Fatalf("%+v %q", h, tok)
	}
	mustErr(t, errOf3(e.CreateHook(ctx, HookIn{Name: "car", CP: "CP1", CardID: card})), 409, "already exists")
	mustErr(t, errOf3(e.CreateHook(ctx, HookIn{Name: "", CP: "CP1", CardID: card})), 400, "Name")
	mustErr(t, errOf3(e.CreateHook(ctx, HookIn{Name: strings.Repeat("x", 61), CP: "CP1", CardID: card})), 400, "Name")
	mustErr(t, errOf3(e.CreateHook(ctx, HookIn{Name: "a", CP: "CP1", Connector: -1, CardID: card})), 400, "connector")
	mustErr(t, errOf3(e.CreateHook(ctx, HookIn{Name: "a", CP: "NOPE", CardID: card})), 400, "Unknown charger")
	mustErr(t, errOf3(e.CreateHook(ctx, HookIn{Name: "a", CP: "CP1", CardID: 999})), 400, "Unknown card")
	p := e.person("Bob")
	c2 := e.card("04D4E5F6", p)
	e.must(e.UpdateCard(ctx, c2, CardPatch{Archived: ptr(true)}))
	mustErr(t, errOf3(e.CreateHook(ctx, HookIn{Name: "a", CP: "CP1", CardID: c2})), 400, "Unknown card")
	p3 := e.person("Carl")
	c3 := e.card("04AABBCC", p3)
	e.must(e.UpdatePerson(ctx, p3, PersonPatch{Archived: ptr(true)}))
	mustErr(t, errOf3(e.CreateHook(ctx, HookIn{Name: "a", CP: "CP1", CardID: c3})), 400, "Unknown card")
}

func errOf3(_ StartHook, _ string, err error) error { return err }

func TestHookUpdateRotateDelete(t *testing.T) {
	e, card := hookEnv(t)
	h, tok, err := e.CreateHook(ctx, HookIn{Name: "Car", CP: "CP1", CardID: card})
	e.must(err)
	c2 := e.card("04D4E5F6", e.person("Bob"))
	_, err = e.UpdateHook(ctx, h.ID, HookPatch{Name: ptr("Other"), Connector: ptr(2), CardID: &c2, Enabled: ptr(false)})
	e.must(err)
	g, err := e.GetHook(ctx, h.ID)
	e.must(err)
	if g.Name != "Other" || g.Connector != 2 || g.CardID != c2 || g.Enabled || g.CP != "CP1" {
		t.Fatalf("%+v", g)
	}
	_, err = e.UpdateHook(ctx, h.ID, HookPatch{Name: ptr(" ")})
	mustErr(t, err, 400, "Name")
	_, err = e.UpdateHook(ctx, h.ID, HookPatch{CardID: i64(999)})
	mustErr(t, err, 400, "Unknown card")
	_, err = e.UpdateHook(ctx, 999, HookPatch{})
	mustErr(t, err, 404, "")
	_, _, err = e.CreateHook(ctx, HookIn{Name: "Car", CP: "CP1", CardID: card})
	e.must(err)
	_, err = e.UpdateHook(ctx, h.ID, HookPatch{Name: ptr("CAR")})
	mustErr(t, err, 409, "already exists")

	e.must(errOf2(e.UpdateHook(ctx, h.ID, HookPatch{Enabled: ptr(true)})))
	if _, ok, _ := e.CheckHookToken(ctx, h.ID, tok); !ok {
		t.Fatal("token should work")
	}
	_, tok2, err := e.RotateHook(ctx, h.ID)
	e.must(err)
	if tok2 == tok {
		t.Fatal("token unchanged")
	}
	if _, ok, _ := e.CheckHookToken(ctx, h.ID, tok); ok {
		t.Fatal("old token still works")
	}
	if _, ok, _ := e.CheckHookToken(ctx, h.ID, tok2); !ok {
		t.Fatal("new token fails")
	}
	_, _, err = e.RotateHook(ctx, 999)
	mustErr(t, err, 404, "")
	e.must(e.DeleteHook(ctx, h.ID))
	mustErr(t, e.DeleteHook(ctx, h.ID), 404, "")
	if _, ok, _ := e.CheckHookToken(ctx, h.ID, tok2); ok {
		t.Fatal("deleted hook accepted")
	}
}

func errOf2(_ StartHook, err error) error { return err }

func TestHookCheckToken(t *testing.T) {
	e, card := hookEnv(t)
	h, tok, _ := e.CreateHook(ctx, HookIn{Name: "Car", CP: "CP1", CardID: card})
	if g, ok, err := e.CheckHookToken(ctx, h.ID, tok); err != nil || !ok || g.ID != h.ID {
		t.Fatalf("%v %v", ok, err)
	}
	for _, c := range []struct {
		id  int64
		tok string
	}{{h.ID, "wrong"}, {h.ID, ""}, {h.ID + 1, tok}, {0, tok}} {
		if _, ok, err := e.CheckHookToken(ctx, c.id, c.tok); ok || err != nil {
			t.Fatalf("%+v: %v %v", c, ok, err)
		}
	}
	e.must(errOf2(e.UpdateHook(ctx, h.ID, HookPatch{Enabled: ptr(false)})))
	if _, ok, _ := e.CheckHookToken(ctx, h.ID, tok); ok {
		t.Fatal("disabled hook accepted")
	}
}

func TestHookBroken(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	c := e.card("04A1B2C3", p)
	h, _, _ := e.CreateHook(ctx, HookIn{Name: "Car", CP: "CP1", CardID: c})
	e.must(e.UpdateCard(ctx, c, CardPatch{Archived: ptr(true)}))
	if g, _ := e.GetHook(ctx, h.ID); g.Broken != "card archived" {
		t.Fatalf("%+v", g)
	}
	e.must(e.UpdateCard(ctx, c, CardPatch{Archived: ptr(false)}))
	e.must(e.UpdatePerson(ctx, p, PersonPatch{Archived: ptr(true)}))
	l, err := e.ListHooks(ctx)
	e.must(err)
	if len(l) != 1 || l[0].Broken != "person archived" {
		t.Fatalf("%+v", l)
	}
	if r, _ := e.CheckCard(ctx, "04A1B2C3"); r.Status == "Accepted" {
		t.Fatal("card of archived person accepted")
	}
}

func TestDeleteCPRemovesHooks(t *testing.T) {
	e, card := hookEnv(t)
	e.must(e.CreateCP(ctx, "CP2", "Yard"))
	h, tok, _ := e.CreateHook(ctx, HookIn{Name: "Car", CP: "CP2", CardID: card})
	e.must(errOf2e(e.CreateHook(ctx, HookIn{Name: "Bike", CP: "CP2", CardID: card})))
	e.must(e.DeleteCP(ctx, "CP2"))
	if l, _ := e.ListHooks(ctx); len(l) != 0 {
		t.Fatalf("%+v", l)
	}
	e.must(e.CreateCP(ctx, "CP2", "Yard"))
	if _, ok, _ := e.CheckHookToken(ctx, h.ID, tok); ok {
		t.Fatal("old token revived")
	}
	if l, _ := e.ListHooks(ctx); len(l) != 0 {
		t.Fatalf("%+v", l)
	}
	ch, _ := e.Changes(ctx, "start_hook", "", 50)
	n := 0
	for _, c := range ch {
		if c.Action == "delete" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("%d delete entries", n)
	}
}

func errOf2e(_ StartHook, _ string, err error) error { return err }

func TestHookRecordAndNoSecretsLogged(t *testing.T) {
	e, card := hookEnv(t)
	h, tok, _ := e.CreateHook(ctx, HookIn{Name: "Car", CP: "CP1", CardID: card})
	_, err := e.UpdateHook(ctx, h.ID, HookPatch{Connector: ptr(1)})
	e.must(err)
	_, tok2, _ := e.RotateHook(ctx, h.ID)
	e.must(e.RecordHookCall(WithActor(ctx, "hook:Car"), h, HookStarted))
	e.must(e.RecordHookCall(ctx, h, HookStarted))
	e.must(e.RecordHookCall(ctx, h, HookBusy))
	g, _ := e.GetHook(ctx, h.ID)
	if g.LastResult != HookBusy || g.LastUsedAt == nil || !g.LastUsedAt.Equal(e.now) {
		t.Fatalf("%+v", g)
	}
	m, err := e.HookCalls(ctx)
	e.must(err)
	if m[HookStarted] != 2 || m[HookBusy] != 1 || len(m) != 2 {
		t.Fatalf("%v", m)
	}
	ch, _ := e.Changes(ctx, "start_hook", "", 50)
	var all strings.Builder
	actor := false
	for _, c := range ch {
		all.WriteString(c.Actor + c.EntityID + c.Action + string(c.Detail))
		actor = actor || c.Actor == "hook:Car" && c.Action == "call" && string(c.Detail) == `{"result":"started"}`
	}
	if !actor {
		t.Fatalf("no call entry with actor: %+v", ch)
	}
	s := all.String()
	if strings.Contains(s, tok) || strings.Contains(s, tok2) || !strings.Contains(s, `"token":"rotated"`) {
		t.Fatal(s)
	}
	var hash []byte
	e.must(e.r.QueryRow(`SELECT token_hash FROM start_hooks`).Scan(&hash))
	if strings.Contains(s, string(hash)) {
		t.Fatal("hash logged")
	}
}

func TestMigrationFromV1KeepsSessions(t *testing.T) {
	dir := t.TempDir()
	loc, _ := time.LoadLocation("Europe/Berlin")
	all := migrations
	migrations = all[:1]
	s, err := Open(dir, loc)
	migrations = all
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	if err := s.CreateCP(ctx, "CP1", "Garage"); err != nil {
		t.Fatal(err)
	}
	p, _ := s.CreatePerson(ctx, PersonIn{Name: "Anna"})
	const card = 1 // written by hand: the code of today needs the tables of today
	for _, q := range []string{`INSERT INTO cards(id,uid,kind,person_id,created_at) VALUES(1,'04A1B2C3','digital',?,'2025-03-10T12:00:00Z')`,
		`INSERT INTO card_owners(uid,person_id,from_at) VALUES('04A1B2C3',?,'2025-03-10T12:00:00Z')`} {
		if _, err := s.w.Exec(q, p); err != nil {
			t.Fatal(err)
		}
	}
	o, err := s.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "04A1B2C3", MeterStart: 100, TS: now, HasTS: true})
	if err != nil {
		t.Fatal(err)
	}
	var v int
	s.w.QueryRow("PRAGMA user_version").Scan(&v)
	if v != 1 {
		t.Fatalf("user_version %d", v)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir, loc)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Now = func() time.Time { return now }
	x, err := s.GetSession(ctx, o.ID)
	if err != nil || x.State != "active" || x.PersonName != "Anna" {
		t.Fatalf("%+v %v", x, err)
	}
	if _, _, err := s.CreateHook(ctx, HookIn{Name: "Car", CP: "CP1", CardID: card}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetLink(ctx, card, ""); err != nil {
		t.Fatal(err)
	}
}
