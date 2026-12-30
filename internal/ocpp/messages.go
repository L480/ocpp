package ocpp

import (
	"math"
	"strconv"
	"strings"

	"github.com/L480/plugkeeper/internal/store"
)

type bootReq struct {
	Vendor      fstr `json:"chargePointVendor"`
	Model       fstr `json:"chargePointModel"`
	Serial      fstr `json:"chargePointSerialNumber"`
	BoxSerial   fstr `json:"chargeBoxSerialNumber"`
	Firmware    fstr `json:"firmwareVersion"`
	MeterType   fstr `json:"meterType"`
	MeterSerial fstr `json:"meterSerialNumber"`
}

type statusReq struct {
	Connector  fint  `json:"connectorId"`
	Status     fstr  `json:"status"`
	ErrorCode  fstr  `json:"errorCode"`
	Info       fstr  `json:"info"`
	VendorCode fstr  `json:"vendorErrorCode"`
	Timestamp  ftime `json:"timestamp"`
}

type authReq struct {
	IDTag fstr `json:"idTag"`
}

type startReq struct {
	Connector  fint  `json:"connectorId"`
	IDTag      fstr  `json:"idTag"`
	MeterStart fnum  `json:"meterStart"`
	Timestamp  ftime `json:"timestamp"`
}

type sampledValue struct {
	Value     fstr `json:"value"`
	Measurand fstr `json:"measurand"`
	Unit      fstr `json:"unit"`
	Phase     fstr `json:"phase"`
	Location  fstr `json:"location"`
	Format    fstr `json:"format"`
}

type meterValue struct {
	Timestamp ftime          `json:"timestamp"`
	Sampled   []sampledValue `json:"sampledValue"`
}

type stopReq struct {
	TxID      fnum         `json:"transactionId"`
	IDTag     fstr         `json:"idTag"`
	MeterStop fnum         `json:"meterStop"`
	Timestamp ftime        `json:"timestamp"`
	Reason    fstr         `json:"reason"`
	Data      []meterValue `json:"transactionData"`
}

type meterReq struct {
	Connector fint         `json:"connectorId"`
	TxID      fnum         `json:"transactionId"`
	Values    []meterValue `json:"meterValue"`
}

func idTagInfo(a store.AuthResult) map[string]any {
	m := map[string]any{"status": a.Status}
	if a.Parent != "" {
		m["parentIdTag"] = a.Parent
	}
	if a.Expiry != nil {
		m["expiryDate"] = ocppTime(*a.Expiry)
	}
	return m
}

// samples converts raw sampled values into canonical Wh / W samples.
func samples(vs []meterValue) []store.Sample {
	var out []store.Sample
	for _, mv := range vs {
		s := store.Sample{TS: mv.Timestamp.T, HasTS: mv.Timestamp.OK}
		var phases, total *int64
		var phaseSum int64
		var ph3 bool
		for _, sv := range mv.Sampled {
			meas := string(sv.Measurand)
			if meas == "" {
				meas = "Energy.Active.Import.Register"
			}
			if strings.EqualFold(string(sv.Format), "SignedData") || sv.Location == "EV" || sv.Location == "Body" || sv.Location == "Cable" {
				continue
			}
			v, err := strconv.ParseFloat(strings.TrimSpace(string(sv.Value)), 64)
			if err != nil {
				continue
			}
			unit := strings.ToLower(string(sv.Unit))
			if unit == "kwh" || unit == "kw" {
				v *= 1000
			}
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1e13 { // not a usable reading
				continue
			}
			switch {
			case strings.EqualFold(meas, "Current.Import") || strings.EqualFold(meas, "Voltage"):
				if phaseValue(&s, meas, string(sv.Phase), unit, v) {
					ph3 = true
				}
			case strings.EqualFold(meas, "Energy.Active.Import.Register") && sv.Phase == "":
				w := int64(v + 0.5)
				s.EnergyWh = &w
			case strings.EqualFold(meas, "Power.Active.Import"):
				w := int64(v + 0.5)
				ph := strings.ToUpper(string(sv.Phase))
				switch {
				case ph == "":
					total = &w
				case ph == "L1" || ph == "L2" || ph == "L3" || ph == "L1-N" || ph == "L2-N" || ph == "L3-N":
					phaseSum += w
					one := int64(1)
					phases = &one
				}
			}
		}
		if total != nil {
			s.PowerW = total
		} else if phases != nil {
			s.PowerW = &phaseSum
		}
		if s.EnergyWh != nil || s.PowerW != nil || ph3 {
			out = append(out, s)
		}
	}
	return out
}
