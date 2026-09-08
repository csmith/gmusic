package ui

import (
	"image"
	"image/color"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
)

// Transport icons are drawn as simple vectors (a triangle here, a bar there)
// instead of pulling in an icon asset: five shapes, no font-coverage risk,
// no extra dependency. Coordinates live in a 24-unit space scaled to dp.

type iconKind int

const (
	iconPlay iconKind = iota
	iconPause
	iconPrev
	iconNext
	iconRefresh

	iconButtonSizeDp = 36
	iconSizeDp       = 20
)

// paintIcon renders one of the known icons centred in a size×size box.
func paintIcon(gtx layout.Context, col color.NRGBA, size unit.Dp, kind iconKind) layout.Dimensions {
	sz := gtx.Dp(size)
	px := float32(sz) / 24 // scale from the 24-unit design space

	fill := func(spec clip.PathSpec) {
		defer clip.Outline{Path: spec}.Op().Push(gtx.Ops).Pop()
		paint.Fill(gtx.Ops, col)
	}
	stroke := func(spec clip.PathSpec, width float32) {
		defer clip.Stroke{Path: spec, Width: width}.Op().Push(gtx.Ops).Pop()
		paint.Fill(gtx.Ops, col)
	}
	rect := func(x0, y0, x1, y1 float32) {
		r := clip.Rect{Min: image.Pt(int(x0*px), int(y0*px)), Max: image.Pt(int(x1*px), int(y1*px))}
		defer r.Push(gtx.Ops).Pop()
		paint.Fill(gtx.Ops, col)
	}
	tri := func(pts ...f32.Point) {
		var p clip.Path
		p.Begin(gtx.Ops)
		p.MoveTo(f32.Pt(pts[0].X*px, pts[0].Y*px))
		for _, pt := range pts[1:] {
			p.LineTo(f32.Pt(pt.X*px, pt.Y*px))
		}
		p.Close()
		fill(p.End())
	}

	switch kind {
	case iconPlay:
		tri(f32.Pt(8.5, 5.5), f32.Pt(19, 12), f32.Pt(8.5, 18.5))
	case iconPause:
		rect(6.5, 5.5, 10.2, 18.5)
		rect(13.8, 5.5, 17.5, 18.5)
	case iconPrev:
		rect(6, 6, 8.2, 18)
		tri(f32.Pt(18.5, 6), f32.Pt(18.5, 18), f32.Pt(8, 12))
	case iconNext:
		rect(15.8, 6, 18, 18)
		tri(f32.Pt(5.5, 6), f32.Pt(5.5, 18), f32.Pt(16, 12))
	case iconRefresh:
		// An open circular arc with an arrowhead at its start, the classic
		// refresh glyph.
		const r = 6.6
		const k = r * 0.5523 // circle-approximating cubic factor
		var p clip.Path
		p.Begin(gtx.Ops)
		p.MoveTo(f32.Pt(12*px, (12-r)*px))
		p.CubeTo(f32.Pt((12+k)*px, (12-r)*px), f32.Pt((12+r)*px, (12-k)*px), f32.Pt((12+r)*px, 12*px))
		p.CubeTo(f32.Pt((12+r)*px, (12+k)*px), f32.Pt((12+k)*px, (12+r)*px), f32.Pt(12*px, (12+r)*px))
		stroke(p.End(), 2.2*px)
		tri(f32.Pt(11.2, 5.4), f32.Pt(16.2, 2.6), f32.Pt(16.2, 8.2))
	}
	return layout.Dimensions{Size: image.Pt(sz, sz)}
}
