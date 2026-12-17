//go:build integration && !race

package integration_test

// raceEnabled reports that this test binary runs with the race detector, so
// the provider it builds runs with it too.
const raceEnabled = false
