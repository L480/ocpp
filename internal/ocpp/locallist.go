package ocpp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/L480/plugkeeper/internal/store"
)

func cfgValue(keys []store.ConfigKey, name string) (string, bool) {
	for _, k := range keys {
		if strings.EqualFold(k.Key, name) {
			return k.Value, true
		}
	}
	return "", false
}

// postConnect reads the configuration, syncs the card list and asks for the connector status.
func (c *conn) postConnect() {
	c.postMu.Lock()
	defer c.postMu.Unlock()
	ctx := c.ctx
	if _, err := c.srv.GetConfig(ctx, c.id); err != nil {
		log.Printf("ocpp: %s GetConfiguration: %v", c.id, err)
	}
	c.doSync(ctx, false)
	cp, err := c.srv.St.GetCP(ctx, c.id)
	if err == nil && len(cp.Connectors) == 0 {
		if err := c.srv.Trigger(ctx, c.id, "StatusNotification", 0); err != nil {
			log.Printf("ocpp: %s TriggerMessage: %v", c.id, err)
		}
	}
	c.reconcile(true) // a new connection knows nothing that is applied
}

// NotifyCardsChanged pushes the card list to every connected charger; blocked also clears the caches.
func (s *Server) NotifyCardsChanged(blocked bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		if blocked {
			c.clearReq.Store(true)
		}
		c.triggerSync()
	}
}

// triggerSync coalesces bursts of card edits into as few list pushes as possible.
func (c *conn) triggerSync() {
	c.syncReq.Store(true)
	if !c.syncRun.CompareAndSwap(false, true) {
		return
	}
	go func() {
		for {
			for c.syncReq.Swap(false) {
				c.postMu.Lock()
				c.doSync(c.ctx, c.clearReq.Swap(false))
				c.postMu.Unlock()
			}
			c.syncRun.Store(false)
			if !c.syncReq.Load() || !c.syncRun.CompareAndSwap(false, true) {
				return
			}
		}
	}()
}

// SyncList pushes the card list now and returns the resulting status.
func (s *Server) SyncList(ctx context.Context, cp string) (string, error) {
	s.mu.Lock()
	c := s.conns[cp]
	s.mu.Unlock()
	if c == nil {
		return "", ErrOffline
	}
	c.postMu.Lock()
	defer c.postMu.Unlock()
	c.doSync(ctx, false)
	_, _, status, err := s.St.ListState(ctx, cp)
	return status, err
}

func listHash(entries []store.ListEntry) string {
	h := sha256.New()
	for _, e := range entries {
		exp := ""
		if e.Expiry != nil {
			exp = ocppTime(*e.Expiry)
		}
		fmt.Fprintf(h, "%s|%s|%s|%s\n", e.UID, e.Status, e.Parent, exp)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func entryJSON(e store.ListEntry) map[string]any {
	info := map[string]any{"status": e.Status, "parentIdTag": e.Parent}
	if e.Expiry != nil {
		info["expiryDate"] = ocppTime(*e.Expiry)
	}
	return map[string]any{"idTag": e.UID, "idTagInfo": info}
}

func notSupported(err error) bool {
	var ce *CallError
	return errors.As(err, &ce) && (ce.Code == "NotSupported" || ce.Code == "NotImplemented" || ce.Code == "ProtocolError" || ce.Code == "GenericError")
}

// listVersion asks for the charger's list version. Some chargers (Vestel EVC04) answer -1 after every start although the
// feature is on, until LocalAuthListEnabled is written once more; that is done once per connection. A feature that is
// reported off is left alone and a hint is returned.
func (c *conn) listVersion(ctx context.Context, cfg []store.ConfigKey, fix bool) (int, string, error) {
	get := func() (int, error) {
		var got struct {
			ListVersion fint `json:"listVersion"`
		}
		if err := c.srv.call(ctx, c.id, "GetLocalListVersion", struct{}{}, &got); err != nil {
			return 0, err
		}
		return int(got.ListVersion), nil
	}
	v, err := get()
	if err != nil || v >= 0 || !fix {
		return v, "", err
	}
	prof, hasProf := cfgValue(cfg, "SupportedFeatureProfiles")
	en, hasEn := cfgValue(cfg, "LocalAuthListEnabled")
	if !hasProf || !hasEn || !strings.Contains(strings.ToLower(prof), "localauthlistmanagement") {
		return v, "", nil
	}
	if !eq(en, "true") {
		return v, "LocalAuthListEnabled is off on the charger, apply the recommended settings", nil
	}
	if c.enableTried.CompareAndSwap(false, true) {
		if _, err := c.srv.ChangeConfig(ctx, c.id, "LocalAuthListEnabled", "TRUE"); err != nil {
			log.Printf("ocpp: %s ChangeConfiguration LocalAuthListEnabled: %v", c.id, err)
			return v, "", nil
		}
		v, err = get()
		return v, "", err
	}
	return v, "", nil
}

// doSync compares our list with the charger's and sends it when version or content differ.
func (c *conn) doSync(ctx context.Context, clear bool) {
	s, st := c.srv, c.srv.St
	fail := func(f string, a ...any) {
		_ = st.SetListStatus(ctx, c.id, "failed: "+fmt.Sprintf(f, a...))
	}
	unsupported := func() {
		_ = st.SetListStatus(ctx, c.id, "not supported")
		if err := s.ClearCache(ctx, c.id); err != nil {
			log.Printf("ocpp: %s ClearCache: %v", c.id, err)
		}
	}
	cp, err := st.GetCP(ctx, c.id)
	if err != nil {
		return
	}
	if v, ok := cfgValue(cp.Config, "SupportedFeatureProfiles"); ok && !strings.Contains(strings.ToLower(v), "localauthlistmanagement") {
		unsupported()
		return
	}
	if clear {
		if err := s.ClearCache(ctx, c.id); err != nil {
			log.Printf("ocpp: %s ClearCache: %v", c.id, err)
		}
	}
	entries, err := st.LocalList(ctx)
	if err != nil {
		fail("%v", err)
		return
	}
	if v, ok := cfgValue(cp.Config, "LocalAuthListMaxLength"); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 && len(entries) > n {
			fail("%d cards, the charger holds %d", len(entries), n)
			return
		}
	}
	hash := listHash(entries)
	for attempt := 0; attempt < 2; attempt++ {
		ver, oldHash, status, err := st.ListState(ctx, c.id)
		if err != nil {
			return
		}
		their, hint, err := c.listVersion(ctx, cp.Config, true)
		if err != nil {
			if notSupported(err) {
				unsupported()
			} else {
				fail("%v", err)
			}
			return
		}
		if hint != "" {
			_ = st.SetListStatus(ctx, c.id, "failed: "+hint)
			return
		}
		if status == "in sync" && oldHash == hash && their == ver && ver > 0 {
			return
		}
		next := ver + 1
		if their >= next {
			next = their + 1
		}
		chunk := 100
		if v, ok := cfgValue(cp.Config, "SendLocalListMaxLength"); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
				chunk = n
			}
		}
		parts := [][]store.ListEntry{nil}
		if len(entries) > 0 {
			parts = nil
			for i := 0; i < len(entries); i += chunk {
				parts = append(parts, entries[i:min(len(entries), i+chunk)])
			}
		}
		mismatch := false
		for i, p := range parts {
			req := map[string]any{"listVersion": next + i, "updateType": "Full"}
			if i > 0 {
				req["updateType"] = "Differential"
			}
			if len(p) > 0 {
				l := make([]map[string]any, len(p))
				for j, e := range p {
					l[j] = entryJSON(e)
				}
				req["localAuthorizationList"] = l
			}
			var r statusResp
			if err := s.call(ctx, c.id, "SendLocalList", req, &r); err != nil {
				if errors.Is(err, ErrTimeout) || err == ErrTimeout {
					// the list may have been applied although the answer never came
					if v, _, verr := c.listVersion(ctx, cp.Config, false); verr == nil && v == next+i {
						continue
					}
				}
				if notSupported(err) {
					unsupported()
				} else {
					fail("%v", err)
				}
				return
			}
			switch {
			case eq(r.Status, "Accepted"):
			case eq(r.Status, "NotSupported"):
				unsupported()
				return
			case eq(r.Status, "VersionMismatch"):
				mismatch = true
			default:
				fail("%s", r.Status)
				return
			}
			if mismatch {
				break
			}
		}
		if mismatch {
			_ = st.SetListState(ctx, c.id, their, "", "pending") // retry once above the charger's own version
			continue
		}
		sent := next + len(parts) - 1
		back, _, verr := c.listVersion(ctx, cp.Config, false)
		if verr != nil || !(back == sent || len(entries) == 0 && back == 0) {
			_ = st.SetListState(ctx, c.id, sent, "", "sent, not confirmed by the charger")
			return
		}
		_ = st.SetListState(ctx, c.id, sent, hash, "in sync")
		return
	}
	fail("version conflict")
}
