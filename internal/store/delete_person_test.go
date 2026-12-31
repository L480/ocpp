package store

import (
	"testing"
	"time"
)

func (e *env) deletable(id int64) bool {
	e.t.Helper()
	l, err := e.ListPeople(ctx, true)
	e.must(err)
	for _, p := range l {
		if p.ID == id {
			return p.Deletable
		}
	}
	e.t.Fatalf("person %d is not listed", id)
	return false
}

// a person who never charged goes completely, and nobody inherits their id
func TestDeletePerson(t *testing.T) {
	e := newEnv(t)
	bob := e.person("Bob")
	bobCard := e.card("04D4E5F6", bob)
	anna := e.person("Anna")
	card := e.card("04A1B2C3", anna)
	from := e.now.AddDate(-1, 0, 0)
	e.price("default", 0, i64(3000), from)
	e.price("person", anna, i64(2000), from)
	e.price("card", card, i64(1000), from)
	e.price("card", bobCard, i64(1500), from)
	_, _, err := e.CreateHook(ctx, HookIn{Name: "Car", CP: "CP1", CardID: card})
	e.must(err)
	if !e.deletable(anna) {
		t.Fatal("not deletable without a session")
	}
	e.must(e.DeletePerson(ctx, anna))
	for q, want := range map[string]int{
		`SELECT count(*) FROM people`: 1, `SELECT count(*) FROM cards`: 1, `SELECT count(*) FROM card_owners`: 1,
		`SELECT count(*) FROM prices`: 2, `SELECT count(*) FROM start_hooks`: 0,
		`SELECT count(*) FROM changes WHERE entity='person' AND action='delete'`: 1,
	} {
		if n := e.count(q); n != want {
			t.Errorf("%s: %d, want %d", q, n, want)
		}
	}
	if r, _ := e.Authorize(ctx, "04A1B2C3", "CP1"); r.Status != "Invalid" {
		t.Fatalf("card of a deleted person: %+v", r)
	}
	mustErr(t, e.DeletePerson(ctx, anna), 404, "")
	if id := e.person("Anna"); id <= anna {
		t.Fatalf("id %d was given out again", id)
	}
	e.card("04A1B2C3", e.person("Carl")) // the card is free
}

func TestDeletePersonWithHistory(t *testing.T) {
	e := newEnv(t)
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	anna, bob := e.person("Anna"), e.person("Bob")
	card := e.card("04A1B2C3", anna)
	id := e.charge("04A1B2C3", 0, 1000, e.now)
	if e.deletable(anna) || !e.deletable(bob) {
		t.Fatal("deletable is wrong")
	}
	mustErr(t, e.DeletePerson(ctx, anna), 409, "Anna")
	// neither ignoring the session nor giving it to someone else makes it undone
	e.must(e.ignore(id))
	mustErr(t, e.DeletePerson(ctx, anna), 409, "Anna")
	d, err := e.SessionDetail(ctx, id)
	e.must(err)
	e.must(e.RestoreSession(ctx, id, d.Version))
	e.must(e.update(id, SessionPatch{PersonID: Opt[int64]{true, i64(bob)}}))
	mustErr(t, e.DeletePerson(ctx, anna), 409, "Anna")
	mustErr(t, e.DeletePerson(ctx, bob), 409, "Bob")

	// a card that charged for Anna and now belongs to someone who never used it: the session keeps its person and card name
	e.must(e.update(id, SessionPatch{PersonID: Opt[int64]{true, i64(anna)}}))
	e.must(e.UpdateCard(ctx, card, CardPatch{Label: ptr("Fob")}))
	before := e.session(id)
	e.now = e.now.Add(48 * time.Hour)
	carl := e.person("Carl")
	e.must(e.UpdateCard(ctx, card, CardPatch{PersonID: &carl}))
	e.must(e.DeletePerson(ctx, carl))
	if x := e.session(id); x.PersonName != "Anna" || x.CardLabel != before.CardLabel {
		t.Fatalf("%+v", x)
	}
}

// a channel for one person must not turn into one for everybody
func TestDeletePersonInChannelFilter(t *testing.T) {
	e := newEnv(t)
	anna, bob := e.person("Anna"), e.person("Bob")
	c := Channel{Name: "Both", Type: "email", Enabled: true, PersonIDs: []int64{anna, bob}}
	id, err := e.SaveChannel(ctx, c)
	e.must(err)
	e.must(e.DeletePerson(ctx, anna))
	got, err := e.GetChannel(ctx, id)
	e.must(err)
	if len(got.PersonIDs) != 1 || got.PersonIDs[0] != bob {
		t.Fatalf("%+v", got)
	}
	mustErr(t, e.DeletePerson(ctx, bob), 409, "Both")
}

// the price of a card goes with the card, so it must not be deleted while another person has unbilled sessions with it
func TestDeletePersonKeepsPricesOfOthersSessions(t *testing.T) {
	e := newEnv(t)
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	anna := e.person("Anna")
	card := e.card("04A1B2C3", anna)
	e.price("card", card, i64(1000), e.now.AddDate(-1, 0, 0))
	e.charge("04A1B2C3", 0, 1000, e.now)
	e.now = e.now.Add(48 * time.Hour)
	ben := e.person("Ben")
	e.must(e.UpdateCard(ctx, card, CardPatch{PersonID: &ben}))
	mustErr(t, e.DeletePerson(ctx, ben), 409, "archive Ben instead")
	e.must(e.UpdateCard(ctx, card, CardPatch{Archived: ptr(true)}))
	mustErr(t, e.DeletePerson(ctx, ben), 409, "archive Ben instead")
}
