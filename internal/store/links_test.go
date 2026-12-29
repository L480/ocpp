package store

import (
	"strings"
	"testing"
)

func (e *env) digital(person int64, label string) Card {
	e.t.Helper()
	c, err := e.CreateDigital(ctx, person, label)
	e.must(err)
	return c
}

func (e *env) link(card int64) string {
	e.t.Helper()
	_, tok, err := e.SetLink(ctx, card, "")
	e.must(err)
	return tok
}

func (e *env) linkWorks(tok string) bool {
	e.t.Helper()
	_, err := e.LinkCard(ctx, tok)
	if err != nil && err != ErrNotFound {
		e.t.Fatal(err)
	}
	return err == nil
}

func TestLinkRotateAndRemove(t *testing.T) {
	e := newEnv(t)
	anna := e.person("Anna")
	c := e.digital(anna, "Remote")
	if c.Link != nil {
		t.Fatal("a new card has a link")
	}
	first := e.link(c.ID)
	if got, err := e.LinkCard(ctx, first); err != nil || got.ID != c.ID || got.Link == nil || got.Link.CP != "CP1" {
		t.Fatalf("%+v %v", got, err)
	}
	e.must(e.RecordLinkCall(ctx, c.ID, "start", HookStarted))
	if got, _ := e.GetCard(ctx, c.ID); got.Link.LastUsedAt == nil {
		t.Fatal("the use is not recorded")
	}
	second := e.link(c.ID)
	if first == second || e.linkWorks(first) || !e.linkWorks(second) {
		t.Fatal("the old link must stop, the new one work")
	}
	if got, _ := e.GetCard(ctx, c.ID); got.Link.LastUsedAt != nil {
		t.Fatal("a new link counts as used")
	}
	for _, bad := range []string{"", "x", strings.Repeat("A", linkTokenLen), second + "x", second[1:], strings.Repeat("A", 1<<20)} {
		if e.linkWorks(bad) {
			t.Fatalf("token of %d characters works", len(bad))
		}
	}
	if n := e.count(`SELECT count(*) FROM card_links WHERE instr(token_hash,'` + second + `')`); n != 0 {
		t.Fatal("the token itself is stored")
	}
	if n := e.count(`SELECT count(*) FROM changes WHERE instr(detail,'` + second + `')`); n != 0 {
		t.Fatal("the token is in the change log")
	}
	e.must(e.DeleteLink(ctx, c.ID))
	if e.linkWorks(second) {
		t.Fatal("a removed link works")
	}
	e.must(e.DeleteLink(ctx, c.ID)) // removing twice is fine
}

func TestLinkOnlyForDigitalCards(t *testing.T) {
	e := newEnv(t)
	anna := e.person("Anna")
	_, _, err := e.SetLink(ctx, e.card("04A1B2C3", anna), "")
	mustErr(t, err, 400, "digital")
	_, _, err = e.SetLink(ctx, 999, "")
	mustErr(t, err, 404, "")
	c := e.digital(anna, "Remote")
	_, _, err = e.SetLink(ctx, c.ID, "NOPE")
	mustErr(t, err, 400, "charger")
	e.must(e.CreateCP(ctx, "CP2", "Yard"))
	_, _, err = e.SetLink(ctx, c.ID, "")
	mustErr(t, err, 400, "charger") // two chargers: the caller has to choose
	l, _, err := e.SetLink(ctx, c.ID, "CP2")
	e.must(err)
	again, _, err := e.SetLink(ctx, c.ID, "")
	e.must(err)
	if l.CP != "CP2" || again.CP != "CP2" {
		t.Fatalf("%+v %+v", l, again)
	}
	e.must(e.DeleteCP(ctx, "CP2"))
	if got, _ := e.GetCard(ctx, c.ID); got.Link != nil {
		t.Fatal("the link outlived its charger")
	}
}

// whoever holds the link must not charge for the next owner of the card, nor again when a person comes back
func TestLinkEndsWithTheOwnership(t *testing.T) {
	yes, no := true, false
	for name, end := range map[string]func(e *env, c Card, anna, bob int64){
		"card moved":      func(e *env, c Card, _, bob int64) { e.must(e.UpdateCard(ctx, c.ID, CardPatch{PersonID: &bob})) },
		"card archived":   func(e *env, c Card, _, _ int64) { e.must(e.UpdateCard(ctx, c.ID, CardPatch{Archived: &yes})) },
		"person archived": func(e *env, _ Card, anna, _ int64) { e.must(e.UpdatePerson(ctx, anna, PersonPatch{Archived: &yes})) },
		"person came back": func(e *env, _ Card, anna, _ int64) {
			e.must(e.UpdatePerson(ctx, anna, PersonPatch{Archived: &yes}))
			e.must(e.UpdatePerson(ctx, anna, PersonPatch{Archived: &no}))
		},
		"person deleted": func(e *env, _ Card, anna, _ int64) { e.must(e.DeletePerson(ctx, anna)) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			anna, bob := e.person("Anna"), e.person("Bob")
			c := e.digital(anna, "Remote")
			tok := e.link(c.ID)
			label := "Renamed"
			e.must(e.UpdateCard(ctx, c.ID, CardPatch{Label: &label, PersonID: &anna}))
			if !e.linkWorks(tok) {
				t.Fatal("a rename ended the link")
			}
			end(e, c, anna, bob)
			if e.linkWorks(tok) {
				t.Fatal("the link still works")
			}
			if n := e.count(`SELECT count(*) FROM card_links`); n != 0 {
				t.Fatal("the link is still stored")
			}
		})
	}
}

func TestLinkOfABlockedCardIsStillKnown(t *testing.T) {
	e := newEnv(t)
	c := e.digital(e.person("Anna"), "Remote")
	tok := e.link(c.ID)
	blocked := "blocked"
	e.must(e.UpdateCard(ctx, c.ID, CardPatch{Status: &blocked}))
	if !e.linkWorks(tok) { // a running charge can still be stopped; CheckCard refuses the start
		t.Fatal("unknown")
	}
	if a, _ := e.CheckCard(ctx, c.UID); a.Status != "Blocked" {
		t.Fatalf("%+v", a)
	}
}
