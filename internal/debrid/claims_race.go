//go:build race

package debrid

// raceSlowdown scales claimWriteTimeout in a race-detector build, where
// SQLite statements run about ten times slower.
const raceSlowdown = 10
