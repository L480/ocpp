package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

// putTariff takes what evcc's GET /api/tariff/grid returns. Unknown fields are ignored on purpose, so that answer can be piped in
// even after evcc adds one.
func (s *Server) putTariff(r *http.Request) (any, error) {
	var b struct {
		Rates []struct {
			Start *string  `json:"start"`
			End   *string  `json:"end"`
			Value *float64 `json:"value"`
		} `json:"rates"`
	}
	d := json.NewDecoder(r.Body)
	if err := d.Decode(&b); err != nil {
		var mb *http.MaxBytesError
		if errors.As(err, &mb) {
			return nil, err
		}
		if errors.Is(err, io.EOF) {
			return nil, store.Bad("Send {\"rates\":[{\"start\":…,\"end\":…,\"value\":…}]}")
		}
		return nil, store.Bad("Invalid request: %v", err)
	}
	in := make([]store.RateIn, len(b.Rates))
	for i, x := range b.Rates {
		if x.Start == nil {
			return nil, store.Bad("Rate %d: start is missing", i+1)
		}
		if x.Value == nil {
			return nil, store.Bad("Rate %d: value is missing", i+1)
		}
		t, err := time.Parse(time.RFC3339, *x.Start)
		if err != nil {
			return nil, store.Bad("Rate %d: start is not an RFC 3339 time", i+1)
		}
		in[i] = store.RateIn{Start: t, Value: *x.Value}
		if x.End != nil {
			e, err := time.Parse(time.RFC3339, *x.End)
			if err != nil {
				return nil, store.Bad("Rate %d: end is not an RFC 3339 time", i+1)
			}
			in[i].End = &e
		}
	}
	res, err := s.St.PutTariff(r.Context(), in)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "changed": res.Changed, "until": res.Until}, nil
}

func (s *Server) tariff(r *http.Request) (any, error) {
	var from, to *time.Time
	if v := r.URL.Query().Get("from"); v != "" {
		t, err := store.ParseWhen(v, s.St.Loc, false)
		if err != nil {
			return nil, err
		}
		from = &t
	}
	if v := r.URL.Query().Get("to"); v != "" {
		t, err := store.ParseWhen(v, s.St.Loc, true)
		if err != nil {
			return nil, err
		}
		t = t.Add(time.Second)
		to = &t
	}
	return s.St.Tariff(r.Context(), from, to)
}

func (s *Server) deleteTariff(r *http.Request) (any, error) {
	from := s.St.Now()
	if v := r.URL.Query().Get("from"); v != "" {
		t, err := store.ParseWhen(v, s.St.Loc, false)
		if err != nil {
			return nil, err
		}
		from = t
	}
	return map[string]bool{"ok": true}, s.St.DeleteTariff(r.Context(), from)
}
