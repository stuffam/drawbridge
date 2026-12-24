package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stuffam/drawbridge/internal/lan"
	"github.com/stuffam/drawbridge/internal/version"
	"github.com/stuffam/drawbridge/internal/views"
)

var builtUI = fstest.MapFS{
	"200.html":                      {Data: []byte("<!doctype html><title>shell</title>")},
	"favicon.svg":                   {Data: []byte("<svg/>")},
	"_app/immutable/entry/app.js":   {Data: []byte("console.log(1)")},
	"_app/immutable/assets/app.css": {Data: []byte("body{}")},
}

func get(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func TestHealthz(t *testing.T) {
	rec := get(t, New(Options{UI: builtUI}), "/healthz")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	var body map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["status"] != "ok" {
		t.Fatalf("body %v, want status ok", body)
	}
}

func TestVersion(t *testing.T) {
	rec := get(t, New(Options{UI: builtUI}), "/api/version")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type %q, want application/json", ct)
	}
	var body map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	// The version goes out the way people write it, with the lowercase v (CLAUDE.md, "Conventions"),
	// though the constant stamped into the binary is bare.
	if want := "v" + version.Version; body["version"] != want || body["commit"] != version.Commit {
		t.Fatalf("body %v, want version %q and commit %q", body, want, version.Commit)
	}
	// The date is always sent, empty when the build couldn't tell, so a client can rely on the key.
	if date, ok := body["date"]; !ok || date != version.Date {
		t.Fatalf("body %v, want date %q", body, version.Date)
	}
	// The start of the docs that match this build, which the web UI opens its guides under, so a
	// link in the page and one in the doctor's hints can't name different versions.
	if docs, ok := body["docs"]; !ok || docs != version.DocsURL("") {
		t.Fatalf("body %v, want docs %q", body, version.DocsURL(""))
	}
}

// The OpenAPI document describes what the version route sends: every key it sends is a property of
// the schema, and a required one.
func TestVersionSchemaMatchesTheResponse(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string
				Properties map[string]json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(openAPIDoc, &doc); err != nil {
		t.Fatal(err)
	}
	schema, ok := doc.Components.Schemas["Version"]
	if !ok {
		t.Fatal("openapi.json has no Version schema")
	}
	var body map[string]string
	if err := json.NewDecoder(get(t, New(Options{UI: builtUI}), "/api/version").Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	for key := range body {
		if _, ok := schema.Properties[key]; !ok {
			t.Errorf("/api/version sends %q, which the Version schema doesn't describe", key)
		}
		required := false
		for _, r := range schema.Required {
			required = required || r == key
		}
		if !required {
			t.Errorf("/api/version always sends %q, but the Version schema doesn't require it", key)
		}
	}
}

func TestUnknownAPIPathIsJSON404(t *testing.T) {
	rec := get(t, New(Options{UI: builtUI}), "/api/nope")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type %q, want application/json (not the web app's fallback page)", ct)
	}
}

func TestAppServesFiles(t *testing.T) {
	h := New(Options{UI: builtUI})

	rec := get(t, h, "/favicon.svg")
	if rec.Code != http.StatusOK || rec.Body.String() != "<svg/>" {
		t.Fatalf("favicon: status %d body %q", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("favicon Cache-Control %q, want no-cache", cc)
	}

	rec = get(t, h, "/_app/immutable/entry/app.js")
	if rec.Code != http.StatusOK {
		t.Fatalf("immutable asset: status %d", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("immutable asset Cache-Control %q, want immutable", cc)
	}
}

func TestAppFallsBackToShell(t *testing.T) {
	h := New(Options{UI: builtUI})
	for _, target := range []string{"/", "/clients", "/clients/42", "/_app/immutable", "/etc/passwd"} {
		rec := get(t, h, target)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status %d, want 200", target, rec.Code)
			continue
		}
		if !strings.Contains(rec.Body.String(), "<title>shell</title>") {
			t.Errorf("%s: body %q, want the fallback page", target, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Errorf("%s: Content-Type %q", target, ct)
		}
	}
}

func TestPathTraversalIsRedirectedToCleanPath(t *testing.T) {
	rec := get(t, New(Options{UI: builtUI}), "/../etc/passwd")
	if rec.Code != http.StatusTemporaryRedirect {
		t.Fatalf("status %d, want 307", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/etc/passwd" {
		t.Fatalf("Location %q, want /etc/passwd (which serves the fallback page)", loc)
	}
}

func TestAppNotBuilt(t *testing.T) {
	rec := get(t, New(Options{UI: fstest.MapFS{".keep": {}}}), "/")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "make web") {
		t.Fatalf("body %q, want a hint to run make web", rec.Body.String())
	}
}

func TestWrongMethodIsRejected(t *testing.T) {
	rec := httptest.NewRecorder()
	New(Options{UI: builtUI}).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/healthz", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /healthz: status %d, want 405", rec.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	if hsts := get(t, New(Options{UI: builtUI}), "/").Header().Get("Strict-Transport-Security"); hsts != "" {
		t.Errorf("HSTS %q: a self-signed certificate mustn't be pinned", hsts)
	}
	for _, target := range []string{"/healthz", "/", "/api/nope"} {
		rec := get(t, New(Options{UI: builtUI}), target)
		for header, want := range map[string]string{
			"X-Content-Type-Options":       "nosniff",
			"X-Frame-Options":              "DENY",
			"Referrer-Policy":              "no-referrer",
			"Cross-Origin-Opener-Policy":   "same-origin",
			"Cross-Origin-Resource-Policy": "same-origin",
		} {
			if got := rec.Header().Get(header); got != want {
				t.Errorf("%s: %s = %q, want %q", target, header, got, want)
			}
		}
	}
}

// shell is the shape of SvelteKit's app shell: a bootstrap script inline, the rest in
// files.
const shell = `<!doctype html>
<html><head><link href="/_app/immutable/entry/start.js" rel="modulepreload">
<script src="/_app/immutable/other.js"></script></head>
<body><div style="display: contents">
			<script>
				{ __sveltekit_x = { base: "" }; }
			</script>
		</div></body></html>`

func TestContentSecurityPolicy(t *testing.T) {
	ui := fstest.MapFS{"200.html": {Data: []byte(shell)}}
	sum := sha256.Sum256([]byte("\n\t\t\t\t{ __sveltekit_x = { base: \"\" }; }\n\t\t\t"))
	hash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"

	for _, target := range []string{"/", "/clients", "/api/version", "/healthz"} {
		csp := get(t, New(Options{UI: ui}), target).Header().Get("Content-Security-Policy")
		directives := map[string]string{}
		for _, d := range strings.Split(csp, "; ") {
			name, value, _ := strings.Cut(d, " ")
			directives[name] = value
		}
		if got := directives["script-src"]; got != "'self' "+hash {
			t.Errorf("%s: script-src %q, want 'self' and exactly the bootstrap script's hash %s", target, got, hash)
		}
		for name, want := range map[string]string{
			"default-src":     "'self'",
			"object-src":      "'none'",
			"base-uri":        "'none'",
			"frame-ancestors": "'none'",
			"connect-src":     "'self'",
		} {
			if directives[name] != want {
				t.Errorf("%s: %s %q, want %q", target, name, directives[name], want)
			}
		}
	}
	// Without a built app, no inline script is allowed at all.
	csp := get(t, New(Options{UI: fstest.MapFS{}}), "/healthz").Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self';") {
		t.Errorf("CSP without an app: %q", csp)
	}
}

func TestOpenAPIDocumentsEveryRoute(t *testing.T) {
	var doc struct {
		Info       struct{ Version string }
		Paths      map[string]map[string]json.RawMessage
		Components map[string]map[string]json.RawMessage
	}
	if err := json.Unmarshal(openAPIDoc, &doc); err != nil {
		t.Fatalf("openapi.json isn't valid JSON: %v", err)
	}
	type operation struct {
		Security   *[]map[string]any
		Parameters []struct {
			Ref string `json:"$ref"`
		}
	}
	documented := map[string]operation{}
	for path, ops := range doc.Paths {
		for method, raw := range ops {
			var op operation
			if err := json.Unmarshal(raw, &op); err != nil {
				t.Fatal(err)
			}
			documented[strings.ToUpper(method)+" "+path] = op
		}
	}
	served := map[string]route{"GET /healthz": {public: true}}
	for _, rt := range routes {
		served[rt.method+" "+rt.pattern] = rt
	}
	for key, rt := range served {
		op, ok := documented[key]
		if !ok {
			t.Errorf("%s is served but not in openapi.json", key)
			continue
		}
		if public := op.Security != nil && len(*op.Security) == 0; public != rt.public {
			t.Errorf("%s: openapi.json says public %v, the route table says %v", key, public, rt.public)
		}
		// The operations that say an API token works are the ones the middleware lets a token in
		// to, so the document can't promise a client what the server refuses.
		takesToken := false
		if op.Security != nil {
			for _, scheme := range *op.Security {
				_, ok := scheme["token"]
				takesToken = takesToken || ok
			}
		}
		if takesToken != tokenReadable[key] {
			t.Errorf("%s: openapi.json says a token works %v, tokenReadable says %v", key, takesToken, tokenReadable[key])
		}
		method, _, _ := strings.Cut(key, " ")
		csrf := false
		for _, p := range op.Parameters {
			csrf = csrf || p.Ref == "#/components/parameters/CSRF"
		}
		if unsafe := method != "GET"; csrf != unsafe {
			t.Errorf("%s: documents the %s header: %v, want %v", key, csrfHeader, csrf, unsafe)
		}
	}
	for key := range documented {
		if _, ok := served[key]; !ok {
			t.Errorf("%s is in openapi.json but not served", key)
		}
	}

	// Every reference resolves.
	for _, ref := range regexp.MustCompile(`"\$ref": "#/components/(\w+)/(\w+)"`).FindAllStringSubmatch(string(openAPIDoc), -1) {
		if _, ok := doc.Components[ref[1]][ref[2]]; !ok {
			t.Errorf("unresolved reference %s", ref[0])
		}
	}
}

func TestOpenAPIIsServedWithTheVersion(t *testing.T) {
	h := New(Options{UI: builtUI, Service: newService(t)})
	rec := get(t, h, "/api/openapi.json")
	var doc struct{ Info struct{ Version string } }
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Info.Version != strings.TrimPrefix(version.Version, "v") || strings.HasPrefix(doc.Info.Version, "v") {
		t.Fatalf("info.version %q, want %q without the v", doc.Info.Version, version.Version)
	}
}

func TestGlobalIPv6OverTheAPI(t *testing.T) {
	f := newTokenFixture(t)
	b := f.admin
	on, off := true, false
	patch := views.SettingsPatch{GlobalIPv6: &on}
	client := "/api/clients/" + f.clientID

	// With no prefix to share, turning it on is the caller's mistake, and says why.
	r := b.expect(http.StatusBadRequest, "PATCH", "/api/server", patch)
	if !strings.Contains(r.errorText(), "no global IPv6 /64") {
		t.Errorf("no prefix: %s", r.body)
	}
	// Off, the settings and the client say "" rather than leaving the fields out.
	for path, field := range map[string]string{"/api/server": `"global_ipv6_pool":""`, client: `"global_ipv6":""`} {
		if r := b.expect(http.StatusOK, "GET", path, nil); !strings.Contains(string(r.body), field) {
			t.Errorf("GET %s lacks %s: %s", path, field, r.body)
		}
	}

	// Inbound can be chosen while it's off; a change and a rename happen together.
	name, yes := "laptop", true
	var res views.ClientResult
	b.expect(http.StatusOK, "PATCH", client, views.ClientPatch{Name: &name, InboundIPv6: &yes}).decode(t, &res)
	if res.Client.Name != "laptop" || !res.Client.InboundIPv6 || res.Client.Peer == nil || res.ApplyFailed {
		t.Errorf("rename and inbound: %+v", res)
	}

	f.svc.Rec.Global = func() []lan.GlobalPrefix {
		return []lan.GlobalPrefix{{Interface: "eth0", Prefix: netip.MustParsePrefix("2001:db8:1234:5600::/64")}}
	}
	var changed views.SettingsResult
	b.expect(http.StatusOK, "PATCH", "/api/server", patch).decode(t, &changed)
	if !changed.Settings.GlobalIPv6 || changed.Settings.GlobalIPv6Pool.Bits() != 96 {
		t.Fatalf("on: %+v", changed.Settings)
	}
	var settings views.SettingsView
	b.expect(http.StatusOK, "GET", "/api/server", nil).decode(t, &settings)
	if !settings.GlobalIPv6 || settings.GlobalIPv6Pool != changed.Settings.GlobalIPv6Pool {
		t.Errorf("read back: %+v", settings)
	}
	var got views.ClientView
	b.expect(http.StatusOK, "GET", client, nil).decode(t, &got)
	if got.GlobalIPv6 == nil || !settings.GlobalIPv6Pool.Contains(*got.GlobalIPv6) || !got.InboundIPv6 {
		t.Errorf("the client: %+v", got)
	}
	no := false
	b.expect(http.StatusOK, "PATCH", client, views.ClientPatch{InboundIPv6: &no}).decode(t, &res)
	b.expect(http.StatusOK, "GET", client, nil).decode(t, &got)
	if res.Client.InboundIPv6 || got.InboundIPv6 {
		t.Errorf("blocked: %+v, %+v", res.Client, got)
	}
	b.expect(http.StatusNotFound, "PATCH", "/api/clients/nobody", views.ClientPatch{InboundIPv6: &yes})

	// A token reads the clients' addresses, and still not the settings.
	if r := f.with(t, f.secret, "GET", "/api/clients"); r.status != http.StatusOK ||
		!strings.Contains(string(r.body), got.GlobalIPv6.String()) {
		t.Errorf("clients by token: %d %s", r.status, r.body)
	}
	if r := f.with(t, f.secret, "GET", "/api/server"); r.status != http.StatusForbidden {
		t.Errorf("settings by token: %d, want 403", r.status)
	}

	b.expect(http.StatusOK, "PATCH", "/api/server", views.SettingsPatch{GlobalIPv6: &off}).decode(t, &changed)
	if changed.Settings.GlobalIPv6 || changed.Settings.GlobalIPv6Pool.IsValid() {
		t.Errorf("off: %+v", changed.Settings)
	}
}
