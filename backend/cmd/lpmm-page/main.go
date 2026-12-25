// Command lpmm-page draws one page of a document that a customer has sent. The
// operations API starts it for one page and stops it when that takes too long.
package main

import (
	"os"

	"github.com/ckanner/lp-mm/backend/internal/adapters/pageimage/render"
)

var exit = os.Exit

func main() {
	exit(render.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
