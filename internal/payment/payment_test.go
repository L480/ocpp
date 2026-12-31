package payment

import (
	"bytes"
	"image/png"
	"strconv"
	"strings"
	"testing"
)

func TestIBAN(t *testing.T) {
	for _, ok := range []string{
		"DE89 3704 0044 0532 0130 00", "gb82west12345698765432", "FR1420041010050500013M02606", "NL91ABNA0417164300",
		"CH9300762011623852957", "AT611904300234573201", "IT60X0542811101000000123456", "ES9121000418450200051332",
		"BE68539007547034", "PL61109010140000071219812874", "LU280019400644750000", "NO9386011117947", "SE4550000000058398257466",
		"DK5000400440116243", "IE29AIBK93115212345678", "PT50000201231234567890154", "FI2112345600000785",
	} {
		got, err := NormalizeIBAN(ok)
		if err != nil || strings.ContainsAny(got, " abcdefghijklmnopqrstuvwxyz") {
			t.Errorf("%q: %q %v", ok, got, err)
		}
	}
	for name, bad := range map[string]string{
		"check digits": "DE89370400440532013001", "short": "DE8937040044053201300", "long": "DE893704004405320130000", "country": "XX89370400440532013000",
		"empty": "", "letters": "DE89 3704 0044 0532 0130 0A", "swapped": "DE98370400440532013000", "gb length": "GB82WEST1234569876543", "symbol": "DE89-3704-0044-0532-0130-00",
		"letter O for a zero, check digits pass": "SE45 5000 0O00 0583 9825 7466", "french letter": "FR1420041010050500013m02606é",
	} {
		if _, err := NormalizeIBAN(bad); err == nil {
			t.Errorf("%s accepted: %q", name, bad)
		}
	}
	if got := FormatIBAN("DE89370400440532013000"); got != "DE89 3704 0044 0532 0130 00" {
		t.Error(got)
	}
}

func TestBICAndName(t *testing.T) {
	for in, want := range map[string]string{"": "", "COBADEFFXXX": "COBADEFFXXX", "cobadeff": "COBADEFF", "COBA DEFF": "COBADEFF"} {
		if got, err := NormalizeBIC(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"COBADEF", "COBADEFFXX", "COBADEFFXXXX", "1OBADEFF", "COBA-DEFF"} {
		if _, err := NormalizeBIC(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := CheckName(strings.Repeat("ä", 70)); err != nil {
		t.Error("70 characters are fine, bytes do not count:", err)
	}
	for _, bad := range []string{"", "   ", strings.Repeat("a", 71), "A\nB"} {
		if _, err := CheckName(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if got, _ := CheckName("  Anna Beispiel "); got != "Anna Beispiel" {
		t.Error(got)
	}
}

func TestEPCPayloadByteForByte(t *testing.T) {
	got := EPC("Anna Beispiel", "DE89370400440532013000", "COBADEFFXXX", 1234, "Statement 2026-001")
	want := "BCD\n002\n1\nSCT\nCOBADEFFXXX\nAnna Beispiel\nDE89370400440532013000\nEUR12.34\n\n\nStatement 2026-001"
	if got != want {
		t.Fatalf("%q", got)
	}
	if got := EPC("A", "DE89370400440532013000", "", 5, "x"); got != "BCD\n002\n1\nSCT\n\nA\nDE89370400440532013000\nEUR0.05\n\n\nx" {
		t.Fatalf("%q", got)
	}
	if got := EPC("A", "DE89370400440532013000", "", MaxCents, "x"); !strings.Contains(got, "\nEUR999999999.99\n") {
		t.Fatalf("%q", got)
	}
}

func TestMatrixIsAQRCode(t *testing.T) {
	text := EPC("Anna Beispiel", "DE89370400440532013000", "", 1234, "Statement 2026-001")
	m, err := Matrix(text)
	if err != nil {
		t.Fatal(err)
	}
	n := len(m)
	if (n-17)%4 != 0 || n < 21 || n > 69 { // versions 1 to 13, the EPC limit
		t.Fatalf("size %d", n)
	}
	// the three finder patterns: a 7x7 ring around a 3x3 centre
	for _, o := range [][2]int{{0, 0}, {n - 7, 0}, {0, n - 7}} {
		for y := 0; y < 7; y++ {
			for x := 0; x < 7; x++ {
				ring := x == 0 || x == 6 || y == 0 || y == 6
				centre := x >= 2 && x <= 4 && y >= 2 && y <= 4
				if m[o[1]+y][o[0]+x] != (ring || centre) {
					t.Fatalf("finder pattern at %v (%d,%d)", o, x, y)
				}
			}
		}
	}
	again, _ := Matrix(text)
	other, _ := Matrix(text + "!")
	same := func(a, b [][]bool) bool {
		if len(a) != len(b) {
			return false
		}
		for y := range a {
			for x := range a[y] {
				if a[y][x] != b[y][x] {
					return false
				}
			}
		}
		return true
	}
	if !same(m, again) || same(m, other) {
		t.Fatal("not deterministic or ignores the text")
	}
}

func TestSVG(t *testing.T) {
	m, _ := Matrix("BCD")
	s := SVG(m)
	n := len(m) + 2*Quiet
	if !strings.HasPrefix(s, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 `) || !strings.Contains(s, `<rect width="`) || !strings.Contains(s, `fill="#fff"`) || !strings.Contains(s, `fill="#000"`) || !strings.HasSuffix(s, "</svg>") {
		t.Fatal(s[:120])
	}
	if !strings.Contains(s, `viewBox="0 0 `+itoa(n)+` `+itoa(n)+`"`) {
		t.Fatal("viewBox")
	}
	if !strings.Contains(s, "M4 4h7v1h-7z") { // the top row of the first finder pattern starts after the quiet zone
		t.Fatal(s)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestPNGHasTheSameModules(t *testing.T) {
	m, err := Matrix("BCD\n002")
	if err != nil {
		t.Fatal(err)
	}
	b, err := PNG(m)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil || img.Bounds().Dx() != (len(m)+2*Quiet)*8 || img.Bounds().Dx() != img.Bounds().Dy() {
		t.Fatal(err, img.Bounds())
	}
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < img.Bounds().Dx(); x++ {
			mx, my := x/8-Quiet, y/8-Quiet
			want := mx >= 0 && my >= 0 && mx < len(m) && my < len(m) && m[my][mx]
			if r, _, _, _ := img.At(x, y).RGBA(); (r == 0) != want {
				t.Fatalf("pixel %d,%d", x, y)
			}
		}
	}
}
