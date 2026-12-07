package wrapper

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/limits"

	amwrapper "github.com/AMDL-Web/amcore-go/wrapper"
)

// writeReply writes a wrapper-lite envelope with HTTP 200, as wrapper-lite
// answers every handled request.
func writeReply(w http.ResponseWriter, code int, msg string, data any) {
	w.Header().Set("Content-Type", "application/json")
	body := map[string]any{"code": code, "msg": msg}
	if data != nil {
		body["data"] = data
	}
	_ = json.NewEncoder(w).Encode(body)
}

// newTestClient is a client of a wrapper served by handler on a real local
// listener. Key retries do not wait.
func newTestClient(t *testing.T, handler http.Handler, extra ...ClientOption) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	opts := []ClientOption{
		amwrapper.WithRetryDelays([]time.Duration{0, 0, 0}),
	}
	opts = append(opts, extra...)
	c, err := NewClient(config.WrapperConfig{Address: srv.URL, TimeoutSeconds: 5}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// trackCtx is the context a job's track i runs under.
func trackCtx(i int) context.Context {
	return limits.WithSubpriority(limits.WithPriority(context.Background(), 1), int64(i))
}
