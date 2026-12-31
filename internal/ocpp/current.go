package ocpp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

// phaseValue stores a per-phase current or voltage of a reading in s; it returns whether it kept one.
// No phase, line-to-line phases and negative or absurd values are skipped.
func phaseValue(s *store.Sample, meas, phase, unit string, v float64) bool {
	k := -1
	switch strings.ToUpper(phase) {
	case "L1", "L1-N":
		k = 0
	case "L2", "L2-N":
		k = 1
	case "L3", "L3-N":
		k = 2
	}
	if k < 0 || v < 0 || v > 1000 {
		return false
	}
	w := int64(v*1000 + 0.5)
	if strings.EqualFold(meas, "Current.Import") {
		if unit != "" && unit != "a" {
			return false
		}
		s.CurrentMA[k] = &w
		return true
	}
	if unit != "" && unit != "v" {
		return false
	}
	s.VoltageMV[k] = &w
	return true
}

// smartSupported: a charger that lists its feature profiles without SmartCharging gets nothing sent; no list means try.
func smartSupported(keys []store.ConfigKey) bool {
	v, ok := cfgValue(keys, "SupportedFeatureProfiles")
	if !ok {
		return true
	}
	for _, p := range strings.Split(v, ",") {
		if eq(p, "SmartCharging") {
			return true
		}
	}
	return false
}

func cfgInt(keys []store.ConfigKey, name string, def int) int {
	if v, ok := cfgValue(keys, name); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return def
}

// maxPeriods is how many periods a profile may have: what the charger says, 3 without a statement, never more than 5.
func maxPeriods(keys []store.ConfigKey) int {
	return min(max(cfgInt(keys, "ChargingScheduleMaxPeriods", 3), 1), 5)
}

// SmartCharging tells whether current limits can be sent to the charger.
func (s *Server) SmartCharging(cp string, keys []store.ConfigKey) bool {
	if !smartSupported(keys) {
		return false
	}
	s.mu.Lock()
	c := s.conns[cp]
	s.mu.Unlock()
	return c == nil || !c.cs.noSmart.Load()
}

type curEntry struct {
	key      string // the content the charger last accepted
	accepted bool
	state    string
	rejKey   string // the content that was refused, and how often in a row
	rejN     int

	at       time.Time // when the charger accepted the profile; the check of the limit starts from there
	checks   int       // answers since then that were higher than wanted
	done     bool      // the limit was checked and is fine
	reported *float64  // what the charger says it applies
}

// curState is what one connection knows about the profiles it sent; mu serialises everything that talks to the charger about them.
type curState struct {
	mu      sync.Mutex
	stMu    sync.Mutex // guards m, so a view never waits for a slow charger
	m       map[int64]*curEntry
	noSmart atomic.Bool // the charger answered that it does not know the command
	single  atomic.Bool // the charger refused a profile with several periods once

	noComposite atomic.Bool // the charger does not know GetCompositeSchedule
}

func (s *curState) entry(id int64) *curEntry {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	if s.m == nil {
		s.m = map[int64]*curEntry{}
	}
	e := s.m[id]
	if e == nil {
		e = &curEntry{state: "pending"}
		s.m[id] = e
	}
	return e
}

func (s *curState) set(id int64, f func(*curEntry)) {
	e := s.entry(id)
	s.stMu.Lock()
	f(e)
	s.stMu.Unlock()
}

func (s *curState) state(id int64) string {
	if s.noSmart.Load() {
		return "not_supported"
	}
	s.stMu.Lock()
	defer s.stMu.Unlock()
	if e := s.m[id]; e != nil {
		return e.state
	}
	return "pending"
}

func (s *curState) get(id int64) curEntry {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	if e := s.m[id]; e != nil {
		return *e
	}
	return curEntry{}
}

// defState is the state of the charger's maximum: wanted is the value of max_a.
func (s *curState) defState(wanted string) string {
	if s.noSmart.Load() {
		return "not_supported"
	}
	e := s.get(defaultKey)
	switch {
	case e.accepted && e.key == wanted:
		return "applied"
	case e.state == "rejected" && e.rejKey == wanted:
		return "rejected"
	}
	return "pending"
}

func (s *curState) forget(keep map[int64]bool) {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	for id := range s.m {
		if !keep[id] {
			delete(s.m, id)
		}
	}
}

// CurrentState is what the charger has of the current of a session: pending, applied, rejected or not_supported.
func (s *Server) CurrentState(cp string, session int64) string {
	s.mu.Lock()
	c := s.conns[cp]
	s.mu.Unlock()
	if c == nil {
		return "pending"
	}
	return c.cs.state(session)
}

// CurrentReported is what the charger says it applies for a session, nil = unknown.
func (s *Server) CurrentReported(cp string, session int64) *int64 {
	c := s.conn(cp)
	if c == nil {
		return nil
	}
	if r := c.cs.get(session).reported; r != nil {
		v := int64(math.Round(*r))
		return &v
	}
	return nil
}

// DefaultState is what the charger has of its maximum: "" without one, else pending, applied, rejected or not_supported. Offline is pending.
func (s *Server) DefaultState(cp string, keys []store.ConfigKey, max *int64) string {
	switch c := s.conn(cp); {
	case max == nil:
		return ""
	case !smartSupported(keys):
		return "not_supported"
	case c == nil:
		return "pending"
	default:
		return c.cs.defState(strconv.FormatInt(*max, 10))
	}
}

func segKey(segs []store.Segment) string {
	var b strings.Builder
	for i, s := range segs {
		if i == 0 {
			fmt.Fprintf(&b, "%d", s.Amps) // the first one always starts now
		} else {
			fmt.Fprintf(&b, "|%d@%d", s.Amps, s.From.Unix())
		}
	}
	return b.String()
}

// clearKey stands for "no profile" where refusals are counted.
const clearKey = "clear"

type outcome int

const (
	oApplied outcome = iota
	oRejected
	oUnsupported
	oPending
)

// setProfile sends one TxProfile for the session.
func (c *conn) setProfile(ctx context.Context, j store.CurrentJob, segs []store.Segment, keys []store.ConfigKey) (outcome, error) {
	start := c.srv.St.Now().Add(-time.Minute).Truncate(time.Second)
	periods := make([]map[string]any, len(segs))
	for i, s := range segs {
		off := 0
		if i > 0 {
			off = int(s.From.Sub(start) / time.Second)
		}
		periods[i] = map[string]any{"startPeriod": off, "limit": s.Amps}
	}
	req := map[string]any{"connectorId": j.Connector, "csChargingProfiles": map[string]any{
		"chargingProfileId": j.Connector, "transactionId": j.SessionID, "stackLevel": max(cfgInt(keys, "ChargeProfileMaxStackLevel", 0), 0),
		"chargingProfilePurpose": "TxProfile", "chargingProfileKind": "Absolute",
		"chargingSchedule": map[string]any{"startSchedule": ocppTime(start), "chargingRateUnit": "A", "chargingSchedulePeriod": periods}}}
	return c.callProfile(ctx, req)
}

// callProfile sends SetChargingProfile and sorts the answer.
func (c *conn) callProfile(ctx context.Context, req map[string]any) (outcome, error) {
	var r statusResp
	err := c.Call(ctx, "SetChargingProfile", req, &r)
	var ce *CallError
	switch {
	case errors.As(err, &ce):
		if ce.Code == "NotImplemented" || ce.Code == "NotSupported" {
			return oUnsupported, nil
		}
		return oRejected, nil
	case err != nil:
		return oPending, err
	case eq(r.Status, "Accepted"):
		return oApplied, nil
	case eq(r.Status, "NotSupported"):
		return oUnsupported, nil
	}
	return oRejected, nil
}

// sendProfile sends the segments; a charger that refuses several periods gets the first one alone, and then always only that.
func (c *conn) sendProfile(ctx context.Context, j store.CurrentJob, segs []store.Segment, keys []store.ConfigKey) (outcome, []store.Segment, error) {
	if !j.Sent {
		if err := c.srv.St.SetSent(ctx, j.SessionID, true); err != nil {
			return oPending, segs, err
		}
	}
	o, err := c.setProfile(ctx, j, segs, keys)
	if o == oRejected && len(segs) > 1 {
		if o, err = c.setProfile(ctx, j, segs[:1], keys); o == oApplied {
			c.cs.single.Store(true)
			segs = segs[:1]
		}
	}
	if o == oUnsupported {
		c.cs.noSmart.Store(true)
	}
	return o, segs, err
}

// clearID removes the profile with this id; a charger that does not know the command is marked as without Smart Charging.
func (c *conn) clearID(ctx context.Context, id int) (outcome, error) {
	var r statusResp
	err := c.Call(ctx, "ClearChargingProfile", map[string]any{"id": id}, &r)
	var ce *CallError
	switch {
	case errors.As(err, &ce) && (ce.Code == "NotImplemented" || ce.Code == "NotSupported"):
		c.cs.noSmart.Store(true)
	case errors.As(err, &ce):
		return oRejected, nil
	case err != nil:
		return oPending, err
	case !eq(r.Status, "Accepted") && !eq(r.Status, "Unknown"):
		return oRejected, nil
	}
	return oApplied, nil
}

// clearProfile removes the profile of a session that has no limit any more.
func (c *conn) clearProfile(ctx context.Context, j store.CurrentJob) (outcome, error) {
	if o, err := c.clearID(ctx, j.Connector); o != oApplied {
		return o, err
	}
	return oApplied, c.srv.St.SetSent(ctx, j.SessionID, false)
}

// defaultKey is the key of the charger's maximum among the profile entries; sessions start at 1.
const defaultKey = 0

// defaultProfileID is the id of the TxDefaultProfile; the TxProfiles use the connector number.
const defaultProfileID = 1000

// reconcileDefault keeps the charger's maximum as TxDefaultProfile on the charger, so a session that starts while the backend is down has it.
func (c *conn) reconcileDefault(ctx context.Context, cp store.ChargePoint) {
	st := c.srv.St
	if !smartSupported(cp.Config) || c.cs.noSmart.Load() {
		return
	}
	e := c.cs.entry(defaultKey)
	if cp.MaxCurrent == nil {
		if cp.DefaultSent && !(e.rejKey == clearKey && e.rejN >= 3) {
			o, err := c.clearID(ctx, defaultProfileID)
			if o == oApplied {
				err = st.SetDefaultSent(ctx, cp.ID, false)
			}
			if err != nil && o == oApplied {
				log.Printf("ocpp: %s maximum current: %v", c.id, err)
			}
			c.noteOutcome(defaultKey, o, clearKey, "")
		}
		c.cs.set(defaultKey, func(e *curEntry) { e.accepted, e.key, e.state = false, "", "" })
		return
	}
	key := strconv.FormatInt(*cp.MaxCurrent, 10)
	if e.accepted && e.key == key || e.state == "rejected" && e.rejKey == key && e.rejN >= 3 {
		return
	}
	if !cp.DefaultSent {
		if err := st.SetDefaultSent(ctx, cp.ID, true); err != nil {
			log.Printf("ocpp: %s maximum current: %v", c.id, err)
			return
		}
	}
	start := st.Now().Add(-time.Minute).Truncate(time.Second)
	o, err := c.callProfile(ctx, map[string]any{"connectorId": 0, "csChargingProfiles": map[string]any{
		"chargingProfileId": defaultProfileID, "stackLevel": 0, "chargingProfilePurpose": "TxDefaultProfile", "chargingProfileKind": "Absolute",
		"chargingSchedule": map[string]any{"startSchedule": ocppTime(start), "chargingRateUnit": "A",
			"chargingSchedulePeriod": []map[string]any{{"startPeriod": 0, "limit": *cp.MaxCurrent}}}}})
	if o == oUnsupported {
		c.cs.noSmart.Store(true)
	}
	if err != nil {
		log.Printf("ocpp: %s maximum current: %v", c.id, err)
	}
	c.noteOutcome(defaultKey, o, key, key)
}

func (c *conn) reconcile(wait bool) {
	if wait {
		c.cs.mu.Lock()
	} else if !c.cs.mu.TryLock() {
		return
	}
	defer c.cs.mu.Unlock()
	c.reconcileLocked()
}

// reconcileLocked brings the charger in line with the rule of every running session; it sends only what differs from what was accepted.
func (c *conn) reconcileLocked() {
	ctx, st := c.ctx, c.srv.St
	cp, err := st.GetCP(ctx, c.id)
	if err != nil {
		return
	}
	jobs, err := st.CurrentJobs(ctx, c.id)
	if err != nil {
		log.Printf("ocpp: %s current limits: %v", c.id, err)
		return
	}
	n := maxPeriods(cp.Config)
	if c.cs.single.Load() {
		n = 1
	}
	c.reconcileDefault(ctx, cp)
	keep := map[int64]bool{defaultKey: true}
	for _, j := range jobs {
		keep[j.SessionID] = true
		if ctx.Err() != nil {
			return
		}
		supported := smartSupported(cp.Config) && !c.cs.noSmart.Load()
		var segs []store.Segment
		if j.Rule.Limited() {
			segs = j.Rule.Segments(st.Now(), st.Loc, n)
		}
		e := c.cs.entry(j.SessionID)
		switch {
		case !supported:
			c.cs.set(j.SessionID, func(e *curEntry) { e.state = "not_supported" })
		case segs == nil:
			if j.Sent && !(e.rejKey == clearKey && e.rejN >= 3) {
				o, _ := c.clearProfile(ctx, j)
				c.noteOutcome(j.SessionID, o, clearKey, "")
			}
			c.cs.set(j.SessionID, func(e *curEntry) { e.accepted, e.state = false, "" })
		default:
			key := segKey(segs)
			if e.accepted && e.key == key {
				c.cs.set(j.SessionID, func(e *curEntry) {
					if e.state != "mismatch" {
						e.state = "applied"
					}
				})
				c.verifyLimit(ctx, j, segs[0].Amps)
				continue
			}
			if e.state == "rejected" && e.rejKey == key && e.rejN >= 3 {
				continue
			}
			o, sent, err := c.sendProfile(ctx, j, segs, cp.Config)
			if err != nil && o == oPending {
				log.Printf("ocpp: %s current limit of session %d: %v", c.id, j.SessionID, err)
			}
			c.noteOutcome(j.SessionID, o, key, segKey(sent))
		}
	}
	c.cs.forget(keep)
}

func (c *conn) noteOutcome(id int64, o outcome, wanted, sent string) {
	c.cs.set(id, func(e *curEntry) {
		switch o {
		case oApplied:
			e.accepted, e.key, e.state, e.rejN, e.rejKey = true, sent, "applied", 0, ""
			e.at, e.checks, e.done, e.reported = c.srv.St.Now(), 0, false, nil
		case oRejected:
			e.accepted, e.state = false, "rejected"
			if e.rejKey == wanted {
				e.rejN++
			} else {
				e.rejKey, e.rejN = wanted, 1
			}
		case oUnsupported:
			e.accepted, e.state = false, "not_supported"
		default:
			e.accepted, e.state = false, "pending"
		}
	})
}

func (s *Server) conn(cp string) *conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns[cp]
}

// reconcileAll is the sweep: it never waits for a charger that is slow to answer.
func (s *Server) reconcileAll() {
	s.mu.Lock()
	cs := make([]*conn, 0, len(s.conns))
	for _, c := range s.conns {
		cs = append(cs, c)
	}
	s.mu.Unlock()
	for _, c := range cs {
		go c.reconcile(false)
	}
}

var errNoSmart = store.Conflict("The charger does not support a current limit")

// SetCurrent changes the choice of a running session. The charger gets it first and the change is only stored if it accepted it.
func (s *Server) SetCurrent(ctx context.Context, cp string, sessionID int64, ch store.CurrentChange) (store.Current, error) {
	st := s.St
	x, err := st.GetSession(ctx, sessionID)
	if err != nil {
		return store.Current{}, err
	}
	if x.CP != cp || x.State != "active" {
		return store.Current{}, store.Conflict("The session is not running")
	}
	j, err := st.CurrentJob(ctx, sessionID)
	if err != nil {
		return store.Current{}, err
	}
	if _, err := j.Rule.Apply(ch); err != nil {
		return store.Current{}, err
	}
	c := s.conn(cp)
	if c == nil {
		return store.Current{}, ErrOffline
	}
	pc, err := st.GetCP(ctx, cp)
	if err != nil {
		return store.Current{}, err
	}
	if !smartSupported(pc.Config) || c.cs.noSmart.Load() {
		return store.Current{}, errNoSmart
	}
	ctx = context.WithoutCancel(ctx) // a caller that hangs up must not leave the charger and the database apart
	c.cs.mu.Lock()
	defer c.cs.mu.Unlock()
	if j, err = st.CurrentJob(ctx, sessionID); err != nil { // a sweep may have sent it meanwhile
		return store.Current{}, err
	}
	nr, err := j.Rule.Apply(ch)
	if err != nil {
		return store.Current{}, err
	}
	n := maxPeriods(pc.Config)
	if c.cs.single.Load() {
		n = 1
	}
	segs := nr.Segments(st.Now(), st.Loc, n)
	c.cs.entry(sessionID)
	var acc bool
	var key string
	c.cs.set(sessionID, func(e *curEntry) { acc, key = e.accepted, e.key })
	switch {
	case segs == nil:
		if j.Sent {
			o, err := c.clearProfile(ctx, j)
			if o != oApplied {
				c.unsure(sessionID, o)
				return store.Current{}, c.refusal(o, err)
			}
			c.cs.set(sessionID, func(e *curEntry) { e.accepted, e.key = false, "" })
		}
	case acc && key == segKey(segs):
	default:
		o, sent, err := c.sendProfile(ctx, j, segs, pc.Config)
		if o != oApplied {
			c.unsure(sessionID, o)
			return store.Current{}, c.refusal(o, err)
		}
		c.noteOutcome(sessionID, o, segKey(segs), segKey(sent))
	}
	if err := st.SaveCurrent(ctx, sessionID, nr.Chosen, nr.IgnoreSchedule); err != nil {
		return store.Current{}, err
	}
	cur := nr.View(st.Now(), st.Loc)
	if cur.Limit != nil {
		cur.State = c.cs.state(sessionID)
	}
	return cur, nil
}

// unsure: without an answer the charger may have taken the change, so the sweep sends the stored choice again.
func (c *conn) unsure(id int64, o outcome) {
	if o == oPending {
		c.cs.set(id, func(e *curEntry) { e.accepted, e.state = false, "pending" })
	}
}

func (c *conn) refusal(o outcome, err error) error {
	switch o {
	case oRejected:
		return store.Conflict("The charger rejected this current")
	case oUnsupported:
		return errNoSmart
	}
	if err == nil {
		err = ErrTimeout
	}
	return err
}

// pendingStart is the choice of a start that was sent and waits for the StartTransaction of its card.
type pendingStart struct {
	uid     string
	ch      store.CurrentChange
	expires time.Time
}

// prepareChoice validates what a start wants before anything is sent.
func (s *Server) prepareChoice(ctx context.Context, cp, uid string, ch store.CurrentChange) error {
	if ch.Empty() {
		return nil
	}
	r, err := s.St.RuleFor(ctx, cp, uid)
	if err != nil {
		return err
	}
	if _, err := r.Apply(ch); err != nil {
		return err
	}
	if ch.StopAfter.V != nil {
		if err := store.CheckStopAfter(*ch.StopAfter.V); err != nil {
			return err
		}
	}
	if ch.Chosen.V != nil {
		c, err := s.St.GetCP(ctx, cp)
		if err != nil {
			return err
		}
		if !s.SmartCharging(cp, c.Config) {
			return errNoSmart
		}
	}
	return nil
}

// setPending remembers the choice of a start until the charger's ConnectionTimeOut and 30 s more; any start replaces the earlier one.
func (s *Server) setPending(ctx context.Context, k connKey, uid string, ch store.CurrentChange) *pendingStart {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, k)
	if ch.Empty() {
		return nil
	}
	hold := 60
	if c, err := s.St.GetCP(ctx, k.cp); err == nil {
		hold = cfgInt(c.Config, "ConnectionTimeOut", 60)
	}
	p := &pendingStart{uid: uid, ch: ch, expires: time.Now().Add(time.Duration(hold)*time.Second + 30*time.Second)}
	if s.pending == nil {
		s.pending = map[connKey]*pendingStart{}
	}
	s.pending[k] = p
	return p
}

func (s *Server) dropPending(k connKey, p *pendingStart) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p != nil && s.pending[k] == p {
		delete(s.pending, k)
	}
}

// adoptChoice moves the choice of a start into the session. Any StartTransaction on the connector uses the pending choice up.
func (c *conn) adoptChoice(ctx context.Context, connector int, uid string, session int64) error {
	k := connKey{c.id, connector}
	s := c.srv
	s.mu.Lock()
	p := s.pending[k]
	delete(s.pending, k)
	s.mu.Unlock()
	if p == nil || !strings.EqualFold(p.uid, uid) || time.Now().After(p.expires) {
		return nil
	}
	ignore := p.ch.IgnoreSchedule != nil && *p.ch.IgnoreSchedule
	if p.ch.Chosen.V == nil && !ignore && p.ch.StopAfter.V == nil {
		return nil
	}
	var err error
	if p.ch.StopAfter.V != nil {
		err = s.St.SaveStopAfter(ctx, session, p.ch.StopAfter.V)
	}
	if err == nil && (p.ch.Chosen.V != nil || ignore) {
		err = s.St.SaveCurrent(ctx, session, p.ch.Chosen.V, ignore)
	}
	if err != nil {
		s.mu.Lock()
		if s.pending == nil {
			s.pending = map[connKey]*pendingStart{}
		}
		s.pending[k] = p // the charger repeats the message
		s.mu.Unlock()
		return err
	}
	return nil
}
