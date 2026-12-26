package render

import (
	"bytes"
	"encoding/binary"
	"iter"

	"github.com/ckanner/lp-mm/backend/internal/adapters/pageimage"
)

// decoded is the most memory for the picture itself, which is enough for a sheet of
// A4 in colours at 600 dots per inch. The file, the answer and Go took 92 MiB more
// when that was measured (TestRoom). Rare layouts take more than the estimates below.
// Then the kernel refuses, and the process ends.
const decoded = 136 << 20

// Markers of a JPEG.
const (
	baseline, progressive = 0xc0, 0xc2 // Go decodes these and the one between them.

	scan      = 0xda
	firstApp  = 0xe1
	fill      = 0xff
	turnedTag = 0x0112 // Orientation, in the notes of the camera.
)

// needs says how much memory Go takes for this picture before it draws a pixel.
func needs(kind string, body []byte, w, h int) int {
	if kind == pageimage.PNG { // The header is always the first part of the file.
		size, depth, colours, interlaced := w*h, body[24], body[25], body[28]
		// One byte for grey and for a list of colours, and four for all others. Grey of
		// which one shade is transparent becomes one of the others.
		start, _, _ := bytes.Cut(body, []byte("IDAT"))
		if colours != 3 && (colours != 0 || bytes.Contains(start, []byte("tRNS"))) {
			size *= 4
		}
		if depth == 16 {
			size *= 2
		}
		if interlaced == 1 {
			size *= 2
		}
		return size
	}
	for marker, part := range parts(body) {
		if marker > progressive || marker < baseline || len(part) < 6 || len(part) < 6+3*int(part[5]) {
			continue
		}
		var across, down, samples int
		for i := range int(part[5]) {
			x, y := int(part[7+3*i]>>4), int(part[7+3*i]&15)
			across, down, samples = max(across, x), max(down, y), samples+x*y
		}
		if across == 0 || down == 0 {
			continue
		}
		size := 64 * samples * ((w + 8*across - 1) / (8 * across)) * ((h + 8*down - 1) / (8 * down))
		if marker == progressive { // Four bytes for every sample until the last scan.
			size *= 5
		}
		if part[5] == 4 { // Colours of a printer are written once more.
			size += 4 * w * h
		}
		return size
	}
	return 0 // The decoder says what is wrong.
}

// parts are those of a JPEG up to its first scan.
func parts(body []byte) iter.Seq2[byte, []byte] {
	return func(yield func(byte, []byte) bool) {
		for at := 2; at+4 <= len(body) && body[at] == fill && body[at+1] != scan; {
			if body[at+1] == fill {
				at++
				continue
			}
			end := at + 2 + int(binary.BigEndian.Uint16(body[at+2:]))
			if end < at+4 || end > len(body) || !yield(body[at+1], body[at+4:end]) {
				return
			}
			at = end
		}
	}
}

// held says how the camera was held, from one to eight. One is upright. Nothing
// else of what the camera has noted is read.
func held(body []byte) int {
	for marker, part := range parts(body) {
		notes, ok := bytes.CutPrefix(part, []byte("Exif\x00\x00"))
		if marker != firstApp || !ok || len(notes) < 8 {
			continue
		}
		var order binary.ByteOrder = binary.BigEndian
		if notes[0] == 'I' {
			order = binary.LittleEndian
		}
		at := int(order.Uint32(notes[4:]))
		if at < 8 || at+2 > len(notes) {
			return 1
		}
		for range order.Uint16(notes[at:]) {
			if at+14 > len(notes) {
				return 1
			}
			if order.Uint16(notes[at+2:]) == turnedTag {
				if n := int(order.Uint16(notes[at+10:])); n >= 1 && n <= 8 {
					return n
				}
				return 1
			}
			at += 12
		}
		return 1
	}
	return 1
}

// upright turns the pixels of a picture that was taken like this.
func upright(pixels []byte, w, h, held int) ([]byte, int, int) {
	if held == 1 {
		return pixels, w, h
	}
	width, height := w, h
	if held >= 5 {
		width, height = h, w
	}
	out := make([]byte, 0, len(pixels))
	for y := range height {
		for x := range width {
			across, down := x, y
			if held >= 5 {
				across, down = y, x
			}
			switch held {
			case 2, 8:
				across = w - 1 - across
			case 4, 6:
				down = h - 1 - down
			case 3, 7:
				across, down = w-1-across, h-1-down
			}
			at := 3 * (down*w + across)
			out = append(out, pixels[at:at+3]...)
		}
	}
	return out, width, height
}
