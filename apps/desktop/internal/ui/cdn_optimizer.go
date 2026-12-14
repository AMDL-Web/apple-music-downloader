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
	return len(al) > 0 && slices.Equal(al, bl)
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
	if n.PoP != "" {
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
		return 0.12
	case "probing":
		if snap.Total <= 0 {
			return 0.22
		}
		return 0.12 + 0.26*min(1, float32(snap.Done)/float32(snap.Total))
	case "benchmarking":
		if snap.Total <= 0 {
			return 0.50
		}
		return 0.38 + 0.60*min(1, float32(snap.Done)/float32(snap.Total))
	default:
		return 1
	}
}

func mediaCDNSpeedInk(speed float64) style.Color {
	switch {
	case speed >= 25:
		return adaptiveInk.OK
	case speed >= 10:
		return adaptiveInk.Fg
	default:
		return adaptiveInk.Warn
	}
}

// mediaCDNOptimizerDrawer renders the in-place edge discovery, live benchmark,
// and recommended pool picker directly beneath the download.media_cdn_ip field.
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
			note             string
			errMsg           string
			presetCount      int
			nodeCount        int
			curVal           string
			isOff            bool
		}
		ui.Column().Key("media-cdn-optimizer").Style(
			style.Padding(12, 14),
			style.Gap(10),
			style.Radius(radiusInner),
			style.Background(adaptiveInk.Raise2),
			style.BorderWidth(1),
			style.BorderColor(adaptiveInk.Line),
			a.revealMotion(),
		).Children(func() {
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
					note:             snap.Note,
					errMsg:           errMsg,
					presetCount:      len(snap.Presets),
					nodeCount:        len(snap.Nodes),
					curVal:           a.currentMediaCDNValue(),
					isOff:            off(),
				}
			}, func(dk drawerKey) {
				snap := a.Store.Config.MediaCDNOptimize.Snapshot

				// Header row: fixed single-line height across all states.
				ui.Row().Style(style.Height(28), style.Gap(10), style.Align(style.Center)).Children(func() {
					statusText := ""
					statusColor := adaptiveInk.Muted
					statusWeight := 500
					switch {
					case dk.running:
						switch dk.phase {
						case "probing":
							statusText = locales.CdnOptPhaseProbing(dk.done, dk.total)
						case "benchmarking":
							if dk.currentIP != "" {
								statusText = locales.CdnOptPhaseBenchmarking(dk.done, dk.total, dk.currentIP)
							} else {
								statusText = locales.CdnOptPhaseProbing(dk.done, dk.total)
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

					ui.Text(statusText).Style(
						style.FontSize(12.5),
						style.FontWeight(statusWeight),
						style.TextColor(statusColor),
						style.SingleLine(true),
						style.Ellipsis("…"),
						style.Grow(1),
						style.MinWidth(0),
					)

					if dk.running {
						if dk.total > 0 {
							mono(fmt.Sprintf("%d / %d", dk.done, dk.total), 11.5).Style(style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
						}
					} else {
						if dk.curVal != "" && !dk.isOff {
							button(buttonGhost, locales.CdnOptUseSystemDNS(), nil).Style(style.Height(26)).OnClick(func() {
								a.applyMediaCDNValue("")
							})
						}
						buttonOff(buttonPlain, locales.CdnOptRetest(), nil, dk.isOff).Style(style.Height(26)).OnClick(func() {
							a.Store.StartMediaCDNOptimize(a.currentMediaCDNValue())
							a.Sync()
						})
					}
				})

				// Hairline progress bar while active.
				if dk.running {
					pct := mediaCDNProgressRatio(snap) * 100
					ui.Box().Style(style.Width(style.Fill), style.Height(3), style.Radius(radiusFull), style.Background(adaptiveInk.Line)).Children(func() {
						ui.Box().Style(style.Width(style.Percent(pct)), style.Height(3), style.Radius(radiusFull), style.Background(adaptiveInk.Accent))
					})
				}

				// Section 1: Recommended multi-IP pools.
				if !dk.running && len(snap.Presets) > 0 {
					ui.Column().Style(style.Gap(0)).Children(func() {
						ui.Text(locales.CdnOptPresetsTitle()).Style(
							style.FontSize(11),
							style.FontWeight(600),
							style.TextColor(adaptiveInk.Faint),
							style.Padding(0, 0, 6, 0),
						)
						for i, p := range snap.Presets {
							preset := p
							if i > 0 {
								ui.Box().Style(style.Height(1), style.Background(adaptiveInk.Line))
							}
							title, desc := mediaCDNPresetCopy(preset.ID)
							applied := mediaCDNValuesEqual(dk.curVal, preset.Value)
							ui.Row().Key(preset.ID).Style(style.Padding(8, 0), style.Gap(12), style.Align(style.Center)).Children(func() {
								ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
									ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
										ui.Text(title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(adaptiveInk.Fg), style.NoShrink(true))
										if preset.Recommended {
											ui.Text(locales.CdnOptRecommendedTag()).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(adaptiveInk.Accent), style.NoShrink(true))
										}
										ui.Box().Style(style.Grow(1))
										if preset.PeakMBps > 0 {
											metrics := locales.CdnOptPresetMetrics(fmt.Sprintf("%.1f", preset.PeakMBps), int(preset.BestMS))
											mono(metrics, 11.5).Style(style.TextColor(adaptiveInk.OK), style.NoShrink(true))
										} else if preset.BestMS > 0 {
											mono(strconv.FormatInt(preset.BestMS, 10)+" ms", 11.5).Style(style.TextColor(adaptiveInk.Muted), style.NoShrink(true))
										}
									})
									ui.Text(desc).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.4))
									mono(preset.Value, 11.5).Style(style.TextColor(adaptiveInk.Faint), style.SingleLine(true), style.Ellipsis("…"))
								})
								btnKind := buttonPlain
								if preset.Recommended && !applied {
									btnKind = buttonPrimary
								}
								verb := locales.CdnOptApply()
								if applied {
									verb = locales.CdnOptApplied()
								}
								buttonRooms(btnKind, verb, nil, dk.isOff || applied, locales.CdnOptApply(), locales.CdnOptApplied()).Style(style.Height(28)).OnClick(func() {
									if !applied && !dk.isOff {
										a.applyMediaCDNValue(preset.Value)
									}
								})
							})
						}
					})
				}

				// Section 2: Measured individual edges (live during benchmark & interactive after).
				if len(snap.Nodes) > 0 {
					activeIPs := parseMediaCDNIPList(dk.curVal)
					maxSpeed := 0.0
					for _, n := range snap.Nodes {
						if n.SpeedMBps > maxSpeed {
							maxSpeed = n.SpeedMBps
						}
					}
					if !dk.running && len(snap.Presets) > 0 {
						ui.Box().Style(style.Height(1), style.Background(adaptiveInk.Line))
					}
					ui.Column().Style(style.Gap(2)).Children(func() {
						ui.Text(locales.CdnOptNodesTitle(len(snap.Nodes))).Style(
							style.FontSize(11),
							style.FontWeight(600),
							style.TextColor(adaptiveInk.Faint),
							style.Padding(0, 0, 4, 0),
						)
						for _, node := range snap.Nodes {
							n := node
							selected := slices.Contains(activeIPs, n.IP)
							row := ui.ButtonBase().Key(n.IP).Label(n.IP).Disabled(dk.isOff).Style(
								style.Width(style.Fill),
								style.Height(26),
								style.Padding(0, 6),
								style.Gap(10),
								style.Radius(6),
								style.Align(style.Center),
								style.Cursor(style.CursorPointer),
								style.Hover(style.Background(adaptiveInk.Line.Alpha(0.35))),
							)
							if selected {
								row.Style(style.Background(adaptiveInk.Accent.Alpha(0.10)))
							}
							row.OnClick(func() {
								if !dk.isOff {
									a.applyMediaCDNValue(toggleMediaCDNIP(a.currentMediaCDNValue(), n.IP))
								}
							})
							row.Children(func() {
								// Fixed 14px check slot for zero horizontal shift.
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
									style.Width(52),
									style.TextAlign(style.End),
									style.TextColor(adaptiveInk.Muted),
									style.NoShrink(true),
								)
								if n.SpeedMBps > 0 {
									spColor := mediaCDNSpeedInk(n.SpeedMBps)
									mono(fmt.Sprintf("%.1f MB/s", n.SpeedMBps), 11.5).Style(
										style.Width(74),
										style.TextAlign(style.End),
										style.FontWeight(600),
										style.TextColor(spColor),
										style.NoShrink(true),
									)
									fillPct := float32(0)
									if maxSpeed > 0 {
										fillPct = max(6, min(100, float32(n.SpeedMBps/maxSpeed)*100))
									}
									ui.Box().Style(style.Width(54), style.Height(4), style.Radius(radiusFull), style.Background(adaptiveInk.Line), style.NoShrink(true)).Children(func() {
										ui.Box().Style(style.Width(style.Percent(fillPct)), style.Height(4), style.Radius(radiusFull), style.Background(spColor))
									})
								} else {
									mono("—", 11.5).Style(
										style.Width(74),
										style.TextAlign(style.End),
										style.TextColor(adaptiveInk.Faint),
										style.NoShrink(true),
									)
									ui.Box().Style(style.Width(54), style.NoShrink(true))
								}
							})
						}
					})
				}
			})
		})
	})
}
