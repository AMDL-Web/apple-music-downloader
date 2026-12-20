package media

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/jobs"
	"amdl/internal/limits"
	"amdl/internal/outputrule"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

// Downloader runs the per-track pipeline for the job manager. One instance is
// shared by every job; each job works on a withConfig clone bound to its
// effective config.
type Downloader struct {
	// store is the live runtime config; every ProcessJob/ValidateRequest call
	// reads a fresh snapshot from it. cfg is the effective config the current
	// operation runs under (snapshot plus the job's overrides — see
	// withConfig); it doubles as the fallback when store is nil in unit tests
	// that build a Downloader literal around a fixed config.
	store *config.Store
	cfg   config.Config
	// tokens picks the media-user-token for playlists, stations and the
	// in-process playback requests; nil has none.
	tokens *usertoken.Provider
	// storefront is the storefront a job-scoped clone reads in: the token
	// of the account that serves it is used (usertoken.Provider.TokenFor).
	// Empty uses the default account's.
	storefront string
	catalog    Catalog
	// playback sends lyrics, WebPlayback and license requests to Apple
	// itself when there is a media-user-token (see playbackClient); nil
	// leaves all of them to the wrapper.
	playback playbackClient
	wrapper  Wrapper
	http     *http.Client
	routes   *mediaRoutes
	mp4      *MP4Processor
	covers   *coverCache
	logger   *slog.Logger
	// These limiters are created once by NewDownloader and deliberately remain
	// shared by every shallow withConfig clone, so limits apply across jobs.
	downloadLimit    *limits.Semaphore
	decryptLimit     *limits.Semaphore
	liveDecryptLimit *limits.Semaphore
	inFlightLimit    *limits.Semaphore
	commitLimit      *limits.Semaphore
	motionCoverLimit *limits.Semaphore
	disk             *diskPressure
	segmentPool      *segmentPool
	requestGate      *limits.RequestGate
	coverGate        *limits.RequestGate
	// disableStreamOverlap forces serial download-then-decrypt (used by parity
	// tests; production defaults to overlapped live decryption).
	disableStreamOverlap bool
	// lowPressure caps speculative track lookahead to 1 for shared or
	// rate-limited hosted deployments.
	lowPressure bool
	// lyricsTokens remembers recently validated media-user-tokens across jobs
	// so genuine lyrics 404s avoid falling back to the native engine twice.
	lyricsTokens *lyricsTokenState
	// simulatedOutputs is shared like the limiters above: what one simulated
	// job committed counts as on disk for every later job.
	simulatedOutputs *outputSet
	// rules holds the live processing-rule manager shared across jobs;
	// activeRules is the immutable snapshot pinned once per job in withConfig.
	rules           *outputrule.Manager
	activeRules     *outputrule.Pipeline
	albumDirChecker AlbumDirChecker
	albumDirClaims  *albumDirRegistry

	// Per-job suppression for standalone cover paths that were already handled
	// (written, unavailable, or exhausted). The state has its own mutex because
	// different cover paths are allowed to proceed concurrently.
	standaloneCoverState *standaloneCoverState
	// Per-job ReplayGain track collector populated during album runs when
	// download.replaygain == "album".
	albumRG *albumReplayGainCollector

	// background tracks work a job starts but does not wait for (the
	// motion-artwork backfill and detached standalone covers). A pointer, so
	// every withConfig clone adds to the one Wait drains.
	background *sync.WaitGroup
	// standaloneCoverGrace overrides the 2s grace window before an audio run
	// detaches slow standalone cover writes into background (tests only).
	standaloneCoverGrace time.Duration
	// standaloneCoverBackground overrides the 30s timeout applied after a
	// standalone cover write detaches into background (tests only).
	standaloneCoverBackground time.Duration
	// slowStage overrides default slow-step WaitNotice thresholds (tests only).
	slowStage slowStageThresholds
}

// Catalog is the Apple Music catalog a Downloader reads metadata and
// artwork from; *applemusic.CatalogClient is the production one.
type Catalog interface {
	SongMetadata(context.Context, string, string) (applemusic.Song, error)
	SongsByISRC(context.Context, string, string) ([]applemusic.Song, error)
	Album(context.Context, string, string) (applemusic.Collection, error)
	Playlist(context.Context, string, string, string) (applemusic.Collection, error)
	StationTracks(context.Context, string, string, string) (applemusic.Collection, error)
	ArtistAlbums(context.Context, string, string) (applemusic.ArtistAlbums, error)
	ArtistDiscography(context.Context, string, string) (applemusic.ArtistDiscography, error)
	Artist(context.Context, string, string) (applemusic.Artist, error)
	FetchCover(context.Context, []string, string, string) ([]byte, error)
	MotionArtworkViaWebToken(context.Context, string, string) (applemusic.MotionArtwork, error)
	PlaylistMotionArtworkViaWebToken(context.Context, string, string) (applemusic.MotionArtwork, error)
}

// Wrapper is the native Apple Music engine interface a Downloader asks for
// manifests, lyrics, keys and decryption; *wrapper.Client is the production one.
type Wrapper interface {
	Status(context.Context) (wrapper.Status, error)
	M3U8(context.Context, string) (string, error)
	InvalidateM3U8(context.Context, string)
	Lyrics(context.Context, string, wrapper.LyricsRequestOptions) (string, error)
	Key(context.Context, string, string) (wrapper.SampleDecrypter, error)
	InvalidateKey(string)
	PrefetchKeys(context.Context, string, []string) error
	PrepareKeys(context.Context, string, []string) error
}

// NewDownloader builds the process-wide Downloader. It creates the shared media
// pools from the current config; changing their sizes needs a restart.
func NewDownloader(store *config.Store, tokens *usertoken.Provider, catalog *applemusic.CatalogClient, wrapperClient *wrapper.Client, logger *slog.Logger) *Downloader {
	return NewDownloaderFrom(store, tokens, catalog, wrapperClient, logger)
}

// maxParallelCrossFSCommits bounds concurrent cross-filesystem file copies
// from temp_dir to downloads_dir so spinning-disk/NAS volumes see sequential
// writes instead of N-way seek thrashing.
const maxParallelCrossFSCommits = 3

// maxParallelMotionCoverDownloads bounds concurrent animated-cover MP4 fetches
// independently of audio downloadLimit so slow or detached background motion
// covers never consume audio transfer slots.
const maxParallelMotionCoverDownloads = 2

// NewDownloaderFrom is NewDownloader over any Catalog and Wrapper, so tests
// can run the real pipeline against fakes. A catalog that also answers
// Apple's playback requests (as *applemusic.CatalogClient does) serves the
// in-process lyrics/WebPlayback/license path, and one with a RequestGate
// shares it with the media requests.
func NewDownloaderFrom(store *config.Store, tokens *usertoken.Provider, catalog Catalog, wrapperClient Wrapper, logger *slog.Logger) *Downloader {
	cfg := store.Get()
	cdnIP := func() string { return store.Get().Download.MediaCDNIP }
	d := &Downloader{
		store: store, cfg: cfg, tokens: tokens, catalog: catalog, wrapper: wrapperClient,
		http: newHTTPClientFor(cfg.Download.MaxParallelDownloads, cdnIP), mp4: newMP4Processor(cfg),
		covers: newCoverCache(catalog), logger: logger,
		downloadLimit:    limits.NewSemaphore(cfg.Download.MaxParallelDownloads),
		decryptLimit:     limits.NewSemaphore(config.MaxParallelDecrypts),
		liveDecryptLimit: limits.NewSemaphore(liveDecryptSlotsForTempDir(config.MaxParallelDecrypts, cfg.Download.TempDir)),
		inFlightLimit:    limits.NewSemaphore(cfg.Download.MaxParallelDownloads + config.MaxParallelDecrypts),
		commitLimit:      limits.NewSemaphore(maxParallelCrossFSCommits),
		motionCoverLimit: limits.NewSemaphore(maxParallelMotionCoverDownloads),
		segmentPool:      newSegmentPool(cfg.Download.MaxParallelDownloads),
		lyricsTokens:     newLyricsTokenState(),
		simulatedOutputs: newOutputSet(),
		albumDirClaims:   newAlbumDirRegistry(),
		background:       &sync.WaitGroup{},
	}
	d.disk = newDiskPressure(d.downloadLimit, d.inFlightLimit)
	if playback, ok := catalog.(playbackClient); ok {
		d.playback = playback
	}
	if gated, ok := catalog.(interface{ RequestGate() *limits.RequestGate }); ok {
		d.requestGate = gated.RequestGate()
	}
	if gated, ok := catalog.(interface{ CoverRequestGate() *limits.RequestGate }); ok {
		d.coverGate = gated.CoverRequestGate()
	}
	return d
}

// SetHTTPClient replaces the HTTP client used for media and manifest requests.
// Intended for tests that inject an in-memory transport or disable keep-alives
// inside a testing/synctest bubble. Call before starting jobs.
func (d *Downloader) SetHTTPClient(client *http.Client) {
	if client != nil {
		d.http = client
		d.routes = nil
	}
}

// Wait blocks until the background work jobs started has finished, or ctx is
// done. Call it after the job manager has stopped, so no job starts more.
func (d *Downloader) Wait(ctx context.Context) error {
	if d.segmentPool != nil && d.segmentPool.bandwidth != nil {
		d.segmentPool.bandwidth.close()
	}
	done := make(chan struct{})
	go func() {
		d.background.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for background downloader work: %w", ctx.Err())
	}
}

// baseConfig returns the current runtime config, falling back to the fixed
// cfg field for test Downloaders constructed without a store.
func (d *Downloader) baseConfig() config.Config {
	if d.store != nil {
		return d.store.Get()
	}
	return d.cfg
}

// withConfig returns a shallow copy of d bound to cfg, so one operation's
// effective config (runtime snapshot plus per-job overrides) never leaks into
// other jobs running concurrently on the shared Downloader. The MP4 processor
// is rebuilt because it captures config (temp dir, embed_cover) itself.
func (d *Downloader) withConfig(cfg config.Config) *Downloader {
	clone := *d
	clone.cfg = cfg
	clone.activeRules = d.currentRules()
	clone.mp4 = newMP4ProcessorWithRules(cfg, clone.activeRules)
	clone.standaloneCoverState = nil
	clone.albumRG = nil
	return &clone
}

// SetLowPressure enables conservative single-track download lookahead for
// shared or rate-limited hosted deployments. Call before starting jobs.
func (d *Downloader) SetLowPressure(on bool) {
	d.lowPressure = on
}

// trackLookaheadLimit bounds how many track goroutines one job runs at once so
// large playlists do not spawn hundreds of goroutines pinning covers and
// queuing metadata requests far ahead of the download/decrypt pools.
func (d *Downloader) trackLookaheadLimit() int {
	if d.lowPressure {
		return max(d.cfg.Download.MaxParallelDownloads, 1)
	}
	return max(d.cfg.Download.MaxParallelDownloads+config.MaxParallelDecrypts+4, 8)
}

// ValidateRequest implements jobs.Processor: it parses url and checks that the
// wrapper serves its storefront (skipped in simulate mode).
func (d *Downloader) ValidateRequest(ctx context.Context, url string) (jobs.ValidationResult, error) {
	return d.withConfig(d.baseConfig()).validateRequest(ctx, url)
}

func (d *Downloader) validateRequest(ctx context.Context, url string) (jobs.ValidationResult, error) {
	if parsedISRC, isISRC, err := applemusic.ParseISRC(url); isISRC {
		return d.validateISRCRequest(ctx, parsedISRC, err)
	}
	parsed, err := applemusic.ParseWithAlbumTrackMode(url, d.cfg.Catalog.AlbumTrackURLMode)
	if err != nil {
		if strings.Contains(err.Error(), "album_track_url_mode") {
			return jobs.ValidationResult{}, &jobs.RequestError{Code: "invalid_configuration", Message: err.Error(), Cause: err}
		}
		return jobs.ValidationResult{}, &jobs.RequestError{Code: "invalid_url", Message: err.Error(), Cause: err}
	}
	if parsed.Type == applemusic.TypeVideo {
		message := fmt.Sprintf("%s download is not implemented", parsed.Type)
		return jobs.ValidationResult{}, &jobs.RequestError{Code: "unsupported_input", Message: message}
	}
	if storefront, which, ok := d.requestStorefront(ctx, parsed.Type, parsed.Storefront); ok {
		if err := d.validateStorefront(ctx, storefront, which); err != nil {
			return jobs.ValidationResult{}, err
		}
	}
	result := jobs.ValidationResult{Type: string(parsed.Type), Storefront: parsed.Storefront, ID: parsed.ID}
	if parsed.Type == applemusic.TypeSong && parsed.TrackID != "" {
		// An album-track link names the song's album: read it in album mode.
		if album, err := applemusic.ParseWithAlbumTrackMode(url, "album"); err == nil {
			result.AlbumID = album.ID
		}
	}
	return result, nil
}

func (d *Downloader) validateISRCRequest(ctx context.Context, parsed applemusic.ParsedISRC, parseErr error) (jobs.ValidationResult, error) {
	if parseErr != nil {
		return jobs.ValidationResult{}, &jobs.RequestError{Code: "invalid_url", Message: parseErr.Error(), Cause: parseErr}
	}
	var storefront, readSF string
	if parsed.Storefront != "" {
		storefront = parsed.Storefront
		readSF = parsed.Storefront
		if sf, which, ok := d.requestStorefront(ctx, applemusic.TypeSong, parsed.Storefront); ok {
			if err := d.validateStorefront(ctx, sf, which); err != nil {
				return jobs.ValidationResult{}, err
			}
			readSF = sf
		}
	} else {
		sf, err := d.AccountStorefront(ctx)
		if err != nil {
			return jobs.ValidationResult{}, &jobs.RequestError{Code: "invalid_configuration", Message: err.Error(), Cause: err}
		}
		if !d.cfg.Simulate.Enabled {
			if err := d.validateStorefront(ctx, sf, "the account storefront"); err != nil {
				return jobs.ValidationResult{}, err
			}
		}
		storefront, readSF = sf, sf
	}
	songs, err := d.catalog.SongsByISRC(ctx, readSF, parsed.ISRC)
	if err != nil {
		if applemusic.IsNotFound(err) {
			return jobs.ValidationResult{}, &jobs.RequestError{Code: domain.SubmitCodeCatalogNotFound, Message: err.Error(), Cause: err}
		}
		return jobs.ValidationResult{}, err
	}
	if len(songs) == 0 {
		nf := applemusic.ErrISRCNotFound(readSF, parsed.ISRC)
		return jobs.ValidationResult{}, &jobs.RequestError{Code: domain.SubmitCodeCatalogNotFound, Message: nf.Error(), Cause: nf}
	}
	song := songs[0]
	return jobs.ValidationResult{
		Type:       string(applemusic.TypeSong),
		Storefront: storefront,
		ID:         song.ID,
		AlbumID:    song.AlbumID,
	}, nil
}

// requestStorefront is the storefront a submitted link's run reads in: for
// a record the link's when an account serves it (the record is pinned to
// it), else the default account's; the link's for a station, which plays in
// it. An unreadable account storefront skips the check; the run reads it
// again and fails there.
func (d *Downloader) requestStorefront(ctx context.Context, typ applemusic.URLType, linkStorefront string) (string, string, bool) {
	if typ == applemusic.TypeStation {
		return linkStorefront, "the link's storefront", true
	}
	if d.cfg.Simulate.Enabled {
		return "", "", false
	}
	if d.tokens.Serves(linkStorefront) {
		return strings.ToLower(linkStorefront), "the link's storefront", true
	}
	account, err := d.AccountStorefront(ctx)
	if err != nil {
		return "", "", false
	}
	return account, "the account storefront", true
}

// validateStorefront checks that the native engine has an account serving
// storefront, which a run reads in; which names it in the error. A mismatch is
// decryptor_unavailable naming both.
// signedOut is the Apple ID (else the id) of an account of storefront that
// the wrapper lists but no longer serves, its Apple session gone; such an
// instance reports no region, so the account's own is the one discovery
// stored (internal/accounts#Service.List says the same).
func (d *Downloader) signedOut(status wrapper.Status, storefront string) (string, bool) {
	for _, a := range d.tokens.Accounts() {
		if !a.Active || !strings.EqualFold(a.Region, storefront) {
			continue
		}
		for _, in := range status.Instances {
			if in.ID == a.ID && !in.Ready && in.Region == "" {
				return cmp.Or(in.Name, in.ID), true
			}
		}
	}
	return "", false
}

func (d *Downloader) validateStorefront(ctx context.Context, storefront, which string) error {
	if d.cfg.Simulate.Enabled {
		// Test mode never decrypts, so it must not depend on a running
		// wrapper or its supported-storefront list.
		return nil
	}
	// A healthy local match is authoritative. Keep the full probe for
	// diagnostics, unknown regions and remote-only accounts.
	if local, ok := d.wrapper.(interface{ HasReadyLocalAccount(string) bool }); ok && storefront != "" && local.HasReadyLocalAccount(storefront) {
		return nil
	}
	status, err := d.wrapper.Status(ctx)
	if err != nil {
		message := fmt.Sprintf("cannot reach the Apple Music engine: %v", err)
		return &jobs.RequestError{Code: "decryptor_unavailable", Message: message, Cause: err}
	}
	if len(status.Regions) == 0 && (!status.Ready || !status.LoggedIn) {
		return &jobs.RequestError{Code: "decryptor_unavailable", Message: "the Apple Music engine is not ready"}
	}
	for _, region := range status.Regions {
		if strings.EqualFold(region, storefront) {
			if !status.Ready || !status.LoggedIn {
				return &jobs.RequestError{Code: "decryptor_unavailable", Message: "the Apple Music engine is not ready"}
			}
			return nil
		}
	}
	message := fmt.Sprintf("%s %q is not served by any signed-in Apple Music account (available: %s)", which, storefront, strings.Join(status.Regions, ", "))
	if name, ok := d.signedOut(status, storefront); ok {
		message = fmt.Sprintf("%s %q is the region of account %s, whose Apple session expired; log it in again (available: %s)",
			which, storefront, name, strings.Join(status.Regions, ", "))
	}
	return &jobs.RequestError{
		Code: "decryptor_unavailable", Message: message, Storefront: storefront,
		SupportedStorefronts: append([]string(nil), status.Regions...),
	}
}

func (d *Downloader) diskSnapshot() (disk diskStats) {
	if p := d.diskController(); p != nil {
		return p.snapshot()
	}
	disk.Downloads, disk.Minimum = d.downloadLimit.Limit(), d.downloadLimit.Limit()
	return disk
}

// DownloadWindow keeps the scheduler's hot path independent of Range sampling.
func (d *Downloader) DownloadWindow() int {
	return d.diskSnapshot().Downloads
}

// Pressure contains only process-wide counters and limits, never track data.
type Pressure struct {
	Disk      diskStats      `json:"disk"`
	Bandwidth bandwidthStats `json:"bandwidth"`
}

// PressureSnapshot samples the two controllers without nesting their locks.
func (d *Downloader) PressureSnapshot() Pressure {
	p := Pressure{Disk: d.diskSnapshot()}
	if g := d.segmentPool.controller(); g != nil {
		p.Bandwidth = g.snapshot()
	} else if d.segmentPool != nil {
		p.Bandwidth.Extra = d.segmentPool.extraConns.Limit()
	}
	return p
}
