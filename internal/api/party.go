package api

import (
	"context"
	"errors"
	"net/http"
	"path"
	"time"

	"github.com/CraigDevJohnson/foundry/internal/party"
)

const partyTimeout = 4 * time.Second

func (h *Handler) partyRead(read http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.Party == nil || !h.signedBySite(r) {
			notFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), partyTimeout)
		defer cancel()
		read(w, r.WithContext(ctx))
	}
}

func (h *Handler) worlds(w http.ResponseWriter, r *http.Request) {
	worlds, err := h.Party.Worlds(r.Context())
	if err != nil {
		h.partyError(w, err, "")
		return
	}
	writeJSON(w, http.StatusOK, map[string][]string{"worlds": worlds})
}

func (h *Handler) party(w http.ResponseWriter, r *http.Request) {
	manifest, err := h.Party.Party(r.Context(), r.PathValue("world"))
	if err != nil {
		h.partyError(w, err, "no_party")
		return
	}
	writeJSON(w, http.StatusOK, manifest)
}

func (h *Handler) portrait(w http.ResponseWriter, r *http.Request) {
	small, err := h.Party.Portrait(r.Context(), r.PathValue("world"), r.PathValue("export"), r.PathValue("id"))
	if err != nil {
		h.partyError(w, err, "no_portrait")
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	_, _ = w.Write(small)
}

func (h *Handler) partyError(w http.ResponseWriter, err error, absent string) {
	if errors.Is(err, party.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"code": absent})
		return
	}
	outcome := "unavailable"
	if errors.Is(err, party.ErrInvalidExport) {
		outcome = "invalid_export"
	}
	h.Log.Warn("party", "outcome", outcome)
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "unavailable"})
}

func (h *Handler) rejectUncleanPath(w http.ResponseWriter, r *http.Request) {
	if h.Party != nil && h.signedBySite(r) {
		p := r.URL.EscapedPath()
		if match, _ := path.Match("/parties/*", p); match {
			h.partyError(w, party.ErrNotFound, "no_party")
			return
		}
		if match, _ := path.Match("/parties/*/*/portraits/*", p); match {
			h.partyError(w, party.ErrNotFound, "no_portrait")
			return
		}
	}
	notFound(w, r)
}
