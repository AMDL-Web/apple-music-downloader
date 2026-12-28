package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"
)

// pollStatus uses the wait context's deadline for both the pause and the
// GET. Check the time as well as cancellation because the poll timer can
// fire just before the context timer at the same deadline.
func (e *env) pollStatus(ctx context.Context, interval time.Duration, path string, query url.Values) (raw json.RawMessage, timedOut bool, err error) {
	deadline, _ := ctx.Deadline()
	select {
	case <-ctx.Done():
	case <-time.After(interval):
		if time.Now().Before(deadline) {
			raw, err = e.c.Call(ctx, http.MethodGet, path, query, nil)
		}
	}
	if parentErr := e.ctx.Err(); parentErr != nil {
		return nil, false, parentErr
	}
	if !time.Now().Before(deadline) {
		return nil, true, nil
	}
	return raw, false, err
}
