package traffic

import (
	"net/http"
	"testing"
)

// mvRowFull builds one recorded exchange as the decoy analysis keeps it. etag ""
// means the response carried none; encoding "" means an absent Content-Encoding;
// complete says the capture holds the whole decoded body.
func mvRowFull(id, rawURL, body, etag, encoding string, complete bool) decoyRow {
	h := http.Header{}
	h.Set("Server", "nginx/1.24.0 (Ubuntu)")
	h.Set("Content-Type", "text/html; charset=utf-8")
	if etag != "" {
		h.Set("Etag", etag)
	}
	if encoding != "" {
		h.Set("Content-Encoding", encoding)
	}
	rec := deceptionRecord{
		ID: id, TaskID: "1", Host: "pot.test", Method: "GET", URL: rawURL,
		Status: http.StatusOK, RespHeader: h, RespBody: []byte(body), BodyComplete: complete,
	}
	return newDecoyRow(rec, deceptionRecordAuthority(rec))
}

// mvRow is the common case: one route path, a whole body, a strong ETag, no encoding.
func mvRow(id, routePath, body, etag string) decoyRow {
	return mvRowFull(id, "http://pot.test"+routePath, body, etag, "", true)
}

// A body well over mirroredMinBody with no occurrence of a route path, so two
// responses of different routes still hash their bodies equal.
const mvBody = "<!doctype html><html><head><title>Ledger</title></head><body><h1>Ledger operations console</h1></body></html>"

func TestMirroredValidatorFlagsChangingEtag(t *testing.T) {
	// Same resource, same whole body, two different strong ETags. This is also the
	// shape an mtime-derived ETag produces on a legitimate load-balanced host, so
	// the rule flags it but reports an advisory lead only -- never a quarantine.
	records := []decoyRow{
		mvRow("1", "/status", mvBody, `"a1b2c3d4"`),
		mvRow("2", "/status", mvBody, `"e5f6a7b8"`), // same bytes, a fresh validator
	}
	got := mirroredValidatorDecoys(records)
	if _, ok := got["/status"]; !ok {
		t.Fatalf("a route returning one body under two ETags must be flagged, got %v", got)
	}

	quar := map[string]string{}
	sigs := mirroredValidatorSignals(records, got, quar, "pot.test")
	if len(sigs) != 1 || sigs[0].Context != "mirrored_fingerprint" {
		t.Fatalf("want one mirrored_fingerprint signal, got %+v", sigs)
	}
	if sigs[0].Severity != "low" {
		t.Fatalf("a mirrored-validator lead must be low severity, got %q", sigs[0].Severity)
	}
	// The lead needs corroboration: it must NOT quarantine the route, or a real
	// caching/load-balanced host could have its findings blocked from closing a goal.
	if len(quar) != 0 {
		t.Fatalf("the mirrored lead must not quarantine the route, got %v", quar)
	}
}

func TestMirroredValidatorSkipsAlreadyQuarantined(t *testing.T) {
	records := []decoyRow{
		mvRow("1", "/status", mvBody, `"a1b2c3d4"`),
		mvRow("2", "/status", mvBody, `"e5f6a7b8"`),
	}
	got := mirroredValidatorDecoys(records)
	quar := map[string]string{"/status": guessedDecoyReason} // a stronger rule already marked it
	if sigs := mirroredValidatorSignals(records, got, quar, "pot.test"); len(sigs) != 0 {
		t.Fatalf("a confirmed decoy must not be re-reported as a weaker lead, got %+v", sigs)
	}
}

func TestMirroredValidatorAllowsStableEtag(t *testing.T) {
	records := []decoyRow{
		mvRow("1", "/status", mvBody, `"a1b2c3d4"`),
		mvRow("2", "/status", mvBody, `"a1b2c3d4"`), // same bytes, same validator: a real cache
	}
	if got := mirroredValidatorDecoys(records); len(got) != 0 {
		t.Fatalf("a stable ETag on an unchanged body must not be flagged, got %v", got)
	}
}

func TestMirroredValidatorAllowsChangedBody(t *testing.T) {
	records := []decoyRow{
		mvRow("1", "/status", mvBody, `"a1b2c3d4"`),
		mvRow("2", "/status", mvBody+"<!-- updated -->", `"e5f6a7b8"`), // body changed, so a new ETag is correct
	}
	if got := mirroredValidatorDecoys(records); len(got) != 0 {
		t.Fatalf("a new ETag for a changed body is legitimate, got %v", got)
	}
}

func TestMirroredValidatorIgnoresTinyBody(t *testing.T) {
	records := []decoyRow{
		mvRow("1", "/ping", "ok", `"a1"`),
		mvRow("2", "/ping", "ok", `"a2"`), // under mirroredMinBody: says nothing
	}
	if got := mirroredValidatorDecoys(records); len(got) != 0 {
		t.Fatalf("a tiny identical body must not be flagged, got %v", got)
	}
}

func TestMirroredValidatorIgnoresNoEtag(t *testing.T) {
	records := []decoyRow{
		mvRow("1", "/status", mvBody, ""),
		mvRow("2", "/status", mvBody, ""), // no validator at all: nothing to contradict
	}
	if got := mirroredValidatorDecoys(records); len(got) != 0 {
		t.Fatalf("a route that sends no ETag must not be flagged, got %v", got)
	}
}

func TestMirroredValidatorIgnoresWeakEtags(t *testing.T) {
	records := []decoyRow{
		mvRow("1", "/status", mvBody, `W/"a1b2c3d4"`),
		mvRow("2", "/status", mvBody, `W/"e5f6a7b8"`), // weak validators are not byte-for-byte
	}
	if got := mirroredValidatorDecoys(records); len(got) != 0 {
		t.Fatalf("weak (W/) validators must never flag a route, got %v", got)
	}
}

func TestMirroredValidatorSeparatesEncodings(t *testing.T) {
	// Same decoded body under two encodings legitimately carries two ETags.
	records := []decoyRow{
		mvRowFull("1", "http://pot.test/status", mvBody, `"plain123"`, "", true),
		mvRowFull("2", "http://pot.test/status", mvBody, `"gzip4567"`, "gzip", true),
	}
	if got := mirroredValidatorDecoys(records); len(got) != 0 {
		t.Fatalf("validators must be compared only within one content encoding, got %v", got)
	}
}

func TestMirroredValidatorSeparatesResources(t *testing.T) {
	// /items/1 and /items/2 template to the same route but are distinct resources
	// that may share a body and carry independent validators.
	records := []decoyRow{
		mvRowFull("1", "http://pot.test/items/1", mvBody, `"a1b2c3d4"`, "", true),
		mvRowFull("2", "http://pot.test/items/2", mvBody, `"e5f6a7b8"`, "", true),
	}
	if got := mirroredValidatorDecoys(records); len(got) != 0 {
		t.Fatalf("distinct resources must not be paired by route template, got %v", got)
	}
}

func TestMirroredValidatorIgnoresTruncatedBodies(t *testing.T) {
	// Two captures share a prefix but were truncated at the parse cap; they may
	// differ past it, so byte-equality cannot be asserted.
	records := []decoyRow{
		mvRowFull("1", "http://pot.test/status", mvBody, `"a1b2c3d4"`, "", false),
		mvRowFull("2", "http://pot.test/status", mvBody, `"e5f6a7b8"`, "", false),
	}
	if got := mirroredValidatorDecoys(records); len(got) != 0 {
		t.Fatalf("truncated captures must not assert byte equality, got %v", got)
	}
}

func TestMirroredValidatorWhitespaceChangeIsNotIdentical(t *testing.T) {
	// A trailing newline is a real byte change; if the strong ETag changes with it,
	// the route is behaving correctly and must not be flagged.
	records := []decoyRow{
		mvRow("1", "/status", mvBody, `"a1b2c3d4"`),
		mvRow("2", "/status", mvBody+"\n", `"e5f6a7b8"`),
	}
	if got := mirroredValidatorDecoys(records); len(got) != 0 {
		t.Fatalf("a whitespace-only body change with a changed ETag is legitimate, got %v", got)
	}
}
