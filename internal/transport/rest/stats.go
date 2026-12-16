package rest

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/click"
)

const (
	defaultWindow = 24 * time.Hour
	defaultTop    = 10
	maxTop        = 100
)

type seriesBody struct {
	Code        string       `json:"code"`
	Granularity string       `json:"granularity"`
	Buckets     []bucketBody `json:"buckets"`
}

type bucketBody struct {
	Start  time.Time `json:"start"`
	Clicks int64     `json:"clicks"`
}

type topBody struct {
	Items []totalBody `json:"items"`
}

type totalBody struct {
	Code   string `json:"code"`
	Clicks int64  `json:"clicks"`
}

func (s *Server) linkStats(w http.ResponseWriter, r *http.Request, owner string) {
	query := r.URL.Query()
	window, err := s.window(query)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	granularity := click.GranularityHour
	if text := query.Get("granularity"); text != "" {
		granularity = click.Granularity(text)
	}
	if granularity != click.GranularityHour && granularity != click.GranularityDay {
		badRequest(w, "granularity must be hour or day")
		return
	}

	l, ok := s.ownLink(w, r, owner)
	if !ok {
		return
	}
	buckets, err := s.aggregator.Series(r.Context(), l.Code, window, granularity)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	body := seriesBody{Code: l.Code, Granularity: string(granularity), Buckets: make([]bucketBody, 0, len(buckets))}
	for _, b := range buckets {
		body.Buckets = append(body.Buckets, bucketBody{Start: b.Start.UTC(), Clicks: b.Clicks})
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) topLinks(w http.ResponseWriter, r *http.Request, _ string) {
	query := r.URL.Query()
	window, err := s.window(query)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	n := defaultTop
	if text := query.Get("n"); text != "" {
		n, err = strconv.Atoi(text)
		if err != nil || n < 1 || n > maxTop {
			badRequest(w, "n must be an integer from 1 to 100")
			return
		}
	}

	totals, err := s.aggregator.Top(r.Context(), window, n)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	body := topBody{Items: make([]totalBody, 0, len(totals))}
	for _, t := range totals {
		body.Items = append(body.Items, totalBody{Code: t.Code, Clicks: t.Clicks})
	}
	writeJSON(w, http.StatusOK, body)
}

// window reads from and to. The text of its error is meant for the client.
func (s *Server) window(query url.Values) (click.Window, error) {
	to := s.now().UTC()
	if text := query.Get("to"); text != "" {
		t, err := time.Parse(time.RFC3339, text)
		if err != nil {
			return click.Window{}, errors.New("to must be an RFC 3339 time")
		}
		to = t.UTC()
	}
	from := to.Add(-defaultWindow)
	if text := query.Get("from"); text != "" {
		t, err := time.Parse(time.RFC3339, text)
		if err != nil {
			return click.Window{}, errors.New("from must be an RFC 3339 time")
		}
		from = t.UTC()
	}
	if !from.Before(to) {
		return click.Window{}, errors.New("from must be before to")
	}
	return click.Window{From: from, To: to}, nil
}
