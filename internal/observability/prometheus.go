package observability

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Prometheus records the metrics in a registry of its own. It is safe for concurrent use.
type Prometheus struct {
	registry      *prometheus.Registry
	requests      *prometheus.HistogramVec
	cacheHits     prometheus.Counter
	cacheMisses   prometheus.Counter
	clicksDropped prometheus.Counter
	queueDepth    prometheus.Gauge
}

var _ Metrics = (*Prometheus)(nil)

// NewPrometheus returns metrics at zero, together with those of the Go runtime and of the
// process.
func NewPrometheus() *Prometheus {
	cacheLookups := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "linkforge_cache_lookups_total",
		Help: "Lookups in the link cache by result.",
	}, []string{"result"})
	p := &Prometheus{
		registry: prometheus.NewRegistry(),
		requests: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "linkforge_http_request_duration_seconds",
			Help: "Time to answer an HTTP request, by route and status.",
			// The goal of a redirect is 5 ms, so most buckets are around it.
			Buckets: []float64{.0001, .00025, .0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5},
		}, []string{"route", "status"}),
		cacheHits:   cacheLookups.WithLabelValues("hit"),
		cacheMisses: cacheLookups.WithLabelValues("miss"),
		clicksDropped: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "linkforge_clicks_dropped_total",
			Help: "Clicks that are missing from the statistics: the queue was full or the database failed.",
		}),
		queueDepth: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "linkforge_click_queue_depth",
			Help: "Clicks in the queue when the last one was added.",
		}),
	}
	p.registry.MustRegister(
		p.requests, cacheLookups, p.clicksDropped, p.queueDepth,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	return p
}

// Handler serves the metrics in the format that Prometheus scrapes.
func (p *Prometheus) Handler() http.Handler {
	return promhttp.HandlerFor(p.registry, promhttp.HandlerOpts{})
}

// ObserveRequest records one answered request. route must be a pattern, not a path.
func (p *Prometheus) ObserveRequest(route string, status int, d time.Duration) {
	p.requests.WithLabelValues(route, strconv.Itoa(status)).Observe(d.Seconds())
}

// ObserveCacheLookup counts a hit or a miss.
func (p *Prometheus) ObserveCacheLookup(hit bool) {
	if hit {
		p.cacheHits.Inc()
	} else {
		p.cacheMisses.Inc()
	}
}

// ObserveClickDropped counts one lost click.
func (p *Prometheus) ObserveClickDropped() { p.clicksDropped.Inc() }

// SetQueueDepth records how many clicks wait in the queue.
func (p *Prometheus) SetQueueDepth(n int) { p.queueDepth.Set(float64(n)) }
