package render

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/color/palette"
	"image/jpeg"
	"image/png"
	"io"
	"runtime"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/pageimage"
)

func marked(marker byte, part ...byte) []byte {
	return append(binary.BigEndian.AppendUint16([]byte{0xff, marker}, uint16(len(part)+2)), part...) //nolint:gosec // Short ones.
}

// gradual is grey, and comes in more than one scan. Go keeps all of it until the last.
func gradual(w, h int) []byte {
	size := binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16([]byte{8}, uint16(h)), uint16(w)) //nolint:gosec // Small ones.
	return slices.Concat([]byte{0xff, 0xd8}, marked(0xdb, append([]byte{0}, bytes.Repeat([]byte{1}, 64)...)...),
		marked(0xc2, append(size, 3, 1, 0x11, 0, 2, 0x11, 0, 3, 0x11, 0)...), marked(0xc4, append([]byte{0, 1}, make([]byte, 16)...)...),
		marked(0xda, 3, 1, 0, 2, 0, 3, 0, 0, 0, 0), make([]byte, ((w+7)/8*((h+7)/8)*3+7)/8), []byte{0xff, 0xd9})
}

// noted puts what a camera writes into a photo, right behind its first marker.
func noted(photo []byte, order binary.AppendByteOrder, tag, value uint16) []byte {
	notes := append([]byte("Exif\x00\x00"), map[bool]string{true: "II", false: "MM"}[order == binary.AppendByteOrder(binary.LittleEndian)]...)
	notes = order.AppendUint32(order.AppendUint16(notes, 42), 8)
	notes = order.AppendUint16(notes, 2)
	for _, field := range [][2]uint16{{0x010f, 7}, {tag, value}} {
		notes = order.AppendUint32(order.AppendUint16(order.AppendUint16(notes, field[0]), 3), 1)
		notes = order.AppendUint16(order.AppendUint16(notes, field[1]), 0)
	}
	return slices.Concat(photo[:2], []byte{0xff}, marked(0xe1, []byte("http://ns.adobe.com/")...), marked(0xe1, notes...), photo[2:])
}

// clear makes one shade of this grey PNG transparent.
func clear(b []byte) []byte {
	at := bytes.Index(b, []byte("IDAT")) - 4
	part := []byte("tRNS\x00\x01")
	return slices.Concat(b[:at], []byte{0, 0, 0, 2}, part, binary.BigEndian.AppendUint32(nil, crc32.ChecksumIEEE(part)), b[at:])
}

func TestMemoryOfPhotos(t *testing.T) {
	const w, h = 33, 17
	encoded := func(img image.Image) []byte { return asPNG(t, img) }
	deep, list := image.NewNRGBA64(image.Rect(0, 0, w, h)), image.NewPaletted(image.Rect(0, 0, w, h), palette.Plan9)
	grey, deepGrey := encoded(image.NewGray(image.Rect(0, 0, w, h))), encoded(image.NewGray16(image.Rect(0, 0, w, h)))
	interlaced := encoded(photo(w, h, color.White))
	interlaced[28] = 1
	printed := bytes.Clone(gradual(w, h))
	at := bytes.Index(printed, []byte{0xff, 0xc2})
	four := slices.Concat(printed[:at], marked(0xc0, append(bytes.Clone(printed[at+4:at+9]), 4, 1, 0x11, 0, 2, 0x11, 0, 3, 0x11, 0, 4, 0x11, 0)...), printed[at+19:])
	for name, x := range map[string]struct {
		kind string
		body []byte
		want int
	}{
		"colours": {pageimage.PNG, encoded(photo(w, h, color.White)), 4 * w * h}, "deep ones": {pageimage.PNG, encoded(deep), 8 * w * h}, "a list of them": {pageimage.PNG, encoded(list), w * h},
		"in passes": {pageimage.PNG, interlaced, 8 * w * h},
		"grey":      {pageimage.PNG, grey, w * h}, "deep grey": {pageimage.PNG, deepGrey, 2 * w * h}, "grey with a clear shade": {pageimage.PNG, clear(grey), 4 * w * h}, "deep grey with a clear shade": {pageimage.PNG, clear(deepGrey), 8 * w * h},
		// Go's own photos halve two of the three parts in both directions.
		"photo": {pageimage.JPEG, asJPEG(t, photo(w, h, color.White)), 3 * 2 * 16 * 16 * 3 / 2}, "with notes": {pageimage.JPEG, noted(asJPEG(t, photo(w, h, color.White)), binary.BigEndian, 1, 1), 3 * 2 * 16 * 16 * 3 / 2},
		"in scans": {pageimage.JPEG, gradual(w, h), 5 * 5 * 3 * 64 * 3}, "for a printer": {pageimage.JPEG, four, 5*3*64*4 + 4*w*h},
		"nothing": {pageimage.JPEG, nil, 0}, "no size": {pageimage.JPEG, slices.Concat([]byte{0xff, 0xd8}, marked(0xc0, 8, 0, 1)), 0}, "half a size": {pageimage.JPEG, slices.Concat([]byte{0xff, 0xd8}, marked(0xc0, 8, 0, 1, 0, 1, 3, 1, 0x11, 0)), 0},
		"no samples": {pageimage.JPEG, slices.Concat([]byte{0xff, 0xd8}, marked(0xc0, 8, 0, 1, 0, 1, 1, 1, 0x10, 0)), 0},
		"no length":  {pageimage.JPEG, []byte{0xff, 0xd8, 0xff, 0xc0, 0, 1, 8, 0, 1, 0, 1, 1, 1, 0x11, 0}, 0}, "too long": {pageimage.JPEG, []byte{0xff, 0xd8, 0xff, 0xc0, 9, 9, 8, 0, 1, 0, 1, 1, 1, 0x11, 0}, 0},
	} {
		if got := needs(x.kind, x.body, w, h); got != x.want {
			t.Error(name, got, x.want)
		}
	}
	// The largest that still fit, and the next ones.
	thin, plain := asPNG(t, list), encoded(image.NewGray(image.Rect(0, 0, 1, 1)))
	for name, x := range map[string]struct {
		kind string
		body []byte
		want pageimage.Reason
	}{
		"fits": {pageimage.PNG, claims(asPNG(t, photo(1, 1, color.Black)), 8192, 4352), pageimage.Damaged}, "does not fit": {pageimage.PNG, claims(asPNG(t, photo(1, 1, color.Black)), 8192, 4353), pageimage.TooLarge},
		// A sheet of A4 at 600 dots per inch.
		"a scan":      {pageimage.PNG, claims(asPNG(t, photo(1, 1, color.Black)), 4961, 7016), pageimage.Damaged},
		"many pixels": {pageimage.PNG, claims(thin, 8192, 6400), pageimage.Damaged}, "too many": {pageimage.PNG, claims(thin, 8192, 6401), pageimage.TooLarge},
		// A scan in grey takes one byte a pixel, so only the number of pixels stops it.
		"grey": {pageimage.PNG, claims(plain, 8192, 6400), pageimage.Damaged}, "too much grey": {pageimage.PNG, claims(plain, 8192, 6401), pageimage.TooLarge},
		"clear grey": {pageimage.PNG, claims(clear(plain), 8192, 4352), pageimage.Damaged}, "too much clear grey": {pageimage.PNG, claims(clear(plain), 8192, 4353), pageimage.TooLarge},
		"scans": {pageimage.JPEG, gradual(3088, 3088), pageimage.TooLarge}, "an empty photo": {pageimage.JPEG, gradual(8, 0), pageimage.Damaged},
	} {
		if h, _ := view(t, x.kind, x.body); h.Refused != x.want {
			t.Error(name, h)
		}
	}
	if h, pixels := view(t, pageimage.JPEG, gradual(24, 8)); h != (pageimage.Header{Width: 24, Height: 8, Pages: 1}) || !near(h, pixels, 50, 50, 128, 128, 128) {
		t.Error("not a photo", h)
	}
}

func TestHeld(t *testing.T) {
	good := asJPEG(t, photo(4, 2, color.White))
	for n := range uint16(8) {
		if a, b := held(noted(good, binary.BigEndian, 0x0112, n+1)), held(noted(good, binary.LittleEndian, 0x0112, n+1)); a != int(n)+1 || b != a {
			t.Error(n+1, a, b)
		}
	}
	noted := func(tag, value uint16) []byte { return noted(good, binary.BigEndian, tag, value) }
	whole := noted(0x0112, 6)
	at := bytes.Index(whole, []byte("MM"))
	changed := func(place int, with ...byte) []byte {
		out := bytes.Clone(whole)
		copy(out[at+place:], with)
		return out
	}
	for name, body := range map[string][]byte{
		"no notes": good, "other notes": noted(0x0113, 6), "no way to hold it": noted(0x0112, 0), "nor this": noted(0x0112, 9), "nothing": nil,
		"far away": changed(4, 0x7f), "before the notes": changed(4, 0, 0, 0, 7), "more than there are": changed(22, 0, 0), "short notes": slices.Concat(good[:2], marked(0xe1, []byte("Exif\x00\x00MM\x00")...), good[2:]),
	} {
		if name == "more than there are" {
			body = slices.Concat(body[:2], marked(0xe1, body[at-6:at+20]...), good[2:])
		}
		if got := held(body); got != 1 {
			t.Error(name, got)
		}
	}
}

// The numbers of the standard. Shown is what a person sees, line by line.
func TestUpright(t *testing.T) {
	pixels := []byte("aaabbbcccdddeeefff") // abc over def.
	for n, shown := range []string{"abc def", "cba fed", "fed cba", "def abc", "ad be cf", "da eb fc", "fc eb da", "cf be ad"} {
		got, w, h := upright(pixels, 3, 2, n+1)
		var text []byte
		for i := range w * h {
			if i > 0 && i%w == 0 {
				text = append(text, ' ')
			}
			text = append(text, got[3*i])
		}
		if string(text) != shown || len(got) != len(pixels) {
			t.Errorf("%d: %s", n+1, text)
		}
	}
	// From the file to the answer, and nothing else of the notes.
	sides := image.NewRGBA(image.Rect(0, 0, 64, 32))
	for i := range 64 * 32 {
		sides.Set(i%64, i/64, map[bool]color.Color{true: color.Black, false: color.White}[i%64 < 32])
	}
	h, turned := view(t, pageimage.JPEG, noted(asJPEG(t, sides), binary.LittleEndian, 0x0112, 6))
	if h != (pageimage.Header{Width: 32, Height: 64, Pages: 1}) || !near(h, turned, 50, 10, 0, 0, 0) || !near(h, turned, 50, 90, 255, 255, 255) {
		t.Error(h)
	}
}

// The estimates are what Go really takes, give or take what it needs to read.
func TestEstimates(t *testing.T) {
	soft, shades := image.NewNRGBA64(image.Rect(0, 0, 1024, 1024)), image.NewGray(image.Rect(0, 0, 1024, 1024))
	for name, x := range map[string]struct {
		kind   string
		body   []byte
		decode func(io.Reader) (image.Image, error)
	}{
		"colours": {pageimage.PNG, asPNG(t, photo(1024, 1024, color.White)), png.Decode}, "deep ones": {pageimage.PNG, asPNG(t, soft), png.Decode},
		"grey": {pageimage.PNG, asPNG(t, shades), png.Decode}, "deep grey": {pageimage.PNG, asPNG(t, image.NewGray16(shades.Rect)), png.Decode}, "grey with a clear shade": {pageimage.PNG, clear(asPNG(t, shades)), png.Decode},
		"photo": {pageimage.JPEG, asJPEG(t, photo(1024, 1024, color.White)), jpeg.Decode}, "in scans": {pageimage.JPEG, gradual(1024, 1024), jpeg.Decode},
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if _, err := x.decode(bytes.NewReader(x.body)); err != nil {
			t.Fatal(name, err)
		}
		runtime.ReadMemStats(&after)
		if got, want := int(after.TotalAlloc-before.TotalAlloc), needs(x.kind, x.body, 1024, 1024); got < want-1<<20 || got > want+1<<20 { //nolint:gosec // A few MiB.
			t.Error(name, got, want)
		}
	}
}
