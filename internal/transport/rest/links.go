package rest

import (
	"net/http"
	"strconv"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/base62"
	"github.com/skskuzan/rd-linkforge/internal/click"
	"github.com/skskuzan/rd-linkforge/internal/link"
)

type createLinkBody struct {
	Target    string     `json:"target"`
	Alias     string     `json:"alias"`
	ExpiresAt *time.Time `json:"expires_at"`
}

type linkBody struct {
	Code      string    `json:"code"`
	Target    string    `json:"target"`
	OwnerID   string    `json:"owner_id"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

type linkPageBody struct {
	Items      []linkBody `json:"items"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

func newLinkBody(l link.Link) linkBody {
	return linkBody{
		Code:      l.Code,
		Target:    l.Target,
		OwnerID:   l.OwnerID,
		CreatedAt: l.CreatedAt.UTC(),
		ExpiresAt: l.ExpiresAt.UTC(),
	}
}

func (s *Server) createLink(w http.ResponseWriter, r *http.Request, owner string) {
	if !s.within(s.createLimit, w, owner) {
		return
	}
	var body createLinkBody
	if !readJSON(w, r, &body) {
		return
	}
	req := link.ShortenRequest{Target: body.Target, Alias: body.Alias, OwnerID: owner}
	if body.ExpiresAt != nil {
		// To the service a zero time means "never expires", not a date in the past.
		if body.ExpiresAt.IsZero() {
			s.fail(w, r, link.ErrInvalidExpiry)
			return
		}
		req.ExpiresAt = body.ExpiresAt.UTC()
	}

	created, err := s.links.Shorten(r.Context(), req)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Location", "/api/v1/links/"+created.Code)
	writeJSON(w, http.StatusCreated, newLinkBody(created))
}

func (s *Server) listLinks(w http.ResponseWriter, r *http.Request, owner string) {
	query := r.URL.Query()
	page := link.Page{Cursor: query.Get("cursor")}
	if text := query.Get("limit"); text != "" {
		limit, err := strconv.Atoi(text)
		if err != nil {
			badRequest(w, "limit must be an integer")
			return
		}
		page.Limit = limit
	}
	page = page.Normalize()

	links, err := s.links.List(r.Context(), owner, page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	body := linkPageBody{Items: make([]linkBody, 0, len(links))}
	for _, l := range links {
		body.Items = append(body.Items, newLinkBody(l))
	}
	if len(links) == page.Limit {
		body.NextCursor = base62.Encode(links[len(links)-1].ID)
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) getLink(w http.ResponseWriter, r *http.Request, owner string) {
	l, ok := s.ownLink(w, r, owner)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, newLinkBody(l))
}

func (s *Server) deleteLink(w http.ResponseWriter, r *http.Request, owner string) {
	if err := s.links.Delete(r.Context(), owner, r.PathValue("code")); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ownLink finds the link of the request. When it does not exist or belongs to somebody
// else, ownLink answers itself and reports false.
func (s *Server) ownLink(w http.ResponseWriter, r *http.Request, owner string) (link.Link, bool) {
	l, err := s.links.Resolve(r.Context(), r.PathValue("code"))
	if err == nil && l.OwnerID != owner {
		err = link.ErrForbidden
	}
	if err != nil {
		s.fail(w, r, err)
		return link.Link{}, false
	}
	return l, true
}

func (s *Server) redirect(w http.ResponseWriter, r *http.Request) {
	l, err := s.links.Resolve(r.Context(), r.PathValue("code"))
	if err != nil {
		s.fail(w, r, err)
		return
	}

	c := click.Click{
		Code:      l.Code,
		OwnerID:   l.OwnerID,
		At:        s.now().UTC(),
		IPHash:    hashIP(s.ipHashKey, r.RemoteAddr),
		Referer:   r.Referer(),
		UserAgent: r.UserAgent(),
	}
	// Statistics are best-effort: a dropped click must not change the redirect.
	_ = s.ingester.Submit(c)
	s.publisher.Publish(c)

	w.Header().Set("Cache-Control", "private, max-age=0")
	http.Redirect(w, r, l.Target, http.StatusFound)
}
