package api

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Soroban-CII/soroindex/internal/store"
)

func (s *Server) contracts(w http.ResponseWriter, r *http.Request) {
	q, err := parseQuery(r, contractsQuery...)
	if detailError(w, err) {
		return
	}
	if _, ok := q["ids"]; ok {
		s.lookup(w, r, q)
		return
	}
	// A listing is JSON or, on request, CSV; caches must key on Accept.
	w.Header().Add("Vary", "Accept")
	all, err := store.ParseSEPs(q.Get("implements"))
	if err != nil {
		writeError(w, 400, "bad_request", "invalid implements list")
		return
	}
	anySEPs, err := store.ParseSEPs(q.Get("implements_any"))
	if err != nil {
		writeError(w, 400, "bad_request", "invalid implements_any list")
		return
	}
	var archived *bool
	if v := q.Get("archived"); v != "" {
		switch v {
		case "true":
			b := true
			archived = &b
		case "false":
			b := false
			archived = &b
		default:
			writeError(w, 400, "bad_request", "archived must be true or false")
			return
		}
	}
	execRefOwner := q.Get("exec_ref_owner")
	if execRefOwner != "" {
		if err := store.ValidateContractID(execRefOwner); err != nil {
			writeError(w, 400, "bad_request", "invalid exec_ref_owner")
			return
		}
	}
	// sac_asset is checked here, before any query, so that a malformed
	// asset and a tier that holds no SACs each get their own message.
	sacAsset := q.Get("sac_asset")
	if sacAsset != "" {
		if _, err := store.ParseSACAsset(sacAsset); err != nil {
			writeError(w, 400, "bad_request", "sac_asset must be native or CODE:ISSUER")
			return
		}
		if tier := q.Get("tier"); tier != "" && tier != "protocol" {
			writeError(w, 400, "bad_request", "sac_asset applies to tier=protocol only")
			return
		}
	}
	// matched_version must name a version this server has a rule file
	// for, current or historical; that also gives its SEP.
	matchedVersion := q.Get("matched_version")
	matchedSEP := 0
	if matchedVersion != "" {
		sep, ok := s.versions.SEPOf(matchedVersion)
		if !ok {
			writeError(w, 400, "bad_request", "matched_version must be a SEP version this server has a rule file for, such as sep41-v0.5.2")
			return
		}
		if tier := q.Get("tier"); tier != "" && tier != "inferred" {
			writeError(w, 400, "bad_request", "matched_version applies to tier=inferred only")
			return
		}
		if sacAsset != "" {
			writeError(w, 400, "bad_request", "sac_asset and matched_version cannot be combined")
			return
		}
		matchedSEP = sep
	}
	limit := 50
	if _, ok := q["limit"]; ok {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 500 {
			writeError(w, 400, "bad_request", "limit must be 1..500")
			return
		}
	}
	var expiringBefore *uint32
	if raw := q.Get("expiring_before"); raw != "" {
		n, nerr := strconv.ParseUint(raw, 10, 32)
		if nerr != nil {
			writeError(w, 400, "bad_request", "expiring_before must be a ledger sequence number")
			return
		}
		v := uint32(n)
		expiringBefore = &v
	}
	b := backendFrom(r.Context())
	result, err := b.Store.Contracts(r.Context(), store.Filter{Implements: all, ImplementsAny: anySEPs, Tier: q.Get("tier"), Kind: q.Get("kind"), Archived: archived, ExecRefOwner: execRefOwner, Limit: limit, Cursor: q.Get("cursor"), Rulesets: s.options.Rulesets, ExpiringBefore: expiringBefore, SACAsset: sacAsset, MatchedVersion: matchedVersion, MatchedVersionSEP: matchedSEP})
	if errors.Is(err, store.ErrBadQuery) {
		if errors.Is(err, store.ErrStaleCursor) || errors.Is(err, store.ErrInvalidCursor) {
			detailError(w, err)
			return
		}
		writeError(w, 400, "bad_request", "invalid filter or cursor")
		return
	}
	if err != nil {
		writeError(w, 500, "internal", "cannot query contracts")
		return
	}
	if wantsCSV(r) {
		writeContractsCSV(w, r, b.Network, result.Contracts, result.Tier, result.NextCursor)
		return
	}
	writeJSON(w, 200, result)
}

// idsPerCharge is how many looked-up IDs count as one request against the
// per-IP rate limit. A full 100-ID lookup costs 10, so bulk is cheaper than
// one request per contract but not free.
const idsPerCharge = 10

// lookupCost is the rate-limit charge for a request: 1, or one per started
// block of idsPerCharge IDs for a bulk lookup. It is computed from the raw
// list before validation so that invalid lists are charged too; it is
// capped at the charge for the largest allowed list.
func lookupCost(path string, q url.Values) int {
	if path != "/v1/contracts" && path != "/contracts" {
		return 1
	}
	values, ok := q["ids"]
	if !ok || len(values) != 1 {
		return 1
	}
	n := strings.Count(values[0], ",") + 1
	if n > store.MaxLookupIDs {
		n = store.MaxLookupIDs
	}
	return (n + idsPerCharge - 1) / idsPerCharge
}

// lookup answers ?ids=. The list is exclusive with filters and pagination:
// mixing them would leave it unclear whether an absent ID is unknown or only
// filtered out.
func (s *Server) lookup(w http.ResponseWriter, r *http.Request, q url.Values) {
	if len(q) != 1 {
		writeError(w, 400, "bad_request", "ids cannot be combined with other parameters")
		return
	}
	ids, err := store.ParseContractIDs(q.Get("ids"))
	if err != nil {
		// The message names a position and the cap, never the raw input.
		writeError(w, 400, "bad_request", err.Error())
		return
	}
	b := backendFrom(r.Context())
	result, err := b.Store.LookupContracts(r.Context(), ids)
	if detailError(w, err) {
		return
	}
	writeJSON(w, 200, result)
}
