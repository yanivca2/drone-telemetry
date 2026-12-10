//go:build integration && !race

package seed

// raceEnabled: the race detector slows the generator several times over.
const raceEnabled = false
