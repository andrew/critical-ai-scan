package main

import (
	"testing"

	"github.com/chaoss/disclosure/detection"
	"github.com/chaoss/disclosure/detection/toolmention"
	"github.com/chaoss/disclosure/detection/trailer"
)

func BenchmarkTrailerDetectorNoMatch(b *testing.B) {
	detector := &trailer.Detector{}
	input := detection.Input{CommitMessage: "Fix timeout handling in the HTTP client"}
	for b.Loop() {
		detector.Detect(input)
	}
}

func BenchmarkTrailerPrefilterNoMatch(b *testing.B) {
	message := "Fix timeout handling in the HTTP client"
	input := detection.Input{CommitMessage: message}
	detector := &trailer.Detector{}
	for b.Loop() {
		if shouldScanTrailers(message) {
			detector.Detect(input)
		}
	}
}

func BenchmarkToolMentionDetectorNoMatch(b *testing.B) {
	detector := &toolmention.Detector{}
	input := detection.Input{CommitMessage: "Fix timeout handling in the HTTP client"}
	for b.Loop() {
		detector.Detect(input)
	}
}
