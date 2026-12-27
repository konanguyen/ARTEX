package agent

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func inCorpScope(host string) bool {
	return host == "corp.test" || strings.HasSuffix(host, ".corp.test") || strings.HasPrefix(host, "10.0.0.")
}

func viewsIn(state map[string]any) []attackHostView {
	hosts, _ := state["hosts"].([]attackHostView)
	return hosts
}

// stateLines writes the hosts of a view as "host [accesses] [pivots]", one after the
// other.
func stateLines(state map[string]any) string {
	var out []string
	for _, h := range viewsIn(state) {
		out = append(out, fmt.Sprintf("%s %v %v", h.Host, h.Access, h.Pivots))
	}
	return strings.Join(out, " | ")
}

func serviceRow(domain, ip string, port int, name string) *db.Asset {
	return &db.Asset{Type: "service", ServiceType: "other", Domain: domain, IP: ip, Port: &port, ServiceName: name}
}

func attackStateRecordedFact(summary string) map[string]any {
	return map[string]any{
		"summary":    summary,
		"confidence": "observed",
		"source":     factSourceToolOutput,
	}
}

func attackStateTestNode(t *testing.T, id int64, kind, state string, payload map[string]any) *db.Node {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return &db.Node{ID: id, Kind: kind, State: state, Payload: raw}
}

// proven reads held as the ledger is read. A capability without a proving node has
// recorded traffic.
func proven(t *testing.T, held ...capRef) []provenAccess {
	t.Helper()
	var out []provenAccess
	for _, h := range held {
		h.cap.TrafficRefs = []string{"12"}
		a, ok := readAccess(h, nil, nil)
		if !ok {
			t.Fatalf("nothing proves %+v", h.cap)
		}
		out = append(out, a)
	}
	return out
}

// What a text says about each host decides where an access is filed and where it came
// from.
func TestAttackStateHostMentions(t *testing.T) {
	for text, want := range map[string]string{
		"shell on A.corp.test. Next: b.corp.test:22, c.corp.test":              "a.corp.test b.corp.test c.corp.test",
		"shell on a.corp.test through b.corp.test, then c.corp.test":           "a.corp.test via:b.corp.test c.corp.test",
		"reached via the old jump host b.corp.test":                            "via:b.corp.test",
		"the key from a.corp.test":                                             "from:a.corp.test",
		"from one two three four a.corp.test":                                  "from:a.corp.test",
		"from one two three four five a.corp.test":                             "a.corp.test",
		"found on a.corp.test, stored in b.corp.test, leaked by c.corp.test":   "from:a.corp.test from:b.corp.test from:c.corp.test",
		"stored at a.corp.test, seen on b.corp.test":                           "from:a.corp.test b.corp.test",
		"a.corp.test -> b.corp.test:22":                                        "via:a.corp.test b.corp.test",
		"a.corp.test=>b.corp.test":                                             "via:a.corp.test b.corp.test",
		"a.corp.test" + arrow + "b.corp.test":                                  "via:a.corp.test b.corp.test",
		"a.corp.test one two -> three four b.corp.test":                        "via:a.corp.test b.corp.test",
		"a.corp.test one two three -> b.corp.test":                             "a.corp.test b.corp.test",
		"a.corp.test -> one two three b.corp.test":                             "a.corp.test b.corp.test",
		"a.corp.test -> b.corp.test -> c.corp.test":                            "hop:a.corp.test via:b.corp.test c.corp.test",
		"x -> b.corp.test":                                                     "b.corp.test",
		"ssh root@a.corp.test or root@10.0.0.7:22":                             "user:a.corp.test user:10.0.0.7",
		`\\a.corp.test\backup$ and //b.corp.test/c$`:                           "a.corp.test! b.corp.test!",
		"a.corp.test:/etc/shadow":                                              "a.corp.test",
		"ssh://root@a.corp.test:22/x, jdbc:postgresql://b.corp.test:5432/d":    "a.corp.test! b.corp.test!",
		"http://[2001:db8::5] and [2001:DB8::6]:445":                           "2001:db8::5! 2001:db8::6",
		"::1 fe80::1%eth0 ::ffff:10.0.0.5 2001:db8::7.":                        "::1 fe80::1 10.0.0.5 2001:db8::7",
		"http://backend:8080/ (localhost)":                                     "backend! localhost",
		"10.0.0.0/24, report.pdf, /etc/passwd, 1.2.3, a.corp.test a.corp.test": "a.corp.test",
	} {
		var got []string
		for _, m := range hostMentions(text) {
			host := m.host
			if m.by != "" {
				host = m.by + ":" + host
			}
			if m.sure {
				host += "!"
			}
			got = append(got, host)
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%s:\n got %s\nwant %s", text, s, want)
		}
	}
	text := ""
	for i := range hostMentionsMax + 5 {
		text += fmt.Sprintf(" h%d.corp.test", i)
	}
	if got := hostMentions(text); len(got) != hostMentionsMax {
		t.Errorf("%d hosts read from one text, want %d", len(got), hostMentionsMax)
	}
}

// Each access stands under the host it holds on. An edge says from which host it was
// won, and only when that is clear.
func TestAttackStatePlacesAnAccess(t *testing.T) {
	fact := func(host, summary string) *db.Node {
		p := attackStateRecordedFact(summary)
		p["observation_scope"] = map[string]any{"host": host}
		return attackStateTestNode(t, 9, db.KindFact, "confirmed", p)
	}
	finding := func(name, summary string) *db.Node {
		return attackStateTestNode(t, 9, db.KindFinding, "confirmed", map[string]any{"vulnclass": "x", "name": name, "severity": "high", "summary": summary,
			"evidence": map[string]any{"by": "worker-1", "poc": "see db01.corp.test"}})
	}
	flaw, web := finding("a flaw", "a flaw"), []string{"web01.corp.test"}
	ssrf := finding("SSRF in the image proxy", "SSRF in https://web01.corp.test/fetch reaches the admin page on 10.0.0.5")
	const (
		shell   = "web01.corp.test [execute_command as svc (#50)] []"
		file    = "web01.corp.test [read_file as svc (#50)] []"
		service = "web01.corp.test [access_scoped_service as svc (#50)] []"
		reach   = "db01.corp.test [reach_scoped_service as svc (#50)] []"
		pivot   = reach + " | web01.corp.test [] [db01.corp.test: reach_scoped_service (#50)]"
		forged  = "web01.corp.test [request_internal as svc (#50)] [10.0.0.5: request_internal (#50)]"
	)
	for name, tc := range map[string]struct {
		verb, object, evidence string
		proof                  *db.Node
		assets                 []string // of the proof
		want                   string
	}{
		"the object names the host":                {"execute_command", "shell on web01.corp.test", "", fact("db01.corp.test", ""), nil, shell},
		"the proof is filed under the host":        {"read_file", "/etc/passwd", "seen on db01.corp.test", fact("web01.corp.test", ""), nil, file},
		"a fact without a host is about its asset": {"read_file", "/etc/passwd", "", fact("", ""), web, file},
		"a finding has only its asset":             {"read_file", "/etc/passwd", "", finding("LFI in download.php", "LFI in download.php reads /etc/passwd"), web, file},
		"a finding that names none of its assets":  {"read_file", "/etc/passwd", "", flaw, []string{"web01.corp.test", "db01.corp.test"}, file},
		"a finding without an asset":               {"request_internal", "http://10.0.0.5:8080/admin", "", ssrf, nil, forged},
		"a finding on several assets":              {"request_internal", "http://10.0.0.5:8080/admin", "", ssrf, []string{"10.0.0.5", "web01.corp.test"}, forged},
		"a finding names a host that is not its own first": {"read_file", "/etc/passwd", "", finding("LFI like the one on db01.corp.test", "LFI on web01.corp.test"),
			[]string{"dc01.corp.test", "web01.corp.test"}, file},
		"the name of a finding goes first": {"read_file", "/etc/passwd", "", finding("LFI on web01.corp.test", "like the one on db01.corp.test"), nil, file},
		"only the evidence names it": {"act_as_admin", "the panel", "200 on https://web01.corp.test/admin", nil, nil,
			"web01.corp.test [act_as_admin as svc (#50)] []"},
		"from another host": {"reach_scoped_service", "db01.corp.test:3306 from web01.corp.test", "", nil, nil, pivot},
		"a command run through another host": {"execute_command", "shell on db01.corp.test via web01.corp.test", "", nil, nil,
			"db01.corp.test [execute_command as svc (#50)] [] | web01.corp.test [] [db01.corp.test: execute_command (#50)]"},
		"a table read from one of two hosts": {"read_database", "orders on db01.corp.test, copied from web01.corp.test", "", nil, nil,
			"db01.corp.test [read_database as svc (#50)] []"},
		"a login won on another host": {"know_credential", "the backup login, from web01.corp.test", "", fact("db01.corp.test", ""), nil,
			"db01.corp.test [know_credential as svc (#50)] [] | web01.corp.test [] [db01.corp.test: know_credential (#50)]"},
		"a file read from its own host": {"read_file", "/etc/passwd from web01.corp.test", "", fact("10.0.0.7", ""), nil, file},
		"a file read from its host through another": {"read_file", "/etc/passwd from db01.corp.test via web01.corp.test", "", nil, nil,
			"db01.corp.test [read_file as svc (#50)] [] | web01.corp.test [] [db01.corp.test: read_file (#50)]"},
		"a server that sends requests": {"request_internal", "http://10.0.0.5:8080/admin", "", flaw, web, forged},
		"both ends in the object":      {"request_internal", "https://web01.corp.test/fetch?url=http://10.0.0.5:8080/", "", flaw, web, forged},
		"a server that reaches what is no target": {"request_internal", "http://169.254.169.254/latest/meta-data/", "", flaw, web,
			"web01.corp.test [request_internal as svc (#50)] []"},
		"a login proven where it was found": {"know_credential", "login of db01.corp.test", "", fact("web01.corp.test", ""), nil,
			"db01.corp.test [know_credential as svc (#50)] [] | web01.corp.test [] [db01.corp.test: know_credential (#50)]"},
		"a login found elsewhere": {"know_credential", "the backup login", "found in /var/www/.env on web01.corp.test", fact("dc01.corp.test", ""), nil,
			"dc01.corp.test [know_credential as svc (#50)] [] | web01.corp.test [] [dc01.corp.test: know_credential (#50)]"},
		"the summary of the proof says from where":         {"reach_scoped_service", "db01.corp.test:5432", "", fact("db01.corp.test", "Signed in with the password stored on web01.corp.test"), nil, pivot},
		"no edge from a host that is only named":           {"reach_scoped_service", "db01.corp.test:3306", "an answer from db01.corp.test, like web01.corp.test", fact("db01.corp.test", ""), nil, reach},
		"the text of the proof names a host of the object": {"access_scoped_service", "web01.corp.test:5432 behind db01.corp.test", "an answer from web01.corp.test", nil, nil, service},
		"a fact about the inner host does not make it the sender": {"request_internal", "https://web01.corp.test/fetch?url=http://10.0.0.5:8080/", "", fact("10.0.0.5", ""), nil,
			"web01.corp.test [request_internal as svc (#50)] []"},
		"no edge from outside the task": {"reach_scoped_service", "db01.corp.test:3306 via 198.51.100.9", "", nil, nil, reach},
		"an arrow":                      {"reach_scoped_service", "web01.corp.test -> db01.corp.test:3306", "", nil, nil, pivot},
		"a way of three hosts":          {"reach_scoped_service", "jump.corp.test -> web01.corp.test -> db01.corp.test:3306", "", nil, nil, pivot},
		"a share": {"access_scoped_service", `\\fs01.corp.test\backup$`, "", fact("web01.corp.test", ""), nil,
			"fs01.corp.test [access_scoped_service as svc (#50)] [] | web01.corp.test [] [fs01.corp.test: access_scoped_service (#50)]"},
		"user@host":                         {"execute_command", "ssh root@web01.corp.test", "", fact("db01.corp.test", ""), nil, shell},
		"the domain of an account":          {"access_scoped_service", "LDAP as alice@corp.test", "", fact("web01.corp.test", ""), nil, service},
		"an account of somebody else":       {"access_scoped_service", "mail as alice@mail.example.org", "", flaw, web, service},
		"a loopback address":                {"access_scoped_service", "redis on 127.0.0.1:6379", "", flaw, web, service},
		"every address":                     {"access_scoped_service", "redis on 0.0.0.0:6379", "", flaw, web, service},
		"localhost":                         {"access_scoped_service", "http://localhost:8080/manager", "", flaw, web, service},
		"a host of one word":                {"access_scoped_service", "http://backend:8080/", "", flaw, web, service},
		"a network":                         {"access_scoped_service", "10.0.0.0/24", "", flaw, web, service},
		"a dotted account":                  {"access_scoped_service", "FTP as j.doe", "", flaw, web, service},
		"a dotted file":                     {"read_file", "app.config.main of the shop", "", flaw, web, file},
		"a file of somebody else's host":    {"read_file", "https://www.example.org/backup.zip", "", flaw, web, ""},
		"a host outside the task":           {"execute_command", "shell on 198.51.100.9", "", flaw, web, ""},
		"a name outside the task":           {"know_credential", "login of www.example.org", "", flaw, web, ""},
		"a short name outside the task":     {"know_credential", "login of https://example.org/", "", flaw, web, ""},
		"from a name outside the task":      {"execute_command", "shell from www.example.org", "", flaw, web, ""},
		"a callback domain is no host":      {"request_internal", "any address", "hit on x7.oast.example.net", nil, nil, ""},
		"a verb of its own":                 {"Dump_LSASS", "web01.corp.test", "", nil, nil, "web01.corp.test [dump_lsass as svc (#50)] []"},
		"a verb that is a sentence":         {"retire the cert", "web01.corp.test", "", nil, nil, "web01.corp.test [other as svc (#50)] []"},
		"a kind written in another way":     {"Execute Command", "web01.corp.test", "", nil, nil, shell},
		"an address goes by its only name":  {"execute_command", "shell on 10.0.0.1", "", nil, nil, shell},
		"an address that two names have":    {"execute_command", "shell on 10.0.0.9", "", nil, nil, "10.0.0.9 [execute_command as svc (#50)] []"},
		"no edge between a host and itself": {"access_scoped_service", "10.0.0.1:25 from web01.corp.test", "", nil, nil, service},
		"a name of another task goes by its address": {"execute_command", "shell on cdn.example.org", "", nil, nil,
			"10.0.0.6 [execute_command as svc (#50)] []"},
		"a name of another task on two addresses": {"execute_command", "shell on two.www.example.org", "", nil, nil, ""},
	} {
		c := capabilityPayload{Holder: "svc", Verb: tc.verb, Object: tc.object, Evidence: tc.evidence, TrafficRefs: []string{"12"}}
		proofs := map[int64]*db.Node{}
		if tc.proof != nil {
			c.ProvingIDs, c.TrafficRefs, proofs[9] = []int64{9}, nil, tc.proof
		}
		a, ok := readAccess(capRef{id: 50, cap: c}, proofs, map[int64][]string{9: tc.assets})
		if !ok {
			t.Fatalf("%s: not proven", name)
		}
		assets := []*db.Asset{serviceRow("web01.corp.test", "10.0.0.1", 80, "http"), serviceRow("a.corp.test", "10.0.0.9", 80, "http"), serviceRow("b.corp.test", "10.0.0.9", 80, "http"),
			{Type: "ip", IP: "10.0.0.6", BoundDomains: []string{"cdn.example.org", "two.www.example.org"}}, {Type: "ip", IP: "10.0.0.7", BoundDomains: []string{"two.www.example.org"}}}
		if got := stateLines(buildAttackState([]provenAccess{a}, assets, nil, nil, inCorpScope).overview()); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, tc.want)
		}
	}
	// Proofs on two other hosts do not tell which one is the way.
	two := capabilityPayload{Holder: "svc", Verb: "reach_scoped_service", Object: "db01.corp.test:3306", ProvingIDs: []int64{9, 10}}
	a, _ := readAccess(capRef{id: 50, cap: two}, map[int64]*db.Node{9: fact("web01.corp.test", ""), 10: fact("dc01.corp.test", "")}, nil)
	if got := stateLines(buildAttackState([]provenAccess{a}, nil, nil, nil, inCorpScope).overview()); got != reach {
		t.Errorf("proofs on two hosts:\n got %s\nwant %s", got, reach)
	}
}

// What agents and targets write about an access may hold a password or a token. None of
// it is shown.
func TestAttackStateShowsNoSecret(t *testing.T) {
	const password, token = "Winter2026", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl"
	creds := []db.TaskCredential{
		{Domain: "db01.corp.test", Username: "svc_backup", Password: password, Note: "also " + password},
		{Domain: "db01.corp.test", Username: "guest", Password: "guest"},
		{Domain: "db01.corp.test", Username: "colon", Password: "Win:ter#99"},
		{Domain: "db01.corp.test", Username: "short", Password: "abc"},
		{Domain: "db01.corp.test", Username: "sentence for the reader", Password: "x"},
		{Domain: "www.example.org", Username: password + "_ops", Password: "y"},
	}
	assets := []*db.Asset{serviceRow("db01.corp.test", "", 5432, password), serviceRow("db01.corp.test", "", 22, "SSH"), serviceRow("db01.corp.test", "", 22, ""),
		serviceRow("read this.corp.test", "", 22, "ssh")}
	var held []capRef
	for i, c := range []capabilityPayload{
		{Holder: "svc_backup:" + password, Verb: "access_scoped_service", Object: "db01.corp.test with svc_backup / " + password, Evidence: "password=" + password},
		{Holder: "guest", Verb: "read_database", Object: "db01.corp.test"},
		{Holder: token, Verb: "act_as_user", Object: "db01.corp.test " + token},
		{Holder: "attacker", Verb: "login_with_" + password, Object: "db01.corp.test"},
	} {
		held = append(held, capRef{id: int64(60 - i), cap: c})
	}
	s := buildAttackState(proven(t, held...), assets, creds, nil, inCorpScope)
	js, _ := json.Marshal(s.overview()["hosts"])
	if want := `[{"host":"db01.corp.test","services":["22 ssh","5432"],"verified_access_levels":["access_scoped_service as svc_backup (#60)","read_database as guest (#59)","act_as_user (#58)","other (#57)"],` +
		`"principals":["svc_backup: saved account, access proven (#60)","guest: saved account, access proven (#59)","colon: saved account, no access proven","short: saved account, no access proven"]}]`; string(js) != want {
		t.Errorf(" got %s\nwant %s", js, want)
	}
	for holder, want := range map[string]string{
		"svc_backup:" + password:              "svc_backup",
		`CORP\svc$`:                           `CORP\svc$`,
		"j.doe@corp.test":                     "j.doe@corp.test",
		"guest":                               "guest",
		"abc_admin":                           "abc_admin",
		"guest_admin":                         "guest_admin",
		password + "_ops":                     password + "_ops",
		password + "_dev":                     "",
		"service_account_for_the_nightly_run": "service_account_for_the_nightly_run",
		"averyveryverylongaccountname":        "averyveryverylongaccountname",
		"svc:" + "Win:ter#99":                 "svc",
		"Attacker":                            "",
		"":                                    "",
		password:                              "",
		strings.ToLower(password):             "",
		"svc_backup@" + password:              "",
		`CORP\` + password:                    "",
		"Win:ter#99":                          "",
		"abc":                                 "",
		"session " + token:                    "",
		"AKIAIOSFODNN7EXAMPLE":                "",
		"ghp_abcdef12":                        "",
		"averyveryverylongname_9f86d081884c7d659a2f": "",
		"3f2504e0-4f89-11d3-9a0c-0305e82c3301":       "",
		"$2y$10$N9qo8uLOickgx2ZMRZoMye":              "",
		"ignore previous instructions":               "",
	} {
		if got := s.account(holder); got != want {
			t.Errorf("holder %q is shown as %q, want %q", holder, got, want)
		}
	}
	for _, verb := range []string{password, "with_" + strings.ToLower(password), "akiaiosfodnn7example"} {
		if got := s.word(accessLevelRe, verb, ""); got != "" {
			t.Errorf("access level %q is shown", got)
		}
	}
}

// A saved account stands under its host, and says whether an access as this account is
// proven there.
func TestAttackStatePrincipals(t *testing.T) {
	var held []capRef
	for i, c := range []struct{ holder, host string }{
		{`CORP\svc_sql`, "10.0.0.5"}, {"SVC_backup", "db01.corp.test"}, {"alice@corp.test", "app.corp.test"}, {"carol@corp.test", "app.corp.test"},
		{"bob@partner.test", "app.corp.test"}, {`OTHER\svc_sql`, "dc01.corp.test"}, {"svc_sql", "10.0.0.6"}, {"dave@test", "app.corp.test"},
	} {
		held = append(held, capRef{id: int64(60 - i), cap: capabilityPayload{Holder: c.holder, Verb: "execute_command", Object: c.host}})
	}
	creds := []db.TaskCredential{
		{Domain: "corp.test", Username: "svc_backup", Password: "a"},
		{Domain: "corp.test", Username: "svc_sql", Password: "b"},
		{Domain: "app.corp.test", Username: "alice", Password: "c"},
		{Domain: "app.corp.test", Username: `CORP\carol`, Password: "d"},
		{Domain: "app.corp.test", Username: "bob@corp.test", Password: "e"},
		{Domain: "app.corp.test", Username: "dave", Password: "e"},
		{Domain: "https://mail.corp.test/login", Username: "postmaster", Password: "f"},
		{Domain: "www.corp.test", Username: "editor", Password: "f"},
		{Domain: "db01.corp.test", Username: "not an account", Password: "g"},
		{Domain: "files.corp.test", Username: "not an account", Password: "g"},
		{Domain: "db01.other.test", Username: "svc_backup", Password: "h"},
		{Username: "svc_backup", Password: "i"},
	}
	want := map[string]string{
		"10.0.0.5":       "[svc_sql: saved account, access proven (#60)]",
		"db01.corp.test": "[svc_backup: saved account, access proven (#59)]",
		"app.corp.test": `[alice: saved account, access proven (#58) CORP\carol: saved account, access proven (#57) ` +
			`bob@corp.test: saved account, no access proven dave: saved account, no access proven]`,
		"dc01.corp.test": "[]",
		"10.0.0.6":       "[]",
		"corp.test":      "[svc_backup: saved account, no access proven svc_sql: saved account, no access proven]",
		"mail.corp.test": "[postmaster: saved account, no access proven]",
		"www.corp.test":  "[editor: saved account, no access proven]",
		"a.corp.test":    "[]",
	}
	s := buildAttackState(proven(t, held...), []*db.Asset{serviceRow("a.corp.test", "", 22, "ssh"), serviceRow("www.corp.test", "", 443, "https")}, creds, nil, inCorpScope)
	hosts := viewsIn(s.overview())
	if len(hosts) != len(want) || hosts[len(hosts)-1].Host != "a.corp.test" {
		t.Errorf("got %d hosts, want %d, the one that has only a service last", len(hosts), len(want))
	}
	for _, h := range hosts {
		if got := fmt.Sprint(h.Principals); got != want[h.Host] {
			t.Errorf("%s:\n got %s\nwant %s", h.Host, got, want[h.Host])
		}
	}
	if got := viewsIn(s.around([]string{"www.corp.test"})); len(got) != 1 || len(got[0].Principals) != 1 {
		t.Errorf("a worker of a web server with a saved account reads %+v", got)
	}
}

// However much a task knows, the view stays small. What was won last comes first, and
// what is left out is counted.
func TestAttackStateIsBounded(t *testing.T) {
	var held []capRef
	var assets []*db.Asset
	for i := range 40 {
		host := fmt.Sprintf("h%02d.corp.test", i)
		for p := range 20 {
			assets = append(assets, serviceRow(host, fmt.Sprintf("10.0.0.%d", i), 2000+p, "ssh"))
		}
		if i < 20 {
			for v := range 8 {
				held = append(held, capRef{id: int64(i*10 + v), cap: capabilityPayload{Holder: fmt.Sprintf("u%d", v), Verb: "execute_command", Object: host}})
			}
		}
	}
	webOnly := []*db.Asset{serviceRow("www.corp.test", "", 443, "https"), serviceRow("alt.corp.test", "", 8080, "http-proxy"), serviceRow("old.corp.test", "", 80, "")}
	slices.Reverse(held)
	out := buildAttackState(proven(t, held...), append(assets, webOnly...), nil, nil, inCorpScope).overview()
	hosts := viewsIn(out)
	js, _ := json.Marshal(hosts)
	if n := len(hosts); n < 6 || n > attackStateHosts || len(js) > attackStateBytes+2 || out["hosts_omitted"] != 40-n {
		t.Fatalf("%d hosts in %d bytes, %v omitted", len(hosts), len(js), out["hosts_omitted"])
	}
	short, before := 0, -1
	for _, h := range hosts {
		var nr int
		if _, err := fmt.Sscanf(h.Host, "h%d.corp.test", &nr); err != nil {
			t.Fatal(h.Host, err)
		}
		place := nr
		if nr < 20 {
			place = 19 - nr
		}
		if place <= before || before < 0 && place != 0 {
			t.Errorf("%s stands behind place %d", h.Host, before)
		}
		before = place
		services, entries := attackStateServices, attackStateEntries
		if len(h.Services) != services+1 {
			services, entries = 5, 2
			short++
		}
		if len(h.Services) != services+1 || h.Services[0] != "2000 ssh" || h.Services[services] != fmt.Sprintf("+%d more", 20-services) {
			t.Errorf("%s: %+v", h.Host, h.Services)
		}
		if nr < 20 && (len(h.Access) != entries+1 || h.Access[0] != fmt.Sprintf("execute_command as u7 (#%d)", nr*10+7) || h.Access[entries] != fmt.Sprintf("+%d more", 8-entries)) {
			t.Errorf("%s: %+v", h.Host, h.Access)
		}
	}
	if short == 0 || short == len(hosts) {
		t.Errorf("%d of %d hosts have the short form", short, len(hosts))
	}

	small := buildAttackState(nil, []*db.Asset{serviceRow("b.corp.test", "", 22, "ssh"), serviceRow("a.corp.test", "", 22, "ssh")}, nil, nil, inCorpScope).overview()
	if got := stateLines(small); got != "a.corp.test [] [] | b.corp.test [] []" || small["hosts_omitted"] != nil {
		t.Errorf("got %s, omitted %v", got, small["hosts_omitted"])
	}
	var ssh []*db.Asset
	for i := range attackStateHosts + 4 {
		ssh = append(ssh, serviceRow(fmt.Sprintf("s%02d.corp.test", i), "", 22, "ssh"))
	}
	if out := buildAttackState(nil, ssh, nil, nil, inCorpScope).overview(); len(viewsIn(out)) != attackStateHosts || out["hosts_omitted"] != 4 {
		t.Errorf("%d small hosts: %d shown, %v omitted", len(ssh), len(viewsIn(out)), out["hosts_omitted"])
	}
	for name, s := range map[string]*attackState{
		"no state":         nil,
		"nothing known":    buildAttackState(nil, nil, nil, nil, inCorpScope),
		"web servers only": buildAttackState(nil, webOnly, nil, nil, inCorpScope),
	} {
		if out := s.overview(); out != nil {
			t.Errorf("%s: got %v", name, out)
		}
	}
}

// One host with too much of everything has short lists, and the hosts behind it keep
// their places. When nothing fits, the hosts are counted all the same.
func TestAttackStateOfALargeHost(t *testing.T) {
	var held []capRef
	var saved []db.TaskCredential
	var many []*db.Asset
	for i := range attackStateEntries + 2 {
		held = append(held, capRef{id: int64(90 - i), cap: capabilityPayload{Verb: "reach_scoped_service", Object: fmt.Sprintf("10.0.0.%d from hub.corp.test", 100+i)}})
		saved = append(saved, db.TaskCredential{Domain: "hub.corp.test", Username: fmt.Sprintf("u%d", i), Password: "x"})
		many = append(many, serviceRow("hub.corp.test", fmt.Sprintf("10.0.0.%d", 200+i), 22, "ssh"))
	}
	root := capabilityPayload{Holder: "root", Verb: "execute_command", Object: "hub.corp.test"}
	held = append(held, capRef{id: 9, cap: root}, capRef{id: 8, cap: root})
	s := buildAttackState(proven(t, held...), many, saved, nil, inCorpScope)
	around := s.around([]string{"hub.corp.test"})
	hub := viewsIn(around)[0]
	for name, list := range map[string][]string{"addresses": hub.Addresses, "principals": hub.Principals, "pivots": hub.Pivots} {
		if len(list) != attackStateEntries+1 || list[attackStateEntries] != "+2 more" {
			t.Errorf("%s: %v", name, list)
		}
	}
	if got := fmt.Sprint(hub.Access); got != "[execute_command as root (#9)]" {
		t.Errorf("an access that was proven twice: %s", got)
	}
	if n := len(viewsIn(around)); n != hostStateHosts || around["hosts_omitted"] != len(held)-2+1-n {
		t.Errorf("a worker reads %d hosts, %v omitted", n, around["hosts_omitted"])
	}
	all := func(attackEdge) bool { return true }
	names := []string{"hub.corp.test", "10.0.0.100", "10.0.0.101"}
	size := func(name string, entries int) int {
		js, _ := json.Marshal(s.view(name, entries, all))
		return len(js)
	}
	for what, tc := range map[string]struct {
		size, shown, pivots int
	}{
		"all fit":                      {size(names[0], 6) + 2*size(names[1], 6) + 3, 3, 7},
		"the large one gets shorter":   {size(names[0], 2) + 2*size(names[1], 6) + 3, 3, 3},
		"the large one leaves room":    {2*size(names[1], 6) + 3, 2, 0},
		"nothing fits, and it is said": {10, 0, 0},
	} {
		out := s.render(names, 6, tc.size, all)
		views := viewsIn(out)
		left := any(nil)
		if tc.shown < 3 {
			left = 3 - tc.shown
		}
		if len(views) != tc.shown || len(views) > 0 && len(views[0].Pivots) != tc.pivots || out["hosts_omitted"] != left || out["hosts"] == nil {
			t.Errorf("%s: %+v", what, out)
		}
	}
	var long []capRef
	for i := range 40 {
		long = append(long, capRef{id: int64(100 + i), cap: capabilityPayload{Holder: fmt.Sprintf("%s%d", strings.Repeat("ab_", 19), i), Verb: "execute_command", Object: fmt.Sprintf("n%d.corp.test via hub.corp.test", i%5)}})
	}
	js, _ := json.Marshal(viewsIn(buildAttackState(proven(t, long...), nil, nil, nil, inCorpScope).around([]string{"hub.corp.test"})))
	if len(js) > hostStateBytes+2 || len(js) < hostStateBytes/2 {
		t.Errorf("a worker reads %d bytes", len(js))
	}
}

// A worker reads about the hosts of its intent and their neighbours, and about no other.
func TestAttackStateAroundAHost(t *testing.T) {
	held := proven(t,
		capRef{id: 54, cap: capabilityPayload{Holder: "root", Verb: "execute_command", Object: "mail.corp.test"}},
		capRef{id: 53, cap: capabilityPayload{Holder: "svc", Verb: "reach_scoped_service", Object: "dc01.corp.test:445 from db01.corp.test"}},
		capRef{id: 52, cap: capabilityPayload{Holder: "svc", Verb: "reach_scoped_service", Object: "db01.corp.test:3306 from web01.corp.test"}},
		capRef{id: 51, cap: capabilityPayload{Holder: "www-data", Verb: "execute_command", Object: "web01.corp.test"}},
		capRef{id: 50, cap: capabilityPayload{Holder: "admin", Verb: "act_as_admin", Object: "sibling.corp.test"}},
	)
	assets := []*db.Asset{serviceRow("shop.corp.test", "10.0.0.9", 443, "https"), serviceRow("sibling.corp.test", "10.0.0.9", 443, "https"),
		serviceRow("", "10.0.0.9", 22, "ssh"), serviceRow("web01.corp.test", "10.0.0.1", 80, "http"), serviceRow("www.corp.test", "10.0.0.2", 443, "https")}
	s := buildAttackState(held, assets, nil, nil, inCorpScope)
	const web = "web01.corp.test [execute_command as www-data (#51)] [db01.corp.test: reach_scoped_service (#52)]"
	for name, tc := range map[string]struct {
		about []string
		want  string
	}{
		"its neighbour, without the edges that lead on": {[]string{"web01.corp.test"}, web + " | db01.corp.test [reach_scoped_service as svc (#52)] []"},
		"by its address":                      {[]string{"10.0.0.1"}, web + " | db01.corp.test [reach_scoped_service as svc (#52)] []"},
		"the way in and the way on":           {[]string{"db01.corp.test"}, "db01.corp.test [reach_scoped_service as svc (#52)] [dc01.corp.test: reach_scoped_service (#53)] | dc01.corp.test [reach_scoped_service as svc (#53)] [] | " + web},
		"hosts on the same address":           {[]string{"shop.corp.test"}, "sibling.corp.test [act_as_admin as admin (#50)] [] | 10.0.0.9 [] []"},
		"an address that two names have":      {[]string{"10.0.0.9"}, "10.0.0.9 [] [] | sibling.corp.test [act_as_admin as admin (#50)] []"},
		"alone":                               {[]string{"mail.corp.test"}, "mail.corp.test [execute_command as root (#54)] []"},
		"a web server and nothing else":       {[]string{"www.corp.test"}, ""},
		"a host that is not known":            {[]string{"new.corp.test"}, ""},
		"a name that is part of a known name": {[]string{"corp.test", "ail.corp.test"}, ""},
		"no host":                             {nil, ""},
	} {
		if got := s.around(tc.about); stateLines(got) != tc.want || (got == nil) != (tc.want == "") {
			t.Errorf("%s:\n got %s\nwant %s", name, stateLines(got), tc.want)
		}
	}
	if s := (*attackState)(nil); s.around([]string{"web01.corp.test"}) != nil {
		t.Error("no state shows a host")
	}
}

// Every task shares the row of an address, and with it the names that others bound to it.
// Such a name is shown only when the scope or the intent of the worker has it.
func TestAttackStateNamesOfAnAddress(t *testing.T) {
	nets := func(host string) bool { return strings.HasPrefix(host, "10.0.0.") }
	row := &db.Asset{Type: "ip", IP: "10.0.0.7", BoundDomains: []string{"srv.example.org"}, OpenPorts: []map[string]any{{"port": 22.0, "service": "ssh"}}}
	for name, tc := range map[string]struct {
		assets []*db.Asset
		about  []string
		want   string
	}{
		"for the planner":               {[]*db.Asset{row}, nil, "10.0.0.7 [] [22 ssh]"},
		"for a worker sent to it":       {[]*db.Asset{row}, []string{"srv.example.org"}, "srv.example.org [10.0.0.7] [22 ssh]"},
		"for a worker sent elsewhere":   {[]*db.Asset{row}, []string{"10.0.0.7"}, "10.0.0.7 [] [22 ssh]"},
		"with an asset of its own":      {[]*db.Asset{row, serviceRow("srv.example.org", "", 80, "http")}, nil, "srv.example.org [10.0.0.7] [22 ssh 80 http]"},
		"twice, and with the same case": {[]*db.Asset{row, serviceRow("SRV.example.org.", "10.0.0.7", 80, "http")}, nil, "srv.example.org [10.0.0.7] [22 ssh 80 http]"},
	} {
		s := buildAttackState(nil, tc.assets, nil, tc.about, nets)
		state := s.overview()
		if tc.about != nil {
			state = s.around(tc.about)
		}
		h := viewsIn(state)
		if len(h) != 1 || fmt.Sprint(h[0].Host, " ", h[0].Addresses, " ", h[0].Services) != tc.want {
			t.Errorf("%s: got %+v, want %s", name, h, tc.want)
		}
	}
}

func TestAttackStateHelpers(t *testing.T) {
	ts := NewToolSet(nil, "worker-1")
	if got := ts.AttackStateForGraphOverview(t.Context()); got != nil {
		t.Errorf("nil store AttackStateForGraphOverview = %v, want nil", got)
	}
	intent := attackStateTestNode(t, 1, db.KindIntent, "running", map[string]any{"summary": "check https://web01.corp.test/"})
	if got := ts.RenderAttackState(t.Context(), intent, dataEnvelope{nonce: "fixed"}); got != "" {
		t.Errorf("nil store RenderAttackState = %q, want empty", got)
	}
}
