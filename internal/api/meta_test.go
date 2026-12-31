package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/notify"
	"github.com/L480/plugkeeper/internal/update"
)

func metaUpdate(t *testing.T, u *update.Checker) any {
	t.Helper()
	e := newEnv(t)
	api := &Server{St: e.st, WB: &fakeWB{}, Version: "0.9.0", Update: u, Notify: notify.New(e.st, email.Config{}, nil)}
	srv := httptest.NewServer(api.Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/v1/meta")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	v, ok := m["update"]
	if !ok {
		t.Fatal("no update key")
	}
	return v
}

func TestMetaTellsAboutAnUpdate(t *testing.T) {
	if v := metaUpdate(t, nil); v != nil {
		t.Fatalf("without a checker: %v", v)
	}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name":"v0.10.0"}`))
	}))
	defer gh.Close()
	u := update.New("0.9.0")
	u.APIURL = gh.URL
	if v := metaUpdate(t, u); v != nil {
		t.Fatalf("before the first check: %v", v)
	}
	u.Check(bg)
	m, _ := metaUpdate(t, u).(map[string]any)
	if m["version"] != "0.10.0" || m["url"] != "https://github.com/L480/plugkeeper/releases/tag/v0.10.0" {
		t.Fatalf("%v", m)
	}
	same := update.New("0.10.0")
	same.APIURL = gh.URL
	same.Check(bg)
	if v := metaUpdate(t, same); v != nil {
		t.Fatalf("same version: %v", v)
	}
}
