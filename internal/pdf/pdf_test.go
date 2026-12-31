package pdf

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/payment"
	"github.com/L480/plugkeeper/internal/store"
)

var berlin, _ = time.LoadLocation("Europe/Berlin")

func input(t *testing.T) Input {
	st, _ := email.SampleStatement(berlin)
	for i := range st.Items {
		a := int64(12000 + i*30000)
		b := a + st.Items[i].EnergyWh
		st.Items[i].MeterStartWh, st.Items[i].MeterStopWh = &a, &b
	}
	return Input{Statement: st, Currency: store.Currencies[0], Loc: berlin, Chargers: []Charger{{"Garage", "Vestel", "EVC04", "A1B2C3"}}}
}

func pages(b []byte) int { return len(regexp.MustCompile(`/Type /Page[^s]`).FindAll(b, -1)) }

func render(t *testing.T, in Input) []byte {
	t.Helper()
	b, err := Render(in)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(b, []byte("%PDF-")) || !bytes.HasSuffix(bytes.TrimSpace(b), []byte("%%EOF")) {
		t.Fatalf("not a PDF: %q", b[:20])
	}
	return b
}

func many(in Input, n int) Input {
	base := in.Statement.Items[0]
	in.Statement.Items = nil
	for i := 0; i < n; i++ {
		it := base
		it.SessionID = int64(i + 1)
		it.StartedAt = base.StartedAt.Add(time.Duration(i) * 6 * time.Hour)
		e := it.StartedAt.Add(time.Hour)
		it.StoppedAt = &e
		in.Statement.Items = append(in.Statement.Items, it)
	}
	in.Statement.Count = n
	return in
}

func TestOnePageForANormalMonth(t *testing.T) {
	in := input(t)
	b := render(t, in)
	if pages(b) != 1 {
		t.Fatalf("%d pages for %d sessions", pages(b), len(in.Statement.Items))
	}
	if len(b) > 400_000 {
		t.Errorf("%d bytes", len(b))
	}
}

func TestSameDataSameBytes(t *testing.T) {
	in := input(t)
	if !bytes.Equal(render(t, in), render(t, in)) {
		t.Fatal("two renderings differ")
	}
	later := in
	time.Sleep(1100 * time.Millisecond)
	if !bytes.Equal(render(t, in), render(t, later)) {
		t.Fatal("the clock leaks into the file")
	}
}

func TestPageBreaks(t *testing.T) {
	in := many(input(t), 100)
	b := render(t, in)
	n := pages(b)
	if n < 3 || n > 5 {
		t.Fatalf("%d pages for 100 sessions", n)
	}
}

func TestNamesNeverBreakTheFile(t *testing.T) {
	in := input(t)
	for _, name := range []string{"Jörg Müller-Lüdenscheidt", "Zoë Ångström €", "Анна Петрова", "Αλέξανδρος", "Anna 🚗⚡ Beispiel", "日本語の名前", "tab\there\nnewline", strings.Repeat("Sehr langer Name ", 30), ""} {
		in.Statement.PersonName = name
		in.Statement.Items[0].CardLabel = name
		in.Statement.Items[0].CPName = name
		render(t, in)
	}
	if got := clean("Anna 🚗 日本"); got != "Anna ? ??" {
		t.Errorf("%q", got)
	}
	for _, r := range "äöüßÄÖÜ€éèçñłřőŐ—–…„“”·αβγЖЯ" {
		if !glyphs[r] {
			t.Errorf("the font has no %q", r)
		}
	}
}

func TestSeveralChargersAndNoMeter(t *testing.T) {
	in := many(input(t), 4)
	in.Statement.Items[1].CPName = "Carport"
	in.Statement.Items[2].MeterStartWh, in.Statement.Items[2].MeterStopWh, in.Statement.Items[2].StoppedAt = nil, nil, nil
	render(t, in)
}

func TestPrice(t *testing.T) {
	for e4, want := range map[int64]string{3436: "34.36", 0: "0.00", 5: "0.05", -525: "-5.25", -5: "-0.05"} {
		if got := price(e4); got != want {
			t.Errorf("%d: %s, want %s", e4, got, want)
		}
	}
}

func TestStates(t *testing.T) {
	in := input(t)
	now := in.Statement.CreatedAt.Add(48 * time.Hour)
	open := render(t, in)
	in.Statement.Status, in.Statement.PaidAt = "paid", &now
	paid := render(t, in)
	in.Statement.Status, in.Statement.PaidAt, in.Statement.CancelledAt = "cancelled", nil, &now
	cancelled := render(t, in)
	if !bytes.Equal(open, paid) {
		t.Fatal("the payment status is in the PDF")
	}
	if bytes.Equal(open, cancelled) {
		t.Fatal("a cancelled statement looks like an open one")
	}
	compress = false
	defer func() { compress = true }()
	if !strings.Contains(string(render(t, in)), "185 28 28") && !strings.Contains(string(render(t, in)), "0.725") {
		t.Error("no red banner")
	}
}

func TestPaymentBlock(t *testing.T) {
	in := input(t)
	plain := render(t, in)
	m, err := payment.Matrix(payment.EPC("Anna Beispiel", "DE89370400440532013000", "", 1654, "Statement 2026-001"))
	if err != nil {
		t.Fatal(err)
	}
	in.Pay = &Pay{Holder: "Anna Beispiel", IBAN: payment.FormatIBAN("DE89370400440532013000"), Reference: "Statement 2026-001", Amount: "16.54 €", Matrix: m}
	withQR := render(t, in)
	if len(withQR) <= len(plain) || pages(withQR) != 1 {
		t.Fatalf("%d %d, %d pages", len(plain), len(withQR), pages(withQR))
	}
	// at the end of a full page the block moves to the next one
	full := many(in, 38)
	if n := pages(render(t, full)); n < 1 || n > 3 {
		t.Fatalf("%d pages", n)
	}
}

func TestPastMidnightAndDetails(t *testing.T) {
	compress = false
	defer func() { compress = true }()
	in := input(t)
	// the sample has one session past midnight; without it the note goes away
	overnight := render(t, in)
	stop := in.Statement.Items[1].StartedAt.Add(time.Hour)
	in.Statement.Items[1].StoppedAt = &stop
	sameDay := render(t, in)
	if len(sameDay) >= len(overnight) {
		t.Fatalf("no note about midnight: %d and %d bytes", len(overnight), len(sameDay))
	}
	in.Statement.Details = "Employee 4711\nMusterstraße 1\n12345 Musterstadt 🚗"
	details := render(t, in)
	if pages(details) != 1 || len(details) <= len(sameDay) {
		t.Fatalf("%d pages, %d and %d bytes", pages(details), len(details), len(sameDay))
	}
	// the most that can be entered still fits, also as one word
	for _, d := range []string{strings.Repeat("W", 300), strings.Repeat("Wort ", 60), strings.Repeat("x\n", 4) + "x"} {
		in.Statement.Details = d
		if n := pages(render(t, in)); n != 1 {
			t.Fatalf("%d pages", n)
		}
	}
}

// The font has digits of different widths, so a time that fits says nothing about the next one.
func TestTimesAndUsualNamesAreNotCut(t *testing.T) {
	compress = false
	defer func() { compress = true }()
	const cut = "\x20\x26" // "…" in UTF-16
	in := input(t)
	base := in.Statement.Items[0]
	base.CardLabel = "VW ID.4, M-AB 1234"
	fill := func() Input {
		x := in
		x.Statement.Items = nil
		for i := 0; i < 500; i++ {
			it := base
			it.StartedAt = base.StartedAt.Add(time.Duration(i) * (31*time.Hour + 17*time.Minute))
			e := it.StartedAt.Add(9*time.Hour + 21*time.Minute)
			it.StoppedAt = &e
			m, n := int64(123456789), int64(123476768)
			it.MeterStartWh, it.MeterStopWh, it.EnergyWh, it.AmountCents, it.PriceE4 = &m, &n, 200080, 200088, -20080
			if i%2 == 1 {
				it.CPName = "Carport"
			}
			x.Statement.Items = append(x.Statement.Items, it)
		}
		return x
	}
	if b := render(t, fill()); bytes.Contains(b, []byte(cut)) {
		t.Error("something is cut")
	}
	base.CardLabel = strings.Repeat("Sehr langer Name ", 30)
	if b := render(t, fill()); !bytes.Contains(b, []byte(cut)) {
		t.Error("a cut is not recognised, so this test proves nothing")
	}
}
