package kyc

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	"github.com/ckanner/lp-mm/backend/internal/ports/preview"
)

// gallery plays the store, the drawer and the record of one look.
type gallery struct {
	*Viewer
	held          Held
	sealed        []byte
	fetch, draw   error
	record        error
	did, reported []string
	sheet         preview.Sheet
}

func (g *gallery) Get(ctx context.Context, area docstore.Area, name string) ([]byte, error) {
	if _, limited := ctx.Deadline(); area != docstore.Clean || name != g.held.Object || !limited {
		return nil, ports.ErrInvalid
	}
	g.did = append(g.did, "fetch")
	return g.sealed, g.fetch
}

func (g *gallery) Draw(_ context.Context, in preview.Sheet) (preview.Picture, error) {
	g.did, g.sheet = append(g.did, "draw"), in
	g.sheet.Body = []byte(string(in.Body))
	return preview.Picture{PNG: []byte("marked"), Pages: 3, Plain: true}, g.draw
}

func openGallery() *gallery {
	key := ports.NewSecret(strings.Repeat("k", 32))
	g := &gallery{held: Held{UID: "U1", Paper: Paper{Document: Document{Slot: "passport"}, ID: "D1", MediaType: "image/png", SHA256: "aa", Size: 5}, Sealed: Sealed{Object: "OBJ", Key: key}}}
	g.sealed = seal(key, place("issuer", "U1", g.held.Paper), append(make([]byte, 0, 64), "plain"...))
	g.Viewer = &Viewer{Entity: "issuer", Files: g, Drawer: g, Turn: make(chan struct{}, 1), Wait: 10 * time.Millisecond, Timeout: time.Minute, Now: func() time.Time { return time.Unix(7, 0) },
		Shown: func(_ context.Context, view int64, pages int) error {
			g.did = append(g.did, "record")
			if view != 9 || pages != 3 {
				return errors.New("another record")
			}
			return g.record
		},
		Report: func(_ context.Context, code, operation string) { g.reported = append(g.reported, code+" "+operation) }}
	return g
}

func (g *gallery) look() Look {
	return Look{Held: g.held, View: 9, Page: 2, Staff: "ops-1", Operation: "op-1"}
}

func TestViewer(t *testing.T) {
	g := openGallery()
	got, err := g.Page(t.Context(), g.look())
	if err != nil || string(got.PNG) != "marked" || got.Pages != 3 || !got.Plain {
		t.Fatal(got, err)
	}
	if want := (preview.Sheet{Kind: "image/png", Body: []byte("plain"), Page: 2, Staff: "ops-1", At: time.Unix(7, 0), Operation: "op-1"}); !reflect.DeepEqual(g.sheet, want) {
		t.Error("another page")
	}
	if !reflect.DeepEqual(g.did, []string{"fetch", "draw", "record"}) || g.reported != nil {
		t.Error(g.did, g.reported)
	}
}

// Whatever fails, there is no picture. Only a page that was drawn is on record.
func TestViewerFails(t *testing.T) {
	broken := errors.New("broken")
	for name, c := range map[string]struct {
		change func(*gallery)
		code   string
		did    string
	}{
		"gone":            {func(g *gallery) { g.fetch = docstore.ErrMissing }, DocumentAway, "fetch"},
		"store away":      {func(g *gallery) { g.fetch = ports.ErrTimeout }, DocumentAway, "fetch"},
		"another one":     {func(g *gallery) { g.held.SHA256 = "bb" }, DocumentAway, "fetch"},
		"busy":            {func(g *gallery) { g.draw = preview.ErrBusy }, PreviewBusy, "fetch draw"},
		"not its turn":    {func(g *gallery) { g.Turn <- struct{}{} }, PreviewBusy, ""},
		"too slow":        {func(g *gallery) { g.draw = preview.ErrFailed }, PreviewFailed, "fetch draw"},
		"encrypted":       {func(g *gallery) { g.draw = preview.Refused("ENCRYPTED") }, DocumentLocked, "fetch draw"},
		"damaged":         {func(g *gallery) { g.draw = preview.Refused("DAMAGED") }, DocumentBroken, "fetch draw"},
		"too many pages":  {func(g *gallery) { g.draw = preview.Refused("TOO_MANY_PAGES") }, DocumentLong, "fetch draw"},
		"too large":       {func(g *gallery) { g.draw = preview.Refused("TOO_LARGE") }, DocumentTooLarge, "fetch draw"},
		"no page":         {func(g *gallery) { g.draw = preview.Refused("NO_SUCH_PAGE") }, NoSuchPage, "fetch draw"},
		"an unknown word": {func(g *gallery) { g.draw = preview.Refused("ODD") }, PreviewFailed, "fetch draw"},
		"not on record":   {func(g *gallery) { g.record = broken }, "", "fetch draw record"},
	} {
		g := openGallery()
		c.change(g)
		got, err := g.Page(t.Context(), g.look())
		var refused Refusal
		if errors.As(err, &refused); got.PNG != nil || err == nil || refused.Code != c.code || c.code == "" && !errors.Is(err, broken) {
			t.Error(name, got, err)
		}
		if strings.Join(g.did, " ") != c.did {
			t.Error(name, g.did)
		}
		if want := []string{c.code + " op-1"}; !reflect.DeepEqual(g.reported, want) && c.code != "" && c.code != PreviewBusy || (c.code == "" || c.code == PreviewBusy) && g.reported != nil {
			t.Error(name, g.reported)
		}
	}
	// A turn ends with its page, and the next one does not wait for long.
	g := openGallery()
	for range 2 {
		if _, err := g.Page(t.Context(), g.look()); err != nil {
			t.Error(err)
		}
	}
	// The end of the request says nothing about the document.
	g = openGallery()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	g.draw = preview.ErrFailed
	if got, err := g.Page(ctx, g.look()); got.PNG != nil || !errors.Is(err, context.Canceled) || g.reported != nil {
		t.Error(got, err, g.reported)
	}
}
