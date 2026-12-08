// Package limits provides the process-wide concurrency controls shared by
// Apple catalog requests, media pipeline stages, and amcore's ampapi/Store gates.
package limits

import (
	"context"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// BackgroundPriority is the lowest priority rank for background sync tasks so
// they never outrank interactive API requests (untagged) or active download
// jobs when shared pools are contended.
const BackgroundPriority int64 = ampapi.BackgroundPriority

// Semaphore is a context-aware concurrency semaphore whose contended permits
// are granted by primary priority, subpriority, then FIFO arrival order.
type Semaphore = ampapi.Semaphore

// NewSemaphore returns a Semaphore admitting up to limit concurrent holders.
func NewSemaphore(limit int) *Semaphore {
	return ampapi.NewSemaphore(limit)
}

// WithPriority tags ctx so every pool Acquire made through it competes at the
// given rank across AMDL limits, ampapi.Client, and amcore's StoreGate.
func WithPriority(ctx context.Context, priority int64) context.Context {
	return ampapi.WithPriority(ctx, priority)
}

// WithSubpriority adds a tie-breaker beneath the primary priority.
func WithSubpriority(ctx context.Context, subpriority int64) context.Context {
	return ampapi.WithSubpriority(ctx, subpriority)
}

// PriorityFromContext reports the rank WithPriority attached, if any.
func PriorityFromContext(ctx context.Context) (int64, bool) {
	return ampapi.PriorityFromContext(ctx)
}

// SubpriorityFromContext reports the tie-breaker WithSubpriority attached, if any.
func SubpriorityFromContext(ctx context.Context) (int64, bool) {
	return ampapi.SubpriorityFromContext(ctx)
}
