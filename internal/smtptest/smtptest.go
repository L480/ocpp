// Package smtptest is a small SMTP server for tests and the e2e run: it records what it receives.
package smtptest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"math/big"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"time"
)

type Message struct {
	From string
	Rcpt []string
	Data string
}

type Server struct {
	Addr     string
	Mode     string // starttls, tls, none
	User     string // when set, AUTH PLAIN is required
	Pass     string
	NoTLS    bool // starttls mode without offering STARTTLS
	CertPool *x509.CertPool

	// failure scripting: a non-empty return is sent as the reply line
	OnRcpt func(addr string) string
	OnData func() string
	// DropAfterData accepts the message and closes the connection without the final answer
	DropAfterData bool

	mu    sync.Mutex
	msgs  []Message
	datas int
	ln    net.Listener
	cert  tls.Certificate
}

func Start(mode string) (*Server, error) {
	s := &Server{Mode: mode}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	s.cert = tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	crt, _ := x509.ParseCertificate(der)
	s.CertPool = x509.NewCertPool()
	s.CertPool.AddCert(crt)
	return s, s.Listen("127.0.0.1:0")
}

func (s *Server) Listen(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if s.Mode == "tls" {
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{s.cert}})
	}
	s.ln, s.Addr = ln, ln.Addr().String()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return nil
}

func (s *Server) Close() { s.ln.Close() }

// Configure changes behaviour between connections without racing the serving goroutines.
func (s *Server) Configure(f func(*Server)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

type opts struct {
	user, pass string
	noTLS      bool
	onRcpt     func(string) string
	onData     func() string
	drop       bool
}

func (s *Server) opts() opts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return opts{s.User, s.Pass, s.NoTLS, s.OnRcpt, s.OnData, s.DropAfterData}
}

func (s *Server) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Message(nil), s.msgs...)
}

// Reset forgets the received messages.
func (s *Server) Reset() {
	s.mu.Lock()
	s.msgs = nil
	s.mu.Unlock()
}

// DataCommands counts DATA commands, whether or not the message was accepted.
func (s *Server) DataCommands() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.datas
}

func (s *Server) serve(c net.Conn) {
	o := s.opts()
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	var tp *textproto.Conn
	setup := func(c net.Conn) { tp = textproto.NewConn(c) }
	setup(c)
	say := func(f string, a ...any) { _ = tp.PrintfLine(f, a...) }
	say("220 localhost ready")
	secure := s.Mode == "tls"
	authed := o.user == ""
	var cur Message
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		cmd := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			_ = tp.PrintfLine("250-localhost")
			if s.Mode == "starttls" && !secure && !o.noTLS {
				_ = tp.PrintfLine("250-STARTTLS")
			}
			if o.user != "" {
				_ = tp.PrintfLine("250-AUTH PLAIN")
			}
			say("250 8BITMIME")
		case cmd == "STARTTLS":
			say("220 go ahead")
			t := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{s.cert}})
			if err := t.Handshake(); err != nil {
				return
			}
			c, secure = t, true
			setup(t)
		case strings.HasPrefix(cmd, "AUTH PLAIN"):
			f := strings.Fields(line)
			raw, _ := base64.StdEncoding.DecodeString(f[len(f)-1])
			p := strings.Split(string(raw), "\x00")
			if len(p) == 3 && p[1] == o.user && p[2] == o.pass {
				authed = true
				say("235 ok")
			} else {
				say("535 authentication failed")
			}
		case strings.HasPrefix(cmd, "MAIL FROM:"):
			if !authed {
				say("530 authentication required")
				continue
			}
			cur = Message{From: addr(line)}
			say("250 ok")
		case strings.HasPrefix(cmd, "RCPT TO:"):
			a := addr(line)
			if o.onRcpt != nil {
				if r := o.onRcpt(a); r != "" {
					say("%s", r)
					continue
				}
			}
			cur.Rcpt = append(cur.Rcpt, a)
			say("250 ok")
		case cmd == "DATA":
			s.mu.Lock()
			s.datas++
			s.mu.Unlock()
			if o.onData != nil {
				if r := o.onData(); r != "" {
					say("%s", r)
					continue
				}
			}
			say("354 end with <CRLF>.<CRLF>")
			b, err := tp.ReadDotBytes()
			if err != nil {
				return
			}
			cur.Data = string(b)
			s.mu.Lock()
			s.msgs = append(s.msgs, cur)
			s.mu.Unlock()
			if o.drop {
				return
			}
			say("250 queued")
		case cmd == "RSET":
			cur = Message{}
			say("250 ok")
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("502 not implemented")
		}
	}
}

func addr(line string) string {
	i := strings.Index(line, "<")
	j := strings.Index(line, ">")
	if i < 0 || j < i {
		return strings.TrimSpace(line[strings.Index(line, ":")+1:])
	}
	return line[i+1 : j]
}
