package pageimage

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// The marked picture is large enough for a line of text.
const (
	longest  = 800
	shortest = 240
)

// most is the size in bytes from which a picture loses the two lowest bits of every
// colour, which nobody sees. Only a scan with a lot of noise is that large, and the
// largest had 6.74 million bytes after that. They take 54 seconds at a million bits a
// second, and the site gives an answer one minute.
const most = 6_500_000

// Mark writes into the pixels who looks at the page, when, and the end of the
// number under which that is recorded, all over the page. The result is a PNG.
func Mark(src *image.RGBA, staff string, at time.Time, operation string) []byte {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	times := max(1, (longest+max(w, h)-1)/max(w, h))
	out := image.NewRGBA(image.Rect(0, 0, max(shortest, w*times), max(shortest, h*times)))
	draw.Draw(out, out.Rect, image.NewUniform(color.Gray{Y: 200}), image.Point{}, draw.Src)
	for y := range h * times {
		for x := range w * times {
			copy(out.Pix[y*out.Stride+4*x:][:4], src.Pix[y/times*src.Stride+4*(x/times):])
		}
	}

	text := staff + "  " + at.UTC().Format("2006-01-02 15:04:05Z") + "  " + operation[max(0, len(operation)-8):]
	face := basicfont.Face7x13
	line := image.NewAlpha(image.Rect(0, 0, face.Advance*len(text), face.Height))
	(&font.Drawer{Dst: line, Src: image.Opaque, Face: face, Dot: fixed.P(0, face.Ascent)}).DrawString(text)

	size := max(1, max(out.Rect.Dx(), out.Rect.Dy())/longest)
	wide, high := size*(line.Rect.Dx()+40), size*(line.Rect.Dy()+45)
	for y := range out.Rect.Dy() {
		for x := range out.Rect.Dx() {
			// Along the text, which rises by 30 degrees, and across it. Every other line is shifted.
			along, across := (x*866-y*500)/1000+4*wide*high, (x*500+y*866)/1000
			row := across / high
			if line.AlphaAt((along+row%2*wide/2)%wide/size, across%high/size).A == 0 {
				continue
			}
			p := out.Pix[y*out.Stride+4*x:][:3]
			dark := int(p[0])+int(p[1])+int(p[2]) < 3*128
			for i, v := range p {
				if p[i] = byte(int(v) * 60 / 100); dark {
					p[i] = byte(255 - (255-int(v))*60/100)
				}
			}
		}
	}
	if b := pack(out, png.BestSpeed); len(b) <= most {
		return b
	}
	for i := range out.Pix {
		if i%4 != 3 {
			out.Pix[i] &^= 3
		}
	}
	return pack(out, png.BestCompression)
}

func pack(img image.Image, level png.CompressionLevel) []byte {
	var b bytes.Buffer
	_ = (&png.Encoder{CompressionLevel: level}).Encode(&b, img) // Neither the size nor the buffer can fail.
	return b.Bytes()
}
