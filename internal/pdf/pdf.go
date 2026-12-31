// Package pdf renders a statement as an A4 document.
package pdf

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"fmt"
	"strings"
	"time"

	"codeberg.org/go-pdf/fpdf"

	"github.com/L480/plugkeeper/internal/store"
)

//go:embed fonts/FiraSans-Regular.ttf
var regular []byte

//go:embed fonts/FiraSans-SemiBold.ttf
var semibold []byte

// Charger is what the closing sentence tells about the meter.
type Charger struct{ Name, Vendor, Model, Serial string }

// Pay is the payment block; Matrix is the QR code without its quiet zone.
type Pay struct {
	Holder, IBAN, Reference, Amount string
	Matrix                          [][]bool
}

type Input struct {
	Statement store.Statement
	Currency  store.Currency
	Loc       *time.Location
	Chargers  []Charger
	Pay       *Pay
}

const (
	left, right, top, bottom = 18.0, 18.0, 18.0, 20.0
	pageW, pageH             = 210.0, 297.0
	rowH, headH              = 6.0, 9.0
)

var glyphs = cmap(regular)

// compress is off only in tests, which look into the file
var compress = true

// clean replaces what the font cannot draw (emoji, scripts it does not have) and control characters with a question mark.
func clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
			b.WriteByte(' ')
		case glyphs[r]:
			b.WriteRune(r)
		default:
			b.WriteByte('?')
		}
	}
	return b.String()
}

// cmap reads the characters of a TrueType font (format 4 subtable) so that text can be checked against it.
func cmap(font []byte) map[rune]bool {
	out := map[rune]bool{}
	u16 := func(o int) int { return int(binary.BigEndian.Uint16(font[o:])) }
	u32 := func(o int) int { return int(binary.BigEndian.Uint32(font[o:])) }
	for t, n := 0, u16(4); t < n; t++ {
		d := 12 + 16*t
		if string(font[d:d+4]) != "cmap" {
			continue
		}
		base := u32(d + 8)
		for s, m := 0, u16(base+2); s < m; s++ {
			sub := base + u32(base+4+8*s+4)
			if u16(sub) != 4 {
				continue
			}
			seg := u16(sub+6) / 2
			ends, starts, deltas, ranges := sub+14, sub+16+2*seg, sub+16+4*seg, sub+16+6*seg
			for i := 0; i < seg; i++ {
				for c := u16(starts + 2*i); c <= u16(ends+2*i) && c < 0xFFFF; c++ {
					g := c + u16(deltas+2*i)
					if ro := u16(ranges + 2*i); ro != 0 {
						g = u16(ranges + 2*i + ro + 2*(c-u16(starts+2*i)))
						if g != 0 {
							g += u16(deltas + 2*i)
						}
					}
					if g&0xFFFF != 0 {
						out[rune(c)] = true
					}
				}
			}
			return out
		}
	}
	return out
}

func kwh(wh int64) string {
	return fmt.Sprintf("%d.%02d", floorDiv(wh+5, 10)/100, floorDiv(wh+5, 10)%100)
}

// price in cents per kWh; a dynamic one can be negative.
func price(e4 int64) string {
	sign := ""
	if e4 < 0 {
		sign, e4 = "-", -e4
	}
	return fmt.Sprintf("%s%d.%02d", sign, e4/100, e4%100)
}

func kwh3(wh int64) string { return fmt.Sprintf("%d.%03d", wh/1000, wh%1000) }
func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

type col struct {
	head, unit string
	w          float64
	align      string
}

// Render draws the statement. The same input gives the same bytes: the dates in the file are the creation date of the statement.
func Render(in Input) ([]byte, error) {
	st, loc := in.Statement, in.Loc
	cancelled := st.Status == "cancelled"
	p := fpdf.New("P", "mm", "A4", "")
	p.SetCatalogSort(true)
	p.SetCompression(compress)
	p.SetCreationDate(st.CreatedAt)
	p.SetModificationDate(st.CreatedAt)
	p.SetTitle("Charging statement "+st.Number, true)
	p.SetAuthor("Plugkeeper", true)
	p.SetMargins(left, top, right)
	p.SetAutoPageBreak(false, 0)
	p.AddUTF8FontFromBytes("Fira", "", regular)
	p.AddUTF8FontFromBytes("Fira", "B", semibold)
	p.AliasNbPages("{nb}")
	ink := func() { p.SetTextColor(11, 42, 54) }
	muted := func() { p.SetTextColor(74, 98, 112) }
	p.SetHeaderFunc(func() {
		if cancelled {
			p.SetFillColor(185, 28, 28)
			p.Rect(0, 0, pageW, 11, "F")
			p.SetFont("Fira", "B", 11)
			p.SetTextColor(255, 255, 255)
			p.SetXY(0, 2.6)
			p.CellFormat(pageW, 6, "CANCELLED", "", 0, "C", false, 0, "")
		}
	})
	p.SetFooterFunc(func() {
		p.SetY(-12)
		p.SetFont("Fira", "", 8)
		muted()
		p.CellFormat(0, 5, fmt.Sprintf("Page %d of {nb}", p.PageNo()), "", 0, "C", false, 0, "")
		p.SetX(left)
		p.CellFormat(60, 5, clean(st.Number), "", 0, "L", false, 0, "")
	})
	p.AddPage()
	ink()
	p.SetFont("Fira", "B", 20)
	p.SetY(top + 2)
	p.CellFormat(0, 9, "Charging statement", "", 1, "L", false, 0, "")
	p.SetFont("Fira", "", 10)
	muted()
	p.CellFormat(0, 5, clean(st.Number), "", 1, "L", false, 0, "")
	p.Ln(4)
	day := func(t time.Time) string { return t.In(loc).Format("2006-01-02") }
	minute := func(t time.Time) string { return t.In(loc).Format("2006-01-02 15:04") }
	period := "up to " + st.PeriodEnd
	if len(st.Items) > 0 {
		period = day(st.Items[0].StartedAt) + " to " + st.PeriodEnd
	}
	// no payment status: it is only for whoever manages the payments
	facts := [][2]string{{"Person", st.PersonName}, {"Details", st.Details}, {"Period", period}, {"Created on", day(st.CreatedAt)}}
	if st.Details == "" {
		facts = append(facts[:1], facts[2:]...)
	}
	for _, kv := range facts {
		p.SetFont("Fira", "", 10)
		muted()
		p.CellFormat(28, 5.5, kv[0], "", 0, "L", false, 0, "")
		p.SetFont("Fira", "B", 10)
		ink()
		lines := strings.Split(kv[1], "\n")
		for i := range lines {
			lines[i] = clean(lines[i])
		}
		p.MultiCell(0, 5.5, strings.Join(lines, "\n"), "", "L", false)
	}
	p.Ln(5)

	several, overnight := false, false
	for _, it := range st.Items {
		if it.CPName != st.Items[0].CPName {
			several = true
		}
		if it.StoppedAt != nil && day(*it.StoppedAt) != day(it.StartedAt) {
			overnight = true
		}
	}
	cols := []col{{"Start", "", 26, "L"}, {"End", "", 26, "L"}, {"Card", "", 0, "L"}, {"Meter start", "kWh", 17, "R"}, {"Meter end", "kWh", 17, "R"}, {"Energy", "kWh", 13, "R"}, {"Price", in.Currency.Unit, 13, "R"}, {"Amount", "", 18, "R"}}
	if several {
		cols = append(cols[:3], append([]col{{"Charger", "", 0, "L"}}, cols[3:]...)...)
	}
	// card and charger share the rest by the width of their longest name
	rest, card, charger := pageW-left-right, 10.0, 10.0
	for _, c := range cols {
		rest -= c.w
	}
	p.SetFont("Fira", "", 8.5)
	for _, it := range st.Items {
		card = max(card, p.GetStringWidth(clean(it.CardLabel)))
		charger = max(charger, p.GetStringWidth(clean(it.CPName)))
	}
	cols[2].w = rest
	if several {
		card, charger = min(card, 60), min(charger, 60)
		cols[2].w = rest * (card + 2) / (card + charger + 4)
		cols[3].w = rest - cols[2].w
	}
	head := func() {
		p.SetFillColor(237, 244, 247)
		muted()
		p.SetFont("Fira", "B", 8)
		for _, c := range cols {
			p.CellFormat(c.w, 5, c.head, "", 0, c.align, true, 0, "")
		}
		p.Ln(-1)
		p.SetFont("Fira", "", 7.5)
		for _, c := range cols {
			p.CellFormat(c.w, 4, clean(c.unit), "B", 0, c.align, true, 0, "")
		}
		p.Ln(-1)
	}
	room := func(h float64) bool { return p.GetY()+h <= pageH-bottom }
	page := func() {
		p.AddPage()
		p.SetY(top + 2)
		if cancelled {
			p.SetY(top + 6)
		}
	}
	fit := func(s string, w float64) string {
		s = clean(s)
		if p.GetStringWidth(s) <= w-2 {
			return s
		}
		r := []rune(s)
		for len(r) > 0 && p.GetStringWidth(string(r)+"…") > w-2 {
			r = r[:len(r)-1]
		}
		return string(r) + "…"
	}
	head()
	p.SetFont("Fira", "", 8.5)
	for i, it := range st.Items {
		if !room(rowH + headH + 4*rowH) {
			page()
			head()
		}
		p.SetFont("Fira", "", 8.5)
		ink()
		end := "–"
		if it.StoppedAt != nil {
			end = minute(*it.StoppedAt)
		}
		meter := func(v *int64) string {
			if v == nil {
				return "–"
			}
			return kwh3(*v)
		}
		cells := []string{minute(it.StartedAt), end, it.CardLabel}
		if several {
			cells = append(cells, it.CPName)
		}
		cells = append(cells, meter(it.MeterStartWh), meter(it.MeterStopWh), kwh(it.EnergyWh), price(it.PriceE4), in.Currency.Format(it.AmountCents))
		if i%2 == 1 {
			p.SetFillColor(247, 250, 251)
		} else {
			p.SetFillColor(255, 255, 255)
		}
		for j, c := range cols {
			p.CellFormat(c.w, rowH, fit(cells[j], c.w), "", 0, c.align, true, 0, "")
		}
		p.Ln(-1)
	}
	if !room(8 + 70) {
		page()
	}
	p.SetFont("Fira", "B", 9.5)
	ink()
	p.SetDrawColor(11, 42, 54)
	p.SetFillColor(255, 255, 255)
	n := len(cols)
	lead := 0.0
	for _, c := range cols[:n-3] {
		lead += c.w
	}
	p.CellFormat(lead, 8, "Total", "T", 0, "L", false, 0, "")
	p.CellFormat(cols[n-3].w, 8, kwh(st.TotalWh), "T", 0, "R", false, 0, "")
	p.CellFormat(cols[n-2].w, 8, "", "T", 0, "R", false, 0, "")
	p.CellFormat(cols[n-1].w, 8, in.Currency.Format(st.TotalCents), "T", 1, "R", false, 0, "")
	p.Ln(6)

	if in.Pay != nil {
		payBlock(p, in.Pay, room, page, ink, muted)
	}

	p.SetFont("Fira", "", 8.5)
	muted()
	if overnight {
		p.MultiCell(0, 4.2, "A session that runs past midnight counts for the day it started.", "", "L", false)
	}
	p.MultiCell(0, 4.2, "Energy measured by the charger's built-in meter. Meter start and meter end are its readings.", "", "L", false)
	for _, c := range in.Chargers {
		var parts []string
		for _, v := range []string{c.Vendor, c.Model} {
			if v != "" {
				parts = append(parts, v)
			}
		}
		line := c.Name
		if len(parts) > 0 {
			line += ", " + strings.Join(parts, " ")
		}
		if c.Serial != "" {
			line += ", serial number " + c.Serial
		}
		p.MultiCell(0, 4.2, clean(line), "", "L", false)
	}
	var buf bytes.Buffer
	if err := p.Output(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// payBlock draws holder, IBAN, reference, amount and the QR code with a quiet zone of four modules, 38 mm square in all.
func payBlock(p *fpdf.Fpdf, pay *Pay, room func(float64) bool, page func(), ink, muted func()) {
	const size = 38.0
	if !room(size + 8) {
		page()
	}
	y := p.GetY()
	p.SetFont("Fira", "B", 10.5)
	ink()
	p.CellFormat(0, 6, "Pay by bank transfer", "", 1, "L", false, 0, "")
	rows := [][2]string{{"Account holder", pay.Holder}, {"IBAN", pay.IBAN}, {"Reference", pay.Reference}, {"Amount", pay.Amount}}
	for _, kv := range rows {
		p.SetFont("Fira", "", 9.5)
		muted()
		p.CellFormat(30, 5.5, kv[0], "", 0, "L", false, 0, "")
		p.SetFont("Fira", "B", 9.5)
		ink()
		p.CellFormat(100, 5.5, clean(kv[1]), "", 1, "L", false, 0, "")
	}
	p.SetFont("Fira", "", 8)
	muted()
	p.SetXY(left, y+6+5.5*4+1)
	p.CellFormat(120, 4, "Scan the code with your banking app to pre-fill the transfer details.", "", 1, "L", false, 0, "")
	n := len(pay.Matrix) + 8
	mod := size / float64(n)
	x0, y0 := pageW-right-size, y
	p.SetFillColor(255, 255, 255)
	p.Rect(x0, y0, size, size, "F")
	p.SetFillColor(0, 0, 0)
	for r, row := range pay.Matrix {
		for c := 0; c < len(row); c++ {
			if !row[c] {
				continue
			}
			e := c
			for e < len(row) && row[e] {
				e++
			}
			p.Rect(x0+float64(c+4)*mod, y0+float64(r+4)*mod, float64(e-c)*mod, mod, "F")
			c = e
		}
	}
	p.SetY(y0 + size + 4)
	p.SetX(left)
}
