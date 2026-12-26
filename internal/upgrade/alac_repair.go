package upgrade

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"amdl/internal/alacrepair"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/media"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

const (
	alacRepairProbeWorkers     = 8
	alacRepairRunWorkers       = 2
	alacRepairReceiptKeyPrefix = "upgrade.alac_repair.receipt."
)

type configMetaDeleter interface {
	DeleteConfigMeta(ctx context.Context, key string) error
}

type alacRepairReceipt struct {
	Size          int64  `json:"size"`
	ModTimeNS     int64  `json:"mod_time_ns"`
	SamplesSHA256 string `json:"samples_sha256"`
}

type alacSampleDigestEntry struct {
	pkt0         int
	targetSample int64
	l            int32
	r            int32
}

func canonicalReceiptPath(path string) string {
	p := strings.TrimSpace(path)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = filepath.Clean(resolved)
	}
	return p
}

func alacRepairReceiptKey(path string) string {
	canon := canonicalReceiptPath(path)
	if canon == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(canon))
	return alacRepairReceiptKeyPrefix + hex.EncodeToString(sum[:])
}

func hashALACSampleEntries(entries []alacSampleDigestEntry) string {
	if len(entries) == 0 {
		return ""
	}
	sorted := append([]alacSampleDigestEntry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].pkt0 != sorted[j].pkt0 {
			return sorted[i].pkt0 < sorted[j].pkt0
		}
		return sorted[i].targetSample < sorted[j].targetSample
	})
	h := sha256.New()
	var buf [24]byte
	for _, e := range sorted {
		binary.LittleEndian.PutUint64(buf[0:8], uint64(e.pkt0))
		binary.LittleEndian.PutUint64(buf[8:16], uint64(e.targetSample))
		binary.LittleEndian.PutUint32(buf[16:20], uint32(e.l))
		binary.LittleEndian.PutUint32(buf[20:24], uint32(e.r))
		h.Write(buf[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func hashALACRepairPatches(patches []ammp4.ALACSamplePatch, channels int) string {
	entries := make([]alacSampleDigestEntry, 0, len(patches))
	for _, p := range patches {
		r := p.R
		if channels == 1 {
			r = 0
		}
		entries = append(entries, alacSampleDigestEntry{
			pkt0:         p.Pkt0,
			targetSample: p.TargetSample,
			l:            p.L,
			r:            r,
		})
	}
	return hashALACSampleEntries(entries)
}

func hashALACChallengeSamples(frames []ammp4.ALACFrameChallenge) string {
	entries := make([]alacSampleDigestEntry, 0, len(frames))
	for _, fr := range frames {
		entries = append(entries, alacSampleDigestEntry{
			pkt0:         fr.Pkt0,
			targetSample: fr.TargetSample,
			l:            fr.OrigL,
			r:            fr.OrigR,
		})
	}
	return hashALACSampleEntries(entries)
}

// SaveALACRepairReceipt persists a compact cryptographically verifiable receipt
// for a complete mark=clear exact repair so a subsequent retry can reconcile
// amdl.db offline if UpdateFileALACDamage fails. Callers delete the receipt
// immediately once DB sync succeeds.
func SaveALACRepairReceipt(ctx context.Context, meta MetaStore, path string, info os.FileInfo, outcome alacrepair.RepairOutcome) {
	if meta == nil || info == nil || outcome.Status != "matched" || outcome.Partial || outcome.UnsupportedFrames > 0 || len(outcome.Patches) == 0 {
		return
	}
	key := alacRepairReceiptKey(path)
	if key == "" {
		return
	}
	samplesSHA := hashALACRepairPatches(outcome.Patches, outcome.Channels)
	if samplesSHA == "" {
		return
	}
	raw, err := json.Marshal(alacRepairReceipt{
		Size:          info.Size(),
		ModTimeNS:     info.ModTime().UnixNano(),
		SamplesSHA256: samplesSHA,
	})
	if err != nil {
		return
	}
	_ = meta.SetConfigMeta(ctx, key, string(raw))
}

// DeleteALACRepairReceipt removes any persisted mark=clear repair receipt for
// path once amdl.db has been synced or reconciled.
func DeleteALACRepairReceipt(ctx context.Context, meta MetaStore, path string) {
	if meta == nil {
		return
	}
	key := alacRepairReceiptKey(path)
	if key == "" {
		return
	}
	if del, ok := meta.(configMetaDeleter); ok {
		_ = del.DeleteConfigMeta(ctx, key)
		return
	}
	_ = meta.SetConfigMeta(ctx, key, "")
}

func receiptMatchesHintedChallenge(ctx context.Context, meta MetaStore, path string, dbDmg *domain.ALACDamage, hintedCh *ammp4.ALACTrackChallenge) bool {
	if meta == nil || hintedCh == nil || len(hintedCh.Frames) == 0 {
		return false
	}
	if !hintedCh.CanMarkAllRepaired() || alacrepair.HasUnrepairedChallengeEvidence(hintedCh) {
		return false
	}
	if dbDmg != nil && dbDmg.DamagedEscapeFrames > len(hintedCh.Frames) {
		return false
	}
	key := alacRepairReceiptKey(path)
	if key == "" {
		return false
	}
	raw, ok, err := meta.GetConfigMeta(ctx, key)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return false
	}
	var rec alacRepairReceipt
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return false
	}
	if rec.Size <= 0 || len(rec.SamplesSHA256) != 64 {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	if info.Size() != rec.Size || info.ModTime().UnixNano() != rec.ModTimeNS {
		return false
	}
	gotSHA := hashALACChallengeSamples(hintedCh.Frames)
	wantSHA := strings.ToLower(strings.TrimSpace(rec.SamplesSHA256))
	return len(gotSHA) == len(wantSHA) && subtle.ConstantTimeCompare([]byte(gotSHA), []byte(wantSHA)) == 1
}

// ALACRepairFileStore is the narrow subset of *db.Store used by ALACRepairTool.
type ALACRepairFileStore interface {
	DoneFiles(ctx context.Context, kind domain.ResourceKind, id string) ([]db.DoneFile, error)
	GetDoneFile(ctx context.Context, key domain.FileKey) (db.DoneFile, bool, error)
	RefuseActiveRun(ctx context.Context, kind domain.ResourceKind, id string) error
	UpdateFileALACDamage(ctx context.Context, file db.DoneFile, dmg *domain.ALACDamage, newSize int64, now time.Time) (bool, error)
	UpdateFileALACDamageByPath(ctx context.Context, absPath string, dmg *domain.ALACDamage, newSize int64, now time.Time) ([]domain.ResourceRef, error)
	ClearFileALACDamage(ctx context.Context, file db.DoneFile, newSize int64, now time.Time) (bool, error)
	ClearFileALACDamageByPath(ctx context.Context, absPath string, newSize int64, now time.Time) ([]domain.ResourceRef, error)
}

// ALACRepairTool scans damaged ALAC .m4a tracks (either recorded in amdl.db or
// across a selected folder) and repairs them bit-for-bit against the configured
// remote v2 challenge-response service.
type ALACRepairTool struct {
	Store         ALACRepairFileStore
	Config        func() config.Config
	ClientFactory func(cfg config.DownloadConfig) (*alacrepair.Client, error)
	OnRepaired    func(ref domain.ResourceRef)
	Logger        *slog.Logger
	Concurrency   int
}

func (t *ALACRepairTool) ID() string         { return ToolIDALACRepair }
func (t *ALACRepairTool) MinVersion() string { return "2.8.0" }
func (t *ALACRepairTool) EffectiveDownloadsDir() string {
	if t == nil || t.Config == nil {
		return ""
	}
	return t.Config().Download.DownloadsDir
}
func (t *ALACRepairTool) DefaultOptions() Options {
	return Options{
		Scope:           ScopeDB,
		PreserveModTime: BoolPtr(true),
	}
}

type alacRepairCandidate struct {
	path   string
	dbFile *db.DoneFile
}

func (t *ALACRepairTool) scanRoot(opts Options) (string, error) {
	if d := strings.TrimSpace(opts.Dir); d != "" {
		abs, err := filepath.Abs(d)
		if err != nil {
			return "", fmt.Errorf("resolve scan directory: %w", err)
		}
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			abs = resolved
		}
		info, err := os.Stat(abs)
		if err != nil {
			return "", fmt.Errorf("scan directory unavailable: %w", err)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("scan path %q is not a directory", abs)
		}
		return abs, nil
	}
	if t.Config != nil {
		if d := strings.TrimSpace(t.Config().Download.DownloadsDir); d != "" {
			abs, err := filepath.Abs(d)
			if err == nil {
				if resolved, err := filepath.EvalSymlinks(abs); err == nil {
					return resolved, nil
				}
				return abs, nil
			}
			return d, nil
		}
	}
	return "", errors.New("downloads directory is not configured")
}

func (t *ALACRepairTool) collectCandidates(ctx context.Context, opts Options) ([]alacRepairCandidate, error) {
	scope := opts.EffectiveScope()
	if scope == ScopeDB {
		if t.Store == nil {
			return nil, nil
		}
		done, err := t.Store.DoneFiles(ctx, "", "")
		if err != nil {
			return nil, err
		}
		seen := make(map[string]bool)
		var out []alacRepairCandidate
		for i := range done {
			f := done[i]
			if !f.ALACDamage.HasEscapeDamage() {
				continue
			}
			if !strings.EqualFold(filepath.Ext(f.Path), ".m4a") {
				continue
			}
			clean := filepath.Clean(f.Path)
			if seen[clean] {
				continue
			}
			seen[clean] = true
			cp := f
			out = append(out, alacRepairCandidate{path: clean, dbFile: &cp})
		}
		return out, nil
	}

	root, err := t.scanRoot(opts)
	if err != nil {
		return nil, err
	}
	var dbByPath map[string]*db.DoneFile
	if t.Store != nil {
		done, err := t.Store.DoneFiles(ctx, "", "")
		if err != nil {
			return nil, err
		}
		dbByPath = make(map[string]*db.DoneFile, len(done))
		for i := range done {
			cp := done[i]
			dbByPath[filepath.Clean(cp.Path)] = &cp
		}
	}

	var out []alacRepairCandidate
	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsPermission(err) || os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".m4a") {
			return nil
		}
		clean := filepath.Clean(p)
		out = append(out, alacRepairCandidate{path: clean, dbFile: dbByPath[clean]})
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, nil
}

func damagedPacketsFromDamage(dmg *domain.ALACDamage) []int {
	if !dmg.HasDamage() {
		return nil
	}
	var out []int
	for _, idx1 := range dmg.FrameIndices {
		if idx1 > 0 {
			out = append(out, idx1-1)
		}
	}
	return out
}

func needsDBFrameHints(dmg *domain.ALACDamage) bool {
	if !dmg.HasEscapeDamage() {
		return false
	}
	// When AMDL left the bitstream untouched (PatchedPackets==0 && !Concealed),
	// any genuinely damaged escape frame still fails the native bitstream scan.
	// Only locally-patched or concealed files (whose terminators are clean and
	// whose AlacBroken tag may be disabled or absent) need DB FrameIndices hints
	// when no AlacRepaired tag is present on disk.
	return !dmg.Untouched()
}

func challengeCoversPackets(ch *ammp4.ALACTrackChallenge, pkts []int) bool {
	if ch == nil || len(pkts) == 0 {
		return true
	}
	seen := make(map[int]struct{}, len(ch.Frames)+len(ch.UnsupportedFrames))
	for _, fr := range ch.Frames {
		seen[fr.Pkt0] = struct{}{}
	}
	for _, p := range ch.UnsupportedFrames {
		seen[p] = struct{}{}
	}
	for _, p := range pkts {
		if _, ok := seen[p]; !ok {
			return false
		}
	}
	return true
}

// ExtractALACRepairChallenge inspects path's native on-disk ALAC state
// (bitstream terminators/padding, AlacBroken tag, and AlacRepaired tag) before
// deciding whether persisted DB FrameIndices hints should be passed.
//
// Already-repaired files carrying stale DB FrameIndices reconcile locally
// without triggering redundant remote repair requests, while genuine
// unflagged/stealth damage is still detected when AlacRepaired is absent or
// the native scan finds damage.
func ExtractALACRepairChallenge(ctx context.Context, path string, dbDmg *domain.ALACDamage) (*ammp4.ALACTrackChallenge, error) {
	ch, _, err := ExtractALACRepairChallengeWithReceipt(ctx, path, dbDmg, nil)
	return ch, err
}

// ExtractALACRepairChallengeWithReceipt behaves like ExtractALACRepairChallenge
// and additionally verifies any persisted mark=clear repair receipt in meta
// when native on-disk damage is absent and DB carries stealth FrameIndices
// hints. matchedReceipt is true only when on-disk size, mod_time_ns, clean
// native state, complete frame coverage, and the SHA-256 of the hinted frames'
// on-disk (Pkt0, TargetSample, OrigL, OrigR) samples all match the receipt.
func ExtractALACRepairChallengeWithReceipt(ctx context.Context, path string, dbDmg *domain.ALACDamage, meta MetaStore) (*ammp4.ALACTrackChallenge, bool, error) {
	nativeCh, err := ammp4.ExtractALACTrackChallengeFile(ctx, path, ammp4.ALACDamageProbeOptions{})
	if err != nil {
		return nil, false, err
	}
	repairedOnDisk, _ := parseDiskAlacRepairedVia(nativeCh.Tags)
	if nativeCh.HasDamage() {
		if !repairedOnDisk && needsDBFrameHints(dbDmg) {
			if hints := damagedPacketsFromDamage(dbDmg); len(hints) > 0 && !challengeCoversPackets(nativeCh, hints) {
				ch, err := ammp4.ExtractALACTrackChallengeFile(ctx, path, ammp4.ALACDamageProbeOptions{
					DamagedPackets: hints,
				})
				return ch, false, err
			}
		}
		return nativeCh, false, nil
	}
	if alacrepair.HasUnrepairedChallengeEvidence(nativeCh) {
		return nativeCh, false, nil
	}
	if repairedOnDisk {
		return nativeCh, false, nil
	}
	if needsDBFrameHints(dbDmg) {
		if hints := damagedPacketsFromDamage(dbDmg); len(hints) > 0 {
			hintedCh, err := ammp4.ExtractALACTrackChallengeFile(ctx, path, ammp4.ALACDamageProbeOptions{
				DamagedPackets: hints,
			})
			if err != nil {
				return nil, false, err
			}
			if receiptMatchesHintedChallenge(ctx, meta, path, dbDmg, hintedCh) {
				return nativeCh, true, nil
			}
			return hintedCh, false, nil
		}
	}
	return nativeCh, false, nil
}

func (t *ALACRepairTool) Probe(ctx context.Context, opts Options, onProgress func(RunProgress)) (ProbeSummary, error) {
	scope := opts.EffectiveScope()
	cands, err := t.collectCandidates(ctx, opts)
	if err != nil {
		return ProbeSummary{}, err
	}
	started := time.Now().UTC()
	summary := ProbeSummary{
		Scope: scope,
	}
	total := len(cands)
	if total == 0 {
		doneAt := time.Now().UTC()
		summary.CompletedAt = &doneAt
		return summary, nil
	}

	var (
		mu        sync.Mutex
		processed atomic.Int64
	)
	meta, _ := t.Store.(MetaStore)
	jobsCh := make(chan alacRepairCandidate, min(total, alacRepairProbeWorkers*2))
	workers := min(alacRepairProbeWorkers, total)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for cand := range jobsCh {
				if ctx.Err() != nil {
					return
				}
				info, statErr := os.Stat(cand.path)
				if statErr != nil {
					mu.Lock()
					summary.Scanned++
					summary.Missing++
					mu.Unlock()
					reportProbeProgress(onProgress, int(processed.Add(1)), total, cand.path, &started)
					continue
				}
				var dbDmg *domain.ALACDamage
				if cand.dbFile != nil {
					dbDmg = cand.dbFile.ALACDamage
				}
				ch, _, probeErr := ExtractALACRepairChallengeWithReceipt(ctx, cand.path, dbDmg, meta)
				mu.Lock()
				summary.Scanned++
				if probeErr != nil {
					if errors.Is(probeErr, ammp4.ErrALACNotFound) {
						summary.Compliant++
					} else {
						summary.Unsupported++
					}
				} else if !ch.HasDamage() {
					if alacrepair.HasUnrepairedChallengeEvidence(ch) {
						summary.DamagedSources++
						summary.Unsupported++
					} else {
						summary.Compliant++
					}
				} else {
					summary.DamagedSources++
					hasISRC := hasValidTagISRC(ch.Tags)
					if hasISRC && ch.CanMarkAllRepaired() && (dbDmg == nil || dbDmg.DamagedEscapeFrames <= len(ch.Frames)) {
						summary.Actionable++
						summary.EstimatedBytes += info.Size()
					} else {
						summary.Unsupported++
					}
					if len(summary.DamagedFiles) < MaxProbePreviewFiles {
						indices := make([]int, 0, len(ch.Frames))
						for _, fr := range ch.Frames {
							indices = append(indices, fr.Pkt0+1)
						}
						summary.DamagedFiles = append(summary.DamagedFiles, ProbeDamagedFile{
							Path:                cand.path,
							DamagedEscapeFrames: len(ch.Frames),
							Concealed:           ch.Concealed,
							SampleRate:          int(ch.Params.SampleRate),
							FrameIndices:        indices,
							SamplesPerFrame:     ch.Params.MaxSamplesPerFrame,
						})
					}
				}
				mu.Unlock()
				reportProbeProgress(onProgress, int(processed.Add(1)), total, cand.path, &started)
			}
		}()
	}

	for _, c := range cands {
		select {
		case <-ctx.Done():
			close(jobsCh)
			wg.Wait()
			return summary, ctx.Err()
		case jobsCh <- c:
		}
	}
	close(jobsCh)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return summary, err
	}

	sort.Slice(summary.DamagedFiles, func(i, j int) bool {
		return summary.DamagedFiles[i].Path < summary.DamagedFiles[j].Path
	})
	doneAt := time.Now().UTC()
	summary.CompletedAt = &doneAt
	if t.Logger != nil {
		t.Logger.Info("alac repair scan completed",
			"scope", summary.Scope, "dir", strings.TrimSpace(opts.Dir),
			"scanned", summary.Scanned, "actionable", summary.Actionable,
			"compliant", summary.Compliant, "unsupported", summary.Unsupported,
			"missing", summary.Missing, "duration_ms", doneAt.Sub(started).Milliseconds())
	}
	return summary, nil
}

func (t *ALACRepairTool) Run(ctx context.Context, opts Options, onProgress func(RunProgress)) (RunSummary, error) {
	if t.Config == nil {
		return RunSummary{}, errors.New("alac repair tool config is unavailable")
	}
	dlCfg := t.Config().Download
	if !dlCfg.ALACRepairRemoteActive() {
		return RunSummary{}, errors.New("remote exact ALAC repair is not enabled or endpoint URL is empty")
	}

	var client *alacrepair.Client
	var err error
	if t.ClientFactory != nil {
		client, err = t.ClientFactory(dlCfg)
	} else {
		client, err = alacrepair.NewClient(alacrepair.Config{
			Endpoint: dlCfg.ALACRepairRemoteURL,
			Token:    dlCfg.ALACRepairRemoteToken,
			Timeout:  dlCfg.ALACRepairRemoteTimeout(),
		})
	}
	if err != nil {
		return RunSummary{}, err
	}

	cands, err := t.collectCandidates(ctx, opts)
	if err != nil {
		return RunSummary{}, err
	}
	started := time.Now().UTC()
	summary := RunSummary{}
	total := len(cands)
	scope := opts.EffectiveScope()
	markMode := dlCfg.EffectiveALACRepairRemoteMark()
	if total == 0 {
		doneAt := time.Now().UTC()
		summary.CompletedAt = &doneAt
		if t.Logger != nil {
			t.Logger.Info("alac repair run finished",
				"scope", scope, "dir", strings.TrimSpace(opts.Dir),
				"candidates", 0, "migrated", 0, "skipped", 0, "failed", 0, "duration_ms", 0)
		}
		return summary, nil
	}

	preserveMtime := opts.EffectivePreserveModTime()
	markRepaired := markMode == config.ALACRepairRemoteMarkRepaired
	if t.Logger != nil {
		t.Logger.Info("alac repair run started",
			"scope", scope, "dir", strings.TrimSpace(opts.Dir),
			"candidates", total, "mark", markMode, "preserve_mtime", preserveMtime)
	}
	workers := t.Concurrency
	if workers <= 0 {
		workers = alacRepairRunWorkers
	}
	workers = min(workers, total)

	var (
		mu        sync.Mutex
		processed atomic.Int64
		seenRefs  = map[domain.ResourceRef]bool{}
	)
	meta, _ := t.Store.(MetaStore)
	recordAffected := func(refs ...domain.ResourceRef) {
		for _, ref := range refs {
			if ref.Kind == "" || ref.ID == "" || seenRefs[ref] {
				continue
			}
			seenRefs[ref] = true
			summary.affectedRefs = append(summary.affectedRefs, ref)
		}
	}
	jobsCh := make(chan alacRepairCandidate, min(total, workers*2))
	var wg sync.WaitGroup

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for cand := range jobsCh {
				if ctx.Err() != nil {
					return
				}
				applyOpts := ammp4.ALACExactRepairOptions{
					ClearAlacBroken: true,
					PreserveModTime: preserveMtime,
				}
				if markRepaired {
					applyOpts.SetAlacRepairedTag = "auto"
				}
				var (
					outcome        alacrepair.RepairOutcome
					repairErr      error
					origSize       int64
					writtenBytes   int64
					repairedRefs   []domain.ResourceRef
					reconciledRefs []domain.ResourceRef
					activeRun      bool
					staleCandidate bool
				)
				trackStart := time.Now()
				unlock, lockErr := media.LockOutputPath(ctx, cand.path)
				if lockErr != nil {
					repairErr = lockErr
				} else {
					if beforeInfo, sErr := os.Stat(cand.path); sErr == nil {
						origSize = beforeInfo.Size()
					}
					if cand.dbFile != nil && t.Store != nil {
						if err := t.Store.RefuseActiveRun(ctx, cand.dbFile.Key.OwnerKind, cand.dbFile.Key.OwnerID); err != nil {
							if errors.Is(err, db.ErrRunActive) {
								activeRun = true
							} else {
								repairErr = err
							}
						}
						if !activeRun && repairErr == nil {
							fresh, found, err := t.Store.GetDoneFile(ctx, cand.dbFile.Key)
							if err != nil {
								repairErr = err
							} else if !found || fresh.StoredPath != cand.dbFile.StoredPath || fresh.CompletedAt != cand.dbFile.CompletedAt || (scope == ScopeDB && !fresh.ALACDamage.HasEscapeDamage()) {
								staleCandidate = true
							} else {
								freshCopy := fresh
								cand.dbFile = &freshCopy
							}
						}
					}
					if !activeRun && !staleCandidate && repairErr == nil {
						var dbDmg *domain.ALACDamage
						if cand.dbFile != nil {
							dbDmg = cand.dbFile.ALACDamage
						}
						var ch *ammp4.ALACTrackChallenge
						ch, _, repairErr = ExtractALACRepairChallengeWithReceipt(ctx, cand.path, dbDmg, meta)
						if repairErr == nil {
							trackApplyOpts := applyOpts
							if dbDmg != nil && dbDmg.DamagedEscapeFrames > len(ch.Frames) {
								trackApplyOpts.SetAlacRepairedTag = ""
								trackApplyOpts.ClearAlacBroken = false
							}
							outcome, repairErr = client.RepairChallenge(
								ctx,
								cand.path,
								ch,
								alacrepair.TrackMetadata{},
								trackApplyOpts,
							)
						}
						if repairErr == nil && outcome.Status == "matched" && dbDmg != nil && dbDmg.DamagedEscapeFrames > outcome.RepairedFrames {
							outcome.Partial = true
							outcome.Status = "unsupported"
							outcome.Reason = fmt.Sprintf("partial repair: repaired %d of %d damaged escape frames", outcome.RepairedFrames, dbDmg.DamagedEscapeFrames)
						}
						switch {
						case repairErr == nil && outcome.Status == "matched" && !outcome.Partial && outcome.UnsupportedFrames == 0:
							if info, sErr := os.Stat(cand.path); sErr == nil {
								writtenBytes = info.Size()
								repairedRefs = t.syncDBRepaired(ctx, cand, outcome, markRepaired, info)
							}
						case repairErr == nil && outcome.Status == "clean" && cand.dbFile != nil && cand.dbFile.ALACDamage.HasEscapeDamage():
							if info, sErr := os.Stat(cand.path); sErr == nil {
								reconciledRefs = t.reconcileDBClean(ctx, cand, markRepaired, client.EndpointHost(), info.Size())
							}
						}
					}
					unlock()
				}
				trackDurMS := time.Since(trackStart).Milliseconds()
				var cancelledItem bool
				mu.Lock()
				switch {
				case activeRun:
					summary.Skipped++
					if t.Logger != nil {
						t.Logger.Info("alac repair: track skipped",
							"path", cand.path, "status", "active_run", "reason", "record has an active run",
							"duration_ms", trackDurMS)
					}
				case staleCandidate:
					summary.Skipped++
					if t.Logger != nil {
						t.Logger.Info("alac repair: track skipped",
							"path", cand.path, "status", "stale", "reason", "file state changed",
							"duration_ms", trackDurMS)
					}
				case repairErr == nil && outcome.Status == "matched" && !outcome.Partial && outcome.UnsupportedFrames == 0:
					summary.Migrated++
					summary.migratedSourceBytes += origSize
					summary.BytesWritten += writtenBytes
					recordAffected(repairedRefs...)
					if t.OnRepaired != nil && len(repairedRefs) > 0 {
						summary.recordChangesEmitted = true
					}
					if t.Logger != nil {
						t.Logger.Info("alac repair: track repaired",
							"path", cand.path, "repaired_frames", outcome.RepairedFrames,
							"mark", markMode, "via", outcome.EndpointHost,
							"request_id", outcome.RequestID, "duration_ms", trackDurMS)
					}
				case repairErr != nil && errors.Is(repairErr, context.Canceled):
					// Cancelled mid-file; do not count as failed or pollute LastError.
					cancelledItem = true
				case errors.Is(repairErr, ammp4.ErrALACNotFound),
					errors.Is(repairErr, alacrepair.ErrMissingISRC),
					(repairErr == nil && outcome.Status != "matched"):
					summary.Skipped++
					recordAffected(reconciledRefs...)
					if t.OnRepaired != nil && len(reconciledRefs) > 0 {
						summary.recordChangesEmitted = true
					}
					if t.Logger != nil {
						status := outcome.Status
						reason := outcome.Reason
						if errors.Is(repairErr, alacrepair.ErrMissingISRC) {
							status = "missing_isrc"
							reason = repairErr.Error()
						} else if errors.Is(repairErr, ammp4.ErrALACNotFound) {
							status = "not_alac"
							reason = repairErr.Error()
						}
						t.Logger.Info("alac repair: track skipped",
							"path", cand.path, "status", status, "reason", reason,
							"request_id", outcome.RequestID, "duration_ms", trackDurMS)
					}
				default:
					summary.Failed++
					if summary.LastError == "" && repairErr != nil {
						summary.LastError = repairErr.Error()
					}
					if t.Logger != nil {
						t.Logger.Warn("alac repair: track failed",
							"path", cand.path, "status", outcome.Status, "reason", outcome.Reason,
							"request_id", outcome.RequestID, "duration_ms", trackDurMS, "error", repairErr)
					}
				}
				migrated, skipped, failed, bytesDone := summary.Migrated, summary.Skipped, summary.Failed, summary.BytesWritten
				mu.Unlock()

				if onProgress != nil && !cancelledItem {
					p := int(processed.Add(1))
					onProgress(RunProgress{
						Phase:       "repairing",
						Processed:   p,
						Total:       total,
						Migrated:    migrated,
						Skipped:     skipped,
						Failed:      failed,
						BytesDone:   bytesDone,
						CurrentItem: filepath.Base(cand.path),
						StartedAt:   &started,
					})
				}
			}
		}()
	}

	for _, c := range cands {
		select {
		case <-ctx.Done():
			close(jobsCh)
			wg.Wait()
			summary.Cancelled = true
			return summary, ctx.Err()
		case jobsCh <- c:
		}
	}
	close(jobsCh)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		summary.Cancelled = true
		return summary, err
	}

	doneAt := time.Now().UTC()
	summary.DurationMS = doneAt.Sub(started).Milliseconds()
	summary.CompletedAt = &doneAt
	if t.Logger != nil {
		t.Logger.Info("alac repair run finished",
			"scope", scope, "dir", strings.TrimSpace(opts.Dir),
			"migrated", summary.Migrated, "skipped", summary.Skipped,
			"failed", summary.Failed, "duration_ms", summary.DurationMS)
	}
	return summary, nil
}

func hasValidTagISRC(tags ammp4.TrackTags) bool {
	for k, v := range tags.Custom {
		if strings.EqualFold(k, "ISRC") {
			if _, ok := alacrepair.NormalizeISRC(v); ok {
				return true
			}
		}
	}
	for k, vals := range tags.MultiCustom {
		if strings.EqualFold(k, "ISRC") {
			for _, v := range vals {
				if _, ok := alacrepair.NormalizeISRC(v); ok {
					return true
				}
			}
		}
	}
	return false
}

func buildRemoteRepairedDamage(prev *domain.ALACDamage, outcome alacrepair.RepairOutcome, now time.Time) *domain.ALACDamage {
	var next *domain.ALACDamage
	if prev != nil {
		next = prev.Clone()
	} else {
		next = &domain.ALACDamage{
			DamagedEscapeFrames: outcome.RepairedFrames,
			FrameIndices:        append([]int(nil), outcome.FrameIndices1Based...),
			SamplesPerFrame:     outcome.SamplesPerFrame,
		}
	}
	if next.DamagedEscapeFrames == 0 && outcome.RepairedFrames > 0 {
		next.DamagedEscapeFrames = outcome.RepairedFrames
	}
	next.Concealed = false
	next.RemoteRepaired = true
	next.RepairedAt = now.UTC().Format(time.RFC3339)
	next.RepairedVia = outcome.EndpointHost
	return next
}

func (t *ALACRepairTool) syncDBRepaired(ctx context.Context, cand alacRepairCandidate, outcome alacrepair.RepairOutcome, markRepaired bool, info os.FileInfo) []domain.ResourceRef {
	if t.Store == nil || info == nil || outcome.Status != "matched" || outcome.Partial || outcome.UnsupportedFrames > 0 {
		return nil
	}
	// The audio file was already atomically repaired on disk; detach context
	// cancellation so concurrent cancel does not leave amdl.db stale.
	dbCtx := context.WithoutCancel(ctx)
	meta, _ := t.Store.(MetaStore)
	if !markRepaired {
		SaveALACRepairReceipt(dbCtx, meta, cand.path, info, outcome)
	}
	now := time.Now().UTC()
	newSize := info.Size()
	var nextDmg *domain.ALACDamage
	if markRepaired {
		var prev *domain.ALACDamage
		if cand.dbFile != nil {
			prev = cand.dbFile.ALACDamage
		}
		nextDmg = buildRemoteRepairedDamage(prev, outcome, now)
	}
	if cand.dbFile != nil {
		// DB-sourced candidates MUST use versioned CompletedAt matching and
		// never fall back to unversioned path-based updates on version conflict.
		ok, err := t.Store.UpdateFileALACDamage(dbCtx, *cand.dbFile, nextDmg, newSize, now)
		if err != nil {
			if t.Logger != nil {
				t.Logger.Warn("alac repair: sync DB state failed", "path", cand.path, "error", err)
			}
			return nil
		}
		DeleteALACRepairReceipt(dbCtx, meta, cand.path)
		if ok {
			ref := domain.ResourceRef{Kind: cand.dbFile.Key.OwnerKind, ID: cand.dbFile.Key.OwnerID}
			if t.OnRepaired != nil {
				t.OnRepaired(ref)
			}
			return []domain.ResourceRef{ref}
		}
		return nil
	}
	refs, err := t.Store.UpdateFileALACDamageByPath(dbCtx, cand.path, nextDmg, newSize, now)
	if err != nil {
		if t.Logger != nil {
			t.Logger.Warn("alac repair: sync DB state failed", "path", cand.path, "error", err)
		}
		return nil
	}
	DeleteALACRepairReceipt(dbCtx, meta, cand.path)
	if t.OnRepaired != nil {
		for _, ref := range refs {
			t.OnRepaired(ref)
		}
	}
	return refs
}

func (t *ALACRepairTool) reconcileDBClean(ctx context.Context, cand alacRepairCandidate, markRepaired bool, fallbackVia string, newSize int64) []domain.ResourceRef {
	if t.Store == nil || cand.dbFile == nil || !cand.dbFile.ALACDamage.HasEscapeDamage() {
		return nil
	}
	dbCtx := context.WithoutCancel(ctx)
	meta, _ := t.Store.(MetaStore)
	now := time.Now().UTC()
	nextDmg := ReconcileCleanALACDamage(cand.path, cand.dbFile.ALACDamage, markRepaired, fallbackVia, now)
	ok, err := t.Store.UpdateFileALACDamage(dbCtx, *cand.dbFile, nextDmg, newSize, now)
	if err != nil {
		if t.Logger != nil {
			t.Logger.Warn("alac repair: reconcile clean DB state failed", "path", cand.path, "error", err)
		}
		return nil
	}
	DeleteALACRepairReceipt(dbCtx, meta, cand.path)
	if ok {
		ref := domain.ResourceRef{Kind: cand.dbFile.Key.OwnerKind, ID: cand.dbFile.Key.OwnerID}
		if t.OnRepaired != nil {
			t.OnRepaired(ref)
		}
		return []domain.ResourceRef{ref}
	}
	return nil
}

// ReconcileCleanALACDamage builds the DB alac_damage value for a file that is
// already clean on disk while amdl.db still holds stale escape-frame damage.
// When markRepaired is true and the file carries an AlacRepaired tag from an
// earlier remote repair, RemoteRepaired is preserved; otherwise alac_damage is
// cleared to nil.
func ReconcileCleanALACDamage(path string, prev *domain.ALACDamage, markRepaired bool, fallbackVia string, now time.Time) *domain.ALACDamage {
	if !markRepaired {
		return nil
	}
	hasTag, via := readDiskAlacRepairedVia(path)
	if !hasTag {
		return nil
	}
	if via == "" {
		via = fallbackVia
	}
	var next *domain.ALACDamage
	if prev != nil {
		next = prev.Clone()
	} else {
		next = &domain.ALACDamage{}
	}
	next.Concealed = false
	next.RemoteRepaired = true
	next.RepairedAt = now.UTC().Format(time.RFC3339)
	next.RepairedVia = via
	return next
}

func readDiskAlacRepairedVia(path string) (found bool, via string) {
	f, err := os.Open(path)
	if err != nil {
		return false, ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, ""
	}
	tags, err := ammp4.ReadTags(f, info.Size())
	if err != nil {
		return false, ""
	}
	return parseDiskAlacRepairedVia(tags)
}

func parseDiskAlacRepairedVia(tags ammp4.TrackTags) (found bool, via string) {
	parseVal := func(v string) (bool, string) {
		if strings.TrimSpace(v) == "" {
			return false, ""
		}
		for _, part := range strings.Split(v, ";") {
			part = strings.TrimSpace(part)
			if val, ok := strings.CutPrefix(part, "via="); ok {
				return true, strings.TrimSpace(val)
			}
		}
		return true, ""
	}
	for k, v := range tags.Custom {
		if strings.EqualFold(k, "AlacRepaired") {
			if ok, via := parseVal(v); ok {
				return true, via
			}
		}
	}
	for k, vals := range tags.MultiCustom {
		if strings.EqualFold(k, "AlacRepaired") {
			for _, v := range vals {
				if ok, via := parseVal(v); ok {
					return true, via
				}
			}
		}
	}
	return false, ""
}

func reportProbeProgress(onProgress func(RunProgress), processed, total int, path string, started *time.Time) {
	if onProgress == nil {
		return
	}
	onProgress(RunProgress{
		Phase:       "scanning",
		Processed:   processed,
		Total:       total,
		CurrentItem: filepath.Base(path),
		StartedAt:   started,
	})
}
