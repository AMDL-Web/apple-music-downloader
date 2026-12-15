package api

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

// Count a group of overlapping transfers as one observation. An album's
// fastest tracks finishing first says nothing about a slowdown at its tail.
// Compare solo and parallel downloads against their own recent history.
type mediaCDNHealth struct {
	started            time.Time
	bytes              int64
	peak               int
	retried            bool
	batchMBps          float64
	solo, group        mediaCDNSpeedHistory
	troubled, failures int
}

func (h *mediaCDNHealth) begin(now time.Time, active int) {
	if active == 0 {
		h.started, h.bytes = now, 0
		h.peak, h.retried, h.batchMBps = 0, false, 0
	}
	h.peak = max(h.peak, active+1)
}

func isMediaCDNTransportError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var netErr net.Error
	return errors.Is(err, cdnhttp.ErrTransferStalled) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &netErr)
}

func (h *mediaCDNHealth) observePlaylistError(err error) bool {
	if !isMediaCDNTransportError(err) {
		return false
	}
	h.failures++
	h.troubled++
	return h.troubled >= 2
}

// Only consecutive transport errors justify dropping an automatic override
// immediately. Retried chunks and sustained slowdowns request verification.
func (h *mediaCDNHealth) observe(now time.Time, remaining int, r cdnhttp.DownloadResult, err error) bool {
	if err != nil {
		h.started = time.Time{}
		if !isMediaCDNTransportError(err) {
			return false // Cancellations and local errors say nothing about the route.
		}
		h.failures++
		h.troubled++
		return h.troubled >= 2
	}
	h.failures = 0
	h.retried = h.retried || r.ChunkRetries > 0 || r.HedgesFailed > 0
	if r.ChunkRetries >= 2 || r.HedgesFailed > 0 {
		h.troubled++
	} else {
		h.troubled = 0
	}
	if r.ResumedFrom != 0 || r.Written == 0 {
		h.started = time.Time{} // Do not time partial or cached checkpoints.
	}
	h.bytes += r.Written
	if remaining > 0 || h.started.IsZero() || h.bytes < 4<<20 || !now.After(h.started) {
		return h.troubled >= 2
	}
	history := &h.solo
	if h.peak > 1 {
		history = &h.group
	}
	elapsed := now.Sub(h.started)
	rate := float64(h.bytes) / (1 << 20) / elapsed.Seconds()
	if h.peak >= mediaCDNValidationTracks && !h.retried && elapsed >= time.Second &&
		h.bytes >= mediaCDNValidationTracks*mediaCDNValidationMaxBytes {
		h.batchMBps = rate
	}
	return history.slow(rate) || h.troubled >= 2
}

// A short test may understate sustained throughput on a busy route. The
// last clean parallel batch can veto a switch, never propose one. Require
// it to beat even the challenger's best trial by the usual 10% margin.
func (h *mediaCDNHealth) keepLiveRoute(winner MediaCDNPreset) bool {
	if h.batchMBps == 0 || h.group.lows > 0 || len(winner.Samples) == 0 || len(winner.ValidationMBps) == 0 {
		return false
	}
	peak := max(slices.Max(winner.Samples), slices.Max(winner.ValidationMBps))
	return h.batchMBps*10 >= peak*11
}

type mediaCDNSpeedHistory struct {
	rates      [3]float64
	next, lows int
}

func (h *mediaCDNSpeedHistory) slow(rate float64) bool {
	if h.next >= len(h.rates) {
		sorted := h.rates
		slices.Sort(sorted[:])
		if rate < 0.45*sorted[1] {
			h.lows++
			return h.lows >= 3
		}
	}
	h.lows = 0
	h.rates[h.next%len(h.rates)] = rate
	h.next++
	return false
}
