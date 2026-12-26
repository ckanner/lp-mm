package render

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	_ "github.com/ckanner/lp-mm/backend/internal/netguard" // A real host name ends the test program.
)

// Everything here is made up. No document of a person is part of the tests.

const (
	catalogue = "<< /Type /Catalog /Pages 2 0 R >>"
	single    = "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"
	helvetica = "/Font << /F << /Type /Font /Subtype /Type1 /BaseFont /Helvetica >> >>"
	paper     = "0 0 595 842"
)

// scratch has the machine code. It takes seconds to make, so all tests share it.
var scratch string

var compiled = sync.OnceValue(func() string {
	dir := filepath.Join(scratch, "code")
	if code := Main([]string{"-compile", "-code", dir}, nil, os.Stdout, os.Stderr); code != 0 {
		panic("does not compile")
	}
	return dir
})

func TestMain(m *testing.M) {
	if what := os.Getenv("LPMM_PAGE_TRY"); what != "" {
		os.Exit(try(what))
	}
	if len(os.Args) > 1 && os.Args[1] == "-code" {
		os.Exit(Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	var err error
	if scratch, err = os.MkdirTemp("", "lpmm-page"); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(scratch)
	os.Exit(code)
}

// pdf numbers these objects from one. The first is the catalogue, the second the list of pages.
func pdf(trailer string, objects ...string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	var table strings.Builder
	for i, o := range objects {
		fmt.Fprintf(&table, "%010d 00000 n \n", b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	at := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n%strailer\n<< /Size %[1]d /Root 1 0 R %[3]s >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, table.String(), trailer, at)
	return b.Bytes()
}

func stream(dict, data string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data)
}

func sheet(box, resources string, contents int, more string) string {
	return fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [%s] /Resources << %s >> /Contents %d 0 R %s >>", box, resources, contents, more)
}

// drawn is one page with these contents.
func drawn(box, resources, contents string) []byte {
	return pdf("", catalogue, single, sheet(box, resources, 4, ""), stream("", contents))
}

// written has a line of text on every page, and in the corner the colour of the page.
func written(pages int) []byte {
	var kids strings.Builder
	objects := []string{catalogue, ""}
	for i := range pages {
		fmt.Fprintf(&kids, "%d 0 R ", 3+2*i)
		objects = append(objects, sheet(paper, helvetica, 4+2*i, ""),
			stream("", fmt.Sprintf("%.2f 0 0 rg 0 742 100 100 re f 0 g BT /F 24 Tf 40 400 Td (SYNTHETIC SAMPLE 0123456789) Tj ET", float64(i+1)/float64(pages))))
	}
	objects[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids.String(), pages)
	return pdf("", objects...)
}

// pictured is a page that is one picture of nothing, which takes this many pixels in each direction.
func pictured(t testing.TB, side int) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	row := make([]byte, 3*side)
	for range side {
		if _, err := w.Write(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return pdf("", catalogue, single, sheet(paper, "/XObject << /I 5 0 R >>", 4, ""), stream("", "q 595 0 0 842 0 0 cm /I Do Q"),
		stream(fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %[1]d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /FlateDecode", side), b.String()))
}

func locked() []byte {
	return pdf("/Encrypt 5 0 R /ID [<00112233445566778899aabbccddeeff> <00112233445566778899aabbccddeeff>]", catalogue, single, sheet(paper, "", 4, ""), stream("", "0 0 9 9 re f"),
		"<< /Filter /Standard /V 1 /R 2 /P -4 /O <"+strings.Repeat("ab", 32)+"> /U <"+strings.Repeat("cd", 32)+"> >>")
}

func photo(w, h int, c color.Color) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	return img
}

func asPNG(t testing.TB, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func asJPEG(t testing.TB, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
