package ocpp

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

// hookGate is a mutex that can give up when its context ends, plus what the last accepted start was.
type hookGate struct {
	ch   chan struct{}
	card int64
	at   time.Time
}

type connKey struct {
	cp   string
	conn int
}

func (s *Server) gate(k connKey) *hookGate {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gates == nil {
		s.gates = map[connKey]*hookGate{}
	}
	g := s.gates[k]
	if g == nil {
		g = &hookGate{ch: make(chan struct{}, 1)}
		s.gates[k] = g
	}
	return g
}

// StartByHook starts a charge with a card if a car is plugged in and nothing runs; it returns a store.Hook* result.
func (s *Server) StartByHook(ctx context.Context, cp string, connector int, cardID int64) (string, error) {
	g := s.gate(connKey{cp, connector})
	select {
	case g.ch <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-g.ch }()

	if !s.Online(cp) {
		return store.HookOffline, nil
	}
	card, err := s.St.GetCard(ctx, cardID)
	if err != nil {
		return "", err
	}
	if x, ok := s.St.RunningSession(ctx, cp, connector); ok {
		if strings.EqualFold(x.UID, card.UID) {
			return store.HookAlreadyStarted, nil
		}
		return store.HookBusy, nil
	}
	if !g.at.IsZero() && time.Since(g.at) < s.HookHold {
		if g.card == cardID {
			return store.HookAlreadyStarted, nil
		}
		return store.HookBusy, nil
	}
	c, err := s.St.GetCP(ctx, cp)
	if err != nil {
		return "", err
	}
	plugged := false
	for _, k := range c.Connectors {
		plugged = plugged || k.ID == connector && k.Status == "Preparing"
	}
	if !plugged {
		return store.HookNotPluggedIn, nil
	}
	a, err := s.St.CheckCard(ctx, card.UID)
	if err != nil {
		return "", err
	}
	if a.Status != "Accepted" {
		return store.HookCardRefused, nil
	}
	// a caller that hangs up must not lose the record of an accepted start
	_, err = s.simple(context.WithoutCancel(ctx), cp, "RemoteStartTransaction", map[string]any{"connectorId": connector, "idTag": card.UID}, "Accepted")
	var ce *CallError
	var se *store.Err
	switch {
	case err == nil:
		g.card, g.at = cardID, time.Now()
		return store.HookStarted, nil
	case err == ErrOffline || err == ErrTimeout:
		return store.HookOffline, nil
	case errors.As(err, &ce), errors.As(err, &se) && se.Code == 409:
		return store.HookRejected, nil
	}
	return "", err
}
