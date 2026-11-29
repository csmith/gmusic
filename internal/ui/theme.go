package ui

import (
	"image/color"

	xgio "chameth.com/x/ui/gio"
	"gioui.org/widget/material"

	"chameth.com/gmusic/internal/navidrome"
)

// colors is the fixed dark palette. gmusic has no theme config by design:
// the config contract holds only connection settings and volume.
type colors struct {
	background color.NRGBA
	surface    color.NRGBA
	divider    color.NRGBA
	primary    color.NRGBA
	secondary  color.NRGBA
	muted      color.NRGBA
	accent     color.NRGBA
	danger     color.NRGBA
	success    color.NRGBA
	hoverBg    color.NRGBA
	selectedBg color.NRGBA
	playingBg  color.NRGBA
	love       color.NRGBA
	overlay    color.NRGBA
	rule       color.NRGBA // faint section separator on a surface
}

func defaultColors() colors {
	return colors{
		background: xgio.RGB(0x1e1e2e),
		surface:    xgio.RGB(0x181825),
		divider:    xgio.RGB(0x313244),
		primary:    xgio.RGB(0xcdd6f4),
		secondary:  xgio.RGB(0xa6adc8),
		muted:      xgio.RGB(0x6c7086),
		accent:     xgio.RGB(0x89b4fa),
		danger:     xgio.RGB(0xf38ba8),
		success:    xgio.RGB(0xa6e3a1),
		hoverBg:    color.NRGBA{R: 0xcd, G: 0xdd, B: 0xf4, A: 0x14},
		selectedBg: color.NRGBA{R: 0x89, G: 0xb4, B: 0xfa, A: 0x2e},
		playingBg:  color.NRGBA{R: 0x89, G: 0xb4, B: 0xfa, A: 0x24},
		love:       xgio.RGB(0xf5c2e7),
		overlay:    color.NRGBA{A: 0x99},
		rule:       xgio.RGB(0x242534),
	}
}

func newTheme(c colors) *material.Theme {
	th := material.NewTheme()
	th.Palette = material.Palette{
		Bg:         c.background,
		Fg:         c.primary,
		ContrastBg: c.accent,
		ContrastFg: c.background,
	}
	return th
}

// sumDurations totals a track list's lengths in seconds.
func sumDurations(tracks []navidrome.Track) int {
	total := 0
	for _, t := range tracks {
		total += t.Duration
	}
	return total
}
