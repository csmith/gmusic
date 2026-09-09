package ui

import (
	"image/color"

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
		background: hexColor(0x1e1e2e),
		surface:    hexColor(0x181825),
		divider:    hexColor(0x313244),
		primary:    hexColor(0xcdd6f4),
		secondary:  hexColor(0xa6adc8),
		muted:      hexColor(0x6c7086),
		accent:     hexColor(0x89b4fa),
		danger:     hexColor(0xf38ba8),
		success:    hexColor(0xa6e3a1),
		hoverBg:    color.NRGBA{R: 0xcd, G: 0xdd, B: 0xf4, A: 0x14},
		selectedBg: color.NRGBA{R: 0x89, G: 0xb4, B: 0xfa, A: 0x2e},
		playingBg:  color.NRGBA{R: 0x89, G: 0xb4, B: 0xfa, A: 0x24},
		love:       hexColor(0xf5c2e7),
		overlay:    color.NRGBA{A: 0x99},
		rule:       hexColor(0x242534),
	}
}

func hexColor(v uint32) color.NRGBA {
	return color.NRGBA{
		R: uint8(v >> 16),
		G: uint8(v >> 8),
		B: uint8(v),
		A: 0xff,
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
