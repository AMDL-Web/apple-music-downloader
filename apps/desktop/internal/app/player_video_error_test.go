//go:build !js

package app

import (
	"errors"
	"testing"
)

func TestClassifyVideoRuntimeErrorDetectsMissingGStreamerPlugins(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "http-404", err: errors.New("HTTP 404 not found"), want: false},
		{name: "english-uri-handler", err: errors.New(`No URI handler implemented for "http"`), want: true},
		{name: "zh-hans-uri-handler", err: errors.New(`未实现 "http" 的 URI 处理器。`), want: true},
		{name: "zh-hant-uri-handler", err: errors.New(`未實作 "http" 的 URI 處理器`), want: true},
		{name: "ja-uri-handler", err: errors.New(`"http" の URIハンドラ が見つかりません`), want: true},
		{name: "souphttpsrc", err: errors.New("missing plugin: souphttpsrc"), want: true},
		{name: "hlsdemux", err: errors.New("no such element hlsdemux"), want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isVideoPluginError(tc.err); got != tc.want {
				t.Fatalf("isVideoPluginError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
