package store

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"amdl/internal/client"
)

func TestSuggestionsKeepThreeResultsWhenServerCapsAnExactMatch(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/search/suggestions" || r.URL.Query().Get("term") != "yoas" {
			http.NotFound(w, r)
			return
		}
		n, err := strconv.Atoi(r.URL.Query().Get("limit"))
		if err != nil || n < 1 {
			http.Error(w, "need positive limit", http.StatusBadRequest)
			return
		}
		all := []string{"YOAS", "first", "second", "third", "fourth"}
		if err := json.NewEncoder(w).Encode(map[string]any{"term": "yoas", "suggestions": all[:min(n, len(all))]}); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	s, _ := newTestStore(t)
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.client = c
	s.ctx = t.Context()
	s.SetAfter(func(_ time.Duration, f func()) { f() })
	ready := make(chan []string, 1)
	cancel := s.Suggest("yoas", func(out []string) { ready <- out })
	defer cancel()
	select {
	case got := <-ready:
		if !slices.Equal(got, []string{"first", "second", "third"}) {
			t.Fatalf("got %v after filtering exact match, want three completions", got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("suggestion never returned")
	}
}
