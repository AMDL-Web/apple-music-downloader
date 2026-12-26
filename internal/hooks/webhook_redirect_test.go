package hooks

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"amdl/internal/buildinfo"
)

func TestUnsignedWebhookDoesNotFollowRedirectsOrLeakSecrets(t *testing.T) {
	t.Parallel()

	var targetHits atomic.Int32
	var leakedHeader atomic.Value
	var leakedReferer atomic.Value
	var leakedBody atomic.Value
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		leakedHeader.Store(r.Header.Get("X-Plex-Token") + r.Header.Get("X-Gotify-Key"))
		leakedReferer.Store(r.Header.Get("Referer"))
		raw, _ := io.ReadAll(r.Body)
		leakedBody.Store(string(raw))
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	redirect302 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusFound)
	}))
	defer redirect302.Close()

	redirect307 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer redirect307.Close()

	payload := Payload{Event: "job_finished", Job: JobPayload{ID: "j1", Title: "Album"}}

	cases := []struct {
		name       string
		client     *http.Client
		entry      Entry
		wantStatus string
	}{
		{
			name:   "plex 302 does not leak X-Plex-Token via custom client",
			client: redirect302.Client(),
			entry: Entry{
				Name:    "plex",
				Type:    "webhook",
				Preset:  "plex",
				URL:     redirect302.URL + "/library/sections/all/refresh",
				Method:  http.MethodGet,
				Headers: map[string]string{"X-Plex-Token": "plex-secret-token"},
			},
			wantStatus: "302",
		},
		{
			name:   "navidrome 302 does not leak query secrets via Referer with default client",
			client: webhookClient,
			entry: Entry{
				Name:   "navidrome",
				Type:   "webhook",
				Preset: "navidrome",
				URL:    redirect302.URL + "/rest/startScan?u=admin&t=subsonic-secret-hash&s=salt123&v=1.16.1&c=amdl&f=json",
				Method: http.MethodGet,
			},
			wantStatus: "302",
		},
		{
			name:   "unsigned POST 307 does not leak custom auth header or replay body",
			client: webhookClient,
			entry: Entry{
				Name:    "bark",
				Type:    "webhook",
				Preset:  "bark",
				URL:     redirect307.URL + "/push",
				Method:  http.MethodPost,
				Headers: map[string]string{"X-Gotify-Key": "gotify-secret-key"},
				Body:    `{"device_key":"bark-secret-device-key","title":"done"}`,
			},
			wantStatus: "307",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := (&webhookRunner{client: tc.client}).Run(context.Background(), tc.entry, payload)
			if err == nil || !strings.Contains(err.Error(), tc.wantStatus) {
				t.Fatalf("Run err = %v, want unexpected status %s", err, tc.wantStatus)
			}
		})
	}

	if hits := targetHits.Load(); hits != 0 {
		t.Fatalf("redirect target received %d requests (header=%v referer=%v body=%v), want 0",
			hits, leakedHeader.Load(), leakedReferer.Load(), leakedBody.Load())
	}
}

func TestWebhookUserAgentDefaultAndOverride(t *testing.T) {
	t.Parallel()

	var seenUA atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUA.Store(r.Header.Get("User-Agent"))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	runner := &webhookRunner{client: srv.Client()}
	payload := Payload{Event: "job_finished", Job: JobPayload{ID: "job-ua"}}

	if err := runner.Run(context.Background(), Entry{
		Name:   "default-ua",
		Type:   "webhook",
		URL:    srv.URL,
		Method: http.MethodPost,
	}, payload); err != nil {
		t.Fatalf("default UA webhook Run: %v", err)
	}
	if got, want := seenUA.Load().(string), buildinfo.UserAgent(); got != want {
		t.Fatalf("default webhook User-Agent = %q, want %q", got, want)
	}

	if err := runner.Run(context.Background(), Entry{
		Name:    "custom-ua",
		Type:    "webhook",
		URL:     srv.URL,
		Method:  http.MethodPost,
		Headers: map[string]string{"user-agent": "custom-hook-client/1.0"},
	}, payload); err != nil {
		t.Fatalf("custom UA webhook Run: %v", err)
	}
	if got := seenUA.Load().(string); got != "custom-hook-client/1.0" {
		t.Fatalf("custom webhook User-Agent = %q, want custom-hook-client/1.0", got)
	}
}
