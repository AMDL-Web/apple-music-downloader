package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SyngUp/amcore-hiro-go/recognize"

	"amdl/internal/alacrepair"
	"amdl/internal/cloudupload"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/jobs"
	"amdl/internal/logging"
	"amdl/internal/playerrpc"
	"amdl/internal/upgrade"
	"amdl/internal/usertoken"
)

// Deps are the components the HTTP layer serves. Every field is required
// except Logger, Logging, RuntimePressure, Tokens, Console, Hooks and Restart; New
// refuses a nil one, so no handler answers 503 for a missing dependency.
type Deps struct {
	// Config is the live runtime config shared with the download pipeline;
	// the /config routes read, reload and replace its snapshot.
	Config  *config.Store
	Store   *db.Store
	Hub     *events.Hub
	Manager *jobs.Manager
	// Logger is the base logger of request logs; nil means slog.Default().
	Logger *slog.Logger
	// Logging backs GET /logs and GET /logs/stream and applies runtime
	// log-level changes. When it is nil, or logging.buffer_size is 0 (no
	// in-memory retention), the two log routes answer 503
	// feature_unavailable.
	Logging *logging.System
	// DownloadCapacity is the startup pool size before temporary disk pressure
	// adjustments. Zero falls back to the configured size for other hosts.
	DownloadCapacity int
	// RuntimePressure samples numeric diagnostics on ZIP export only.
	RuntimePressure func() RuntimePressure
	Wrapper         WrapperService
	Quality         QualityService
	LibrarySync     LibrarySyncService
	// Accounts is the accounts table and its discovery (internal/accounts).
	Accounts AccountsService
	// AppleLibrary backs /apple-library and the in_apple_library mark on
	// search hits.
	AppleLibrary AppleLibraryService
	CloudLibrary *cloudupload.Service
	// Catalog backs POST /lookup, GET /search, GET /artists/{id}/albums and
	// GET /albums/{id}.
	Catalog CatalogService
	// Tokens picks the media-user-token for lookups and the default
	// account's region; nil has neither.
	Tokens *usertoken.Provider
	// Console serves the web console under /console/ (apps/console), and GET /
	// redirects to it. Nil leaves both routes out. The binary passes it in so
	// this package does not import a product.
	Console http.Handler
	// WASMConsole manages and serves the optional WebAssembly console under /wasm/.
	WASMConsole WASMConsoleService
	// FontPack manages and serves the optional same-origin WOFF2 UI font pack
	// under /wasm/fonts/.
	FontPack FontPackService
	// Hooks writes hooks.yaml for the hook routes that change it; nil
	// answers them 503 feature_unavailable.
	Hooks HooksService
	// Rules manages ordered built-in processing rules in SQLite; nil serves an
	// empty list on GET and 503 on mutating routes.
	Rules RulesService
	// Restart asks the process to stop and start again (POST
	// /system/restart); it must not block. Nil answers that route 503
	// feature_unavailable.
	Restart func()
	// Upgrades hosts optional post-backend major-upgrade migration tools
	// (/api/v1/system/upgrades*). Optional: nil answers an empty list.
	Upgrades UpgradeService
	// Player serves playback RPC for Wasm and remote desktop. Optional.
	Player playerrpc.Service
	// Themes persists synced custom themes and uploaded wallpaper assets
	// (/api/v1/themes*). Optional: nil answers 503 feature_unavailable.
	Themes ThemesService
	// DRM manages imported PlayReady (.prd) and Widevine (.wvd) device
	// credentials (/api/v1/drm/credentials*). Optional: nil answers 503.
	DRM DRMService
	// Replay serves Apple Music Replay summaries, views, milestones, and
	// share assets (/api/v1/replay/*). Optional: nil answers 503.
	Replay ReplayService
	// AccountStorefront is the default account's storefront
	// (internal/media#Downloader.AccountStorefront): POST /lookup reads a
	// song, album or playlist whose storefront no account serves there, as
	// its record's run would. Nil reads them in the link's.
	AccountStorefront func(ctx context.Context) (string, error)
}

// Server holds the HTTP handlers; build it with New and serve Routes.
type Server struct {
	cfg              *config.Store
	store            *db.Store
	hub              *events.Hub
	manager          *jobs.Manager
	logger           *slog.Logger
	logSystem        *logging.System
	logStore         *logging.Store
	downloadCapacity int
	runtimePressure  func() RuntimePressure
	// logsOff is set when logging.buffer_size is 0: the log routes answer 503
	// feature_unavailable with that reason.
	logsOff      bool
	wrapper      WrapperService
	quality      QualityService
	librarySync  LibrarySyncService
	accounts     AccountsService
	appleLibrary AppleLibraryService
	cloud        *cloudupload.Service
	catalog      CatalogService
	// accountStorefront is Deps.AccountStorefront.
	accountStorefront func(ctx context.Context) (string, error)
	tokens            *usertoken.Provider
	console           http.Handler
	wasmConsole       WASMConsoleService
	fontPack          FontPackService
	artistCache       *discographyCache
	hooks             HooksService
	rules             RulesService
	ruleSampleStore   RuleSampleStore
	restart           func()
	upgrades          UpgradeService
	player            playerrpc.Service
	themes            ThemesService
	drm               DRMService
	replay            ReplayService
	// now is the clock of GET /system uptime and the GET /stats window and
	// cache; nil means time.Now.
	now        func() time.Time
	statsCache statsCache
	// readEvents reads a page of a job's events for the job event streams;
	// nil reads the store. Tests make reads fail through it.
	readEvents func(ctx context.Context, jobID string, afterID int64, limit int) ([]domain.Event, error)
	// probeCatalogProxy, probeMediaCDNIP, and probeRemoteWrapper override
	// POST /config/test-network probes in tests; nil runs the live probes.
	probeCatalogProxy       func(ctx context.Context, proxyURL *url.URL) NetworkTestResult
	probeMediaCDNIP         func(ctx context.Context, ip string) NetworkTestResult
	probeRemoteWrapper      func(ctx context.Context, cfg config.WrapperConfig) NetworkTestResult
	probeALACRepairRemote   func(ctx context.Context, endpoint, token string) NetworkTestResult
	alacRepairClientFactory func(cfg config.DownloadConfig) (*alacrepair.Client, error)
	recognizeFn             func(ctx context.Context, sigs []recognize.EncodedSignature) (recognize.Match, error)
	mediaCDNOpt             *mediaCDNOptimizer
	mediaCDNAuto            *mediaCDNAuto
	// storageProbeSem serializes POST /system/storage-probe runs while honoring
	// request cancellation; storageCacheMu protects storageCache so polled
	// GET /system never blocks on a running probe.
	storageProbeSem chan struct{}
	storageCacheMu  sync.Mutex
	storageCache    *cachedStorageProbe
	inspectDir      func(name, path string) directoryInspection
	probeStorageDir func(ctx context.Context, dir string, freeBytes uint64) storageDirProbe
	volumeIDOf      func(path string) string
	dirWritableFn   func(path string) bool
	// streams is cancelled by EndStreams; every SSE loop also watches it.
	streams    context.Context
	endStreams context.CancelFunc
	// appleSyncWatch* deduplicates background SSE invalidation watchers for
	// active Apple Music library sync passes and serializes registration with
	// EndStreams so WaitGroup.Add never races with Wait.
	appleSyncWatchMu     sync.Mutex
	appleSyncWatchClosed bool
	appleSyncWatchers    map[string]string
	appleSyncWatchWG     sync.WaitGroup
	// accountEnableWait bounds how long PATCH /accounts/{id} waits for a cold
	// native token warm before returning; zero defaults to accountEnableTokenWait.
	accountEnableWait time.Duration
	// pendingUnlimitedInit tracks a newly added remote wrapper whose
	// max_requests_per_second was left at the legacy default (5) so the first
	// ready /status reporting tier="unlimited" can initialize it to 0 once.
	wrapperRateInitMu    sync.Mutex
	pendingUnlimitedInit *wrapperEndpointKey
}

type wrapperEndpointKey struct {
	address string
	token   string
}

func (s *Server) setPendingUnlimitedRateInit(address, token string) {
	s.wrapperRateInitMu.Lock()
	s.pendingUnlimitedInit = &wrapperEndpointKey{address: address, token: token}
	s.wrapperRateInitMu.Unlock()
}

func (s *Server) clearPendingUnlimitedRateInit() {
	s.wrapperRateInitMu.Lock()
	s.pendingUnlimitedInit = nil
	s.wrapperRateInitMu.Unlock()
}

func (s *Server) consumePendingUnlimitedRateInit(address, token string) bool {
	s.wrapperRateInitMu.Lock()
	defer s.wrapperRateInitMu.Unlock()
	if s.pendingUnlimitedInit == nil {
		return false
	}
	match := s.pendingUnlimitedInit.address == address && s.pendingUnlimitedInit.token == token
	if match {
		s.pendingUnlimitedInit = nil
	}
	return match
}

// New returns a Server for deps, or an error naming the first required
// dependency that is nil. It does no I/O.
func New(deps Deps) (*Server, error) {
	for _, dep := range []struct {
		name    string
		missing bool
	}{
		{"Config", deps.Config == nil},
		{"Store", deps.Store == nil},
		{"Hub", deps.Hub == nil},
		{"Manager", deps.Manager == nil},
		{"Wrapper", deps.Wrapper == nil},
		{"Quality", deps.Quality == nil},
		{"LibrarySync", deps.LibrarySync == nil},
		{"Accounts", deps.Accounts == nil},
		{"AppleLibrary", deps.AppleLibrary == nil},
		{"Catalog", deps.Catalog == nil},
	} {
		if dep.missing {
			return nil, fmt.Errorf("api: Deps.%s is required", dep.name)
		}
	}
	s := &Server{
		cloud: deps.CloudLibrary,
		cfg:   deps.Config, store: deps.Store, ruleSampleStore: deps.Store, hub: deps.Hub, manager: deps.Manager,
		logger: deps.Logger, logSystem: deps.Logging,
		downloadCapacity: deps.DownloadCapacity,
		runtimePressure:  deps.RuntimePressure,
		wrapper:          deps.Wrapper, quality: deps.Quality, librarySync: deps.LibrarySync, accounts: deps.Accounts, appleLibrary: deps.AppleLibrary,
		catalog: deps.Catalog, accountStorefront: deps.AccountStorefront, tokens: deps.Tokens, console: deps.Console, wasmConsole: deps.WASMConsole, fontPack: deps.FontPack, hooks: deps.Hooks, rules: deps.Rules,
		restart:           deps.Restart,
		upgrades:          deps.Upgrades,
		player:            deps.Player,
		themes:            deps.Themes,
		drm:               deps.DRM,
		replay:            deps.Replay,
		storageProbeSem:   make(chan struct{}, 1),
		mediaCDNOpt:       newMediaCDNOptimizer(),
		mediaCDNAuto:      newMediaCDNAuto(),
		artistCache:       newDiscographyCache(),
		appleSyncWatchers: make(map[string]string),
	}
	s.streams, s.endStreams = context.WithCancel(context.Background())
	// logging.buffer_size is a restart key, so the snapshot read here is the
	// size the log store was built with. A store without retention keeps no
	// history for the log routes to serve.
	if deps.Logging != nil {
		if deps.Config.Get().Logging.BufferSize == 0 {
			s.logsOff = true
		} else {
			s.logStore = deps.Logging.Store
		}
	}
	if hookable, ok := deps.Upgrades.(interface {
		AddOnRunFinished(func(id string, summary upgrade.RunSummary))
	}); ok {
		hookable.AddOnRunFinished(func(toolID string, summary upgrade.RunSummary) {
			if summary.Migrated == 0 && summary.Synced == 0 && len(summary.AffectedRefs()) == 0 {
				return
			}
			if !summary.RecordChangesEmitted() {
				if refs := summary.AffectedRefs(); len(refs) > 0 {
					if evs, err := deps.Store.AddRecordChanges(context.Background(), refs); err != nil {
						s.logger.Warn("broadcast upgrade record changes failed", "tool", toolID, "count", len(refs), "error", err)
					} else {
						for _, ev := range evs {
							deps.Hub.Publish(ev)
						}
					}
				}
			}
			deps.Hub.Invalidate(domain.StateDownloads, domain.StateLibrary, domain.StateStats)
		})
	}
	return s, nil
}

// currentConfig returns the live runtime config snapshot; nil-safe for test
// Servers constructed without a config store.
func (s *Server) currentConfig() config.Config {
	if s.cfg == nil {
		return config.Config{}
	}
	return s.cfg.Get()
}

// route is one line of the route table. Every pattern under /api/v1/ is an
// operation in openapi.yaml and the reverse (TestRoutesMatchSpec).
type route struct {
	method  string
	pattern string
	handler http.Handler
}

func (s *Server) routes() []route {
	h := func(f http.HandlerFunc) http.Handler { return f }
	table := []route{
		{http.MethodGet, "/api/v1/health", h(s.health)},
		{http.MethodGet, "/api/v1/system", h(s.systemInfo)},
		{http.MethodPost, "/api/v1/system/restart", h(s.restartSystem)},
		{http.MethodPost, "/api/v1/system/storage-probe", h(s.probeStorage)},
		{http.MethodGet, "/api/v1/system/upgrades", h(s.listUpgrades)},
		{http.MethodPost, "/api/v1/system/upgrades/{tool_id}/scan", h(s.scanUpgrade)},
		{http.MethodPost, "/api/v1/system/upgrades/{tool_id}/run", h(s.runUpgrade)},
		{http.MethodPost, "/api/v1/system/upgrades/{tool_id}/cancel", h(s.cancelUpgrade)},
		{http.MethodPost, "/api/v1/system/upgrades/{tool_id}/dismiss", h(s.dismissUpgrade)},
		{http.MethodGet, "/api/v1/system/wasm", h(s.wasmConsoleStatus)},
		{http.MethodPost, "/api/v1/system/wasm/install", h(s.installWASMConsole)},
		{http.MethodGet, "/api/v1/system/fonts", h(s.fontPackStatus)},
		{http.MethodPost, "/api/v1/system/fonts/install", h(s.installFontPack)},
		{http.MethodDelete, "/api/v1/system/fonts", h(s.uninstallFontPack)},
		{http.MethodGet, "/api/v1/themes", h(s.listThemes)},
		{http.MethodPut, "/api/v1/themes/active", h(s.setActiveTheme)},
		{http.MethodPost, "/api/v1/themes/assets", h(s.uploadThemeAsset)},
		{http.MethodGet, "/api/v1/themes/assets/{asset_id}", h(s.getThemeAsset)},
		{http.MethodPut, "/api/v1/themes/{id}", h(s.putTheme)},
		{http.MethodDelete, "/api/v1/themes/{id}", h(s.deleteTheme)},
		{http.MethodGet, "/api/v1/drm/credentials", h(s.listDRMCredentials)},
		{http.MethodPost, "/api/v1/drm/credentials", h(s.importDRMCredential)},
		{http.MethodPut, "/api/v1/drm/credentials/order", h(s.reorderDRMCredentials)},
		{http.MethodPost, "/api/v1/drm/credentials/verify", h(s.verifyAllDRMCredentials)},
		{http.MethodPost, "/api/v1/drm/credentials/{id}/verify", h(s.verifyDRMCredential)},
		{http.MethodDelete, "/api/v1/drm/credentials/{id}", h(s.deleteDRMCredential)},
		{http.MethodGet, "/api/v1/stats", h(s.stats)},
		{http.MethodGet, "/api/v1/logs", h(s.listLogs)},
		{http.MethodGet, "/api/v1/logs/stream", h(s.streamLogs)},
		{http.MethodGet, "/api/v1/logs/export", h(s.exportLogs)},
		{http.MethodGet, "/api/v1/config", h(s.getConfig)},
		{http.MethodPut, "/api/v1/config", h(s.updateConfig)},
		{http.MethodGet, "/api/v1/config/export", h(s.exportConfig)},
		{http.MethodPost, "/api/v1/config/import", h(s.importConfig)},
		{http.MethodPost, "/api/v1/config/reload", h(s.reloadConfig)},
		{http.MethodPost, "/api/v1/config/test-network", h(s.testNetwork)},
		{http.MethodGet, "/api/v1/config/media-cdn/optimize", h(s.getMediaCDNOptimize)},
		{http.MethodPost, "/api/v1/config/media-cdn/optimize", h(s.startMediaCDNOptimize)},
		{http.MethodPost, "/api/v1/config/media-cdn/optimize/cancel", h(s.cancelMediaCDNOptimize)},
		{http.MethodGet, "/api/v1/hooks", h(s.listHooks)},
		{http.MethodPut, "/api/v1/hooks", h(s.setHooksEnabled)},
		{http.MethodGet, "/api/v1/hooks/presets", h(s.listHookPresets)},
		{http.MethodPost, "/api/v1/hooks/reload", h(s.reloadHooks)},
		{http.MethodPut, "/api/v1/hooks/{name}", h(s.updateHook)},
		{http.MethodDelete, "/api/v1/hooks/{name}", h(s.deleteHook)},
		{http.MethodPost, "/api/v1/hooks/{name}/test", h(s.testHook)},
		{http.MethodPost, "/api/v1/hooks/{name}/replay", h(s.replayHook)},
		{http.MethodGet, "/api/v1/rules", h(s.listRules)},
		{http.MethodGet, "/api/v1/rules/catalog", h(s.listRuleCatalog)},
		{http.MethodPut, "/api/v1/rules/order", h(s.reorderRules)},
		{http.MethodPost, "/api/v1/rules/preview", h(s.previewRules)},
		{http.MethodPost, "/api/v1/rules/check", h(s.checkRule)},
		{http.MethodPost, "/api/v1/rules/import", h(s.importRules)},
		{http.MethodGet, "/api/v1/rules/export", h(s.exportRules)},
		{http.MethodPost, "/api/v1/rules/preview/library", h(s.previewRulesLibrary)},
		{http.MethodGet, "/api/v1/rules/samples", h(s.listRuleSamples)},
		{http.MethodPut, "/api/v1/rules/{id}", h(s.updateRule)},
		{http.MethodDelete, "/api/v1/rules/{id}", h(s.deleteRule)},
		{http.MethodGet, "/api/v1/accounts", h(s.listAccounts)},
		{http.MethodPatch, "/api/v1/accounts/{account_id}", h(s.updateAccount)},
		{http.MethodDelete, "/api/v1/accounts/{account_id}", h(s.deleteAccount)},
		{http.MethodGet, "/api/v1/accounts/{account_id}/media-user-token", h(s.getAccountToken)},
		{http.MethodPut, "/api/v1/accounts/{account_id}/media-user-token", h(s.setAccountToken)},
		{http.MethodDelete, "/api/v1/accounts/{account_id}/media-user-token", h(s.clearAccountToken)},
		{http.MethodGet, "/api/v1/accounts/{account_id}/subscription", h(s.getAccountSubscription)},
		{http.MethodGet, "/api/v1/accounts/{account_id}/devices", h(s.listAccountDevices)},
		{http.MethodDelete, "/api/v1/accounts/{account_id}/devices/{guid}", h(s.removeAccountDevice)},
		{http.MethodGet, "/api/v1/library-sync", h(s.librarySyncStatus)},
		{http.MethodPost, "/api/v1/library-sync/reset", h(s.librarySyncReset)},
		{http.MethodGet, "/api/v1/cloud-library/tracks", h(s.cloudTracks)},
		{http.MethodPatch, "/api/v1/cloud-library/tracks", h(s.cloudTracks)},
		{http.MethodDelete, "/api/v1/cloud-library/tracks", h(s.cloudTracks)},
		{http.MethodPost, "/api/v1/cloud-library/uploads", h(s.cloudUpload)},
		{http.MethodPost, "/api/v1/cloud-library/uploads/check", h(s.cloudCheckUpload)},
		{http.MethodPost, "/api/v1/cloud-library/uploads/file", h(s.cloudFile)},
		{http.MethodPost, "/api/v1/cloud-library/uploads/batch", h(s.cloudBatch)},
		{http.MethodPost, "/api/v1/cloud-library/transfers/preview", h(s.cloudPreview)},
		{http.MethodPost, "/api/v1/cloud-library/transfers", h(s.cloudTransfer)},
		{http.MethodGet, "/api/v1/cloud-library/jobs", h(s.cloudJobs)},
		{http.MethodGet, "/api/v1/cloud-library/jobs/{job_id}", h(s.cloudJob)},
		{http.MethodPost, "/api/v1/cloud-library/jobs/{job_id}/cancel", h(s.cloudCancel)},
		{http.MethodPost, "/api/v1/cloud-library/jobs/{job_id}/retry", h(s.cloudRetry)},
		{http.MethodDelete, "/api/v1/cloud-library/jobs/{job_id}", h(s.cloudDeleteJob)},
		// The literal status, sync, and download segments are more specific than {kind}.
		{http.MethodGet, "/api/v1/apple-library/status", h(s.appleLibraryStatus)},
		{http.MethodPost, "/api/v1/apple-library/sync", h(s.appleLibrarySync)},
		{http.MethodPost, "/api/v1/apple-library/download", h(s.appleLibraryDownload)},
		{http.MethodGet, "/api/v1/apple-library/{kind}", h(s.appleLibraryList)},
		{http.MethodGet, "/api/v1/apple-library/albums/{album_id}", h(s.appleLibraryAlbum)},
		{http.MethodGet, "/api/v1/apple-library/playlists/{playlist_id}/tracks", h(s.appleLibraryPlaylistTracks)},
		{http.MethodGet, "/api/v1/replay/index", h(s.replayIndex)},
		{http.MethodGet, "/api/v1/replay/years/{year}/months", h(s.replayMonths)},
		{http.MethodGet, "/api/v1/replay/years/{year}/abridged", h(s.replayMonthsAbridged)},
		{http.MethodGet, "/api/v1/replay/years/{year}/milestones", h(s.replayMilestones)},
		{http.MethodGet, "/api/v1/replay/periods/{period_id}", h(s.replayPeriod)},
		{http.MethodGet, "/api/v1/replay/periods/{period_id}/views/{view}", h(s.replayViewPage)},
		{http.MethodGet, "/api/v1/replay/periods/{period_id}/share-asset", h(s.replayShareAsset)},
		{http.MethodGet, "/api/v1/wrapper/status", h(s.wrapperStatus)},
		{http.MethodPost, "/api/v1/wrapper/login", h(s.wrapperLogin)},
		{http.MethodPost, "/api/v1/wrapper/login/{login_id}/2fa", h(s.wrapperTwoStep)},
		{http.MethodPost, "/api/v1/wrapper/logout", h(s.wrapperLogout)},
		{http.MethodPost, "/api/v1/quality", h(s.queryQuality)},
		{http.MethodPost, "/api/v1/lookup", h(s.lookupLink)},
		{http.MethodGet, "/api/v1/search", h(s.search)},
		{http.MethodGet, "/api/v1/search/suggestions", h(s.searchSuggestions)},
		{http.MethodPost, "/api/v1/recognize", h(s.recognizeSignatures)},
		{http.MethodGet, "/api/v1/artists/{artist_id}/albums", h(s.artistAlbums)},
		{http.MethodGet, "/api/v1/albums/{album_id}", h(s.getAlbum)},
		{http.MethodGet, "/api/v1/playlists/{playlist_id}", h(s.getPlaylist)},
		{http.MethodPost, playerrpc.Path, h(s.playerRPC)},
		// Records. The literal segments (summary, add, reset, check, pending)
		// are more specific than {kind}.
		{http.MethodGet, "/api/v1/library/summary", h(s.librarySummary)},
		{http.MethodGet, "/api/v1/library/albums", s.listLibrary(domain.ResourceAlbum)},
		{http.MethodGet, "/api/v1/library/albums/{id}", s.getLibraryRecord(domain.ResourceAlbum)},
		{http.MethodGet, "/api/v1/library/playlists", s.listLibrary(domain.ResourcePlaylist)},
		{http.MethodGet, "/api/v1/library/playlists/{id}", s.getLibraryRecord(domain.ResourcePlaylist)},
		{http.MethodGet, "/api/v1/library/music-videos", s.listLibrary(domain.ResourceMusicVideo)},
		{http.MethodGet, "/api/v1/library/music-videos/{id}", s.getLibraryRecord(domain.ResourceMusicVideo)},
		{http.MethodPost, "/api/v1/library/add", h(s.addToLibrary)},
		{http.MethodPost, "/api/v1/library/reset", h(s.resetLibrary)},
		{http.MethodGet, "/api/v1/library/check", h(s.getCheck)},
		{http.MethodPost, "/api/v1/library/check", h(s.startCheck)},
		{http.MethodGet, "/api/v1/library/pending", h(s.listPending)},
		{http.MethodGet, "/api/v1/library/pending/{pending_id}", h(s.getPending)},
		{http.MethodDelete, "/api/v1/library/pending/{pending_id}", h(s.deletePending)},
		{http.MethodPost, "/api/v1/library/pending/{pending_id}/retry", h(s.retryPending)},
		{http.MethodPost, "/api/v1/library/{kind}/{id}/download", h(s.downloadRecord)},
		{http.MethodPost, "/api/v1/library/{kind}/{id}/reset", h(s.resetRecord)},
		{http.MethodPost, "/api/v1/library/{kind}/{id}/repair-alac", h(s.repairRecordALAC)},
		{http.MethodPost, "/api/v1/library/{kind}/{id}/pause", h(s.pauseRecord)},
		{http.MethodPost, "/api/v1/library/{kind}/{id}/resume", h(s.resumeRecord)},
		{http.MethodDelete, "/api/v1/library/{kind}/{id}", h(s.deleteRecord)},
		{http.MethodPost, "/api/v1/downloads", h(s.createDownload)},
		{http.MethodGet, "/api/v1/downloads", h(s.listDownloads)},
		{http.MethodPost, "/api/v1/downloads/clear-queue", h(s.clearQueue)},
		{http.MethodPost, "/api/v1/downloads/clear", h(s.clearDownloads)},
		// The literal "events" segment is more specific than "{id}", so the
		// overview feed takes precedence over GET /api/v1/downloads/{id} for
		// that exact path (a real job id is never "events").
		{http.MethodGet, "/api/v1/downloads/events", h(s.downloadsFeed)},
		{http.MethodGet, "/api/v1/downloads/{id}", h(s.getDownload)},
		{http.MethodDelete, "/api/v1/downloads/{id}", h(s.deleteDownload)},
		{http.MethodPost, "/api/v1/downloads/{id}/cancel", h(s.cancelDownload)},
		{http.MethodPost, "/api/v1/downloads/{id}/retry", h(s.retryDownload)},
		{http.MethodPost, "/api/v1/downloads/{id}/move", h(s.moveDownload)},
		{http.MethodGet, "/api/v1/downloads/{id}/events", h(s.jobEvents)},
		{http.MethodGet, "/api/v1/downloads/{id}/hook-payload", h(s.getJobHookPayload)},
	}
	if s.console == nil {
		return table
	}
	table = append(table,
		route{http.MethodGet, "/{$}", h(s.redirectToConsole)},
		route{http.MethodGet, "/console/", http.StripPrefix("/console", s.console)},
	)
	if s.wasmConsole != nil {
		table = append(table,
			route{http.MethodGet, "/wasm", h(redirectWASMRoot)},
			route{http.MethodGet, "/wasm/", http.StripPrefix("/wasm", s.wasmConsole.Handler())},
		)
	}
	if s.fontPack != nil {
		table = append(table,
			route{http.MethodGet, "/wasm/fonts/", http.StripPrefix("/wasm/fonts", s.fontPack.Handler())},
		)
	}
	return table
}

// Routes returns the handler to serve: the route table on one mux, wrapped in
// request observation (X-Request-ID, access log, panic recovery). There are
// no CORS headers: the only client is the console, served from this origin.
func (s *Server) Routes() http.Handler {
	table := s.routes()
	mux := http.NewServeMux()
	for _, rt := range table {
		mux.Handle(rt.method+" "+rt.pattern, rt.handler)
	}
	// http.ServeMux answers an unknown path or a wrong method with its own
	// plain-text 404/405. Under /api/ every miss reaches this catch-all
	// instead, because a method-less pattern matches whatever a method
	// pattern does not, and it answers with the JSON error envelope.
	mux.Handle("/api/", apiFallback(table))
	return s.observeHTTP(mux)
}

// apiFallback answers a request under /api/ that no route matched: 405
// method_not_allowed with an Allow header when some route has the path with
// another method, else 404 route_not_found. Path matching uses a ServeMux per
// pattern so it agrees with the real routing.
func apiFallback(table []route) http.Handler {
	type pathRoutes struct {
		probe   *http.ServeMux
		methods []string
	}
	byPattern := map[string]*pathRoutes{}
	var paths []*pathRoutes
	for _, rt := range table {
		if !strings.HasPrefix(rt.pattern, "/api/") {
			continue
		}
		p, ok := byPattern[rt.pattern]
		if !ok {
			p = &pathRoutes{probe: http.NewServeMux()}
			p.probe.Handle(rt.pattern, http.NotFoundHandler())
			byPattern[rt.pattern] = p
			paths = append(paths, p)
		}
		p.methods = append(p.methods, rt.method)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowed := map[string]bool{}
		for _, p := range paths {
			if _, pattern := p.probe.Handler(r); pattern == "" {
				continue
			}
			for _, method := range p.methods {
				allowed[method] = true
				if method == http.MethodGet {
					allowed[http.MethodHead] = true
				}
			}
		}
		if len(allowed) == 0 {
			writeError(w, http.StatusNotFound, CodeRouteNotFound, "no route for "+r.URL.Path)
			return
		}
		methods := make([]string, 0, len(allowed))
		for method := range allowed {
			methods = append(methods, method)
		}
		sort.Strings(methods)
		w.Header().Set("Allow", strings.Join(methods, ", "))
		writeError(w, http.StatusMethodNotAllowed, CodeMethodNotAllowed, r.Method+" is not allowed on "+r.URL.Path)
	})
}
