package store

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"

	"amdl/apps/desktop/internal/testkit"
)

// live connects a store to h on a local listener. Its posts wait on the
// test's thread until settle runs them, as the UI thread runs them, and
// its pauses (SetAfter) are over at once.
func live(t *testing.T, h http.Handler) (*Store, func(until func() bool)) {
	t.Helper()
	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)
	s.Connect(testkit.Serve(t, h))
	t.Cleanup(s.Close)
	return s, th.Until
}

type inProcHandler struct{ h http.Handler }

func (rt inProcHandler) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/api/v1/downloads/events" {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	rec := httptest.NewRecorder()
	rt.h.ServeHTTP(rec, r)
	if err := r.Context().Err(); err != nil && !rec.Flushed && rec.Body.Len() == 0 {
		return nil, err
	}
	res := rec.Result()
	res.Request = r
	return res, nil
}

// liveInProc connects a store to h in process so tests can run inside a
// synctest bubble without loopback sockets.
func liveInProc(t *testing.T, h http.Handler) (*Store, *testkit.Thread) {
	t.Helper()
	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)
	s.Connect(testkit.Client(t, "http://store.test", inProcHandler{h: h}))
	t.Cleanup(func() {
		s.Close()
		synctest.Wait()
	})
	return s, th
}
