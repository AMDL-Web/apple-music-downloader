package app

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestComputeWebSafeArea(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		top       float32
		right     float32
		bottom    float32
		left      float32
		canvasH   float32
		visualTop float32
		visualH   float32
		want      ui.Insets
	}{
		{
			name:    "notch and home indicator only",
			top:     47,
			bottom:  34,
			canvasH: 844,
			visualH: 844,
			want:    ui.Insets{Top: 47, Bottom: 34},
		},
		{
			name:    "soft keyboard covers unshrunk canvas",
			top:     47,
			bottom:  0,
			canvasH: 844,
			visualH: 544,
			want:    ui.Insets{Top: 47, Bottom: 300},
		},
		{
			name:    "canvas already shrunk to visual viewport avoids double counting",
			top:     47,
			bottom:  0,
			canvasH: 544,
			visualH: 544,
			want:    ui.Insets{Top: 47, Bottom: 0},
		},
		{
			name:    "safe bottom and keyboard occlusion take max instead of sum",
			top:     47,
			bottom:  34,
			canvasH: 844,
			visualH: 544,
			want:    ui.Insets{Top: 47, Bottom: 300},
		},
		{
			name:    "sub-threshold browser chrome delta ignored",
			top:     47,
			bottom:  34,
			canvasH: 844,
			visualH: 820,
			want:    ui.Insets{Top: 47, Bottom: 34},
		},
		{
			name:    "negative inputs clamped to zero",
			top:     -4,
			right:   -2,
			bottom:  -8,
			left:    -1,
			canvasH: 800,
			visualH: 800,
			want:    ui.Insets{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := computeWebSafeArea(tc.top, tc.right, tc.bottom, tc.left, tc.canvasH, tc.visualTop, tc.visualH)
			if got != tc.want {
				t.Fatalf("computeWebSafeArea() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
