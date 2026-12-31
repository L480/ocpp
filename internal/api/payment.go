package api

import (
	"net/http"

	"github.com/L480/plugkeeper/internal/notify"
	"github.com/L480/plugkeeper/internal/payment"
	"github.com/L480/plugkeeper/internal/store"
)

func (s *Server) payment(r *http.Request) (any, error) {
	p := s.St.Payment(r.Context())
	return p, nil
}

func (s *Server) putPayment(r *http.Request) (any, error) {
	var b store.Payment
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	return s.St.SetPayment(r.Context(), b)
}

// statementPDF writes the file itself: it is not JSON.
func (s *Server) statementPDF(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	st, err := s.St.GetStatement(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	n, err := s.svc()
	if err != nil {
		writeErr(w, err)
		return
	}
	b, err := n.StatementPDF(r.Context(), st)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `inline; filename="`+notify.PDFName(st)+`"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

func (s *Server) statementQR(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	st, err := s.St.GetStatement(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	n, err := s.svc()
	if err != nil {
		writeErr(w, err)
		return
	}
	p := n.PayBlock(r.Context(), st)
	if p == nil {
		writeErr(w, store.ErrNotFound)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(payment.SVG(p.Matrix)))
}
