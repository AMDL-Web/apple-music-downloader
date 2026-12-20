package listening

import (
	"slices"

	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/player"
	"github.com/SyngUp/amcore-hiro-go/queue"
)

// Both lists contain occurrence numbers, not IDs (a song may occur twice).
// The SDK starts at slot zero. Rotate its copy, never the displayed order.
// Changing shuffle only changes order: the active decoder stays in place.
type playOrder struct {
	order   []int
	slots   queue.Order
	shuffle bool
	repeat  player.RepeatMode
}

// The SDK may still be using this plan when the control loop reorders.
func (q playOrder) snapshot() *playOrder {
	q.order = slices.Clone(q.order)
	q.slots.Order = slices.Clone(q.slots.Order)
	return &q
}

func (q playOrder) plan() queue.Order {
	return queue.Order{Order: q.order, Shuffle: q.shuffle, Repeat: int(q.repeat)}
}

func (q *playOrder) reorder(n, current int, shuffle bool) {
	plan := q.plan()
	plan.Reorder(n, current, shuffle)
	q.order, q.shuffle = plan.Order, plan.Shuffle
}

func (q *playOrder) restore(n, current int, shuffle bool, saved []int) {
	if ValidOrder(saved, n) {
		q.order = slices.Clone(saved)
		q.shuffle = shuffle
		return
	}
	q.reorder(n, current, shuffle)
}

func (q *playOrder) rotate(ids []string, index int) []amsdk.Song {
	q.slots.Order = slices.Concat(q.order[index:], q.order[:index])
	songs := make([]amsdk.Song, len(ids))
	for i, occurrence := range q.slots.Order {
		songs[i] = amsdk.SongFromID(ids[occurrence])
	}
	return songs
}

func (q playOrder) indexOf(occurrence int) int { return q.plan().IndexOf(occurrence) }
func (q playOrder) index(slot int) int         { return q.indexOf(q.slots.Occurrence(slot)) }
func (q playOrder) slot(index int) int         { return q.slots.IndexOf(q.plan().Occurrence(index)) }

func (q playOrder) step(index, delta int) int {
	return q.plan().Step(index, delta)
}

func (q playOrder) next(slot int) int {
	if i := q.plan().AutoNext(q.index(slot)); i >= 0 {
		return q.slot(i)
	}
	return -1
}
