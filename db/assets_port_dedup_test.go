package db

import "testing"

func TestNormalizeURLDefaultPorts(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{"https://u:p@example.com:8443/users/@alice?x=1", "https://example.com:8443/users/@alice?x=1"},
		{"https://example.com/@me?r=http://a:b@x/", "https://example.com/@me?r=http://a:b@x/"},
		{"http://user:secret@ex ample.com/a", "http://ex ample.com/a"},
		// Explicit default ports collapse to bare origins.
		{"https://Example.COM:443/", "https://example.com"},
		{"https://example.com:443/api?x=1", "https://example.com/api?x=1"},
		{"http://example.com:80/", "http://example.com"},
		{"http://example.com:80/login", "http://example.com/login"},
		{"https://[::1]:443/", "https://[::1]"},
		{"http://[2001:db8::1]:80/status", "http://[2001:db8::1]/status"},
		{"https://[fe80::1%25eth0]:443/x", "https://[fe80::1%25eth0]/x"},
		{"https://example.com:/api", "https://example.com/api"},
		{"http://[::1]:/api", "http://[::1]/api"},
		// Non-default ports stay explicit, including crossed 80/443.
		{"http://example.com:443/", "http://example.com:443"},
		{"https://example.com:80/", "https://example.com:80"},
		{"https://[2001:db8::1]:8443/api", "https://[2001:db8::1]:8443/api"},
		// Fragment ending in "/" is preserved, and empty-host ports are left alone.
		{"https://example.com/#a/", "https://example.com/#a/"},
		{"http://:80/foo", "http://:80/foo"},
	}
	for _, tc := range tests {
		got := normalizeURL(tc.raw)
		if got != tc.want {
			t.Errorf("normalizeURL(%q): want %q, got %q", tc.raw, tc.want, got)
		}
	}
}

func TestExplicitDefaultPortURL(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"https://example.com", "https://example.com:443"},
		{"https://example.com/api?x=1", "https://example.com:443/api?x=1"},
		{"http://example.com", "http://example.com:80"},
		{"https://[::1]/v1", "https://[::1]:443/v1"},
		{"https://[fe80::1%25eth0]/x", "https://[fe80::1%25eth0]:443/x"},
		{"https://example.com:8443/api", ""},
		{"http://example.com:8080", ""},
		{"ftp://example.com", ""},
		{"http:///no-host", ""},
	}
	for _, tc := range tests {
		if got := explicitDefaultPortURL(tc.in); got != tc.want {
			t.Errorf("explicitDefaultPortURL(%q): want %q, got %q", tc.in, tc.want, got)
		}
	}
}

func TestUpsertDefaultPortDedup(t *testing.T) {
	d, av2, _ := testSetup(t)
	defer d.Close()
	cleanup := func() {
		d.Exec(`DELETE FROM assets WHERE url LIKE '%defaultport-dedup.example%' OR domain LIKE '%defaultport-dedup.example' OR root_domain = 'defaultport-dedup.example'`)
	}
	cleanup()
	defer cleanup()

	svcExplicit, err := av2.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://svc.defaultport-dedup.example:443"})
	if err != nil {
		t.Fatal(err)
	}
	svcBare, err := av2.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://svc.defaultport-dedup.example/"})
	if err != nil {
		t.Fatal(err)
	}
	if svcBare != svcExplicit {
		t.Fatalf("https service dedup failed: explicit=%d bare=%d", svcExplicit, svcBare)
	}
	u, domain, port := storedURLRow(t, d, svcExplicit)
	if u != "https://svc.defaultport-dedup.example" || domain != "svc.defaultport-dedup.example" || port != 443 {
		t.Fatalf("stored https service url=%q domain=%q port=%d", u, domain, port)
	}

	httpExplicit, err := av2.UpsertHTTPService(UpsertHTTPServiceReq{URL: "http://svc.defaultport-dedup.example:80/"})
	if err != nil {
		t.Fatal(err)
	}
	httpBare, err := av2.UpsertHTTPService(UpsertHTTPServiceReq{URL: "http://svc.defaultport-dedup.example"})
	if err != nil {
		t.Fatal(err)
	}
	if httpBare != httpExplicit {
		t.Fatalf("http service dedup failed: explicit=%d bare=%d", httpExplicit, httpBare)
	}
	if u, _, port = storedURLRow(t, d, httpExplicit); u != "http://svc.defaultport-dedup.example" || port != 80 {
		t.Fatalf("stored http service url=%q port=%d", u, port)
	}

	epExplicit, err := av2.UpsertEndpoint(UpsertEndpointReq{URL: "https://svc.defaultport-dedup.example:443/v1/items", Method: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	epBare, err := av2.UpsertEndpoint(UpsertEndpointReq{URL: "https://svc.defaultport-dedup.example/v1/items", Method: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	if epBare != epExplicit {
		t.Fatalf("endpoint dedup failed: explicit=%d bare=%d", epExplicit, epBare)
	}
	if u, _, port = storedURLRow(t, d, epExplicit); u != "https://svc.defaultport-dedup.example/v1/items" || port != 443 {
		t.Fatalf("stored endpoint url=%q port=%d", u, port)
	}

	// Non-default port must remain a distinct service asset.
	altPort, err := av2.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://svc.defaultport-dedup.example:8443"})
	if err != nil {
		t.Fatal(err)
	}
	if altPort == svcExplicit {
		t.Fatalf("non-default port 8443 collapsed into 443 service %d", svcExplicit)
	}
}

func TestUpsertDefaultPortRekeysLegacyRow(t *testing.T) {
	d, av2, _ := testSetup(t)
	defer d.Close()
	cleanup := func() {
		d.Exec(`DELETE FROM assets WHERE url LIKE '%legacy-rekey.example%' OR domain LIKE '%legacy-rekey.example' OR root_domain = 'legacy-rekey.example'`)
	}
	cleanup()
	defer cleanup()

	var legacySvcID, legacyEpID int64
	if err := d.QueryRow(`
		INSERT INTO assets(type, service_type, url, service_name, domain, port, root_domain, task_ids)
		VALUES ('service', 'http', 'https://svc.legacy-rekey.example:443', 'HTTPS', 'svc.legacy-rekey.example', 443, 'legacy-rekey.example', '{}')
		RETURNING id`).Scan(&legacySvcID); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`
		INSERT INTO assets(type, url, method, domain, port, root_domain, task_ids)
		VALUES ('endpoint', 'https://svc.legacy-rekey.example:443/api', 'GET', 'svc.legacy-rekey.example', 443, 'legacy-rekey.example', '{}')
		RETURNING id`).Scan(&legacyEpID); err != nil {
		t.Fatal(err)
	}

	gotSvc, err := av2.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://svc.legacy-rekey.example:443"})
	if err != nil {
		t.Fatal(err)
	}
	if gotSvc != legacySvcID {
		t.Fatalf("re-ingesting legacy service created %d instead of preserving %d", gotSvc, legacySvcID)
	}
	if u, _, port := storedURLRow(t, d, legacySvcID); u != "https://svc.legacy-rekey.example" || port != 443 {
		t.Fatalf("re-keyed service url=%q port=%d", u, port)
	}

	gotEp, err := av2.UpsertEndpoint(UpsertEndpointReq{URL: "https://svc.legacy-rekey.example/api", Method: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	if gotEp != legacyEpID {
		t.Fatalf("re-ingesting legacy endpoint created %d instead of preserving %d", gotEp, legacyEpID)
	}
	if u, _, port := storedURLRow(t, d, legacyEpID); u != "https://svc.legacy-rekey.example/api" || port != 443 {
		t.Fatalf("re-keyed endpoint url=%q port=%d", u, port)
	}

	var svcCount, epCount int
	_ = d.QueryRow(`SELECT count(*) FROM assets WHERE type='service' AND domain='svc.legacy-rekey.example'`).Scan(&svcCount)
	_ = d.QueryRow(`SELECT count(*) FROM assets WHERE type='endpoint' AND domain='svc.legacy-rekey.example'`).Scan(&epCount)
	if svcCount != 1 || epCount != 1 {
		t.Fatalf("expected 1 service and 1 endpoint after legacy rekey, got svc=%d ep=%d", svcCount, epCount)
	}
}
