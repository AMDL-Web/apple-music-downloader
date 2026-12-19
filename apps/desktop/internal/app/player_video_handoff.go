package app

import "time"

type videoHandoff struct {
	started      time.Time
	target, lead time.Duration
	cold         bool
	waiting      bool
	resumed      time.Time
	fade         time.Time
	mix          float64
}

// prime queues the first seek before a native decoder has prerolled.
// Opening the container can be much slower than a subsequent seek.
func (h *videoHandoff) prime(now time.Time, live, lead time.Duration) time.Duration {
	h.started, h.target, h.lead, h.cold = now, live+lead, lead, true
	return h.target
}

// Ready stays true across seeks. Run the silent decoder through preroll
// before trusting its clock, then let the live source catch up if necessary.
func (h *videoHandoff) align(now time.Time, live, next time.Duration, advancing bool) (seek time.Duration, hold, ready bool) {
	const tolerance = 24 * time.Millisecond
	if !h.started.IsZero() {
		delta := next - live
		preroll := 40 * time.Millisecond
		if !advancing {
			preroll = min(preroll, live/2)
		}
		if !h.waiting && (next < h.target+preroll || next-h.target > now.Sub(h.started)+45*time.Millisecond) {
			return -1, false, false
		}
		if !advancing && (delta.Abs() <= 45*time.Millisecond || live < tolerance && next <= 100*time.Millisecond) {
			return -1, false, true
		}
		if advancing && !h.resumed.IsZero() && now.Sub(h.resumed) < 60*time.Millisecond {
			return -1, false, false
		}
		if advancing && delta.Abs() <= tolerance {
			if h.waiting {
				if delta > 8*time.Millisecond {
					return -1, true, false
				}
				h.waiting = false
				h.resumed = now
				return -1, false, false
			}
			return -1, false, true
		}
		if advancing && delta > 0 && delta <= h.lead+200*time.Millisecond {
			h.waiting = true
			return -1, true, false
		}
	}
	h.started, h.waiting, h.resumed = now, false, time.Time{}
	if advancing {
		if h.cold {
			// Do not double the entire startup latency on the first miss.
			// The decoder is running now. Back off only on subsequent misses.
			h.lead = 260 * time.Millisecond
		} else {
			h.lead = min(2*time.Second, max(200*time.Millisecond, 2*h.lead))
		}
		h.target = live + h.lead
	} else {
		h.target = max(0, live-75*time.Millisecond)
	}
	h.cold = false
	return h.target, false, false
}
