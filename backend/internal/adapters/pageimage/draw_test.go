package pageimage

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/preview"
)

func TestDraw(t *testing.T) {
	c := stage(t, "")
	at := time.Unix(7, 0)
	in := preview.Sheet{Kind: PNG, Body: []byte("call -type image/png -page 3 -pages 7"), Page: 3, Staff: "ops-1", At: at, Operation: "op-1"}
	page, err := c.Page(t.Context(), in.Kind, in.Body, in.Page)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Draw(t.Context(), in)
	if err != nil || got.Pages != 7 || !got.Plain || !bytes.Equal(got.PNG, Mark(page.Image, "ops-1", at, "op-1")) {
		t.Fatal(got.Pages, got.Plain, err)
	}
	refused := func(body string) error {
		in.Body = []byte(body)
		got, err := c.Draw(t.Context(), in)
		if got.PNG != nil {
			t.Error("a picture of", body)
		}
		return err
	}
	var why preview.Refused
	if err = refused("say {\"Refused\":\"TOO_MANY_PAGES\"}\n"); !errors.As(err, &why) || why != "TOO_MANY_PAGES" || why.Error() != "no picture of this page: TOO_MANY_PAGES" {
		t.Error(err)
	}
	// What the program has written stays here.
	if err = refused("other"); !errors.Is(err, preview.ErrFailed) || !errors.Is(err, Stopped) || strings.Contains(err.Error(), "no idea") {
		t.Error(err)
	}
	gone, leave := context.WithCancel(t.Context())
	leave()
	if _, err = c.Draw(gone, in); err != preview.ErrFailed {
		t.Error(err)
	}
	c.busy <- struct{}{}
	if err = refused("other"); !errors.Is(err, preview.ErrBusy) || errors.Is(err, preview.ErrFailed) {
		t.Error(err)
	}
}
