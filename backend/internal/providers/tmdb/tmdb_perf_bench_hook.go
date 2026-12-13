//go:build perf

package tmdb

import "golang.org/x/time/rate"

// SetRateLimiterForBench replaces the package-level TMDB rate limiter for isolated local-mock benchmarks.
func SetRateLimiterForBench(l *rate.Limiter) func() {
	prev := requestLimiter
	requestLimiter = l
	return func() {
		requestLimiter = prev
	}
}
