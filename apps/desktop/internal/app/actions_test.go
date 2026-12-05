package app

import (
	"testing"

	"github.com/egoist/mygo/transfer"
)

func TestClipboardDataText(t *testing.T) {
	t.Parallel()
	const (
		albumURL = "https://music.apple.com/us/album/igor/1463409338"
		songURL  = "https://music.apple.com/us/song/earfquake/1463409339"
	)

	cases := []struct {
		name string
		data transfer.Data
		want string
	}{
		{
			name: "empty",
			data: transfer.Data{},
			want: "",
		},
		{
			name: "plain text only",
			data: transfer.TextData(albumURL),
			want: albumURL,
		},
		{
			name: "uri list only",
			data: transfer.New(transfer.NewItem(transfer.Bytes(transfer.URIList, []byte(albumURL+"\r\n")))),
			want: albumURL,
		},
		{
			name: "identical uri and text are deduplicated",
			data: transfer.New(transfer.NewItem(
				transfer.Bytes(transfer.URIList, []byte(albumURL)),
				transfer.Bytes(transfer.Text, []byte(" "+albumURL+" \n")),
			)),
			want: albumURL,
		},
		{
			name: "distinct uri and text are both kept",
			data: transfer.New(transfer.NewItem(
				transfer.Bytes(transfer.URIList, []byte(albumURL)),
				transfer.Bytes(transfer.Text, []byte(songURL)),
			)),
			want: albumURL + "\n" + songURL,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := clipboardDataText(tc.data); got != tc.want {
				t.Errorf("clipboardDataText() = %q, want %q", got, tc.want)
			}
		})
	}
}
