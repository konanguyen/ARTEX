package agent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/oob"
	actool "github.com/Autumn-27/norma/tool"
)

func TestOOBProbeToolDisabledByDefault(t *testing.T) {
	prev := OOBStoreProvider()
	SetOOBStoreProvider(nil)
	t.Cleanup(func() { SetOOBStoreProvider(prev) })

	tool := NewToolSet(nil, "").OOBProbeTool()
	if tool.Name() != "oob_probe" {
		t.Fatalf("unexpected name: %q", tool.Name())
	}
	if tool.IsReadOnly(nil) {
		t.Fatal("oob_probe must not be marked read-only")
	}

	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 77, IntentID: 5})
	in, _ := json.Marshal(map[string]any{"label": "ssrf"})
	res, err := tool.Call(ctx, in, &actool.ToolContext{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Flatten(), "disabled") {
		t.Fatalf("disabled oob_probe result = isError=%v %q", res.IsError, res.Flatten())
	}
}

func TestOOBProbeToolRequiresTaskContext(t *testing.T) {
	store, err := oob.NewStore("https://oob.example.test")
	if err != nil {
		t.Fatal(err)
	}
	prev := OOBStoreProvider()
	SetOOBStoreProvider(func() *oob.Store { return store })
	t.Cleanup(func() { SetOOBStoreProvider(prev) })

	tool := NewToolSet(nil, "").OOBProbeTool()
	res, err := tool.Call(context.Background(), json.RawMessage(`{"label":"ssrf"}`), &actool.ToolContext{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Flatten(), "task context") {
		t.Fatalf("missing task context result = isError=%v %q", res.IsError, res.Flatten())
	}
}

func TestOOBProbeToolAllocatesTaskAndIntentScopedCallback(t *testing.T) {
	store, err := oob.NewStore("https://oob.example.test")
	if err != nil {
		t.Fatal(err)
	}
	prev := OOBStoreProvider()
	SetOOBStoreProvider(func() *oob.Store { return store })
	t.Cleanup(func() { SetOOBStoreProvider(prev) })

	tool := NewToolSet(nil, "").OOBProbeTool()
	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 77, IntentID: 5})
	in, _ := json.Marshal(map[string]any{"label": "ssrf"})
	res, err := tool.Call(ctx, in, &actool.ToolContext{})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("oob_probe failed: %s", res.Flatten())
	}
	var out struct {
		Token       string `json:"token"`
		CallbackURL string `json:"callback_url"`
		Label       string `json:"label"`
		IntentID    int64  `json:"intent_id"`
	}
	if err := json.Unmarshal([]byte(res.Flatten()), &out); err != nil {
		t.Fatalf("output JSON: %v %q", err, res.Flatten())
	}
	if !strings.HasPrefix(out.Token, "oob_") || out.CallbackURL != "https://oob.example.test/oob/"+out.Token ||
		out.Label != "ssrf" || out.IntentID != 5 {
		t.Fatalf("oob_probe output = %+v", out)
	}
	if _, ok := store.RecordCallback(out.Token, "GET", "/oob/"+out.Token+"/hit", "203.0.113.5:1234"); !ok {
		t.Fatal("allocated token was not valid in its task scope")
	}
	if got := store.Interactions("78"); len(got) != 0 {
		t.Fatalf("task 78 observed task 77 probe: %+v", got)
	}
}

func TestOOBCheckToolDisabledByDefaultAndRequiresTaskContext(t *testing.T) {
	prev := OOBStoreProvider()
	SetOOBStoreProvider(nil)
	t.Cleanup(func() { SetOOBStoreProvider(prev) })

	tool := NewToolSet(nil, "").OOBCheckTool()
	if tool.Name() != "oob_check" {
		t.Fatalf("unexpected name: %q", tool.Name())
	}
	if !tool.IsReadOnly(nil) {
		t.Fatal("oob_check must be marked read-only")
	}

	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 77, IntentID: 5})
	res, err := tool.Call(ctx, json.RawMessage(`{}`), &actool.ToolContext{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Flatten(), "disabled") {
		t.Fatalf("disabled oob_check result = isError=%v %q", res.IsError, res.Flatten())
	}

	store, err := oob.NewStoreWithOptions(oob.StoreOptions{DNSDomain: "oob.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	SetOOBStoreProvider(func() *oob.Store { return store })
	resNoTask, err := tool.Call(context.Background(), json.RawMessage(`{}`), &actool.ToolContext{})
	if err != nil {
		t.Fatal(err)
	}
	if !resNoTask.IsError || !strings.Contains(resNoTask.Flatten(), "task context") {
		t.Fatalf("missing task context oob_check result = isError=%v %q", resNoTask.IsError, resNoTask.Flatten())
	}
}

func TestOOBProbeToolDNSOnlyOmitsCallbackURL(t *testing.T) {
	store, err := oob.NewStoreWithOptions(oob.StoreOptions{DNSDomain: "oob.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	prev := OOBStoreProvider()
	SetOOBStoreProvider(func() *oob.Store { return store })
	t.Cleanup(func() { SetOOBStoreProvider(prev) })

	tool := NewToolSet(nil, "").OOBProbeTool()
	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 91, IntentID: 3})
	res, err := tool.Call(ctx, json.RawMessage(`{"label":"dns-only"}`), &actool.ToolContext{})
	if err != nil || res.IsError {
		t.Fatalf("DNS-only oob_probe failed: err=%v res=%q", err, res.Flatten())
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(res.Flatten()), &raw); err != nil {
		t.Fatal(err)
	}
	if _, hasURL := raw["callback_url"]; hasURL {
		t.Fatalf("DNS-only oob_probe must omit callback_url, got %v", raw)
	}
	if dom, _ := raw["callback_domain"].(string); !strings.HasSuffix(dom, ".oob.example.test") {
		t.Fatalf("DNS-only oob_probe callback_domain = %q", dom)
	}
}

func sendSimpleUDPQuery(t *testing.T, addr, qname string) {
	t.Helper()
	pkt := make([]byte, 12, 128)
	binary.BigEndian.PutUint16(pkt[0:2], 0x4242)
	binary.BigEndian.PutUint16(pkt[2:4], 0x0100) // RD=1
	binary.BigEndian.PutUint16(pkt[4:6], 1)      // QDCOUNT=1
	for _, label := range strings.Split(strings.Trim(qname, "."), ".") {
		pkt = append(pkt, byte(len(label)))
		pkt = append(pkt, label...)
	}
	pkt = append(pkt, 0, 0, 1, 0, 1) // QTYPE=A, QCLASS=IN
	conn, err := net.DialTimeout("udp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial udp %s: %v", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write(pkt); err != nil {
		t.Fatalf("write udp: %v", err)
	}
	buf := make([]byte, 512)
	if _, err := conn.Read(buf); err != nil {
		t.Fatalf("read udp: %v", err)
	}
}

func TestOOBEndToEndMultiProtocolProbeCallbacksCheckAndTaskIsolation(t *testing.T) {
	store, err := oob.NewStoreWithOptions(oob.StoreOptions{
		PublicBaseURL: "https://oob.example.test",
		DNSDomain:     "oob.example.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	httpLn, err := oob.Start(store, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer httpLn.Close()
	dnsLn, err := oob.StartDNS(store, oob.Config{
		DNSAddr:   "127.0.0.1:0",
		DNSDomain: "oob.example.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dnsLn.Close()

	prev := OOBStoreProvider()
	SetOOBStoreProvider(func() *oob.Store { return store })
	t.Cleanup(func() { SetOOBStoreProvider(prev) })

	ts := NewToolSet(nil, "")
	probeTool := ts.OOBProbeTool()
	checkTool := ts.OOBCheckTool()
	ctx77 := WithRunInfo(context.Background(), RunInfo{TaskID: 77, IntentID: 11})
	ctx78 := WithRunInfo(context.Background(), RunInfo{TaskID: 78, IntentID: 12})

	probeRes, err := probeTool.Call(ctx77, json.RawMessage(`{"label":"blind-ssrf"}`), &actool.ToolContext{})
	if err != nil || probeRes.IsError {
		t.Fatalf("oob_probe failed: err=%v res=%q", err, probeRes.Flatten())
	}
	var p77 struct {
		Token            string   `json:"token"`
		CallbackURL      string   `json:"callback_url"`
		CallbackDomain   string   `json:"callback_domain"`
		Label            string   `json:"label"`
		IntentID         int64    `json:"intent_id"`
		ProtocolsEnabled []string `json:"protocols_enabled"`
	}
	if err := json.Unmarshal([]byte(probeRes.Flatten()), &p77); err != nil {
		t.Fatal(err)
	}
	if p77.CallbackURL != "https://oob.example.test/oob/"+p77.Token ||
		p77.CallbackDomain != oob.DNSToken(p77.Token)+".oob.example.test" ||
		strings.Join(p77.ProtocolsEnabled, ",") != "dns,http" {
		t.Fatalf("unexpected oob_probe multi-protocol output: %+v", p77)
	}

	if !store.IndexOutgoing("77", "ex-77-1", "POST", "https://target.test/webhook", "target.test:443", "/webhook", nil, []byte("http://"+p77.CallbackDomain)) {
		t.Fatal("failed to correlate outgoing DNS domain")
	}

	sendSimpleUDPQuery(t, dnsLn.Addr(), "secret-leak."+p77.CallbackDomain)
	httpResp, err := http.Get("http://" + httpLn.Addr() + "/oob/" + p77.Token + "/hit?token=secret123")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, httpResp.Body)
	httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusNoContent {
		t.Fatalf("HTTP callback status = %d, want 204", httpResp.StatusCode)
	}

	checkIn, _ := json.Marshal(map[string]any{"token": oob.DNSToken(p77.Token)})
	checkRes, err := checkTool.Call(ctx77, checkIn, &actool.ToolContext{})
	if err != nil || checkRes.IsError {
		t.Fatalf("oob_check failed: err=%v res=%q", err, checkRes.Flatten())
	}
	var chk struct {
		ProtocolsEnabled []string           `json:"protocols_enabled"`
		ProbeCount       int                `json:"probe_count"`
		InteractionCount int                `json:"interaction_count"`
		Truncated        bool               `json:"truncated"`
		Probes           []oob.Probe        `json:"probes"`
		Interactions     []oob.Interaction  `json:"interactions"`
		ConfirmedOrigins []oob.OriginSignal `json:"confirmed_origins"`
	}
	if err := json.Unmarshal([]byte(checkRes.Flatten()), &chk); err != nil {
		t.Fatal(err)
	}
	if chk.ProbeCount != 1 || chk.InteractionCount != 2 || chk.Truncated || len(chk.Probes) != 1 || chk.Probes[0].InteractionCount != 2 {
		t.Fatalf("unexpected oob_check counts: %+v", chk)
	}
	if len(chk.ConfirmedOrigins) != 1 || chk.ConfirmedOrigins[0].OriginExchangeID != "ex-77-1" ||
		strings.Join(chk.ConfirmedOrigins[0].Protocols, ",") != "dns,http" || chk.ConfirmedOrigins[0].Count != 2 {
		t.Fatalf("unexpected confirmed_origins: %+v", chk.ConfirmedOrigins)
	}
	if strings.Contains(checkRes.Flatten(), "secret-leak") || strings.Contains(checkRes.Flatten(), "secret123") {
		t.Fatalf("oob_check leaked callback secrets: %s", checkRes.Flatten())
	}

	for _, args := range []string{`{}`, string(checkIn)} {
		foreignRes, err := checkTool.Call(ctx78, json.RawMessage(args), &actool.ToolContext{})
		if err != nil || foreignRes.IsError {
			t.Fatalf("task 78 oob_check(%s) failed: err=%v res=%q", args, err, foreignRes.Flatten())
		}
		var foreign struct {
			ProbeCount       int                `json:"probe_count"`
			InteractionCount int                `json:"interaction_count"`
			Probes           []oob.Probe        `json:"probes"`
			Interactions     []oob.Interaction  `json:"interactions"`
			ConfirmedOrigins []oob.OriginSignal `json:"confirmed_origins"`
		}
		if err := json.Unmarshal([]byte(foreignRes.Flatten()), &foreign); err != nil {
			t.Fatal(err)
		}
		if foreign.ProbeCount != 0 || foreign.InteractionCount != 0 || len(foreign.Probes) != 0 || len(foreign.Interactions) != 0 || len(foreign.ConfirmedOrigins) != 0 {
			t.Fatalf("task 78 saw task 77 OOB state via args=%s: %+v", args, foreign)
		}
	}

	for range 3 {
		if _, err := store.Allocate("77", 11, "extra"); err != nil {
			t.Fatal(err)
		}
	}
	limRes, err := checkTool.Call(ctx77, json.RawMessage(`{"limit":1}`), &actool.ToolContext{})
	if err != nil || limRes.IsError {
		t.Fatalf("oob_check limit=1 failed: %v %q", err, limRes.Flatten())
	}
	var limChk struct {
		ProbeCount       int               `json:"probe_count"`
		InteractionCount int               `json:"interaction_count"`
		Truncated        bool              `json:"truncated"`
		Probes           []oob.Probe       `json:"probes"`
		Interactions     []oob.Interaction `json:"interactions"`
	}
	if err := json.Unmarshal([]byte(limRes.Flatten()), &limChk); err != nil {
		t.Fatal(err)
	}
	if limChk.ProbeCount != 4 || limChk.InteractionCount != 2 || !limChk.Truncated || len(limChk.Probes) != 1 || len(limChk.Interactions) != 1 {
		t.Fatalf("unexpected limit=1 result: %+v", limChk)
	}

	store.ReleaseTask("77")
	if store.ValidToken(p77.Token) {
		t.Fatalf("ReleaseTask did not invalidate task 77 token %s", p77.Token)
	}
}
