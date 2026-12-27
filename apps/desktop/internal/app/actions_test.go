package app

import (
	"testing"

	"github.com/egoist/mygo/transfer"

	"amdl/apps/desktop/internal/mode"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/internal/updater"
)

func TestClipboardDataText(t *testing.T) {
	t.Parallel()
	const (
		albumURL = "https://music.apple.com/us/album/igor/1463409338"
		songURL  = "https://music.apple.com/us/song/earfquake/1463409339"
	)

	cases := []struct {
		name string
		data transfer.Data
		want string
	}{
		{
			name: "empty",
			data: transfer.Data{},
			want: "",
		},
		{
			name: "plain text only",
			data: transfer.TextData(albumURL),
			want: albumURL,
		},
		{
			name: "uri list only",
			data: transfer.New(transfer.NewItem(transfer.Bytes(transfer.URIList, []byte(albumURL+"\r\n")))),
			want: albumURL,
		},
		{
			name: "identical uri and text are deduplicated",
			data: transfer.New(transfer.NewItem(
				transfer.Bytes(transfer.URIList, []byte(albumURL)),
				transfer.Bytes(transfer.Text, []byte(" "+albumURL+" \n")),
			)),
			want: albumURL,
		},
		{
			name: "distinct uri and text are both kept",
			data: transfer.New(transfer.NewItem(
				transfer.Bytes(transfer.URIList, []byte(albumURL)),
				transfer.Bytes(transfer.Text, []byte(songURL)),
			)),
			want: albumURL + "\n" + songURL,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := clipboardDataText(tc.data); got != tc.want {
				t.Errorf("clipboardDataText() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestApplySettingsBlocksChannelSwitchWhileDownloadingOrReady(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := mode.DefaultSettings()
	s.Mode = mode.Remote
	s.RemoteURL = "http://127.0.0.1:18570"
	s.UpdateChannel = mode.UpdateChannelStable

	u := updater.New(func(fn func()) { fn() }, updater.Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.8.1" },
		GOOS:           "linux",
		GOARCH:         "amd64",
	})
	t.Cleanup(u.Close)
	u.ApplyPreferences(updaterPrefs(s))

	a := &App{
		dirs:     mode.Dirs{Data: dir},
		settings: s,
		view:     &appui.App{Settings: s},
		updater:  u,
	}

	// Downloading locks UpdateChannel so settings.json is not mutated to a mismatched channel.
	u.State = updater.PhaseDownloading
	next := s
	next.UpdateChannel = mode.UpdateChannelRC
	a.ApplySettings(next)
	if a.settings.UpdateChannel != mode.UpdateChannelStable || u.Channel() != updater.ChannelStable {
		t.Fatalf("downloading allowed channel switch: settings=%q updater=%q", a.settings.UpdateChannel, u.Channel())
	}

	// Ready to restart also locks UpdateChannel.
	u.State = updater.PhaseReadyToRestart
	a.ApplySettings(next)
	if a.settings.UpdateChannel != mode.UpdateChannelStable || u.Channel() != updater.ChannelStable {
		t.Fatalf("ready-to-restart allowed channel switch: settings=%q updater=%q", a.settings.UpdateChannel, u.Channel())
	}

	// Idle allows switching and persists update_channel.
	u.State = updater.PhaseIdle
	a.ApplySettings(next)
	if a.settings.UpdateChannel != mode.UpdateChannelRC || u.Channel() != updater.ChannelRC {
		t.Fatalf("idle failed to apply channel switch: settings=%q updater=%q", a.settings.UpdateChannel, u.Channel())
	}
	loaded, err := mode.LoadSettings(dir)
	if err != nil || loaded.UpdateChannel != mode.UpdateChannelRC {
		t.Fatalf("persisted channel = %q, err=%v", loaded.UpdateChannel, err)
	}
}
