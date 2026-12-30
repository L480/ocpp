package ocpp

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

// callErr is answered as CALLERROR; the wallbox keeps and retries the message on InternalError.
type callErr struct{ code, desc string }

func internal(err error) *callErr {
	log.Printf("ocpp: internal error: %v", err)
	return &callErr{"InternalError", "storage failed, please retry"}
}

func parse(payload json.RawMessage, v any) *callErr {
	if err := json.Unmarshal(payload, v); err != nil {
		return &callErr{"FormationViolation", "invalid payload"}
	}
	return nil
}

// handleCall runs strictly in the reader goroutine: the answer goes out only after the commit.
func (c *conn) handleCall(id, action string, payload json.RawMessage, logID int64, logged bool) {
	logAs := action
	if !logged {
		logAs = noLog
	}
	res, ce := c.dispatch(action, payload, logID)
	if ce != nil {
		_ = c.send([]any{4, id, ce.code, ce.desc, struct{}{}}, logAs)
		return
	}
	_ = c.send([]any{3, id, res}, logAs)
	if action == "StartTransaction" { // the charger has to know its transaction id before it gets a profile for it
		go c.reconcile(true)
	}
}

func (c *conn) dispatch(action string, payload json.RawMessage, logID int64) (any, *callErr) {
	ctx := context.WithoutCancel(c.ctx) // a closing connection must not abort a commit half way
	st := c.srv.St
	now := time.Now().UTC()
	switch action {
	case "BootNotification":
		var r bootReq
		if e := parse(payload, &r); e != nil {
			return nil, e
		}
		serial := string(r.Serial)
		if serial == "" {
			serial = string(r.BoxSerial)
		}
		if err := st.Boot(ctx, c.id, store.BootInfo{Vendor: string(r.Vendor), Model: string(r.Model), Serial: serial, Firmware: string(r.Firmware), MeterType: string(r.MeterType), MeterSerial: string(r.MeterSerial)}); err != nil {
			return nil, internal(err)
		}
		c.booted.Store(true)
		go c.postConnect()
		return map[string]any{"status": "Accepted", "currentTime": ocppTime(now), "interval": 300}, nil
	case "Heartbeat":
		return map[string]any{"currentTime": ocppTime(now)}, nil
	case "StatusNotification":
		var r statusReq
		if e := parse(payload, &r); e != nil {
			return nil, e
		}
		if err := st.SetStatus(ctx, c.id, store.StatusIn{Connector: int(r.Connector), Status: canon(string(r.Status)), ErrorCode: string(r.ErrorCode), Info: string(r.Info), VendorErr: string(r.VendorCode), TS: r.Timestamp.T, HasTS: r.Timestamp.OK}); err != nil {
			return nil, internal(err)
		}
		return map[string]any{}, nil
	case "Authorize":
		var r authReq
		if e := parse(payload, &r); e != nil {
			return nil, e
		}
		a, err := st.Authorize(ctx, string(r.IDTag), c.id)
		if err != nil {
			return nil, internal(err)
		}
		return map[string]any{"idTagInfo": idTagInfo(a)}, nil
	case "StartTransaction":
		var r startReq
		if e := parse(payload, &r); e != nil {
			return nil, e
		}
		o, err := st.StartSession(ctx, store.StartIn{CP: c.id, Connector: int(r.Connector), UID: string(r.IDTag), MeterStart: r.MeterStart.V, NoMeter: !r.MeterStart.OK, TS: r.Timestamp.T, HasTS: r.Timestamp.OK, LogID: logID})
		if err != nil {
			return nil, internal(err)
		}
		if err := c.adoptChoice(ctx, int(r.Connector), string(r.IDTag), o.ID); err != nil {
			return nil, internal(err)
		}
		return map[string]any{"transactionId": o.ID, "idTagInfo": idTagInfo(o.Auth)}, nil
	case "StopTransaction":
		var r stopReq
		if e := parse(payload, &r); e != nil {
			return nil, e
		}
		var data []store.Sample
		data = append(data, samples(r.Data)...)
		err := st.StopSession(ctx, store.StopIn{CP: c.id, TxID: r.TxID.V, NoTx: !r.TxID.OK, MeterStop: r.MeterStop.V, NoMeter: !r.MeterStop.OK, TS: r.Timestamp.T, HasTS: r.Timestamp.OK,
			UID: string(r.IDTag), Reason: canon(string(r.Reason)), Data: data, LogID: logID})
		if err != nil {
			return nil, internal(err)
		}
		return map[string]any{}, nil
	case "MeterValues":
		var r meterReq
		if e := parse(payload, &r); e != nil {
			return nil, e
		}
		in := store.MeterIn{CP: c.id, Connector: int(r.Connector), Samples: samples(r.Values)}
		if r.TxID.OK {
			in.TxID, in.HasTx = r.TxID.V, true
		}
		out, err := st.AddMeterValues(ctx, in)
		if err != nil {
			return nil, internal(err)
		}
		if out.Unmatched && logID != 0 {
			log.Printf("ocpp: %s MeterValues for unknown transaction %d kept in the log", c.id, in.TxID)
			st.KeepFrame(ctx, logID)
		}
		if out.RemoteStop {
			go func() {
				if err := c.srv.RemoteStop(ctx, c.id, out.SessionID); err != nil {
					log.Printf("ocpp: limit stop for %s: %v", c.id, err)
					return
				}
				if err := st.LimitStopAccepted(ctx, out.SessionID); err != nil {
					log.Printf("ocpp: limit stop for %s: %v", c.id, err)
				}
			}()
		}
		return map[string]any{}, nil
	case "DataTransfer":
		return map[string]any{"status": "UnknownVendorId"}, nil
	case "DiagnosticsStatusNotification", "FirmwareStatusNotification":
		return map[string]any{}, nil
	}
	return nil, &callErr{"NotImplemented", action + " is not supported"}
}
