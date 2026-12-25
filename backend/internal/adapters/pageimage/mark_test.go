package pageimage

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"testing"
	"time"
)

func sheet(w, h int, c color.Color) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Rect, image.NewUniform(c), image.Point{}, draw.Src)
	return img
}

func TestMark(t *testing.T) {
	at := time.Date(2026, 12, 25, 9, 30, 15, 0, time.FixedZone("", 9*3600))
	base := Mark(sheet(800, 500, color.White), "compliance-a", at, "operation-12345678")
	for name, other := range map[string][]byte{
		"person": Mark(sheet(800, 500, color.White), "compliance-b", at, "operation-12345678"), "moment": Mark(sheet(800, 500, color.White), "compliance-a", at.Add(time.Second), "operation-12345678"),
		"operation": Mark(sheet(800, 500, color.White), "compliance-a", at, "operation-12345679"),
	} {
		if bytes.Equal(base, other) {
			t.Error("does not show the", name)
		}
	}
	if !bytes.Equal(base, Mark(sheet(800, 500, color.White), "compliance-a", at.UTC(), "other-12345678")) {
		t.Error("another time zone, or more than the end of the number")
	}
	// It is everywhere, whatever is below, and what is below can still be seen.
	for _, x := range []struct {
		ground, mark uint8
	}{{255, 153}, {0, 102}, {130, 78}, {126, 178}} {
		img, err := png.Decode(bytes.NewReader(Mark(sheet(1600, 1000, color.Gray{Y: x.ground}), "ops", at, "n")))
		if err != nil || img.Bounds().Dx() != 1600 || img.Bounds().Dy() != 1000 {
			t.Fatal(err)
		}
		pixels := img.(*image.RGBA)
		for top := 0; top < 1000; top += 250 {
			for left := 0; left < 1600; left += 400 {
				marked := 0
				for y := top; y < top+250; y++ {
					for x0 := left; x0 < left+400; x0++ {
						switch r := pixels.Pix[y*pixels.Stride+4*x0]; r {
						case x.mark:
							marked++
						case x.ground:
						default:
							t.Fatal("another colour", r)
						}
					}
				}
				if marked < 500 || marked > 30000 {
					t.Error("not here", left, top, marked)
				}
			}
		}
	}
}

func TestMarkSmall(t *testing.T) {
	src := sheet(3, 1, color.White)
	src.SetRGBA(1, 0, color.RGBA{A: 255})
	img, err := png.Decode(bytes.NewReader(Mark(src, "ops", time.Time{}, "")))
	if err != nil || img.Bounds() != image.Rect(0, 0, 801, 267) {
		t.Fatal(img.Bounds(), err)
	}
	if r, _, _, _ := img.At(400, 133).RGBA(); r>>8 != 0 && r>>8 != 102 {
		t.Error(r >> 8)
	}
	if img, err = png.Decode(bytes.NewReader(Mark(sheet(1600, 1, color.White), "ops", time.Time{}, ""))); err != nil || img.Bounds() != image.Rect(0, 0, 1600, 240) {
		t.Fatal(img.Bounds(), err)
	}
}
