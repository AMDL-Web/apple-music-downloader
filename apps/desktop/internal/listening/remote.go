//go:build !js

package listening

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/client"
)

type remoteBinding struct {
	client       *client.Client
	ctx          context.Context
	cancel       context.CancelFunc
	users        sync.WaitGroup
	directHTTP   *http.Client
	preferRemote atomic.Bool
}

// AttachRemote binds Library to a remote amdl serve HTTP API so native desktop
// Remote Mode (and shared local backend mode) can use the full native
// amdl-player add-on. The remote server acts strictly as control plane
// (manifest + FairPlay keys + local files); online audio bytes are fetched
// directly from Apple CDN and decrypted locally in-process.
func (l *Library) AttachRemote(c *client.Client) func() {
	ctx, cancel := context.WithCancel(context.Background())
	rb := &remoteBinding{
		client:     c,
		ctx:        ctx,
		cancel:     cancel,
		directHTTP: &http.Client{Timeout: 0},
	}
	l.mu.Lock()
	l.b = nil
	l.remote = rb
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		if l.remote == rb {
			l.remote = nil
			l.stopHistoryLocked()
		}
		l.mu.Unlock()
		cancel()
		rb.users.Wait()
	}
}

// SetPreferRemote updates whether remote playback tries direct Apple CDN
// streaming before server-side downloaded files.
func (l *Library) SetPreferRemote(prefer bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	rb := l.remote
	l.mu.Unlock()
	if rb != nil {
		rb.preferRemote.Store(prefer)
	}
}

func (l *Library) acquireRemote() *remoteBinding {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.remote != nil {
		l.remote.users.Add(1)
	}
	return l.remote
}

func (l *Library) songCreditsRemote(parent context.Context, rb *remoteBinding, t Track) Track {
	if rb.client == nil || !ampapi.IsCatalogID(t.ID) {
		return t
	}
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	defer context.AfterFunc(rb.ctx, cancel)()
	cr, err := rb.client.PlayerSongCredits(ctx, t.Storefront, t.ID)
	if err != nil {
		return t
	}
	if !ampapi.IsCatalogID(t.ArtistID) && ampapi.IsCatalogID(cr.ArtistID) {
		t.ArtistID = cr.ArtistID
	}
	if !ampapi.IsCatalogID(t.AlbumID) && ampapi.IsCatalogID(cr.AlbumID) {
		t.AlbumID = cr.AlbumID
	}
	if t.Artist == "" && cr.ArtistName != "" {
		t.Artist = cr.ArtistName
	}
	if t.Album == "" && cr.AlbumName != "" {
		t.Album = cr.AlbumName
	}
	return t
}

func (l *Library) songMotionRemote(parent context.Context, rb *remoteBinding, storefront, id string) string {
	if rb.client == nil || !ampapi.IsCatalogID(id) {
		return ""
	}
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	defer context.AfterFunc(rb.ctx, cancel)()
	master, err := rb.client.PlayerSongMotion(ctx, storefront, id)
	if err != nil {
		return ""
	}
	return master
}

func (l *Library) playRemote(parent context.Context, rb *remoteBinding, path string, start Start, commands Controls, report func(Status), lines func(string, []Line)) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer context.AfterFunc(rb.ctx, cancel)()

	allowed := make(map[string]bool)
	for _, id := range start.IDs {
		if !ampapi.IsCatalogID(id) {
			return errors.New("invalid song ID")
		}
		allowed[id] = true
	}
	rb.preferRemote.Store(start.PreferRemoteSource)

	p := &remoteBridge{
		log:          l.Log,
		allowed:      allowed,
		client:       rb.client,
		directHTTP:   rb.directHTTP,
		preferRemote: &rb.preferRemote,
	}
	base, closeBridge, err := p.listen(ctx)
	if err != nil {
		return err
	}
	defer closeBridge()

	start.Base = base
	start.Scope = "remote:" + rb.client.PlayerStreamURL("/")
	start.Files = nil
	start.FileBitrates = nil

	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	follow := followRemoteLyrics(ctx, &workers, rb.client, commands.LyricLanguage, lines)

	return execute(ctx, path, start, commands, func(st Status) {
		if e := st.Activity; e != nil {
			if allowed[e.ID] {
				ev := *e
				ev.Origin = start.Origin
				l.recordRemoteActivity(rb, ev)
			}
			return
		}
		report(st)
		if lines != nil && allowed[st.ID] {
			follow(st)
		}
	})
}

func (l *Library) recordRemoteActivity(rb *remoteBinding, e playeripc.Activity) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.history == nil || l.history.draining || l.remote != rb || rb.client == nil || rb.ctx.Err() != nil {
		return
	}
	if l.history.remote != rb {
		if e.Kind != "start" {
			return
		}
		l.stopHistoryLocked()
		l.startRemoteHistoryLocked(rb)
	}
	select {
	case l.history.events <- e:
	default:
		l.stopHistoryLocked()
		l.history = &playHistory{}
		if l.Log != nil {
			l.Log.Warn("player history unavailable", "stage", "busy")
		}
	}
}

func (l *Library) startRemoteHistoryLocked(rb *remoteBinding) {
	ctx, cancel := context.WithCancel(rb.ctx)
	h := &playHistory{remote: rb, cancel: cancel, events: make(chan playeripc.Activity, 32), done: make(chan struct{})}
	l.history = h
	rb.users.Go(func() {
		defer close(h.done)
		defer cancel()
		runRemoteHistory(ctx, h.events, rb.client)
		l.mu.Lock()
		if l.history == h && !h.draining {
			l.history = &playHistory{}
		}
		l.mu.Unlock()
	})
}

func runRemoteHistory(ctx context.Context, events <-chan playeripc.Activity, c *client.Client) {
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-events:
			if ctx.Err() != nil || !ok {
				return
			}
			ev := client.PlayerActivityEvent{
				Kind:       e.Kind,
				SongID:     e.ID,
				PositionMS: e.Position.Milliseconds(),
				FromMS:     e.From.Milliseconds(),
				DurationMS: e.Duration.Milliseconds(),
				Resumed:    e.Resumed,
				Reason:     e.Reason,
				Shuffle:    e.Shuffle,
				Repeat:     e.Repeat,
			}
			if e.Kind == "start" {
				ev.Container = RemoteContainer(e.Origin)
			}
			reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = c.RecordPlayerActivity(reqCtx, ev)
			cancel()
		}
	}
}

func followRemoteLyrics(ctx context.Context, workers *sync.WaitGroup, c *client.Client, language string, lines func(string, []Line)) func(Status) {
	var current string
	var stopLyrics context.CancelFunc
	return func(st Status) {
		if current != st.ID && stopLyrics != nil {
			stopLyrics()
			stopLyrics = nil
		}
		current = st.ID
		if stopLyrics != nil || st.Loading || st.Failure != "" {
			return
		}
		lyricsCtx, stop := context.WithTimeout(ctx, 15*time.Second)
		stopLyrics = stop
		workers.Go(func() {
			defer stop()
			got, err := c.PlayerLyrics(lyricsCtx, st.ID, language)
			if !errors.Is(lyricsCtx.Err(), context.Canceled) {
				if err != nil || got == nil {
					got = []Line{}
				}
				lines(st.ID, got)
			}
		})
	}
}

// remoteBridge exposes the exact same 127.0.0.1 /resolve/{id} and /audio/{id}
// loopback protocol that amdl-player already speaks, translating control-plane
// manifests from remote amdl serve into direct Apple CDN fetches decrypted
// locally with amcore-hiro-go/mp4 + fairplay.
type remoteBridge struct {
	log          *slog.Logger
	allowed      map[string]bool
	client       *client.Client
	directHTTP   *http.Client
	preferRemote *atomic.Bool
	streams      sync.Map // streamKey -> client.PlayerResolveResponse
}

func (p *remoteBridge) listen(ctx context.Context) (string, func(), error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	path := "/" + rand.Text()
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+path+"/resolve/{id}", p.resolve)
	mux.HandleFunc("GET "+path+"/audio/{id}", p.audio)
	srv := http.Server{
		Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go srv.Serve(ln)
	return "http://" + ln.Addr().String() + path, func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if srv.Shutdown(shutdown) != nil {
			_ = srv.Close()
		}
	}, nil
}

func (p *remoteBridge) resolve(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !p.allowed[id] {
		http.NotFound(w, r)
		return
	}
	stPref := playeripc.ReadStream(r.URL.Query())
	key := streamKey{id, stPref}
	req := client.PlayerResolveRequest{
		SongID:       id,
		Level:        stPref.Level,
		Policy:       stPref.Policy,
		Atmos:        stPref.Atmos,
		PreferRemote: p.preferRemote != nil && p.preferRemote.Load(),
		Ahead:        r.URL.Query().Has("ahead"),
		Refresh:      r.URL.Query().Has("refresh"),
	}
	res, err := p.client.ResolvePlayer(r.Context(), req)
	if err != nil {
		if apiErr, ok := err.(*client.APIError); ok && apiErr.Status == http.StatusNotAcceptable {
			w.WriteHeader(http.StatusNotAcceptable)
			return
		}
		if p.log != nil && !errors.Is(err, context.Canceled) {
			p.log.Debug("remote player resolve failed", "song", id, "error", err)
		}
		w.WriteHeader(http.StatusBadGateway)
		return
	}

	// Probe Apple loudness directly from Apple CDN init bytes for native Sound Check.
	var loudness *ammp4.Loudness
	if res.HasLoudness {
		loudness = &ammp4.Loudness{
			LKFS: ammp4.SoundCheckTargetLKFS - res.LoudnessGainDB,
			Peak: res.LoudnessPeak,
		}
	} else if res.Mode == "direct" && res.MediaURL != "" {
		if l, ok := p.probeDirectLoudness(r.Context(), res); ok {
			loudness = &l
		}
	}

	p.streams.Store(key, res)
	streamType := "m4a"
	if strings.EqualFold(res.Codec, "flac") || strings.EqualFold(res.ContentType, "audio/flac") {
		streamType = "flac"
	}
	meta := playback.Stream{
		Type:             streamType,
		Codec:            res.Codec,
		SampleRate:       res.SampleRate,
		BitDepth:         res.BitDepth,
		BitRate:          res.Bitrate,
		Duration:         time.Duration(res.DurationMS) * time.Millisecond,
		Atmos:            playeripc.IsAtmos(res.Quality),
		Quality:          res.Quality,
		RequestedQuality: res.RequestedQuality,
		FallbackReason:   playback.FallbackReason(res.FallbackReason),
		Loudness:         loudness,
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(meta)
}

func (p *remoteBridge) probeDirectLoudness(ctx context.Context, res client.PlayerResolveResponse) (ammp4.Loudness, bool) {
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	end := int64(65535)
	if res.InitRange != nil && res.InitRange.Length > 0 {
		end = res.InitRange.Offset + res.InitRange.Length - 1
	}
	start := int64(0)
	if res.InitRange != nil && res.InitRange.Offset > 0 {
		start = res.InitRange.Offset
	}
	rng := fmt.Sprintf("bytes=%d-%d", start, end)
	resp, err := p.openUpstream(probeCtx, res.MediaURL, rng, res.ProxyURL)
	if err != nil {
		return ammp4.Loudness{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ammp4.Loudness{}, false
	}
	head, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil || len(head) == 0 {
		return ammp4.Loudness{}, false
	}
	return ammp4.ReadLoudness(head)
}

func (p *remoteBridge) openUpstream(ctx context.Context, targetURL, rangeHeader, proxyPath string) (*http.Response, error) {
	doGet := func(rawURL string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		if rangeHeader != "" {
			req.Header.Set("Range", rangeHeader)
		}
		return p.directHTTP.Do(req)
	}
	resp, err := doGet(targetURL)
	if err == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	if resp != nil {
		_ = resp.Body.Close()
	}
	if ctx.Err() != nil || proxyPath == "" {
		if err == nil {
			err = fmt.Errorf("upstream http %d", resp.StatusCode)
		}
		return nil, err
	}
	return doGet(p.client.PlayerProxyURL(proxyPath, targetURL))
}

func (p *remoteBridge) audio(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	stPref := playeripc.ReadStream(r.URL.Query())
	value, ok := p.streams.Load(streamKey{id, stPref})
	if !ok {
		http.NotFound(w, r)
		return
	}
	res := value.(client.PlayerResolveResponse)

	// Local downloaded file on remote server: stream directly with Range support.
	if res.Mode != "direct" {
		p.streamRemoteLocal(w, r, res)
		return
	}

	// Direct Apple CDN stream: fetch encrypted fMP4 directly on this desktop's
	// network and decrypt locally in-process using the FairPlay Key/IV from the
	// remote control plane, piping clean fMP4 straight to local amdl-player.
	body, closeBody, err := p.openDirectEncryptedReader(r.Context(), res)
	if err != nil {
		if p.log != nil && !errors.Is(err, context.Canceled) {
			p.log.Debug("remote direct CDN open failed", "song", id, "error", err)
		}
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer closeBody()

	var keyMu sync.Mutex
	keyMaterials := append([]client.PlayerKeyMaterial(nil), res.Keys...)
	keyOf := func(desc int, fresh bool) (ammp4.SampleDecrypter, error) {
		if fresh {
			refreshed, rerr := p.client.ResolvePlayer(r.Context(), client.PlayerResolveRequest{
				SongID:       id,
				Level:        stPref.Level,
				Policy:       stPref.Policy,
				Atmos:        stPref.Atmos,
				PreferRemote: true,
				Refresh:      true,
			})
			if rerr != nil {
				return nil, rerr
			}
			keyMu.Lock()
			keyMaterials = refreshed.Keys
			keyMu.Unlock()
		}
		keyMu.Lock()
		kms := keyMaterials
		keyMu.Unlock()
		if len(kms) == 0 {
			return nil, errors.New("no FairPlay key available")
		}
		idx := desc - 1
		if idx < 0 || idx >= len(kms) {
			idx = 0
		}
		km := kms[idx]
		rawKey, err := base64.StdEncoding.DecodeString(km.Key)
		if err != nil {
			return nil, err
		}
		rawIV, err := base64.StdEncoding.DecodeString(km.IV)
		if err != nil {
			return nil, err
		}
		fpKey, err := fairplay.NewKey(rawKey, rawIV)
		if err != nil {
			return nil, err
		}
		return ammp4.NewFairPlayDecrypter(fpKey)
	}

	w.Header().Set("Content-Type", "audio/mp4")
	w.WriteHeader(http.StatusOK)
	err = ammp4.DecryptStream(r.Context(), body, audioWriter{w}, keyOf, ammp4.StreamOptions{
		Mode:            ammp4.OutputRefragment,
		DurationSeconds: float64(res.DurationMS) / 1000.0,
		Check:           ammp4.PlausibilityChecker(res.Codec),
		ALACRepair:      ammp4.ALACRepairConceal,
	})
	if err != nil && r.Context().Err() == nil {
		if p.log != nil {
			p.log.Debug("remote direct decrypt failed", "song", id, "error", err)
		}
		panic(http.ErrAbortHandler)
	}
}

func (p *remoteBridge) openDirectEncryptedReader(ctx context.Context, res client.PlayerResolveResponse) (io.Reader, func(), error) {
	// Standard single-file Apple Music VOD fMP4: one direct GET to MediaURL
	// streams init + every encrypted fragment sequentially.
	singleFile := res.MediaURL != ""
	if singleFile {
		for _, seg := range res.Segments {
			if seg.URI != "" && seg.URI != res.MediaURL {
				singleFile = false
				break
			}
		}
	}
	if singleFile {
		resp, err := p.openUpstream(ctx, res.MediaURL, "", res.ProxyURL)
		if err != nil {
			return nil, func() {}, err
		}
		return resp.Body, func() { _ = resp.Body.Close() }, nil
	}

	// Multi-URI HLS playlist fallback: concatenate init + each segment sequentially.
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		fetchPart := func(u, rng string) error {
			resp, err := p.openUpstream(ctx, u, rng, res.ProxyURL)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			_, err = io.Copy(pw, resp.Body)
			return err
		}
		if res.MediaURL != "" {
			rng := ""
			if res.InitRange != nil && res.InitRange.Length > 0 {
				rng = fmt.Sprintf("bytes=%d-%d", res.InitRange.Offset, res.InitRange.Offset+res.InitRange.Length-1)
			}
			if err := fetchPart(res.MediaURL, rng); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
		}
		for _, seg := range res.Segments {
			u := seg.URI
			if u == "" {
				u = res.MediaURL
			}
			rng := ""
			if seg.Length > 0 {
				rng = fmt.Sprintf("bytes=%d-%d", seg.Offset, seg.Offset+seg.Length-1)
			}
			if err := fetchPart(u, rng); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
		}
	}()
	return pr, func() { _ = pr.Close() }, nil
}

func (p *remoteBridge) streamRemoteLocal(w http.ResponseWriter, r *http.Request, res client.PlayerResolveResponse) {
	u := p.client.PlayerStreamURL(res.StreamURL)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	for _, k := range []string{"Range", "If-Range"} {
		if v := r.Header.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := p.directHTTP.Do(req)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for _, k := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag"} {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
		if _, err := io.Copy(audioWriter{w}, resp.Body); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}
