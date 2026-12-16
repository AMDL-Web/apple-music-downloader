package playeripc

import (
	"math/rand/v2"
	"slices"
)

// Repeat modes shared by native player-addon and browser Wasm playback.
const (
	RepeatOff = 0
	RepeatOne = 1
	RepeatAll = 2
)

// QueueOrder maintains the displayed queue order (indices into the original
// track slice) across shuffle and repeat transitions, preserving duplicate
// song occurrences.
type QueueOrder struct {
	Order   []int
	Shuffle bool
	Repeat  int
}

// Reorder builds the queue order for n items. When shuffle is true, the
// original occurrence index current is pinned to display slot 0 and the
// remaining occurrences are shuffled after it.
func (q *QueueOrder) Reorder(n, current int, shuffle bool) {
	q.Shuffle = shuffle
	if n <= 0 {
		q.Order = nil
		return
	}
	if current < 0 || current >= n {
		current = 0
	}
	q.Order = make([]int, n)
	for i := range q.Order {
		q.Order[i] = i
	}
	if shuffle {
		q.Order[0], q.Order[current] = current, 0
		tail := q.Order[1:]
		rand.Shuffle(len(tail), func(i, j int) { tail[i], tail[j] = tail[j], tail[i] })
	}
}

// IndexOf returns the display index for original occurrence index, or -1.
func (q QueueOrder) IndexOf(occurrence int) int {
	return slices.Index(q.Order, occurrence)
}

// Occurrence returns the original track index at display index, or -1.
func (q QueueOrder) Occurrence(displayIndex int) int {
	if displayIndex < 0 || displayIndex >= len(q.Order) {
		return -1
	}
	return q.Order[displayIndex]
}

// Step advances displayIndex by delta (+1 or -1) for manual next/previous.
// Single repeat does not trap manual skips.
func (q QueueOrder) Step(displayIndex, delta int) int {
	n := len(q.Order)
	if n == 0 {
		return -1
	}
	i := displayIndex + delta
	if q.Repeat == RepeatAll {
		return ((i % n) + n) % n
	}
	if i < 0 || i >= n {
		return -1
	}
	return i
}

// AutoNext returns the next display index when the current track finishes
// naturally, or -1 when the queue should stop.
func (q QueueOrder) AutoNext(displayIndex int) int {
	if displayIndex < 0 || displayIndex >= len(q.Order) {
		return -1
	}
	if q.Repeat == RepeatOne {
		return displayIndex
	}
	return q.Step(displayIndex, 1)
}
