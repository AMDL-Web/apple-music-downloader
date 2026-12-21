// Package playerrpc is the playback control contract shared by the backend,
// Wasm and remote desktop. It does not import the server or the audio engine.
package playerrpc

import (
	"context"
	"fmt"

	"github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/SyngUp/amcore-hiro-go/playback/stereo"
	"github.com/SyngUp/amcore-hiro-go/schedule"
)

const Path = "/api/v1/rpc/player"

// Service is implemented by both the backend and the typed remote client.
type Service interface {
	Resolve(context.Context, ResolveRequest) (ResolveResult, error)
	ResolveVideo(context.Context, VideoResolveRequest) (VideoResolveResult, error)
	Streams(context.Context, SongRequest) ([]stereo.Stream, error)
	Lyrics(context.Context, LyricsRequest) ([]lyrics.ResolvedLine, error)
	SongCredits(context.Context, string, string) (SongCredits, error)
	SongMotion(context.Context, string, string) (string, error)
	RecordActivity(context.Context, ActivityEvent) error
	RevokeActivity(context.Context) error
}

// Method pairs each wire name with its parameter and result types. Both the
// caller and the server binding infer their signatures from these constants.
type Method[P, R any] string

const (
	Resolve        Method[ResolveRequest, ResolveResult]           = "resolve"
	ResolveVideo   Method[VideoResolveRequest, VideoResolveResult] = "resolveVideo"
	Streams        Method[SongRequest, []stereo.Stream]            = "streams"
	Lyrics         Method[LyricsRequest, []lyrics.ResolvedLine]    = "lyrics"
	Credits        Method[CatalogRequest, SongCredits]             = "credits"
	Motion         Method[CatalogRequest, string]                  = "motion"
	RecordActivity Method[ActivityEvent, struct{}]                 = "recordActivity"
	RevokeActivity Method[struct{}, struct{}]                      = "revokeActivity"
)

type Request[P any] struct {
	Method string `json:"method"`
	Params P      `json:"params"`
}

type Reply[R any] struct {
	Method string `json:"method"`
	Result R      `json:"result"`
}

// Client uses the host's transport, including its deadlines and API errors.
type Client func(ctx context.Context, request, reply any) error

var _ Service = Client(nil)

func (m Method[P, R]) call(ctx context.Context, c Client, params P) (R, error) {
	var reply Reply[*R]
	err := c(ctx, Request[P]{Method: string(m), Params: params}, &reply)
	if err == nil && (reply.Method != string(m) || reply.Result == nil) {
		err = fmt.Errorf("player RPC: invalid reply for %s", m)
	}
	if err != nil {
		var zero R
		return zero, err
	}
	return *reply.Result, nil
}

func (c Client) Resolve(ctx context.Context, req ResolveRequest) (ResolveResult, error) {
	return Resolve.call(ctx, c, req)
}

func (c Client) ResolveVideo(ctx context.Context, req VideoResolveRequest) (VideoResolveResult, error) {
	return ResolveVideo.call(ctx, c, req)
}

func (c Client) Streams(ctx context.Context, req SongRequest) ([]stereo.Stream, error) {
	return Streams.call(ctx, c, req)
}

func (c Client) Lyrics(ctx context.Context, req LyricsRequest) ([]lyrics.ResolvedLine, error) {
	if !req.Ahead {
		priority, ok := schedule.PriorityFromContext(ctx)
		req.Ahead = ok && priority == schedule.BackgroundPriority
	}
	return Lyrics.call(ctx, c, req)
}

func (c Client) SongCredits(ctx context.Context, storefront, songID string) (SongCredits, error) {
	return Credits.call(ctx, c, CatalogRequest{SongID: songID, Storefront: storefront})
}

func (c Client) SongMotion(ctx context.Context, storefront, songID string) (string, error) {
	return Motion.call(ctx, c, CatalogRequest{SongID: songID, Storefront: storefront})
}

func (c Client) RecordActivity(ctx context.Context, e ActivityEvent) error {
	_, err := RecordActivity.call(ctx, c, e)
	return err
}

func (c Client) RevokeActivity(ctx context.Context) error {
	_, err := RevokeActivity.call(ctx, c, struct{}{})
	return err
}
