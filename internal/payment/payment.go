// Package payment checks bank details and builds the EPC QR code ("GiroCode") that fills in a SEPA transfer.
package payment

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"regexp"
	"strings"
	"unicode/utf8"

	"rsc.io/qr"
)

// ibanLen is the length of an IBAN per country (SWIFT IBAN registry).
var ibanLen = map[string]int{
	"AD": 24, "AE": 23, "AL": 28, "AT": 20, "AZ": 28, "BA": 20, "BE": 16, "BG": 22, "BH": 22, "BR": 29, "BY": 28, "CH": 21,
	"CR": 22, "CY": 28, "CZ": 24, "DE": 22, "DK": 18, "DO": 28, "EE": 20, "EG": 29, "ES": 24, "FI": 18, "FO": 18, "FR": 27,
	"GB": 22, "GE": 22, "GI": 23, "GL": 18, "GR": 27, "GT": 28, "HR": 21, "HU": 28, "IE": 22, "IL": 23, "IQ": 23, "IS": 26,
	"IT": 27, "JO": 30, "KW": 30, "KZ": 20, "LB": 28, "LC": 32, "LI": 21, "LT": 20, "LU": 20, "LV": 21, "LY": 25, "MC": 27,
	"MD": 24, "ME": 22, "MK": 19, "MR": 27, "MT": 31, "MU": 30, "NL": 18, "NO": 15, "PK": 24, "PL": 28, "PS": 29, "PT": 25,
	"QA": 29, "RO": 24, "RS": 22, "SA": 24, "SC": 31, "SD": 18, "SE": 24, "SI": 19, "SK": 24, "SM": 27, "ST": 25, "SV": 28,
	"TL": 23, "TN": 24, "TR": 26, "UA": 29, "VA": 22, "VG": 24, "XK": 20,
}

// ibanDigits lists countries whose IBAN has only digits after the country code: there a letter is a typo, even if the check digits pass.
var ibanDigits = map[string]bool{
	"AT": true, "BE": true, "CZ": true, "DE": true, "DK": true, "EE": true, "ES": true, "FI": true, "HR": true, "HU": true, "IS": true,
	"LT": true, "NO": true, "PL": true, "PT": true, "SE": true, "SI": true, "SK": true,
}

// ErrIBAN is the message for every IBAN that does not pass.
var ErrIBAN = errors.New("This is not a valid IBAN")

// NormalizeIBAN drops spaces, upper-cases and checks length and check digits.
func NormalizeIBAN(s string) (string, error) {
	s = strings.ToUpper(strings.NewReplacer(" ", "", "\u00a0", "").Replace(s))
	n, ok := ibanLen[firstN(s, 2)]
	if !ok || len(s) != n {
		return "", ErrIBAN
	}
	rem := 0
	r := s[4:] + s[:4]
	for i := 0; i < len(r); i++ {
		c := r[i]
		switch {
		case c >= '0' && c <= '9':
			rem = (rem*10 + int(c-'0')) % 97
		case c >= 'A' && c <= 'Z' && (i >= len(s)-4 || !ibanDigits[s[:2]]):
			rem = (rem*100 + int(c-'A') + 10) % 97
		default:
			return "", ErrIBAN
		}
	}
	if rem != 1 {
		return "", ErrIBAN
	}
	return s, nil
}

func firstN(s string, n int) string {
	if len(s) < n {
		return s
	}
	return s[:n]
}

// FormatIBAN writes an IBAN in groups of four.
func FormatIBAN(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i += 4 {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(s[i:min(i+4, len(s))])
	}
	return b.String()
}

var bicRe = regexp.MustCompile(`^[A-Z]{6}[A-Z0-9]{2}([A-Z0-9]{3})?$`)

// NormalizeBIC accepts 8 or 11 characters; empty stays empty.
func NormalizeBIC(s string) (string, error) {
	s = strings.ToUpper(strings.ReplaceAll(s, " ", ""))
	if s != "" && !bicRe.MatchString(s) {
		return "", errors.New("The BIC must be 8 or 11 characters long")
	}
	return s, nil
}

// CheckName: the name of the account holder, 1 to 70 characters.
func CheckName(s string) (string, error) {
	s = strings.TrimSpace(s)
	n := utf8.RuneCountInString(s)
	if n < 1 || n > 70 {
		return "", errors.New("The account holder's name must be 1 to 70 characters long")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("The account holder's name must not contain control characters")
		}
	}
	return s, nil
}

// MaxCents is the highest amount a transfer can carry: 999999999.99.
const MaxCents = 99999999999

// EPC builds the payload of EPC069-12 version 002 (UTF-8, SEPA credit transfer, euros). The reference is free text.
func EPC(name, iban, bic string, cents int64, reference string) string {
	return strings.Join([]string{"BCD", "002", "1", "SCT", bic, name, iban, fmt.Sprintf("EUR%d.%02d", cents/100, cents%100), "", "", reference}, "\n")
}

// Matrix encodes the text with error correction M and returns the modules, true = dark, without the quiet zone.
func Matrix(text string) ([][]bool, error) {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return nil, err
	}
	m := make([][]bool, c.Size)
	for y := range m {
		m[y] = make([]bool, c.Size)
		for x := range m[y] {
			m[y][x] = c.Black(x, y)
		}
	}
	return m, nil
}

// PNG draws the code black on white with its quiet zone, 8 pixels per module: email programs show no SVG.
func PNG(m [][]bool) ([]byte, error) {
	const px = 8
	n := (len(m) + 2*Quiet) * px
	img := image.NewPaletted(image.Rect(0, 0, n, n), color.Palette{color.White, color.Black})
	for y, row := range m {
		for x, dark := range row {
			if !dark {
				continue
			}
			for i := 0; i < px*px; i++ {
				img.SetColorIndex((x+Quiet)*px+i%px, (y+Quiet)*px+i/px, 1)
			}
		}
	}
	var b bytes.Buffer
	err := png.Encode(&b, img)
	return b.Bytes(), err
}

// Quiet is the empty border around the code, in modules.
const Quiet = 4

// SVG draws the code black on white with its quiet zone, so it reads the same in dark mode.
func SVG(m [][]bool) string {
	n := len(m) + 2*Quiet
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges" role="img" aria-label="Payment QR code"><rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, n, n, n, n)
	for y, row := range m {
		for x := 0; x < len(row); x++ {
			if !row[x] {
				continue
			}
			e := x
			for e < len(row) && row[e] {
				e++
			}
			fmt.Fprintf(&b, "M%d %dh%dv1h-%dz", x+Quiet, y+Quiet, e-x, e-x)
			x = e
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String()
}
