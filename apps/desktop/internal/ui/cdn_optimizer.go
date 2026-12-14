package ui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/config"
)

const mediaCDNConfigKey = "download.media_cdn_ip"

func (a *App) currentMediaCDNValue() string {
	if draft, edited := a.set.edit.text[mediaCDNConfigKey]; edited {
		return strings.TrimSpace(draft)
	}
	return strings.TrimSpace(valueText(a.configVal(mediaCDNConfigKey)))
}

func (a *App) applyMediaCDNValue(val string) {
	delete(a.set.edit.text, mediaCDNConfigKey)
	delete(a.set.edit.errs, mediaCDNConfigKey)
	a.Store.Config.ForgetRefusal(mediaCDNConfigKey)
	a.Store.Config.ClearProbe(mediaCDNConfigKey)
	a.Store.SetConfig(mediaCDNConfigKey, val)
	a.Sync()
}

func parseMediaCDNIPList(raw string) []string {
	addrs, err := config.ParseMediaCDNIPs(strings.TrimSpace(raw))
	if err != nil || len(addrs) == 0 {
		return nil
	}
	out := make([]string, len(addrs))
	for i, addr := range addrs {
		out[i] = addr.String()
	}
	return out
}

func toggleMediaCDNIP(currentRaw, ip string) string {
	ips := parseMediaCDNIPList(currentRaw)
	if idx := slices.Index(ips, ip); idx >= 0 {
		ips = slices.Delete(ips, idx, idx+1)
		return strings.Join(ips, ", ")
	}
	if len(ips) >= config.MaxMediaCDNIPs {
		return strings.Join(ips, ", ")
	}
	ips = append(ips, ip)
	return strings.Join(ips, ", ")
}

func mediaCDNValuesEqual(aVal, bVal string) bool {
	al := parseMediaCDNIPList(aVal)
	bl := parseMediaCDNIPList(bVal)
	if len(al) == 0 || len(al) != len(bl) {
		return false
	}
	ac := slices.Clone(al)
	bc := slices.Clone(bl)
	slices.Sort(ac)
	slices.Sort(bc)
	return slices.Equal(ac, bc)
}

func mediaCDNProviderLabel(n client.MediaCDNNodeResult) string {
	var base string
	switch n.Provider {
	case "apple":
		base = locales.CdnOptClassApple()
	case "isp_cache":
		base = locales.CdnOptClassISPCache()
	case "akamai":
		base = locales.CdnOptClassAkamai()
	case "alibaba":
		base = locales.CdnOptClassAlibaba()
	case "kingsoft":
		base = locales.CdnOptClassKingsoft()
	default:
		if n.Class == "domestic_cdn" {
			base = locales.CdnOptClassDomestic()
		} else {
			base = locales.CdnOptClassGlobal()
		}
	}
	var parts []string
	parts = append(parts, base)
	if n.PoP != "" && !strings.HasSuffix(n.PoP, "-3p-pfe") {
		parts = append(parts, n.PoP)
	} else if n.Region != "" && n.Region != "local" {
		parts = append(parts, n.Region)
	}
	return strings.Join(parts, " · ")
}

func mediaCDNPresetCopy(id string) (title, desc string) {
	switch id {
	case "fast":
		return locales.CdnOptPresetFastTitle(), locales.CdnOptPresetFastDesc()
	case "stable":
		return locales.CdnOptPresetStableTitle(), locales.CdnOptPresetStableDesc()
	default:
		return locales.CdnOptPresetBalancedTitle(), locales.CdnOptPresetBalancedDesc()
	}
}

func mediaCDNProgressRatio(snap client.MediaCDNOptimizeSnapshot) float32 {
	switch snap.Phase {
	case "discovering", "":
		return 0.10
	case "probing":
		if snap.Total <= 0 {
			return 0.20
		}
		return 0.10 + 0.20*min(1, float32(snap.Done)/float32(snap.Total))
	case "benchmarking":
		if snap.Total <= 0 {
			return 0.50
		}
		return 0.30 + 0.42*min(1, float32(snap.Done)/float32(snap.Total))
	case "benchmarking_cold":
		if snap.Total <= 0 {
			return 0.85
		}
		return 0.72 + 0.26*min(1, float32(snap.Done)/float32(snap.Total))
	default:
		return 1
	}
}

func mediaCDNSpeedInk(speed float64) style.Color {
	switch {
	case speed >= 15:
		return adaptiveInk.OK
	case speed >= 9:
		return adaptiveInk.Fg
	default:
		return adaptiveInk.Warn
	}
}

func mediaCDNColdInk(speed float64) style.Color {
	switch {
	case speed >= 10:
		return adaptiveInk.OK
	case speed >= 6:
		return adaptiveInk.Fg
	default:
		return adaptiveInk.Warn
	}
}

// mediaCDNOptimizerDrawer renders the flush in-place edge discovery, live
// hot+cold benchmark, horizontal recommended pool cards, and collapsible
// measured-edge table directly beneath the download.media_cdn_ip field.
func (a *App) mediaCDNOptimizerDrawer(off func() bool) {
	openFn := func() bool {
		_ = a.sig.revSettingsForm.Get()
		return a.set.cdnOptOpen
	}
	ui.Show(openFn, func() {
		type drawerKey struct {
			running          bool
			state            string
			phase            string
			done             int
			total            int
			currentIP        string
			discovered       int
			benchmarked      int
			throughputTested bool
			coldTested       bool
			hotTrack         string
			coldTrack        string
			note             string
			errMsg           string
			presetCount      int
			nodeCount        int
			nodesOpen        bool
			curVal           string
			isOff            bool
		}
		// Flush inside the Settings card: hairline divider on top, zero nested
		// bordered outer box so inner cards share concentric radiusControl (8px).
		ui.Column().Key("media-cdn-optimizer").Style(
			style.Padding(4, 0, 2, 0),
			style.Gap(12),
			a.revealMotion(),
		).Children(func() {
			ui.Box().Style(style.Height(1), style.Background(adaptiveInk.Line))
			ui.DynamicOn(func() drawerKey {
				_ = a.sig.revConfig.Get()
				_ = a.sig.revSettingsForm.Get()
				m := &a.Store.Config.MediaCDNOptimize
				snap := m.Snapshot
				errMsg := m.Err
				if errMsg == "" {
					errMsg = snap.Error
				}
				return drawerKey{
					running:          m.Running(),
					state:            snap.State,
					phase:            snap.Phase,
					done:             snap.Done,
					total:            snap.Total,
					currentIP:        snap.CurrentIP,
					discovered:       snap.Discovered,
					benchmarked:      snap.Benchmarked,
					throughputTested: snap.ThroughputTested,
					coldTested:       snap.ColdTested,
					hotTrack:         snap.HotTrack,
					coldTrack:        snap.ColdTrack,
					note:             snap.Note,
					errMsg:           errMsg,
					presetCount:      len(snap.Presets),
					nodeCount:        len(snap.Nodes),
					nodesOpen:        a.set.cdnOptNodesOpen,
					curVal:           a.currentMediaCDNValue(),
					isOff:            off(),
				}
			}, func(dk drawerKey) {
				snap := a.Store.Config.MediaCDNOptimize.Snapshot

				// Tier 1: Status & actions toolbar (fixed 28px height).
				ui.Row().Style(style.Height(28), style.Gap(10), style.Align(style.Center)).Children(func() {
					statusText := ""
					statusColor := adaptiveInk.Muted
					statusWeight := 500
					switch {
					case dk.running:
						switch dk.phase {
						case "probing":
							statusText = locales.CdnOptPhaseProbing()
						case "benchmarking":
							if dk.currentIP != "" {
								statusText = locales.CdnOptPhaseBenchmarking(dk.currentIP)
							} else {
								statusText = locales.CdnOptPhaseProbing()
							}
						case "benchmarking_cold":
							if dk.currentIP != "" {
								statusText = locales.CdnOptPhaseBenchmarkingCold(dk.currentIP)
							} else {
								statusText = locales.CdnOptPhaseProbing()
							}
						default:
							statusText = locales.CdnOptPhaseDiscovering()
						}
					case dk.errMsg != "":
						statusText = dk.errMsg
						statusColor = adaptiveInk.Bad
					case dk.state == "cancelled":
						statusText = locales.CdnOptCancelled()
					case dk.state == "completed":
						statusColor = adaptiveInk.Fg
						statusWeight = 600
						if dk.throughputTested {
							statusText = locales.CdnOptSummary(dk.benchmarked, dk.discovered)
						} else {
							statusText = locales.CdnOptSummaryRTTOnly(dk.benchmarked)
						}
					default:
						statusText = locales.CdnOptPhaseDiscovering()
					}

					statusEl := ui.Text(statusText).Style(
						style.FontSize(12.5),
						style.FontWeight(statusWeight),
						style.TextColor(statusColor),
						style.SingleLine(true),
						style.Ellipsis("…"),
						style.Grow(1),
						style.MinWidth(0),
					)
					if tip := mediaCDNProbeTooltip(dk.hotTrack, dk.coldTrack); tip != "" {
						statusEl.Tooltip(tip)
					}

					if dk.running {
						if dk.total > 0 {
							mono(fmt.Sprintf("%d / %d", dk.done, dk.total), 11.5).Style(style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
						}
					} else {
						if dk.curVal != "" && !dk.isOff {
							button(buttonGhost, locales.CdnOptUseSystemDNS(), nil).Style(style.Height(28)).OnClick(func() {
								a.applyMediaCDNValue("")
							})
						}
						buttonOff(buttonPlain, locales.CdnOptRetest(), nil, dk.isOff).Style(style.Height(28)).OnClick(func() {
							a.Store.StartMediaCDNOptimize(a.currentMediaCDNValue())
							a.Sync()
						})
					}
				})

				// Hairline progress track while active.
				if dk.running {
					pct := mediaCDNProgressRatio(snap) * 100
					ui.Box().Style(style.Width(style.Fill), style.Height(3), style.Radius(radiusFull), style.Background(adaptiveInk.Track)).Children(func() {
						ui.Box().Style(style.Width(style.Percent(pct)), style.Height(3), style.Radius(radiusFull), style.Background(adaptiveInk.Accent))
					})
				}

				// Tier 2: Recommended pool cards side-by-side (concentric radiusControl = 8px).
				if !dk.running && len(snap.Presets) > 0 {
					cols := min(3, max(1, len(snap.Presets)))
					ui.Box().Style(
						style.Columns(style.Repeat(cols, style.Fr(1))),
						style.Gap(10),
					).Children(func() {
						for _, p := range snap.Presets {
							preset := p
							title, desc := mediaCDNPresetCopy(preset.ID)
							applied := mediaCDNValuesEqual(dk.curVal, preset.Value)
							cardBg := adaptiveInk.Raise2
							cardBorder := adaptiveInk.Line
							if applied {
								cardBg = adaptiveInk.Accent.Alpha(0.08)
								cardBorder = adaptiveInk.Accent.Alpha(0.45)
							}
							ui.Column().Key(preset.ID).Style(
								style.Padding(12, 14),
								style.Gap(8),
								style.Radius(radiusControl),
								style.Background(cardBg),
								style.BorderWidth(1),
								style.BorderColor(cardBorder),
								style.MinWidth(0),
							).Children(func() {
								// Card row 1: Title + Recommended tag + Apply/Applied CTA.
								ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
									ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Children(func() {
										ui.Text(title).Style(style.FontSize(13), style.FontWeight(650), style.TextColor(adaptiveInk.Fg), style.SingleLine(true), style.Ellipsis("…"))
										if preset.Recommended {
											ui.Text(locales.CdnOptRecommendedTag()).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(adaptiveInk.Accent), style.NoShrink(true))
										}
									})
									btnKind := buttonPlain
									if preset.Recommended && !applied {
										btnKind = buttonPrimary
									}
									verb := locales.CdnOptApply()
									if applied {
										verb = locales.CdnOptApplied()
									}
									buttonRooms(btnKind, verb, nil, dk.isOff || applied, locales.CdnOptApply(), locales.CdnOptApplied()).Style(style.Height(26)).OnClick(func() {
										if !applied && !dk.isOff {
											a.applyMediaCDNValue(preset.Value)
										}
									})
								})

								// Card row 2: Hero metrics (Hot / Cold / RTT).
								ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
									if preset.PeakMBps > 0 {
										ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
											ui.Text(locales.CdnOptMetricHot()).Style(style.FontSize(11), style.TextColor(adaptiveInk.Faint))
											mono(fmt.Sprintf("%.1f", preset.PeakMBps), 15).Style(style.FontWeight(650), style.TextColor(mediaCDNSpeedInk(preset.PeakMBps)))
											mono("MB/s", 10.5).Style(style.TextColor(adaptiveInk.Faint))
										})
									}
									if preset.ColdMBps > 0 {
										ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
											ui.Text(locales.CdnOptMetricCold()).Style(style.FontSize(11), style.TextColor(adaptiveInk.Faint))
											mono(fmt.Sprintf("%.1f", preset.ColdMBps), 13.5).Style(style.FontWeight(600), style.TextColor(mediaCDNColdInk(preset.ColdMBps)))
											mono("MB/s", 10.5).Style(style.TextColor(adaptiveInk.Faint))
										})
									}
									ui.Box().Style(style.Grow(1))
									if preset.BestMS > 0 {
										mono(strconv.FormatInt(preset.BestMS, 10)+" ms", 11.5).Style(style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
									}
								})

								// Card row 3: Ultra-concise 1-line rationale.
								ui.Text(desc).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))

								// Card row 4: Hairline + monospace IP list.
								ui.Box().Style(style.Height(1), style.Background(adaptiveInk.Line))
								mono(preset.Value, 11).Style(style.TextColor(adaptiveInk.Faint), style.SingleLine(true), style.Ellipsis("…")).Tooltip(preset.Value)
							})
						}
					})
				}

				// Tier 3: Measured individual edges — auto-expanded while running,
				// cleanly collapsible disclosure once completed.
				if len(snap.Nodes) > 0 {
					showTable := dk.running || dk.nodesOpen
					if !dk.running {
						toggle := ui.ButtonBase().Key("cdn-nodes-toggle").Label(locales.CdnOptNodesToggle(len(snap.Nodes))).Style(
							style.Width(style.Fill),
							style.Height(26),
							style.Gap(6),
							style.Align(style.Center),
							style.Cursor(style.CursorPointer),
						).OnClick(func() {
							a.set.cdnOptNodesOpen = !a.set.cdnOptNodesOpen
							a.Sync()
						})
						toggle.Children(func() {
							ui.Icon(pick(showTable, icChevronUp, icChevron)).Style(style.FontSize(13), style.TextColor(adaptiveInk.Muted), style.NoShrink(true))
							ui.Text(locales.CdnOptNodesToggle(len(snap.Nodes))).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(adaptiveInk.Muted), style.NoShrink(true))
							ui.Box().Style(style.Grow(1))
							if showTable {
								ui.Text(locales.CdnOptNodesHint()).Style(style.FontSize(11), style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
							}
						})
					}

					if showTable {
						activeIPs := parseMediaCDNIPList(dk.curVal)
						maxSpeed := 0.0
						for _, n := range snap.Nodes {
							if n.SpeedMBps > maxSpeed {
								maxSpeed = n.SpeedMBps
							}
						}
						// Concentric radiusControl (8px) container with 4px inner padding so
						// row highlights use concentric radiusInner (4px = 8 - 4).
						ui.Column().Style(
							style.Padding(4),
							style.Gap(2),
							style.Radius(radiusControl),
							style.Background(adaptiveInk.Fg.Alpha(0.035)),
							style.BorderWidth(1),
							style.BorderColor(adaptiveInk.Line),
						).Children(func() {
							// Explicit column headers so RTT, Hot cache, and Cold origin read clearly.
							ui.Row().Style(style.Height(22), style.Padding(0, 6), style.Gap(10), style.Align(style.Center)).Children(func() {
								ui.Box().Style(style.Width(14), style.NoShrink(true))
								ui.Text(locales.CdnOptColIP()).Style(style.Width(122), style.FontSize(10.5), style.FontWeight(600), style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
								ui.Text(locales.CdnOptColRoute()).Style(style.Grow(1), style.MinWidth(0), style.FontSize(10.5), style.FontWeight(600), style.TextColor(adaptiveInk.Faint))
								ui.Text(locales.CdnOptColRTT()).Style(style.Width(48), style.TextAlign(style.End), style.FontSize(10.5), style.FontWeight(600), style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
								ui.Text(locales.CdnOptColHot()).Style(style.Width(104), style.TextAlign(style.End), style.FontSize(10.5), style.FontWeight(600), style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
								if dk.coldTested || dk.phase == "benchmarking_cold" {
									ui.Text(locales.CdnOptColCold()).Style(style.Width(72), style.TextAlign(style.End), style.FontSize(10.5), style.FontWeight(600), style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
								}
								ui.Box().Style(style.Width(48), style.NoShrink(true))
							})
							ui.Box().Style(style.Height(1), style.Background(adaptiveInk.Line), style.Margin(0, 4, 2, 4))

							for _, node := range snap.Nodes {
								n := node
								selected := slices.Contains(activeIPs, n.IP)
								row := ui.ButtonBase().Key(n.IP).Label(n.IP).Disabled(dk.isOff).Style(
									style.Width(style.Fill),
									style.Height(28),
									style.Padding(0, 6),
									style.Gap(10),
									style.Radius(radiusInner),
									style.Align(style.Center),
									style.Cursor(style.CursorPointer),
									style.Hover(style.Background(adaptiveInk.Track)),
								)
								if selected {
									row.Style(style.Background(adaptiveInk.AccentSoft))
								}
								row.OnClick(func() {
									if !dk.isOff {
										a.applyMediaCDNValue(toggleMediaCDNIP(a.currentMediaCDNValue(), n.IP))
									}
								})
								row.Children(func() {
									ui.Box().Style(style.Width(14), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
										if selected {
											ui.Icon(icCheck).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Accent))
										}
									})
									mono(n.IP, 11.5).Style(style.Width(122), style.TextColor(adaptiveInk.Fg), style.NoShrink(true))
									ui.Text(mediaCDNProviderLabel(n)).Style(
										style.FontSize(11.5),
										style.TextColor(adaptiveInk.Muted),
										style.SingleLine(true),
										style.Ellipsis("…"),
										style.Grow(1),
										style.MinWidth(0),
									)
									mono(strconv.FormatInt(n.LatencyMS, 10)+" ms", 11.5).Style(
										style.Width(48),
										style.TextAlign(style.End),
										style.TextColor(adaptiveInk.Muted),
										style.NoShrink(true),
									)
									// Hot cache column: throughput + compact HIT/MISS label.
									ui.Row().Style(style.Width(104), style.Gap(5), style.Justify(style.End), style.Align(style.Center), style.NoShrink(true)).Children(func() {
										if n.HotCache != "" {
											cColor := adaptiveInk.Faint
											if n.HotCache == "miss" {
												cColor = adaptiveInk.Warn
											}
											mono(strings.ToUpper(n.HotCache), 9.5).Style(style.FontWeight(600), style.TextColor(cColor), style.NoShrink(true))
										}
										if n.SpeedMBps > 0 {
											mono(fmt.Sprintf("%.1f MB/s", n.SpeedMBps), 11.5).Style(
												style.FontWeight(600),
												style.TextColor(mediaCDNSpeedInk(n.SpeedMBps)),
												style.NoShrink(true),
											)
										} else {
											mono("—", 11.5).Style(style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
										}
									})
									// Cold origin column (shown when cold benchmarking ran/is running).
									if dk.coldTested || dk.phase == "benchmarking_cold" {
										if n.ColdMBps > 0 {
											mono(fmt.Sprintf("%.1f MB/s", n.ColdMBps), 11.5).Style(
												style.Width(72),
												style.TextAlign(style.End),
												style.FontWeight(600),
												style.TextColor(mediaCDNColdInk(n.ColdMBps)),
												style.NoShrink(true),
											)
										} else {
											mono("—", 11.5).Style(
												style.Width(72),
												style.TextAlign(style.End),
												style.TextColor(adaptiveInk.Faint),
												style.NoShrink(true),
											)
										}
									}
									// Proportional speed bar.
									if n.SpeedMBps > 0 {
										spColor := mediaCDNSpeedInk(n.SpeedMBps)
										fillPct := float32(0)
										if maxSpeed > 0 {
											fillPct = max(8, min(100, float32(n.SpeedMBps/maxSpeed)*100))
										}
										ui.Box().Style(style.Width(48), style.Height(4), style.Radius(radiusFull), style.Background(adaptiveInk.Track), style.NoShrink(true)).Children(func() {
											ui.Box().Style(style.Width(style.Percent(fillPct)), style.Height(4), style.Radius(radiusFull), style.Background(spColor))
										})
									} else {
										ui.Box().Style(style.Width(48), style.NoShrink(true))
									}
								})
							}
						})
					}
				}
			})
		})
	})
}

func mediaCDNProbeTooltip(hotTrack, coldTrack string) string {
	var parts []string
	if hotTrack != "" {
		parts = append(parts, locales.CdnOptMetricHot()+": "+hotTrack)
	}
	if coldTrack != "" {
		parts = append(parts, locales.CdnOptMetricCold()+": "+coldTrack)
	}
	return strings.Join(parts, "  ·  ")
}
