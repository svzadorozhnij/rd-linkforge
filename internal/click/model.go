// Package click holds the click-event model and the contracts of the analytics
// path. Events are append-only and best-effort.
package click

import "time"

// Click records one follow of a short link. Raw client addresses are never
// carried; the transport edge hashes them into IPHash.
type Click struct {
	Code      string
	OwnerID   string // who owns the link; routes live events and is not stored
	At        time.Time
	IPHash    string
	Referer   string
	UserAgent string
	Country   string
}

// Granularity is the bucket width of a time series.
type Granularity string

// Supported series granularities.
const (
	GranularityHour Granularity = "hour"
	GranularityDay  Granularity = "day"
)

// Window is a half-open time range [From, To).
type Window struct {
	From time.Time
	To   time.Time
}

// Bucket is one point of a click time series.
type Bucket struct {
	Start  time.Time
	Clicks int64
}

// HourTotal is the number of clicks on one link in the hour that starts at Hour.
type HourTotal struct {
	Code   string
	Hour   time.Time
	Clicks int64
}

// Total is a link's aggregate click count, used for top-N rankings.
type Total struct {
	Code   string
	Clicks int64
}
