package alerts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The shipped rule file is valid and holds the design's three rules.
func TestShippedRules(t *testing.T) {
	rules, err := LoadFile(filepath.Join("..", "..", "deploy", "alerts.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Rule{
		{ID: "low_battery", Metric: "battery_pct", Breach: Cond{Less, 20}, Clear: Cond{GreaterEqual, 25}, Severity: SeverityWarn},
		{ID: "motor_overheat", Metric: "motor_temp_c", Breach: Cond{Greater, 85}, Clear: Cond{LessEqual, 80}, Severity: SeverityCritical},
		{ID: "weak_signal", Metric: "signal_dbm", Breach: Cond{Less, -100}, Clear: Cond{GreaterEqual, -95}, For: 5 * time.Second, Severity: SeverityWarn},
	}
	if len(rules) != len(want) {
		t.Fatalf("got %d rules, want %d", len(rules), len(want))
	}
	for i := range want {
		if rules[i] != want[i] {
			t.Errorf("rule %d: got %+v, want %+v", i, rules[i], want[i])
		}
	}
}

func TestLoadFileErrorsNameTheFile(t *testing.T) {
	if _, err := LoadFile(filepath.Join(t.TempDir(), "missing.yaml")); err == nil || !strings.Contains(err.Error(), "alert rules: open") {
		t.Fatalf("missing file: %v", err)
	}
	path := filepath.Join(t.TempDir(), "alerts.yaml")
	if err := os.WriteFile(path, []byte("rules: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(path); err == nil || !strings.Contains(err.Error(), "alert rules "+path+": no rules") {
		t.Fatalf("empty rules: %v", err)
	}
}

const good = `
  - id: r
    metric: battery_pct
    breach: "< 20"
    clear: ">= 25"
    severity: WARN
`

func TestParseRejects(t *testing.T) {
	for _, tc := range []struct {
		name, yaml string
		want       []string // every part must appear in the error
	}{
		{"not yaml", "rules: [", []string{"yaml"}},
		{"empty file", "", []string{"no rules"}},
		{"unknown top-level key", "rule:" + good, []string{"rule"}},
		{"unknown rule field", "rules:" + good + "    threshold: 3\n", []string{"threshold"}},
		{"duplicate id", "rules:" + good + good, []string{`rule 2 (r): id used twice`}},
		{"bad id", rule("id: Low-Battery"), []string{`rule 1 (Low-Battery): id "Low-Battery"`}},
		{"missing id", rule("id: ''"), []string{`rule 1 (no id): id ""`}},
		{"unknown metric", rule("metric: altitude"), []string{`metric "altitude": want one of battery_pct, motor_temp_c, signal_dbm`}},
		{"bad severity", rule("severity: warning"), []string{`severity "warning": want WARN or CRITICAL`}},
		{"breach without op", rule(`breach: "20"`), []string{`breach "20": want a comparison`}},
		{"breach with bad op", rule(`breach: "== 20"`), []string{`breach "== 20"`}},
		{"breach not a number", rule(`breach: "< twenty"`), []string{`"twenty" is not a finite number`}},
		{"breach infinite", rule(`breach: "< Inf"`), []string{`"Inf" is not a finite number`}},
		{"breach NaN", rule(`breach: "< NaN"`), []string{`"NaN" is not a finite number`}},
		{"missing clear", rule(`clear: ''`), []string{`clear "": want a comparison`}},
		{"clear same direction", rule(`clear: "< 10"`), []string{`clear "< 10": must point the other way from breach "< 20"`}},
		{"clear equal to breach", rule(`clear: ">= 20"`), []string{`clear ">= 20": its threshold must be safer than breach "< 20"`}},
		{"clear past breach (low)", rule(`clear: "> 15"`), []string{"must be safer"}},
		{"clear past breach (high)", strings.NewReplacer(`"< 20"`, `"> 85"`, `">= 25"`, `"<= 90"`).Replace(rule("")), []string{`clear "<= 90": its threshold must be safer than breach "> 85"`}},
		{"bad for", rule("for: soon"), []string{`for "soon": want a duration`}},
		{"for without unit", rule("for: 5"), []string{`for "5"`}},
		{"negative for", rule("for: -1s"), []string{`for "-1s"`}},
		{"every problem at once", "rules:\n  - {id: r, metric: x, breach: \"< 1\", clear: \"> 2\", severity: y, for: z}\n", []string{`metric "x"`, `severity "y"`, `for "z"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil {
				t.Fatal("no error")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
		})
	}
}

// rule is the good rule with one "key: value" field replaced (or added).
func rule(field string) string {
	out := "rules:" + good
	if field == "" {
		return out
	}
	key, _, _ := strings.Cut(field, ":")
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if before, _, ok := strings.Cut(l, key+":"); ok {
			lines[i] = before + field
			return strings.Join(lines, "\n")
		}
	}
	return out + "    " + field + "\n"
}

func TestParseAcceptsEveryOperatorAndForms(t *testing.T) {
	rules, err := Parse([]byte(`rules:
  - {id: a, metric: motor_temp_c, breach: ">=90", clear: "< 80.5", severity: CRITICAL, for: 0s}
  - {id: b, metric: signal_dbm, breach: "  <= -100 ", clear: "> -95", severity: WARN, for: 1500ms}
`))
	if err != nil {
		t.Fatal(err)
	}
	if rules[0].Breach != (Cond{GreaterEqual, 90}) || rules[0].Clear != (Cond{Less, 80.5}) || rules[0].For != 0 {
		t.Errorf("a: %+v", rules[0])
	}
	if rules[1].Breach != (Cond{LessEqual, -100}) || rules[1].Clear != (Cond{Greater, -95}) || rules[1].For != 1500*time.Millisecond {
		t.Errorf("b: %+v", rules[1])
	}
}

func TestCondHolds(t *testing.T) {
	for _, tc := range []struct {
		c    Cond
		v    float64
		want bool
	}{
		{Cond{Less, 20}, 19.9, true}, {Cond{Less, 20}, 20, false},
		{Cond{LessEqual, 20}, 20, true}, {Cond{LessEqual, 20}, 20.1, false},
		{Cond{Greater, 85}, 85.1, true}, {Cond{Greater, 85}, 85, false},
		{Cond{GreaterEqual, 85}, 85, true}, {Cond{GreaterEqual, 85}, 84.9, false},
		{Cond{}, 0, false}, {Cond{Op: "==", Value: 1}, 1, false}, // never valid: never holds
	} {
		if got := tc.c.Holds(tc.v); got != tc.want {
			t.Errorf("%s holds for %v: got %v", tc.c, tc.v, got)
		}
	}
}

// The API sends For in whole milliseconds.
func TestRuleJSON(t *testing.T) {
	b, err := json.Marshal(Rule{ID: "w", Metric: "signal_dbm", Breach: Cond{Less, -100}, Clear: Cond{GreaterEqual, -95}, For: 1500 * time.Millisecond, Severity: SeverityWarn})
	want := `{"id":"w","metric":"signal_dbm","breach":{"op":"\u003c","value":-100},"clear":{"op":"\u003e=","value":-95},"severity":"WARN","for_ms":1500}`
	if err != nil || string(b) != want {
		t.Fatalf("got %s, %v", b, err)
	}
}

func TestSeverityRank(t *testing.T) {
	if SeverityRank(SeverityCritical) <= SeverityRank(SeverityWarn) || SeverityRank(SeverityWarn) <= SeverityRank("") || SeverityRank("x") != 0 {
		t.Fatal("severity order")
	}
}
