package ui

import (
	"image"
	"image/color"
	"math"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
)

// iconKind selects a hand-drawn vector icon. Icons are simple vector shapes
// instead of an icon asset: no font-coverage risk, no extra dependency.
// Coordinates live in a 24-unit space scaled to dp.
type iconKind int

const (
	iconPlay iconKind = iota
	iconPause
	iconPrev
	iconNext
	iconRefresh
	iconCog
	iconHeart
	iconStar
	iconPlus
	iconDisc
	iconSearch
	iconSliders
)

const (
	iconButtonSizeDp = 36
	iconSizeDp       = 20

	// The transport bar's love/rating edit controls: a full square hit
	// target with a centred icon. The original implementation derived its
	// highlight and clip geometry from inherited constraints, which inset
	// parents do not zero, and collapsed to an invisible few-pixel
	// speck; editTargetDp is the true, clickable size of each control.
	editTargetDp = 28
	editHeartDp  = 15
	editStarDp   = 12
)

// starPoints is a five-pointed star in the 24-unit design space: outer
// vertices first, then the inner vertices between them.
var starPoints = []f32.Point{
	f32.Pt(12, 2), f32.Pt(14.35, 8.76), f32.Pt(21.51, 8.91), f32.Pt(15.80, 13.24),
	f32.Pt(17.88, 20.09), f32.Pt(12, 16), f32.Pt(6.12, 20.09), f32.Pt(8.20, 13.24),
	f32.Pt(2.49, 8.91), f32.Pt(9.65, 8.76),
}

// heartPoints traces a filled heart: two arcs meeting at a cleft and a
// point, as cubic curve segments from the bottom tip back around.
var heartCurves = [][3]f32.Point{
	{f32.Pt(4, 14.5), f32.Pt(4, 8.8), f32.Pt(4, 8.8)}, // up the left side…
	{f32.Pt(4, 5.6), f32.Pt(6.4, 3.5), f32.Pt(9, 3.5)},
	{f32.Pt(10.5, 3.5), f32.Pt(11.5, 4.2), f32.Pt(12, 5.2)}, // …to the cleft
	{f32.Pt(12.5, 4.2), f32.Pt(13.5, 3.5), f32.Pt(15, 3.5)}, // …and down the right
	{f32.Pt(17.6, 3.5), f32.Pt(20, 5.6), f32.Pt(20, 8.8)},
	{f32.Pt(20, 14.5), f32.Pt(12, 21), f32.Pt(12, 21)},
}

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
	circle := func(cx, cy, r float32) clip.PathSpec {
		const k = 0.5523 // circle-approximating cubic factor
		var p clip.Path
		p.Begin(gtx.Ops)
		p.MoveTo(f32.Pt((cx-r)*px, cy*px))
		p.CubeTo(f32.Pt((cx-r)*px, (cy-r*k)*px), f32.Pt((cx-r*k)*px, (cy-r)*px), f32.Pt(cx*px, (cy-r)*px))
		p.CubeTo(f32.Pt((cx+r*k)*px, (cy-r)*px), f32.Pt((cx+r)*px, (cy-r*k)*px), f32.Pt((cx+r)*px, cy*px))
		p.CubeTo(f32.Pt((cx+r)*px, (cy+r*k)*px), f32.Pt((cx+r*k)*px, (cy+r)*px), f32.Pt(cx*px, (cy+r)*px))
		p.CubeTo(f32.Pt((cx-r*k)*px, (cy+r)*px), f32.Pt((cx-r)*px, (cy+r*k)*px), f32.Pt((cx-r)*px, cy*px))
		p.Close()
		return p.End()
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
	poly := func(pts []f32.Point) {
		tri(pts...)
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
		// A three-quarter clockwise arc with an arrowhead on its end, aligned
		// with the arc's direction of travel: the classic refresh glyph.
		// Angles are in screen space (y down), so increasing is clockwise.
		const r = 7.0
		const start, sweep = 20 * math.Pi / 180, 270 * math.Pi / 180
		at := func(a float64) (pos, tan f32.Point) {
			s, c := math.Sincos(a)
			return f32.Pt(12+r*float32(c), 12+r*float32(s)), f32.Pt(-float32(s), float32(c))
		}
		scaled := func(pt f32.Point) f32.Point { return pt.Mul(px) }
		var p clip.Path
		p.Begin(gtx.Ops)
		p0, _ := at(start)
		p.MoveTo(scaled(p0))
		const segs = 3 // ≤90° each, so cubics stay visually circular
		h := float32(4.0/3*math.Tan(sweep/segs/4)) * r
		for i := range segs {
			a, b := start+sweep*float64(i)/segs, start+sweep*float64(i+1)/segs
			pa, ta := at(a)
			pb, tb := at(b)
			p.CubeTo(scaled(pa.Add(ta.Mul(h))), scaled(pb.Sub(tb.Mul(h))), scaled(pb))
		}
		stroke(p.End(), 2.2*px)
		end, dir := at(start + sweep)
		norm := f32.Pt(dir.Y, -dir.X)
		tri(end.Add(norm.Mul(3.2)), end.Add(dir.Mul(4.5)), end.Sub(norm.Mul(3.2)))
	case iconCog:
		// A gear: eight teeth around a stroked ring with a centre hole,
		// the usual "settings" glyph.
		const rIn, rOut, halfW = 5.0, 9.4, 1.35
		var p clip.Path
		p.Begin(gtx.Ops)
		for i := range 8 {
			ang := float32(i) * (2 * math.Pi / 8)
			dir := f32.Pt(float32(math.Cos(float64(ang))), float32(math.Sin(float64(ang))))
			perp := f32.Pt(-dir.Y, dir.X)
			corner := func(r, s float32) f32.Point {
				return f32.Pt((12+dir.X*r+perp.X*s)*px, (12+dir.Y*r+perp.Y*s)*px)
			}
			p.MoveTo(corner(rIn, halfW))
			p.LineTo(corner(rOut, halfW))
			p.LineTo(corner(rOut, -halfW))
			p.LineTo(corner(rIn, -halfW))
			p.Close()
		}
		fill(p.End())
		stroke(circle(12, 12, 6.4), 2.2*px)
		stroke(circle(12, 12, 2.5), 1.8*px)
	case iconStar:
		poly(starPoints)
	case iconHeart:
		var p clip.Path
		p.Begin(gtx.Ops)
		p.MoveTo(f32.Pt(12*px, 21*px))
		for _, c := range heartCurves {
			p.CubeTo(
				f32.Pt(c[0].X*px, c[0].Y*px),
				f32.Pt(c[1].X*px, c[1].Y*px),
				f32.Pt(c[2].X*px, c[2].Y*px),
			)
		}
		p.Close()
		fill(p.End())
	case iconPlus:
		// Add-to-queue: a bold plus.
		rect(10.6, 5.5, 13.4, 18.5)
		rect(5.5, 10.6, 18.5, 13.4)
	case iconDisc:
		// An album: an outer disc ring with a centre hole.
		stroke(circle(12, 12, 8.2), 1.8*px)
		tri(f32.Pt(10.6, 10.6), f32.Pt(13.4, 12), f32.Pt(10.6, 13.4))
	case iconSearch:
		// A magnifying glass: a stroked lens with a handle to the bottom right.
		stroke(circle(10, 10, 5.8), 2.2*px)
		var p clip.Path
		p.Begin(gtx.Ops)
		p.MoveTo(f32.Pt(14.4*px, 14.4*px))
		p.LineTo(f32.Pt(19.5*px, 19.5*px))
		stroke(p.End(), 2.8*px)
	case iconSliders:
		// Three horizontal tracks, each with a knob at a different position.
		for _, s := range []struct{ y, knob float32 }{{6, 15.5}, {12, 8}, {18, 14}} {
			var p clip.Path
			p.Begin(gtx.Ops)
			p.MoveTo(f32.Pt(3.5*px, s.y*px))
			p.LineTo(f32.Pt(20.5*px, s.y*px))
			stroke(p.End(), 1.8*px)
			fill(circle(s.knob, s.y, 2.8))
		}
	}
	return layout.Dimensions{Size: image.Pt(sz, sz)}
}
