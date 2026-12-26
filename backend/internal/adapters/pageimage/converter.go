package pageimage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What a picture can fail with besides the reasons of the other process.
const (
	TimedOut Reason = "TIMEOUT"
	Stopped  Reason = "STOPPED" // By the kernel or by itself, or it answered nonsense.
)

// ErrBusy means that another page is being drawn. Nothing has happened yet.
var ErrBusy = errors.New("another page is being drawn")

const (
	program   = "lpmm-page"
	listed    = "SHA256SUMS"
	allowance = 10 * time.Second
)

// The runtime of Go would look at the limits of the container again every second,
// which the process may not do.
var surroundings = []string{"GOMAXPROCS=2", "GOMEMLIMIT=64MiB", "GOTRACEBACK=none"}

// Converter starts one process for every page, and never two at the same time.
type Converter struct {
	dir    string
	pages  int
	within time.Duration
	busy   chan struct{}
}

// New takes the directory with the program, its code and the list of both. It
// refuses documents of more pages than this.
func New(dir string, pages int) *Converter {
	return &Converter{dir: dir, pages: pages, within: allowance, busy: make(chan struct{}, 1)}
}

// Page is what a person may look at, before it is marked.
type Page struct {
	Image *image.RGBA
	Pages int
	// Plain is a page of almost one colour. What was on it may be lost.
	Plain bool
}

// failure keeps what the process said about itself, for the check at the start,
// which draws a page of its own. Nothing of a document may reach a log or an answer,
// so Draw hands on the Reason alone.
type failure struct {
	Reason
	detail string
}

func (f failure) Error() string { return f.Reason.Error() + ": " + f.detail }
func (f failure) Unwrap() error { return f.Reason }

// limited is the memory for an answer. Whoever sends more is cut off.
type limited struct {
	got  []byte
	most int
}

func (l *limited) Write(b []byte) (int, error) {
	if len(l.got)+len(b) > l.most {
		return 0, io.ErrShortBuffer
	}
	l.got = append(l.got, b...)
	return len(b), nil
}

// Page draws one page, counted from one. A Reason says why there is no picture.
func (c *Converter) Page(ctx context.Context, kind string, body []byte, page int) (Page, error) {
	select {
	case c.busy <- struct{}{}:
		defer func() { <-c.busy }()
	default:
		return Page{}, ErrBusy
	}
	timed, done := context.WithTimeout(ctx, c.within)
	defer done()
	out, report := limited{most: 256 + 3*Side*Side}, limited{most: 4096}
	cmd := exec.CommandContext(timed, filepath.Join(c.dir, program), "-code", filepath.Join(c.dir, "code"), "-type", kind, //nolint:gosec // The directory of the release.
		"-page", strconv.Itoa(page), "-pages", strconv.Itoa(c.pages))
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = surroundings, bytes.NewReader(body), &out, &report, time.Second
	err := cmd.Run()
	switch {
	case ctx.Err() != nil:
		return Page{}, ctx.Err()
	case timed.Err() != nil:
		return Page{}, TimedOut
	case err != nil:
		return Page{}, failure{Stopped, err.Error() + " " + strings.TrimSpace(string(report.got))}
	}
	return c.read(out.got, page)
}

// read believes nothing that the other process says about itself.
func (c *Converter) read(answer []byte, page int) (Page, error) {
	line, pixels, _ := bytes.Cut(answer, []byte("\n"))
	var h Header
	err := json.Unmarshal(line, &h)
	switch {
	case err == nil && slices.Contains([]Reason{Locked, Damaged, TooMany, TooLarge, NoPage}, h.Refused):
		return Page{}, h.Refused
	case err != nil || h.Refused != "" || min(h.Width, h.Height) < 1 || max(h.Width, h.Height) > Side || h.Pages < page || h.Pages > c.pages || len(pixels) != 3*h.Width*h.Height:
		return Page{}, failure{Stopped, "answered nonsense"}
	}
	img := image.NewRGBA(image.Rect(0, 0, h.Width, h.Height))
	var sum [3]int
	for i := range h.Width * h.Height {
		copy(img.Pix[4*i:], pixels[3*i:3*i+3])
		img.Pix[4*i+3] = 255
		for c := range sum {
			sum[c] += int(pixels[3*i+c])
		}
	}
	return Page{img, h.Pages, plain(pixels, sum)}, nil
}

// plain says whether all but one pixel in two hundred look like the mean.
func plain(pixels []byte, sum [3]int) bool {
	n, other := len(pixels)/3, 0
	for i := range n {
		for c := range sum {
			if d := int(pixels[3*i+c]) - sum[c]/n; d < -12 || d > 12 {
				other++
				break
			}
		}
	}
	return other*200 <= n
}

// probe is a page with a black half. PDFium finds its parts without a table.
const probe = `%PDF-1.4
1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj
2 0 obj << /Type /Pages /Kids [3 0 R] /Count 1 >> endobj
3 0 obj << /Type /Page /Parent 2 0 R /MediaBox [0 0 100 50] /Contents 4 0 R >> endobj
4 0 obj << /Length 14 >> stream
0 0 50 50 re f
endstream endobj
trailer << /Root 1 0 R >>
%%EOF
`

// Check says why no page can be shown here: files that are not those of the
// release, another processor, or a system that does not confine the process. The
// program must not have added code of its own, which it would do for another
// processor.
func (c *Converter) Check(ctx context.Context) error {
	if err := c.complete(); err != nil {
		return err
	}
	p, err := c.Page(ctx, PDF, []byte(probe), 1)
	if err != nil {
		return err
	}
	left, right := p.Image.RGBAAt(p.Image.Rect.Dx()/4, p.Image.Rect.Dy()/2), p.Image.RGBAAt(p.Image.Rect.Dx()*3/4, p.Image.Rect.Dy()/2)
	if left.R > 10 || right.R < 245 {
		return errors.New("the page of the check looks wrong")
	}
	return c.complete()
}

// complete compares the directory with its list, which names every file.
func (c *Converter) complete() error {
	files := os.DirFS(c.dir)
	want, err := fs.ReadFile(files, listed)
	if err != nil {
		return err
	}
	var got strings.Builder
	if err := fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || name == listed {
			return err
		}
		f, err := files.Open(name)
		if err != nil {
			return err
		}
		sum := sha256.New()
		_, err = io.Copy(sum, f)
		_, _ = fmt.Fprintf(&got, "%s  %s\n", hex.EncodeToString(sum.Sum(nil)), name)
		return errors.Join(err, f.Close())
	}); err != nil {
		return err
	}
	if got.String() != string(want) {
		return errors.New("the files are not those of the release")
	}
	return nil
}
