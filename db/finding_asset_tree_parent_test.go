package db

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestServicePort(t *testing.T) {
	for _, tc := range []struct {
		url    string
		stored int
		want   int
	}{
		{"ws://a.example/x", 0, 80},
		{"wss://a.example/x", 0, 443},
		{"WSS://a.example/x", 0, 443},
		{"wss://[2001:db8::1]/x", 0, 443},
		{"wss://user:p%zz@a.example/x", 0, 443}, // only normalizeURL can read it
		{"wss://a.example:9000/x", 0, 9000},
		{"wss://a.example/x", 9000, 9000}, // a stored port wins
		{"https://a.example/x", 0, 443},
		{"tcp://a.example/x", 0, 0},
		{"", 0, 0},
	} {
		if got := servicePort(&CoverageGraphNode{URL: tc.url, Port: tc.stored}); got != tc.want {
			t.Errorf("servicePort(%q, stored %d) = %d, want %d", tc.url, tc.stored, got, tc.want)
		}
	}
}

func TestHostPortOf(t *testing.T) {
	for _, tc := range []struct {
		domain, ip, url string
		port            int
		wantHost        string
		wantPort        int
	}{
		{"a.example", "", "https://a.example:8443", 8443, "a.example", 8443},
		{"a.example", "", "https://a.example:8443", 0, "a.example", 8443},
		{"a.example", "", "https://a.example/x", 0, "a.example", 443},
		{"a.example", "", "http://a.example", 0, "a.example", 80},
		{"a.example", "", "https://a.example:8443", 9000, "a.example", 9000}, // the stored port wins
		{"a.example", "192.0.2.1", "https://192.0.2.1:8443", 0, "a.example", 8443},
		{"a.example", "", "wss://a.example/x", 0, "a.example", 0},
		{"a.example", "", "wss://a.example:8443/x", 0, "a.example", 8443},
		{"a.example", "", "https://a.example:bad", 0, "a.example", 0},
		{"a.example", "", "", 0, "a.example", 0},
		{"", "", "https://A.example:8443", 0, "a.example", 8443},
		{"", "", "https://[2001:db8::1]:8443", 0, "2001:db8::1", 8443},
		{"", "192.0.2.1", "", 22, "192.0.2.1", 22},
		{"", "192.0.2.1", "", 0, "192.0.2.1", 0},
	} {
		host, port := hostPortOf(&CoverageGraphNode{Domain: tc.domain, IP: tc.ip, URL: tc.url, Port: tc.port})
		if host != tc.wantHost || port != tc.wantPort {
			t.Errorf("hostPortOf(%q, %q, %q, %d) = %q, %d, want %q, %d", tc.domain, tc.ip, tc.url, tc.port, host, port, tc.wantHost, tc.wantPort)
		}
	}
}

// A ws or wss endpoint without a port belongs to port 80 or 443. The tree starts
// from the assets with a finding and the coverage graph has all of them, but both
// must give it the same parent, also after a finding on another service of the host.
func TestWebSocketEndpointWithoutPort(t *testing.T) {
	const root = "websocket.example"
	const host = "api.websocket.example"
	for _, tc := range []struct {
		name, endpoint string // H stands for the host
		parent, other  string // services, the parent has the lower ID and can be the only one
	}{
		{"wss", "wss://H/live", "https://H", "https://H:8443"},
		{"ws", "ws://H/live", "http://H", "https://H:8443"},
		{"wss service on another port", "wss://H/live", "https://H", "wss://H:9000"},
		{"wss service without a port", "wss://H/live", "wss://H", "https://H"},
		{"https endpoint", "https://H/page", "https://H", "wss://H"},
		{"no service on that port", "wss://H/live", "https://H:8443", ""},
	} {
		for _, parentFirst := range []bool{true, false} {
			if tc.parent == "wss://H" && !parentFirst {
				continue
			}
			t.Run(tc.name+"/finding on parent first="+strconv.FormatBool(parentFirst), func(t *testing.T) {
				d, err := Open(testDSN(t))
				if err != nil {
					t.Skipf("postgres unavailable (%v) — skipping", err)
				}
				defer d.Close()

				task, err := d.CreateTask("ws port lookup test", "goal", nil, 0, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer d.DeleteTask(task.ID)
				defer cleanupTreeFixtures(d, task.ID, root)

				if _, err := d.Exec(`INSERT INTO task_scope(task_id,kind,domain,source) VALUES ($1,'subdomain',$2,'manual')`, task.ID, host); err != nil {
					t.Fatal(err)
				}
				service := func(url string) int64 {
					id, err := d.Assets().UpsertHTTPService(UpsertHTTPServiceReq{URL: strings.Replace(url, "H", host, 1)})
					if err != nil {
						t.Fatal(err)
					}
					return id
				}
				services := []int64{service(tc.parent)}
				if tc.other != "" {
					services = append(services, service(tc.other))
				}
				endpoint, err := d.Assets().UpsertEndpoint(UpsertEndpointReq{URL: strings.Replace(tc.endpoint, "H", host, 1), Method: "GET"})
				if err != nil {
					t.Fatal(err)
				}

				graph, err := d.Assets().BuildCoverageGraph(task.ID, 0)
				if err != nil {
					t.Fatal(err)
				}
				inGraph := ""
				for _, e := range graph.Edges {
					if e.Src == assetKey(endpoint) {
						inGraph = e.Dst
					}
				}
				parent := services[0]
				if inGraph != assetKey(parent) {
					t.Errorf("coverage graph: parent = %q, want %s", inGraph, assetKey(parent))
				}

				if !parentFirst {
					slices.Reverse(services)
				}
				for _, id := range append([]int64{endpoint}, services...) {
					if _, err := d.AddFinding(task.ID, 0, "Info", "finding "+strconv.FormatInt(id, 10), "low", "s", "e", "w", []int64{id}); err != nil {
						t.Fatal(err)
					}
					tree, err := d.BuildFindingAssetTree(FindingFilter{TaskID: strconv.FormatInt(task.ID, 10)})
					if err != nil {
						t.Fatal(err)
					}
					if got := nodeByKey(tree, assetKey(endpoint)).Parent; got != assetKey(parent) {
						t.Errorf("tree after a finding on %s: parent = %q, want %s", assetKey(id), got, assetKey(parent))
					}
				}
			})
		}
	}
}
