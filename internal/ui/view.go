package ui

import (
	"image"
	"image/color"
	"math"
	"strings"

	"gioui.org/io/event"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"

	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// layoutRoot renders either the connection form (first run, settings, or a
// dead connection) or the browser: sidebar + track table over a transport
// bar.
func (a *App) layoutRoot(gtx layout.Context) layout.Dimensions {
	clear(a.w.shownStops)
	if a.showForm() {
		return a.layoutForm(gtx)
	}
	var panel layout.Widget
	switch {
	case a.searchOpen:
		panel = a.layoutSearchPanel
	case a.mixConfigOpen:
		panel = a.layoutMixConfigPanel
	default:
		return a.layoutBrowser(gtx)
	}
	return layout.Stack{Alignment: layout.NW}.Layout(
		gtx,
		layout.Expanded(a.layoutBrowser),
		layout.Stacked(
			func(gtx layout.Context) layout.Dimensions {
				return a.layoutOverlay(gtx, panel)
			},
		),
	)
}

// layoutBrowser is the online main view: sidebar + track table over a
// transport bar. An overlay stacks over it when open.
func (a *App) layoutBrowser(gtx layout.Context) layout.Dimensions {
	return layout.Flex{Axis: layout.Vertical}.Layout(
		gtx,
		layout.Flexed(1, a.layoutMain),
		layout.Rigid(a.layoutTransport),
	)
}

func (a *App) layoutMain(gtx layout.Context) layout.Dimensions {
	return layout.Flex{Axis: layout.Horizontal}.Layout(
		gtx,
		layout.Rigid(a.layoutSidebar),
		layout.Flexed(
			1,
			func(gtx layout.Context) layout.Dimensions {
				if a.snap.mixSelected {
					return a.layoutMix(gtx)
				}
				return a.layoutTracks(gtx)
			},
		),
	)
}

// backgroundFill paints col behind a Stack's content and reports the content's
// size: returning Constraints.Max would make a Rigid slot swallow all space.
func backgroundFill(gtx layout.Context, col color.NRGBA) layout.Dimensions {
	sz := gtx.Constraints.Constrain(image.Pt(gtx.Constraints.Max.X, gtx.Constraints.Min.Y))
	defer clip.Rect{Max: sz}.Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, col)
	return layout.Dimensions{Size: sz}
}

func (a *App) layoutForm(gtx layout.Context) layout.Dimensions {
	gtx.Constraints.Min = gtx.Constraints.Max
	return layout.Center.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			w := gtx.Dp(400)
			gtx.Constraints.Min.X = w
			gtx.Constraints.Max.X = w
			return a.layoutFormBody(gtx)
		},
	)
}

func (a *App) layoutFormBody(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	inset := layout.UniformInset(unit.Dp(4))
	return layout.Flex{Axis: layout.Vertical}.Layout(
		gtx,
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				t := material.H6(a.theme, "Connect to Navidrome")
				t.Color = a.cols.primary
				return inset.Layout(gtx, t.Layout)
			},
		),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				t := material.Body2(
					a.theme,
					"Sign in to browse and play your playlists. "+
						"Credentials are kept in a private config file after the first successful connection.",
				)
				t.Color = a.cols.secondary
				return inset.Layout(gtx, t.Layout)
			},
		),
		layout.Rigid(spacer(16)),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				return a.labeledEditor(gtx, &a.w.urlEd, "Server URL", "https://music.example.com")
			},
		),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				return a.labeledEditor(gtx, &a.w.userEd, "Username", "username")
			},
		),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				return a.labeledEditor(gtx, &a.w.passEd, "Password", "password")
			},
		),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				if s.formErr == "" {
					return layout.Dimensions{}
				}
				t := material.Body2(a.theme, s.formErr)
				t.Color = a.cols.danger
				t.MaxLines = 3
				return layout.UniformInset(unit.Dp(6)).Layout(gtx, t.Layout)
			},
		),
		layout.Rigid(spacer(8)),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Alignment: layout.Middle}.Layout(
					gtx,
					layout.Rigid(
						func(gtx layout.Context) layout.Dimensions {
							if s.connecting {
								gtx = gtx.Disabled()
							}
							return a.textButton(gtx, &a.w.connectBtn, "Connect", a.cols.accent, a.cols.background)
						},
					),
					layout.Rigid(spacer(8)),
					layout.Rigid(
						func(gtx layout.Context) layout.Dimensions {
							// Cancel only exists when the form is settings open over a
							// live session — including while a reconnect is pending —
							// so a failed attempt never strands the user away from
							// the working browser.
							if !s.settingsOpen {
								return layout.Dimensions{}
							}
							return a.textButton(gtx, &a.w.cancelBtn, "Cancel", color.NRGBA{}, a.cols.secondary)
						},
					),
					layout.Rigid(
						func(gtx layout.Context) layout.Dimensions {
							if !s.connecting {
								return layout.Dimensions{}
							}
							return layout.Inset{Left: unit.Dp(12)}.Layout(gtx, material.Loader(a.theme).Layout)
						},
					),
				)
			},
		),
	)
}

// labeledEditor is a caption, a bordered single-line editor, and some air.
func (a *App) labeledEditor(gtx layout.Context, ed *widget.Editor, label, hint string) layout.Dimensions {
	return layout.Flex{Axis: layout.Vertical}.Layout(
		gtx,
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				t := material.Caption(a.theme, label)
				t.Color = a.cols.secondary
				return layout.UniformInset(unit.Dp(4)).Layout(gtx, t.Layout)
			},
		),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				return a.borderedEditor(gtx, ed, hint)
			},
		),
	)
}

// borderedEditor is a single-line editor in a rounded border, lit with the
// selection tint while it has focus.
func (a *App) borderedEditor(gtx layout.Context, ed *widget.Editor, hint string) layout.Dimensions {
	return widget.Border{
		Color:        a.cols.divider,
		Width:        unit.Dp(1),
		CornerRadius: unit.Dp(4),
	}.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Background{}.Layout(
				gtx,
				func(gtx layout.Context) layout.Dimensions {
					area := image.Rectangle{Max: gtx.Constraints.Min}
					if gtx.Focused(ed) {
						paint.FillShape(gtx.Ops, a.cols.selectedBg, clip.UniformRRect(area, gtx.Dp(4)).Op(gtx.Ops))
					}
					return layout.Dimensions{Size: area.Max}
				},
				func(gtx layout.Context) layout.Dimensions {
					return layout.UniformInset(unit.Dp(8)).Layout(
						gtx,
						func(gtx layout.Context) layout.Dimensions {
							e := material.Editor(a.theme, ed, hint)
							e.Color = a.cols.primary
							return e.Layout(gtx)
						},
					)
				},
			)
		},
	)
}

func (a *App) layoutSidebar(gtx layout.Context) layout.Dimensions {
	w := gtx.Dp(sidebarWidthDp)
	gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
	return layout.Stack{Alignment: layout.NW}.Layout(
		gtx,
		layout.Expanded(
			func(gtx layout.Context) layout.Dimensions {
				return backgroundFill(gtx, a.cols.surface)
			},
		),
		layout.Stacked(
			func(gtx layout.Context) layout.Dimensions {
				return a.layoutSidebarContent(gtx, nil)
			},
		),
		layout.Stacked(a.sidebarDivider),
	)
}

// sidebarSlot is one section of the sidebar's vertical stack.
type sidebarSlot struct {
	name   string
	flexed bool
	w      layout.Widget
}

// layoutSidebarContent stacks the sidebar's sections. The rule above the art
// is only present with the queue section, or two rules would double up. wrap,
// when non-nil, wraps every slot so tests can record its geometry.
func (a *App) layoutSidebarContent(
	gtx layout.Context,
	wrap func(name string, w layout.Widget) layout.Widget,
) layout.Dimensions {
	if wrap == nil {
		wrap = func(_ string, w layout.Widget) layout.Widget { return w }
	}
	slots := []sidebarSlot{
		{name: "header", w: a.layoutSidebarHeader},
		{name: "rule-heading", w: a.sidebarRule},
		{name: "mix", w: a.layoutMixRow},
		{name: "playlists-error", w: a.layoutSidebarError},
		{name: "playlists", flexed: true, w: a.layoutPlaylistList},
		{name: "rule-queue", w: a.sidebarRule},
	}
	if a.hasQueuedRun() {
		slots = append(
			slots,
			sidebarSlot{name: "queue", w: a.layoutPlayNext},
			sidebarSlot{name: "rule-art", w: a.sidebarRule},
		)
	}
	slots = append(slots, sidebarSlot{name: "art", w: a.layoutNowPlayingArt})
	children := make([]layout.FlexChild, 0, len(slots))
	for _, s := range slots {
		if s.flexed {
			children = append(children, layout.Flexed(1, wrap(s.name, s.w)))
		} else {
			children = append(children, layout.Rigid(wrap(s.name, s.w)))
		}
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
}

// hasQueuedRun reports whether the play-next queue section is on screen:
// it gates the queue slot and the rule that closes it above the album art.
func (a *App) hasQueuedRun() bool {
	return len(a.snap.ps.PlayNextPending()) > 0
}

// playNextShowLimit caps how many pending play-next rows render above the
// album art; the rest collapse into a "+N more" line, so a long run can
// never push the album art out of the sidebar.
const playNextShowLimit = 4

// layoutPlayNext renders the pending temporary play-next run above the
// album art: an "In the queue" caption, up to playNextShowLimit compact
// "Title — Artist" rows, and a "+N more" line when truncated. It renders
// nothing while no run is pending, leaving the sidebar to end at the art.
func (a *App) layoutPlayNext(gtx layout.Context) layout.Dimensions {
	pending := a.snap.ps.PlayNextPending()
	if len(pending) == 0 {
		return layout.Dimensions{}
	}
	return layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(2), Left: unit.Dp(14), Right: unit.Dp(14)}.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			n := min(len(pending), playNextShowLimit)
			children := make([]layout.FlexChild, 0, n+2)
			children = append(
				children,
				layout.Rigid(
					func(gtx layout.Context) layout.Dimensions {
						t := material.Caption(a.theme, "In the queue")
						t.Color = a.cols.muted
						return layout.Inset{Bottom: unit.Dp(2)}.Layout(gtx, t.Layout)
					},
				),
			)
			for k := range n {
				tr := pending[k]
				children = append(
					children,
					layout.Rigid(
						func(gtx layout.Context) layout.Dimensions {
							t := material.Body2(a.theme, trackLine(tr.Title, tr.Artist))
							t.Color = a.cols.primary
							t.MaxLines = 1
							t.Truncator = "…"
							return t.Layout(gtx)
						},
					),
				)
			}
			if extra := len(pending) - n; extra > 0 {
				children = append(
					children,
					layout.Rigid(
						func(gtx layout.Context) layout.Dimensions {
							t := material.Caption(a.theme, "+"+itoa(extra)+" more")
							t.Color = a.cols.muted
							return t.Layout(gtx)
						},
					),
				)
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
		},
	)
}

// artDisplayDp is the side of the sidebar box the art is displayed in.
const artDisplayDp = 216

const artPlaceholderDp = 56

// layoutNowPlayingArt shows the current track's album art at the bottom
// of the sidebar: the cover when it has been fetched, else a quiet record
// placeholder while it loads, when the playing track's art is unknown, or
// when the server cannot serve it (failures stay in the log; the browser
// keeps working). It sits borderless on the surface — the sidebar is
// already a distinct panel, a rule around the cover only added noise —
// and keeps a fixed square footprint so nothing below jumps as art arrives.
func (a *App) layoutNowPlayingArt(gtx layout.Context) layout.Dimensions {
	// A squeezed sidebar (a small window, a long queue) must not overflow:
	// the square shrinks to the height actually left, and the section
	// disappears once its insets and placeholder disc no longer fit.
	if gtx.Constraints.Max.Y < gtx.Dp(12+artPlaceholderDp) {
		return layout.Dimensions{}
	}
	return layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(4), Left: unit.Dp(12), Right: unit.Dp(12)}.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			side := min(gtx.Dp(artDisplayDp), gtx.Constraints.Max.Y)
			// Direction.Center centres a child within its *minimum*
			// constraints, never the offered maximum — clamping the box to
			// the square (the old code) left the art pinned at the left
			// edge. Lift the minimum to the full offered width and to the
			// square's height: the art lands mid-sidebar while the section
			// still reports the square-plus-inset footprint.
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = side, side
			return layout.Center.Layout(
				gtx,
				func(gtx layout.Context) layout.Dimensions {
					return a.layoutArtSquare(gtx, side)
				},
			)
		},
	)
}

// layoutArtSquare paints the exact side×side box the art is displayed in:
// the fetched cover scaled down inside it, or the quiet record
// placeholder centred within it. The fixed square keeps the section's
// footprint stable so nothing below jumps as art arrives.
func (a *App) layoutArtSquare(gtx layout.Context, side int) layout.Dimensions {
	gtx.Constraints.Min.X, gtx.Constraints.Max.X = side, side
	gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = side, side
	if a.snap.curArt != (paint.ImageOp{}) {
		img := widget.Image{Src: a.snap.curArt, Fit: widget.ScaleDown}
		img.Position = layout.Center
		return img.Layout(gtx)
	}
	// paintIcon reports only its glyph box, so centre it in the square
	// explicitly.
	return layout.Center.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			return paintIcon(gtx, a.cols.divider, unit.Dp(artPlaceholderDp), iconDisc)
		},
	)
}

// sidebarDivider draws the vertical rule between the sidebar and the table.
func (a *App) sidebarDivider(gtx layout.Context) layout.Dimensions {
	size := gtx.Constraints.Max
	defer clip.Rect{
		Min: image.Pt(max(0, size.X-gtx.Dp(1)), 0),
		Max: size,
	}.Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, a.cols.divider)
	return layout.Dimensions{Size: size}
}

// sidebarRule is one of the sidebar's faint horizontal section dividers:
// one pixel thin, spanning the sidebar's full width.
func (a *App) sidebarRule(gtx layout.Context) layout.Dimensions {
	h := gtx.Dp(1)
	defer clip.Rect{Max: image.Pt(gtx.Constraints.Max.X, h)}.Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, a.cols.rule)
	return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, h)}
}

// layoutSidebarError renders the playlists fetch error under the heading,
// and nothing while the last fetch succeeded.
func (a *App) layoutSidebarError(gtx layout.Context) layout.Dimensions {
	if a.snap.playlistsErr == "" {
		return layout.Dimensions{}
	}
	return layout.UniformInset(unit.Dp(8)).Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			t := material.Caption(a.theme, a.snap.playlistsErr)
			t.Color = a.cols.danger
			t.MaxLines = 2
			return t.Layout(gtx)
		},
	)
}

func (a *App) layoutSidebarHeader(gtx layout.Context) layout.Dimensions {
	return layout.Inset{Top: unit.Dp(10), Bottom: unit.Dp(4), Left: unit.Dp(14), Right: unit.Dp(8)}.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(
				gtx,
				layout.Flexed(
					1,
					func(gtx layout.Context) layout.Dimensions {
						t := material.Body2(a.theme, "gmusic")
						t.Color = a.cols.secondary
						return t.Layout(gtx)
					},
				),
				layout.Rigid(
					func(gtx layout.Context) layout.Dimensions {
						actions := a.sidebarHeaderActions()
						children := make([]layout.FlexChild, 0, len(actions)*2)
						for k, action := range actions {
							if k > 0 {
								children = append(children, layout.Rigid(spacer(2)))
							}
							children = append(children, layout.Rigid(action))
						}
						return layout.Flex{}.Layout(gtx, children...)
					},
				),
			)
		},
	)
}

// sidebarHeaderActions returns the header's trailing buttons: track
// search, the playlist refresh and — where the old "Server…" footer button
// used to sit — the server settings cog. All are square icon buttons with
// semantic descriptions; the settings button keeps the exact behaviour of
// the former footer button (open the connection form over the live session).
func (a *App) sidebarHeaderActions() []layout.Widget {
	return []layout.Widget{
		func(gtx layout.Context) layout.Dimensions {
			return a.iconButton(gtx, &a.w.searchBtn, iconSearch, a.cols.secondary, "Search tracks")
		},
		func(gtx layout.Context) layout.Dimensions {
			if a.snap.playlistsLoading {
				return material.Loader(a.theme).Layout(gtx)
			}
			return a.iconButton(gtx, &a.w.refreshBtn, iconRefresh, a.cols.secondary, "Refresh playlists")
		},
		func(gtx layout.Context) layout.Dimensions {
			return a.iconButton(gtx, &a.w.settingsBtn, iconCog, a.cols.secondary, "Server settings")
		},
	}
}

func (a *App) layoutPlaylistList(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	if len(s.playlists) == 0 {
		if s.playlistsLoading {
			return layout.Center.Layout(gtx, material.Loader(a.theme).Layout)
		}
		return layout.Center.Layout(
			gtx,
			func(gtx layout.Context) layout.Dimensions {
				t := material.Caption(a.theme, "No playlists")
				t.Color = a.cols.secondary
				return t.Layout(gtx)
			},
		)
	}
	return material.List(a.theme, &a.w.plList).Layout(
		gtx,
		len(s.playlists),
		func(gtx layout.Context, i int) layout.Dimensions {
			return a.layoutPlaylistRow(gtx, i, s.playlists[i])
		},
	)
}

func (a *App) layoutPlaylistRow(gtx layout.Context, i int, pl navidrome.Playlist) layout.Dimensions {
	return a.layoutSidebarRow(
		gtx,
		&a.w.plRows[i],
		a.snap.selected == i,
		pl.Name,
		playlistSummary(pl.SongCount, pl.Duration),
	)
}

func (a *App) layoutMixRow(gtx layout.Context) layout.Dimensions {
	a.markStop(gtx, &a.w.sidebarAt)
	return a.layoutSidebarRow(gtx, &a.w.mixRow, a.snap.mixSelected, "Mix", a.mixSummary())
}

func (a *App) mixSummary() string {
	s := &a.snap
	switch {
	case s.librarySongs > 0:
		return playlistSummary(s.librarySongs, s.librarySeconds)
	case s.libraryLoading:
		return "Loading library"
	case s.libraryErr != "":
		return "Library unavailable"
	default:
		return "Library is empty"
	}
}

func (a *App) layoutSidebarRow(
	gtx layout.Context,
	cl *widget.Clickable,
	selected bool,
	title, summary string,
) layout.Dimensions {
	bg := color.NRGBA{}
	switch {
	case selected:
		bg = a.cols.selectedBg
	case cl.Hovered():
		bg = a.cols.hoverBg
	}
	return cl.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			return a.fillRow(
				gtx,
				bg,
				gtx.Focused(cl),
				func(gtx layout.Context) layout.Dimensions {
					return layout.Inset{Top: unit.Dp(7), Bottom: unit.Dp(7), Left: unit.Dp(14), Right: unit.Dp(14)}.Layout(
						gtx,
						func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Vertical}.Layout(
								gtx,
								layout.Rigid(
									func(gtx layout.Context) layout.Dimensions {
										t := material.Body1(a.theme, title)
										t.Color = a.cols.primary
										t.MaxLines = 1
										t.Truncator = "…"
										return t.Layout(gtx)
									},
								),
								layout.Rigid(
									func(gtx layout.Context) layout.Dimensions {
										t := material.Caption(a.theme, summary)
										t.Color = a.cols.secondary
										return t.Layout(gtx)
									},
								),
							)
						},
					)
				},
			)
		},
	)
}

// layoutMix replaces the track table while the mix is selected: its Play and
// config buttons and, while it plays, the tracks around the cursor.
func (a *App) layoutMix(gtx layout.Context) layout.Dimensions {
	children := []layout.FlexChild{layout.Rigid(a.layoutMixHeader), layout.Rigid(a.hDivider)}
	if n := len(a.snap.tracks); n > 0 {
		children = append(
			children,
			layout.Rigid(a.layoutTableHeader),
			layout.Flexed(
				1,
				func(gtx layout.Context) layout.Dimensions {
					a.markStop(gtx, &a.w.tableAt)
					return a.trackListStyle(&a.w.mixList).Layout(gtx, n, a.layoutTrackRow)
				},
			),
		)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
}

func (a *App) layoutMixHeader(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	return layout.Inset{Top: unit.Dp(12), Bottom: unit.Dp(8), Left: unit.Dp(16), Right: unit.Dp(16)}.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(
				gtx,
				layout.Flexed(
					1,
					func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Axis: layout.Vertical}.Layout(
							gtx,
							layout.Rigid(
								func(gtx layout.Context) layout.Dimensions {
									t := material.H6(a.theme, "Mix")
									t.Color = a.cols.primary
									return t.Layout(gtx)
								},
							),
							layout.Rigid(
								func(gtx layout.Context) layout.Dimensions {
									if s.libraryErr != "" {
										t := material.Caption(a.theme, s.libraryErr)
										t.Color = a.cols.danger
										t.MaxLines = 2
										return t.Layout(gtx)
									}
									t := material.Caption(a.theme, a.mixSummary())
									t.Color = a.cols.secondary
									return t.Layout(gtx)
								},
							),
						)
					},
				),
				layout.Rigid(
					func(gtx layout.Context) layout.Dimensions {
						if s.libraryLoading {
							return layout.Inset{Right: unit.Dp(10)}.Layout(gtx, material.Loader(a.theme).Layout)
						}
						return layout.Dimensions{}
					},
				),
				layout.Rigid(
					func(gtx layout.Context) layout.Dimensions {
						return a.iconButton(gtx, &a.w.mixConfigBtn, iconSliders, a.cols.secondary, "Mix weights")
					},
				),
				layout.Rigid(spacer(8)),
				layout.Rigid(
					func(gtx layout.Context) layout.Dimensions {
						if s.librarySongs == 0 || s.resolving {
							gtx = gtx.Disabled()
						}
						a.markStop(gtx, &a.w.playBtn)
						return a.textButton(gtx, &a.w.playBtn, "Play", a.cols.accent, a.cols.background)
					},
				),
			)
		},
	)
}

const (
	mixConfigPanelWidthDp  = 680
	mixConfigPanelHeightDp = 380
	mixColumnGapDp         = 24
	// Below this width a column's sliders get too short to use, so the columns
	// stack and the panel scrolls.
	mixColumnMinWidthDp = 220
)

func (a *App) layoutMixConfigPanel(gtx layout.Context) layout.Dimensions {
	return a.layoutDialog(
		gtx,
		mixConfigPanelWidthDp,
		mixConfigPanelHeightDp,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(
				gtx,
				layout.Rigid(
					func(gtx layout.Context) layout.Dimensions {
						t := material.H6(a.theme, "Mix weights")
						t.Color = a.cols.primary
						return layout.Inset{Bottom: unit.Dp(8)}.Layout(gtx, t.Layout)
					},
				),
				layout.Flexed(
					1,
					func(gtx layout.Context) layout.Dimensions {
						a.w.mixConfigView = gtx.Constraints.Max.Y
						return material.List(a.theme, &a.w.mixConfigList).Layout(
							gtx,
							1,
							func(gtx layout.Context, _ int) layout.Dimensions {
								return a.layoutMixSliders(gtx)
							},
						)
					},
				),
			)
		},
	)
}

func (a *App) layoutMixSliders(gtx layout.Context) layout.Dimensions {
	if gtx.Constraints.Max.X < gtx.Dp(2*mixColumnMinWidthDp+mixColumnGapDp) {
		return a.layoutMixColumn(gtx, 0, len(mixSliders))
	}
	return layout.Flex{Spacing: layout.SpaceBetween}.Layout(
		gtx,
		layout.Flexed(
			1,
			func(gtx layout.Context) layout.Dimensions { return a.layoutMixColumn(gtx, 0, mixColumnBreak) },
		),
		layout.Rigid(spacer(mixColumnGapDp)),
		layout.Flexed(
			1,
			func(gtx layout.Context) layout.Dimensions {
				return a.layoutMixColumn(gtx, mixColumnBreak, len(mixSliders))
			},
		),
	)
}

// layoutMixColumn stacks sliders from..to under their group headings,
// recording each slider's vertical span for revealMixSlider.
func (a *App) layoutMixColumn(gtx layout.Context, from, to int) layout.Dimensions {
	children := make([]layout.FlexChild, 0, to-from+2)
	// Rigid children lay out in order, so a running total tracks each one's top.
	y := 0
	measured := func(w layout.Widget, slider int) layout.FlexChild {
		return layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				dims := w(gtx)
				if slider >= 0 {
					a.w.mixSliderSpans[slider] = image.Pt(y, y+dims.Size.Y)
				}
				y += dims.Size.Y
				return dims
			},
		)
	}
	for i := from; i < to; i++ {
		if i == from || mixSliders[i].group != mixSliders[i-1].group {
			children = append(children, measured(a.mixGroupHeading(mixSliders[i].group, i == from), -1))
		}
		children = append(
			children,
			measured(
				func(gtx layout.Context) layout.Dimensions {
					return a.layoutMixSlider(gtx, i)
				},
				i,
			),
		)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
}

func (a *App) mixGroupHeading(title string, first bool) layout.Widget {
	top := unit.Dp(16)
	if first {
		top = 0
	}
	return func(gtx layout.Context) layout.Dimensions {
		return layout.Inset{Top: top, Bottom: unit.Dp(4)}.Layout(
			gtx,
			func(gtx layout.Context) layout.Dimensions {
				t := material.Body2(a.theme, title)
				t.Color = a.cols.primary
				return t.Layout(gtx)
			},
		)
	}
}

func (a *App) layoutMixSlider(gtx layout.Context, i int) layout.Dimensions {
	s := mixSliders[i]
	return layout.Flex{Alignment: layout.Middle}.Layout(
		gtx,
		layout.Rigid(
			rigidWidth(
				gtx.Dp(84),
				func(gtx layout.Context) layout.Dimensions {
					t := material.Caption(a.theme, s.label)
					t.Color = a.cols.secondary
					t.MaxLines = 1
					return t.Layout(gtx)
				},
			),
		),
		layout.Flexed(
			1,
			func(gtx layout.Context) layout.Dimensions {
				h := gtx.Dp(26)
				gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = h, h
				return a.layoutFocusableSlider(gtx, &a.w.mixSliders[i])
			},
		),
		layout.Rigid(
			rigidWidth(
				gtx.Dp(36),
				func(gtx layout.Context) layout.Dimensions {
					t := material.Caption(a.theme, weightLabel(*s.field(&a.snap.mixWeights)))
					t.Color = a.cols.secondary
					t.Alignment = text.End
					return t.Layout(gtx)
				},
			),
		),
	)
}

// layoutFocusableSlider registers the slider as a focus target over its whole
// area and lights it while it has focus.
func (a *App) layoutFocusableSlider(gtx layout.Context, f *widget.Float) layout.Dimensions {
	slider := material.Slider(a.theme, f)
	slider.Color = a.cols.accent
	macro := op.Record(gtx.Ops)
	dims := slider.Layout(gtx)
	call := macro.Stop()
	area := image.Rectangle{Max: dims.Size}
	defer clip.Rect(area).Push(gtx.Ops).Pop()
	event.Op(gtx.Ops, f)
	if gtx.Focused(f) {
		paint.FillShape(gtx.Ops, a.cols.selectedBg, clip.UniformRRect(area, gtx.Dp(4)).Op(gtx.Ops))
	}
	call.Add(gtx.Ops)
	return dims
}

func (a *App) layoutTracks(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	return layout.Flex{Axis: layout.Vertical}.Layout(
		gtx,
		layout.Rigid(a.layoutTracksHeader),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				if s.tracksErr == "" {
					return layout.Dimensions{}
				}
				return layout.Inset{Top: unit.Dp(4), Bottom: unit.Dp(4), Left: unit.Dp(16)}.Layout(
					gtx,
					func(gtx layout.Context) layout.Dimensions {
						t := material.Caption(a.theme, s.tracksErr)
						t.Color = a.cols.danger
						t.MaxLines = 2
						return t.Layout(gtx)
					},
				)
			},
		),
		layout.Rigid(a.hDivider),
		layout.Rigid(a.layoutTableHeader),
		layout.Flexed(1, a.layoutTableRows),
	)
}

func (a *App) layoutTracksHeader(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	title := s.tracksPlaylist
	if title == "" {
		title = "gmusic"
	}
	return layout.Inset{Top: unit.Dp(12), Bottom: unit.Dp(8), Left: unit.Dp(16), Right: unit.Dp(16)}.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(
				gtx,
				layout.Flexed(
					1,
					func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Axis: layout.Vertical}.Layout(
							gtx,
							layout.Rigid(
								func(gtx layout.Context) layout.Dimensions {
									t := material.H6(a.theme, title)
									t.Color = a.cols.primary
									t.MaxLines = 1
									t.Truncator = "…"
									return t.Layout(gtx)
								},
							),
							layout.Rigid(
								func(gtx layout.Context) layout.Dimensions {
									if len(s.tracks) == 0 {
										return layout.Dimensions{}
									}
									t := material.Caption(a.theme, playlistSummary(len(s.tracks), sumDurations(s.tracks)))
									t.Color = a.cols.secondary
									return t.Layout(gtx)
								},
							),
						)
					},
				),
				layout.Rigid(
					func(gtx layout.Context) layout.Dimensions {
						if s.tracksLoading {
							return layout.Inset{Right: unit.Dp(10)}.Layout(gtx, material.Loader(a.theme).Layout)
						}
						return layout.Dimensions{}
					},
				),
				layout.Rigid(
					func(gtx layout.Context) layout.Dimensions {
						if len(s.tracks) == 0 || s.resolving {
							gtx = gtx.Disabled()
						}
						a.markStop(gtx, &a.w.playBtn)
						return a.textButton(gtx, &a.w.playBtn, "Play", a.cols.accent, a.cols.background)
					},
				),
			)
		},
	)
}

// hDivider is a full-width horizontal rule.
func (a *App) hDivider(gtx layout.Context) layout.Dimensions {
	h := gtx.Dp(1)
	defer clip.Rect{Max: image.Pt(gtx.Constraints.Max.X, h)}.Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, a.cols.divider)
	return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, h)}
}

// tableInset is the horizontal gutter shared by the header row and every
// track row. Both layers wrap tableColumns in it with the same width
// constraints, which is what makes the column grid line up exactly — the
// original bug had the header laid out without this gutter, shifting every
// label left of its column.
var tableInset = layout.Inset{Left: unit.Dp(16), Right: unit.Dp(16)}

// cellPad is the padding inside every text cell, header and row alike;
// shared padding keeps the glyphs of both layers flush within a column.
var cellPad = layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(6), Right: unit.Dp(8)}

// rowEditTargetDp is the clickable height of a track row's loved heart and
// rating stars: as tall as the text cells' content so the row's height is
// not inflated, while still giving the pointer a comfortable target.
const rowEditTargetDp = 24

// tableColumns lays out the columns shared by the header and rows, so the two
// always align. cells holds exactly eight widgets in column order.
func tableColumns(gtx layout.Context, cells ...layout.Widget) layout.Dimensions {
	return layout.Flex{Alignment: layout.Middle}.Layout(
		gtx,
		layout.Flexed(0.37, cells[0]),
		layout.Flexed(0.30, cells[1]),
		layout.Flexed(0.30, cells[2]),
		layout.Rigid(rigidWidth(gtx.Dp(26), cells[3])),
		layout.Rigid(rigidWidth(gtx.Dp(72), cells[4])),
		layout.Rigid(rigidWidth(gtx.Dp(48), cells[5])),
		layout.Rigid(rigidWidth(gtx.Dp(56), cells[6])),
		layout.Rigid(rigidWidth(gtx.Dp(34), cells[7])),
	)
}

// rigidWidth lays w out in a fixed-width cell.
func rigidWidth(w int, inner layout.Widget) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
		return inner(gtx)
	}
}

func (a *App) layoutTableHeader(gtx layout.Context) layout.Dimensions {
	return tableInset.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			return tableColumns(gtx, a.tableHeaderCells()...)
		},
	)
}

// tableHeaderCells returns the header layer's column widgets. Index order
// matches tableRowCells; there is no "#" column — the album position is
// rendered as a muted "#N" tag inside the album cell.
func (a *App) tableHeaderCells() []layout.Widget {
	return []layout.Widget{
		a.headerCell("Title", text.Start),
		a.headerCell("Artist", text.Start),
		a.headerCell("Album", text.Start),
		func(gtx layout.Context) layout.Dimensions {
			return layout.Center.Layout(
				gtx,
				func(gtx layout.Context) layout.Dimensions {
					return paintIcon(gtx, a.cols.secondary, unit.Dp(11), iconHeart)
				},
			)
		},
		func(gtx layout.Context) layout.Dimensions {
			return layout.Center.Layout(
				gtx,
				func(gtx layout.Context) layout.Dimensions {
					return a.layoutStars(gtx, -1, a.cols.secondary)
				},
			)
		},
		a.headerCell("Plays", text.End),
		a.headerCell("Time", text.End),
		func(gtx layout.Context) layout.Dimensions {
			return layout.Center.Layout(
				gtx,
				func(gtx layout.Context) layout.Dimensions {
					return paintIcon(gtx, a.cols.secondary, unit.Dp(11), iconPlus)
				},
			)
		},
	}
}

// headerCell renders a header label with the shared cell padding.
func (a *App) headerCell(s string, align text.Alignment) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		t := material.Caption(a.theme, s)
		t.Color = a.cols.secondary
		t.Alignment = align
		t.MaxLines = 1
		return cellPad.Layout(gtx, t.Layout)
	}
}

func (a *App) layoutTableRows(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	if len(s.tracks) == 0 {
		return layout.Center.Layout(
			gtx,
			func(gtx layout.Context) layout.Dimensions {
				if s.tracksLoading {
					return material.Loader(a.theme).Layout(gtx)
				}
				msg := "Select a playlist to see its tracks"
				switch {
				case s.tracksErr != "":
					msg = "Tracks could not be loaded."
				case s.selected != -1:
					msg = "This playlist is empty"
				}
				t := material.Body2(a.theme, msg)
				t.Color = a.cols.secondary
				return t.Layout(gtx)
			},
		)
	}
	a.markStop(gtx, &a.w.tableAt)
	dims := a.trackListStyle(&a.w.trackList).Layout(gtx, len(s.tracks), a.layoutTrackRow)
	// Wheel scrolling: a scroll-only handler over the list's exact area,
	// laid out after the list so it wins hit-testing. It consumes wheel
	// events whole (see handleTableWheel), leaving the list's built-in
	// fixed 10 dp notch step idle; scrollbar and drag gestures enter
	// through separate press/drag areas and keep working unchanged.
	defer clip.Rect{Max: dims.Size}.Push(gtx.Ops).Pop()
	// Keep this interceptor pass-through so the list rows, edit controls,
	// and scrollbar remain eligible for pointer hit testing. Scroll events
	// are still claimed by the interceptor's scroll filter, so the list
	// does not also apply its own raw scroll step.
	defer pointer.PassOp{}.Push(gtx.Ops).Pop()
	event.Op(gtx.Ops, &a.w.tableWheel)
	return dims
}

func (a *App) trackListStyle(state *widget.List) material.ListStyle {
	list := material.List(a.theme, state)
	// Rows must have the same available width as the header. The shared
	// right gutter accommodates the scrollbar without covering cell text.
	list.AnchorStrategy = material.Overlay
	return list
}

func (a *App) layoutTrackRow(gtx layout.Context, i int) layout.Dimensions {
	cl := &a.w.trackRows[i]
	bg := color.NRGBA{}
	switch {
	case a.rowIsCurrent(i):
		bg = a.cols.playingBg
	case cl.Hovered():
		bg = a.cols.hoverBg
	}
	return cl.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			return a.fillRow(
				gtx,
				bg,
				gtx.Focused(cl),
				func(gtx layout.Context) layout.Dimensions {
					return layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(6)}.Layout(
						gtx,
						func(gtx layout.Context) layout.Dimensions {
							return tableInset.Layout(
								gtx,
								func(gtx layout.Context) layout.Dimensions {
									return tableColumns(gtx, a.tableRowCells(i)...)
								},
							)
						},
					)
				},
			)
		},
	)
}

// rowIsCurrent goes by position in the mix, where the current track can also
// sit in the history or the generated tail.
func (a *App) rowIsCurrent(i int) bool {
	if a.snap.mixSelected {
		return i == a.snap.mixCurrent
	}
	return nowPlayingID(a.snap.ps) == a.snap.tracks[i].ID
}

// tableRowCells returns row i's column widgets. Index order matches
// tableHeaderCells, and both layers go through tableColumns with identical
// constraints, insets and cell padding, so each header sits exactly above
// its column. The loved heart and rating stars are clickable edit controls
// (handled in handleTableRowEvents); a click on any other cell plays from
// the row, or in the mix plays that track.
func (a *App) tableRowCells(i int) []layout.Widget {
	tr := a.snap.tracks[i]
	titleCol, detailCol := a.cols.primary, a.cols.secondary
	if a.snap.mixSelected && i < a.snap.mixPlayed {
		titleCol, detailCol = a.cols.muted, a.cols.muted
	}
	return []layout.Widget{
		a.tableCell(tr.Title, titleCol),
		a.tableCell(tr.Artist, detailCol),
		a.albumCell(tr.Album, tr.TrackNum, detailCol),
		a.rowLoveCell(i, tr),
		a.rowStarsCell(i, tr),
		a.playsCell(tr.PlayCount, detailCol),
		func(gtx layout.Context) layout.Dimensions {
			t := material.Caption(a.theme, formatDuration(tr.Duration))
			t.Color = detailCol
			t.Alignment = text.End
			return cellPad.Layout(gtx, t.Layout)
		},
		a.rowQueueCell(i),
	}
}

// rowQueueCell is row i's queue action: appends the track to the player's
// temporary play-next run without disturbing the source queue.
func (a *App) rowQueueCell(i int) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		return a.tableEditControl(
			gtx,
			&a.w.rowQueueBtns[i],
			iconPlus,
			editStarDp,
			a.cols.secondary,
			"Queue to play next",
		)
	}
}

// albumCell renders the album column: the album name followed by the
// track's album position as a muted "#N" tag. The position is a separate
// widget rather than appended text so it can take the muted colour — the
// old "· Track N" suffix read as part of the album title. A track with no
// known position shows the album alone; an album-less one just its tag.
// The name takes the column's full share and the tag is rigid after it so
// the shared column grid keeps every later cell aligned with the header.
func (a *App) albumCell(album string, trackNum int, col color.NRGBA) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		tag := trackPositionTag(trackNum)
		if tag == "" {
			return a.tableCell(album, col)(gtx)
		}
		tagW := func(gtx layout.Context) layout.Dimensions {
			t := material.Caption(a.theme, tag)
			t.Color = a.cols.muted
			return t.Layout(gtx)
		}
		albumW := func(gtx layout.Context) layout.Dimensions {
			t := material.Body2(a.theme, album)
			t.Color = col
			t.MaxLines = 1
			t.Truncator = "…"
			return t.Layout(gtx)
		}
		return cellPad.Layout(
			gtx,
			func(gtx layout.Context) layout.Dimensions {
				children := make([]layout.FlexChild, 0, 2)
				if album == "" {
					children = append(children, layout.Flexed(1, tagW))
				} else {
					children = append(
						children,
						layout.Flexed(1, albumW),
						layout.Rigid(
							func(gtx layout.Context) layout.Dimensions {
								return layout.Inset{Left: unit.Dp(5)}.Layout(gtx, tagW)
							},
						),
					)
				}
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx, children...)
			},
		)
	}
}

// rowLoveCell is row i's loved heart: a clickable control filling the
// heart column's cell. Loved rows show the love colour, unloved ones the
// quiet placeholder, and hovering lights the target like the transport
// bar's edit controls.
func (a *App) rowLoveCell(i int, tr navidrome.Track) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		col := a.cols.divider
		if tr.IsStarred() {
			col = a.cols.love
		}
		return a.tableEditControl(gtx, &a.w.rowLoveBtns[i], iconHeart, editHeartDp, col, "Toggle loved")
	}
}

// rowStarsCell is row i's rating: five star controls, one per fifth of the
// stars column. Clicking a star sets that rating, clicking the star
// matching the current rating clears it — mirroring the transport bar.
func (a *App) rowStarsCell(i int, tr navidrome.Track) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		children := make([]layout.FlexChild, 0, 5)
		for k := range 5 {
			col := a.cols.divider
			if k < tr.Rating {
				col = a.cols.accent
			}
			children = append(
				children,
				layout.Flexed(
					1,
					func(gtx layout.Context) layout.Dimensions {
						return a.tableEditControl(
							gtx,
							&a.w.rowStarsBtns[i][k],
							iconStar,
							editStarDp,
							col,
							"Rate "+itoa(k+1)+" of 5 stars",
						)
					},
				),
			)
		}
		return layout.Flex{}.Layout(gtx, children...)
	}
}

// playsCell renders the server-provided play count. It is displayed exactly
// as the server last reported it — never incremented locally.
func (a *App) playsCell(count int64, col color.NRGBA) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		t := material.Caption(a.theme, itoa64(count))
		t.Color = col
		t.Alignment = text.End
		return cellPad.Layout(gtx, t.Layout)
	}
}

// layoutStars paints five small stars: the first filled are shown in col,
// the remainder in the dim divider tone. A filled count below 0 renders the
// neutral header row (all stars in the given colour).
func (a *App) layoutStars(gtx layout.Context, filled int, col color.NRGBA) layout.Dimensions {
	children := make([]layout.FlexChild, 0, 9)
	for k := range 5 {
		c := a.cols.divider
		if filled < 0 || k < filled {
			c = col
		}
		if k > 0 {
			children = append(children, layout.Rigid(spacer(1)))
		}
		children = append(
			children,
			layout.Rigid(
				func(gtx layout.Context) layout.Dimensions {
					return paintIcon(gtx, c, unit.Dp(10), iconStar)
				},
			),
		)
	}
	return layout.Flex{}.Layout(gtx, children...)
}

func (a *App) tableCell(s string, col color.NRGBA) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		t := material.Body2(a.theme, s)
		t.Color = col
		t.MaxLines = 1
		t.Truncator = "…"
		return cellPad.Layout(gtx, t.Layout)
	}
}

func (a *App) layoutTransport(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	return layout.Stack{Alignment: layout.NW}.Layout(
		gtx,
		layout.Expanded(
			func(gtx layout.Context) layout.Dimensions {
				return backgroundFill(gtx, a.cols.surface)
			},
		),
		layout.Stacked(
			func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(10), Left: unit.Dp(12), Right: unit.Dp(16)}.Layout(
					gtx,
					func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Alignment: layout.Middle}.Layout(
							gtx,
							layout.Rigid(
								func(gtx layout.Context) layout.Dimensions {
									return layout.Flex{}.Layout(
										gtx,
										layout.Rigid(
											func(gtx layout.Context) layout.Dimensions {
												if !s.playerReady || !canGoPrevious(s.ps) {
													gtx = gtx.Disabled()
												}
												return a.iconButton(gtx, &a.w.prevBtn, iconPrev, a.cols.primary, "Previous track")
											},
										),
										layout.Rigid(spacer(2)),
										layout.Rigid(
											func(gtx layout.Context) layout.Dimensions {
												if !s.playerReady || !hasProgramme(s.ps) {
													gtx = gtx.Disabled()
												}
												kind := iconPlay
												if toggleWouldPause(s.ps) {
													kind = iconPause
												}
												return a.iconButton(gtx, &a.w.pauseBtn, kind, a.cols.accent, "Play or pause")
											},
										),
										layout.Rigid(spacer(2)),
										layout.Rigid(
											func(gtx layout.Context) layout.Dimensions {
												if !s.playerReady || !hasProgramme(s.ps) {
													gtx = gtx.Disabled()
												}
												return a.iconButton(gtx, &a.w.nextBtn, iconNext, a.cols.primary, "Next track")
											},
										),
									)
								},
							),
							layout.Rigid(spacer(14)),
							layout.Flexed(1, a.layoutTransportInfo),
							layout.Rigid(spacer(14)),
							layout.Rigid(a.layoutTransportMeta),
							layout.Rigid(spacer(14)),
							layout.Rigid(a.layoutVolume),
						)
					},
				)
			},
		),
	)
}

// layoutTransportMeta shows the playing track's loved heart and rating
// stars when its server metadata is known this session; it renders nothing
// otherwise. The heart and stars are real buttons — each a full
// editTargetDp square that is entirely clickable and hover-lit, with the
// icon centred and unclipped. The heart toggles loved, a star sets that
// rating, and clicking the star matching the current rating clears it.
// Edits apply optimistically and revert if the server rejects them.
func (a *App) layoutTransportMeta(gtx layout.Context) layout.Dimensions {
	// curMetaOK already implies a current track: it is resolved from the
	// playing track's session metadata, temporary play-next tracks included.
	if !a.snap.curMetaOK {
		return layout.Dimensions{}
	}
	heartCol := a.cols.divider // unloved: the quiet placeholder heart
	if a.snap.curMeta.IsStarred() {
		heartCol = a.cols.love
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(
		gtx,
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				return a.editControl(gtx, &a.w.loveBtn, iconHeart, editHeartDp, heartCol, "Toggle loved")
			},
		),
		layout.Rigid(spacer(4)),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				children := make([]layout.FlexChild, 0, 9)
				for k := range 5 {
					col := a.cols.divider
					if k < a.snap.curMeta.Rating {
						col = a.cols.accent
					}
					if k > 0 {
						children = append(children, layout.Rigid(spacer(2)))
					}
					children = append(
						children,
						layout.Rigid(
							func(gtx layout.Context) layout.Dimensions {
								return a.editControl(
									gtx,
									&a.w.ratingBtns[k],
									iconStar,
									editStarDp,
									col,
									"Rate "+itoa(k+1)+" of 5 stars",
								)
							},
						),
					)
				}
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx, children...)
			},
		),
	)
}

// editControl is one of the transport bar's editable metadata buttons: a
// fixed editTargetDp square that is entirely clickable and hover-lit, the
// icon centred inside. The square is sized explicitly — never from
// inherited constraints: inset-style parents do not zero Constraints.Min,
// so a clip or fill derived from them collapses to a zero rect, the bug
// that left these controls invisible. The description is published as a
// semantic description for screen readers.
func (a *App) editControl(
	gtx layout.Context,
	cl *widget.Clickable,
	kind iconKind,
	iconDp int,
	col color.NRGBA,
	description string,
) layout.Dimensions {
	sz := gtx.Dp(editTargetDp)
	gtx.Constraints.Min.X, gtx.Constraints.Max.X = sz, sz
	gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = sz, sz
	a.markStop(gtx, cl)
	return cl.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			bg := a.controlBg(gtx, cl)
			defer clip.UniformRRect(image.Rectangle{Max: image.Pt(sz, sz)}, gtx.Dp(5)).Push(gtx.Ops).Pop()
			semantic.DescriptionOp(description).Add(gtx.Ops)
			semantic.Button.Add(gtx.Ops)
			paint.Fill(gtx.Ops, bg)
			return layout.Center.Layout(
				gtx,
				func(gtx layout.Context) layout.Dimensions {
					return paintIcon(gtx, col, unit.Dp(iconDp), kind)
				},
			)
		},
	)
}

// tableEditControl is a track row's editable heart or star, the table
// counterpart of editControl: it fills whatever cell the shared column
// grid hands it (never wider — the row's columns must stay aligned with
// the header), is hover-lit, and centres the icon. The description is
// published as a semantic description for screen readers.
func (a *App) tableEditControl(
	gtx layout.Context,
	cl *widget.Clickable,
	kind iconKind,
	iconDp int,
	col color.NRGBA,
	description string,
) layout.Dimensions {
	h := gtx.Dp(rowEditTargetDp)
	gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = h, h
	return cl.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			bg := a.controlBg(gtx, cl)
			defer clip.UniformRRect(image.Rectangle{Max: gtx.Constraints.Max}, gtx.Dp(4)).Push(gtx.Ops).Pop()
			semantic.DescriptionOp(description).Add(gtx.Ops)
			semantic.Button.Add(gtx.Ops)
			paint.Fill(gtx.Ops, bg)
			return layout.Center.Layout(
				gtx,
				func(gtx layout.Context) layout.Dimensions {
					return paintIcon(gtx, col, unit.Dp(iconDp), kind)
				},
			)
		},
	)
}

// layoutTransportInfo shows the current track, the position, or — taking
// precedence — whatever went wrong, so failures are always readable.
func (a *App) layoutTransportInfo(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	return layout.Flex{Axis: layout.Vertical}.Layout(
		gtx,
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				if msg := s.transportErr(); msg != "" {
					t := material.Caption(a.theme, msg)
					t.Color = a.cols.danger
					t.MaxLines = 1
					t.Truncator = "…"
					return t.Layout(gtx)
				}
				return layout.Flex{}.Layout(
					gtx,
					layout.Flexed(
						1,
						func(gtx layout.Context) layout.Dimensions {
							t := material.Body2(a.theme, nowPlayingText(s.ps))
							t.Color = a.cols.primary
							t.MaxLines = 1
							t.Truncator = "…"
							return t.Layout(gtx)
						},
					),
					layout.Rigid(
						func(gtx layout.Context) layout.Dimensions {
							if _, ok := currentOrParkedTrack(s.ps); !ok {
								return layout.Dimensions{}
							}
							t := material.Caption(
								a.theme,
								formatDuration(int(s.ps.Position))+" / "+formatDuration(int(s.ps.Duration)),
							)
							t.Color = a.cols.secondary
							return layout.Inset{Left: unit.Dp(12)}.Layout(gtx, t.Layout)
						},
					),
				)
			},
		),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				if _, ok := currentOrParkedTrack(s.ps); !ok {
					return layout.Dimensions{}
				}
				return layout.Inset{Top: unit.Dp(6)}.Layout(
					gtx,
					func(gtx layout.Context) layout.Dimensions {
						bar := material.ProgressBar(a.theme, progressRatio(s.ps))
						bar.Color = a.cols.accent
						return bar.Layout(gtx)
					},
				)
			},
		),
	)
}

func (a *App) layoutVolume(gtx layout.Context) layout.Dimensions {
	return layout.Flex{Alignment: layout.Middle}.Layout(
		gtx,
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				t := material.Caption(a.theme, "Vol")
				t.Color = a.cols.secondary
				return layout.Inset{Right: unit.Dp(6)}.Layout(gtx, t.Layout)
			},
		),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				w, h := gtx.Dp(150), gtx.Dp(26)
				gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
				gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = h, h
				a.markStop(gtx, &a.w.volume)
				return a.layoutFocusableSlider(gtx, &a.w.volume)
			},
		),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				w := gtx.Dp(38)
				gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
				t := material.Caption(a.theme, itoa(volumePercent(a.snap.creds.Volume))+"%")
				t.Color = a.cols.secondary
				t.Alignment = text.End
				return t.Layout(gtx)
			},
		),
	)
}

// iconButton is a square hover-highlighted button around a vector icon.
// The square is sized explicitly — inherited constraints are not relied
// on for clips or fills (see editControl) — and the description is
// published as a semantic description for screen readers.
func (a *App) iconButton(
	gtx layout.Context,
	cl *widget.Clickable,
	kind iconKind,
	col color.NRGBA,
	description string,
) layout.Dimensions {
	size := gtx.Dp(iconButtonSizeDp)
	gtx.Constraints.Min.X, gtx.Constraints.Max.X = size, size
	gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = size, size
	a.markStop(gtx, cl)
	return cl.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			bg := a.controlBg(gtx, cl)
			defer clip.UniformRRect(image.Rectangle{Max: image.Pt(size, size)}, gtx.Dp(6)).Push(gtx.Ops).Pop()
			semantic.DescriptionOp(description).Add(gtx.Ops)
			semantic.Button.Add(gtx.Ops)
			paint.Fill(gtx.Ops, bg)
			if !gtx.Enabled() {
				col = a.cols.secondary
			}
			return layout.Center.Layout(
				gtx,
				func(gtx layout.Context) layout.Dimensions {
					return paintIcon(gtx, col, unit.Dp(iconSizeDp), kind)
				},
			)
		},
	)
}

// textButton is a material button, ringed just outside its edge while it has
// keyboard focus: on its own, material marks focus the same as hover.
func (a *App) textButton(gtx layout.Context, cl *widget.Clickable, label string, bg, fg color.NRGBA) layout.Dimensions {
	btn := material.Button(a.theme, cl, label)
	btn.Background, btn.Color = bg, fg
	dims := btn.Layout(gtx)
	if gtx.Focused(cl) {
		a.focusRing(gtx, dims.Size, gtx.Dp(3))
	}
	return dims
}

// focusRing outlines a widget of the given size in the accent colour, grown by
// outset on every side.
func (a *App) focusRing(gtx layout.Context, size image.Point, outset int) {
	width := gtx.Dp(2)
	paint.FillShape(
		gtx.Ops,
		a.cols.accent,
		clip.Stroke{
			Path: clip.UniformRRect(
				image.Rectangle{Max: size}.Inset(width/2-outset),
				gtx.Dp(4)+outset,
			).Path(gtx.Ops),
			Width: float32(width),
		}.Op(),
	)
}

// controlBg is a small control's background: the selection tint while it has
// keyboard focus, else the hover tint while hovered.
func (a *App) controlBg(gtx layout.Context, cl *widget.Clickable) color.NRGBA {
	switch {
	case gtx.Focused(cl):
		return a.cols.selectedBg
	case cl.Hovered():
		return a.cols.hoverBg
	default:
		return color.NRGBA{}
	}
}

// fillRow paints bg across the full available width behind a row widget, and
// rings the row while it has keyboard focus: a tint alone would be lost on a
// selected or playing row's background.
func (a *App) fillRow(gtx layout.Context, bg color.NRGBA, focused bool, w layout.Widget) layout.Dimensions {
	return layout.Stack{Alignment: layout.NW}.Layout(
		gtx,
		layout.Expanded(
			func(gtx layout.Context) layout.Dimensions {
				return backgroundFill(gtx, bg)
			},
		),
		layout.Stacked(w),
		layout.Expanded(
			func(gtx layout.Context) layout.Dimensions {
				if focused {
					a.focusRing(gtx, gtx.Constraints.Min, 0)
				}
				return layout.Dimensions{Size: gtx.Constraints.Min}
			},
		),
	)
}

func spacer(dp unit.Dp) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		w := gtx.Dp(dp)
		return layout.Dimensions{Size: image.Pt(w, w)}
	}
}

const (
	// Size of the overlay panel; both clamp to the window in narrow lays.
	searchPanelWidthDp  = 560
	searchPanelHeightDp = 480
)

// layoutOverlay dims the browser and centers a panel over the whole window. A
// clip area alone doesn't stop gio's hit testing, so the backdrop's click handler
// is what keeps pointer events from the browser. It's the panel's sibling, not
// its parent, as parents also receive their children's events.
func (a *App) layoutOverlay(gtx layout.Context, panel layout.Widget) layout.Dimensions {
	// Dim the whole browser behind the panel.
	defer clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, a.cols.overlay)
	// Direction.Center centres a child within its *minimum* constraints,
	// and a Stack's Stacked child gets its minimum zeroed — so without
	// lifting Min the panel landed in the window's top-left corner. Lift
	// it to the full window so the dialog centres over everything,
	// transport bar included.
	gtx.Constraints.Min = gtx.Constraints.Max
	a.w.overlayBackdrop.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Dimensions{Size: gtx.Constraints.Max}
		},
	)
	return layout.Center.Layout(gtx, panel)
}

func (a *App) layoutSearchPanel(gtx layout.Context) layout.Dimensions {
	return a.layoutDialog(gtx, searchPanelWidthDp, searchPanelHeightDp, a.layoutSearchBody)
}

// layoutDialog is a bordered surface clamped to the window in narrow layouts,
// holding body inside a 12 dp inset.
func (a *App) layoutDialog(gtx layout.Context, widthDp, heightDp unit.Dp, body layout.Widget) layout.Dimensions {
	w := min(gtx.Dp(widthDp), gtx.Constraints.Max.X)
	h := min(gtx.Dp(heightDp), gtx.Constraints.Max.Y)
	gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
	gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = h, h
	return widget.Border{
		Color:        a.cols.divider,
		Width:        unit.Dp(1),
		CornerRadius: unit.Dp(8),
	}.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			defer clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops).Pop()
			event.Op(gtx.Ops, &a.w.overlayPanel)
			paint.Fill(gtx.Ops, a.cols.surface)
			return layout.UniformInset(unit.Dp(12)).Layout(gtx, body)
		},
	)
}

// layoutSearchBody is the panel's content: heading, query editor, status
// line and the scrolling result list.
func (a *App) layoutSearchBody(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	return layout.Flex{Axis: layout.Vertical}.Layout(
		gtx,
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				t := material.H6(a.theme, "Search tracks")
				t.Color = a.cols.primary
				return layout.Inset{Bottom: unit.Dp(8)}.Layout(gtx, t.Layout)
			},
		),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				return a.borderedEditor(gtx, &a.w.searchEd, "Title, artist or album…")
			},
		),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(2)}.Layout(
					gtx,
					func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Alignment: layout.Middle}.Layout(
							gtx,
							layout.Flexed(
								1,
								func(gtx layout.Context) layout.Dimensions {
									t := material.Caption(a.theme, "Enter to search · Esc to close")
									t.Color = a.cols.muted
									return t.Layout(gtx)
								},
							),
							layout.Rigid(
								func(gtx layout.Context) layout.Dimensions {
									switch {
									case s.searchLoading:
										return material.Loader(a.theme).Layout(gtx)
									case s.searchErr != "":
										t := material.Caption(a.theme, s.searchErr)
										t.Color = a.cols.danger
										t.MaxLines = 2
										return layout.Inset{Right: unit.Dp(8)}.Layout(gtx, t.Layout)
									case len(s.searchResults) > 0:
										t := material.Caption(
											a.theme,
											itoa(len(s.searchResults))+" results",
										)
										t.Color = a.cols.secondary
										return t.Layout(gtx)
									default:
										return layout.Dimensions{}
									}
								},
							),
						)
					},
				)
			},
		),
		layout.Rigid(a.hDivider),
		layout.Flexed(1, a.layoutSearchResults),
	)
}

// layoutSearchResults lists the current query's results; without results it
// shows a quiet hint while the query is empty and a "no results" note once
// one has landed empty.
func (a *App) layoutSearchResults(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	if len(s.searchResults) == 0 {
		return layout.Center.Layout(
			gtx,
			func(gtx layout.Context) layout.Dimensions {
				msg := "Type to search the library"
				if strings.TrimSpace(a.w.searchEd.Text()) != "" && !s.searchLoading && s.searchErr == "" {
					msg = "No results"
				}
				t := material.Body2(a.theme, msg)
				t.Color = a.cols.secondary
				return t.Layout(gtx)
			},
		)
	}
	return material.List(a.theme, &a.w.searchList).Layout(
		gtx,
		len(s.searchResults),
		func(gtx layout.Context, i int) layout.Dimensions {
			return a.layoutSearchResult(gtx, i, s.searchResults[i])
		},
	)
}

// layoutSearchResult renders one result row: title over its secondary
// line, then the explicit Play and Queue actions.
func (a *App) layoutSearchResult(gtx layout.Context, i int, tr navidrome.Track) layout.Dimensions {
	return layout.Flex{Alignment: layout.Middle}.Layout(
		gtx,
		layout.Flexed(
			1,
			func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(
					gtx,
					layout.Rigid(
						func(gtx layout.Context) layout.Dimensions {
							t := material.Body2(a.theme, tr.Title)
							t.Color = a.cols.primary
							t.MaxLines = 1
							t.Truncator = "…"
							return t.Layout(gtx)
						},
					),
					layout.Rigid(
						func(gtx layout.Context) layout.Dimensions {
							t := material.Caption(a.theme, searchResultSub(tr))
							t.Color = a.cols.secondary
							t.MaxLines = 1
							t.Truncator = "…"
							return t.Layout(gtx)
						},
					),
				)
			},
		),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				return a.iconButton(
					gtx,
					&a.w.searchPlayBtns[i],
					iconPlay,
					a.cols.accent,
					"Play this track, replacing the queue",
				)
			},
		),
		layout.Rigid(spacer(2)),
		layout.Rigid(
			func(gtx layout.Context) layout.Dimensions {
				return a.iconButton(
					gtx,
					&a.w.searchQueueBtns[i],
					iconPlus,
					a.cols.secondary,
					"Queue this track to play next",
				)
			},
		),
	)
}

// nowPlayingText renders the "Title — Artist" line for the transport bar.
func nowPlayingText(ps player.State) string {
	track := nowPlayingTrack(ps)
	if track == nil {
		return "Nothing playing"
	}
	return trackLine(track.Title, track.Artist)
}

// trackLine renders "Title — Artist", omitting the artist when empty.
func trackLine(title, artist string) string {
	if artist == "" {
		return title
	}
	return title + " — " + artist
}

// nowPlayingTrack is currentOrParkedTrack as a pointer, nil when the player
// holds nothing.
func nowPlayingTrack(ps player.State) *player.Track {
	if t, ok := currentOrParkedTrack(ps); ok {
		return &t
	}
	return nil
}

// hasProgramme reports whether the player holds a source queue or a
// play-next run.
func hasProgramme(ps player.State) bool {
	return len(ps.Queue) > 0 || len(ps.PlayNext) > 0
}

// canGoPrevious mirrors Player.Previous: an unstarted run has nothing behind it.
func canGoPrevious(ps player.State) bool {
	return len(ps.Queue) > 0 || ps.PlayNextActive || len(ps.PlayNextPlayed[ps.Index]) > 0
}

// volumePercent rounds a 0..100 volume for display.
func volumePercent(v float64) int {
	return min(max(int(math.Round(v)), 0), 100)
}
