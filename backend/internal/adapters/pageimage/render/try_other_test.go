//go:build !linux || !amd64 || race

package render

// The kernel of this system cannot confine a process, or the race detector makes
// other calls. What is left out here runs in CI on linux/amd64.
func try(string) int { return 0 }
