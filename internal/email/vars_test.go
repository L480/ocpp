package email

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// the variable list of the email editor names exactly what the renderer provides
func TestEditorListsEveryStatementVariable(t *testing.T) {
	src, err := os.ReadFile("../../web/email.js")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)VARS_STATEMENT = \[(.*?)\n\];`).FindStringSubmatch(string(src))
	if block == nil {
		t.Fatal("variable list not found")
	}
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile(`\['([^']*)',`).FindAllStringSubmatch(block[1], -1) {
		if m[1] == "Filters" {
			continue
		}
		for _, v := range strings.Split(m[1], ",") {
			listed[strings.TrimSpace(v)] = true
		}
	}
	st, email := SampleStatement(berlin)
	real := []string{"currency.code", "currency.unit"} // from the renderer
	for k, v := range StatementContext(st, email, berlin, 1) {
		if m, ok := v.(map[string]any); ok {
			for k2 := range m {
				real = append(real, k+"."+k2)
			}
		} else {
			real = append(real, k)
		}
	}
	sort.Strings(real)
	for _, v := range real {
		if !listed[v] {
			t.Errorf("%s is provided but not listed in the editor", v)
		}
		delete(listed, v)
	}
	for v := range listed {
		t.Errorf("%s is listed in the editor but not provided", v)
	}
}
