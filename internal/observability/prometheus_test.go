package observability

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPrometheusExportsWhatItObserved(t *testing.T) {
	p := NewPrometheus()
	p.ObserveRequest("GET /{code}", 302, 2*time.Millisecond)
	p.ObserveCacheLookup(true)
	p.ObserveCacheLookup(true)
	p.ObserveCacheLookup(false)
	p.ObserveClickDropped()
	p.SetQueueDepth(7)

	rec := httptest.NewRecorder()
	p.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{
		`linkforge_http_request_duration_seconds_count{route="GET /{code}",status="302"} 1`,
		`linkforge_http_request_duration_seconds_bucket{route="GET /{code}",status="302",le="0.0025"} 1`,
		`linkforge_cache_lookups_total{result="hit"} 2`,
		`linkforge_cache_lookups_total{result="miss"} 1`,
		`linkforge_clicks_dropped_total 1`,
		`linkforge_click_queue_depth 7`,
		`go_goroutines`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the metrics do not contain %s", want)
		}
	}
}
