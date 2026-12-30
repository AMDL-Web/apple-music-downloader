package app

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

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

func TestApplySettingsPersistsChannelSwitchAfterDownload(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dir := t.TempDir()
	s := mode.DefaultSettings()
	s.Mode = mode.Remote
	s.RemoteURL = "http://127.0.0.1:18570"
	s.UpdateChannel = mode.UpdateChannelStable

	posted := make(chan func(), 1)
	s.AutoCheckUpdates = false
	u := updater.New(func(fn func()) { posted <- fn }, updater.Deps{
		Probe: func(context.Context, string, updater.Channel) (*updater.Release, error) {
			return &updater.Release{Version: "2.8.2-rc.1"}, nil
		},
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.8.1" },
		GOOS:           "linux",
		GOARCH:         "amd64",
	})
	t.Cleanup(u.Close)
	u.ApplyPreferences(updaterPrefs(s))
	u.Start()

	a := &App{
		log:      slog.New(slog.DiscardHandler),
		dirs:     mode.Dirs{Data: dir},
		settings: s,
		view:     &appui.App{Settings: s},
		updater:  u,
	}

	// A second, unvalidated preference write cannot race a pending channel check.
	u.State = updater.PhaseReadyToRestart
	next := s
	next.UpdateChannel = mode.UpdateChannelRC
	probe := func() { u.SwitchChannel(updater.ChannelRC, func() { a.ApplySettings(next) }) }
	probe()
	a.ApplySettings(next)
	if a.settings.UpdateChannel != mode.UpdateChannelStable || u.Channel() != updater.ChannelStable {
		t.Fatalf("probe allowed unvalidated channel switch: settings=%q updater=%q", a.settings.UpdateChannel, u.Channel())
	}

	// A failed settings write must leave the old package ready.
	a.dirs.Data = filepath.Join(dir, "blocked")
	if err := os.WriteFile(a.dirs.Data, nil, 0600); err != nil {
		t.Fatal(err)
	}
	(<-posted)()
	if u.ChannelError == "" || u.State != updater.PhaseReadyToRestart || u.Channel() != updater.ChannelStable || a.view.Settings.UpdateChannel != mode.UpdateChannelStable {
		t.Fatal("save failure lost pending update")
	}
	a.dirs.Data = dir
	probe()
	(<-posted)()
	if a.settings.UpdateChannel != mode.UpdateChannelRC || u.Channel() != updater.ChannelRC || u.State != updater.PhaseAvailable {
		t.Fatalf("pending restart: settings=%q updater=%q state=%v", a.settings.UpdateChannel, u.Channel(), u.State)
	}
	loaded, err := mode.LoadSettings(dir)
	if err != nil || loaded.UpdateChannel != mode.UpdateChannelRC {
		t.Fatalf("persisted channel = %q, err=%v", loaded.UpdateChannel, err)
	}

	// Once idle, the normal channel switch still updates the saved preference.
	u.State = updater.PhaseIdle
	u.SwitchChannel(updater.ChannelStable, func() { a.ApplySettings(s) })
	(<-posted)()
	loaded, err = mode.LoadSettings(dir)
	if err != nil || loaded.UpdateChannel != mode.UpdateChannelStable || u.Channel() != updater.ChannelStable {
		t.Fatalf("idle: saved=%q updater=%q err=%v", loaded.UpdateChannel, u.Channel(), err)
	}
}
