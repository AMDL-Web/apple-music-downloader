package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type runnerManifest struct {
	Version          int                                 `json:"version"`
	Albums           map[string]map[string]manifestAlbum `json:"albums"`
	VirtualPlaylists map[string]virtualPlaylist          `json:"virtual_playlists,omitempty"`
	EdgeRules        edgeRules                           `json:"edge_rules,omitempty"`
}

type manifestAlbum struct {
	Slug      string   `json:"slug"`
	URL       string   `json:"url"`
	Smoke     bool     `json:"smoke"`
	Files     int      `json:"files"`
	Qualities []string `json:"qualities"`
}

type jobSnapshot struct {
	ID     string            `json:"id"`
	Status string            `json:"status"`
	Error  string            `json:"error,omitempty"`
	Items  []jobItemSnapshot `json:"items,omitempty"`
}

type jobItemSnapshot struct {
	ID         string `json:"id"`
	AdamID     string `json:"adam_id"`
	Title      string `json:"title,omitempty"`
	Status     string `json:"status"`
	Codec      string `json:"codec,omitempty"`
	OutputPath string `json:"output_path,omitempty"`
	Error      string `json:"error,omitempty"`
}

type proxyStatsSnapshot struct {
	Hits           int64            `json:"hits"`
	StructuredHits int64            `json:"structured_hits"`
	Recorded       int64            `json:"recorded"`
	ServedBytes    int64            `json:"served_bytes"`
	TLSHandshakes  int64            `json:"tls_handshakes"`
	HTTPRequests   int64            `json:"http_requests"`
	StrictRejects  int64            `json:"strict_rejects"`
	Misses         map[string]int64 `json:"misses"`
	MissSamples    []string         `json:"miss_samples,omitempty"`
	Faults         map[string]int64 `json:"faults"`
	StallEvents    []stallEvent     `json:"stall_events,omitempty"`
}

type edgeExpectation struct {
	Refuse3076SongID      string `json:"refuse_3076_song_id"`
	UnavailableSongID     string `json:"unavailable_song_id"`
	ExpectedTotalTracks   int    `json:"expected_total_tracks"`
	ExpectedWrittenTracks int    `json:"expected_written_tracks"`
}

type runResult struct {
	Profile       string             `json:"profile"`
	Storefront    string             `json:"storefront"`
	URLs          int                `json:"urls"`
	FilesWritten  int                `json:"files_written"`
	WallSec       float64            `json:"wall_sec"`
	PeakTmpMiB    float64            `json:"peak_tmp_mib"`
	CancelStatus  string             `json:"cancel_status,omitempty"`
	ItemStatuses  map[string]int     `json:"item_statuses"`
	PCM           *pcmReport         `json:"pcm,omitempty"`
	EdgeExpected  *edgeExpectation   `json:"edge_expected,omitempty"`
	Proxy         proxyStatsSnapshot `json:"proxy"`
	AssertionsOK  bool               `json:"assertions_ok"`
	AssertionNote string             `json:"assertion_note,omitempty"`
}

func runSubcommand(args []string) error {
	if len(args) == 0 {
		return errors.New("missing subcommand")
	}
	switch args[0] {
	case "status":
		return cmdStatus(args[1:])
	case "run":
		return cmdRun(args[1:])
	case "abba":
		return cmdABBA(args[1:])
	default:
		return fmt.Errorf("unknown subcommand %q (valid: status, run, abba)", args[0])
	}
}

func defaultCorpusDir() string {
	if v := strings.TrimSpace(os.Getenv("AMDL_OFFLINE_CORPUS")); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "amdl-e2e-corpus")
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	dir := fs.String("dir", defaultCorpusDir(), "offline corpus root directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	corpus, err := openCorpusStore(*dir)
	if err != nil {
		return err
	}
	sum := corpus.summary()
	sizeBytes := dirSizeBytes(*dir)
	goldenCount := 0
	if raw, err := os.ReadFile(filepath.Join(*dir, "golden-pcm.json")); err == nil {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) == nil {
			goldenCount = len(m)
		}
	}
	out := map[string]any{
		"corpus":            *dir,
		"size_gib":          roundFloat(float64(sizeBytes)/(1024*1024*1024), 3),
		"summary":           sum,
		"golden_pcm_tracks": goldenCount,
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	dir := fs.String("dir", defaultCorpusDir(), "offline corpus root directory")
	amdlBin := fs.String("amdl", "", "path to amdl binary (required)")
	profile := fs.String("profile", "smoke", "profile: smoke, stress, wan, flac-4core, playlist-1000, playlist-distinct-1000, fault, edge")
	storefront := fs.String("storefront", "all", "storefront: all, jp, us, cn")
	verifyPCM := fs.Bool("verify-pcm", false, "strictly verify decoded PCM SHA-256 against golden-pcm.json")
	pcmSample := fs.Int("pcm-sample", 0, "optional PCM sample cap (0 = verify every downloaded audio file)")
	timeout := fs.Duration("timeout", 15*time.Minute, "run timeout")
	keepDir := fs.Bool("keep-dir", false, "keep temporary isolated run directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*amdlBin) == "" {
		return errors.New("-amdl binary path is required")
	}
	res, err := runOfflinePass(offlineRunOpts{
		CorpusDir:  *dir,
		AMDLBin:    *amdlBin,
		Profile:    *profile,
		Storefront: *storefront,
		VerifyPCM:  *verifyPCM,
		PCMSample:  *pcmSample,
		Timeout:    *timeout,
		KeepDir:    *keepDir,
	})
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{"ok": err == nil, "result": res, "error": errString(err)})
	return err
}

func cmdABBA(args []string) error {
	fs := flag.NewFlagSet("abba", flag.ContinueOnError)
	dir := fs.String("dir", defaultCorpusDir(), "offline corpus root directory")
	baseBin := fs.String("base", "", "baseline amdl binary")
	headBin := fs.String("head", "", "candidate amdl binary")
	profile := fs.String("profile", "wan", "profile: smoke, stress, wan, flac-4core, playlist-1000, playlist-distinct-1000")
	storefront := fs.String("storefront", "jp", "storefront: all, jp, us, cn")
	rounds := fs.Int("rounds", 1, "ABBA cycles (1 = 4 runs: A,B,B,A)")
	timeout := fs.Duration("timeout", 15*time.Minute, "per-run timeout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *baseBin == "" || *headBin == "" {
		return errors.New("-base and -head binaries are required")
	}
	if *rounds < 1 {
		*rounds = 1
	}

	var baseRuns, headRuns []runResult
	seq := []string{"A", "B", "B", "A"}
	for cycle := 0; cycle < *rounds; cycle++ {
		for _, side := range seq {
			bin := *baseBin
			if side == "B" {
				bin = *headBin
			}
			fmt.Fprintf(os.Stderr, "[mediareplay abba] cycle %d/%d side=%s profile=%s ...\n", cycle+1, *rounds, side, *profile)
			res, err := runOfflinePass(offlineRunOpts{
				CorpusDir:  *dir,
				AMDLBin:    bin,
				Profile:    *profile,
				Storefront: *storefront,
				VerifyPCM:  cycle == 0,
				Timeout:    *timeout,
			})
			if err != nil {
				return fmt.Errorf("abba cycle %d side %s: %w", cycle+1, side, err)
			}
			if side == "A" {
				baseRuns = append(baseRuns, res)
			} else {
				headRuns = append(headRuns, res)
			}
		}
	}

	avgWall := func(rs []runResult) float64 {
		var s float64
		for _, r := range rs {
			s += r.WallSec
		}
		return roundFloat(s/float64(len(rs)), 3)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{
		"ok":             true,
		"profile":        *profile,
		"rounds_per_bin": len(baseRuns),
		"base_wall_sec":  avgWall(baseRuns),
		"head_wall_sec":  avgWall(headRuns),
		"base_runs":      baseRuns,
		"head_runs":      headRuns,
	})
}

type offlineRunOpts struct {
	CorpusDir  string
	AMDLBin    string
	Profile    string
	Storefront string
	VerifyPCM  bool
	PCMSample  int
	Timeout    time.Duration
	KeepDir    bool
}

type profileConfig struct {
	NetProfile   netProfile
	InitSettings map[string]string
	JobOverrides map[string]any
	ExtraEnv     map[string]string
	CancelLast   bool
}

func buildProfileConfig(profile string) profileConfig {
	switch profile {
	case "smoke":
		return profileConfig{
			InitSettings: map[string]string{"download.max_running_jobs": "4", "download.max_parallel_downloads": "6"},
			JobOverrides: map[string]any{"quality_priority": []string{"alac", "aac"}},
		}
	case "wan":
		return profileConfig{
			NetProfile: netProfile{
				Seed:              20270101,
				HandshakeMS:       80,
				HandshakeJitterMS: 20,
				RTTMS:             35,
				RTTJitterMS:       10,
				HostRTTMS:         map[string]int{"amp-api*": 70, "play.itunes*": 65, "aod.*": 35, "*.mzstatic.com": 30},
				RateMBps:          80,
				ConnRateMBps:      18,
				SlowEdge:          &slowEdgeConfig{HostPattern: "aod.*", EveryN: 12, TTFBMS: 450, RateKBps: 1800},
			},
			InitSettings: map[string]string{"download.max_running_jobs": "8", "download.max_parallel_downloads": "8", "download.replaygain": "track"},
			JobOverrides: map[string]any{"quality_priority": []string{"alac", "aac"}},
		}
	case "flac-4core":
		return profileConfig{
			NetProfile:   netProfile{Seed: 20270102, HandshakeMS: 40, RTTMS: 20, RateMBps: 120},
			InitSettings: map[string]string{"download.max_running_jobs": "8", "download.max_parallel_downloads": "8", "download.replaygain": "track", "download.lossless_format": "flac"},
			JobOverrides: map[string]any{"quality_priority": []string{"alac", "aac"}},
			ExtraEnv:     map[string]string{"GOMAXPROCS": "4"},
		}
	case "fault":
		return profileConfig{
			NetProfile: netProfile{
				Seed:        20270103,
				HandshakeMS: 20,
				RTTMS:       15,
				RateMBps:    80,
				StatusFaults: []statusFaultRule{
					{HostPattern: "aod.*", StatusCode: http.StatusTooManyRequests, RetryAfter: "1", FailFirstN: 2},
					{HostPattern: "aod.*", StatusCode: http.StatusServiceUnavailable, FailFirstN: 2},
				},
				Stall: &stallConfig{
					HostPattern:     "aod.*",
					EveryN:          2,
					AfterBytes:      65536,
					DurationMS:      15000,
					OnlyRangeChunks: true,
					MaxInjections:   6,
				},
			},
			InitSettings: map[string]string{"download.max_running_jobs": "4", "download.max_parallel_downloads": "4"},
			JobOverrides: map[string]any{"quality_priority": []string{"alac", "aac"}},
			CancelLast:   true,
		}
	case "edge":
		return profileConfig{
			NetProfile:   netProfile{Seed: 20270104, HandshakeMS: 10, RTTMS: 10},
			InitSettings: map[string]string{"download.max_running_jobs": "4", "download.max_parallel_downloads": "4"},
			JobOverrides: map[string]any{"quality_priority": []string{"alac", "aac"}},
		}
	default:
		// stress / playlist-1000 / playlist-distinct-*
		return profileConfig{
			InitSettings: map[string]string{"download.max_running_jobs": "9", "download.max_parallel_downloads": "8", "download.replaygain": "track"},
			JobOverrides: map[string]any{"quality_priority": []string{"alac", "aac"}},
		}
	}
}

func runOfflinePass(opts offlineRunOpts) (runResult, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = 15 * time.Minute
	}
	manifest, err := loadRunnerManifest(opts.CorpusDir)
	if err != nil {
		return runResult{}, err
	}
	urls, primarySF, expectedTracks, err := selectProfileURLs(opts.CorpusDir, manifest, opts.Profile, opts.Storefront)
	if err != nil {
		return runResult{}, err
	}
	pcfg := buildProfileConfig(opts.Profile)

	tempParent := ""
	if info, err := os.Stat("/var/tmp"); err == nil && info.IsDir() {
		tempParent = "/var/tmp"
	}
	workDir, err := os.MkdirTemp(tempParent, "amdl-mediareplay-run-*")
	if err != nil {
		return runResult{}, err
	}
	if !opts.KeepDir {
		defer os.RemoveAll(workDir)
	}

	p, err := newProxyWithOptions(proxyOptions{
		Dir:        opts.CorpusDir,
		Mode:       modeReplay,
		Strict:     true,
		FakeAM:     true,
		NetProfile: pcfg.NetProfile,
	})
	if err != nil {
		return runResult{}, err
	}

	var edgeExp *edgeExpectation
	if opts.Profile == "edge" {
		edgeExp, err = configureEdgeScenario(p, opts.CorpusDir, primarySF, urls, expectedTracks)
		if err != nil {
			return runResult{}, err
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return runResult{}, err
	}
	proxySrv := &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = proxySrv.Serve(ln) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = proxySrv.Shutdown(ctx)
	}()
	proxyBase := "http://" + ln.Addr().String()

	caBundle := filepath.Join(workDir, "ca-bundle.pem")
	if err := writeCombinedCABundle(filepath.Join(opts.CorpusDir, "ca.pem"), caBundle); err != nil {
		return runResult{}, err
	}

	stateDir := filepath.Join(workDir, "state")
	sfs := []string{"jp", "us", "cn"}
	if err := writeSyntheticOfflineAccounts(filepath.Join(stateDir, "accounts"), sfs); err != nil {
		return runResult{}, err
	}
	if err := copyKeysDir(filepath.Join(opts.CorpusDir, "keys"), filepath.Join(stateDir, "keys")); err != nil {
		return runResult{}, err
	}

	dlDir := filepath.Join(stateDir, "downloads")
	tmpDir := filepath.Join(stateDir, "tmp")
	_ = os.MkdirAll(dlDir, 0o755)
	_ = os.MkdirAll(tmpDir, 0o755)

	amdlPort, err := pickFreeLoopbackPort()
	if err != nil {
		return runResult{}, err
	}
	amdlBase := fmt.Sprintf("http://127.0.0.1:%d", amdlPort)
	logPath := filepath.Join(stateDir, "server.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		return runResult{}, err
	}

	cmdArgs := []string{
		"serve",
		"--listen", fmt.Sprintf("127.0.0.1:%d", amdlPort),
		"--db", filepath.Join(stateDir, "amdl.db"),
		"--config", filepath.Join(stateDir, "config.yaml"),
		"--hooks", filepath.Join(stateDir, "hooks.yaml"),
		"--init", "catalog.default_storefront=" + primarySF,
		"--init", "download.downloads_dir=" + dlDir,
		"--init", "download.temp_dir=" + tmpDir,
		"--init", "download.check_integrity=true",
		"--init", "download.embed_cover=true",
		"--init", "download.embed_lyrics=true",
	}
	for k, v := range pcfg.InitSettings {
		cmdArgs = append(cmdArgs, "--init", k+"="+v)
	}

	ctx, cancel := context.WithTimeout(context.Background(), opts.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, opts.AMDLBin, cmdArgs...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = buildProxyEnv(proxyBase, caBundle, pcfg.ExtraEnv)
	if err := cmd.Start(); err != nil {
		logFile.Close()
		return runResult{}, fmt.Errorf("start amdl: %w", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		logFile.Close()
	}()

	apiClient := &http.Client{
		Transport: &http.Transport{Proxy: nil},
		Timeout:   30 * time.Second,
	}
	if err := waitAMDLReady(ctx, apiClient, amdlBase, len(sfs), logPath); err != nil {
		return runResult{}, err
	}

	p.resetStats()

	// Monitor peak tmp directory size in background.
	var peakTmp int64
	var peakMu sync.Mutex
	monStop := make(chan struct{})
	var monWG sync.WaitGroup
	monWG.Add(1)
	go func() {
		defer monWG.Done()
		tk := time.NewTicker(200 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-monStop:
				return
			case <-tk.C:
				sz := dirSizeBytes(tmpDir)
				peakMu.Lock()
				if sz > peakTmp {
					peakTmp = sz
				}
				peakMu.Unlock()
			}
		}
	}()

	start := time.Now()
	jobs, cancelStatus, err := submitAndPollJobs(ctx, apiClient, amdlBase, urls, pcfg.JobOverrides, pcfg.CancelLast)
	wallSec := roundFloat(time.Since(start).Seconds(), 3)
	close(monStop)
	monWG.Wait()
	if err != nil {
		return runResult{}, err
	}

	pstats := snapshotProxyStats(p)
	mediaFiles := collectAudioFiles(dlDir)
	itemCounts := map[string]int{}
	itemsByAdam := map[string]jobItemSnapshot{}
	var pcmTargets []pcmTarget
	for _, j := range jobs {
		for _, it := range j.Items {
			itemCounts[it.Status]++
			if it.AdamID != "" {
				itemsByAdam[it.AdamID] = it
			}
			if it.Status == "completed" && it.OutputPath != "" {
				if _, err := os.Stat(it.OutputPath); err == nil {
					pcmTargets = append(pcmTargets, pcmTarget{
						Path:   it.OutputPath,
						AdamID: it.AdamID,
						Codec:  it.Codec,
					})
				}
			}
		}
	}
	if len(pcmTargets) == 0 && len(mediaFiles) > 0 {
		for _, f := range mediaFiles {
			pcmTargets = append(pcmTargets, pcmTarget{Path: f})
		}
	}

	res := runResult{
		Profile:      opts.Profile,
		Storefront:   primarySF,
		URLs:         len(urls),
		FilesWritten: len(mediaFiles),
		WallSec:      wallSec,
		PeakTmpMiB:   roundFloat(float64(peakTmp)/(1024*1024), 2),
		CancelStatus: cancelStatus,
		ItemStatuses: itemCounts,
		EdgeExpected: edgeExp,
		Proxy:        pstats,
	}

	if opts.VerifyPCM {
		gIdx, gErr := loadGoldenPCMIndex(filepath.Join(opts.CorpusDir, "golden-pcm.json"))
		if gErr != nil {
			return res, fmt.Errorf("load golden-pcm.json: %w", gErr)
		}
		pcmRep, pcmErr := verifyGoldenPCM(pcmTargets, gIdx, opts.PCMSample, nil)
		res.PCM = &pcmRep
		if pcmErr != nil {
			return res, pcmErr
		}
	}

	if err := validateProfileAssertions(opts.Profile, jobs, itemsByAdam, res, expectedTracks, edgeExp); err != nil {
		return res, err
	}
	res.AssertionsOK = true
	return res, nil
}

// validateProfileAssertions enforces strict, non-vacuous post-conditions for
// every offline profile so silent non-triggering faults or unexpected skips
// always fail loudly.
func validateProfileAssertions(
	profile string,
	jobs []jobSnapshot,
	itemsByAdam map[string]jobItemSnapshot,
	res runResult,
	expectedTracks int,
	edgeExp *edgeExpectation,
) error {
	if res.Proxy.StrictRejects > 0 || len(res.Proxy.Misses) > 0 {
		return fmt.Errorf("strict offline violated: strict_rejects=%d misses=%v samples=%v",
			res.Proxy.StrictRejects, res.Proxy.Misses, res.Proxy.MissSamples)
	}
	if res.FilesWritten == 0 {
		return errors.New("zero audio files written to downloads_dir")
	}

	switch profile {
	case "edge":
		if edgeExp == nil {
			return errors.New("edge profile missing expected edge configuration")
		}
		if res.Proxy.Faults["refuse_3076"] < 1 {
			return fmt.Errorf("edge assertion failed: refuse_3076 count = %d, want >= 1 (3076 was never triggered)", res.Proxy.Faults["refuse_3076"])
		}
		if it, ok := itemsByAdam[edgeExp.Refuse3076SongID]; !ok || it.Status != "unavailable" {
			return fmt.Errorf("edge assertion failed: refuse_3076 track %s status = %q, want unavailable (target storefront boundary)", edgeExp.Refuse3076SongID, it.Status)
		}
		if it, ok := itemsByAdam[edgeExp.UnavailableSongID]; !ok || it.Status != "unavailable" {
			return fmt.Errorf("edge assertion failed: partial_unavailable track %s status = %q, want unavailable", edgeExp.UnavailableSongID, it.Status)
		}
		if res.FilesWritten != edgeExp.ExpectedWrittenTracks {
			return fmt.Errorf("edge assertion failed: files_written = %d, want exact %d (out of %d total tracks)", res.FilesWritten, edgeExp.ExpectedWrittenTracks, edgeExp.ExpectedTotalTracks)
		}
		return nil

	case "fault":
		if res.Proxy.Faults["status_429"] < 2 {
			return fmt.Errorf("fault assertion failed: status_429 = %d, want >= 2", res.Proxy.Faults["status_429"])
		}
		if res.Proxy.Faults["status_503"] < 2 {
			return fmt.Errorf("fault assertion failed: status_503 = %d, want >= 2", res.Proxy.Faults["status_503"])
		}
		if res.Proxy.Faults["stall_entered"] < 1 {
			return fmt.Errorf("fault assertion failed: stall_entered = %d, want >= 1 (no stream actually paused at 0 B/s)", res.Proxy.Faults["stall_entered"])
		}
		if res.Proxy.Faults["stall_hedged_superseded"] < 1 {
			return fmt.Errorf("fault assertion failed: stall_hedged_superseded = %d, want >= 1 (no wire-level Range hedge victory proven; events=%+v)",
				res.Proxy.Faults["stall_hedged_superseded"], res.Proxy.StallEvents)
		}
		if res.CancelStatus != "cancelled" {
			return fmt.Errorf("fault assertion failed: cancel_status = %q, want cancelled", res.CancelStatus)
		}
		for i, j := range jobs {
			if i == len(jobs)-1 {
				continue
			}
			if j.Status != "completed" {
				return fmt.Errorf("fault assertion failed: surviving job %s status = %q (%s)", j.ID, j.Status, j.Error)
			}
		}
		return nil

	default:
		for _, j := range jobs {
			if j.Status != "completed" {
				return fmt.Errorf("job %s ended %s: %s", j.ID, j.Status, j.Error)
			}
		}
		if strings.HasPrefix(profile, "playlist-distinct-") && expectedTracks > 0 && res.FilesWritten != expectedTracks {
			return fmt.Errorf("%s assertion failed: files_written = %d, want %d distinct files", profile, res.FilesWritten, expectedTracks)
		}
		return nil
	}
}

func loadRunnerManifest(corpusDir string) (runnerManifest, error) {
	raw, err := os.ReadFile(filepath.Join(corpusDir, "manifest.json"))
	if err != nil {
		return runnerManifest{}, fmt.Errorf("read manifest.json: %w", err)
	}
	var m runnerManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return runnerManifest{}, fmt.Errorf("parse manifest.json: %w", err)
	}
	return m, nil
}

func selectProfileURLs(corpusDir string, m runnerManifest, profile, storefront string) ([]string, string, int, error) {
	sf := storefront
	if sf == "" || sf == "all" {
		sf = "jp"
	}
	if profile == "playlist-1000" {
		return []string{fmt.Sprintf("https://music.apple.com/%s/playlist/virtual/pl.virtual-stress-1000", sf)}, sf, 0, nil
	}
	if strings.HasPrefix(profile, "playlist-distinct-") {
		n, err := strconv.Atoi(strings.TrimPrefix(profile, "playlist-distinct-"))
		if err != nil || n <= 0 {
			return nil, "", 0, fmt.Errorf("invalid distinct playlist profile %q", profile)
		}
		return []string{fmt.Sprintf("https://music.apple.com/%s/playlist/virtual/pl.virtual-distinct-%d", sf, n)}, sf, n, nil
	}

	sfs := []string{"jp", "us", "cn"}
	if storefront != "" && storefront != "all" {
		sfs = []string{storefront}
	}
	var urls []string
	totalTracks := 0
	for _, curSF := range sfs {
		albMap := m.Albums[curSF]
		ids := make([]string, 0, len(albMap))
		for id := range albMap {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			info := albMap[id]
			if profile == "smoke" && !info.Smoke {
				continue
			}
			urls = append(urls, info.URL)
			totalTracks += info.Files
		}
	}
	if len(urls) == 0 {
		return nil, "", 0, fmt.Errorf("no albums found in %s for profile=%s storefront=%s", corpusDir, profile, storefront)
	}
	if profile == "fault" || profile == "edge" {
		if len(urls) > 2 {
			urls = urls[:2]
		}
		// Recount exact tracks for the selected 2 albums.
		totalTracks = 0
		for _, u := range urls {
			id := u[strings.LastIndex(u, "/")+1:]
			if info, ok := m.Albums[sfs[0]][id]; ok {
				totalTracks += info.Files
			}
		}
	}
	return urls, sfs[0], totalTracks, nil
}

func configureEdgeScenario(p *proxy, corpusDir, primarySF string, urls []string, totalTracks int) (*edgeExpectation, error) {
	if len(urls) == 0 {
		return nil, errors.New("edge scenario requires at least one album URL")
	}
	firstID := urls[0][strings.LastIndex(urls[0], "/")+1:]
	raw, err := os.ReadFile(filepath.Join(corpusDir, "albums", primarySF, firstID, "catalog.json"))
	if err != nil {
		return nil, fmt.Errorf("read edge album catalog %s/%s: %w", primarySF, firstID, err)
	}
	var doc struct {
		Data []struct {
			Relationships struct {
				Tracks struct {
					Data []struct {
						ID string `json:"id"`
					} `json:"data"`
				} `json:"tracks"`
			} `json:"relationships"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Data) == 0 || len(doc.Data[0].Relationships.Tracks.Data) < 2 {
		return nil, fmt.Errorf("edge album %s/%s has fewer than 2 tracks", primarySF, firstID)
	}
	t0 := doc.Data[0].Relationships.Tracks.Data[0].ID
	t1 := doc.Data[0].Relationships.Tracks.Data[1].ID
	p.corpus.setEdgeRules(edgeRules{
		Refuse3076:         map[string][]string{primarySF: {t0}},
		PartialUnavailable: map[string][]string{firstID: {t1}},
	})
	return &edgeExpectation{
		Refuse3076SongID:      t0,
		UnavailableSongID:     t1,
		ExpectedTotalTracks:   totalTracks,
		ExpectedWrittenTracks: totalTracks - 2,
	}, nil
}

func writeCombinedCABundle(caPEMPath, dstPath string) error {
	caBytes, err := os.ReadFile(caPEMPath)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	for _, sys := range []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/ssl/cert.pem"} {
		if b, err := os.ReadFile(sys); err == nil {
			out.Write(b)
			out.WriteByte('\n')
			break
		}
	}
	out.Write(caBytes)
	return os.WriteFile(dstPath, out.Bytes(), 0o644)
}

func writeSyntheticOfflineAccounts(accountsRoot string, storefronts []string) error {
	acctsDir := filepath.Join(accountsRoot, "accounts")
	if err := os.MkdirAll(acctsDir, 0o700); err != nil {
		return err
	}
	sfCodes := map[string]string{
		"jp": "143462-1,31",
		"us": "143441-1,31",
		"cn": "143465-2,31",
	}
	jwtTok := mintOfflineJWT()
	nowTS := float64(time.Now().Unix())
	defaultID := ""
	for i, sf := range storefronts {
		acctID := sf + "-offline"
		if defaultID == "" {
			defaultID = acctID
		}
		dir := filepath.Join(acctsDir, acctID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		sfCode := sfCodes[sf]
		if sfCode == "" {
			sfCode = "143441-1,31"
		}
		guid := fmt.Sprintf("%036x.00000000000000.00000000000000.00000000000000.00000000000000.00000000000000", i+1)
		device := map[string]any{
			"android_id":      fmt.Sprintf("%016x", i+1),
			"device_id":       fmt.Sprintf("00000000-0000-4000-8000-%012x", i+1),
			"store_guid":      fmt.Sprintf("%012X", i+1),
			"guid":            guid,
			"storefront":      sfCode,
			"local_user_hash": strings.Repeat("00", 16),
			"routing_info":    "",
			"platform_name":   "android",
			"user_agent":      "Music/6.0 Android/14 model/Pixel 8 build/1447 (dt:66)",
			"state": map[string]any{
				"profile":        uint64(0xFFFFFFFFFFFFFFFF),
				"profile_data":   strings.Repeat("11", 60),
				"secondary":      strings.Repeat("22", 272),
				"encrypted_seed": strings.Repeat("33", 32),
				"extra_data":     strings.Repeat("44", 8),
			},
		}
		session := map[string]any{
			"dsid":          strconv.Itoa(1000000001 + i),
			"passwordToken": "offline-replay-dummy-password-token-" + sf,
			"storefront":    sfCode,
			"guid":          guid,
			"userAgent":     "Music/6.0 Android/14 model/Pixel 8 build/1447 (dt:66)",
			"cookies":       []any{},
			"account": map[string]any{
				"dsPersonId":         strconv.Itoa(1000000001 + i),
				"subscriptionStatus": map[string]any{"status": "enabled"},
			},
			"mediaUserToken":           "offline_replay_mut_" + sf + "_0000000000000000",
			"apiToken":                 jwtTok,
			"apiTokenExpiresAt":        offlineJWTExp,
			"mediaUserTokenAcquiredAt": nowTS,
		}
		devRaw, _ := json.MarshalIndent(device, "", "  ")
		sesRaw, _ := json.MarshalIndent(session, "", "  ")
		if err := os.WriteFile(filepath.Join(dir, "device.json"), devRaw, 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "session.json"), sesRaw, 0o600); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(accountsRoot, "default_account.txt"), []byte(defaultID+"\n"), 0o600)
}

func copyKeysDir(src, dst string) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".key") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), raw, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func buildProxyEnv(proxyBase, caBundle string, extra map[string]string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE":
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"HTTPS_PROXY="+proxyBase,
		"https_proxy="+proxyBase,
		"NO_PROXY=127.0.0.1,localhost,::1",
		"SSL_CERT_FILE="+caBundle,
	)
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}

func pickFreeLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func waitAMDLReady(ctx context.Context, client *http.Client, base string, wantAccounts int, logPath string) error {
	deadline := time.Now().Add(25 * time.Second)
	var lastErr string
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		resp, err := client.Get(base + "/api/v1/accounts")
		if err == nil {
			var doc struct {
				Accounts []struct {
					ID    string `json:"id"`
					State string `json:"state"`
				} `json:"accounts"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&doc)
			resp.Body.Close()
			active := 0
			for _, a := range doc.Accounts {
				if a.State == "active" {
					active++
				}
			}
			if active >= wantAccounts {
				return nil
			}
			lastErr = fmt.Sprintf("active accounts=%d want>=%d", active, wantAccounts)
		} else {
			lastErr = err.Error()
		}
		time.Sleep(150 * time.Millisecond)
	}
	tail, _ := os.ReadFile(logPath)
	if len(tail) > 1200 {
		tail = tail[len(tail)-1200:]
	}
	return fmt.Errorf("amdl serve readiness timed out (%s):\n%s", lastErr, string(tail))
}

func submitAndPollJobs(
	ctx context.Context,
	client *http.Client,
	base string,
	urls []string,
	overrides map[string]any,
	cancelLast bool,
) ([]jobSnapshot, string, error) {
	payload := map[string]any{"urls": urls}
	if len(overrides) > 0 {
		payload["overrides"] = overrides
	}
	raw, _ := json.Marshal(payload)
	resp, err := client.Post(base+"/api/v1/downloads", "application/json", bytes.NewReader(raw))
	if err != nil {
		return nil, "", fmt.Errorf("POST /api/v1/downloads: %w", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return nil, "", fmt.Errorf("POST /api/v1/downloads HTTP %d: %s", resp.StatusCode, string(body))
	}
	var sub struct {
		Results []struct {
			JobID string `json:"job_id"`
			Job   struct {
				ID string `json:"id"`
			} `json:"job"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &sub); err != nil {
		return nil, "", err
	}
	var jobIDs []string
	for _, r := range sub.Results {
		id := r.Job.ID
		if id == "" {
			id = r.JobID
		}
		if id != "" {
			jobIDs = append(jobIDs, id)
		}
	}
	if len(jobIDs) == 0 {
		return nil, "", fmt.Errorf("no jobs accepted: %s", string(body))
	}

	var cancelID string
	if cancelLast && len(jobIDs) >= 2 {
		cancelID = jobIDs[len(jobIDs)-1]
	}
	cancelSent := false
	start := time.Now()
	final := make([]jobSnapshot, len(jobIDs))
	done := make([]bool, len(jobIDs))

	for {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		allDone := true
		for i, jid := range jobIDs {
			r, err := client.Get(base + "/api/v1/downloads/" + jid)
			if err != nil {
				allDone = false
				continue
			}
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			var wrap struct {
				Job   *jobSnapshot      `json:"job"`
				Items []jobItemSnapshot `json:"items"`
			}
			if json.Unmarshal(b, &wrap) != nil || wrap.Job == nil {
				var flat jobSnapshot
				if json.Unmarshal(b, &flat) != nil {
					allDone = false
					continue
				}
				final[i] = flat
			} else {
				j := *wrap.Job
				if len(wrap.Items) > 0 {
					j.Items = wrap.Items
				}
				final[i] = j
			}
			st := final[i].Status
			if jid == cancelID && !cancelSent && (st == "running" || (st == "queued" && time.Since(start) > 1500*time.Millisecond)) {
				cResp, cErr := client.Post(base+"/api/v1/downloads/"+jid+"/cancel", "application/json", strings.NewReader("{}"))
				if cErr == nil {
					cResp.Body.Close()
					cancelSent = true
				}
			}
			if st == "completed" || st == "failed" || st == "cancelled" {
				done[i] = true
			} else {
				allDone = false
			}
		}
		if allDone {
			break
		}
		time.Sleep(400 * time.Millisecond)
	}
	var cancelStatus string
	if cancelID != "" {
		cancelStatus = final[len(final)-1].Status
	}
	return final, cancelStatus, nil
}

func snapshotProxyStats(p *proxy) proxyStatsSnapshot {
	p.mu.Lock()
	misses := make(map[string]int64, len(p.misses))
	for k, v := range p.misses {
		misses[k] = v
	}
	samples := append([]string(nil), p.missSample...)
	p.mu.Unlock()
	var faults map[string]int64
	var events []stallEvent
	if p.net != nil {
		faults = p.net.faultSnapshot()
		events = p.net.stallEventSnapshot()
	}
	return proxyStatsSnapshot{
		Hits:           p.hits.Load(),
		StructuredHits: p.structuredHits.Load(),
		Recorded:       p.recorded.Load(),
		ServedBytes:    p.served.Load(),
		TLSHandshakes:  p.tlsHandshakes.Load(),
		HTTPRequests:   p.httpRequests.Load(),
		StrictRejects:  p.strictRejects.Load(),
		Misses:         misses,
		MissSamples:    samples,
		Faults:         faults,
		StallEvents:    events,
	}
}

func collectAudioFiles(dir string) []string {
	var files []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".m4a", ".mp4", ".flac", ".aac":
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	return files
}

func dirSizeBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func roundFloat(v float64, decimals int) float64 {
	pow := 1.0
	for i := 0; i < decimals; i++ {
		pow *= 10
	}
	return float64(int64(v*pow+0.5)) / pow
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
