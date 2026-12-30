package agent

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/openapi"
	"github.com/Autumn-27/artex/sourceintel"
	"github.com/Autumn-27/artex/traffic"
	acperm "github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

const (
	ingestOpenAPITool = "ingest_openapi_surface"

	openAPIIngestSummaryPrefix = "api description ingested:"
	openAPIMaxInput            = 8 << 20
	openAPIMaxResult           = 24_000
	openAPIShownOperations     = 40
	openAPIFactOperations      = 20
	openAPIMaxHints            = 15
	openAPIFactHints           = 5
	openAPIHintFields          = 15
	openAPIMaxServers          = 20
)

const ingestOpenAPINote = "What the description says, not what the target does. hints name bodies worth a look: record one normal request of the operation, then call probe_body_contract with its exchange_id, the object and candidates of the hint and allow_mutations=true. fields of a hint are the documented types, for you to read. "

type openAPIOperation struct {
	Op         string   `json:"op"`
	ID         string   `json:"id,omitempty"`
	Auth       string   `json:"auth"`
	Params     []string `json:"params,omitempty"`
	Body       string   `json:"body,omitempty"`
	BodyFields int      `json:"body_fields,omitempty"`
	Deprecated bool     `json:"deprecated,omitempty"`
	Examples   []string `json:"credential_examples,omitempty"`
}

type openAPIHint struct {
	Method     string            `json:"method"`
	URL        string            `json:"url"`
	Object     string            `json:"object"`
	Fields     map[string]string `json:"fields"`
	MoreFields int               `json:"more_fields,omitempty"`
	Candidates []string          `json:"candidates"`
}

type openAPIIngestMeta struct {
	TargetHost       string             `json:"target_host"`
	BaseURL          string             `json:"base_url"`
	DescriptionHash  string             `json:"description_hash"`
	Actor            string             `json:"actor,omitempty"`
	Title            string             `json:"title,omitempty"`
	Format           string             `json:"format"`
	OperationsTotal  int                `json:"operations_total"`
	OperationsPublic int                `json:"operations_without_auth"`
	OperationsWrite  int                `json:"operations_write"`
	Operations       []openAPIOperation `json:"operations,omitempty"`
	Hints            []openAPIHint      `json:"probe_body_contract_hints,omitempty"`
	ServersElsewhere []string           `json:"servers_elsewhere,omitempty"`
	Truncated        []string           `json:"truncated,omitempty"`
}

// ingestOpenAPISurface reads an OpenAPI 3 or Swagger 2.0 description, summarizes
// its documented operations and probe_body_contract hints, and records a summary fact.
func (t *ToolSet) ingestOpenAPISurface() actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: ingestOpenAPITool,
		Description: "Read an OpenAPI 3 or Swagger 2.0 description (JSON or YAML) of an in-scope API in code, instead of reading it yourself. " +
			"Gives the operations, their authentication, parameters, body fields and hints for probe_body_contract, and records one summary fact. " +
			"Give either path (a file in the working directory) or exchange_id (a recorded answer of this task). It sends nothing.",
		Schema: obj(map[string]any{
			"path":        str("OpenAPI or Swagger file in the working directory (JSON or YAML)"),
			"exchange_id": str("recorded answer of this task that holds the description"),
			"target_url":  str("http(s) origin of the API, with its base path if it has one; required with path, default: the origin of the exchange"),
			"actor":       str("identity for access control notes"),
		}),
		Permissions: func(context.Context, json.RawMessage, acperm.Context) acperm.Decision { return acperm.Allowed() },
		Run: func(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
			return t.needExploration(ingestOpenAPITool, func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
				if t.as == nil {
					return actool.Errorf(ingestOpenAPITool + " is not enabled: AssetStore is not initialized"), nil
				}
				if t.taskID <= 0 {
					return actool.Errorf(ingestOpenAPITool + " requires a task context"), nil
				}
				return t.runIngestOpenAPI(ctx, in, tc)
			})(ctx, in)
		},
	})
}

func (t *ToolSet) runIngestOpenAPI(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	var a struct {
		Path       string `json:"path"`
		ExchangeID string `json:"exchange_id"`
		TargetURL  string `json:"target_url"`
		Actor      string `json:"actor"`
	}
	if err := json.Unmarshal(in, &a); err != nil {
		return actool.Errorf("invalid input: " + err.Error()), nil
	}
	a.Path, a.ExchangeID, a.TargetURL = strings.TrimSpace(a.Path), strings.TrimSpace(a.ExchangeID), strings.TrimSpace(a.TargetURL)
	actor := db.NormalizeCoverageField(strings.TrimSpace(a.Actor))
	switch {
	case (a.Path == "") == (a.ExchangeID == ""):
		return actool.Errorf("provide exactly one of path or exchange_id"), nil
	case a.Path != "" && a.TargetURL == "":
		return actool.Errorf("target_url is required with path: the http(s) origin that serves the API"), nil
	}

	var target *openAPITarget
	var err error
	if a.TargetURL != "" {
		if target, err = t.checkOpenAPITarget(a.TargetURL); err != nil {
			return actool.Errorf(err.Error()), nil
		}
	}
	var data []byte
	documentURL := ""
	if a.Path != "" {
		data, err = t.readOpenAPIFile(a.Path, tc)
	} else {
		data, documentURL, err = t.readOpenAPIExchange(ctx, a.ExchangeID)
	}
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	if target == nil {
		if target, err = t.checkOpenAPITarget(accessOrigin(documentURL)); err != nil {
			return actool.Errorf(err.Error()), nil
		}
	}
	spec, err := openapi.Parse(data, openapi.Limits{Bytes: openAPIMaxInput})
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	target.place(spec, documentURL)
	if !target.found && a.TargetURL == "" {
		env := newDataEnvelope()
		return actool.Errorf("the description names only other servers: give target_url, the origin that serves the API, if it is in scope. " +
			env.intro() + "\n\n" + env.wrap("servers", strings.Join(target.elsewhere, "\n"))), nil
	}

	encoded, _ := json.Marshal(spec)
	sum := sha256.Sum256(encoded)
	hash := hex.EncodeToString(sum[:])
	_, onTarget := target.surface(spec)
	hints := target.hints(spec, onTarget)

	meta := openAPIIngestMeta{
		TargetHost:       target.host,
		BaseURL:          target.origin + target.basePath,
		DescriptionHash:  hash,
		Actor:            actor,
		Title:            spec.Title,
		Format:           spec.Format + " " + spec.Version,
		OperationsTotal:  spec.OperationsTotal,
		Hints:            hints[:min(len(hints), openAPIFactHints)],
		ServersElsewhere: target.elsewhere,
		Truncated:        spec.Truncated,
	}
	documented := len(spec.SecuritySchemes) > 0
	for _, op := range onTarget {
		if op.Public {
			meta.OperationsPublic++
		}
		if openAPIWrites(op) {
			meta.OperationsWrite++
		}
	}
	slices.SortStableFunc(onTarget, func(a, b openapi.Operation) int { return openAPIRank(a) - openAPIRank(b) })
	var shown []openAPIOperation
	for _, op := range onTarget[:min(len(onTarget), openAPIShownOperations)] {
		shown = append(shown, showOpenAPIOperation(op, target.pathOf(op), documented))
	}
	meta.Operations = shown[:min(len(shown), openAPIFactOperations)]

	out := map[string]any{
		"target_host":             meta.TargetHost,
		"base_url":                meta.BaseURL,
		"base_path_from":          target.from,
		"description_hash":        hash,
		"title":                   meta.Title,
		"format":                  meta.Format,
		"operations_total":        meta.OperationsTotal,
		"operations_without_auth": meta.OperationsPublic,
		"operations_write":        meta.OperationsWrite,
		"operations_elsewhere":    len(spec.Operations) - len(onTarget),
		"servers_not_listed":      target.more,
		"unresolved_refs":         spec.UnresolvedRefs,
		"facts_written":           0,
	}
	for name, list := range map[string][]string{
		"servers_elsewhere": target.elsewhere,
		"security_schemes":  showOpenAPISchemes(spec.SecuritySchemes),
		"external_refs":     spec.ExternalRefs,
		"truncated":         spec.Truncated,
	} {
		if len(list) > 0 {
			out[name] = list
		}
	}

	if t.ts != nil {
		for len(openAPIQuotedJSON(meta)) > openAPIMaxResult && len(meta.Operations)+len(meta.Hints) > 0 {
			meta.Operations, meta.Hints = shortenOpenAPILists(meta.Operations, meta.Hints)
		}
		summary := fmt.Sprintf("%s %s (%d operations, %d without authentication, %d writes)",
			openAPIIngestSummaryPrefix, target.host, meta.OperationsTotal, meta.OperationsPublic, meta.OperationsWrite)
		if _, err := t.recordOneFact(factItem{
			Summary:    summary,
			Detail:     openAPIQuotedJSON(meta),
			Confidence: "observed",
			Source:     "tool_output",
		}, 0); err != nil {
			out["fact_error"] = err.Error()
		} else {
			out["facts_written"] = 1
		}
	}
	return openAPIResult(out, shown, hints), nil
}

func openAPIQuotedJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func openAPIResult(out map[string]any, shown []openAPIOperation, hints []openAPIHint) actool.Result {
	for {
		out["operations"], out["operations_shown"], out["hints"] = shown, len(shown), hints
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if enc.Encode(out) != nil {
			return actool.Errorf(ingestOpenAPITool + ": the result could not be encoded")
		}
		if b.Len() <= openAPIMaxResult || len(shown)+len(hints) == 0 {
			env := newDataEnvelope()
			return actool.Text(ingestOpenAPINote + env.intro() + "\n\n" + env.wrap(ingestOpenAPITool, strings.TrimSpace(b.String())))
		}
		out["result_shortened"] = true
		shown, hints = shortenOpenAPILists(shown, hints)
	}
}

func shortenOpenAPILists(shown []openAPIOperation, hints []openAPIHint) ([]openAPIOperation, []openAPIHint) {
	if len(shown) > 10 || len(hints) == 0 {
		return shown[:len(shown)*3/4], hints
	}
	return shown, hints[:len(hints)*3/4]
}

func (t *ToolSet) readOpenAPIFile(path string, tc *actool.ToolContext) ([]byte, error) {
	base := ""
	if tc != nil {
		base = tc.WorkingDir
	}
	if base == "" {
		return nil, errors.New("path requires a working directory")
	}
	absBase, err := filepath.Abs(base)
	if err != nil {
		return nil, errors.New("invalid working directory")
	}
	joined := path
	if !filepath.IsAbs(joined) {
		joined = filepath.Join(absBase, path)
	}
	absPath, err := filepath.Abs(joined)
	if err != nil {
		return nil, errors.New("invalid path")
	}
	rel, err := filepath.Rel(absBase, absPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errors.New("path must stay inside the working directory")
	}
	f, err := os.Open(absPath)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, openAPIMaxInput+1))
	if err != nil {
		return nil, errors.New("read: the file could not be read")
	}
	return data, nil
}

func (t *ToolSet) readOpenAPIExchange(ctx context.Context, id string) ([]byte, string, error) {
	reader, err := resolveAuthMatrixReader(ctx)
	if err != nil {
		return nil, "", errors.New("exchange_id needs a task with traffic recording: save the description to a file and give path")
	}
	x, err := reader.AccessExchange(ctx, id)
	if err != nil {
		return nil, "", errors.New("exchange_id cannot be read: it has to be the id of a complete exchange of this task")
	}
	if x.Answer.Whole {
		return x.Answer.Body, x.URL, nil
	}
	getTr := TrafficProvider()
	var tr *traffic.Traffic
	if getTr != nil {
		tr = getTr()
	}
	if tr == nil {
		return nil, "", errors.New("the recorded answer is too large or could not be decoded: save the description to a file and give path")
	}
	incomplete := errors.New("the recorded answer is too large or could not be decoded: save the description to a file and give path")
	header := http.Header{}
	for _, h := range x.Answer.Headers {
		header.Add(h.Name, h.Value)
	}
	var data []byte
	err = tr.ReadEvidence(ctx, []string{id}, func(e traffic.EvidenceExchange) (err error) {
		data, err = io.ReadAll(io.LimitReader(e.Response, openAPIMaxInput+1))
		return err
	})
	if err != nil {
		return nil, "", incomplete
	}
	if encoding := strings.ToLower(strings.TrimSpace(header.Get("Content-Encoding"))); encoding != "" && encoding != "identity" {
		if dec, decErr := decodeProbeBody(data, encoding); decErr == nil {
			return dec, x.URL, nil
		}
		return nil, "", incomplete
	}
	if strings.Contains(strings.ToLower(header.Get("Transfer-Encoding")), "chunked") {
		if plain, err := io.ReadAll(httputil.NewChunkedReader(bytes.NewReader(data))); err == nil {
			data = plain
		}
	}
	return data, x.URL, nil
}

type openAPITarget struct {
	origin, host string
	basePath     string
	from         string
	found        bool
	elsewhere    []string
	more         int
	document     *url.URL
}

func openAPIOutOfScope(host string) string {
	return fmt.Sprintf("target_url %q is not in the task's declared scope; %s never expands scope", host, ingestOpenAPITool)
}

func openAPICanonicalHostPort(scheme, host, port string) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	switch {
	case port == "" || (scheme == "http" && port == "80") || (scheme == "https" && port == "443"):
		return host
	default:
		return host + ":" + port
	}
}

func (t *ToolSet) checkOpenAPITarget(raw string) (*openAPITarget, error) {
	if !strings.Contains(raw, "://") {
		return nil, errors.New("target_url must be an http or https URL")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil, errors.New("target_url must be an http or https URL")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	scopes, err := t.as.ListTaskScope(t.taskID)
	if err != nil {
		return nil, fmt.Errorf("host scope check: %w", err)
	}
	if !openAPIHostInScope(scopes, host) {
		return nil, errors.New(openAPIOutOfScope(host))
	}
	hostPort := openAPICanonicalHostPort(strings.ToLower(u.Scheme), host, u.Port())
	origin := strings.ToLower(u.Scheme) + "://" + hostPort
	path := strings.TrimRight(u.EscapedPath(), "/")
	return &openAPITarget{origin: origin, host: host, basePath: path}, nil
}

func openAPIHostInScope(scopes []db.TaskScope, host string) bool {
	for _, s := range scopes {
		val := strings.ToLower(strings.TrimSpace(s.Value))
		dom := strings.ToLower(strings.TrimSpace(s.Domain))
		switch s.Kind {
		case "root_domain", "subdomain":
			for _, cand := range []string{dom, val} {
				cand = strings.TrimPrefix(cand, "*.")
				if cand != "" && (host == cand || strings.HasSuffix(host, "."+cand)) {
					return true
				}
			}
		case "ip":
			if host == val || host == strings.ToLower(strings.TrimSpace(s.Net)) {
				return true
			}
		default:
			if val != "" && (host == val || strings.HasSuffix(host, "."+val)) {
				return true
			}
		}
	}
	return false
}

func (g *openAPITarget) place(spec *openapi.Spec, documentURL string) {
	var err error
	if g.document, err = url.Parse(cmp.Or(documentURL, g.origin+"/")); err != nil {
		g.document = &url.URL{Path: "/"}
	}
	path, found := g.on(spec.Servers)
	g.found = found || len(spec.Servers) == 0
	switch {
	case g.basePath != "":
		g.from = "target_url"
	case found:
		g.basePath, g.from = path, "servers"
	default:
		g.from = "none"
	}
	seen := map[string]bool{}
	list := func(servers []string) {
		for _, raw := range servers {
			if _, on := g.on([]string{raw}); on || seen[raw] {
				continue
			}
			seen[raw] = true
			if len(g.elsewhere) == openAPIMaxServers {
				g.more++
				continue
			}
			g.elsewhere = append(g.elsewhere, clipRunes(raw, 200))
		}
	}
	list(spec.Servers)
	for _, op := range spec.Operations {
		list(op.Servers)
	}
}

func (g *openAPITarget) on(servers []string) (path string, found bool) {
	scheme, hostPort, _ := strings.Cut(g.origin, "://")
	for _, raw := range servers {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if u.Host == "" {
			return strings.TrimRight(g.document.ResolveReference(u).EscapedPath(), "/"), true
		}
		h := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		server := openAPICanonicalHostPort(cmp.Or(u.Scheme, scheme), h, u.Port())
		if server == hostPort || server == openAPICanonicalHostPort("", g.host, "") {
			return strings.TrimRight(u.EscapedPath(), "/"), true
		}
	}
	return "", false
}

func (g *openAPITarget) pathOf(op openapi.Operation) string {
	if own, found := g.on(op.Servers); found {
		return own + op.Path
	}
	return g.basePath + op.Path
}

var (
	openAPISensitivePathRe = regexp.MustCompile(`(?i)/(?:admin|auth|login|token|session|role|permission|user|account|profile|order|invoice|payment|billing|transfer|checkout|refund|coupon|credit|internal|settings|secret|key)(?:/|$)`)
	openAPIBusinessPathRe  = regexp.MustCompile(`(?i)/(?:order|orders|pay|payment|checkout|transfer|refund|coupon|credit|balance|wallet|cart|subscribe|billing|withdraw)(?:/|$)`)
	openAPIObjectPathRe    = regexp.MustCompile(`(?i)/(?:user|users|order|orders|account|accounts|invoice|invoices|profile|profiles|doc|docs|document|file|files|item|items|record|records|project|projects|org|tenant|ticket|message)(?:/|$)`)
)

func (g *openAPITarget) surface(spec *openapi.Spec) (*sourceintel.Surface, []openapi.Operation) {
	s := &sourceintel.Surface{Schema: sourceintel.SchemaVersion}
	var onTarget []openapi.Operation
	for _, op := range spec.Operations {
		if _, found := g.on(op.Servers); len(op.Servers) > 0 && !found {
			continue
		}
		onTarget = append(onTarget, op)
		r := sourceintel.SourceRoute{Method: op.Method, Path: g.pathOf(op), Handler: op.ID, AuthHint: sourceintel.AuthHintProtected}
		if op.Public && len(spec.SecuritySchemes) > 0 {
			r.AuthHint = sourceintel.AuthHintPublic
		} else if op.Public {
			r.AuthHint = sourceintel.AuthHintUnknown
		}
		for _, p := range op.Parameters {
			if p.In == "path" || p.In == "query" {
				r.Params = append(r.Params, p.Name)
			}
		}
		if r.AuthHint == sourceintel.AuthHintProtected || openAPISensitivePathRe.MatchString(op.Path) {
			r.RiskHints = append(r.RiskHints, "authn_authz")
		}
		if len(r.Params) > 0 || openAPIObjectPathRe.MatchString(op.Path) {
			r.RiskHints = append(r.RiskHints, "idor_bola")
		}
		if len(r.Params) > 0 || openAPIWrites(op) {
			r.RiskHints = append(r.RiskHints, "injection")
		}
		if openAPIBusinessPathRe.MatchString(op.Path) {
			r.RiskHints = append(r.RiskHints, "business_logic")
		}
		s.Routes = append(s.Routes, r)
	}
	s.Normalize(len(s.Routes), 0, 0)
	return s, onTarget
}

func openAPIWrites(op openapi.Operation) bool {
	return slices.Contains([]string{"POST", "PUT", "PATCH", "DELETE"}, op.Method)
}

func openAPIRank(op openapi.Operation) int {
	rank := 0
	if !op.Public {
		rank += 2
	}
	if !openAPIWrites(op) {
		rank++
	}
	return rank
}

func showOpenAPIOperation(op openapi.Operation, path string, documented bool) openAPIOperation {
	row := openAPIOperation{Op: op.Method + " " + clipRunes(path, 200), ID: clipRunes(op.ID, 60), Deprecated: op.Deprecated}
	var needs []string
	for _, alternative := range op.Security {
		needs = append(needs, strings.Join(alternative, " + "))
	}
	if row.Auth = clipRunes(strings.Join(needs, " or "), 100); op.Public {
		row.Auth = "none"
		if !documented {
			row.Auth = "not documented"
		}
	}
	example := func(name string, has bool) {
		if has && len(row.Examples) < 5 {
			row.Examples = append(row.Examples, clipRunes(name, 80))
		}
	}
	for i, p := range op.Parameters {
		example(p.Name, p.HasExample)
		if i < 10 {
			row.Params = append(row.Params, clipRunes(p.Name, 40)+" ("+p.In+")")
		}
	}
	if more := len(op.Parameters) - 10; more > 0 {
		row.Params = append(row.Params, fmt.Sprintf("%d more", more))
	}
	if op.Body != nil {
		row.Body, row.BodyFields = clipRunes(strings.Join(op.Body.ContentTypes, ", "), 80), len(op.Body.Fields)
		for _, f := range op.Body.Fields {
			example(f.Path, f.HasExample)
		}
	}
	return row
}

func showOpenAPISchemes(schemes []openapi.SecurityScheme) []string {
	var out []string
	for _, s := range schemes[:min(len(schemes), 10)] {
		where := strings.TrimSpace(s.Scheme + " " + s.In + " " + s.Param)
		for _, f := range s.Flows {
			where += " " + f.Flow
		}
		out = append(out, clipRunes(s.Name+": "+s.Type+" "+where, 160))
	}
	if len(schemes) > 10 {
		out = append(out, fmt.Sprintf("%d more", len(schemes)-10))
	}
	return out
}

var openAPITellingNameRe = regexp.MustCompile(`(?i)role|owner|status|state|verif|price|amount|admin|permission|privilege|scope|balance|credit|discount|total|paid|approved|active|enabled|locked|tenant|plan$|quota|limit|(?:user|account|org|organi[sz]ation|customer)_?id$|^is_`)

func openAPIResource(path string) string {
	for {
		path = strings.TrimRight(path, "/")
		i := strings.LastIndexByte(path, '/')
		if i < 0 || !strings.HasPrefix(path[i:], "/{") || !strings.HasSuffix(path, "}") {
			return path
		}
		path = path[:i]
	}
}

func (g *openAPITarget) hints(spec *openapi.Spec, ops []openapi.Operation) []openAPIHint {
	answers := map[string][]string{}
	for _, op := range spec.Operations {
		key := openAPIResource(op.Path)
		answers[key] = append(answers[key], op.ResponseFields...)
	}
	type rated struct {
		hint    openAPIHint
		telling int
	}
	var all []rated
	for _, op := range ops {
		if op.Body == nil || op.Method == "DELETE" || !openAPIWrites(op) || !slices.ContainsFunc(op.Body.ContentTypes, openapi.IsJSON) {
			continue
		}
		object, fields := openAPIHintObject(op.Body)
		r := rated{hint: openAPIHint{Method: op.Method, URL: g.origin + g.pathOf(op), Object: object, Fields: map[string]string{}, Candidates: []string{}}}
		names := slices.Clone(answers[openAPIResource(op.Path)])
		for _, f := range fields {
			if f.ReadOnly {
				names = append(names, f.Path)
				continue
			}
			names = slices.DeleteFunc(names, func(n string) bool { return n == f.Path })
			if len(r.hint.Fields) == openAPIHintFields {
				r.hint.MoreFields++
				continue
			}
			r.hint.Fields[f.Path] = openAPIFieldType(f)
		}
		slices.SortFunc(names, func(a, b string) int {
			ta, tb := openAPITellingNameRe.MatchString(a), openAPITellingNameRe.MatchString(b)
			if ta != tb {
				if ta {
					return -1
				}
				return 1
			}
			return strings.Compare(a, b)
		})
		for _, name := range slices.Compact(names) {
			if len(r.hint.Candidates) == contractMaxCandidates {
				break
			}
			if len(name) > 100 || strings.TrimSpace(name) == "" {
				continue
			}
			r.hint.Candidates = append(r.hint.Candidates, name)
			if openAPITellingNameRe.MatchString(name) {
				r.telling++
			}
		}
		all = append(all, r)
	}
	slices.SortStableFunc(all, func(a, b rated) int {
		return cmp.Or(b.telling-a.telling, len(b.hint.Candidates)-len(a.hint.Candidates))
	})
	out := []openAPIHint{}
	for _, r := range all[:min(len(all), openAPIMaxHints)] {
		out = append(out, r.hint)
	}
	return out
}

func openAPIHintObject(body *openapi.Body) (object string, fields []openapi.Field) {
	prefix := ""
	if body.Type == "array" {
		object, prefix = "0", "[]."
	}
	inside := func(prefix string) []openapi.Field {
		var out []openapi.Field
		for _, f := range body.Fields {
			if name, ok := strings.CutPrefix(f.Path, prefix); ok && name != "" && !strings.Contains(name, ".") {
				name, list := strings.CutSuffix(name, "[]")
				if f.Path = strings.TrimSuffix(name, "[]"); list {
					f.Type = "array of " + cmp.Or(f.Type, "any")
				}
				out = append(out, f)
			}
		}
		return out
	}
	fields = inside(prefix)
	if len(fields) == 1 && fields[0].Type == "object" {
		if inner := inside(prefix + fields[0].Path + "."); len(inner) > 0 {
			return strings.TrimPrefix(object+"."+fields[0].Path, "."), inner
		}
	}
	return object, fields
}

func openAPIFieldType(f openapi.Field) string {
	parts := []string{strings.TrimSpace(cmp.Or(f.Type, "any") + " " + clipRunes(f.Format, 30))}
	add := func(name, value string) {
		if value != "" {
			parts = append(parts, name+" "+value)
		}
	}
	if f.Required {
		parts = append(parts, "required")
	}
	add("min", f.Min)
	add("max", f.Max)
	add("min length", f.MinLength)
	add("max length", f.MaxLength)
	if f.Pattern {
		parts = append(parts, "pattern")
	}
	add("one of", clipRunes(strings.Join(f.Enum, "|"), 60))
	return strings.Join(parts, ", ")
}
