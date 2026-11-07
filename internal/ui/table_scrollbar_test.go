package ui

import (
	"image"
	"testing"

	"gioui.org/layout"
	"gioui.org/op"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
)

func TestTrackListPreservesHeaderWidth(t *testing.T) {
	for _, width := range []int{836, 436, 96} {
		a := newTestApp(t, config.Config{})
		var ops op.Ops
		gtx := headlessContext(&ops, width, 300)
		list := a.trackListStyle(&a.w.trackList)
		require.LessOrEqual(t, gtx.Dp(list.Width()), gtx.Dp(tableInset.Right), "scrollbar width exceeds table gutter")
		rows := 0
		list.Layout(
			gtx,
			50,
			func(row layout.Context, _ int) layout.Dimensions {
				rows++
				// The header receives the full width from layoutTracks. Check
				// the actual material.List wrapper, which normally reserves a
				// scrollbar strip before invoking the row widget.
				assert.Equal(t, width, row.Constraints.Max.X, "row width must match header width")
				return layout.Dimensions{Size: image.Pt(row.Constraints.Max.X, 40)}
			},
		)
		require.NotZero(t, rows, "list did not lay out any rows")
	}
}
