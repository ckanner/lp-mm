package reportpage

import (
	"strings"
	"testing"
)

func TestFit(t *testing.T) {
	exact := strings.Repeat("a", (56<<10)-3)
	if n, ok := Fit([]string{exact, "a"}); !ok || n != 1 {
		t.Fatal(n, ok)
	}
	if n, ok := Fit([]string{exact + "!"}); ok || n != 0 {
		t.Fatal(n, ok)
	}
	if n, ok := Fit([]string{"1", "2"}); !ok || n != 2 {
		t.Fatal(n, ok)
	}
	if _, ok := Fit([]any{"a", make(chan int)}); ok {
		t.Fatal("undeliverable row")
	}
}
