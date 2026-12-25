package render

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"syscall"
	"time"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/enums"
	pdferrors "github.com/klippa-app/go-pdfium/errors"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"

	"github.com/ckanner/lp-mm/backend/internal/adapters/pageimage"
)

const (
	maxPixels = 50 << 20  // Of a photo. The largest telephones make 48 million.
	minPoints = 1         // Of the shorter side of a page.
	maxPoints = 14400     // Of the side of a page, as Acrobat has it.
	linear    = 128 << 20 // Bytes of the memory in which a PDF is drawn.
	budget    = 272 << 20 // Bytes of data for the whole process. TestRoom says what is left.
)

// picture decodes a photo, unless that takes more memory than there is. What else is
// in the file, such as the place where it was taken, stays behind.
func picture(body []byte, j job) (image.Image, int, error) {
	size, decode := png.DecodeConfig, png.Decode
	if j.kind == pageimage.JPEG {
		size, decode = jpeg.DecodeConfig, jpeg.Decode
	}
	c, err := size(bytes.NewReader(body))
	switch {
	case err != nil:
		return nil, 0, err
	case min(c.Width, c.Height) < 1:
		return nil, 0, pageimage.Damaged
	case c.Width*c.Height > maxPixels, needs(j.kind, body, c.Width, c.Height) > decoded:
		return nil, 0, pageimage.TooLarge
	case j.page > 1:
		return nil, 0, pageimage.NoPage
	}
	img, err := decode(bytes.NewReader(body))
	return img, 1, err
}

// engine is PDFium within a WebAssembly machine that has no files, no network and
// this much memory.
type engine struct {
	pdfium.Pdfium
	room  []byte
	short bool
}

// Allocate and the next two are the memory of the machine.
func (e *engine) Allocate(_, _ uint64) experimental.LinearMemory { return e }

// Reallocate remembers that something did not fit. PDFium then leaves a picture
// out and reports success.
func (e *engine) Reallocate(size uint64) []byte {
	if size > uint64(len(e.room)) {
		e.short = true
		return nil
	}
	return e.room[:size]
}

func (e *engine) Free() {}

// open loads the machine code from this directory. Without it there the module is
// compiled into it, which takes more memory than a page may.
func open(code string) (*engine, error) {
	store, err := wazero.NewCompilationCacheWithDir(code)
	room, full := syscall.Mmap(-1, 0, linear, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err = errors.Join(err, full); err != nil {
		return nil, err
	}
	e := &engine{room: room}
	// By default the module would see every file of the system.
	pool, err := webassembly.Init(webassembly.Config{MinIdle: 1, MaxIdle: 1, MaxTotal: 1, FSConfig: wazero.NewFSConfig(), Stdout: io.Discard, Stderr: io.Discard,
		Context:       experimental.WithMemoryAllocator(context.Background(), e),
		RuntimeConfig: wazero.NewRuntimeConfigCompiler().WithCompilationCache(store).WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling)})
	if err == nil {
		e.Pdfium, err = pool.GetInstance(time.Minute)
	}
	return e, err
}

func (e *engine) draw(body []byte, j job) (image.Image, int, error) {
	img, pages, err := e.sheet(body, j)
	switch {
	case e.short:
		return nil, 0, pageimage.TooLarge
	case errors.Is(err, pdferrors.ErrPassword), errors.Is(err, pdferrors.ErrSecurity):
		return nil, 0, pageimage.Locked
	}
	return img, pages, err
}

// sheet draws the page with its notes and with what was filled in. Scripts are not run.
func (e *engine) sheet(body []byte, j job) (image.Image, int, error) {
	doc, err := e.OpenDocument(&requests.OpenDocument{File: &body})
	if err != nil {
		return nil, 0, err
	}
	count, err := e.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: doc.Document})
	switch {
	case err != nil:
		return nil, 0, err
	case count.PageCount > j.pages:
		return nil, 0, pageimage.TooMany
	case j.page > count.PageCount:
		return nil, 0, pageimage.NoPage
	}
	size, err := e.FPDF_GetPageSizeByIndex(&requests.FPDF_GetPageSizeByIndex{Document: doc.Document, Index: j.page - 1})
	switch {
	case err != nil:
		return nil, 0, err
	case !(min(size.Width, size.Height) >= minPoints): // Also if it is no number.
		return nil, 0, pageimage.Damaged
	case max(size.Width, size.Height) > maxPoints:
		return nil, 0, pageimage.TooLarge
	}
	r, err := e.RenderPageInPixels(&requests.RenderPageInPixels{Page: requests.Page{ByIndex: &requests.PageByIndex{Document: doc.Document, Index: j.page - 1}},
		Width: pageimage.Side, Height: pageimage.Side, RenderFlags: enums.FPDF_RENDER_FLAG_ANNOT, RenderForm: true})
	if err != nil {
		return nil, 0, err
	}
	// The colours are not multiplied by how much they cover, whatever the type says.
	img := r.Result.RenderedImage.(*image.RGBA)
	return &image.NRGBA{Pix: img.Pix, Stride: img.Stride, Rect: img.Rect}, count.PageCount, nil
}
