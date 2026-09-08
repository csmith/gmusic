package ui

import (
	"image"
	"image/color"
	"math"

	"gioui.org/layout"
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
	if a.showForm() {
		return a.layoutForm(gtx)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Flexed(1, a.layoutMain),
		layout.Rigid(a.layoutTransport),
	)
}

func (a *App) layoutMain(gtx layout.Context) layout.Dimensions {
	return layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
		layout.Rigid(a.layoutSidebar),
		layout.Flexed(1, a.layoutTracks),
	)
}

// backgroundFill is the Expanded child of a Stack that paints col behind the
// stacked content. It fills exactly the content's rectangle — paint.Fill
// alone would cover the whole enclosing clip and overpaint anything laid out
// earlier in the frame — and reports the content's size, not the available
// size: Stack folds Expanded children into its own reported dimensions, so a
// fill returning Constraints.Max would make a Rigid slot (the transport bar)
// swallow all remaining space and starve the Flexed siblings to zero.
func backgroundFill(gtx layout.Context, col color.NRGBA) layout.Dimensions {
	sz := gtx.Constraints.Constrain(image.Pt(gtx.Constraints.Max.X, gtx.Constraints.Min.Y))
	defer clip.Rect{Max: sz}.Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, col)
	return layout.Dimensions{Size: sz}
}

// ---------------------------------------------------------------------------
// Connection form
// ---------------------------------------------------------------------------

func (a *App) layoutForm(gtx layout.Context) layout.Dimensions {
	gtx.Constraints.Min = gtx.Constraints.Max
	return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		w := gtx.Dp(400)
		gtx.Constraints.Min.X = w
		gtx.Constraints.Max.X = w
		return a.layoutFormBody(gtx)
	})
}

func (a *App) layoutFormBody(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	inset := layout.UniformInset(unit.Dp(4))
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			t := material.H6(a.theme, "Connect to Navidrome")
			t.Color = a.cols.primary
			return inset.Layout(gtx, t.Layout)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			t := material.Body2(a.theme, "Sign in to browse and play your playlists. Credentials are kept in a private config file after the first successful connection.")
			t.Color = a.cols.secondary
			return inset.Layout(gtx, t.Layout)
		}),
		layout.Rigid(spacer(16)),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return a.labeledEditor(gtx, &a.w.urlEd, "Server URL", "https://music.example.com")
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return a.labeledEditor(gtx, &a.w.userEd, "Username", "username")
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return a.labeledEditor(gtx, &a.w.passEd, "Password", "password")
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if s.formErr == "" {
				return layout.Dimensions{}
			}
			t := material.Body2(a.theme, s.formErr)
			t.Color = a.cols.danger
			t.MaxLines = 3
			return layout.UniformInset(unit.Dp(6)).Layout(gtx, t.Layout)
		}),
		layout.Rigid(spacer(8)),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if s.connecting {
						gtx = gtx.Disabled()
					}
					btn := material.Button(a.theme, &a.w.connectBtn, "Connect")
					btn.Background = a.cols.accent
					btn.Color = a.cols.background
					return btn.Layout(gtx)
				}),
				layout.Rigid(spacer(8)),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					// Cancel only exists when the form is settings open over a
					// live session — including while a reconnect is pending —
					// so a failed attempt never strands the user away from
					// the working browser.
					if !s.settingsOpen {
						return layout.Dimensions{}
					}
					btn := material.Button(a.theme, &a.w.cancelBtn, "Cancel")
					btn.Background = color.NRGBA{}
					btn.Color = a.cols.secondary
					return btn.Layout(gtx)
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if !s.connecting {
						return layout.Dimensions{}
					}
					return layout.Inset{Left: unit.Dp(12)}.Layout(gtx, material.Loader(a.theme).Layout)
				}),
			)
		}),
	)
}

// labeledEditor is a caption, a bordered single-line editor, and some air.
func (a *App) labeledEditor(gtx layout.Context, ed *widget.Editor, label, hint string) layout.Dimensions {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			t := material.Caption(a.theme, label)
			t.Color = a.cols.secondary
			return layout.UniformInset(unit.Dp(4)).Layout(gtx, t.Layout)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return widget.Border{
				Color:        a.cols.divider,
				Width:        unit.Dp(1),
				CornerRadius: unit.Dp(4),
			}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.UniformInset(unit.Dp(8)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					e := material.Editor(a.theme, ed, hint)
					e.Color = a.cols.primary
					return e.Layout(gtx)
				})
			})
		}),
	)
}

// ---------------------------------------------------------------------------
// Sidebar
// ---------------------------------------------------------------------------

func (a *App) layoutSidebar(gtx layout.Context) layout.Dimensions {
	w := gtx.Dp(sidebarWidthDp)
	gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
	return layout.Stack{Alignment: layout.NW}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			return backgroundFill(gtx, a.cols.surface)
		}),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(a.layoutSidebarHeader),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if a.snap.playlistsErr == "" {
						return layout.Dimensions{}
					}
					return layout.UniformInset(unit.Dp(8)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						t := material.Caption(a.theme, a.snap.playlistsErr)
						t.Color = a.cols.danger
						t.MaxLines = 2
						return t.Layout(gtx)
					})
				}),
				layout.Flexed(1, a.layoutPlaylistList),
				layout.Rigid(a.layoutSidebarFooter),
			)
		}),
		layout.Stacked(a.sidebarDivider),
	)
}

// sidebarDivider draws the vertical rule between the sidebar and the table.
func (a *App) sidebarDivider(gtx layout.Context) layout.Dimensions {
	defer clip.Rect{Max: image.Pt(gtx.Dp(1), gtx.Constraints.Max.Y)}.Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, a.cols.divider)
	return layout.Dimensions{Size: image.Pt(gtx.Dp(1), gtx.Constraints.Max.Y)}
}

func (a *App) layoutSidebarHeader(gtx layout.Context) layout.Dimensions {
	return layout.Inset{Top: unit.Dp(10), Bottom: unit.Dp(4), Left: unit.Dp(14), Right: unit.Dp(8)}.Layout(gtx,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					t := material.Body2(a.theme, "Playlists")
					t.Color = a.cols.secondary
					return t.Layout(gtx)
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if a.snap.playlistsLoading {
						return material.Loader(a.theme).Layout(gtx)
					}
					return a.iconButton(gtx, &a.w.refreshBtn, iconRefresh, a.cols.secondary, "Refresh playlists")
				}),
			)
		})
}

func (a *App) layoutPlaylistList(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	if len(s.playlists) == 0 {
		if s.playlistsLoading {
			return layout.Center.Layout(gtx, material.Loader(a.theme).Layout)
		}
		return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			t := material.Caption(a.theme, "No playlists")
			t.Color = a.cols.secondary
			return t.Layout(gtx)
		})
	}
	return material.List(a.theme, &a.w.plList).Layout(gtx, len(s.playlists), func(gtx layout.Context, i int) layout.Dimensions {
		return a.layoutPlaylistRow(gtx, i, s.playlists[i])
	})
}

func (a *App) layoutPlaylistRow(gtx layout.Context, i int, pl navidrome.Playlist) layout.Dimensions {
	cl := &a.w.plRows[i]
	selected := a.snap.selected == i
	bg := color.NRGBA{}
	switch {
	case selected:
		bg = a.cols.selectedBg
	case cl.Hovered():
		bg = a.cols.hoverBg
	}
	return cl.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return fillRow(gtx, bg, func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Top: unit.Dp(7), Bottom: unit.Dp(7), Left: unit.Dp(14), Right: unit.Dp(14)}.Layout(gtx,
				func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							t := material.Body1(a.theme, pl.Name)
							t.Color = a.cols.primary
							t.MaxLines = 1
							t.Truncator = "…"
							return t.Layout(gtx)
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							t := material.Caption(a.theme, playlistSummary(pl.SongCount, pl.Duration))
							t.Color = a.cols.secondary
							return t.Layout(gtx)
						}),
					)
				})
		})
	})
}

func (a *App) layoutSidebarFooter(gtx layout.Context) layout.Dimensions {
	return layout.Inset{Top: unit.Dp(4), Bottom: unit.Dp(8), Left: unit.Dp(8), Right: unit.Dp(8)}.Layout(gtx,
		func(gtx layout.Context) layout.Dimensions {
			btn := material.Button(a.theme, &a.w.settingsBtn, "Server…")
			btn.Background = color.NRGBA{}
			btn.Color = a.cols.secondary
			btn.TextSize = a.theme.TextSize * 13.0 / 16.0
			return btn.Layout(gtx)
		})
}

// ---------------------------------------------------------------------------
// Track table
// ---------------------------------------------------------------------------

func (a *App) layoutTracks(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(a.layoutTracksHeader),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if s.tracksErr == "" {
				return layout.Dimensions{}
			}
			return layout.Inset{Top: unit.Dp(4), Bottom: unit.Dp(4), Left: unit.Dp(16)}.Layout(gtx,
				func(gtx layout.Context) layout.Dimensions {
					t := material.Caption(a.theme, s.tracksErr)
					t.Color = a.cols.danger
					t.MaxLines = 2
					return t.Layout(gtx)
				})
		}),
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
	return layout.Inset{Top: unit.Dp(12), Bottom: unit.Dp(8), Left: unit.Dp(16), Right: unit.Dp(16)}.Layout(gtx,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							t := material.H6(a.theme, title)
							t.Color = a.cols.primary
							t.MaxLines = 1
							t.Truncator = "…"
							return t.Layout(gtx)
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							if len(s.tracks) == 0 {
								return layout.Dimensions{}
							}
							t := material.Caption(a.theme, playlistSummary(len(s.tracks), sumDurations(s.tracks)))
							t.Color = a.cols.secondary
							return t.Layout(gtx)
						}),
					)
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if s.tracksLoading {
						return layout.Inset{Right: unit.Dp(10)}.Layout(gtx, material.Loader(a.theme).Layout)
					}
					return layout.Dimensions{}
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if len(s.tracks) == 0 || s.resolving {
						gtx = gtx.Disabled()
					}
					btn := material.Button(a.theme, &a.w.playBtn, "Play")
					btn.Background = a.cols.accent
					btn.Color = a.cols.background
					return btn.Layout(gtx)
				}),
			)
		})
}

// hDivider is a full-width horizontal rule.
func (a *App) hDivider(gtx layout.Context) layout.Dimensions {
	h := gtx.Dp(1)
	defer clip.Rect{Max: image.Pt(gtx.Constraints.Max.X, h)}.Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, a.cols.divider)
	return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, h)}
}

// tableColumns lays out the four shared columns of header and rows so the
// two always align: they receive the same width constraints.
func tableColumns(gtx layout.Context, title, artist, album, duration layout.Widget) layout.Dimensions {
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Flexed(0.32, title),
		layout.Flexed(0.26, artist),
		layout.Flexed(0.26, album),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			w := gtx.Dp(72)
			gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
			return duration(gtx)
		}),
	)
}

func (a *App) layoutTableHeader(gtx layout.Context) layout.Dimensions {
	return tableColumns(gtx,
		a.headerCell("Title"),
		a.headerCell("Artist"),
		a.headerCell("Album"),
		func(gtx layout.Context) layout.Dimensions {
			t := material.Caption(a.theme, "Time")
			t.Color = a.cols.secondary
			t.Alignment = text.End
			t.MaxLines = 1
			return layout.UniformInset(unit.Dp(6)).Layout(gtx, t.Layout)
		},
	)
}

func (a *App) headerCell(s string) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		t := material.Caption(a.theme, s)
		t.Color = a.cols.secondary
		t.MaxLines = 1
		return layout.UniformInset(unit.Dp(6)).Layout(gtx, t.Layout)
	}
}

func (a *App) layoutTableRows(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	if len(s.tracks) == 0 {
		return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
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
		})
	}
	return material.List(a.theme, &a.w.trackList).Layout(gtx, len(s.tracks), a.layoutTrackRow)
}

func (a *App) layoutTrackRow(gtx layout.Context, i int) layout.Dimensions {
	s := &a.snap
	tr := s.tracks[i]
	cl := &a.w.trackRows[i]
	bg := color.NRGBA{}
	switch {
	case nowPlayingID(s.ps) == tr.ID:
		bg = a.cols.playingBg
	case cl.Hovered():
		bg = a.cols.hoverBg
	}
	return cl.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return fillRow(gtx, bg, func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(6), Left: unit.Dp(16), Right: unit.Dp(16)}.Layout(gtx,
				func(gtx layout.Context) layout.Dimensions {
					return tableColumns(gtx,
						a.tableCell(tr.Title, a.cols.primary),
						a.tableCell(tr.Artist, a.cols.secondary),
						a.tableCell(tr.Album, a.cols.secondary),
						func(gtx layout.Context) layout.Dimensions {
							t := material.Caption(a.theme, formatDuration(tr.Duration))
							t.Color = a.cols.secondary
							t.Alignment = text.End
							return t.Layout(gtx)
						},
					)
				})
		})
	})
}

func (a *App) tableCell(s string, col color.NRGBA) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		t := material.Body2(a.theme, s)
		t.Color = col
		t.MaxLines = 1
		t.Truncator = "…"
		return t.Layout(gtx)
	}
}

// ---------------------------------------------------------------------------
// Transport bar
// ---------------------------------------------------------------------------

func (a *App) layoutTransport(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	return layout.Stack{Alignment: layout.NW}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			return backgroundFill(gtx, a.cols.surface)
		}),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(10), Left: unit.Dp(12), Right: unit.Dp(16)}.Layout(gtx,
				func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									if !s.playerReady || len(s.ps.Queue) == 0 {
										gtx = gtx.Disabled()
									}
									return a.iconButton(gtx, &a.w.prevBtn, iconPrev, a.cols.primary, "Previous track")
								}),
								layout.Rigid(spacer(2)),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									if !s.playerReady || len(s.ps.Queue) == 0 {
										gtx = gtx.Disabled()
									}
									kind := iconPlay
									if s.ps.Playing && !s.ps.Paused {
										kind = iconPause
									}
									return a.iconButton(gtx, &a.w.pauseBtn, kind, a.cols.accent, "Play or pause")
								}),
								layout.Rigid(spacer(2)),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									if !s.playerReady || len(s.ps.Queue) == 0 {
										gtx = gtx.Disabled()
									}
									return a.iconButton(gtx, &a.w.nextBtn, iconNext, a.cols.primary, "Next track")
								}),
							)
						}),
						layout.Rigid(spacer(14)),
						layout.Flexed(1, a.layoutTransportInfo),
						layout.Rigid(spacer(14)),
						layout.Rigid(a.layoutVolume),
					)
				})
		}),
	)
}

// layoutTransportInfo shows the current track, the position, or — taking
// precedence — whatever went wrong, so failures are always readable.
func (a *App) layoutTransportInfo(gtx layout.Context) layout.Dimensions {
	s := &a.snap
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if msg := s.transportErr(); msg != "" {
				t := material.Caption(a.theme, msg)
				t.Color = a.cols.danger
				t.MaxLines = 1
				t.Truncator = "…"
				return t.Layout(gtx)
			}
			return layout.Flex{}.Layout(gtx,
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					t := material.Body2(a.theme, nowPlayingText(s.ps))
					t.Color = a.cols.primary
					t.MaxLines = 1
					t.Truncator = "…"
					return t.Layout(gtx)
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if len(s.ps.Queue) == 0 {
						return layout.Dimensions{}
					}
					t := material.Caption(a.theme,
						formatDuration(int(s.ps.Position))+" / "+formatDuration(int(s.ps.Duration)))
					t.Color = a.cols.secondary
					return layout.Inset{Left: unit.Dp(12)}.Layout(gtx, t.Layout)
				}),
			)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if len(s.ps.Queue) == 0 {
				return layout.Dimensions{}
			}
			return layout.Inset{Top: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				bar := material.ProgressBar(a.theme, progressRatio(s.ps))
				bar.Color = a.cols.accent
				return bar.Layout(gtx)
			})
		}),
	)
}

func (a *App) layoutVolume(gtx layout.Context) layout.Dimensions {
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			t := material.Caption(a.theme, "Vol")
			t.Color = a.cols.secondary
			return layout.Inset{Right: unit.Dp(6)}.Layout(gtx, t.Layout)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			w, h := gtx.Dp(150), gtx.Dp(26)
			gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
			gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = h, h
			slider := material.Slider(a.theme, &a.w.volume)
			slider.Color = a.cols.accent
			return slider.Layout(gtx)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			w := gtx.Dp(38)
			gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
			t := material.Caption(a.theme, itoa(volumePercent(a.snap.creds.Volume))+"%")
			t.Color = a.cols.secondary
			t.Alignment = text.End
			return t.Layout(gtx)
		}),
	)
}

// ---------------------------------------------------------------------------
// Small shared pieces
// ---------------------------------------------------------------------------

// iconButton is a square hover-highlighted button around a vector icon.
func (a *App) iconButton(gtx layout.Context, cl *widget.Clickable, kind iconKind, col color.NRGBA, description string) layout.Dimensions {
	size := gtx.Dp(iconButtonSizeDp)
	gtx.Constraints.Min.X, gtx.Constraints.Max.X = size, size
	gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = size, size
	return cl.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		bg := color.NRGBA{}
		if cl.Hovered() {
			bg = a.cols.hoverBg
		}
		defer clip.UniformRRect(image.Rectangle{Max: gtx.Constraints.Min}, gtx.Dp(6)).Push(gtx.Ops).Pop()
		paint.Fill(gtx.Ops, bg)
		if !gtx.Enabled() {
			col = a.cols.secondary
		}
		return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return paintIcon(gtx, col, unit.Dp(iconSizeDp), kind)
		})
	})
}

// fillRow paints bg across the full available width behind a row widget.
func fillRow(gtx layout.Context, bg color.NRGBA, w layout.Widget) layout.Dimensions {
	return layout.Stack{Alignment: layout.NW}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			return backgroundFill(gtx, bg)
		}),
		layout.Stacked(w),
	)
}

func spacer(dp unit.Dp) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		w := gtx.Dp(dp)
		return layout.Dimensions{Size: image.Pt(w, w)}
	}
}

// nowPlayingText renders the "Title — Artist" line for the transport bar.
func nowPlayingText(ps player.State) string {
	track := nowPlayingTrack(ps)
	if track == nil {
		return "Nothing playing"
	}
	if track.Artist == "" {
		return track.Title
	}
	return track.Title + " — " + track.Artist
}

// nowPlayingTrack returns the queue entry the player is positioned on.
func nowPlayingTrack(ps player.State) *player.Track {
	if ps.Index < 0 || ps.Index >= len(ps.Queue) {
		return nil
	}
	return &ps.Queue[ps.Index]
}

// volumePercent rounds a 0..100 volume for display.
func volumePercent(v float64) int {
	p := int(math.Round(v))
	if p < 0 {
		p = 0
	}
	if p > 100 {
		p = 100
	}
	return p
}
