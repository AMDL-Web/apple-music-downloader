// Package limits provides the process-wide concurrency controls shared by
// Apple catalog requests, media pipeline stages, and amcore's ampapi/Store gates.
package limits

import (
	"context"

	"github.com/SyngUp/amcore-hiro-go/schedule"
)

// BackgroundPriority is the lowest priority rank for background sync tasks so
// they never outrank interactive API requests (untagged) or active download
// jobs when shared pools are contended.
const BackgroundPriority int64 = schedule.BackgroundPriority

// Semaphore is a context-aware concurrency semaphore whose contended permits
// are granted by primary priority, subpriority, then FIFO arrival order.
type Semaphore = schedule.Semaphore

// PriorityPromoter allows an active job's waiters queued inside shared
// Semaphores and RequestGates to dynamically raise their priority in place.
type PriorityPromoter = schedule.PriorityPromoter

// NewSemaphore returns a Semaphore admitting up to limit concurrent holders.
func NewSemaphore(limit int) *Semaphore {
	return schedule.NewSemaphore(limit)
}

// NewPriorityPromoter wraps parent with a mutable priority promoter cell.
func NewPriorityPromoter(parent context.Context) (*PriorityPromoter, context.Context) {
	return schedule.NewPriorityPromoter(parent)
}

// InheritPriority copies priority, subpriority, and any PriorityPromoter from
// src onto dst without inheriting cancellation.
func InheritPriority(dst, src context.Context) context.Context {
	return schedule.InheritPriority(dst, src)
}

// WithPriority tags ctx so every pool Acquire made through it competes at the
// given rank across AMDL limits, ampapi.Client, and amcore's StoreGate.
func WithPriority(ctx context.Context, priority int64) context.Context {
	return schedule.WithPriority(ctx, priority)
}

// WithSubpriority adds a tie-breaker beneath the primary priority.
func WithSubpriority(ctx context.Context, subpriority int64) context.Context {
	return schedule.WithSubpriority(ctx, subpriority)
}

// PriorityFromContext reports the rank WithPriority attached, if any.
func PriorityFromContext(ctx context.Context) (int64, bool) {
	return schedule.PriorityFromContext(ctx)
}

// SubpriorityFromContext reports the tie-breaker WithSubpriority attached, if any.
func SubpriorityFromContext(ctx context.Context) (int64, bool) {
	return schedule.SubpriorityFromContext(ctx)
}
