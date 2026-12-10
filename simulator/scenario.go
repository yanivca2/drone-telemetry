package simulator

import (
	"cmp"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strconv"
	"strings"
)

// Scenarios (edge layer design, "Scenarios").
const (
	// ScenarioNominal: healthy values, clean network.
	ScenarioNominal = "nominal"
	// ScenarioAnomalous: a breach episode every 2–4 min (overheat, battery
	// sag or weak signal), each with a burst of kernel ERROR logs.
	ScenarioAnomalous = "anomalous"
	// ScenarioFlaky: a chaos layer around the agent's HTTP client drops,
	// duplicates, reorders and delays sends, and goes silent now and then
	// (see chaosTransport).
	ScenarioFlaky = "flaky"
)

// Scenarios are the scenario names, in FLEET_MIX order.
var Scenarios = []string{ScenarioNominal, ScenarioAnomalous, ScenarioFlaky}

// ErrUnknownScenario reports a scenario name that is not one of Scenarios.
var ErrUnknownScenario = errors.New("unknown scenario")

// CheckScenario reports an error unless name is one of Scenarios.
func CheckScenario(name string) error {
	if !slices.Contains(Scenarios, name) {
		return fmt.Errorf("%w %q: want one of %s", ErrUnknownScenario, name, strings.Join(Scenarios, ", "))
	}
	return nil
}

// Share is one scenario's share of the fleet, in percent.
type Share struct {
	Scenario string
	Percent  int
}

// ParseFleetMix parses FLEET_MIX, such as "nominal=85,anomalous=10,flaky=5":
// scenario shares in whole percent that add up to 100.
func ParseFleetMix(s string) ([]Share, error) {
	var mix []Share
	total := 0
	for part := range strings.SplitSeq(s, ",") {
		name, pct, ok := strings.Cut(strings.TrimSpace(part), "=")
		name = strings.TrimSpace(name)
		n, err := strconv.Atoi(strings.TrimSpace(pct))
		switch {
		case !ok || err != nil || n < 0:
			return nil, fmt.Errorf("%q: want scenario=percent", part)
		case CheckScenario(name) != nil:
			return nil, CheckScenario(name)
		case slices.ContainsFunc(mix, func(sh Share) bool { return sh.Scenario == name }):
			return nil, fmt.Errorf("%s given twice", name)
		}
		mix = append(mix, Share{name, n})
		total += n
	}
	if total != 100 {
		return nil, fmt.Errorf("the shares add up to %d, not 100", total)
	}
	return mix, nil
}

// mix64 is the splitmix64 finalizer: every input bit flips about half the
// output bits, which FNV alone does not do for IDs that differ in a digit.
func mix64(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	return x ^ x>>31
}

// assignScenarios gives each drone a scenario so the fleet matches mix as
// closely as whole drones allow (largest remainder). Which drones get which
// scenario follows a seeded order, so the same seed gives the same fleet and
// the scenarios are spread over the drone IDs.
func assignScenarios(ids []string, mix []Share, seed uint64) map[string]string {
	counts := make([]int, len(mix))
	type rem struct{ i, r int }
	var rems []rem
	left := len(ids)
	for i, sh := range mix {
		counts[i] = len(ids) * sh.Percent / 100
		left -= counts[i]
		rems = append(rems, rem{i, len(ids) * sh.Percent % 100})
	}
	slices.SortStableFunc(rems, func(a, b rem) int { return b.r - a.r })
	for k := range left {
		counts[rems[k].i]++
	}

	// A seeded, well-mixed key per drone orders the fleet; a stable sort
	// keeps ID order in the (unlikely) case of equal keys.
	keys := make(map[string]uint64, len(ids))
	for _, id := range ids {
		h := fnv.New64a()
		_, _ = h.Write([]byte(id)) // hash writes never fail
		keys[id] = mix64(h.Sum64() ^ seed)
	}
	order := slices.Clone(ids)
	slices.SortStableFunc(order, func(a, b string) int { return cmp.Compare(keys[a], keys[b]) })
	out := make(map[string]string, len(ids))
	i := 0
	for s, n := range counts {
		for range n {
			out[order[i]] = mix[s].Scenario
			i++
		}
	}
	return out
}
