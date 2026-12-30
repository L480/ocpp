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
	link time.Time // when a charging link last sent a command, whatever came of it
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

// enter waits for the gate of a connector; the caller has to call the returned function.
func (s *Server) enter(ctx context.Context, k connKey) (*hookGate, func(), error) {
	g := s.gate(k)
	select {
	case g.ch <- struct{}{}:
		return g, func() { <-g.ch }, nil
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

// StartByHook starts a charge with a card if nothing runs; it returns a store.Hook* result. Available is good enough, not every
// charger reports a car on the cable. Finishing is not: a late call must not restart a car that is done.
func (s *Server) StartByHook(ctx context.Context, cp string, connector int, cardID int64) (string, error) {
	g, leave, err := s.enter(ctx, connKey{cp, connector})
	if err != nil {
		return "", err
	}
	defer leave()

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
	ready := false
	for _, k := range c.Connectors {
		ready = ready || k.ID == connector && (k.Status == "Preparing" || k.Status == "Available")
	}
	if !ready {
		return store.HookNotPluggedIn, nil
	}
	a, err := s.St.CheckCard(ctx, card.UID)
	if err != nil {
		return "", err
	}
	if a.Status != "Accepted" {
		return store.HookCardRefused, nil
	}
	return s.sendStart(ctx, g, cp, connector, card, store.CurrentChange{})
}

// sendStart sends the command and remembers an accepted start in the gate, which the caller holds.
func (s *Server) sendStart(ctx context.Context, g *hookGate, cp string, connector int, card store.Card, ch store.CurrentChange) (string, error) {
	// a caller that hangs up must not lose the record of an accepted start
	ctx = context.WithoutCancel(ctx)
	k := connKey{cp, connector}
	p := s.setPending(ctx, k, card.UID, ch)
	_, err := s.simple(ctx, cp, "RemoteStartTransaction", map[string]any{"connectorId": connector, "idTag": card.UID}, "Accepted")
	if err != nil {
		s.dropPending(k, p)
	}
	if err == nil {
		g.card, g.at = card.ID, time.Now()
	}
	return result(err, store.HookStarted)
}

func result(err error, accepted string) (string, error) {
	var ce *CallError
	var se *store.Err
	switch {
	case err == nil:
		return accepted, nil
	case err == ErrOffline || err == ErrTimeout:
		return store.HookOffline, nil
	case errors.As(err, &ce), errors.As(err, &se) && se.Code == 409:
		return store.HookRejected, nil
	}
	return "", err
}
