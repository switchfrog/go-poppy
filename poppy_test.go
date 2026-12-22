package poppy_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/switchfrog/go-poppy"
)

func TestConfigVectors(t *testing.T) {
	data, err := os.ReadFile("testdata/config-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var suite struct {
		Vectors []struct {
			ID     string
			Valid  bool
			Config json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &suite); err != nil || len(suite.Vectors) != 50 {
		t.Fatalf("expected 50 conformance cases, got %d: %v", len(suite.Vectors), err)
	}
	for _, v := range suite.Vectors {
		t.Run(v.ID, func(t *testing.T) {
			var cfg poppy.Config
			err := json.Unmarshal(v.Config, &cfg)
			if err == nil {
				_, err = poppy.New(cfg)
			}
			if (err == nil) != v.Valid {
				t.Fatalf("expected valid=%v, got %v", v.Valid, err)
			}
		})
	}
}

func config() poppy.Config {
	return poppy.Config{Organization: poppy.Organization{Name: "Example", Domain: "example.test"}}
}

func newDiscovery(t *testing.T, cfg poppy.Config) *poppy.Discovery {
	t.Helper()
	d, err := poppy.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func request(h http.Handler, method, host, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Host = host
	req.Header.Set("X-Forwarded-Host", "example.test")
	req.Header.Set("Forwarded", "host=example.test")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func assertJSON(t *testing.T, w *httptest.ResponseRecorder, want string) {
	t.Helper()
	var got, expected any
	if json.Unmarshal(w.Body.Bytes(), &got) != nil || json.Unmarshal([]byte(want), &expected) != nil || !reflect.DeepEqual(got, expected) {
		t.Fatalf("got %s, want %s", w.Body, want)
	}
}

func TestPublishedSnapshot(t *testing.T) {
	cfg := config()
	cfg.Hosts = []string{"SHOP.Example.test:8443"}
	cfg.Web = poppy.Web{BrowserSessionEndpoint: "https://shop.example.test:8443/join", Unscoped: true}
	cfg.SupportedVersions = map[string]string{"0.4": "https://shop.example.test:8443/old"}
	cfg.APIs = []poppy.API{{Type: "mcp", URL: "https://example.test/mcp", Description: "Orders"}}
	cfg.Agent = &poppy.Agent{Protocols: []poppy.Protocol{{Type: "poppy", Endpoint: "https://example.test/chat", Description: "Returns", Access: "signed_in"}}}
	cfg.Tasks = &poppy.Tasks{Endpoint: "https://example.test/tasks"}
	cfg.Extensions = map[string][]json.RawMessage{"example.test/custom": {json.RawMessage(`{"version":"1","options":{"color":"red"}}`)}}
	personalData := false
	cfg.OAuth = &poppy.OAuth{Issuer: "https://auth.example.test", ScopesSupported: []string{"read"}, Scopes: map[string]string{"read": "Read orders"}, ScopeHints: map[string]poppy.ScopeHint{"read": {Changes: "none", PersonalData: &personalData}}}
	h := newDiscovery(t, cfg).Handler()
	personalData = true
	cfg.Hosts[0] = "elsewhere.test"
	cfg.APIs[0].URL = ""
	cfg.Agent.Protocols[0].Description = ""
	cfg.Extensions["example.test/custom"][0][0] = '!'
	cfg.OAuth.Scopes["read"] = ""
	cfg.OAuth.ScopesSupported[0] = ""
	w := request(h, "GET", "shop.example.test:8443", poppy.DiscoveryPath)
	assertJSON(t, w, `{
		"organization":{"name":"Example","domain":"shop.example.test:8443"},
		"protocol_version":"1.0","supported_versions":{"0.4":"https://shop.example.test:8443/old"},
		"web":{"browser_session_endpoint":"https://shop.example.test:8443/join","unscoped":true},
		"apis":[{"type":"mcp","url":"https://example.test/mcp","description":"Orders"}],
		"agent":{"protocols":[{"type":"poppy","endpoint":"https://example.test/chat","description":"Returns","access":"signed_in"}]},
		"tasks":{"endpoint":"https://example.test/tasks"},
		"extensions":{"example.test/custom":[{"version":"1","options":{"color":"red"}}]},
		"auth":{"issuer":"https://auth.example.test","scopes":{"read":"Read orders"},"scope_hints":{"read":{"changes":"none","personal_data":false}}}
	}`)
	assertJSON(t, request(h, "GET", "SHOP.EXAMPLE.TEST:8443", poppy.OAuthPath), `{"resource":"https://shop.example.test:8443","authorization_servers":["https://auth.example.test"],"scopes_supported":["read"]}`)
}

func TestHTTP(t *testing.T) {
	cfg := config()
	cfg.Hosts = []string{"example.test", "shop.example.test:8443"}
	cfg.OAuth = &poppy.OAuth{Issuer: "https://auth.example.test", Disabled: true, ScopesSupported: []string{}}
	h := newDiscovery(t, cfg).Middleware(http.NotFoundHandler())
	assertJSON(t, request(h, "GET", "Example.test:443", poppy.DiscoveryPath), `{"organization":{"name":"Example","domain":"example.test"},"protocol_version":"1.0","web":{},"auth":{"issuer":"https://auth.example.test","disabled":true}}`)
	assertJSON(t, request(h, "GET", "example.test", poppy.OAuthPath), `{"resource":"https://example.test","authorization_servers":["https://auth.example.test"]}`)
	for _, path := range []string{poppy.DiscoveryPath, poppy.OAuthPath} {
		for _, host := range []string{"example.test", "EXAMPLE.TEST:443", "shop.example.test:8443", "", "example.test:", "example.test:443:443", "shop.example.test:8443:443", "shop.example.test", "example.test.", "example.test:0443", "preview.example.test", "example.test,example.test"} {
			t.Run(path+"-"+host, func(t *testing.T) {
				t.Parallel()
				get := request(h, "GET", host, path)
				head := request(h, "HEAD", host, path)
				if head.Code != get.Code || !reflect.DeepEqual(head.Header(), get.Header()) || head.Body.Len() != 0 || get.Header().Get("Content-Length") != strconv.Itoa(get.Body.Len()) {
					t.Fatalf("GET and HEAD mismatch: %+v %+v", get, head)
				}
				if get.Header().Get("Content-Type") != "application/json; charset=utf-8" || get.Header().Get("Vary") != "Host" || get.Header().Get("X-Content-Type-Options") != "nosniff" {
					t.Fatal(get.Header())
				}
				post := request(h, "POST", host, path)
				switch host {
				case "example.test", "EXAMPLE.TEST:443", "shop.example.test:8443":
					assertJSON(t, post, `{"error":"method_not_allowed"}`)
					if get.Code != 200 || get.Header().Get("Cache-Control") != "public, max-age=3600" || post.Code != 405 || post.Header().Get("Allow") != "GET, HEAD" || post.Header().Get("Cache-Control") != "no-store" {
						t.Fatalf("GET %+v, POST %+v", get, post)
					}
				default:
					if get.Code != 404 || post.Code != 404 || get.Header().Get("Cache-Control") != "no-store" {
						t.Fatal(get)
					}
					assertJSON(t, get, `{"error":"not_found"}`)
				}
			})
		}
	}
}

func TestServeMuxCoexistence(t *testing.T) {
	for _, own := range []bool{false, true} {
		cfg := config()
		cfg.ManageOAuthRoute = !own
		d := newDiscovery(t, cfg)
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "home") })
		if own {
			app := http.NewServeMux()
			app.HandleFunc("GET "+poppy.OAuthPath, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "app oauth") })
			app.Handle("/", mux)
			root := http.NewServeMux()
			root.Handle("/", app)
			mux = root
		}
		s := httptest.NewServer(d.Middleware(mux))
		t.Cleanup(s.Close)
		for _, path := range []string{"/", poppy.DiscoveryPath, poppy.OAuthPath, poppy.DiscoveryPath + "/", "/.well-known/poppy%2Ejson"} {
			req, err := http.NewRequest("GET", s.URL+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = "example.test"
			res, err := s.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			status, body := 200, "home"
			switch path {
			case poppy.DiscoveryPath:
				if !json.Valid(data) || res.StatusCode != 200 {
					t.Fatalf("discovery: %s", data)
				}
				continue
			case poppy.OAuthPath:
				if own {
					body = "app oauth"
				} else {
					status, body = 404, `{"error":"not_found"}`
					if res.Header.Get("Cache-Control") != "no-store" {
						t.Fatal(res.Header)
					}
				}
			}
			if res.StatusCode != status || string(data) != body {
				t.Fatalf("%s: got %d %s, want %d %s", path, res.StatusCode, data, status, body)
			}
		}
	}
}

func TestOpaqueRouter(t *testing.T) {
	app := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusAccepted) })
	cfg := config()
	if got := request(newDiscovery(t, cfg).Middleware(app), "GET", "example.test", poppy.OAuthPath); got.Code != 202 {
		t.Fatal(got)
	}
	cfg.ManageOAuthRoute = true
	d := newDiscovery(t, cfg)
	for _, h := range []http.Handler{d.Middleware(app), d.Handler()} {
		if got := request(h, "GET", "example.test", poppy.OAuthPath); got.Code != 404 || got.Header().Get("Cache-Control") != "no-store" || !json.Valid(got.Body.Bytes()) {
			t.Fatal(got)
		}
	}
}

func TestExplicitRegistration(t *testing.T) {
	cfg := config()
	cfg.OAuth = &poppy.OAuth{Issuer: "https://auth.example.test"}
	d := newDiscovery(t, cfg)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "home") })
	mux.HandleFunc("GET "+poppy.OAuthPath, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "app oauth") })
	mux.Handle("GET "+poppy.DiscoveryPath, d.Handler())
	if got := request(mux, "GET", "example.test", poppy.OAuthPath); got.Body.String() != "app oauth" {
		t.Fatal(got)
	}
	if got := request(mux, "HEAD", "example.test", poppy.DiscoveryPath); got.Code != 200 || got.Body.Len() != 0 {
		t.Fatal(got)
	}
	if got := request(mux, "GET", "example.test", poppy.DiscoveryPath); !strings.Contains(got.Body.String(), cfg.OAuth.Issuer) {
		t.Fatal(got)
	}
}

func TestRejectInvalidConfig(t *testing.T) {
	for _, host := range []string{"999.999.999.999", "0177.0.0.1", "0.0.0.0", "127.1", "0x7f.0.0.1", "a.0xFF", "example.test:443", "example.test:8443:443"} {
		cfg := config()
		cfg.Organization.Domain = host
		if _, err := poppy.New(cfg); err == nil {
			t.Errorf("accepted domain %q", host)
		}
		cfg = config()
		cfg.OAuth = &poppy.OAuth{Issuer: "https://" + host}
		if _, err := poppy.New(cfg); err == nil {
			t.Errorf("accepted issuer %q", host)
		}
	}
	for _, raw := range []string{"https://example.test/mcp#frag", "https://example.test/mcp#", "https://example.test/mcp?%xy", "https://example.test/m cp", "https://example.test:/", "https://example.test\\@other.test"} {
		cfg := config()
		cfg.APIs = []poppy.API{{Type: "mcp", URL: raw, Description: "Orders"}}
		if _, err := poppy.New(cfg); err == nil {
			t.Errorf("accepted MCP URL %q", raw)
		}
	}
	for _, extra := range []string{
		`"hosts":[]`,
		`"organization":{"name":"Example\ufeff"}`,
		`"organization":{"name":"Ex\u0000ample"}`,
		`"web":{"browser_session_endpoint":"https://example.test/join?"}`,
		`"supported_versions":{"1":"https://example.test/old"}`,
		`"supported_versions":{"1.0":"https://example.test/old"}`,
		`"supported_versions":{"0.4":"https://example.test/.well-known/oauth-protected-resource"}`,
		`"supported_versions":{"0.4":"https://example.test/a%2Fb/../.well-known/poppy.json"}`,
		`"supported_versions":{"0.4":"https://example.test/x/%2E./old"}`,
		`"supported_versions":{"0.4":"https://example.test/a/./old"}`,
		`"supported_versions":{"0.4":"https://example.test/%2e/old"}`,
		`"supported_versions":{"0.4":"https://example.test/old","0.3":"https://example.test/old"}`,
		`"supported_versions":{"0.4":"https://EXAMPLE.test/old","0.3":"https://example.test/%6fld"}`,
		`"hosts":["example.test","shop.example.test"],"supported_versions":{"0.4":"https://example.test/old"}`,
		`"oauth":{"issuer":"https://example.test","scopes":{"bad scope":"Read"}}`,
		`"oauth":{"issuer":"https://example.test","scopes":{"read":" "}}`,
		`"oauth":{"issuer":"https://example.test","scope_hints":{"bad scope":{"changes":"none","personal_data":true}}}`,
		`"oauth":{"issuer":"https://example.test","scope_hints":{"read":{"changes":"none"}}}`,
		`"oauth":{"issuer":"https://example.test","scope_hints":{"read":{"changes":"none","personal_data":null}}}`,
		`"oauth":{"issuer":"https://example.test","scope_hints":{"read":{"changes":"sometimes","personal_data":true}}}`,
		`"extensions":{"links":[]}`,
		`"extensions":{"example.test/x":[{"version":"1"},{"version":"1"}]}`,
		`"extensions":{"EXAMPLE.test/x":[{"version":"1"}]}`,
		`"extensions":{"example.test:8443/x":[{"version":"1"}]}`,
		`"extensions":{"example.test/":[{"version":"1"}]}`,
		`"extensions":{"example.test/space here":[{"version":"1"}]}`,
		`"extensions":{"bad..test/x":[{"version":"1"}]}`,
		`"extensions":{"operations":[{"version":"3","endpoint":"https://example.test/op"}]}`,
		`"agent":{"protocols":[]}`,
		`"agent":{"protocols":[{"type":"poppy","endpoint":"https://example.test","description":"Help","access":"signed_in"}]}`,
		`"oauth":{"issuer":"https://example.test","scope_hints":{"read":{"changes":"sometimes"}}}`,
		`"tasks":{"endpoint":"http://example.test"}`,
		`"supported_versions":{"0.4":"https://other.test/old"}`,
		`"supported_versions":{"0.4":"https://example.test/.well-known/%70oppy.json"}`,
		`"extensions":{"unregistered":[{"version":"1"}]}`,
		`"extensions":{"links":[{"VERSION":"1"}]}`,
		`"extensions":{"example.test/gift":[{"version":"β"}]}`,
		`"extensions":{"links":[{"version":"1","endpoint":"http://example.test","Endpoint":"https://example.test"}]}`,
		`"extensions":{"browser-control":[{"version":"1"}]}`,
		`"extensions":{"example.test/gift":[{"version":"1","endpoint":null}]}`,
		`"oauth":{"issuer":"https://example.test"},"extensions":{"mediated-sign-in":[{"version":"1","fields":[{"name":"client_id","secret":true,"label":"Name"}],"scopes":["read"]}]}`,
	} {
		cfg := config()
		if err := json.Unmarshal([]byte("{"+extra+"}"), &cfg); err != nil {
			t.Fatal(err)
		}
		if _, err := poppy.New(cfg); err == nil {
			t.Errorf("accepted %s", extra)
		}
	}
}

func TestStrictWeb(t *testing.T) {
	for _, raw := range []string{`{"web":{"disabld":true}}`, `{"web":null}`, "{\"web\":{\"bad\xff\":true}}"} {
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.DisallowUnknownFields()
		var c poppy.Config
		if err := dec.Decode(&c); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestAgentOnlyDocument(t *testing.T) {
	cfg := config()
	cfg.Web.Disabled = true
	cfg.Organization.LogoURI = "https://example.test/logo.png"
	cfg.Agent = &poppy.Agent{Protocols: []poppy.Protocol{{Type: "poppy", Endpoint: "https://example.test/chat", Description: "Orders", Access: "session"}}}
	personalData := true
	cfg.OAuth = &poppy.OAuth{Issuer: "https://AUTH.example.test", ScopeHints: map[string]poppy.ScopeHint{
		"edit": {Changes: "reversible", PersonalData: &personalData},
		"buy":  {Changes: "irreversible", PersonalData: &personalData},
	}}
	w := request(newDiscovery(t, cfg).Handler(), "GET", "example.test", poppy.DiscoveryPath)
	assertJSON(t, w, `{
		"protocol_version":"1.0",
		"organization":{"domain":"example.test","name":"Example","logo_uri":"https://example.test/logo.png"},
		"web":{"disabled":true},
		"agent":{"protocols":[{"type":"poppy","endpoint":"https://example.test/chat","description":"Orders","access":"session"}]},
		"auth":{"issuer":"https://AUTH.example.test","scope_hints":{"edit":{"changes":"reversible","personal_data":true},"buy":{"changes":"irreversible","personal_data":true}}}
	}`)
}

func TestAgentProtocols(t *testing.T) {
	for _, tc := range []struct {
		kind, endpoint, description, access string
		ucp, valid                          bool
	}{
		{"ucp", "https://EXAMPLE.TEST/.well-known/ucp", "Ask", "", true, true},
		{"ucp", "https://example.test/.well-known/ucp", "Ask", "", true, true},
		{"ucp", "https://other.test/.well-known/ucp", "Ask", "", true, false},
		{"ucp", "https://example.test/.well-known/ucp", "Ask", "", false, false},
		{"ucp", "https://example.test/.well-known/ucp?", "Ask", "", true, false},
		{"ucp", "https://example.test/ucp", "Ask", "", true, false},
		{"ucp", "https://example.test/.well-known/ucp", "Ask", "session", true, false},
		{"poppy", "https://example.test/chat", "Ask", "session", false, true},
		{"poppy", "https://example.test/chat", "Ask", "signed_in", false, false},
		{"poppy", "https://example.test/chat", "Ask", "invalid", false, false},
		{"poppy", "http://example.test/chat", "Ask", "", false, false},
		{"poppy", "https://example.test/chat", "", "", false, false},
		{"", "https://example.test/chat", "Ask", "", false, false},
	} {
		cfg := config()
		cfg.Web.Disabled = true
		cfg.Agent = &poppy.Agent{Protocols: []poppy.Protocol{{Type: tc.kind, Endpoint: tc.endpoint, Description: tc.description, Access: tc.access}}}
		cfg.OAuth = &poppy.OAuth{Issuer: "https://auth.example.test", Disabled: true}
		if tc.ucp {
			cfg.Extensions = map[string][]json.RawMessage{"ucp": {json.RawMessage(`{"version":"1"}`)}}
		}
		if _, err := poppy.New(cfg); (err == nil) != tc.valid {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestMediatedSignIn(t *testing.T) {
	field := `{"name":"user.id_2-x","label":"Account","secret":false}`
	entry := `{"version":"1","fields":[` + field + `],"scopes":["orders:read"]}`
	cfg := config()
	configure := func(raw string) error {
		cfg.Extensions = map[string][]json.RawMessage{"mediated-sign-in": {json.RawMessage(raw)}}
		_, err := poppy.New(cfg)
		return err
	}
	if configure(entry) == nil {
		t.Fatal("mediated sign-in without an issuer")
	}
	cfg.OAuth = &poppy.OAuth{Issuer: "https://example.test", Disabled: true}
	if configure(entry) == nil {
		t.Fatal("mediated sign-in while disabled")
	}
	cfg.OAuth.Disabled = false
	if err := configure(entry); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"", "user name", "a+b", "a[]", "β", "grant_type", "scope", "client_id", "client_secret", "client_assertion", "client_assertion_type", "resource", "sign_in_id", "one_time_code"} {
		if configure(strings.Replace(entry, "user.id_2-x", key, 1)) == nil {
			t.Errorf("accepted field %q", key)
		}
	}
	for _, change := range [][2]string{
		{field, field + "," + field}, {field, ""}, {`"Account"`, `""`}, {`,"secret":false`, ""}, {`"orders:read"`, ""}, {"orders:read", "bad token"},
	} {
		if configure(strings.Replace(entry, change[0], change[1], 1)) == nil {
			t.Errorf("accepted %q", change)
		}
	}
}

func TestExtensionBoundary(t *testing.T) {
	cfg := config()
	cfg.Web.BrowserSessionEndpoint = "https://example.test/join"
	cfg.Extensions = map[string][]json.RawMessage{
		"browser-control": {json.RawMessage(`{"version":"1"}`)},
		"operations":      {json.RawMessage(`{"version":"3","endpoint":"https://example.test/op"}`)},
	}
	newDiscovery(t, cfg)
	for _, raw := range []string{`{"version":"1"}{}`, `{"version":"1"}` + "\v", `{"version":"1"}` + "\u00a0", "{\"version\":\"1\",\"note\":\"\xff\"}"} {
		cfg.Extensions["links"] = []json.RawMessage{json.RawMessage(raw)}
		if _, err := poppy.New(cfg); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	cfg.Extensions = map[string][]json.RawMessage{"invalid\nname": {}}
	if _, err := poppy.New(cfg); err == nil || strings.Contains(err.Error(), "\n") {
		t.Errorf("unsafe error: %v", err)
	}
}

func TestHostAndPathBoundaries(t *testing.T) {
	cfg := config()
	cfg.Organization.Domain = strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("a", 62)
	if _, err := poppy.New(cfg); err == nil {
		t.Fatal("accepted 254-character hostname")
	}
	cfg.Organization.Domain = "kiwi.test"
	h := newDiscovery(t, cfg).Handler()
	for _, pair := range [][2]string{{"Kiwi.test", poppy.DiscoveryPath}, {"kiwi.test", "/other"}, {"kiwi.test", "/.well-known/poppy%2Ejson"}} {
		if w := request(h, "GET", pair[0], pair[1]); w.Code != 404 {
			t.Errorf("served %v", pair)
		}
	}
	cfg.Organization.Name = "Ex\xffample"
	if _, err := poppy.New(cfg); err == nil {
		t.Fatal("accepted invalid UTF-8")
	}
}

func TestDistinctVersionTargets(t *testing.T) {
	cfg := config()
	cfg.SupportedVersions = map[string]string{
		"0.1": "https://example.test",
		"0.2": "https://example.test/?version=2",
		"0.3": "https://example.test/v%2F3",
		"0.4": "https://example.test/v/3",
	}
	newDiscovery(t, cfg)
	for _, link := range []string{"https://EXAMPLE.test/", "https://example.test/v%2f3", "http://example.test/old"} {
		cfg.SupportedVersions["0.5"] = link
		if _, err := poppy.New(cfg); err == nil {
			t.Errorf("accepted %q", link)
		}
	}
}

func BenchmarkPassThrough(b *testing.B) {
	d, err := poppy.New(config())
	if err != nil {
		b.Fatal(err)
	}
	h := d.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/assets/blue%20shoe.png", nil)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h.ServeHTTP(w, r)
	}
}

func TestResponsePrivacy(t *testing.T) {
	d := newDiscovery(t, config())
	for _, tc := range []struct {
		method, host, header, value string
		status                      int
	}{
		{"GET", "example.test", "Set-Cookie", "session=user-a", 200},
		{"HEAD", "example.test", "Cache-Control", "private, no-store", 200},
		{"GET", "example.test", "cache-control", "public", 200},
		{"GET", "example.test", "set-cookie", "session=user-b", 200},
		{"GET", "other.test", "", "", 404},
		{"POST", "example.test", "", "", 405},
	} {
		w := httptest.NewRecorder()
		h := w.Header()
		h.Add("Vary", "Accept-Encoding")
		if tc.header != "" {
			h[tc.header] = []string{tc.value}
		}
		for _, name := range []string{"CDN-Cache-Control", "Cloudflare-CDN-Cache-Control", "Netlify-CDN-Cache-Control", "Vercel-CDN-Cache-Control", "Surrogate-Control"} {
			h.Set(name, "public")
			h[name] = []string{"public"}
		}
		r := httptest.NewRequest(tc.method, "https://"+tc.host+poppy.DiscoveryPath, nil)
		d.Handler().ServeHTTP(w, r)
		if w.Code != tc.status || h.Get("Cache-Control") != "no-store" || !reflect.DeepEqual(h.Values("Vary"), []string{"Accept-Encoding", "Host"}) {
			t.Errorf("%+v: %d %v", tc, w.Code, h)
		}
		for name := range h {
			if strings.Contains(strings.ToLower(name), "control") && name != "Cache-Control" {
				t.Errorf("remaining cache header %s", name)
			}
		}
		if strings.EqualFold(tc.header, "Set-Cookie") && h[tc.header][0] != tc.value {
			t.Fatal("lost cookie")
		}
	}
}

func TestPreconditions(t *testing.T) {
	cfg := config()
	cfg.OAuth = &poppy.OAuth{Issuer: "https://auth.example.test"}
	h := newDiscovery(t, cfg).Handler()
	for _, path := range []string{poppy.DiscoveryPath, poppy.OAuthPath} {
		for _, method := range []string{"GET", "HEAD"} {
			for _, tc := range []struct {
				match, none string
				status      int
			}{
				{"*", "", 200}, {"", `"other"`, 200}, {"", "*", 304}, {"*", "*", 304}, {`"other"`, "*", 412}, {`W/"other"`, "", 412},
			} {
				req := httptest.NewRequest(method, "https://example.test"+path, nil)
				req.Header.Set("If-Match", tc.match)
				req.Header.Set("If-None-Match", tc.none)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				wantCache := "public, max-age=3600"
				if tc.status == 412 {
					wantCache = "no-store"
				}
				if w.Code != tc.status || w.Header().Get("Cache-Control") != wantCache || w.Header().Get("Vary") != "Host" || (tc.status != 200 && w.Body.Len() != 0) {
					t.Errorf("%s %s %+v: %+v", method, path, tc, w)
				}
			}
		}
	}
}

func TestCanonicalExtension(t *testing.T) {
	cfg := config()
	cfg.Extensions = map[string][]json.RawMessage{"example.test/custom": {json.RawMessage(`{"version":"1","endpoint":"http://example.test","endpoint":"https://example.test","large":9007199254740993}`)}}
	w := request(newDiscovery(t, cfg).Handler(), "GET", "example.test", poppy.DiscoveryPath)
	if strings.Contains(w.Body.String(), "http://") || !strings.Contains(w.Body.String(), "9007199254740993") {
		t.Fatal(w.Body)
	}
}
