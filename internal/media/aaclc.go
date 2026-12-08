package media

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/jobs"
	"amdl/internal/limits"
	"amdl/internal/logging"

	amhls "github.com/AMDL-Web/amcore-go/hls"
	ammp4 "github.com/AMDL-Web/amcore-go/mp4"
	"github.com/AMDL-Web/amcore-go/widevine"
)

type aacLCMedia struct {
	MediaURI string
	KeyURI   string
	KID      string
}

func extractAACLCMedia(ctx context.Context, client *http.Client, playlistURL string, gates ...*limits.RequestGate) (aacLCMedia, error) {
	body, err := downloadText(ctx, client, playlistURL, gates...)
	if err != nil {
		return aacLCMedia{}, err
	}
	parsed, err := amhls.ParseAACLCMedia(body, playlistURL)
	if err != nil {
		return aacLCMedia{}, err
	}
	return aacLCMedia{
		MediaURI: parsed.MediaURI,
		KeyURI:   parsed.KeyURI,
		KID:      parsed.KID,
	}, nil
}

func newWidevineSession(kidBase64 string) ([]byte, func([]byte) ([]widevine.Key, error), error) {
	psshBox, err := makeWidevinePSSH(kidBase64)
	if err != nil {
		return nil, nil, err
	}
	psshData, err := widevine.ParsePSSH(psshBox)
	if err != nil {
		return nil, nil, fmt.Errorf("parse Widevine PSSH: %w", err)
	}
	dev, err := widevine.DefaultDevice()
	if err != nil {
		return nil, nil, fmt.Errorf("load Widevine device: %w", err)
	}
	sess, err := dev.NewSessionWithType(psshData, widevine.LicenseAutomatic)
	if err != nil {
		return nil, nil, fmt.Errorf("generate Widevine license challenge: %w", err)
	}
	return sess.Challenge, sess.ContentKeys, nil
}

func makeWidevinePSSH(kidBase64 string) ([]byte, error) {
	kid, err := base64.StdEncoding.DecodeString(kidBase64)
	if err != nil {
		return nil, fmt.Errorf("decode Widevine KID: %w", err)
	}
	return widevine.BuildPSSHBox(kid), nil
}

func decodeWidevineLicense(value string) ([]byte, error) {
	license, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("decode Widevine license: %w", err)
	}
	return license, nil
}

func parseWidevineLicenseKeys(licenseValue string, parseLicense func([]byte) ([]widevine.Key, error)) ([]widevine.Key, error) {
	license, err := decodeWidevineLicense(licenseValue)
	if err != nil {
		return nil, err
	}
	keys, err := parseLicense(license)
	if err != nil {
		return nil, fmt.Errorf("parse Widevine license: %w", err)
	}
	return keys, nil
}

// selectContentKey picks the first Widevine CONTENT key (falling back to the
// first key with raw bytes if no explicit CONTENT key is marked).
func selectContentKey(keys []widevine.Key) ([]byte, error) {
	for _, k := range keys {
		if k.Type == widevine.KeyTypeContent && len(k.Key) > 0 {
			return k.Key, nil
		}
	}
	for _, k := range keys {
		if len(k.Key) > 0 {
			return k.Key, nil
		}
	}
	return nil, errors.New("Widevine license contained no content key")
}

func widevineKeySource(keys []widevine.Key) (ammp4.KeySource, error) {
	contentKey, err := selectContentKey(keys)
	if err != nil {
		return nil, fmt.Errorf("decrypt AAC-LC MP4: %w", err)
	}
	dec, err := ammp4.NewCENCDecrypter(contentKey)
	if err != nil {
		return nil, fmt.Errorf("decrypt AAC-LC MP4: %w", err)
	}
	return func(_ int, _ bool) (ammp4.SampleDecrypter, error) { return dec, nil }, nil
}

// decryptWidevineMP4ToWriter streams CENC-encrypted fragmented MP4 from raw
// through amcore-go/mp4 directly to dst one fragment at a time without
// buffering the whole track in RAM.
func decryptWidevineMP4ToWriter(ctx context.Context, raw io.Reader, keys []widevine.Key, dst io.Writer) error {
	keyOf, err := widevineKeySource(keys)
	if err != nil {
		return err
	}
	if err := ammp4.DecryptStream(ctx, raw, dst, keyOf, ammp4.StreamOptions{
		Mode:    ammp4.OutputPassthrough,
		Workers: config.MaxParallelDecrypts,
	}); err != nil {
		return fmt.Errorf("decrypt AAC-LC MP4: %w", err)
	}
	return nil
}

func (p *MP4Processor) decryptWidevineToFlatFile(
	ctx context.Context,
	raw io.Reader,
	keys []widevine.Key,
	outPath string,
	verifyInline bool,
	afterInput func(),
) (progressiveMuxResult, error) {
	keyOf, err := widevineKeySource(keys)
	if err != nil {
		return progressiveMuxResult{}, err
	}
	res, err := p.decryptToFlatAudioFile(ctx, raw, outPath, keyOf, decryptToFlatOptions{
		verifyInline: verifyInline,
		workers:      config.MaxParallelDecrypts,
		afterInput:   afterInput,
	})
	if err != nil {
		return progressiveMuxResult{}, fmt.Errorf("decrypt AAC-LC MP4: %w", err)
	}
	return res, nil
}

// aacLCBandwidth is the bitrate of every AAC-LC WebPlayback asset, whose media
// playlist declares none: it sizes the simulated transfer and is the item's
// reported bitrate.
const aacLCBandwidth = 256000

// aacLCDownload is the AAC-LC fetch phase's result: the key to decrypt with and
// the still-encrypted track.
type aacLCDownload struct {
	media aacLCMedia
	encryptedMedia
}

// fetchAACLCMedia resolves the AAC-LC media playlist and downloads the
// still-encrypted stream into memory. Kept separate from decryptAACLC so a
// decrypt-phase retry can reuse these bytes instead of re-hitting the CDN. The
// in-flight permit is returned held, in releaseInFlight.
func (d *Downloader) fetchAACLCMedia(ctx context.Context, job domain.Job, item *domain.JobItem, song applemusic.Song, reporter jobs.Reporter, set publishStage, timings *trackTimings) (aacLCDownload, error) {
	backend := d.backend()
	set(domain.ItemResolving, "requesting AAC-LC WebPlayback asset", nil)
	stopSelectWatch := d.watchSlowStage(ctx, d.slowThresholds().Select, domain.WaitManifestSlow, "select", "waiting for AAC-LC WebPlayback manifest")
	selectStart := time.Now()
	selectSpan := logging.BeginPerfSpan(ctx, d.logger, "select_stream", "codec", "aac-lc")
	media, err := backend.resolveAACLC(ctx, song.ID)
	stopSelectWatch()
	if timings != nil {
		timings.selectStream += time.Since(selectStart)
	}
	if err != nil {
		selectSpan.End("err", err.Error())
		return aacLCDownload{}, err
	}
	selectSpan.End("detail", "webplayback")
	d.setItemQuality(ctx, reporter, item, 0, 0, aacLCBandwidth)
	_ = reporter.Event(ctx, domain.Event{JobID: job.ID, ItemID: item.ID, Type: domain.EventCodecSelected, Phase: "aac-lc", Payload: domain.MarshalEventPayload(*item, map[string]any{
		"codec_id": "aac-lc", "bitrate": aacLCBandwidth, "attempt": item.Attempt, "max_attempts": item.MaxAttempts,
	})})

	waitDownload := func() { set(domain.ItemWaitingDownload, "waiting for download slot", nil) }
	releaseInFlight, err := acquirePermitSpan(ctx, d.logger, d.inFlightLimit, "wait_inflight", waitDownload)
	if err != nil {
		return aacLCDownload{}, err
	}
	releaseDownload, err := acquirePermitSpan(ctx, d.logger, d.downloadLimit, "wait_download", waitDownload)
	if err != nil {
		releaseInFlight()
		return aacLCDownload{}, err
	}
	set(domain.ItemDownloading, "downloading encrypted AAC-LC media", startDownload)
	cdnWatch := d.startCDNWatchdog(ctx, "AAC-LC")
	dlStart := time.Now()
	dlSpan := logging.BeginPerfSpan(ctx, d.logger, "cdn_download", "codec", "aac-lc")
	encrypted, err := func() (encryptedMedia, error) {
		defer cdnWatch.stop()
		defer releaseDownload()
		return backend.fetch(ctx, fetchRequest{
			codec: "aac-lc", uri: media.MediaURI,
			estimatedBytes: estimatedMediaBytes(song.DurationInMillis, aacLCBandwidth),
		}, func(done, total int64) {
			cdnWatch.noteBytes(done)
			if total > 0 {
				p := clampFrac(float64(done) / float64(total))
				set(domain.ItemDownloading, fmt.Sprintf("downloading %.0f%%", p*100), downloadProgress(done, p))
			}
		})
	}()
	if timings != nil {
		timings.download += time.Since(dlStart)
	}
	if err != nil {
		dlSpan.End("err", err.Error())
		releaseInFlight()
		return aacLCDownload{}, fmt.Errorf("download encrypted AAC-LC media: %w", err)
	}
	dlSpan.End("bytes", int64(len(encrypted.raw)))
	encrypted.releaseInFlight = releaseInFlight
	return aacLCDownload{media: media, encryptedMedia: encrypted}, nil
}

// decryptAACLC takes the already-downloaded encrypted bytes from
// fetchAACLCMedia, acquires the license before claiming a CPU decrypt slot,
// decrypts and progressively muxes into a flat M4A, and finalizes the file. On
// retry this re-runs without downloading media again.
func (d *Downloader) decryptAACLC(ctx context.Context, job domain.Job, item *domain.JobItem, song applemusic.Song, download aacLCDownload, awaitEnrich enrichAwait, outPath string, reporter jobs.Reporter, set publishStage, timings *trackTimings) error {
	backend := d.backend()
	// Flatten, verify, and tag on temp storage, then move the finished file to
	// its final path, same as downloadEnhancedCodec (see finalizeToOutput).
	staged, cleanupStaged, err := backend.stage(download.encryptedMedia)
	if err != nil {
		return fmt.Errorf("create flatten output: %w", err)
	}
	defer cleanupStaged()
	input, inputSize, closeInput, err := download.open()
	if err != nil {
		return fmt.Errorf("open downloaded media: %w", err)
	}
	defer closeInput()

	// Acquire the Widevine license over the network BEFORE claiming a CPU
	// decrypt slot so network latency never holds back parallel decryptions.
	set(domain.ItemWaitingDecrypt, "acquiring Widevine license", nil)
	stopKeyWatch := d.watchSlowStage(ctx, d.slowThresholds().KeyWait, domain.WaitKeySlow, "key", "waiting for Widevine decryption license")
	keyStart := time.Now()
	keySpan := logging.BeginPerfSpan(ctx, d.logger, "prepare_keys", "codec", "aac-lc", "detail", "widevine")
	aacLCKeys, err := backend.prepareAACLCKeys(ctx, song.ID, download.media)
	stopKeyWatch()
	if timings != nil {
		timings.keyWait += time.Since(keyStart)
	}
	if err != nil {
		keySpan.End("err", err.Error())
		return err
	}
	keySpan.End()

	releaseDecrypt, err := acquirePermitSpan(ctx, d.logger, d.decryptLimit, "wait_decrypt", func() {
		set(domain.ItemWaitingDecrypt, "waiting for decrypt slot", nil)
	})
	if err != nil {
		return err
	}
	set(domain.ItemDecrypting, "decrypting AAC-LC", startDecrypt)
	stopDecWatch := d.watchSlowStage(ctx, d.slowThresholds().Decrypt, domain.WaitDecryptSlow, "decrypt", "decrypting and remuxing AAC-LC audio")
	defer stopDecWatch()
	// afterInput is the successful producer boundary, while this defer covers
	// producer, muxer, and cancellation failures. Keep a local once even though
	// Semaphore's release is itself idempotent: ownership is explicit here and
	// future limiter implementations cannot over-release.
	var releaseDecryptOnce sync.Once
	releaseDecryptPermit := func() { releaseDecryptOnce.Do(releaseDecrypt) }
	defer releaseDecryptPermit()
	decStart := time.Now()
	decSpan := logging.BeginPerfSpan(ctx, d.logger, "decrypt_mux", "codec", "aac-lc")
	err = backend.decrypt(ctx, decryptRequest{
		codec: "aac-lc", songID: song.ID, input: input, size: inputSize, staged: staged, aacLC: download.media, aacLCKeys: aacLCKeys,
	}, decryptHooks{
		// AAC-LC decrypts in one pass with no intermediate byte count to
		// report, so the decrypt meter jumps straight from 0 to 1 at the
		// remux boundary below rather than sweeping.
		ready: func() { set(domain.ItemDecrypting, "decrypting AAC-LC", nil) },
		afterInput: func() {
			// Decryption has consumed the immutable retry buffer: release both
			// permits before the container's final flush and publish remuxing
			// until the remuxer finishes.
			releaseDecryptPermit()
			download.release()
			set(domain.ItemRemuxing, "remuxing AAC-LC", decryptFrac(1))
		},
		inlineChecked: func(check inlineAudioCheck) {
			c := check
			staged.inlineCheck = &c
		},
	})
	if timings != nil {
		timings.decrypt += time.Since(decStart)
	}
	if err != nil {
		stopDecWatch()
		decSpan.End("err", err.Error())
		return err
	}
	stopDecWatch()
	decSpan.End()
	set(domain.ItemRemuxing, "AAC-LC remuxed", markRemuxed)

	// The pure-Go progressive muxer also normalises the M4A brand and creates
	// the moov.udta.meta.ilst structure that go-mp4tag writes into. The
	// decrypted WebPlayback asset has no udta box, so tagging would otherwise
	// fail.
	return d.finalizeTrackOutput(ctx, backend, trackOutput{
		job: job, item: item, reporter: reporter, song: song, codec: "aac-lc",
		quality:     aacLCQualityLabel,
		awaitEnrich: awaitEnrich, staged: staged, outPath: outPath,
		labels: aacLCOutputLabels, timings: timings,
	}, set)
}
