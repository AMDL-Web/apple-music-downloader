package app

import "time"

type videoHandoff struct {
	started      time.Time
	target, lead time.Duration
	waiting      bool
	resumed      time.Time
	fade         time.Time
	mix          float64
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
		h.lead = min(2*time.Second, max(200*time.Millisecond, 2*h.lead))
		h.target = live + h.lead
	} else {
		h.target = max(0, live-75*time.Millisecond)
	}
	return h.target, false, false
}
