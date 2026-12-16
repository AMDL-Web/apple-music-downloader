//go:build !js

package main

import (
	"math/rand/v2"
	"slices"

	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/player"
)

// Both lists contain occurrence numbers, not IDs (a song may occur twice).
// The SDK starts at slot zero. Rotate its copy, never the displayed order.
// Changing shuffle only changes order: the active decoder stays in place.
type playOrder struct {
	order, slots []int
	shuffle      bool
	repeat       player.RepeatMode
}

// Slices are replaced, not edited, once published to the SDK's WithNext.
func (q playOrder) snapshot() *playOrder { return &q }

func (q *playOrder) reorder(n, current int, shuffle bool) {
	q.shuffle = shuffle
	q.order = make([]int, n)
	for i := range q.order {
		q.order[i] = i
	}
	if shuffle {
		q.order[0], q.order[current] = current, 0
		tail := q.order[1:]
		rand.Shuffle(len(tail), func(i, j int) { tail[i], tail[j] = tail[j], tail[i] })
	}
}

func (q *playOrder) rotate(ids []string, index int) []amsdk.Song {
	q.slots = slices.Concat(q.order[index:], q.order[:index])
	songs := make([]amsdk.Song, len(ids))
	for i, occurrence := range q.slots {
		songs[i] = amsdk.SongFromID(ids[occurrence])
	}
	return songs
}

func (q playOrder) indexOf(occurrence int) int { return slices.Index(q.order, occurrence) }
func (q playOrder) index(slot int) int         { return q.indexOf(q.slots[slot]) }
func (q playOrder) slot(index int) int         { return slices.Index(q.slots, q.order[index]) }

func (q playOrder) step(index, delta int) int {
	n := len(q.order)
	i := index + delta
	if q.repeat == player.RepeatAll {
		return (i + n) % n
	}
	if i < 0 || i >= n {
		return -1
	}
	return i
}

func (q playOrder) next(slot int) int {
	if q.repeat == player.RepeatOne {
		return slot
	}
	if i := q.step(q.index(slot), 1); i >= 0 {
		return q.slot(i)
	}
	return -1
}
