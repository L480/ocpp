package api

import (
	"encoding/json"
	"testing"
)

func TestWebhookCredentialsStayWithTheirServer(t *testing.T) {
	e := newEnv(t)
	var ch struct {
		ID int64 `json:"id"`
	}
	body := map[string]any{"name": "hook", "type": "webhook", "events": []string{"card.rejected"}, "persons": "all", "config": map[string]any{
		"url": "https://hooks.example.org/a", "headers": map[string]string{"Authorization": "Bearer xyz"}, "secret": "topsecret"}}
	code, b := e.do("POST", "/api/v1/notifications/channels", body)
	if code != 201 && code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	_ = json.Unmarshal(b, &ch)
	url := "/api/v1/notifications/channels/" + itoa(ch.ID)
	put := func(u string, cfg map[string]any) int {
		cfg["url"] = u
		c, _ := e.do("PUT", url, map[string]any{"name": "hook", "type": "webhook", "events": []string{"card.rejected"}, "config": cfg})
		return c
	}
	if c := put("https://hooks.example.org/other-path", map[string]any{}); c != 200 { // same origin: credentials stay
		t.Fatalf("same origin: %d", c)
	}
	for _, u := range []string{"https://evil.example.net/a", "http://hooks.example.org/a", "https://hooks.example.org:8443/a"} {
		if c := put(u, map[string]any{"headers": map[string]string{}, "secret": ""}); c != 400 { // even with the credentials emptied
			t.Fatalf("%s: %d", u, c)
		}
	}
	// the type cannot change either, which used to leave the old credentials on a new destination
	c, _ := e.do("PUT", url, map[string]any{"name": "hook", "type": "email", "events": []string{"card.rejected"}, "config": map[string]any{"to": []string{"a@example.org"}, "url": "https://evil.example.net/a"}})
	if c != 400 {
		t.Fatalf("type change: %d", c)
	}
	// deleting is a soft delete: the id is never handed out again
	if c, _ := e.do("DELETE", url, nil); c != 200 && c != 204 {
		t.Fatalf("delete: %d", c)
	}
	_, b2 := e.do("POST", "/api/v1/notifications/channels", map[string]any{"name": "hook", "type": "webhook", "events": []string{"card.rejected"}, "persons": "all", "config": map[string]any{"url": "https://hooks.example.org/a"}})
	var again struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(b2, &again)
	if again.ID == 0 || again.ID == ch.ID {
		t.Fatalf("channel id reused: %d %d", ch.ID, again.ID)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

// P1-2: a stored person filter survives an edit that does not mention it; broadening needs an explicit "all"
func TestChannelPersonFilter(t *testing.T) {
	e := newEnv(t)
	mk := func(persons any) (int, []byte) {
		b := map[string]any{"name": "email", "type": "email", "events": []string{"session.started"}, "config": map[string]any{"to": []string{"a@example.org"}}}
		if persons != nil {
			b["persons"] = persons
		}
		return e.do("POST", "/api/v1/notifications/channels", b)
	}
	if c, _ := mk(nil); c != 400 {
		t.Fatalf("no choice: %d", c)
	}
	if c, _ := mk([]int64{}); c != 400 {
		t.Fatalf("empty list: %d", c)
	}
	if c, _ := mk("everyone"); c != 400 {
		t.Fatalf("junk: %d", c)
	}
	c, b := mk([]int64{42}) // an id that is not in any list (archived or gone) is kept as it is
	if c != 201 {
		t.Fatalf("%d %s", c, b)
	}
	var ch struct {
		ID        int64   `json:"id"`
		PersonIDs []int64 `json:"person_ids"`
	}
	_ = json.Unmarshal(b, &ch)
	url := "/api/v1/notifications/channels/" + itoa(ch.ID)
	edit := map[string]any{"name": "renamed", "type": "email", "events": []string{"session.started"}, "config": map[string]any{"to": []string{"a@example.org"}}}
	if c, b := e.do("PUT", url, edit); c != 200 {
		t.Fatalf("%d %s", c, b)
	}
	_, b = e.do("GET", url, nil)
	_ = json.Unmarshal(b, &ch)
	if len(ch.PersonIDs) != 1 || ch.PersonIDs[0] != 42 {
		t.Fatalf("the filter was lost: %s", b)
	}
	edit["persons"] = []int64{}
	if c, _ := e.do("PUT", url, edit); c != 400 {
		t.Fatalf("empty list on edit: %d", c)
	}
	edit["persons"] = "all"
	if c, _ := e.do("PUT", url, edit); c != 200 {
		t.Fatalf("all: %d", c)
	}
	_, b = e.do("GET", url, nil)
	_ = json.Unmarshal(b, &ch)
	if len(ch.PersonIDs) != 0 {
		t.Fatalf("%s", b)
	}
}
