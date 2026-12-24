//go:build race

package daemon

// raceDetector is whether the race detector, which makes everything several
// times slower, is on.
const raceDetector = true
