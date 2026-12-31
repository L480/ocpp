// Command fakewallbox simulates an OCPP 1.6J charger for tests and demos.
//
//	fakewallbox -server ws://127.0.0.1:8887 -id WB1 -control 127.0.0.1:18090
//
// Control port: /plug?uid=  /plug?quiet=1 (a car the charger does not report)  /unplug  /tap?uid=  /offline  /online  /refuse-start?on=1|0  /state
// (/refuse-start: RemoteStartTransaction answers Rejected and starts nothing)
// /refuse-profile?on=1|0 (SetChargingProfile answers Rejected)
// /ignore-profile?on=1|0 (profiles are accepted but the charger keeps charging at 32 A and reports that)
//
// Smart Charging like a Vestel EVC04: TxProfile in current (A) with real-time schedules, at most 5 periods and stack level 3.
// The power is capped at limit x 230 V x 3 phases; a limit of 0 suspends the charge (SuspendedEVSE).
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

type queued struct {
	action  string
	payload func() any
	done    func(json.RawMessage)
}

type session struct {
	meterStart int64
	start      time.Time
	txID       int64
	ending     bool
}

// profile is a charging profile that was accepted; it ends with the session.
type profile struct {
	id, stack int
	tx        int64
	start     time.Time
	periods   []period
}

type period struct {
	start float64 // seconds after the start of the schedule
	limit int64
}

type listEntry struct {
	status string
	expiry time.Time
}

type wb struct {
	server, id, password string
	speed                float64
	powerW               int64

	mu       sync.Mutex
	ws       *websocket.Conn
	ctx      context.Context
	wantOn   bool
	status   string
	plugged  bool
	pending  string // card accepted before the car was plugged in
	refuse   bool   // RemoteStartTransaction answers Rejected
	refuseP  bool   // SetChargingProfile answers Rejected
	ignoreP  bool   // profiles are accepted and not applied
	profs    map[int]*profile
	defs     map[int]*profile // TxDefaultProfiles: they outlive sessions and resets
	unavail  bool             // out of service
	unavailA bool             // out of service when the running session ends
	sess     *session
	meter    int64
	offset   time.Duration // accelerated time drift while charging
	queue    []queued
	list     map[string]listEntry
	listVer  int
	cache    map[string]bool
	config   map[string]string
	waiting  map[string]chan json.RawMessage
	drainMu  sync.Mutex
	kickConn chan struct{}

	// Vestel EVC04 behaviour (-vestel): pretty-printed frames, list version -1 until LocalAuthListEnabled is written,
	// idle clock-aligned readings, a periodic vendor message, Preparing falling back to Available, a slow soft reset.
	vestel      bool
	provisional bool          // send a provisional PowerLoss stop snapshot while charging goes on (the Vestel does after a brownout)
	damageIDs   bool          // answers carry the tail of an older, longer message id (unterminated id buffer)
	resetWait   time.Duration // offline time of a soft reset
	holdOff     time.Time
	listOff     bool
	longestID   string
	connectedAt time.Time
}

func newWB() *wb {
	return &wb{status: "Available", list: map[string]listEntry{}, cache: map[string]bool{}, listVer: -1, waiting: map[string]chan json.RawMessage{}, kickConn: make(chan struct{}, 1),
		config: map[string]string{
			"SupportedFeatureProfiles": "Core,FirmwareManagement,LocalAuthListManagement,Reservation,SmartCharging,RemoteTrigger",
			"LocalAuthListMaxLength":   "10000", "SendLocalListMaxLength": "10000",
			"LocalAuthListEnabled": "TRUE", "LocalAuthorizeOffline": "TRUE", "AuthorizationCacheEnabled": "TRUE", "StopTransactionOnInvalidId": "TRUE",
			"AllowOfflineTxForUnknownId": "FALSE", "LocalPreAuthorize": "FALSE", "AuthorizeRemoteTxRequests": "FALSE",
			"HeartbeatInterval": "43200", "MeterValueSampleInterval": "60", "MeterValuesSampledData": "Energy.Active.Import.Register", "MeterValuesSampledDataMaxLength": "4",
			"TransactionMessageAttempts": "3", "TransactionMessageRetryInterval": "20", "ConnectorPhaseRotation": "NotApplicable",
			"ChargeProfileMaxStackLevel": "3", "ChargingScheduleAllowedChargingRateUnit": "Current", "ChargingScheduleMaxPeriods": "5", "MaxChargingProfilesInstalled": "5",
			"FreeModeActive": "FALSE", "ClockAlignedDataInterval": "0", "ContinueChargingAfterPowerLoss": "TRUE", "NewTransactionAfterPowerLoss": "FALSE",
		}}
}

var readonly = map[string]bool{"SupportedFeatureProfiles": true, "LocalAuthListMaxLength": true, "SendLocalListMaxLength": true, "MeterValuesSampledDataMaxLength": true,
	"ChargeProfileMaxStackLevel": true, "ChargingScheduleAllowedChargingRateUnit": true, "ChargingScheduleMaxPeriods": true, "MaxChargingProfilesInstalled": true}

const (
	maxPeriods = 5
	maxStack   = 3
	maxInstall = 5
)

// topCurrent is what the charger gives without any profile.
const topCurrent = 32

func best(m map[int]*profile) *profile {
	var b *profile
	for _, p := range m {
		if b == nil || p.stack > b.stack || p.stack == b.stack && p.id < b.id {
			b = p
		}
	}
	return b
}

// limitNow is the current of the profile with the highest stack level, a TxProfile before the default; the caller holds mu.
func (w *wb) limitNow() (int64, bool) {
	if w.ignoreP {
		return topCurrent, true
	}
	b := best(w.profs)
	if b == nil {
		b = best(w.defs)
	}
	if b == nil {
		return 0, false
	}
	el := time.Since(b.start).Seconds()
	lim := b.periods[0].limit
	for _, p := range b.periods {
		if p.start <= el {
			lim = p.limit
		}
	}
	return lim, true
}

// powerNow is what the car draws now; the caller holds mu.
func (w *wb) powerNow() int64 {
	if lim, ok := w.limitNow(); ok {
		return min(w.powerW, lim*230*3)
	}
	return w.powerW
}

// refreshStatus moves a running charge between Charging and SuspendedEVSE as the limit allows.
func (w *wb) refreshStatus() {
	w.mu.Lock()
	want := ""
	if w.sess != nil && !w.sess.ending {
		want = "Charging"
		if lim, ok := w.limitNow(); ok && lim == 0 {
			want = "SuspendedEVSE"
		}
	}
	cur := w.status
	w.mu.Unlock()
	if want != "" && want != cur && (cur == "Charging" || cur == "SuspendedEVSE") {
		w.setStatus(want)
	}
}

func (w *wb) setProfile(m map[string]any) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	cs, _ := m["csChargingProfiles"].(map[string]any)
	if w.refuseP || cs == nil {
		return "Rejected"
	}
	num := func(v any) int64 { f, _ := v.(float64); return int64(f) }
	tx, stack, id := num(cs["transactionId"]), int(num(cs["stackLevel"])), int(num(cs["chargingProfileId"]))
	def := fmt.Sprint(cs["chargingProfilePurpose"]) == "TxDefaultProfile"
	switch {
	case def && num(m["connectorId"]) > 1, stack > maxStack:
		return "Rejected"
	case !def && (fmt.Sprint(cs["chargingProfilePurpose"]) != "TxProfile" || w.sess == nil || w.sess.ending || tx == 0 || tx != w.sess.txID):
		return "Rejected"
	}
	sch, _ := cs["chargingSchedule"].(map[string]any)
	raw, _ := sch["chargingSchedulePeriod"].([]any)
	if sch == nil || fmt.Sprint(sch["chargingRateUnit"]) != "A" || len(raw) == 0 || len(raw) > maxPeriods {
		return "Rejected"
	}
	p := &profile{id: id, stack: stack, tx: tx, start: time.Now()}
	if x, ok := sch["startSchedule"].(string); ok {
		t, err := time.Parse(time.RFC3339, x)
		if err != nil {
			return "Rejected"
		}
		p.start = t
	}
	for _, r := range raw {
		pm, _ := r.(map[string]any)
		l, ok := pm["limit"].(float64)
		if !ok || l < 0 {
			return "Rejected"
		}
		p.periods = append(p.periods, period{float64(num(pm["startPeriod"])), int64(l)})
	}
	into := &w.profs
	if def {
		into = &w.defs
	}
	if _, ok := (*into)[id]; !ok && len(w.profs)+len(w.defs) >= maxInstall {
		return "Rejected"
	}
	if *into == nil {
		*into = map[int]*profile{}
	}
	(*into)[id] = p
	return "Accepted"
}

func (w *wb) clearProfile(m map[string]any) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, set := range []map[int]*profile{w.profs, w.defs} {
		for id := range set {
			if v, ok := m["id"]; !ok || int(v.(float64)) == id {
				delete(set, id)
				n++
			}
		}
	}
	if n == 0 {
		return "Unknown"
	}
	return "Accepted"
}

func ts(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

func (w *wb) rawSend(v []any) error {
	b, _ := json.Marshal(v)
	if w.vestel {
		b, _ = json.MarshalIndent(v, "", "  ")
	}
	w.mu.Lock()
	ws, ctx := w.ws, w.ctx
	w.mu.Unlock()
	if ws == nil {
		return fmt.Errorf("offline")
	}
	return ws.Write(ctx, websocket.MessageText, b)
}

// call sends a request on the live connection and waits for the answer.
func (w *wb) call(action string, payload any) (json.RawMessage, error) {
	id := fmt.Sprintf("%d", rand.Int63())
	ch := make(chan json.RawMessage, 1)
	w.mu.Lock()
	w.waiting[id] = ch
	w.mu.Unlock()
	defer func() { w.mu.Lock(); delete(w.waiting, id); w.mu.Unlock() }()
	if err := w.rawSend([]any{2, id, action, payload}); err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		if r == nil {
			return nil, fmt.Errorf("%s: call error", action)
		}
		return r, nil
	case <-time.After(15 * time.Second):
		return nil, fmt.Errorf("%s: timeout", action)
	}
}

// enqueue stores a transaction-related message; it is replayed in order after a reconnect.
func (w *wb) enqueue(q queued) {
	w.mu.Lock()
	w.queue = append(w.queue, q)
	w.mu.Unlock()
	go w.drain()
}

func (w *wb) drain() {
	w.drainMu.Lock()
	defer w.drainMu.Unlock()
	for {
		w.mu.Lock()
		if len(w.queue) == 0 || w.ws == nil {
			w.mu.Unlock()
			return
		}
		q := w.queue[0]
		w.mu.Unlock()
		r, err := w.call(q.action, q.payload())
		if err != nil {
			if !w.isOnline() {
				return
			}
			time.Sleep(time.Second)
			continue
		}
		w.mu.Lock()
		w.queue = w.queue[1:]
		w.mu.Unlock()
		if q.done != nil {
			q.done(r)
		}
	}
}

func (w *wb) isOnline() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.ws != nil }

func (w *wb) setStatus(s string) {
	w.mu.Lock()
	if w.unavail {
		s = "Unavailable"
	}
	w.status = s
	w.mu.Unlock()
	if w.isOnline() {
		_, _ = w.call("StatusNotification", map[string]any{"connectorId": 1, "status": s, "errorCode": "NoError", "timestamp": ts(time.Now())})
	}
}

func (w *wb) boot() {
	_, _ = w.call("BootNotification", map[string]any{"chargePointVendor": "Acme", "chargePointModel": "Wallbox 11", "chargePointSerialNumber": "SIM-0001", "firmwareVersion": "1.0.0", "meterType": "Sim", "meterSerialNumber": "M-0001"})
	w.mu.Lock()
	st := w.status
	w.mu.Unlock()
	w.setStatus(st)
	go w.drain()
}

// run keeps the connection up while wantOn is set.
func (w *wb) run() {
	for {
		w.mu.Lock()
		on := w.wantOn
		w.mu.Unlock()
		if !on {
			select {
			case <-w.kickConn:
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}
		w.mu.Lock()
		wait := time.Until(w.holdOff)
		w.mu.Unlock()
		if wait > 0 {
			time.Sleep(min(wait, time.Second))
			continue
		}
		hdr := http.Header{}
		if w.password != "" {
			hdr.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(w.id+":"+w.password)))
		}
		ctx, cancel := context.WithCancel(context.Background())
		ws, _, err := websocket.Dial(ctx, strings.TrimRight(w.server, "/")+"/"+w.id, &websocket.DialOptions{Subprotocols: []string{"ocpp1.6"}, HTTPHeader: hdr, CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			cancel()
			log.Printf("connect: %v", err)
			time.Sleep(2 * time.Second)
			continue
		}
		w.mu.Lock()
		w.ws, w.ctx = ws, ctx
		w.listOff = w.vestel
		w.mu.Unlock()
		log.Printf("connected")
		go w.boot()
		hb := time.NewTicker(30 * time.Second)
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-hb.C:
					_, _ = w.call("Heartbeat", map[string]any{})
				}
			}
		}()
		if w.vestel {
			go w.chatter(ctx)
		}
		w.readLoop(ctx, ws)
		hb.Stop()
		cancel()
		w.mu.Lock()
		w.ws = nil
		w.mu.Unlock()
		ws.CloseNow()
		log.Printf("disconnected")
		time.Sleep(time.Second)
	}
}

// chatter is what the Vestel sends without being asked: a vendor message every 60 s and, with
// ClockAlignedDataInterval set, idle readings for connector 0 and 1.
func (w *wb) chatter(ctx context.Context) {
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
		if n%60 == 0 {
			_, _ = w.call("DataTransfer", map[string]any{"vendorId": "VESTEL", "messageId": "CT-StationCurrentInformation", "data": `{"current":0}`})
		}
		w.mu.Lock()
		iv, _ := strconv.Atoi(w.config["ClockAlignedDataInterval"])
		meter, busy := w.meter, w.sess != nil
		w.mu.Unlock()
		if iv > 0 && n%iv == 0 && !busy {
			for _, c := range []int{0, 1} {
				_, _ = w.call("MeterValues", map[string]any{"connectorId": c, "meterValue": []any{map[string]any{"timestamp": ts(time.Now()),
					"sampledValue": []any{map[string]any{"value": fmt.Sprint(meter), "measurand": "Energy.Active.Import.Register", "unit": "Wh"}}}}})
			}
		}
	}
}

func (w *wb) readLoop(ctx context.Context, ws *websocket.Conn) {
	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var a []json.RawMessage
		if json.Unmarshal(data, &a) != nil || len(a) < 3 {
			continue
		}
		var mt int
		var id string
		_ = json.Unmarshal(a[0], &mt)
		_ = json.Unmarshal(a[1], &id)
		switch mt {
		case 2:
			var action string
			_ = json.Unmarshal(a[2], &action)
			var p json.RawMessage = []byte("{}")
			if len(a) > 3 {
				p = a[3]
			}
			rid := id
			w.mu.Lock()
			if len(id) > len(w.longestID) {
				w.longestID = id
			}
			if w.damageIDs && len(id) < len(w.longestID) {
				rid = id + w.longestID[len(id):]
			}
			w.mu.Unlock()
			_ = w.rawSend([]any{3, rid, w.handle(action, p)})
		case 3, 4:
			w.mu.Lock()
			ch := w.waiting[id]
			w.mu.Unlock()
			if ch != nil {
				if mt == 3 {
					ch <- a[2]
				} else {
					ch <- nil
				}
			}
		}
	}
}

func (w *wb) handle(action string, p json.RawMessage) any {
	var m map[string]any
	_ = json.Unmarshal(p, &m)
	switch action {
	case "GetConfiguration":
		w.mu.Lock()
		defer w.mu.Unlock()
		var keys []map[string]any
		for k, v := range w.config {
			keys = append(keys, map[string]any{"key": k, "readonly": readonly[k], "value": v})
		}
		return map[string]any{"configurationKey": keys}
	case "ChangeConfiguration":
		k, v := fmt.Sprint(m["key"]), fmt.Sprint(m["value"])
		w.mu.Lock()
		defer w.mu.Unlock()
		cur, ok := w.config[k]
		if !ok {
			return map[string]string{"status": "NotSupported"}
		}
		if readonly[k] {
			return map[string]string{"status": "Rejected"}
		}
		if (strings.EqualFold(v, "true") || strings.EqualFold(v, "false")) && cur == strings.ToUpper(cur) { // booleans are reported in upper case
			v = strings.ToUpper(v)
		}
		w.config[k] = v
		if k == "LocalAuthListEnabled" {
			w.listOff = false
		}
		return map[string]string{"status": "Accepted"}
	case "GetLocalListVersion":
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.listOff {
			return map[string]int{"listVersion": -1}
		}
		return map[string]int{"listVersion": w.listVer}
	case "SendLocalList":
		return w.sendLocalList(m)
	case "ClearCache":
		w.mu.Lock()
		w.cache = map[string]bool{}
		w.mu.Unlock()
		return map[string]string{"status": "Accepted"}
	case "RemoteStartTransaction":
		w.mu.Lock()
		refuse := w.refuse || w.unavail
		w.mu.Unlock()
		if refuse {
			return map[string]string{"status": "Rejected"}
		}
		go w.startWith(fmt.Sprint(m["idTag"]))
		return map[string]string{"status": "Accepted"}
	case "RemoteStopTransaction":
		w.mu.Lock()
		ok := w.sess != nil
		w.mu.Unlock()
		if !ok {
			return map[string]string{"status": "Rejected"}
		}
		go w.stop("Remote", "")
		return map[string]string{"status": "Accepted"}
	case "SetChargingProfile":
		st := w.setProfile(m)
		go w.refreshStatus()
		return map[string]string{"status": st}
	case "ClearChargingProfile":
		st := w.clearProfile(m)
		go w.refreshStatus()
		return map[string]string{"status": st}
	case "UnlockConnector":
		return map[string]string{"status": "Unlocked"}
	case "GetCompositeSchedule":
		return w.composite(m)
	case "ChangeAvailability":
		return w.changeAvailability(m)
	case "Reset":
		go func() { // power cycle: a running session continues afterwards
			time.Sleep(300 * time.Millisecond)
			w.mu.Lock()
			w.holdOff = time.Now().Add(w.resetWait)
			if w.ws != nil {
				w.ws.CloseNow()
			}
			w.mu.Unlock()
		}()
		return map[string]string{"status": "Accepted"}
	case "TriggerMessage":
		go func() {
			w.mu.Lock()
			st := w.status
			w.mu.Unlock()
			w.setStatus(st)
		}()
		return map[string]string{"status": "Accepted"}
	}
	return map[string]string{"status": "NotSupported"}
}

// composite answers with one period: the limit that applies now.
func (w *wb) composite(m map[string]any) any {
	w.mu.Lock()
	defer w.mu.Unlock()
	lim, ok := w.limitNow()
	if !ok {
		lim = topCurrent
	}
	now := ts(time.Now())
	return map[string]any{"status": "Accepted", "connectorId": m["connectorId"], "scheduleStart": now, "chargingSchedule": map[string]any{
		"duration": 60, "startSchedule": now, "chargingRateUnit": "A", "chargingSchedulePeriod": []any{map[string]any{"startPeriod": 0, "limit": lim}}}}
}

// changeAvailability takes the charger out of service at once, or after the session that runs; a connector of its own is not simulated.
func (w *wb) changeAvailability(m map[string]any) any {
	w.mu.Lock()
	if fmt.Sprint(m["type"]) == "Operative" {
		was := w.unavail
		w.unavail, w.unavailA = false, false
		plugged := w.plugged
		w.mu.Unlock()
		if was {
			if plugged {
				go w.setStatus("Preparing")
			} else {
				go w.setStatus("Available")
			}
		}
		return map[string]string{"status": "Accepted"}
	}
	if w.sess != nil {
		w.unavailA = true
		w.mu.Unlock()
		return map[string]string{"status": "Scheduled"}
	}
	w.unavail = true
	w.mu.Unlock()
	go w.setStatus("Unavailable")
	return map[string]string{"status": "Accepted"}
}

func (w *wb) sendLocalList(m map[string]any) any {
	w.mu.Lock()
	defer w.mu.Unlock()
	ver, _ := m["listVersion"].(float64)
	if fmt.Sprint(m["updateType"]) == "Full" {
		w.list = map[string]listEntry{}
	} else if int(ver) <= w.listVer {
		return map[string]string{"status": "VersionMismatch"}
	}
	l, _ := m["localAuthorizationList"].([]any)
	for _, e := range l {
		em, _ := e.(map[string]any)
		uid := strings.ToUpper(fmt.Sprint(em["idTag"]))
		info, ok := em["idTagInfo"].(map[string]any)
		if !ok {
			delete(w.list, uid)
			continue
		}
		le := listEntry{status: fmt.Sprint(info["status"])}
		if x, ok := info["expiryDate"].(string); ok {
			le.expiry, _ = time.Parse(time.RFC3339, x)
		}
		w.list[uid] = le
	}
	w.listVer = int(ver)
	return map[string]string{"status": "Accepted"}
}

// authorize asks the backend, or decides locally while offline.
func (w *wb) authorize(uid string) bool {
	uid = strings.ToUpper(uid)
	if w.isOnline() {
		r, err := w.call("Authorize", map[string]any{"idTag": uid})
		if err == nil {
			var a struct {
				Info struct{ Status string } `json:"idTagInfo"`
			}
			_ = json.Unmarshal(r, &a)
			ok := a.Info.Status == "Accepted"
			w.mu.Lock()
			if ok {
				w.cache[uid] = true
			} else {
				delete(w.cache, uid)
			}
			w.mu.Unlock()
			return ok
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if e, ok := w.list[uid]; ok {
		return e.status == "Accepted" && (e.expiry.IsZero() || e.expiry.After(time.Now()))
	}
	return w.cache[uid]
}

func (w *wb) tap(uid string) string {
	w.mu.Lock()
	cur, out := w.sess, w.unavail
	w.mu.Unlock()
	if out || !w.authorize(uid) {
		return "rejected"
	}
	if cur != nil {
		go w.stop("Local", uid)
		return "stopping"
	}
	w.startWith(uid)
	return "accepted"
}

// startWith starts at once when a car is plugged in, otherwise when it arrives.
func (w *wb) startWith(uid string) {
	w.mu.Lock()
	if w.sess != nil {
		w.mu.Unlock()
		return
	}
	if !w.plugged {
		w.pending = uid
		w.mu.Unlock()
		if w.vestel {
			w.setStatus("Preparing")
			time.AfterFunc(30*time.Second, func() { // no car came: back to Available
				w.mu.Lock()
				give := w.pending == uid && !w.plugged && w.sess == nil
				if give {
					w.pending = ""
				}
				w.mu.Unlock()
				if give {
					w.setStatus("Available")
				}
			})
		}
		return
	}
	w.mu.Unlock()
	w.beginSession(uid)
}

func (w *wb) beginSession(uid string) {
	w.mu.Lock()
	s := &session{meterStart: w.meter, start: time.Now().Add(w.offset).UTC()}
	w.sess, w.pending = s, ""
	w.mu.Unlock()
	w.enqueue(queued{action: "StartTransaction", payload: func() any {
		return map[string]any{"connectorId": 1, "idTag": uid, "meterStart": s.meterStart, "timestamp": ts(s.start)}
	}, done: func(r json.RawMessage) {
		var a struct {
			TxID int64                   `json:"transactionId"`
			Info struct{ Status string } `json:"idTagInfo"`
		}
		_ = json.Unmarshal(r, &a)
		w.mu.Lock()
		s.txID = a.TxID
		stopOnInvalid := strings.EqualFold(w.config["StopTransactionOnInvalidId"], "true")
		w.mu.Unlock()
		if a.Info.Status != "Accepted" && stopOnInvalid {
			go w.stop("DeAuthorized", "")
		}
	}})
	w.setStatus("Charging")
	go w.charge(s)
}

// charge adds energy once per simulated minute.
func (w *wb) charge(s *session) {
	step := 60 * time.Second
	real := time.Duration(float64(step) / w.speed)
	steps := 0
	for {
		time.Sleep(real)
		w.mu.Lock()
		if w.sess != s || s.ending {
			w.mu.Unlock()
			return
		}
		if w.offset < 20*time.Hour {
			w.offset += step - real
		}
		power := w.powerNow()
		w.meter += power * 60 / 3600
		now := time.Now().Add(w.offset).UTC()
		meter := w.meter
		steps++
		prov := w.provisional && steps == 3
		sampled := strings.ToLower(w.config["MeterValuesSampledData"])
		w.mu.Unlock()
		go w.refreshStatus()
		if prov {
			w.enqueue(queued{action: "StopTransaction", payload: func() any {
				w.mu.Lock()
				tx := s.txID
				w.mu.Unlock()
				return map[string]any{"transactionId": tx, "meterStop": meter, "timestamp": ts(now), "reason": "PowerLoss"}
			}})
		}
		w.enqueue(queued{action: "MeterValues", payload: func() any {
			w.mu.Lock()
			tx := s.txID
			w.mu.Unlock()
			sv := []any{
				map[string]any{"value": fmt.Sprint(meter), "measurand": "Energy.Active.Import.Register", "unit": "Wh"},
				map[string]any{"value": fmt.Sprint(power), "measurand": "Power.Active.Import", "unit": "W"}}
			if strings.Contains(sampled, "current.import") {
				// a little different per phase, like a real car
				for i, d := range []float64{0.1, 0, -0.1} {
					a := float64(power) / 690
					if power > 0 {
						a += d
					}
					sv = append(sv, map[string]any{"value": fmt.Sprintf("%.1f", a), "measurand": "Current.Import", "phase": fmt.Sprintf("L%d", i+1), "unit": "A"})
				}
			}
			if strings.Contains(sampled, "voltage") {
				for i, v := range []string{"229.4", "230.8", "232.1"} {
					sv = append(sv, map[string]any{"value": v, "measurand": "Voltage", "phase": fmt.Sprintf("L%d-N", i+1), "unit": "V"})
				}
			}
			return map[string]any{"connectorId": 1, "transactionId": tx, "meterValue": []any{map[string]any{"timestamp": ts(now), "sampledValue": sv}}}
		}})
	}
}

func (w *wb) stop(reason, uid string) {
	w.mu.Lock()
	s := w.sess
	if s == nil || s.ending {
		w.mu.Unlock()
		return
	}
	s.ending = true
	meter := w.meter
	now := time.Now().Add(w.offset).UTC()
	w.sess = nil
	w.profs = nil // a profile of a transaction ends with it
	plugged := w.plugged
	if w.unavailA {
		w.unavail, w.unavailA = true, false
	}
	w.mu.Unlock()
	w.enqueue(queued{action: "StopTransaction", payload: func() any {
		w.mu.Lock()
		tx := s.txID
		w.mu.Unlock()
		m := map[string]any{"transactionId": tx, "meterStop": meter, "timestamp": ts(now), "reason": reason}
		if uid != "" {
			m["idTag"] = uid
		}
		return m
	}})
	if plugged {
		w.setStatus("Finishing")
	} else {
		w.setStatus("Available")
	}
}

func (w *wb) plug(uid string) {
	w.mu.Lock()
	w.plugged = true
	pend := w.pending
	w.mu.Unlock()
	w.setStatus("Preparing")
	if uid != "" {
		w.tap(uid)
	} else if pend != "" {
		w.beginSession(pend)
	}
}

func (w *wb) unplug() {
	w.mu.Lock()
	w.plugged, w.pending = false, ""
	has := w.sess != nil
	w.mu.Unlock()
	if has {
		w.stop("EVDisconnected", "")
	} else {
		w.setStatus("Available")
	}
}

func (w *wb) state() map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	var tx int64
	if w.sess != nil {
		tx = w.sess.txID
	}
	var limit any
	if l, ok := w.limitNow(); ok {
		limit = l
	}
	return map[string]any{"limit_a": limit, "online": w.ws != nil, "status": w.status, "plugged": w.plugged, "charging": w.sess != nil, "transaction_id": tx,
		"unavailable": w.unavail, "meter_wh": w.meter, "queued": len(w.queue), "list_version": w.listVer, "list_size": len(w.list), "cache_size": len(w.cache)}
}

func (w *wb) control(addr string) {
	mux := http.NewServeMux()
	reply := func(rw http.ResponseWriter, v any) { _ = json.NewEncoder(rw).Encode(v) }
	mux.HandleFunc("/plug", func(rw http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("quiet") == "1" {
			w.mu.Lock()
			w.plugged = true
			w.mu.Unlock()
		} else {
			w.plug(q.Get("uid"))
		}
		reply(rw, w.state())
	})
	mux.HandleFunc("/unplug", func(rw http.ResponseWriter, r *http.Request) { w.unplug(); reply(rw, w.state()) })
	mux.HandleFunc("/tap", func(rw http.ResponseWriter, r *http.Request) {
		res := w.tap(r.URL.Query().Get("uid"))
		reply(rw, map[string]any{"result": res, "state": w.state()})
	})
	mux.HandleFunc("/offline", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.wantOn = false
		if w.ws != nil {
			w.ws.CloseNow()
		}
		w.mu.Unlock()
		reply(rw, w.state())
	})
	mux.HandleFunc("/online", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.wantOn = true
		w.mu.Unlock()
		select {
		case w.kickConn <- struct{}{}:
		default:
		}
		reply(rw, w.state())
	})
	mux.HandleFunc("/refuse-start", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.refuse = r.URL.Query().Get("on") == "1"
		w.mu.Unlock()
		reply(rw, w.state())
	})
	mux.HandleFunc("/refuse-profile", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.refuseP = r.URL.Query().Get("on") == "1"
		w.mu.Unlock()
		reply(rw, w.state())
	})
	mux.HandleFunc("/ignore-profile", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.ignoreP = r.URL.Query().Get("on") == "1"
		w.mu.Unlock()
		go w.refreshStatus()
		reply(rw, w.state())
	})
	mux.HandleFunc("/state", func(rw http.ResponseWriter, r *http.Request) { reply(rw, w.state()) })
	log.Fatal(http.ListenAndServe(addr, mux))
}

// seed replays months of believable history over OCPP.
func (w *wb) seed(months int, cards []string) {
	for !w.isOnline() {
		time.Sleep(200 * time.Millisecond)
	}
	time.Sleep(time.Second)
	rng := rand.New(rand.NewSource(7))
	end := time.Now().UTC().Add(-12 * time.Hour)
	n := 0
	for day := end.AddDate(0, -months, 0); day.Before(end); day = day.AddDate(0, 0, 1) {
		if rng.Intn(100) >= 42 { // roughly three sessions a week
			continue
		}
		uid := strings.ToUpper(strings.TrimSpace(cards[rng.Intn(len(cards))]))
		kwh := 6 + rng.Intn(36)
		start := time.Date(day.Year(), day.Month(), day.Day(), 17+rng.Intn(4), rng.Intn(60), 0, 0, time.UTC)
		dur := time.Duration(float64(kwh) / 10.8 * float64(time.Hour))
		w.mu.Lock()
		m0 := w.meter
		w.mu.Unlock()
		r, err := w.call("StartTransaction", map[string]any{"connectorId": 1, "idTag": uid, "meterStart": m0, "timestamp": ts(start)})
		if err != nil {
			log.Printf("seed: %v", err)
			return
		}
		var a struct {
			TxID int64 `json:"transactionId"`
		}
		_ = json.Unmarshal(r, &a)
		for h := time.Hour; h < dur; h += time.Hour {
			e := m0 + int64(float64(kwh*1000)*float64(h)/float64(dur))
			_, _ = w.call("MeterValues", map[string]any{"connectorId": 1, "transactionId": a.TxID, "meterValue": []any{map[string]any{"timestamp": ts(start.Add(h)),
				"sampledValue": []any{map[string]any{"value": fmt.Sprint(e), "unit": "Wh"}, map[string]any{"value": "10800", "measurand": "Power.Active.Import", "unit": "W"}}}}})
		}
		m1 := m0 + int64(kwh)*1000 + int64(rng.Intn(900))
		w.mu.Lock()
		w.meter = m1
		w.mu.Unlock()
		if _, err := w.call("StopTransaction", map[string]any{"transactionId": a.TxID, "meterStop": m1, "timestamp": ts(start.Add(dur)), "reason": "EVDisconnected", "idTag": uid}); err != nil {
			log.Printf("seed: %v", err)
			return
		}
		n++
	}
	log.Printf("seeded %d sessions", n)
}

func main() {
	w := newWB()
	var seed int
	var cards string
	flag.StringVar(&w.server, "server", "ws://127.0.0.1:8887", "OCPP server URL without the charger id")
	flag.StringVar(&w.id, "id", "WB1", "charge point id")
	flag.StringVar(&w.password, "password", "", "HTTP Basic password (OCPP security profile 1)")
	control := flag.String("control", "127.0.0.1:18090", "control HTTP listen address")
	flag.Float64Var(&w.speed, "speed", 60, "simulated seconds per real second while charging")
	flag.Int64Var(&w.powerW, "power", 11000, "charging power in W")
	flag.IntVar(&seed, "seed", 0, "replay this many months of history over OCPP")
	flag.StringVar(&cards, "seed-cards", "", "comma separated card UIDs used by the seeded history")
	flag.BoolVar(&w.provisional, "provisional-stops", false, "send a provisional PowerLoss StopTransaction during each session, then keep charging")
	flag.BoolVar(&w.vestel, "vestel", false, "behave like a Vestel EVC04 (see docs/ocpp.md)")
	flag.BoolVar(&w.damageIDs, "damage-ids", false, "answer with the tail of an older, longer message id")
	flag.DurationVar(&w.resetWait, "reset-wait", 0, "offline time after a Reset (the Vestel needs about 160s)")
	flag.Parse()
	if w.vestel {
		w.config["ClockAlignedDataInterval"] = "10"
		if w.resetWait == 0 {
			w.resetWait = 160 * time.Second
		}
	}
	if w.damageIDs {
		w.longestID = "00000000-0000-4000-8000-000000000000" // an id of another backend seen earlier
	}
	w.wantOn = true
	go w.control(*control)
	if seed > 0 && cards != "" {
		go w.seed(seed, strings.Split(cards, ","))
	}
	w.run()
}
