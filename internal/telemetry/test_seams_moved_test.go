package telemetry

import (
	"time"

	"github.com/asheshgoplani/agent-deck/internal/managed"
)

// Moved from internal/telemetry/buckets.go.
//
// MSBucket buckets a latency.
func MSBucket(d time.Duration) string {
	ms := time.Millisecond
	return pick(bucketLabels[BucketMS], d, 50*ms, 100*ms, 250*ms, 500*ms, 1000*ms, 2000*ms, 5000*ms)
}

// Moved from internal/telemetry/buckets.go.
//
// RatingBucket buckets a 1-5 rating.
func RatingBucket(r int) string {
	return pick(bucketLabels[BucketRating], r, 3, 4)
}

// Moved from internal/telemetry/config.go.
//
// ManagedLevelCeiling returns the managed ceiling for status output: "off",
// "basic" or "" for none.
func ManagedLevelCeiling() string {
	switch {
	case managedOff || managedUnreadable:
		return managed.LevelOff
	case managedLevel == LevelBasic:
		return managed.LevelBasic
	}
	return ""
}
