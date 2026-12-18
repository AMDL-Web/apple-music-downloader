package applemusic

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"amdl/internal/usertoken"
)

const stationTracksBody = `{"data":[{"id":"ra.1","type":"stations","attributes":{"name":"My Station","isLive":false,"artwork":{"url":"station-art"},"playParams":{"format":"tracks"}}}]}`

func TestStationTracksResolvesTracksFormat(t *testing.T) {
	t.Parallel()
	var gotMediaToken, nextTracksMethod, nextTracksLimit string
	nextTracks := fixture(t, "catalog/station-next-tracks.json")
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		switch req.URL.Path {
		case "/v1/catalog/us/stations/ra.1":
			return jsonResponse(http.StatusOK, stationTracksBody)
		case "/v1/me/stations/next-tracks/ra.1":
			gotMediaToken = req.Header.Get("Media-User-Token")
			nextTracksMethod = req.Method
			nextTracksLimit = req.URL.Query().Get("limit")
			return jsonResponse(http.StatusOK, nextTracks)
		}
		return jsonResponse(http.StatusNotFound, "unexpected path: "+req.URL.RequestURI())
	})

	station, err := client.StationTracks(context.Background(), "us", "ra.1", "media-token-xyz")
	if err != nil {
		t.Fatal(err)
	}
	if station.Type != TypeStation || station.Name != "My Station" || station.ArtworkURL != "station-art" {
		t.Fatalf("station = %+v", station)
	}
	if got, want := trackIDs(station.Tracks), []string{"song-1", "video-1", "song-2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("track IDs = %#v, want %#v", got, want)
	}
	if !station.Tracks[1].IsMusicVideo() {
		t.Fatalf("station track %s IsMusicVideo() = false, want true", station.Tracks[1].ID)
	}
	if gotMediaToken != "media-token-xyz" {
		t.Fatalf("Media-User-Token header = %q", gotMediaToken)
	}
	if nextTracksMethod != http.MethodPost {
		t.Fatalf("next-tracks method = %q, want POST", nextTracksMethod)
	}
	// The limit is how many songs a station job captures; changing it changes
	// what every station download resolves to.
	if nextTracksLimit != "10" {
		t.Fatalf("next-tracks limit = %q, want 10", nextTracksLimit)
	}
}

// A live station and a missing media-user-token are both refused from the
// station resource alone: neither may reach next-tracks.
func TestStationTracksRefusesBeforeNextTracks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, id, station, mediaToken string
	}{
		{"live stream", "ra.live", `{"data":[{"id":"ra.live","type":"stations","attributes":{"name":"Apple Music 1","isLive":true,"playParams":{"format":"stream"}}}]}`, "media-token-xyz"},
		{"missing media-user-token", "ra.1", `{"data":[{"id":"ra.1","type":"stations","attributes":{"name":"My Station","playParams":{"format":"tracks"}}}]}`, "  "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
				if req.URL.Path == "/v1/catalog/us/stations/"+tt.id {
					return jsonResponse(http.StatusOK, tt.station)
				}
				t.Errorf("unexpected request to %s", req.URL.RequestURI())
				return jsonResponse(http.StatusTeapot, "unexpected")
			})
			if _, err := client.StationTracks(context.Background(), "us", tt.id, tt.mediaToken); err == nil {
				t.Fatal("StationTracks succeeded, want a refusal")
			}
		})
	}
}

func TestStationReusesClassificationWithoutCachingNextTracks(t *testing.T) {
	t.Parallel()
	var metadata, next int
	client := newTestClient(t, enUS, func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case "/v1/catalog/us/stations/ra.1", "/v1/catalog/jp/stations/ra.1":
			metadata++
			return jsonResponse(http.StatusOK, stationTracksBody)
		case "/v1/me/stations/next-tracks/ra.1":
			next++
			return jsonResponse(http.StatusOK, `{"data":[]}`)
		}
		t.Errorf("unexpected request %s", r.URL)
		return jsonResponse(http.StatusNotFound, `{}`)
	})
	if _, err := client.Station(t.Context(), "us", "ra.1"); err != nil {
		t.Fatal(err)
	}
	for _, sf := range []string{"us", "us", "jp"} {
		if _, err := client.StationTracks(t.Context(), sf, "ra.1", "media-token"); err != nil {
			t.Fatal(err)
		}
	}
	if metadata != 2 || next != 3 {
		t.Fatalf("station reads = %d, next-tracks = %d", metadata, next)
	}
}

func TestStationRefusalBelongsOnlyToTheAuthenticatedRequestAndLogin(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"lookup", "tracks", "replaced"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			p := usertoken.New()
			defer p.Close()
			if err := p.LoadManual(t.TempDir()); err != nil {
				t.Fatal(err)
			}
			id := p.DefaultAccount()
			raw := strings.Repeat("A", 32)
			set := func() {
				if _, err := p.SetManual(id, raw, usertoken.ManualOverride); err != nil {
					t.Error(err)
				}
			}
			set()
			pass := p.BeginPass(t.Context(), id)
			ctx, cancel := pass.Bind(t.Context())
			defer cancel()
			posts := 0
			c := newTestClient(t, libraryConfig, func(r *http.Request) *http.Response {
				if r.Method == http.MethodGet {
					if r.Header.Get("Media-User-Token") != "" {
						t.Error("personal token on metadata read")
					}
					if stage == "lookup" {
						return jsonResponse(403, "{}")
					}
					return jsonResponse(200, stationTracksBody)
				}
				posts++
				if r.Header.Get("Media-User-Token") != raw {
					t.Error("wrong credential on next-tracks")
				}
				if stage == "replaced" {
					set()
				}
				return jsonResponse(403, "{}")
			})
			if _, err := c.StationTracks(ctx, "jp", "ra.1", pass.Initial()); err == nil {
				t.Fatal("expected rejection")
			}
			m, _ := p.ManualFor(id)
			if m.Rejected != (stage == "tracks") || posts > 1 || (posts == 0) != (stage == "lookup") {
				t.Fatalf("rejected=%v posts=%d", m.Rejected, posts)
			}
		})
	}
}
