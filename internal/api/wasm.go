package api

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

func parseQuery(r *http.Request, allowed ...string) (url.Values, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, store.ErrBadQuery
	}
	for key, values := range q {
		found := false
		for _, a := range allowed {
			if a == key {
				found = true
			}
		}
		if !found || len(values) != 1 || values[0] == "" {
			return nil, store.ErrBadQuery
		}
	}
	return q, nil
}

func pageParameters(r *http.Request) (int, string, error) {
	q, err := parseQuery(r, pageQuery...)
	if err != nil {
		return 0, "", err
	}
	limit := 50
	if q.Get("limit") != "" {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 500 {
			return 0, "", store.ErrBadQuery
		}
	}
	return limit, q.Get("cursor"), nil
}

func (s *Server) wasm(w http.ResponseWriter, r *http.Request) {
	// The detail is JSON; its contract listing is also served as CSV on
	// request, so caches must key on Accept.
	w.Header().Add("Vary", "Accept")
	limit, cursor, err := pageParameters(r)
	if detailError(w, err) {
		return
	}
	b := backendFrom(r.Context())
	d, err := b.Store.Wasm(r.Context(), r.PathValue("hash"), limit, cursor, s.options.Rulesets)
	if detailError(w, err) {
		return
	}
	if wantsCSV(r) {
		// The listing is every live contract running this hash, not a
		// tier filter, so the tier column is empty.
		writeContractsCSV(w, r, b.Network, d.Contracts, "", d.NextCursor)
		return
	}
	covResolver := func(sep int, fns []sepmeta.FnSig) (store.CoverageSummary, []string, bool) {
		cov, extra, ok := s.versions.MatchCoverage(sep, fns)
		if !ok {
			return store.CoverageSummary{}, nil, false
		}
		return store.CoverageSummary{RequiredOK: cov.RequiredOK, OptionalOK: cov.OptionalOK, Extra: cov.Extra}, extra, true
	}
	if detailError(w, b.Store.AnnotateWasmWithCoverage(r.Context(), &d, s.versions.Highest, covResolver)) {
		return
	}
	writeJSON(w, 200, d)
}
