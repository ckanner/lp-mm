//go:build !simulation && !integration

package postgres

import "testing"

var linkable = []string{""}

// Nothing can give a release a synthetic origin.
func linkOrigin(*testing.T, string) {}
