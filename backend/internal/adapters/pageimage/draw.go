package pageimage

import (
	"context"
	"errors"
	"fmt"

	"github.com/ckanner/lp-mm/backend/internal/ports/preview"
)

// Draw gives one page with the marks on it.
func (c *Converter) Draw(ctx context.Context, in preview.Sheet) (preview.Picture, error) {
	page, err := c.Page(ctx, in.Kind, in.Body, in.Page)
	var why Reason
	switch {
	case errors.Is(err, ErrBusy):
		return preview.Picture{}, preview.ErrBusy
	case errors.As(err, &why) && why != TimedOut && why != Stopped:
		return preview.Picture{}, preview.Refused(why)
	case errors.As(err, &why):
		return preview.Picture{}, fmt.Errorf("%w: %w", preview.ErrFailed, why)
	case err != nil:
		return preview.Picture{}, preview.ErrFailed
	}
	return preview.Picture{PNG: Mark(page.Image, in.Staff, in.At, in.Operation), Pages: page.Pages, Plain: page.Plain}, nil
}
