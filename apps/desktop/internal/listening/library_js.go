package listening

import (
	"context"
	"errors"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/player/audio"

	"amdl/apps/desktop/internal/playerstate"
)

// A browser only has a remote library. Never link the local DB or a
// filesystem-backed account into the Wasm product.
type localLibrary struct{}

func (*Library) localSongCredits(_ context.Context, t Track) Track      { return t }
func (*Library) localSongMotion(context.Context, string, string) string { return "" }
func (*Library) localTrackStreams(context.Context, Track) ([]playerstate.TrackStream, error) {
	return nil, nil
}
func (*Library) localSongLyrics(context.Context, Track, string) ([]Line, error) { return nil, nil }
func (*Library) bindLocal(context.Context, context.CancelFunc, *boundSession, []string, *Start, Controls) (func(), error) {
	return nil, errors.New("library unavailable")
}

var ErrBackendChanged = errors.New("embedded backend changed or restarted")

func (*Library) BindingID() uint64               { return 0 }
func (*Library) ClearResolverCache(string) error { return nil }
func (*Library) ExportAccountFiles(uint64, string) (amcore.AccountFiles, error) {
	return amcore.AccountFiles{}, errors.ErrUnsupported
}
func (*Library) ImportAccountFiles(context.Context, uint64, amcore.AccountFiles, bool) (amcore.AccountInfo, error) {
	return amcore.AccountInfo{}, errors.ErrUnsupported
}
func (*Library) ImportWrapperDir(context.Context, uint64, string, bool) (amcore.WrapperImportResult, error) {
	return amcore.WrapperImportResult{}, errors.ErrUnsupported
}
func (*Library) ResetLockedAccount(context.Context, uint64, string) error {
	return errors.ErrUnsupported
}

func waitOutput(ctx context.Context) error { return audio.WaitBrowser(ctx) }
