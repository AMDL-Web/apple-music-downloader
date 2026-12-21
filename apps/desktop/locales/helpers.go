package locales

import (
	"strings"
	"time"

	"github.com/egoist/mygo/i18n"

	"amdl/internal/domain"
	"amdl/internal/format"
)

// Supported lists the app's shipped languages in picker order.
var Supported = []string{"en", "zh-Hans", "zh-Hant", "ja"}

// Current returns the active locale tag, defaulting to "en".
func Current() string {
	if loc := i18n.Locale(); loc != "" {
		return loc
	}
	return "en"
}

// IsCJK reports whether tag is a Chinese, Japanese, or Korean locale.
// An empty tag checks Current().
func IsCJK(tag string) bool {
	if tag == "" {
		tag = Current()
	}
	base, _, _ := strings.Cut(strings.ToLower(tag), "-")
	return base == "zh" || base == "ja" || base == "ko"
}

// isEnglish reports whether the active locale resolves to English (and is not
// a pseudo-locale like en-XA).
func isEnglish() bool {
	loc := Current()
	if i18n.IsPseudo(loc) {
		return false
	}
	base, _, _ := strings.Cut(strings.ToLower(loc), "-")
	return base == "en"
}

// FormatDateShort formats a local month and day (e.g. "2 Jan" in en, "1月2日" in CJK).
func FormatDateShort(t time.Time) string {
	if isEnglish() {
		return t.Local().Format("2 Jan")
	}
	return i18n.FormatDate(Current(), t.Local(), i18n.DateOptions{Skeleton: "MMMd"})
}

// FormatDateShortUS formats a month and day (e.g. "Jan 2" in en, "1月2日" in CJK).
func FormatDateShortUS(t time.Time) string {
	if isEnglish() {
		return t.Format("Jan 2")
	}
	return i18n.FormatDate(Current(), t, i18n.DateOptions{Skeleton: "MMMd"})
}

// FormatDateMedium formats a month, day, and year (e.g. "Jan 2, 2006" in en).
func FormatDateMedium(t time.Time) string {
	if isEnglish() {
		return t.Format("Jan 2, 2006")
	}
	return i18n.FormatDate(Current(), t, i18n.DateOptions{Skeleton: "yMMMd"})
}

// FormatDateTime formats a local date and 24-hour time (e.g. "2 Jan 2006 15:04" in en).
func FormatDateTime(t time.Time) string {
	if isEnglish() {
		return t.Local().Format("2 Jan 2006 15:04")
	}
	return i18n.FormatDate(Current(), t.Local(), i18n.DateOptions{
		Date:      i18n.MediumStyle,
		Time:      i18n.ShortStyle,
		HourCycle: 24,
	})
}

// FormatAgo writes how long ago t was, in the largest unit.
func FormatAgo(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return TimeJustNow()
	case d < time.Hour:
		return TimeMinutesAgo(int(d.Minutes()))
	case d < 24*time.Hour:
		return TimeHoursAgo(int(d.Hours()))
	}
	return FormatDateShort(t)
}

// FormatRemaining writes a localized estimate of time remaining.
func FormatRemaining(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d < time.Minute:
		return TimeRemainingSec(int(d.Seconds() + 0.5))
	case d < time.Hour:
		return TimeRemainingMin(int(d.Minutes() + 0.5))
	}
	return TimeRemainingHour(format.Number(d.Hours(), 1))
}

// FormatUptime writes a localized uptime duration in minutes, hours, or days.
func FormatUptime(sec int64) string {
	d := time.Duration(sec) * time.Second
	switch {
	case d < time.Hour:
		return TimeUptimeMin(int(d.Minutes()))
	case d < 48*time.Hour:
		return TimeUptimeHour(int(d.Hours()))
	}
	return TimeUptimeDay(int(d.Hours() / 24))
}

// CodecName returns the display name for a codec in download.quality_priority.
func CodecName(c string) string {
	switch strings.ToLower(c) {
	case "alac":
		return "ALAC"
	case "flac":
		return "FLAC"
	case "ec3":
		return "Atmos"
	case "ac3":
		return "AC-3"
	case "aac":
		return "AAC"
	case "aac-classic":
		return QualityAACClassic()
	case "he":
		return "HE-AAC"
	case "xhe":
		return "xHE-AAC"
	case "aac-binaural":
		return QualityAACBinaural()
	case "aac-downmix":
		return QualityAACDownmix()
	case "he-binaural":
		return FieldOptHEBinaural()
	case "he-downmix":
		return FieldOptHEDownmix()
	case "aac-lc":
		return "AAC-LC"
	}
	return c
}

// MediaKind localizes a canonical media or release kind (case-insensitive).
func MediaKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "album":
		return KindAlbum()
	case "single":
		return KindSingle()
	case "ep":
		return KindEP()
	case "live":
		return KindLive()
	case "compilation":
		return KindCompilation()
	case "playlist":
		return KindPlaylist()
	case "song":
		return KindSong()
	case "artist":
		return KindArtist()
	case "station":
		return KindStation()
	case "music-video":
		return LinkMusicVideo()
	}
	return kind
}

// CountByType formats n with the localized noun for a catalog resource type.
func CountByType(mediaType string, n int) string {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "album":
		return CountAlbums(n)
	case "song":
		return CountSongs(n)
	case "playlist":
		return CountPlaylists(n)
	case "artist":
		return CountArtists(n)
	case "station":
		return CountStations(n)
	case "music-video":
		return CountMusicVideos(n)
	default:
		return CountLinks(n)
	}
}

// ArtistSectionLabel returns the localized label for an artist discography shelf.
func ArtistSectionLabel(include, fallback string) string {
	switch include {
	case domain.ArtistIncludeAll, "":
		return ArtistShelfAll()
	case domain.ArtistIncludeAlbums:
		return ArtistShelfAlbums()
	case domain.ArtistIncludeSingles:
		return ArtistShelfSingles()
	case domain.ArtistIncludeLive:
		return ArtistShelfLive()
	case domain.ArtistIncludeCompilations:
		return ArtistShelfCompilations()
	case domain.ArtistIncludeAppearsOn:
		return ArtistShelfAppearsOn()
	case domain.ArtistIncludeMusicVideos:
		return FieldGroupMusicVideos()
	}
	if fallback != "" {
		return fallback
	}
	return domain.ArtistSectionLabel(include)
}

// WaitStateLabel returns the compact status-column label for an active track's
// slow/timeout WaitNotice code (fits inside trackStateWidth without clipping).
func WaitStateLabel(code domain.WaitCode) string {
	switch code {
	case domain.WaitCoverWait:
		return TrackStateWaitCover()
	case domain.WaitCoverTimeout:
		return TrackStateWaitCoverSlow()
	case domain.WaitLyricsWait:
		return TrackStateWaitLyrics()
	case domain.WaitCDNSlow:
		return TrackStateWaitCDNSlow()
	case domain.WaitCDNStalled:
		return TrackStateWaitCDNStalled()
	case domain.WaitKeySlow:
		return TrackStateWaitKey()
	case domain.WaitManifestSlow:
		return TrackStateWaitManifest()
	case domain.WaitCatalogSlow:
		return TrackStateWaitCatalog()
	case domain.WaitDecryptSlow:
		return TrackStateWaitDecrypt()
	case domain.WaitDiskSlow:
		return TrackStateWaitDisk()
	default:
		return TrackStateWorking()
	}
}

// WaitReasonText returns the single-line localized explanation with elapsed
// seconds for an active WaitNotice.
func WaitReasonText(code domain.WaitCode, sec int) string {
	if sec < 1 {
		sec = 1
	}
	switch code {
	case domain.WaitCoverWait:
		return TrackWaitCover(sec)
	case domain.WaitCoverTimeout:
		return TrackWaitCoverTimeout(sec)
	case domain.WaitLyricsWait:
		return TrackWaitLyrics(sec)
	case domain.WaitCDNSlow:
		return TrackWaitCDNSlow(sec)
	case domain.WaitCDNStalled:
		return TrackWaitCDNStalled(sec)
	case domain.WaitKeySlow:
		return TrackWaitKey(sec)
	case domain.WaitManifestSlow:
		return TrackWaitManifest(sec)
	case domain.WaitCatalogSlow:
		return TrackWaitCatalog(sec)
	case domain.WaitDecryptSlow:
		return TrackWaitDecrypt(sec)
	case domain.WaitDiskSlow:
		return TrackWaitDisk(sec)
	default:
		return TrackWaitCover(sec)
	}
}
