//go:build !simulation && !integration

package market

// SyntheticOrigin is a constant in a release, so that nothing can set it, not
// even the linker. A simulated book has no origin there and storage refuses it.
const SyntheticOrigin = ""

// Synthetic is never true in a release.
func Synthetic(string) bool { return false }
