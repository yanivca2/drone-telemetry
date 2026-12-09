// Package alerts holds the alert rules and the alert state machine (central
// server design, "Alert engine"). It does no I/O beyond reading the rule
// file, so every rule can be tested without a network or a database.
package alerts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
)

// Metrics are the telemetry fields a rule can watch.
var Metrics = []string{"battery_pct", "motor_temp_c", "signal_dbm"}

// Severities an alert can have, least severe first.
const (
	SeverityWarn     = "WARN"
	SeverityCritical = "CRITICAL"
)

// SeverityRank orders severities: CRITICAL above WARN above none ("").
func SeverityRank(severity string) int {
	switch severity {
	case SeverityCritical:
		return 2
	case SeverityWarn:
		return 1
	default:
		return 0
	}
}

// Op compares a reading with a threshold.
type Op string

// The comparisons a threshold can use.
const (
	Less         Op = "<"
	LessEqual    Op = "<="
	Greater      Op = ">"
	GreaterEqual Op = ">="
)

// low reports whether the comparison holds for low readings.
func (o Op) low() bool { return o == Less || o == LessEqual }

// Cond is a threshold, such as "< 20".
type Cond struct {
	Op    Op      `json:"op"`
	Value float64 `json:"value"`
}

// Holds reports whether v meets the condition.
func (c Cond) Holds(v float64) bool {
	switch c.Op {
	case Less:
		return v < c.Value
	case LessEqual:
		return v <= c.Value
	case Greater:
		return v > c.Value
	case GreaterEqual:
		return v >= c.Value
	default: // a hand-built Cond with no valid op never holds
		return false
	}
}

func (c Cond) String() string { return string(c.Op) + " " + strconv.FormatFloat(c.Value, 'g', -1, 64) }

var condRE = regexp.MustCompile(`^\s*(<=|>=|<|>)\s*(\S+)\s*$`)

func parseCond(s string) (Cond, error) {
	m := condRE.FindStringSubmatch(s)
	if m == nil {
		return Cond{}, fmt.Errorf("%q: want a comparison and a number, such as \"< 20\"", s)
	}
	v, err := strconv.ParseFloat(m[2], 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return Cond{}, fmt.Errorf("%q: %q is not a finite number", s, m[2])
	}
	return Cond{Op: Op(m[1]), Value: v}, nil
}

// Rule is one alert rule: a metric opens an alert at its breach threshold
// (once the breach has lasted For, if set) and the alert resolves at the
// separate, safer clear threshold.
type Rule struct {
	ID       string        `json:"id"`
	Metric   string        `json:"metric"`
	Breach   Cond          `json:"breach"`
	Clear    Cond          `json:"clear"`
	For      time.Duration `json:"-"` // sent as for_ms
	Severity string        `json:"severity"`
}

// MarshalJSON writes the rule with For in whole milliseconds, as for_ms.
func (r Rule) MarshalJSON() ([]byte, error) {
	type plain Rule
	return json.Marshal(struct {
		plain
		ForMS int64 `json:"for_ms"`
	}{plain(r), r.For.Milliseconds()})
}

// fileRule is a rule as alerts.yaml spells it.
type fileRule struct {
	ID       string `yaml:"id"`
	Metric   string `yaml:"metric"`
	Breach   string `yaml:"breach"`
	Clear    string `yaml:"clear"`
	For      string `yaml:"for"`
	Severity string `yaml:"severity"`
}

type file struct {
	Rules []fileRule `yaml:"rules"`
}

var errNoRules = errors.New("no rules: want a \"rules\" list with at least one rule")

var idRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// LoadFile reads and checks the rule file at path (ALERT_RULES_FILE).
func LoadFile(path string) ([]Rule, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the path is the operator's own ALERT_RULES_FILE setting
	if err != nil {
		return nil, fmt.Errorf("alert rules: %w", err)
	}
	rules, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("alert rules %s: %w", path, err)
	}
	return rules, nil
}

// Parse checks a rule file's contents and returns its rules in file order.
// It reports every problem it finds at once.
func Parse(data []byte) ([]Rule, error) {
	var f file
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errNoRules
	}
	if err := yaml.Load(data, &f, yaml.WithKnownFields()); err != nil {
		return nil, err
	}
	if len(f.Rules) == 0 {
		return nil, errNoRules
	}
	var errs []error
	rules := make([]Rule, 0, len(f.Rules))
	seen := map[string]bool{}
	for i, fr := range f.Rules {
		r, err := checkRule(fr)
		if err != nil {
			errs = append(errs, fmt.Errorf("rule %d (%s): %w", i+1, orDefault(fr.ID, "no id"), err))
			continue
		}
		if seen[r.ID] {
			errs = append(errs, fmt.Errorf("rule %d (%s): id used twice", i+1, r.ID))
			continue
		}
		seen[r.ID] = true
		rules = append(rules, r)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return rules, nil
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// checkRule turns one rule into a Rule, or says everything wrong with it.
func checkRule(fr fileRule) (Rule, error) {
	var errs []error
	r := Rule{ID: fr.ID, Metric: fr.Metric, Severity: fr.Severity}
	if !idRE.MatchString(fr.ID) {
		errs = append(errs, fmt.Errorf("id %q: want lower-case letters, digits and _ (at most 63, starting with a letter)", fr.ID))
	}
	if !slices.Contains(Metrics, fr.Metric) {
		errs = append(errs, fmt.Errorf("metric %q: want one of %s", fr.Metric, strings.Join(Metrics, ", ")))
	}
	if fr.Severity != SeverityWarn && fr.Severity != SeverityCritical {
		errs = append(errs, fmt.Errorf("severity %q: want %s or %s", fr.Severity, SeverityWarn, SeverityCritical))
	}
	breach, breachErr := parseCond(fr.Breach)
	if breachErr != nil {
		errs = append(errs, fmt.Errorf("breach %w", breachErr))
	}
	clr, clearErr := parseCond(fr.Clear)
	if clearErr != nil {
		errs = append(errs, fmt.Errorf("clear %w", clearErr))
	}
	if breachErr == nil && clearErr == nil {
		r.Breach, r.Clear = breach, clr
		if err := checkHysteresis(breach, clr); err != nil {
			errs = append(errs, err)
		}
	}
	if fr.For != "" {
		d, err := time.ParseDuration(fr.For)
		if err != nil || d < 0 {
			errs = append(errs, fmt.Errorf("for %q: want a duration of 0 or more, such as \"5s\"", fr.For))
		}
		r.For = d
	}
	return r, errors.Join(errs...)
}

// checkHysteresis makes sure the clear threshold is on the other side of the
// breach threshold and strictly safer, so a reading can never both breach
// and clear, and a value hovering at the line cannot flap.
func checkHysteresis(breach, clr Cond) error {
	if breach.Op.low() == clr.Op.low() {
		return fmt.Errorf("clear %q: must point the other way from breach %q", clr, breach)
	}
	if breach.Op.low() && clr.Value <= breach.Value || !breach.Op.low() && clr.Value >= breach.Value {
		return fmt.Errorf("clear %q: its threshold must be safer than breach %q, not equal or past it", clr, breach)
	}
	return nil
}
