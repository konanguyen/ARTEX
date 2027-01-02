package traffic

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
)

// A front proxy can copy the application's recurring response headers onto a
// decoy, so the page no longer loses the fingerprint the guessed-path rule
// (decoy_guessed.go) looks for. The copy can betray itself on a validator header.
//
// A strong ETag is meant to be a function of the exact bytes: a route that
// returns two different strong ETags for one byte-identical body, on the same
// resource and content encoding, is doing something a body-hash validator would
// not. A decoy that stamps a freshly generated ETag onto every answer does
// exactly that.
//
// This is a LEAD, not proof. A strong ETag changing across identical bytes also
// happens on ordinary infrastructure: Apache's and nginx's default ETag is
// derived from the file's mtime and size, so two load-balanced nodes with
// different mtimes, or a redeploy or `touch` mid-task, return two strong tags for
// one unchanged body. The rule therefore only compares like with like -- same
// resource (method + full URL), same content encoding, whole (untrimmed,
// non-truncated) body -- and surfaces a low-severity lead for the planner to
// corroborate. It does NOT quarantine the route or mark its exchanges, so it can
// never, on its own, stop a real finding from closing a goal.
const (
	mirroredMinBody = guessedMinSameBody // 64 bytes; two tiny identical bodies say nothing
	mirroredMinTags = 2                  // distinct strong ETags on one unchanged body
)

// normalizeContentEncoding returns the response Content-Encoding, lowercased and
// trimmed, with the no-op "identity" treated the same as an absent header. The
// body carried in a decoyRow is already decoded, so identical plaintext under two
// encodings (e.g. gzip vs identity) legitimately carries two different ETags;
// keeping the encoding in the comparison key stops that from looking like a decoy.
func normalizeContentEncoding(h http.Header) string {
	e := strings.ToLower(strings.TrimSpace(h.Get("Content-Encoding")))
	if e == "identity" {
		return ""
	}
	return e
}

// validatorEtagHash hashes the strong ETag of a response, or returns 0 when it
// carries none. A weak validator (W/"...") is explicitly not byte-for-byte --
// RFC 9110 lets two weak tags differ for semantically equivalent bodies -- so it
// counts as no validator for this rule. Only the hash is kept, never the value,
// as with the rest of decoyRow.
func validatorEtagHash(h http.Header) uint64 {
	v := strings.TrimSpace(h.Get("Etag"))
	if v == "" || strings.HasPrefix(v, "W/") || strings.HasPrefix(v, "w/") {
		return 0
	}
	return rowHash(v)
}

// mirroredResource identifies one exact resource. Pairing by this, not by the
// canonical route template, keeps distinct resources apart: /items/1 and /items/2
// (or /status?user=1 and /status?user=2) template to the same path but are
// different resources that may legitimately share a body and carry independent
// validators.
type mirroredResource struct {
	method string // canonical HTTP method
	url    uint64 // of the full request URL
}

// mirroredBody keys a body within a resource. Validators are compared only across
// responses with the same whole-body bytes and the same content encoding.
type mirroredBody struct {
	whole    uint64 // of the untrimmed, whole (non-truncated) body
	encoding uint64 // of the Content-Encoding
}

// mirroredValidatorDecoys returns, by canonical route path, the routes where one
// resource returned a byte-identical whole body under more than one strong ETag.
// records are one authority's exchanges; order does not matter.
func mirroredValidatorDecoys(records []decoyRow) map[string][]string {
	// resource -> body -> set of distinct strong ETag hashes seen for that body.
	byResource := map[mirroredResource]map[mirroredBody]map[uint64]bool{}
	// resource -> canonical path, so a confirmed result is reported at the route.
	pathOf := map[mirroredResource]string{}
	for _, r := range records {
		if r.status != http.StatusOK || r.blank || r.bodyLen < mirroredMinBody || r.etag == 0 || r.path == "" {
			continue
		}
		if !r.bodyComplete {
			continue // a capped capture can share a prefix yet differ past it
		}
		res := mirroredResource{method: canonicalMethod(r.method), url: r.reqURL}
		bodies := byResource[res]
		if bodies == nil {
			bodies = map[mirroredBody]map[uint64]bool{}
			byResource[res] = bodies
		}
		key := mirroredBody{whole: r.bodyWhole, encoding: r.encoding}
		tags := bodies[key]
		if tags == nil {
			tags = map[uint64]bool{}
			bodies[key] = tags
		}
		tags[r.etag] = true
		pathOf[res] = r.path
	}
	out := map[string][]string{}
	for res, bodies := range byResource {
		for _, tags := range bodies {
			if len(tags) >= mirroredMinTags {
				out[pathOf[res]] = []string{"etag"}
				break
			}
		}
	}
	return out
}

// mirroredValidatorSignals reports one low-severity, advisory lead per flagged
// route. The mismatch is a lead that needs corroboration, not proof a real server
// never produces (see the file comment on mtime-derived ETags), so it does NOT
// quarantine the route or mark its exchanges. A route another rule has already
// quarantined is skipped, so a confirmed decoy is not re-reported as a weaker lead.
func mirroredValidatorSignals(records []decoyRow, decoys map[string][]string, quar map[string]string, hostDisplay string) []PassiveSignal {
	names := make([]string, 0, len(decoys))
	for p := range decoys {
		if quar[p] == "" {
			names = append(names, p)
		}
	}
	sort.Strings(names)
	var signals []PassiveSignal
	for _, p := range names {
		shown := redactDeceptionPath(p)
		sig := PassiveSignal{
			Kind: "SUSPECTED_DECOY_TRAP", Severity: "low", Host: hostDisplay, Method: http.MethodGet,
			Template: shown, Context: "mirrored_fingerprint", Count: 1,
			Detail: fmt.Sprintf("provenance=mirrored_fingerprint route=%s inconsistent_validator=etag corroboration=required", shown),
		}
		if i := slices.IndexFunc(records, func(r decoyRow) bool { return r.status == http.StatusOK && r.path == p }); i >= 0 {
			sig.SampleID, sig.Method = records[i].id, canonicalMethod(records[i].method)
		}
		signals = append(signals, sig)
	}
	return signals
}
