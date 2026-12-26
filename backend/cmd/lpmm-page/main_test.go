package main

import (
	"os"
	"testing"

	_ "github.com/ckanner/lp-mm/backend/internal/netguard" // A real host name ends the test program.
)

func TestMainPassesExitCode(t *testing.T) {
	oldExit, oldArgs := exit, os.Args
	t.Cleanup(func() { exit, os.Args = oldExit, oldArgs })
	os.Args = []string{"lpmm-page", "-invalid"}
	code := -1
	exit = func(value int) { code = value }
	main()
	if code != 2 {
		t.Error(code)
	}
}
