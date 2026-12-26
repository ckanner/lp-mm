// Package pageimage shows one page of a document as a picture. Another process
// draws it, which can do nothing else (see render).
package pageimage

// What goes into the other process and what it may answer with.
const (
	MaxBody = 6 << 20 // A little more than a customer can send.
	Side    = 1600    // Pixels of the longer side.
	PDF     = "application/pdf"
	JPEG    = "image/jpeg"
	PNG     = "image/png"
)

// Header is the first line of the answer. The pixels follow, three bytes each,
// unless the document was refused.
type Header struct {
	Width, Height, Pages int
	Refused              Reason
}

// Reason says why nobody gets to see a page. It says nothing about the content.
type Reason string

const (
	Locked   Reason = "ENCRYPTED"
	Damaged  Reason = "DAMAGED"
	TooMany  Reason = "TOO_MANY_PAGES"
	TooLarge Reason = "TOO_LARGE"
	NoPage   Reason = "NO_SUCH_PAGE"
)

func (r Reason) Error() string { return "no picture of this page: " + string(r) }
