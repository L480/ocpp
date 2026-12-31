package ocpp

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

const (
	linkHold  = 30 * time.Second // after an accepted start: starting and stopping in turns wears out the contactor
	linkPause = 3 * time.Second  // between two commands of links
)

// StartByLink starts a charge for the holder of a charging link; it returns a store.Hook* or store.Link* result.
// It does not ask for Preparing: not every charger reports a car on the
// cable before a card is used. Without a car the charger gives up after its ConnectionTimeOut.
func (s *Server) StartByLink(ctx context.Context, cp string, card store.Card, ch store.CurrentChange) (string, error) {
	if err := s.prepareChoice(ctx, cp, card.UID, ch); err != nil {
		var se *store.Err
		if errors.As(err, &se) && se.Code == 409 {
			return store.HookRejected, nil
		}
		return "", err
	}
	g, leave, err := s.enter(ctx, connKey{cp, 1})
	if err != nil {
		return "", err
	}
	defer leave()
	if !s.Online(cp) {
		return store.HookOffline, nil
	}
	if x, ok := s.St.RunningSession(ctx, cp, 1); ok {
		if strings.EqualFold(x.UID, card.UID) {
			return store.HookAlreadyStarted, nil
		}
		return store.HookBusy, nil
	}
	if time.Since(g.at) < s.LinkHold || time.Since(g.link) < s.LinkPause {
		return store.LinkWait, nil
	}
	a, err := s.St.CheckCard(ctx, card.UID)
	if err != nil {
		return "", err
	}
	if a.Status != "Accepted" {
		return store.HookCardRefused, nil
	}
	g.link = time.Now()
	return s.sendStart(ctx, g, cp, 1, card, ch)
}

// StopByLink stops the running session of the link's own card, never one of another card.
func (s *Server) StopByLink(ctx context.Context, cp string, card store.Card) (string, error) {
	g, leave, err := s.enter(ctx, connKey{cp, 1})
	if err != nil {
		return "", err
	}
	defer leave()
	x, ok := s.St.RunningSession(ctx, cp, 1)
	if !ok || !strings.EqualFold(x.UID, card.UID) {
		return store.LinkNotRunning, nil
	}
	if !s.Online(cp) {
		return store.HookOffline, nil
	}
	if time.Since(g.link) < s.LinkPause {
		return store.LinkWait, nil
	}
	g.link = time.Now()
	_, err = s.simple(context.WithoutCancel(ctx), cp, "RemoteStopTransaction", map[string]any{"transactionId": x.ID}, "Accepted")
	return result(err, store.LinkStopped)
}

// ChangeByLink changes the current of the running session of the link's own card.
func (s *Server) ChangeByLink(ctx context.Context, cp string, card store.Card, ch store.CurrentChange) (string, error) {
	g, leave, err := s.enter(ctx, connKey{cp, 1})
	if err != nil {
		return "", err
	}
	defer leave()
	x, ok := s.St.RunningSession(ctx, cp, 1)
	if !ok || !strings.EqualFold(x.UID, card.UID) {
		return store.LinkNotRunning, nil
	}
	if !s.Online(cp) {
		return store.HookOffline, nil
	}
	if ch.StopAfter.Set {
		return "", store.Bad("Use stop-after for this")
	}
	j, err := s.St.CurrentJob(ctx, x.ID)
	if err != nil {
		return "", err
	}
	if _, err := j.Rule.Apply(ch); err != nil {
		return "", err
	}
	if time.Since(g.link) < s.LinkPause {
		return store.LinkWait, nil
	}
	g.link = time.Now()
	_, err = s.SetCurrent(context.WithoutCancel(ctx), cp, x.ID, ch)
	return result(err, store.LinkChanged)
}

// StopAfterByLink sets or removes the energy after which the session of the link's own card is stopped. Only the backend stores it,
// so it works while the charger is offline and needs no pause between calls.
func (s *Server) StopAfterByLink(ctx context.Context, cp string, card store.Card, ch store.CurrentChange) (string, error) {
	if ch.Chosen.Set || ch.IgnoreSchedule != nil {
		return "", store.Bad("Only stop_after_wh is allowed")
	}
	x, ok := s.St.RunningSession(ctx, cp, 1)
	if !ok || !strings.EqualFold(x.UID, card.UID) {
		return store.LinkNotRunning, nil
	}
	if err := s.St.SetStopAfter(ctx, cp, x.ID, ch.StopAfter.V); err != nil {
		return "", err
	}
	return store.LinkChanged, nil
}
