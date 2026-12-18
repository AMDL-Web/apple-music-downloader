//go:build !js

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/player"

	"amdl/apps/desktop/internal/playeripc"
)

// Exercise the actual pipe and SDK, without an account or output device.
func TestSkipBlockedStart(t *testing.T) {
	t.Parallel()
	type request struct {
		path   string
		stream playeripc.Stream
	}
	requests := make(chan request, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- request{r.URL.Path, playeripc.ReadStream(r.URL.Query())}
		<-r.Context().Done()
	}))
	defer server.Close()
	in, send := io.Pipe()
	receive, out := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- run(in, out)
		out.Close()
	}()
	defer func() {
		send.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	status := make(chan playeripc.Status, 32)
	go func() {
		defer close(status)
		dec := json.NewDecoder(receive)
		for {
			var st playeripc.Status
			if dec.Decode(&st) != nil {
				return
			}
			status <- st
		}
	}()
	enc := json.NewEncoder(send)
	if err := enc.Encode(playeripc.Start{IDs: []string{"11", "22", "33"}, Base: server.URL, Cache: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	want := func(id string, stream playeripc.Stream) {
		t.Helper()
		select {
		case got := <-requests:
			if got.path != "/resolve/"+id || got.stream != stream {
				t.Fatalf("got %+v, want song %s with %+v", got, id, stream)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("blocked waiting for song %s", id)
		}
	}
	want("11", playeripc.Stream{Level: "hires"})
	// Changing the profile must not restart the blocked selection. The
	// very next song must carry the new tier, fallback policy and mix.
	prefs := playeripc.AudioPreferences{Stream: playeripc.Stream{Level: "lossless", Policy: "strict", Atmos: "headphones"}}
	if err := enc.Encode(playeripc.Command{Action: "preferences", Preferences: &prefs}); err != nil {
		t.Fatal(err)
	}
	if err := enc.Encode(playeripc.Command{Action: "next"}); err != nil {
		t.Fatal(err)
	}
	want("22", prefs.Stream)
	// Requests for superseded selections may never reach HTTP. The reported
	// occurrences, however, must follow the commands even in a burst.
	for _, command := range []playeripc.Command{
		{Action: "next"}, {Action: "previous"}, {Action: "previous"},
		{Action: "playAt", Value: 2}, {Action: "repeat", Value: 2}, {Action: "next"},
	} {
		if err := enc.Encode(command); err != nil {
			t.Fatal(err)
		}
	}
	var got []int
	wantOrder := []int{0, 1, 2, 1, 0, 2, 0}
	timeout := time.After(2 * time.Second)
	for len(got) < len(wantOrder) {
		select {
		case st, ok := <-status:
			if !ok || st.Failure != "" {
				t.Fatalf("unexpected failure: %+v", st)
			}
			if st.ID != "" && (len(got) == 0 || st.Index != got[len(got)-1]) {
				got = append(got, st.Index)
			}
		case <-timeout:
			t.Fatalf("stalled after %v", got)
		}
	}
	if !slices.Equal(got, wantOrder) {
		t.Fatalf("selections %v, want %v", got, wantOrder)
	}
}

func TestQueueSuccessorAfterJump(t *testing.T) {
	t.Parallel()
	ids := []string{"11", "22", "11", "44"}
	var q playOrder
	q.reorder(len(ids), 0, false)
	q.rotate(ids, 2)
	if q.index(0) != 2 || q.next(0) != 1 || q.next(1) != -1 {
		t.Fatal("jump did not preserve duplicate occurrence or stop at queue end")
	}
	q.repeat = player.RepeatAll
	if q.next(1) != 2 || q.index(q.next(1)) != 0 {
		t.Fatal("automatic handoff should wrap to the first occurrence")
	}
	q.repeat = player.RepeatOne
	if q.next(1) != 1 || q.step(2, 1) != 3 {
		t.Fatal("single repeat must not trap manual skips")
	}
	q.repeat = player.RepeatOff
	published := q.snapshot()
	q.reorder(len(ids), 2, true)
	if q.index(0) != 0 || q.index(q.next(0)) != 1 {
		t.Fatal("shuffle should keep the decoder and replan its successor")
	}
	current := q.order[2]
	q.rotate(ids, 2)
	if published.index(0) != 2 || published.next(1) != -1 {
		t.Fatal("reorder or rotation mutated an in-flight SDK handoff")
	}
	q.reorder(len(ids), current, false)
	if q.index(0) != current {
		t.Fatal("unshuffle should restore original occurrence after a jump")
	}
}
