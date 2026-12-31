package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type gh struct {
	*httptest.Server
	body   atomic.Value
	status atomic.Int32
	calls  atomic.Int32
	agent  atomic.Value
}

func newGH(t *testing.T, body string) *gh {
	g := &gh{}
	g.body.Store(body)
	g.status.Store(200)
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.calls.Add(1)
		g.agent.Store(r.Header.Get("User-Agent"))
		w.WriteHeader(int(g.status.Load()))
		_, _ = w.Write([]byte(g.body.Load().(string)))
	}))
	t.Cleanup(g.Close)
	return g
}

func check(g *gh, version string) *Checker {
	c := New(version)
	c.APIURL = g.URL
	c.Check(context.Background())
	return c
}

func TestNewerVersionIsOffered(t *testing.T) {
	for _, tc := range []struct{ running, tag, want string }{
		{"0.9.0", "v0.10.0", "0.10.0"},
		{"0.9.0", "v0.9.1", "0.9.1"},
		{"0.9.0", "v1.0.0", "1.0.0"},
		{"0.9.0", "v0.9.0", ""},
		{"0.9.1", "v0.9.0", ""},
		{"0.10.0", "v0.9.0", ""},
		{"0.9.0", "v0.9", ""},
		{"0.9.0", "0.10.0", ""},
		{"0.9.0", "v0.10.0-rc1", ""},
		{"0.9.0", "v1.0.0+build", ""},
		{"0.9.0", "latest", ""},
	} {
		g := newGH(t, `{"tag_name":"`+tc.tag+`"}`)
		v, url := check(g, tc.running).Available()
		if v != tc.want {
			t.Errorf("%s vs %s: got %q, want %q", tc.running, tc.tag, v, tc.want)
		}
		if tc.want != "" && url != "https://github.com/L480/plugkeeper/releases/tag/v"+tc.want {
			t.Errorf("url %q", url)
		}
	}
}

func TestOnlyTheTagIsUsed(t *testing.T) {
	g := newGH(t, `{"tag_name":"v0.10.0","html_url":"https://evil.example/x"}`)
	if _, url := check(g, "0.9.0").Available(); url != "https://github.com/L480/plugkeeper/releases/tag/v0.10.0" {
		t.Fatal(url)
	}
	if g.agent.Load() != "plugkeeper" {
		t.Fatalf("user agent %q", g.agent.Load())
	}
}

func TestErrorKeepsTheLastResult(t *testing.T) {
	g := newGH(t, `{"tag_name":"v0.10.0"}`)
	c := check(g, "0.9.0")
	g.status.Store(500)
	c.Check(context.Background())
	c.Check(context.Background())
	if v, _ := c.Available(); v != "0.10.0" {
		t.Fatal("lost the result")
	}
	g.body.Store(`not json`)
	g.status.Store(200)
	c.Check(context.Background())
	if v, _ := c.Available(); v != "0.10.0" {
		t.Fatal("lost the result on bad json")
	}
	g.body.Store(`{"tag_name":"v0.9.0"}`)
	c.Check(context.Background())
	if v, _ := c.Available(); v != "" {
		t.Fatal("success does not replace it")
	}
}

func TestDevSendsNothing(t *testing.T) {
	g := newGH(t, `{"tag_name":"v0.10.0"}`)
	for _, v := range []string{"dev", "", "0.9", "v0.9.0", "0.9.0-rc1"} {
		c := New(v)
		c.APIURL = g.URL
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Run(ctx)
		if c.Enabled() {
			t.Errorf("%q enabled", v)
		}
	}
	if g.calls.Load() != 0 {
		t.Fatalf("%d requests", g.calls.Load())
	}
}

func TestRunAsksAtOnce(t *testing.T) {
	g := newGH(t, `{"tag_name":"v0.10.0"}`)
	c := New("0.9.0")
	c.APIURL = g.URL
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	for i := 0; i < 200 && func() bool { v, _ := c.Available(); return v == "" }(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if v, _ := c.Available(); v != "0.10.0" || g.calls.Load() != 1 {
		t.Fatalf("%q after %d requests", v, g.calls.Load())
	}
}

func TestNilCheckerOffersNothing(t *testing.T) {
	var c *Checker
	if v, _ := c.Available(); v != "" {
		t.Fatal(v)
	}
}
