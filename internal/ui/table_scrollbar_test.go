package ui

import (
	"image"
	"testing"

	"gioui.org/layout"
	"gioui.org/op"

	"chameth.com/gmusic/internal/config"
)

func TestTrackListPreservesHeaderWidth(t *testing.T) {
	for _, width := range []int{836, 436, 96} {
		a := newTestApp(t, config.Config{})
		var ops op.Ops
		gtx := headlessContext(&ops, width, 300)
		list := a.trackListStyle()
		if got, gutter := gtx.Dp(list.Width()), gtx.Dp(tableInset.Right); got > gutter {
			t.Fatalf("scrollbar width %d exceeds table gutter %d", got, gutter)
		}
		rows := 0
		list.Layout(
			gtx,
			50,
			func(row layout.Context, _ int) layout.Dimensions {
				rows++
				// The header receives the full width from layoutTracks. Check
				// the actual material.List wrapper, which normally reserves a
				// scrollbar strip before invoking the row widget.
				if row.Constraints.Max.X != width {
					t.Errorf("row width = %d, header width = %d", row.Constraints.Max.X, width)
				}
				return layout.Dimensions{Size: image.Pt(row.Constraints.Max.X, 40)}
			},
		)
		if rows == 0 {
			t.Fatal("list did not lay out any rows")
		}
	}
}
