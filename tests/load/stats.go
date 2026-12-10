package main

import (
	"math"
	"slices"
	"time"
)

// percentile returns the p-th percentile (0 < p ≤ 100) of durations by the
// nearest-rank method, or 0 for none.
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	return sorted[min(max(rank, 1), len(sorted))-1]
}

// latencySummary is the frame-to-dashboard latencies of a run.
type latencySummary struct {
	Count              int
	P50, P95, P99, Max time.Duration
	Negative, Late     int // frames received before their own timestamp (clock skew), and frames not current (stale or history)
}

func summarize(latencies []time.Duration) latencySummary {
	sorted := slices.Clone(latencies)
	slices.Sort(sorted)
	s := latencySummary{Count: len(sorted), P50: percentile(sorted, 50), P95: percentile(sorted, 95), P99: percentile(sorted, 99)}
	if len(sorted) > 0 {
		s.Max = sorted[len(sorted)-1]
	}
	return s
}

// sample is one reading of a gauge, at an offset from the run's start.
type sample struct {
	At    time.Duration
	Value float64
}

// trend is a gauge over the run: its range, mean and least-squares fit.
type trend struct {
	First, Last, Min, Max, Mean float64
	// Growth is the fitted line's rise over the whole run; Relative is it
	// as a share of the mean.
	Growth, Relative float64
}

// fit describes samples by a least-squares line. Fewer than two samples, or
// all at one time, have no growth.
func fit(samples []sample) trend {
	if len(samples) == 0 {
		return trend{}
	}
	t := trend{First: samples[0].Value, Last: samples[len(samples)-1].Value, Min: math.Inf(1), Max: math.Inf(-1)}
	var sx, sy float64
	for _, s := range samples {
		sx += s.At.Seconds()
		sy += s.Value
		t.Min, t.Max = math.Min(t.Min, s.Value), math.Max(t.Max, s.Value)
	}
	n := float64(len(samples))
	mx, my := sx/n, sy/n
	t.Mean = my
	var sxy, sxx float64
	for _, s := range samples {
		dx := s.At.Seconds() - mx
		sxy += dx * (s.Value - my)
		sxx += dx * dx
	}
	if sxx == 0 {
		return t
	}
	span := samples[len(samples)-1].At.Seconds() - samples[0].At.Seconds()
	t.Growth = sxy / sxx * span
	if my != 0 {
		t.Relative = t.Growth / my
	}
	return t
}

// flat reports whether the trend grew by at most limit of its mean (a
// shrinking one is flat).
func (t trend) flat(limit float64) bool { return t.Relative <= limit }
