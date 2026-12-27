// fakesmtp is a throwaway SMTP server for demos and the e2e run. It accepts everything and lists the
// received messages as JSON on a small HTTP port. Plain text only, never use it as a real mail server.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"net"
	"net/http"
	"net/mail"
	"strings"

	"github.com/L480/plugkeeper/internal/smtptest"
)

func main() {
	smtpAddr := flag.String("smtp", "127.0.0.1:2525", "SMTP listen address")
	httpAddr := flag.String("http", "127.0.0.1:2580", "HTTP listen address for GET /messages and DELETE /messages")
	flag.Parse()
	s := &smtptest.Server{Mode: "none"}
	if err := s.Listen(*smtpAddr); err != nil {
		log.Fatal(err)
	}
	http.HandleFunc("/messages", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			s.Reset()
			w.WriteHeader(204)
			return
		}
		type out struct {
			From    string   `json:"from"`
			To      []string `json:"to"`
			Subject string   `json:"subject"`
			Raw     string   `json:"raw"`
		}
		l := []out{}
		for _, m := range s.Messages() {
			o := out{From: m.From, To: m.Rcpt, Raw: m.Data}
			if p, err := mail.ReadMessage(strings.NewReader(strings.ReplaceAll(m.Data, "\r\n", "\n"))); err == nil {
				o.Subject = p.Header.Get("Subject")
			}
			l = append(l, o)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(l)
	})
	log.Printf("fakesmtp: SMTP on %s, messages on http://%s/messages", s.Addr, *httpAddr)
	ln, err := net.Listen("tcp", *httpAddr)
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(http.Serve(ln, nil))
}
