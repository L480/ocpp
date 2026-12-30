// Package email renders Jinja2 templates and sends email over SMTP (stdlib only).
package email

import (
	"context"
	"errors"
	"fmt"
	"html"
	"math"
	"regexp"
	"strings"
	"time"

	minijinja "github.com/mitsuhiko/minijinja/minijinja-go/v2"
	"github.com/mitsuhiko/minijinja/minijinja-go/v2/value"

	"github.com/L480/plugkeeper/internal/store"
)

const (
	maxOutput = 1 << 20
	fuel      = 200000
)

// RenderError carries the line of a template problem.
type RenderError struct {
	Line int
	Msg  string
}

func (e *RenderError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("%s (line %d)", e.Msg, e.Line)
	}
	return e.Msg
}

// Renderer is safe for concurrent use; every call builds a fresh environment.
type Renderer struct {
	Loc      *time.Location
	Currency func(context.Context) store.Currency // nil: the default
}

func kwhText(wh int64) string {
	wh = (wh + 5) / 10
	return fmt.Sprintf("%d.%02d kWh", wh/100, wh%100)
}

func num(v value.Value) (float64, bool) {
	if i, ok := v.AsInt(); ok {
		return float64(i), true
	}
	return v.AsFloat()
}

func (r *Renderer) env(name string) *minijinja.Environment {
	e := minijinja.NewEnvironment()
	e.SetUndefinedBehavior(minijinja.UndefinedStrict)
	e.SetRecursionLimit(40)
	e.SetDebug(true)
	f := uint64(fuel)
	e.SetFuel(&f)
	e.SetLoader(func(n string) (string, error) { return "", errors.New("includes are not available") })
	cur := store.Currencies[0]
	if r.Currency != nil {
		cur = r.Currency(context.Background())
	}
	e.AddGlobal("currency", value.FromAny(map[string]any{"code": cur.Code, "unit": cur.Unit}))
	e.AddFilter("money", func(_ minijinja.FilterState, v value.Value, _ []value.Value, _ map[string]value.Value) (value.Value, error) {
		n, ok := num(v)
		if !ok {
			return value.Undefined(), errors.New("money needs a number of cents")
		}
		return value.FromString(cur.Format(int64(math.Round(n)))), nil
	})
	e.AddFilter("kwh", func(_ minijinja.FilterState, v value.Value, _ []value.Value, _ map[string]value.Value) (value.Value, error) {
		n, ok := num(v)
		if !ok {
			return value.Undefined(), errors.New("kwh needs a number")
		}
		return value.FromString(kwhText(int64(math.Round(n * 1000)))), nil
	})
	local := func(layout string) minijinja.FilterFunc {
		return func(_ minijinja.FilterState, v value.Value, _ []value.Value, _ map[string]value.Value) (value.Value, error) {
			s, ok := v.AsString()
			if !ok {
				return value.Undefined(), errors.New("date needs a timestamp string")
			}
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				return value.FromString(s), nil
			}
			return value.FromString(t.In(r.Loc).Format(layout)), nil
		}
	}
	e.AddFilter("date", local("2006-01-02"))
	e.AddFilter("datetime", local("2006-01-02 15:04"))
	return e
}

// Render runs one template. The name decides escaping: .html escapes for HTML, .json encodes values as JSON.
func (r *Renderer) Render(name, src string, data map[string]any) (out string, err error) {
	defer func() {
		if p := recover(); p != nil {
			out, err = "", &RenderError{Msg: fmt.Sprintf("template failed: %v", p)}
		}
	}()
	e := r.env(name)
	t, err := e.TemplateFromNamedString(name, src)
	if err != nil {
		return "", asRenderError(err)
	}
	out, err = t.Render(data)
	if err != nil {
		return "", asRenderError(err)
	}
	if len(out) > maxOutput {
		return "", &RenderError{Msg: "output is larger than 1 MiB"}
	}
	return out, nil
}

func asRenderError(err error) error {
	var me *minijinja.Error
	if errors.As(err, &me) {
		re := &RenderError{Msg: strings.TrimSpace(fmt.Sprintf("%s: %s", me.Kind, me.Message))}
		if me.Span != nil {
			re.Line = int(me.Span.StartLine)
		}
		if me.Kind == minijinja.ErrOutOfFuel {
			re.Msg = "the template does too much work (endless loop?)"
		}
		return re
	}
	return &RenderError{Msg: err.Error()}
}

var (
	reDrop  = regexp.MustCompile(`(?is)<(style|script|head)\b.*?</(style|script|head)>`)
	reBreak = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|h[1-6]|tr|li|table)>`)
	reCell  = regexp.MustCompile(`(?i)</(td|th)>`)
	reTag   = regexp.MustCompile(`(?s)<[^>]*>`)
	reSpace = regexp.MustCompile(`[ \t\r\f\v\x{a0}]+`)
)

// PlainText derives the text alternative: one line per table row, cells separated by " | ".
func PlainText(h string) string {
	s := reDrop.ReplaceAllString(strings.Join(strings.Fields(h), " "), "")
	s = reCell.ReplaceAllString(s, " | ")
	s = reBreak.ReplaceAllString(s, "\n")
	s = reTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(reSpace.ReplaceAllString(l, " "))
		l = strings.TrimSpace(strings.TrimSuffix(l, "|"))
		l = strings.TrimPrefix(l, "| ")
		if l == "" && (len(lines) == 0 || lines[len(lines)-1] == "") {
			continue
		}
		lines = append(lines, l)
	}
	return strings.TrimSpace(strings.Join(lines, "\n")) + "\n"
}
