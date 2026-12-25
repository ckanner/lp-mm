//go:build simulation || integration

package market

// SyntheticOrigin names every simulated book: loopback replays and the fixed
// book of a test installation. Only a test program has it. scripts/local_demo.py
// sets it at link time, the integration tests at their start.
var SyntheticOrigin string

// Synthetic reports whether an origin is the simulated one. No name matches
// until the harness has set it.
func Synthetic(origin string) bool { return SyntheticOrigin != "" && origin == SyntheticOrigin }
