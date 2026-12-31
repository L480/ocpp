package ocpp

import (
	"context"
	"encoding/json"
	"log"
	"strings"

	"github.com/L480/plugkeeper/internal/store"
)

func rejected(status string) error {
	return &store.Err{Code: 409, Msg: "The charger rejected the command (" + status + ")"}
}

type statusResp struct {
	Status string `json:"status"`
}

func (s *Server) simple(ctx context.Context, cp, action string, req any, ok ...string) (string, error) {
	var r statusResp
	if err := s.call(ctx, cp, action, req, &r); err != nil {
		return "", err
	}
	for _, o := range ok {
		if eq(r.Status, o) {
			return r.Status, nil
		}
	}
	return r.Status, rejected(r.Status)
}

// RemoteStart starts a charge with a card; ch is the current the person chose for it.
func (s *Server) RemoteStart(ctx context.Context, cp string, connector int, uid string, ch store.CurrentChange) error {
	a, err := s.St.CheckCard(ctx, uid)
	if err != nil {
		return err
	}
	if a.Status != "Accepted" {
		return &store.Err{Code: 409, Msg: "This card cannot start a session (" + a.Reason + ")"}
	}
	if connector < 1 {
		connector = 1
	}
	if err := s.prepareChoice(ctx, cp, uid, ch); err != nil {
		return err
	}
	k := connKey{cp, connector}
	p := s.setPending(ctx, k, uid, ch)
	_, err = s.simple(ctx, cp, "RemoteStartTransaction", map[string]any{"connectorId": connector, "idTag": uid}, "Accepted")
	if err != nil {
		s.dropPending(k, p)
	}
	return err
}

func (s *Server) RemoteStop(ctx context.Context, cp string, sessionID int64) error {
	x, err := s.St.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if x.CP != cp || x.State != "active" {
		return store.Conflict("The session is not running")
	}
	_, err = s.simple(ctx, cp, "RemoteStopTransaction", map[string]any{"transactionId": sessionID}, "Accepted")
	return err
}

func (s *Server) Unlock(ctx context.Context, cp string, connector int) error {
	if connector < 1 {
		connector = 1
	}
	_, err := s.simple(ctx, cp, "UnlockConnector", map[string]any{"connectorId": connector}, "Unlocked")
	return err
}

func (s *Server) Reset(ctx context.Context, cp, kind string) error {
	t := "Soft"
	if strings.EqualFold(kind, "hard") {
		t = "Hard"
	} else if !strings.EqualFold(kind, "soft") {
		return store.Bad("Reset type must be soft or hard")
	}
	_, err := s.simple(ctx, cp, "Reset", map[string]any{"type": t}, "Accepted")
	return err
}

func (s *Server) ChangeAvailability(ctx context.Context, cp string, connector int, kind string) (string, error) {
	t := "Operative"
	if strings.EqualFold(kind, "inoperative") {
		t = "Inoperative"
	} else if !strings.EqualFold(kind, "operative") {
		return "", store.Bad("Type must be operative or inoperative")
	}
	st, err := s.simple(ctx, cp, "ChangeAvailability", map[string]any{"connectorId": connector, "type": t}, "Accepted", "Scheduled")
	if err != nil || connector != 0 {
		return st, err
	}
	return st, s.St.SetOutOfService(context.WithoutCancel(ctx), cp, t == "Inoperative") // the charger has done it, whoever still listens
}

func (s *Server) ClearCache(ctx context.Context, cp string) error {
	_, err := s.simple(ctx, cp, "ClearCache", struct{}{}, "Accepted")
	return err
}

var triggerable = map[string]string{"bootnotification": "BootNotification", "statusnotification": "StatusNotification", "meter": "MeterValues", "metervalues": "MeterValues",
	"heartbeat": "Heartbeat", "diagnosticsstatusnotification": "DiagnosticsStatusNotification", "firmwarestatusnotification": "FirmwareStatusNotification"}

func (s *Server) Trigger(ctx context.Context, cp, message string, connector int) error {
	m, ok := triggerable[strings.ToLower(message)]
	if !ok {
		return store.Bad("Unknown message")
	}
	req := map[string]any{"requestedMessage": m}
	if connector > 0 {
		req["connectorId"] = connector
	}
	_, err := s.simple(ctx, cp, "TriggerMessage", req, "Accepted")
	return err
}

// GetConfig reads all configuration keys and stores them as the last known configuration. Some chargers never
// answer the unrestricted request, then the keys we use are asked for by name (the keyed call is not tried first:
// an older Vestel firmware crashed on it).
func (s *Server) GetConfig(ctx context.Context, cp string) ([]store.ConfigKey, error) {
	var r struct {
		Keys []struct {
			Key      fstr  `json:"key"`
			Readonly fbool `json:"readonly"`
			Value    *fstr `json:"value"`
		} `json:"configurationKey"`
	}
	err := s.call(ctx, cp, "GetConfiguration", struct{}{}, &r)
	if err != nil && err != ErrOffline {
		log.Printf("ocpp: %s GetConfiguration without keys failed (%v), asking for the keys we use", cp, err)
		r.Keys = nil
		err = s.call(ctx, cp, "GetConfiguration", map[string]any{"key": usedKeys()}, &r)
	}
	if err != nil {
		return nil, err
	}
	out := []store.ConfigKey{}
	for _, k := range r.Keys {
		v := ""
		if k.Value != nil {
			v = string(*k.Value)
		}
		out = append(out, store.ConfigKey{Key: string(k.Key), Value: v, Readonly: bool(k.Readonly)})
	}
	return out, s.St.SetConfig(ctx, cp, out)
}

// usedKeys are the keys this backend reads or recommends.
func usedKeys() []string {
	keys := []string{"SupportedFeatureProfiles", "LocalAuthListMaxLength", "SendLocalListMaxLength", "HeartbeatInterval", "ConnectionTimeOut", "NumberOfConnectors", "ContinueChargingAfterPowerLoss",
		"ChargeProfileMaxStackLevel", "ChargingScheduleAllowedChargingRateUnit", "ChargingScheduleMaxPeriods", "MaxChargingProfilesInstalled"}
	for _, r := range Recommended {
		keys = append(keys, r.Key)
	}
	return keys
}

// ChangeConfig returns the charger's status: Accepted, Rejected, RebootRequired or NotSupported.
func (s *Server) ChangeConfig(ctx context.Context, cp, key, value string) (string, error) {
	var r statusResp
	if err := s.call(ctx, cp, "ChangeConfiguration", map[string]string{"key": key, "value": value}, &r); err != nil {
		return "", err
	}
	return canonConfigStatus(r.Status), nil
}

func canonConfigStatus(s string) string {
	switch strings.ToLower(s) {
	case "accepted":
		return "Accepted"
	case "rejected":
		return "Rejected"
	case "rebootrequired":
		return "RebootRequired"
	case "notsupported":
		return "NotSupported"
	}
	return s
}

type KeyResult struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Status string `json:"status"`
}

// ApplyRecommended changes every reported key that differs; only called on an explicit click.
func (s *Server) ApplyRecommended(ctx context.Context, cp string) ([]KeyResult, error) {
	keys, err := s.GetConfig(ctx, cp)
	if err != nil {
		return nil, err
	}
	have := map[string]string{}
	for _, k := range keys {
		have[k.Key] = k.Value
	}
	out := []KeyResult{}
	listOn := false
	for _, rec := range Recommended {
		cur, ok := have[rec.Key]
		if !ok || Same(rec.Key, cur, rec.Want) {
			continue
		}
		want := rec.Want
		st, err := s.ChangeConfig(ctx, cp, rec.Key, want)
		if err != nil {
			return out, err
		}
		if st == "Rejected" && rec.Key == "MeterValuesSampledData" { // a charger that cannot report phases keeps what it had
			want = sampledNoPhases
			if st, err = s.ChangeConfig(ctx, cp, rec.Key, want); err != nil {
				return out, err
			}
		}
		out = append(out, KeyResult{rec.Key, want, st})
		listOn = listOn || rec.Key == "LocalAuthListEnabled" && (st == "Accepted" || st == "RebootRequired")
	}
	if _, err := s.GetConfig(ctx, cp); err != nil {
		return out, err
	}
	if listOn {
		s.NotifyCardsChanged(false) // else the list stays empty until the next card change
	}
	return out, nil
}

var _ = json.Marshal
