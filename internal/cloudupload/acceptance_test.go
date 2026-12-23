package cloudupload_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/cloudupload"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/usertoken"

	"github.com/SyngUp/amcore-hiro-go/ampapi/library"
	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// --- Synthetic audio & artwork fixtures (pure Go, zero ffmpeg) ---

func makeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8((x * 255) / max(1, w)), G: uint8((y * 255) / max(1, h)), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func mp4Box(tag string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], tag)
	copy(out[8:], payload)
	return out
}

func makeTaggedM4A(t *testing.T, codec4CC string, mdatPayload []byte, tags ammp4.TrackTags) []byte {
	t.Helper()
	ftyp := mp4Box("ftyp", []byte("M4A \x00\x00\x00\x00M4A isom"))
	// mvhd v0 (100 bytes payload): timescale=44100 at offset 12, duration=441000 (10s) at offset 16.
	mvhdPayload := make([]byte, 100)
	binary.BigEndian.PutUint32(mvhdPayload[12:16], 44100)
	binary.BigEndian.PutUint32(mvhdPayload[16:20], 441000)
	mvhd := mp4Box("mvhd", mvhdPayload)

	var stsdPayload bytes.Buffer
	stsdPayload.Write(make([]byte, 4))
	_ = binary.Write(&stsdPayload, binary.BigEndian, uint32(1))
	sampleEntry := make([]byte, 28)
	binary.BigEndian.PutUint16(sampleEntry[16:18], 2)
	binary.BigEndian.PutUint16(sampleEntry[18:20], 16)
	binary.BigEndian.PutUint32(sampleEntry[24:28], 44100<<16)
	stsdPayload.Write(mp4Box(codec4CC, sampleEntry))
	stsd := mp4Box("stsd", stsdPayload.Bytes())

	stcoPayload := make([]byte, 12)
	binary.BigEndian.PutUint32(stcoPayload[4:8], 1)
	stco := mp4Box("stco", stcoPayload)

	mdhdPayload := make([]byte, 24)
	binary.BigEndian.PutUint32(mdhdPayload[12:16], 44100)
	binary.BigEndian.PutUint32(mdhdPayload[16:20], 441000)
	mdhd := mp4Box("mdhd", mdhdPayload)

	stbl := mp4Box("stbl", append(stsd, stco...))
	minf := mp4Box("minf", stbl)
	mdia := mp4Box("mdia", append(mdhd, minf...))
	trak := mp4Box("trak", mdia)
	udta := ammp4.BuildUdtaMetaBox(tags)
	moov := mp4Box("moov", append(append(mvhd, trak...), udta...))
	mdat := mp4Box("mdat", mdatPayload)

	stcoIdx := bytes.Index(moov, []byte("stco"))
	mdatStart := uint32(len(ftyp) + len(moov) + 8)
	binary.BigEndian.PutUint32(moov[stcoIdx+12:stcoIdx+16], mdatStart)
	return append(append(ftyp, moov...), mdat...)
}

func makeMinimalFLAC(t *testing.T, title, artist, album string, coverJPEG []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("fLaC")

	// STREAMINFO (34 bytes): sampleRate=44100 (20 bits), channels=2 (3 bits: 1), bps=16 (5 bits: 15), totalSamples=441000 (36 bits)
	si := make([]byte, 34)
	binary.BigEndian.PutUint16(si[0:2], 4096)
	binary.BigEndian.PutUint16(si[2:4], 4096)
	sr := uint64(44100)
	ch := uint64(1)   // 2 - 1
	bps := uint64(15) // 16 - 1
	samples := uint64(441000)
	packed := (sr << 44) | (ch << 41) | (bps << 36) | samples
	binary.BigEndian.PutUint64(si[10:18], packed)
	buf.Write([]byte{0x00, 0x00, 0x00, 34})
	buf.Write(si)

	// VORBIS_COMMENT
	var vc bytes.Buffer
	vendor := "amdl-test"
	_ = binary.Write(&vc, binary.LittleEndian, uint32(len(vendor)))
	vc.WriteString(vendor)
	comments := []string{"TITLE=" + title, "ARTIST=" + artist, "ALBUM=" + album, "DATE=2025", "TRACKNUMBER=3"}
	_ = binary.Write(&vc, binary.LittleEndian, uint32(len(comments)))
	for _, c := range comments {
		_ = binary.Write(&vc, binary.LittleEndian, uint32(len(c)))
		vc.WriteString(c)
	}
	vcBytes := vc.Bytes()
	vcFlag := byte(4)
	if len(coverJPEG) == 0 {
		vcFlag |= 0x80
	}
	buf.Write([]byte{vcFlag, byte(len(vcBytes) >> 16), byte(len(vcBytes) >> 8), byte(len(vcBytes))})
	buf.Write(vcBytes)

	if len(coverJPEG) > 0 {
		var pic bytes.Buffer
		_ = binary.Write(&pic, binary.BigEndian, uint32(3)) // front cover
		mime := "image/jpeg"
		_ = binary.Write(&pic, binary.BigEndian, uint32(len(mime)))
		pic.WriteString(mime)
		_ = binary.Write(&pic, binary.BigEndian, uint32(0)) // desc
		_ = binary.Write(&pic, binary.BigEndian, uint32(0))
		_ = binary.Write(&pic, binary.BigEndian, uint32(0))
		_ = binary.Write(&pic, binary.BigEndian, uint32(0))
		_ = binary.Write(&pic, binary.BigEndian, uint32(0))
		_ = binary.Write(&pic, binary.BigEndian, uint32(len(coverJPEG)))
		pic.Write(coverJPEG)
		pb := pic.Bytes()
		buf.Write([]byte{0x80 | 6, byte(len(pb) >> 16), byte(len(pb) >> 8), byte(len(pb))})
		buf.Write(pb)
	}
	// Minimal frame sync bytes
	buf.Write([]byte{0xff, 0xf8, 0x69, 0x0c, 0x00, 0x00})
	return buf.Bytes()
}

// --- Test Fakes ---

type fakeAccounts struct {
	mu       sync.Mutex
	accounts []domain.Account
}

func (f *fakeAccounts) List(context.Context) ([]domain.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.Account(nil), f.accounts...), nil
}

type fakeTokens struct {
	mu     sync.Mutex
	tokens map[string]usertoken.Token
}

func (f *fakeTokens) NativeAccountToken(_ context.Context, accountID string) (usertoken.Token, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tok, ok := f.tokens[accountID]
	if !ok || tok.Value == "" {
		return usertoken.Token{}, cloudupload.ErrAccountUnavailable
	}
	if tok.Source != usertoken.SourceWrapper {
		return usertoken.Token{}, cloudupload.ErrManualTokenForbidden
	}
	return tok, nil
}

type fakeCloudClient struct {
	mu              sync.Mutex
	nextID          uint32
	rev             uint32
	tracks          map[uint32]cloudlibrary.TrackItem
	deletedSinceRev map[uint32][]uint32
	uploads         []cloudlibrary.UploadRequest
	edits           [][]cloudlibrary.TrackEdit
	deletes         [][]uint32
	uploadErrFn     func(req cloudlibrary.UploadRequest) error
}

func newFakeCloudClient() *fakeCloudClient {
	return &fakeCloudClient{
		nextID:          1000,
		rev:             100,
		tracks:          map[uint32]cloudlibrary.TrackItem{},
		deletedSinceRev: map[uint32][]uint32{},
	}
}

func (f *fakeCloudClient) Upload(_ context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads = append(f.uploads, req)
	if f.uploadErrFn != nil {
		if err := f.uploadErrFn(req); err != nil {
			return nil, err
		}
	}
	f.nextID++
	f.rev++
	id := f.nextID
	ulid := fmt.Sprintf("i.UL%d", id)
	f.tracks[id] = cloudlibrary.TrackItem{
		CloudID:     id,
		UniversalID: ulid,
		Title:       req.Metadata.Title,
		Artist:      req.Metadata.Artist,
		Album:       req.Metadata.Album,
		AlbumArtist: req.Metadata.AlbumArtist,
		DurationMS:  uint32(req.Metadata.DurationMS),
		FileSize:    uint32(len(req.Audio)),
		Format:      string(req.Metadata.Format),
		SampleRate:  uint32(req.Metadata.SampleRate),
		BitRateKbps: uint16(req.Metadata.BitRateKbps),
		MatchStatus: 3,
		Available:   1,
	}
	return &cloudlibrary.UploadResult{
		CloudID:       id,
		UniversalID:   ulid,
		PersistentID:  req.Metadata.PersistentID,
		UploadedBytes: len(req.Audio),
		ArtworkBytes:  len(req.Artwork),
		MatchStatus:   3,
		Available:     1,
		DAAPRevision:  f.rev,
	}, nil
}

func (f *fakeCloudClient) ListTracks(context.Context) ([]cloudlibrary.TrackItem, uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]cloudlibrary.TrackItem, 0, len(f.tracks))
	for _, tr := range f.tracks {
		out = append(out, tr)
	}
	return out, f.rev, nil
}

func (f *fakeCloudClient) ListTracksDelta(_ context.Context, sinceRevision uint32) (cloudlibrary.TrackDelta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if sinceRevision == 0 {
		out := make([]cloudlibrary.TrackItem, 0, len(f.tracks))
		for _, tr := range f.tracks {
			out = append(out, tr)
		}
		return cloudlibrary.TrackDelta{Tracks: out, Revision: f.rev, IsDelta: false}, nil
	}
	var deleted []uint32
	for r, ids := range f.deletedSinceRev {
		if r > sinceRevision {
			deleted = append(deleted, ids...)
		}
	}
	out := make([]cloudlibrary.TrackItem, 0, len(f.tracks))
	for _, tr := range f.tracks {
		out = append(out, tr)
	}
	return cloudlibrary.TrackDelta{Tracks: out, DeletedIDs: deleted, Revision: f.rev, IsDelta: true}, nil
}

func (f *fakeCloudClient) EditTracks(_ context.Context, edits []cloudlibrary.TrackEdit) (uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits = append(f.edits, append([]cloudlibrary.TrackEdit(nil), edits...))
	f.rev++
	for _, e := range edits {
		tr, ok := f.tracks[e.CloudID]
		if !ok {
			continue
		}
		if e.Title != nil {
			tr.Title = *e.Title
		}
		if e.Artist != nil {
			tr.Artist = *e.Artist
		}
		f.tracks[e.CloudID] = tr
	}
	return f.rev, nil
}

func (f *fakeCloudClient) DeleteTracks(_ context.Context, cloudIDs []uint32, mode cloudlibrary.DeleteMode) (uint32, error) {
	if _, ok := mode.WireValue(); !ok {
		return 0, cloudlibrary.ErrInvalidRequest
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes = append(f.deletes, append([]uint32(nil), cloudIDs...))
	f.rev++
	for _, id := range cloudIDs {
		delete(f.tracks, id)
	}
	f.deletedSinceRev[f.rev] = append(f.deletedSinceRev[f.rev], cloudIDs...)
	return f.rev, nil
}

func (f *fakeCloudClient) simulateExternalDelete(cloudID uint32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rev++
	delete(f.tracks, cloudID)
	f.deletedSinceRev[f.rev] = append(f.deletedSinceRev[f.rev], cloudID)
}

type fakeCloudProvider struct {
	mu                  sync.Mutex
	clients             map[string]*fakeCloudClient
	seenPersistentLibID map[string][]string
}

func (p *fakeCloudProvider) CloudLibrary(accountID, persistentLibraryID string) (cloudupload.CloudClient, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cl, ok := p.clients[accountID]
	if !ok {
		return nil, cloudupload.ErrAccountNotFound
	}
	if p.seenPersistentLibID == nil {
		p.seenPersistentLibID = map[string][]string{}
	}
	p.seenPersistentLibID[accountID] = append(p.seenPersistentLibID[accountID], persistentLibraryID)
	return cl, nil
}

type fakeCatalog struct {
	mu               sync.Mutex
	songs            map[string]applemusic.Song       // key: storefront+":"+songID
	isrcSongs        map[string][]applemusic.Song     // key: storefront+":"+isrc
	albums           map[string]applemusic.Collection // key: storefront+":"+albumID
	playlists        map[string]applemusic.Collection // key: storefront+":"+playlistID
	coverBytes       []byte
	addedToLibrary   []string // "token:type:id"
	createdPlaylists []string
	playlistTracks   map[string][]string
}

func (c *fakeCatalog) SongMetadata(_ context.Context, storefront, songID string) (applemusic.Song, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.songs[storefront+":"+songID]; ok {
		return s, nil
	}
	return applemusic.Song{}, fmt.Errorf("not found: %s:%s", storefront, songID)
}

func (c *fakeCatalog) SongsByISRC(_ context.Context, storefront, isrc string) ([]applemusic.Song, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]applemusic.Song(nil), c.isrcSongs[storefront+":"+isrc]...), nil
}

func (c *fakeCatalog) Album(_ context.Context, storefront, albumID string) (applemusic.Collection, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if a, ok := c.albums[storefront+":"+albumID]; ok {
		return a, nil
	}
	return applemusic.Collection{}, fmt.Errorf("album not found: %s:%s", storefront, albumID)
}

func (c *fakeCatalog) Playlist(_ context.Context, storefront, playlistID, _ string) (applemusic.Collection, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p, ok := c.playlists[storefront+":"+playlistID]; ok {
		return p, nil
	}
	return applemusic.Collection{}, fmt.Errorf("playlist not found: %s:%s", storefront, playlistID)
}

func (c *fakeCatalog) FetchCover(_ context.Context, _ []string, _, _ string) ([]byte, error) {
	return c.coverBytes, nil
}

func (c *fakeCatalog) AddToLibrary(_ context.Context, token, resourceType, catalogID string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.addedToLibrary = append(c.addedToLibrary, token+":"+resourceType+":"+catalogID)
	return "i.CAT_" + catalogID, nil
}

func (c *fakeCatalog) CreatePlaylist(_ context.Context, _, name, _ string) (library.Item, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	pid := fmt.Sprintf("p.CREATED_%d", len(c.createdPlaylists)+1)
	c.createdPlaylists = append(c.createdPlaylists, name)
	if c.playlistTracks == nil {
		c.playlistTracks = map[string][]string{}
	}
	c.playlistTracks[pid] = nil
	return library.Item{ID: pid, Name: name}, nil
}

func (c *fakeCatalog) AddPlaylistTracks(_ context.Context, _, playlistID string, trackIDs []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.playlistTracks == nil {
		c.playlistTracks = map[string][]string{}
	}
	c.playlistTracks[playlistID] = append(c.playlistTracks[playlistID], trackIDs...)
	return nil
}

func (c *fakeCatalog) AllPlaylistTracks(_ context.Context, _, playlistID string) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.playlistTracks[playlistID]...), nil
}

type fakeMediaFetcher struct {
	mu           sync.Mutex
	requests     []cloudupload.FetchSongRequest
	createdPaths []string
	t            *testing.T
}

func (f *fakeMediaFetcher) FetchSongToDir(_ context.Context, req cloudupload.FetchSongRequest) (cloudupload.FetchSongResult, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()

	codec4CC := "mp4a"
	br := 256
	if req.Codec == "alac" {
		codec4CC = "alac"
		br = 900
	}
	audio := makeTaggedM4A(f.t, codec4CC, []byte("AUDIO_"+req.Song.ID+"_"+req.Codec), ammp4.TrackTags{
		Title:  req.Song.Name,
		Artist: req.Song.ArtistName,
		Album:  req.Song.AlbumName,
	})
	path := filepath.Join(req.Dir, req.Song.ID+"."+req.Codec+".m4a")
	if err := os.WriteFile(path, audio, 0o600); err != nil {
		return cloudupload.FetchSongResult{}, err
	}
	f.mu.Lock()
	f.createdPaths = append(f.createdPaths, path)
	f.mu.Unlock()
	return cloudupload.FetchSongResult{
		Path:        path,
		Codec:       req.Codec,
		Format:      cloudlibrary.FormatM4A,
		SampleRate:  44100,
		BitRateKbps: br,
	}, nil
}

type fakeLocalLibrary struct {
	mu       sync.Mutex
	requests []cloudupload.LocalSongRequest
	results  map[string]cloudupload.LocalSongResult
}

func (f *fakeLocalLibrary) EnsureLocalSong(_ context.Context, req cloudupload.LocalSongRequest) (cloudupload.LocalSongResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req)
	if res, ok := f.results[req.Song.ID]; ok {
		return res, nil
	}
	return cloudupload.LocalSongResult{FallbackTempOnly: true, FallbackReason: "no_local_fixture"}, nil
}

type fakeRefresher struct {
	mu       sync.Mutex
	accounts []string
}

func (f *fakeRefresher) TriggerIncremental(_ context.Context, accountID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accounts = append(f.accounts, accountID)
}

func waitJobTerminal(t *testing.T, svc *cloudupload.Service, jobID string) cloudupload.JobDetail {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		detail, err := svc.GetJob(t.Context(), jobID)
		if err != nil {
			t.Fatalf("GetJob(%s): %v", jobID, err)
		}
		switch detail.Status {
		case cloudupload.JobCompleted, cloudupload.JobFailed, cloudupload.JobCancelled:
			return detail
		}
		time.Sleep(15 * time.Millisecond)
	}
	detail, _ := svc.GetJob(t.Context(), jobID)
	t.Fatalf("timed out waiting for job %s (last status=%s): %+v", jobID, detail.Status, detail)
	return cloudupload.JobDetail{}
}

// --- Public Acceptance Tests ---

func TestLocalFileUploadProbesMetadataNormalizesArtworkAndDedupes(t *testing.T) {
	t.Parallel()

	store := dbtest.Open(t)
	hub := events.NewHub()
	usCloud := newFakeCloudClient()
	provider := &fakeCloudProvider{clients: map[string]*fakeCloudClient{"acct-us": usCloud}}
	refresher := &fakeRefresher{}

	svc := cloudupload.New(cloudupload.Deps{
		Store:        store,
		Hub:          hub,
		Accounts:     &fakeAccounts{accounts: []domain.Account{{ID: "acct-us", Region: "us", Enabled: true, State: domain.AccountActive}}},
		CloudClients: provider,
		Tokens:       &fakeTokens{tokens: map[string]usertoken.Token{"acct-us": {Account: "acct-us", Value: "tok-us", Source: usertoken.SourceWrapper}}},
		AppleLibrary: refresher,
		TempDir:      t.TempDir,
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	svc.Start(ctx)
	defer func() { _ = svc.Close() }()

	// Build a 1400x1400 JPEG cover (> 1200 max dimension) embedded into an AAC M4A and a FLAC file.
	bigJPEG := makeJPEG(t, 1400, 1400)
	dir := t.TempDir()
	m4aPath := filepath.Join(dir, "song1.m4a")
	m4aBytes := makeTaggedM4A(t, "mp4a", bytes.Repeat([]byte{0x11}, 512), ammp4.TrackTags{
		Title:       "Midnight City",
		Artist:      "Tokyo Artist",
		Album:       "Night Drive",
		AlbumArtist: "Tokyo Artist",
		Genre:       "Electronic",
		Date:        "2025-05-01",
		TrackNumber: 1,
		TrackTotal:  8,
		Pictures:    []ammp4.TrackPicture{{Format: ammp4.ImageJPEG, Data: bigJPEG}},
	})
	if err := os.WriteFile(m4aPath, m4aBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	flacPath := filepath.Join(dir, "song2.flac")
	if err := os.WriteFile(flacPath, makeMinimalFLAC(t, "Lossless Track", "Tokyo Artist", "Night Drive", bigJPEG), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. First upload succeeds, probes tags, normalizes artwork to <=1200x1200 PNG.
	job, err := svc.StartUpload(t.Context(), cloudupload.UploadRequest{
		AccountID: "acct-us",
		Paths:     []string{m4aPath, flacPath},
	})
	if err != nil {
		t.Fatalf("StartUpload: %v", err)
	}
	done := waitJobTerminal(t, svc, job.ID)
	if done.Status != cloudupload.JobCompleted || done.UploadedItems != 2 || done.FailedItems != 0 {
		t.Fatalf("job done = %+v", done)
	}

	usCloud.mu.Lock()
	if len(usCloud.uploads) != 2 {
		usCloud.mu.Unlock()
		t.Fatalf("cloud uploads = %d, want 2", len(usCloud.uploads))
	}
	u0, u1 := usCloud.uploads[0], usCloud.uploads[1]
	usCloud.mu.Unlock()

	if u0.Metadata.Title != "Midnight City" || u0.Metadata.Artist != "Tokyo Artist" || u0.Metadata.Album != "Night Drive" {
		t.Fatalf("m4a probed metadata = %+v", u0.Metadata)
	}
	if !u0.StrictAppleMP4Padding {
		t.Fatal("expected AAC M4A upload to default to StrictAppleMP4Padding=true")
	}
	if u1.Metadata.Title != "Lossless Track" || u1.Metadata.Format != cloudlibrary.FormatFLAC || u1.StrictAppleMP4Padding {
		t.Fatalf("flac upload = meta:%+v strictPad:%v", u1.Metadata, u1.StrictAppleMP4Padding)
	}
	// Verify artwork was normalized to PNG and downscaled to <=1200x1200.
	for i, art := range [][]byte{u0.Artwork, u1.Artwork} {
		if len(art) == 0 {
			t.Fatalf("upload[%d] missing normalized artwork", i)
		}
		img, err := png.Decode(bytes.NewReader(art))
		if err != nil {
			t.Fatalf("upload[%d] artwork is not valid PNG: %v", i, err)
		}
		b := img.Bounds()
		if b.Dx() > cloudupload.MaxArtworkDimension || b.Dy() > cloudupload.MaxArtworkDimension || b.Dx() == 0 {
			t.Fatalf("upload[%d] artwork dimensions = %dx%d, want <= %d", i, b.Dx(), b.Dy(), cloudupload.MaxArtworkDimension)
		}
	}

	// 2. Second identical upload without allow_duplicate must dedupe via ledger.
	job2, err := svc.StartUpload(t.Context(), cloudupload.UploadRequest{
		AccountID: "acct-us",
		Paths:     []string{m4aPath},
	})
	if err != nil {
		t.Fatalf("second StartUpload: %v", err)
	}
	done2 := waitJobTerminal(t, svc, job2.ID)
	if done2.Status != cloudupload.JobCompleted || done2.ReusedItems != 1 || done2.UploadedItems != 0 {
		t.Fatalf("expected dedupe hit, got %+v", done2)
	}
	if len(done2.Items) != 1 || done2.Items[0].Outcome != cloudupload.OutcomeReusedExisting {
		t.Fatalf("dedupe item = %+v", done2.Items)
	}

	// 3. Simulate external deletion in Music.app; delta reconciliation prunes ledger and re-uploads.
	firstCloudID := done.Items[0].CloudID
	usCloud.simulateExternalDelete(firstCloudID)
	job3, err := svc.StartUpload(t.Context(), cloudupload.UploadRequest{
		AccountID: "acct-us",
		Paths:     []string{m4aPath},
	})
	if err != nil {
		t.Fatalf("post-external-delete StartUpload: %v", err)
	}
	done3 := waitJobTerminal(t, svc, job3.ID)
	if done3.Status != cloudupload.JobCompleted || done3.UploadedItems != 1 {
		t.Fatalf("expected re-upload after external deletion, got %+v", done3)
	}

	// 4. DeleteTracks via AMDL prunes the ledger too.
	if _, err := svc.DeleteTracks(t.Context(), cloudupload.DeleteTracksRequest{
		AccountID: "acct-us",
		CloudIDs:  []uint32{done3.Items[0].CloudID},
		Mode:      "everywhere",
	}); err != nil {
		t.Fatalf("DeleteTracks: %v", err)
	}
	job4, err := svc.StartUpload(t.Context(), cloudupload.UploadRequest{
		AccountID: "acct-us",
		Paths:     []string{m4aPath},
	})
	if err != nil {
		t.Fatalf("post-DeleteTracks StartUpload: %v", err)
	}
	done4 := waitJobTerminal(t, svc, job4.ID)
	if done4.Status != cloudupload.JobCompleted || done4.UploadedItems != 1 {
		t.Fatalf("expected re-upload after DeleteTracks ledger prune, got %+v", done4)
	}

	refresher.mu.Lock()
	triggered := slices.Contains(refresher.accounts, "acct-us")
	refresher.mu.Unlock()
	if !triggered {
		t.Fatal("expected incremental Apple library refresh trigger for acct-us")
	}
}

func TestExplicitAccountGuardAndPersistentLibraryID(t *testing.T) {
	t.Parallel()

	store := dbtest.Open(t)
	usCloud := newFakeCloudClient()
	provider := &fakeCloudProvider{clients: map[string]*fakeCloudClient{"acct-us": usCloud}}
	accts := &fakeAccounts{accounts: []domain.Account{
		{ID: "acct-us", Name: "us@example.com", Region: "us", Enabled: true, State: domain.AccountActive},
		{ID: "acct-jp", Name: "jp@example.com", Region: "jp", Enabled: true, State: domain.AccountActive},
	}}

	svc1 := cloudupload.New(cloudupload.Deps{
		Store:        store,
		Accounts:     accts,
		CloudClients: provider,
		Tokens: &fakeTokens{tokens: map[string]usertoken.Token{
			"acct-us": {Account: "acct-us", Value: "manual-tok", Source: usertoken.SourceManual},
		}},
		Catalog: &fakeCatalog{},
	})

	// Empty account_id must be rejected.
	if _, err := svc1.ListTracks(t.Context(), "", false); !errors.Is(err, cloudupload.ErrInvalidRequest) {
		t.Fatalf("empty account_id err = %v, want ErrInvalidRequest", err)
	}
	// Region code ("us") or email alias must NOT silently resolve to acct-us.
	if _, err := svc1.ListTracks(t.Context(), "us", false); !errors.Is(err, cloudupload.ErrAccountNotFound) {
		t.Fatalf("region selector err = %v, want ErrAccountNotFound", err)
	}
	if _, err := svc1.ListTracks(t.Context(), "us@example.com", false); !errors.Is(err, cloudupload.ErrAccountNotFound) {
		t.Fatalf("email alias err = %v, want ErrAccountNotFound", err)
	}
	// Exact ID succeeds and mints a persisted 16-hex persistent-library-id.
	if _, err := svc1.ListTracks(t.Context(), "acct-us", false); err != nil {
		t.Fatalf("ListTracks(acct-us): %v", err)
	}

	// Simulate restart: new Service over the same SQLite store MUST reuse the exact same persistent-library-id.
	svc2 := cloudupload.New(cloudupload.Deps{
		Store:        store,
		Accounts:     accts,
		CloudClients: provider,
		Tokens: &fakeTokens{tokens: map[string]usertoken.Token{
			"acct-us": {Account: "acct-us", Value: "manual-tok", Source: usertoken.SourceManual},
		}},
		Catalog: &fakeCatalog{},
	})
	if _, err := svc2.ListTracks(t.Context(), "acct-us", false); err != nil {
		t.Fatalf("restarted ListTracks(acct-us): %v", err)
	}

	provider.mu.Lock()
	ids := append([]string(nil), provider.seenPersistentLibID["acct-us"]...)
	provider.mu.Unlock()
	if len(ids) != 2 || len(ids[0]) != 16 || ids[0] != ids[1] {
		t.Fatalf("persistentLibraryID across restart = %v, want two identical 16-char hex IDs", ids)
	}

	// Manual media-user-token override must be rejected for cross-region transfer writes.
	cat := &fakeCatalog{
		songs: map[string]applemusic.Song{
			"jp:1001": {ID: "1001", Name: "JP Song", ArtistName: "A", AlbumName: "Alb", DurationInMillis: 180000, EnhancedHLS: "https://hls/1001.m3u8"},
		},
	}
	svc3 := cloudupload.New(cloudupload.Deps{
		Store:        store,
		Accounts:     accts,
		CloudClients: provider,
		Tokens: &fakeTokens{tokens: map[string]usertoken.Token{
			"acct-us": {Account: "acct-us", Value: "manual-tok", Source: usertoken.SourceManual},
		}},
		Catalog: cat,
	})
	if _, err := svc3.StartTransfer(t.Context(), cloudupload.TransferRequest{
		AccountID: "acct-us",
		URL:       "https://music.apple.com/jp/song/jp-song/1001",
	}); !errors.Is(err, cloudupload.ErrManualTokenForbidden) {
		t.Fatalf("manual token transfer err = %v, want ErrManualTokenForbidden", err)
	}
}

func TestCrossRegionTransferPreviewAndExecution(t *testing.T) {
	t.Parallel()

	store := dbtest.Open(t)
	hub := events.NewHub()
	usCloud := newFakeCloudClient()
	provider := &fakeCloudProvider{clients: map[string]*fakeCloudClient{"acct-us": usCloud}}
	accts := &fakeAccounts{accounts: []domain.Account{
		{ID: "acct-jp", Name: "jp@example.com", Region: "jp", Enabled: true, State: domain.AccountActive},
		{ID: "acct-us", Name: "us@example.com", Region: "us", Enabled: true, State: domain.AccountActive},
	}}
	tokens := &fakeTokens{tokens: map[string]usertoken.Token{
		"acct-jp": {Account: "acct-jp", Value: "tok-jp", Source: usertoken.SourceWrapper},
		"acct-us": {Account: "acct-us", Value: "tok-us", Source: usertoken.SourceWrapper},
	}}
	cat := &fakeCatalog{
		coverBytes: makeJPEG(t, 1600, 1600),
		albums: map[string]applemusic.Collection{
			"jp:500": {
				ID:         "500",
				Name:       "Cross Region Album",
				Artist:     "JP Band",
				ArtworkURL: "https://example.com/{w}x{h}bb.jpg",
				Tracks: []applemusic.Song{
					{
						ID: "501", ISRC: "JPXXX2500001", Name: "In Both Regions",
						ArtistName: "JP Band", AlbumName: "Cross Region Album", AlbumArtist: "JP Band",
						DurationInMillis: 200000, TrackNumber: 1, TrackCount: 2, DiscNumber: 1, DiscCount: 1,
						EnhancedHLS: "https://hls/jp/501.m3u8",
					},
					{
						ID: "502", ISRC: "JPXXX2500002", Name: "JP Exclusive",
						ArtistName: "JP Band", AlbumName: "Cross Region Album", AlbumArtist: "JP Band",
						DurationInMillis: 210000, TrackNumber: 2, TrackCount: 2, DiscNumber: 1, DiscCount: 1,
						EnhancedHLS: "https://hls/jp/502.m3u8",
					},
				},
			},
		},
		songs: map[string]applemusic.Song{
			// Track 501 exists AND is playable in US.
			"us:501": {
				ID: "501", ISRC: "JPXXX2500001", Name: "In Both Regions",
				DurationInMillis: 200000, EnhancedHLS: "https://hls/us/501.m3u8",
			},
			// Track 502 exists in US only as a grayed-out placeholder (duration=0, no HLS).
			"us:502": {
				ID: "502", ISRC: "JPXXX2500002", Name: "JP Exclusive",
				DurationInMillis: 0, EnhancedHLS: "",
			},
		},
	}
	fetcher := &fakeMediaFetcher{t: t}
	localLib := &fakeLocalLibrary{results: map[string]cloudupload.LocalSongResult{
		"502": {FallbackTempOnly: true, FallbackReason: "fallback_temp_existing_record_not_ready"},
	}}
	refresher := &fakeRefresher{}

	svc := cloudupload.New(cloudupload.Deps{
		Store:        store,
		Hub:          hub,
		Accounts:     accts,
		CloudClients: provider,
		Tokens:       tokens,
		Catalog:      cat,
		Media:        fetcher,
		LocalLibrary: localLib,
		AppleLibrary: refresher,
		TempDir:      t.TempDir,
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	svc.Start(ctx)
	defer func() { _ = svc.Close() }()

	// 1. Read-only preview: zero DB writes, zero uploads, defaults to strict_aac + temp_only + prefer_target_catalog.
	prev, err := svc.PreviewTransfer(t.Context(), cloudupload.TransferRequest{
		AccountID: "acct-us",
		URL:       "https://music.apple.com/jp/album/cross-region-album/500",
	})
	if err != nil {
		t.Fatalf("PreviewTransfer: %v", err)
	}
	if prev.Quality != cloudupload.QualityStrictAAC || prev.LocalCopy != cloudupload.LocalCopyTempOnly || prev.CatalogPolicy != cloudupload.CatalogPreferTarget {
		t.Fatalf("preview defaults = (%s, %s, %s)", prev.Quality, prev.LocalCopy, prev.CatalogPolicy)
	}
	if prev.SourceAccountID != "acct-jp" || prev.Summary.Total != 2 || prev.Summary.CatalogAdd != 1 || prev.Summary.Upload != 1 {
		t.Fatalf("preview summary = %+v (source_account=%q)", prev.Summary, prev.SourceAccountID)
	}
	jobsAfterPreview, err := svc.ListJobs(t.Context(), cloudupload.JobListFilter{})
	if err != nil || jobsAfterPreview.Total != 0 {
		t.Fatalf("preview wrote DB jobs: total=%d err=%v", jobsAfterPreview.Total, err)
	}

	// 2. Execute strict_aac + temp_only transfer with new playlist creation.
	job, err := svc.StartTransfer(t.Context(), cloudupload.TransferRequest{
		AccountID:          "acct-us",
		URL:                "https://music.apple.com/jp/album/cross-region-album/500",
		CreatePlaylistName: "JP Exclusives Mirror",
	})
	if err != nil {
		t.Fatalf("StartTransfer: %v", err)
	}
	done := waitJobTerminal(t, svc, job.ID)
	if done.Status != cloudupload.JobCompleted || done.CatalogAddedItems != 1 || done.UploadedItems != 1 || done.FailedItems != 0 {
		t.Fatalf("strict transfer done = %+v", done)
	}
	if done.ResolvedPlaylistID == "" {
		t.Fatal("expected created playlist ID on completed job")
	}

	// Verify track 501 was catalog-added (never downloaded/uploaded) and track 502 was fetched as AAC with StrictAppleMP4Padding=true.
	fetcher.mu.Lock()
	if len(fetcher.requests) != 1 || fetcher.requests[0].Song.ID != "502" || fetcher.requests[0].Codec != "aac" {
		fetcher.mu.Unlock()
		t.Fatalf("media fetches = %+v, want 1 AAC fetch for 502", fetcher.requests)
	}
	tempPath := fetcher.createdPaths[0]
	fetcher.mu.Unlock()
	if _, err := os.Stat(tempPath); !os.IsNotExist(err) {
		t.Fatalf("temp_only must clean up temporary file %s after upload", tempPath)
	}

	usCloud.mu.Lock()
	if len(usCloud.uploads) != 1 || !usCloud.uploads[0].StrictAppleMP4Padding {
		usCloud.mu.Unlock()
		t.Fatalf("strict_aac upload = %+v", usCloud.uploads)
	}
	uploadedULID := done.Items[1].UniversalID
	usCloud.mu.Unlock()

	cat.mu.Lock()
	gotPL := append([]string(nil), cat.playlistTracks[done.ResolvedPlaylistID]...)
	cat.mu.Unlock()
	if !slices.Equal(gotPL, []string{"501", uploadedULID}) {
		t.Fatalf("created playlist tracks = %v, want [501 %s]", gotPL, uploadedULID)
	}

	// 3. Execute explicit lossless_alac + keep_local (with fallback note when existing record not ready).
	jobALAC, err := svc.StartTransfer(t.Context(), cloudupload.TransferRequest{
		AccountID:      "acct-us",
		URL:            "https://music.apple.com/jp/album/cross-region-album/500",
		Quality:        cloudupload.QualityLosslessALAC,
		LocalCopy:      cloudupload.LocalCopyKeepLocal,
		CatalogPolicy:  cloudupload.CatalogPreferTarget,
		AllowDuplicate: true,
	})
	if err != nil {
		t.Fatalf("StartTransfer(ALAC): %v", err)
	}
	doneALAC := waitJobTerminal(t, svc, jobALAC.ID)
	if doneALAC.Status != cloudupload.JobCompleted || doneALAC.UploadedItems != 1 {
		t.Fatalf("alac transfer done = %+v", doneALAC)
	}
	fetcher.mu.Lock()
	lastFetch := fetcher.requests[len(fetcher.requests)-1]
	fetcher.mu.Unlock()
	if lastFetch.Codec != "alac" {
		t.Fatalf("lossless_alac fetched codec = %q, want alac", lastFetch.Codec)
	}
	usCloud.mu.Lock()
	lastUp := usCloud.uploads[len(usCloud.uploads)-1]
	usCloud.mu.Unlock()
	if lastUp.StrictAppleMP4Padding {
		t.Fatal("lossless_alac must upload verbatim without StrictAppleMP4Padding")
	}
	localLib.mu.Lock()
	calledLocal := len(localLib.requests)
	localLib.mu.Unlock()
	if calledLocal == 0 {
		t.Fatal("keep_local must consult LocalLibraryBridge")
	}
}

func TestCloudTracksListEditAndDelete(t *testing.T) {
	t.Parallel()

	store := dbtest.Open(t)
	usCloud := newFakeCloudClient()
	usCloud.tracks[10] = cloudlibrary.TrackItem{CloudID: 10, UniversalID: "i.UP10", Title: "Old Title", MatchStatus: 3, Available: 1}
	usCloud.tracks[11] = cloudlibrary.TrackItem{CloudID: 11, UniversalID: "i.CAT11", Title: "Catalog Track", MatchStatus: 1, Available: 1}

	svc := cloudupload.New(cloudupload.Deps{
		Store:        store,
		Accounts:     &fakeAccounts{accounts: []domain.Account{{ID: "acct-us", Region: "us", Enabled: true, State: domain.AccountActive}}},
		CloudClients: &fakeCloudProvider{clients: map[string]*fakeCloudClient{"acct-us": usCloud}},
	})

	uploaded, err := svc.ListTracks(t.Context(), "acct-us", true)
	if err != nil {
		t.Fatalf("ListTracks(uploadedOnly=true): %v", err)
	}
	if len(uploaded.Tracks) != 1 || uploaded.Tracks[0].CloudID != 10 {
		t.Fatalf("uploadedOnly tracks = %+v", uploaded.Tracks)
	}

	all, err := svc.ListTracks(t.Context(), "acct-us", false)
	if err != nil || len(all.Tracks) != 2 {
		t.Fatalf("ListTracks(all) = %+v err=%v", all, err)
	}

	newTitle := "Renamed Title"
	ed, err := svc.EditTracks(t.Context(), cloudupload.EditTracksRequest{
		AccountID: "acct-us",
		Edits:     []cloudupload.TrackEdit{{CloudID: 10, Title: &newTitle}},
	})
	if err != nil || ed.Updated != 1 {
		t.Fatalf("EditTracks = %+v err=%v", ed, err)
	}

	if _, err := svc.DeleteTracks(t.Context(), cloudupload.DeleteTracksRequest{
		AccountID: "acct-us",
		CloudIDs:  []uint32{10},
		Mode:      "bogus",
	}); !errors.Is(err, cloudupload.ErrInvalidRequest) {
		t.Fatalf("invalid delete mode err = %v, want ErrInvalidRequest", err)
	}
	del, err := svc.DeleteTracks(t.Context(), cloudupload.DeleteTracksRequest{
		AccountID: "acct-us",
		CloudIDs:  []uint32{10},
		Mode:      "everywhere",
	})
	if err != nil || del.Deleted != 1 {
		t.Fatalf("DeleteTracks = %+v err=%v", del, err)
	}
}
