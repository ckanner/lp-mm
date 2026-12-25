// Package render draws one page of a document in a process that gives up
// everything else before it looks at the document.
package render

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/draw"
	"io"
	"os"
	"runtime"
	"syscall"

	"github.com/ckanner/lp-mm/backend/internal/adapters/pageimage"
)

// kernel is what the process asks the system for.
type kernel struct {
	os, arch string
	call     func(number, a, b, c uintptr) (uintptr, syscall.Errno)
	limit    func(resource int, most *syscall.Rlimit) error
	write    func(name string, data []byte, mode os.FileMode) error
}

// Main draws one page and returns the exit code. It never runs in a process that
// has anything else to do.
func Main(args []string, in io.Reader, out, report io.Writer) int {
	return kernel{runtime.GOOS, runtime.GOARCH, raw, syscall.Setrlimit, os.WriteFile}.run(args, in, out, report)
}

// job is one page of one document. Pages are counted from one.
type job struct {
	kind        string
	page, pages int
}

func (k kernel) run(args []string, in io.Reader, out, report io.Writer) int {
	fs := flag.NewFlagSet("lpmm-page", flag.ContinueOnError)
	fs.SetOutput(report)
	var j job
	code := fs.String("code", "", "编译好的 PDF 模块所在目录")
	compile := fs.Bool("compile", false, "编译 PDF 模块并写入 -code 目录，仅供发布构建")
	fs.StringVar(&j.kind, "type", "", "application/pdf、image/jpeg 或 image/png")
	fs.IntVar(&j.page, "page", 1, "第几页，从 1 起")
	fs.IntVar(&j.pages, "pages", 20, "页数上限")
	if fs.Parse(args) != nil || fs.NArg() != 0 || j.page < 1 {
		return 2
	}
	var err error
	if *compile {
		_, err = open(*code)
	} else {
		err = k.convert(*code, j, in, out)
	}
	if err != nil {
		_, _ = fmt.Fprintln(report, "lpmm-page:", err)
		return 1
	}
	return 0
}

// convert reads the document and loads what it needs to draw it. From then on the
// process can only calculate and answer.
func (k kernel) convert(code string, j job, in io.Reader, out io.Writer) error {
	if err := k.bound(); err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(in, pageimage.MaxBody+1))
	if err != nil {
		return err
	}
	paint := picture
	switch j.kind {
	case pageimage.JPEG, pageimage.PNG:
	case pageimage.PDF:
		e, err := open(code)
		if err != nil {
			return err
		}
		paint = e.draw
	default:
		return errors.New("unknown type of document")
	}
	if err := k.seal(); err != nil {
		return err
	}
	var h pageimage.Header
	var img image.Image
	if len(body) > pageimage.MaxBody {
		err = pageimage.TooLarge
	} else {
		img, h.Pages, err = paint(body, j)
	}
	if err != nil {
		if !errors.As(err, &h.Refused) {
			h.Refused = pageimage.Damaged
		}
		return json.NewEncoder(out).Encode(pageimage.Header{Refused: h.Refused})
	}
	var pixels []byte
	pixels, h.Width, h.Height = shrink(img)
	if j.kind == pageimage.JPEG {
		pixels, h.Width, h.Height = upright(pixels, h.Width, h.Height, held(body))
	}
	if err := json.NewEncoder(out).Encode(h); err != nil {
		return err
	}
	_, err = out.Write(pixels)
	return err
}

// shrink puts the picture on white paper and makes it as small as it is shown.
// Every pixel is the mean of those that it stands for, so thin lines stay.
func shrink(src image.Image) ([]byte, int, int) {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	width, height := w, h
	if long := max(w, h); long > pageimage.Side {
		width, height = max(1, w*pageimage.Side/long), max(1, h*pageimage.Side/long)
	}
	out := make([]byte, 0, width*height*3)
	strip := image.NewRGBA(image.Rect(0, 0, w, (h+height-1)/height))
	for y := range height {
		top := y * h / height
		part := image.Rect(0, 0, w, (y+1)*h/height-top)
		draw.Draw(strip, part, image.White, image.Point{}, draw.Src)
		draw.Draw(strip, part, src, b.Min.Add(image.Pt(0, top)), draw.Over)
		for x := range width {
			left, right := x*w/width, (x+1)*w/width
			n := (right - left) * part.Dy()
			var sum [3]int
			for v := range part.Dy() {
				for at := v*strip.Stride + 4*left; at < v*strip.Stride+4*right; at += 4 {
					for c := range sum {
						sum[c] += int(strip.Pix[at+c])
					}
				}
			}
			for _, s := range sum {
				out = append(out, byte((s+n/2)/n))
			}
		}
	}
	return out, width, height
}
