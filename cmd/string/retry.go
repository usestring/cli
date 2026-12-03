package main

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// A fetch or a search waits firstRetryWait before it is sent again, and three
// times as long before each retry after that, up to longestRetryWait. Each
// wait is made up to a quarter shorter or longer at random, so that callers
// turned away at the same moment don't all come back together. An answer that
// asks for a wait longer than longestRetryAfter is not retried: holding the
// command that long would hide what happened from whoever runs it.
const (
	firstRetryWait    = 500 * time.Millisecond
	longestRetryWait  = 10 * time.Second
	longestRetryAfter = 10 * time.Second
)

// retryWait is how long to wait before a fetch or a search is sent again
// after its try number tries, counted from 0, failed with err, and false when
// sending it again can't help.
//
// It can when no answer came, or the answer broke off, but not when a time
// limit ran out, TLS failed, or a sandbox blocks the network: those come
// again. It can after a 502, 503 or 504, unless String says it can't, and
// after a 429 that gives a Retry-After. The wait is at least the Retry-After,
// and a 429 without one is left alone.
func (c apiClient) retryWait(err error, tries int) (time.Duration, bool) {
	var f *failure
	if !errors.As(err, &f) || f.retryable != nil && !*f.retryable {
		return 0, false
	}
	wait := firstRetryWait
	for range tries {
		wait = min(3*wait, longestRetryWait)
	}
	wait = time.Duration(float64(wait) * (0.75 + c.rt.draw()/2))
	switch f.status {
	case 0:
		return wait, f.code == "failed" && f.reason != "tls"
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusTooManyRequests:
		if f.retryAfter == nil {
			return wait, f.status != http.StatusTooManyRequests
		}
		// Compared in seconds, since a huge Retry-After overflows a Duration.
		asked := *f.retryAfter
		return max(wait, time.Duration(asked)*time.Second), asked <= int64(longestRetryAfter/time.Second)
	}
	return 0, false
}

// briefWait writes a wait of a few seconds as 0.4s, 1.6s or 3s.
func briefWait(d time.Duration) string {
	return strings.TrimSuffix(strconv.FormatFloat(d.Seconds(), 'f', 1, 64), ".0") + "s"
}
