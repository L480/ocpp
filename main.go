package main

import (
	"context"
	"embed"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/L480/plugkeeper/internal/api"
	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/notify"
	"github.com/L480/plugkeeper/internal/ocpp"
	"github.com/L480/plugkeeper/internal/store"
	"github.com/L480/plugkeeper/internal/update"
)

//go:embed web
var webFS embed.FS

var version = "dev"

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func healthcheck(addr string) int {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	c := http.Client{Timeout: 3 * time.Second}
	r, err := c.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return 1
	}
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func main() {
	httpAddr := env("HTTP_LISTEN", ":8080")
	ocppAddr := env("OCPP_LISTEN", ":8887")
	if len(os.Args) > 1 && os.Args[1] == "-healthcheck" {
		os.Exit(healthcheck(httpAddr))
	}
	loc, err := time.LoadLocation(env("TZ", "Europe/Berlin"))
	if err != nil {
		log.Fatalf("TZ: %v", err)
	}
	logDays, err := strconv.Atoi(env("LOG_DAYS", "90"))
	if err != nil || logDays < 1 {
		log.Fatal("LOG_DAYS must be a positive number")
	}
	static, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatal(err)
	}
	if d := os.Getenv("WEB_DIR"); d != "" {
		static = os.DirFS(d)
	}
	st, err := store.Open(env("DATA_DIR", "/data"), loc)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	smtp, err := email.FromEnv(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	oc := &ocpp.Server{St: st}
	st.OnList = func() { oc.NotifyCardsChanged(false) }
	st.CheckList()
	nt := notify.New(st, smtp, oc.Online)
	_, port, _ := net.SplitHostPort(ocppAddr)
	var upd *update.Checker
	if os.Getenv("UPDATE_CHECK") != "false" {
		upd = update.New(version)
	}
	web := &api.Server{St: st, WB: oc, Version: version, Update: upd, OCPPPort: port, Static: static, AllowedHosts: splitList(os.Getenv("ALLOWED_HOSTS")), Notify: nt}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go oc.Maintain(ctx, logDays)
	go nt.Run(ctx, logDays)
	if upd != nil {
		go upd.Run(ctx)
	}

	servers := []*http.Server{
		{Addr: httpAddr, Handler: web.Handler(), ReadHeaderTimeout: 10 * time.Second, WriteTimeout: time.Minute},
		{Addr: ocppAddr, Handler: oc.Handler(), ReadHeaderTimeout: 10 * time.Second},
	}
	fail := make(chan error, len(servers))
	for _, s := range servers {
		go func() { fail <- s.ListenAndServe() }()
	}
	log.Printf("Plugkeeper %s: UI/API on %s, OCPP on %s, zone %s, email %v", version, httpAddr, ocppAddr, loc, smtp.Enabled())
	select {
	case <-ctx.Done():
	case err := <-fail:
		log.Printf("listener: %v", err)
	}
	sd, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(sd)
	}
	oc.Shutdown()
	if err := st.Close(); err != nil {
		log.Printf("close: %v", err)
	}
	log.Print("stopped")
}
