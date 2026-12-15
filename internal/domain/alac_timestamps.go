//go:build !js

package domain

import ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"

func formatALACDamageTimestamps(frameIndices []int, samplesPerFrame uint32, sampleRate, limit int) []string {
	report := ammp4.ALACRepairReport{
		DamagedFrameIndices: frameIndices,
		SamplesPerFrame:     samplesPerFrame,
	}
	return report.Timestamps(sampleRate, limit)
}
