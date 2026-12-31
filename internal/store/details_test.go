package store

import (
	"strings"
	"testing"
	"time"
)

// The details below the name are frozen with the statement like the name itself.
func TestStatementKeepsItsDetails(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	e.charge("AB12", 0, 10000, e.now.Add(-5*time.Hour))
	set := func(v string) error { return e.UpdatePerson(ctx, p, PersonPatch{Details: &v}) }
	if err := set(" Employee 4711 \r\nMusterstraße 1\n"); err != nil {
		t.Fatal(err)
	}
	st, err := e.CreateStatement(ctx, p, "2026-12-31", "")
	if err != nil || st.Details != "Employee 4711\nMusterstraße 1" {
		t.Fatalf("%q %v", st.Details, err)
	}
	if err := set("Employee 4712"); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.GetStatement(ctx, st.ID); got.Details != st.Details {
		t.Fatalf("the statement changed: %q", got.Details)
	}
	for _, bad := range []string{strings.Repeat("ä", 301), "1\n2\n3\n4\n5\n6"} {
		if err := set(bad); err == nil || !strings.Contains(err.Error(), "300 characters and 5 lines") {
			t.Fatalf("%q: %v", bad, err)
		}
		if _, err := e.CreatePerson(ctx, PersonIn{Name: "Ben", Details: bad}); err == nil {
			t.Fatal("a new person takes any details")
		}
	}
	if err := set(strings.Repeat("ä", 300)); err != nil {
		t.Fatal(err)
	}
	id, err := e.CreatePerson(ctx, PersonIn{Name: "Ben", Details: "Employee 1"})
	if err != nil {
		t.Fatal(err)
	}
	all, err := e.ListPeople(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range all {
		if x.ID == id && x.Details != "Employee 1" {
			t.Fatalf("%q", x.Details)
		}
	}
}
