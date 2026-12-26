package render

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/responses"

	"github.com/ckanner/lp-mm/backend/internal/adapters/pageimage"
)

// asked records what is asked of the system, and grants it.
type asked struct {
	kernel
	log []string
}

func system() *asked {
	a := &asked{}
	a.kernel = kernel{"linux", "amd64",
		func(number, x, y, z uintptr) (uintptr, syscall.Errno) {
			if number == sysSeccomp {
				z = 0 // An address.
			}
			a.log = append(a.log, fmt.Sprint("call ", number, x, y, z))
			return 0, 0
		},
		func(resource int, most *syscall.Rlimit) error {
			a.log = append(a.log, fmt.Sprint("limit ", resource, most.Cur, most.Max))
			return nil
		},
		func(name string, data []byte, _ os.FileMode) error {
			a.log = append(a.log, "write "+name+" "+string(data))
			return nil
		}}
	return a
}

// view draws a page as the program does.
func view(t *testing.T, kind string, body []byte, more ...string) (pageimage.Header, []byte) {
	t.Helper()
	var out, report bytes.Buffer
	args := append([]string{"-type", kind}, more...)
	if kind == pageimage.PDF {
		args = append(args, "-code", compiled())
	}
	if code := system().run(args, bytes.NewReader(body), &out, &report); code != 0 {
		t.Fatal(code, report.String())
	}
	line, pixels, _ := bytes.Cut(out.Bytes(), []byte("\n"))
	var h pageimage.Header
	if err := json.Unmarshal(line, &h); err != nil || len(pixels) != 3*h.Width*h.Height || report.Len() != 0 {
		t.Fatal(string(line), len(pixels), report.String(), err)
	}
	return h, pixels
}

// near compares the pixel at this place, in hundredths of the picture, with a colour.
func near(h pageimage.Header, pixels []byte, x, y int, r, g, b int) bool {
	at := 3 * (y*h.Height/100*h.Width + x*h.Width/100)
	for i, want := range []int{r, g, b} {
		if d := int(pixels[at+i]) - want; d < -3 || d > 3 {
			return false
		}
	}
	return true
}

func TestPages(t *testing.T) {
	body := written(3)
	for i, page := range []string{"1", "2", "3"} {
		h, pixels := view(t, pageimage.PDF, body, "-page", page, "-pages", "3")
		if h != (pageimage.Header{Width: 1131, Height: 1600, Pages: 3}) || !near(h, pixels, 5, 5, 255*(i+1)/3, 0, 0) || !near(h, pixels, 90, 90, 255, 255, 255) {
			t.Error(page, h, pixels[:3])
		}
		if dark := bytes.Count(pixels, []byte{0, 0, 0}); dark < 1000 {
			t.Error("no text", dark)
		}
	}
	for _, x := range []struct {
		page, pages string
		want        pageimage.Reason
	}{{"4", "3", pageimage.NoPage}, {"1", "2", pageimage.TooMany}, {"3", "2", pageimage.TooMany}} {
		if h, _ := view(t, pageimage.PDF, body, "-page", x.page, "-pages", x.pages); h != (pageimage.Header{Refused: x.want}) {
			t.Error(x, h)
		}
	}
	if h, _ := view(t, pageimage.PDF, written(20), "-page", "20"); h.Pages != 20 {
		t.Error(h)
	}
	if h, _ := view(t, pageimage.PDF, written(21)); h.Refused != pageimage.TooMany {
		t.Error(h)
	}
}

// What lies on the page or was filled in later is part of what a person has sent.
func TestPageContents(t *testing.T) {
	// PDFium leaves the ground of the second one transparent.
	for _, blend := range []string{"Normal", "Darken"} {
		h, pixels := view(t, pageimage.PDF, drawn(paper, "/ExtGState << /G << /ca 0.5 /BM /"+blend+" >> >>", "/G gs 1 0 0 rg 0 0 595 842 re f"))
		if !near(h, pixels, 50, 50, 255, 127, 127) {
			t.Error("half red", blend, pixels[:3])
		}
	}
	look := func(colour string) string {
		return stream("/Type /XObject /Subtype /Form /BBox [0 0 100 100]", colour+" rg 0 0 100 100 re f")
	}
	h, pixels := view(t, pageimage.PDF, pdf("", "<< /Type /Catalog /Pages 2 0 R /AcroForm << /Fields [6 0 R] >> >>", single, sheet("0 0 200 100", "", 4, "/Annots [5 0 R 6 0 R]"), stream("", ""),
		"<< /Type /Annot /Subtype /Stamp /F 4 /Rect [0 0 100 100] /AP << /N 7 0 R >> >>",
		"<< /Type /Annot /Subtype /Widget /FT /Tx /T (name) /F 4 /P 3 0 R /Rect [100 0 200 100] /AP << /N 8 0 R >> >>", look("0 1 0"), look("0 0 1")))
	if h.Width != 1600 || h.Height != 800 || !near(h, pixels, 25, 50, 0, 255, 0) || near(h, pixels, 75, 50, 255, 255, 255) {
		t.Error("notes and fields", h, pixels[3*(400*1600+400):][:3], pixels[3*(400*1600+1200):][:3])
	}
}

func TestDocumentsRefused(t *testing.T) {
	whole := written(1)
	for name, x := range map[string]struct {
		kind string
		body []byte
		want pageimage.Reason
	}{
		"locked": {pageimage.PDF, locked(), pageimage.Locked}, "empty": {pageimage.PDF, nil, pageimage.Damaged}, "cut off": {pageimage.PDF, whole[:len(whole)/3], pageimage.Damaged},
		"not a document": {pageimage.PDF, bytes.Repeat([]byte("%PDF<"), 1000), pageimage.Damaged}, "a photo": {pageimage.PDF, asPNG(t, photo(4, 4, color.Black)), pageimage.Damaged},
		"long page":      {pageimage.PDF, drawn("0 0 14401 600", "", ""), pageimage.TooLarge},
		"a line":         {pageimage.PDF, drawn("0 0 600 0.5", "", ""), pageimage.Damaged},
		"too many bytes": {pageimage.PDF, append(slices.Clone(whole), make([]byte, pageimage.MaxBody)...), pageimage.TooLarge},
		"other type":     {pageimage.JPEG, asPNG(t, photo(4, 4, color.Black)), pageimage.Damaged}, "another type": {pageimage.PNG, asJPEG(t, photo(4, 4, color.Black)), pageimage.Damaged},
		"half a photo": {pageimage.JPEG, asJPEG(t, photo(640, 480, color.Black))[:700], pageimage.Damaged},
	} {
		if h, pixels := view(t, x.kind, x.body); h != (pageimage.Header{Refused: x.want}) || len(pixels) != 0 {
			t.Error(name, h)
		}
	}
	if h, _ := view(t, pageimage.PNG, asPNG(t, photo(4, 4, color.Black)), "-page", "2"); h.Refused != pageimage.NoPage {
		t.Error(h)
	}
	if h, _ := view(t, pageimage.PDF, drawn("0 0 14400 600", "", "")); h.Refused != "" || h.Width != 1600 {
		t.Error(h)
	}
	if h, _ := view(t, pageimage.PDF, append(slices.Clone(whole), make([]byte, pageimage.MaxBody-len(whole))...)); h.Refused != "" {
		t.Error("the largest one", h)
	}
}

// claims lets a PNG say that it has this size.
func claims(b []byte, w, h uint32) []byte {
	b = bytes.Clone(b)
	binary.BigEndian.PutUint32(b[16:], w)
	binary.BigEndian.PutUint32(b[20:], h)
	binary.BigEndian.PutUint32(b[29:], crc32.ChecksumIEEE(b[12:29]))
	return b
}

func TestPhotos(t *testing.T) {
	half := photo(3, 2, color.NRGBA{R: 255, A: 128})
	if h, pixels := view(t, pageimage.PNG, asPNG(t, half)); h != (pageimage.Header{Width: 3, Height: 2, Pages: 1}) || !near(h, pixels, 50, 50, 255, 127, 127) {
		t.Error(h, pixels)
	}
	if h, pixels := view(t, pageimage.JPEG, asJPEG(t, photo(4000, 3000, color.RGBA{G: 200, A: 255}))); h != (pageimage.Header{Width: 1600, Height: 1200, Pages: 1}) || !near(h, pixels, 50, 50, 0, 200, 0) {
		t.Error(h, pixels[:3])
	}
}

func TestShrink(t *testing.T) {
	img := image.NewGray(image.Rect(7, 9, 7+3200, 9+3))
	for x := 7; x < 7+3200; x += 2 {
		for y := 9; y < 12; y++ {
			img.SetGray(x, y, color.Gray{Y: 201})
		}
	}
	pixels, w, h := shrink(img)
	if w != 1600 || h != 1 || len(pixels) != 4800 || slices.Min(pixels) != 101 || slices.Max(pixels) != 101 {
		t.Error(w, h, pixels[:6])
	}
	// Uneven steps use every pixel once.
	img = image.NewGray(image.Rect(0, 0, 2, 2400))
	for y := range 2400 {
		img.Pix[2*y], img.Pix[2*y+1] = byte(y%2)*100, byte(y%2)*100
	}
	pixels, w, h = shrink(img)
	if w != 1 || h != 1600 || !slices.Equal(pixels[:6], []byte{0, 0, 0, 50, 50, 50}) {
		t.Error(w, h, pixels[:6])
	}
	if pixels, w, h = shrink(photo(1600, 1, color.White)); w != 1600 || h != 1 || slices.Min(pixels) != 255 {
		t.Error(w, h)
	}
}

// PDFium leaves out what does not fit and says that all went well.
func TestMemoryRunsOut(t *testing.T) {
	e, err := open(compiled())
	if err != nil {
		t.Fatal(err)
	}
	body := pictured(t, 4000)
	if _, n, err := e.draw(body, job{pageimage.PDF, 1, 20}); err != nil || n != 1 || e.short {
		t.Fatal(err)
	}
	e.room = e.room[:40<<20]
	if _, _, err := e.draw(body, job{pageimage.PDF, 1, 20}); err != pageimage.TooLarge || !e.short {
		t.Error("half a page", err)
	}
	e.Free()
}

// A document that names a file gets nothing, because there are none.
func TestNoFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "page.pdf")
	if err := os.WriteFile(path, written(1), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := open(compiled())
	if err != nil {
		t.Fatal(err)
	}
	if doc, err := e.FPDF_LoadDocument(&requests.FPDF_LoadDocument{Path: &path}); err == nil {
		t.Error("reads files", doc.Document)
	}
}

// broken is the library that fails at this step.
type broken struct {
	pdfium.Pdfium
	step string
}

func (b broken) FPDF_GetPageCount(r *requests.FPDF_GetPageCount) (*responses.FPDF_GetPageCount, error) {
	if b.step == "count" {
		return nil, io.EOF
	}
	return b.Pdfium.FPDF_GetPageCount(r)
}

func (b broken) FPDF_GetPageSizeByIndex(r *requests.FPDF_GetPageSizeByIndex) (*responses.FPDF_GetPageSizeByIndex, error) {
	if b.step == "size" {
		return nil, io.EOF
	}
	return b.Pdfium.FPDF_GetPageSizeByIndex(r)
}

func (broken) RenderPageInPixels(*requests.RenderPageInPixels) (*responses.RenderPageInPixels, error) {
	return nil, io.EOF
}

func TestLibraryFails(t *testing.T) {
	e, err := open(compiled())
	if err != nil {
		t.Fatal(err)
	}
	library := e.Pdfium
	for _, step := range []string{"count", "size", "draw"} {
		e.Pdfium = broken{library, step}
		if _, _, err := e.draw(written(1), job{pageimage.PDF, 1, 20}); err != io.EOF {
			t.Error(step, err)
		}
	}
}

// The process gives up everything before it looks at a document, or it does not look.
func TestGivesUpFirst(t *testing.T) {
	body := asPNG(t, photo(2, 1, color.White))
	want := []string{fmt.Sprint("limit ", syscall.RLIMIT_DATA, 272<<20, 272<<20), fmt.Sprint("limit ", syscall.RLIMIT_CORE, 0, 0), "write /proc/self/oom_score_adj 1000", "call 157 38 1 0", "call 317 1 1 0"}
	a := system()
	var out bytes.Buffer
	if code := a.run([]string{"-type", pageimage.PNG}, bytes.NewReader(body), &out, io.Discard); code != 0 || !slices.Equal(a.log, want) || out.Len() == 0 {
		t.Error(code, a.log)
	}
	for name, change := range map[string]func(*kernel){
		"another system":    func(k *kernel) { k.os = "darwin" },
		"another processor": func(k *kernel) { k.arch = "arm64" },
		"no limit":          func(k *kernel) { k.limit = func(int, *syscall.Rlimit) error { return syscall.EPERM } },
		"no first victim":   func(k *kernel) { k.write = func(string, []byte, os.FileMode) error { return syscall.EACCES } },
		"keeps privileges": func(k *kernel) {
			k.call = func(number, _, _, _ uintptr) (uintptr, syscall.Errno) {
				return 0, map[bool]syscall.Errno{true: syscall.EINVAL}[number == sysPrctl]
			}
		},
		"no filter": func(k *kernel) {
			k.call = func(number, _, _, _ uintptr) (uintptr, syscall.Errno) {
				return 0, map[bool]syscall.Errno{true: syscall.ENOSYS}[number == sysSeccomp]
			}
		},
		"one thread stays free": func(k *kernel) {
			k.call = func(number, _, _, _ uintptr) (uintptr, syscall.Errno) {
				return map[bool]uintptr{true: 12}[number == sysSeccomp], 0
			}
		},
	} {
		a := system()
		change(&a.kernel)
		var out, report bytes.Buffer
		if code := a.run([]string{"-type", pageimage.PNG}, bytes.NewReader(body), &out, &report); code != 1 || out.Len() != 0 || report.Len() == 0 {
			t.Error(name, code, out.Len(), report.String())
		}
	}
}

type full struct{ room int }

func (f *full) Write(b []byte) (int, error) {
	if f.room -= len(b); f.room < 0 {
		return 0, io.ErrShortWrite
	}
	return len(b), nil
}

func TestCannotWork(t *testing.T) {
	good := asPNG(t, photo(200, 100, color.White))
	bad := filepath.Join(t.TempDir(), "code")
	if err := os.WriteFile(bad, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	damaged := filepath.Join(t.TempDir(), "code")
	if err := os.CopyFS(damaged, os.DirFS(compiled())); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(damaged, "*", "*"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	code, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	code[len(code)/2] ^= 1
	if err := os.WriteFile(files[0], code, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, x := range map[string]struct {
		args []string
		in   io.Reader
		out  io.Writer
		want int
	}{
		"flag": {[]string{"-other"}, bytes.NewReader(good), nil, 2}, "word": {[]string{"-type", pageimage.PNG, "file"}, bytes.NewReader(good), nil, 2}, "page": {[]string{"-type", pageimage.PNG, "-page", "0"}, bytes.NewReader(good), nil, 2},
		"type":         {[]string{"-type", "image/gif"}, strings.NewReader(""), nil, 1},
		"input breaks": {[]string{"-type", pageimage.PNG}, iotest.ErrReader(io.ErrClosedPipe), nil, 1},
		"no code":      {[]string{"-type", pageimage.PDF, "-code", bad}, strings.NewReader(""), nil, 1}, "damaged code": {[]string{"-type", pageimage.PDF, "-code", damaged}, strings.NewReader(""), nil, 1},
		"nobody listens": {[]string{"-type", pageimage.PNG}, bytes.NewReader(good), &full{}, 1}, "nobody listens any more": {[]string{"-type", pageimage.PNG}, bytes.NewReader(good), &full{1000}, 1},
	} {
		var out bytes.Buffer
		if x.out == nil {
			x.out = &out
		}
		if code := system().run(x.args, x.in, x.out, io.Discard); code != x.want || out.Len() != 0 {
			t.Errorf("%s %d %q", name, code, out.String())
		}
	}
	if code := Main([]string{"-other"}, nil, io.Discard, io.Discard); code != 2 {
		t.Error(code)
	}
	if id, errno := raw(syscall.SYS_GETPID, 0, 0, 0); errno != 0 || int(id) != os.Getpid() {
		t.Error(id, errno, runtime.GOOS)
	}
}

// own is the number of the process in these tests.
const own = 4711

// decide runs the filter as the kernel does.
func decide(t *testing.T, architecture, number uint32, args ...uint32) uint32 {
	t.Helper()
	data := map[uint32]uint32{0: number, 4: architecture}
	for i, a := range args {
		data[16+8*uint32(i)] = a //nolint:gosec // A few.
	}
	var a uint32
	list := filter(own)
	for at := 0; at < len(list); at++ {
		switch i := list[at]; i.code {
		case 0x20:
			a = data[i.value]
		case 0x15, 0x45:
			if i.code == 0x15 && a == i.value || i.code == 0x45 && a&i.value != 0 {
				at += int(i.yes)
			} else {
				at += int(i.no)
			}
		case 0x06:
			return i.value
		default:
			t.Fatal("unknown instruction", i)
		}
	}
	t.Fatal("no answer")
	return 0
}

func TestFilter(t *testing.T) {
	const here, kill, ok = 0xc000003e, 0x80000000, 0x7fff0000
	for name, x := range map[string]struct {
		architecture, number uint32
		args                 []uint32
		want                 uint32
	}{
		"read": {here, 0, nil, ok}, "write": {here, 1, nil, ok}, "random": {here, 318, nil, ok}, "end": {here, 231, nil, ok},
		"open": {here, 2, nil, kill}, "openat": {here, 257, nil, kill}, "socket": {here, 41, nil, kill}, "connect": {here, 42, nil, kill}, "execve": {here, 59, nil, kill}, "execveat": {here, 322, nil, kill},
		"fork": {here, 57, nil, kill}, "clone3": {here, 435, nil, kill}, "ptrace": {here, 101, nil, kill}, "signal": {here, 62, nil, kill}, "io_uring": {here, 425, nil, kill}, "ioctl": {here, 16, nil, kill},
		"memory": {here, 9, []uint32{0, 0, 3}, ok}, "code": {here, 9, []uint32{0, 0, 5}, kill}, "protect": {here, 10, []uint32{0, 0, 1}, ok}, "into code": {here, 10, []uint32{0, 0, 7}, kill},
		"thread": {here, 56, []uint32{0x50f00}, ok}, "process": {here, 56, []uint32{17}, kill}, "name": {here, 157, []uint32{0x53564d41}, 0x00050016},
		"its thread": {here, 234, []uint32{own, 9, 23}, ok}, "another process": {here, 234, []uint32{own + 1, 9, 23}, kill}, "all of them": {here, 234, []uint32{1<<32 - 1, 9, 9}, kill}, "tkill": {here, 200, []uint32{own, 9}, kill},
		"32 bits": {0x40000003, 0, nil, kill}, "x32": {here, 0x40000000, nil, kill},
	} {
		if got := decide(t, x.architecture, x.number, x.args...); got != x.want {
			t.Errorf("%s %#x", name, got)
		}
	}
}
