// Package poppy serves Personal Agent Protocol 1.0 discovery at /.well-known/poppy.json
// and RFC 9728 OAuth protected resource metadata with net/http.
// It does not implement sessions or sign-in.
package poppy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// DiscoveryPath is the origin-relative Poppy 1.0 document path.
	DiscoveryPath = "/.well-known/poppy.json"
	// OAuthPath is the RFC 9728 metadata path for the origin.
	OAuthPath = "/.well-known/oauth-protected-resource"
)

// Config describes the public services of one company.
type Config struct {
	Organization      Organization                 `json:"organization"`
	ProtocolVersion   string                       `json:"protocol_version,omitempty"`
	SupportedVersions map[string]string            `json:"supported_versions,omitempty"`
	Web               Web                          `json:"web"`
	APIs              []API                        `json:"apis,omitempty"`
	Agent             *Agent                       `json:"agent,omitempty"`
	Tasks             *Tasks                       `json:"tasks,omitempty"`
	Extensions        map[string][]json.RawMessage `json:"extensions,omitempty"`
	OAuth             *OAuth                       `json:"oauth,omitempty"`

	// Hosts replaces the default allowlist of just Organization.Domain.
	Hosts []string `json:"hosts,omitempty"`
	// ManageOAuthRoute reserves OAuthPath even without OAuth, returning a JSON 404.
	ManageOAuthRoute bool `json:"manage_oauth_route,omitempty"`
}

// Organization identifies the company on its public domain.
type Organization struct {
	Name    string `json:"name"`
	Domain  string `json:"domain"`
	LogoURI string `json:"logo_uri,omitempty"`
}

// Web defaults to signed-out browsing. A browser session endpoint advertises
// an existing browser join service.
type Web struct {
	Disabled               bool   `json:"disabled,omitempty"`
	Unscoped               bool   `json:"unscoped,omitempty"`
	BrowserSessionEndpoint string `json:"browser_session_endpoint,omitempty"`
}

// UnmarshalJSON rejects unknown settings rather than silently enabling browsing.
func (w *Web) UnmarshalJSON(data []byte) error {
	// encoding/json otherwise silently treats null as the default guest channel.
	if string(data) == "null" || !utf8.Valid(data) {
		return errors.New("web must be a UTF-8 JSON object")
	}
	type web Web
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode((*web)(w))
}

// API advertises an existing service of type "mcp" or "openapi".
type API struct {
	Type        string `json:"type"`
	URL         string `json:"url"`
	Description string `json:"description"`
}

// Agent describes a Company Agent's conversation protocols.
type Agent struct {
	Protocols []Protocol `json:"protocols"`
}

// Protocol advertises a conversation endpoint. Only "poppy" supports
// an Access hint: "session" (default) or "signed_in".
type Protocol struct {
	Type        string `json:"type"`
	Endpoint    string `json:"endpoint"`
	Description string `json:"description"`
	Access      string `json:"access,omitempty"`
}

// Tasks locates the company's task coverage and feedback service.
type Tasks struct {
	Endpoint string `json:"endpoint"`
}

// OAuth advertises an issuer even when Disabled turns off new sign-ins.
type OAuth struct {
	Issuer          string               `json:"issuer"`
	Disabled        bool                 `json:"disabled,omitempty"`
	Scopes          map[string]string    `json:"scopes,omitempty"`
	ScopeHints      map[string]ScopeHint `json:"scope_hints,omitempty"`
	ScopesSupported []string             `json:"scopes_supported,omitempty"`
}

// ScopeHint describes a scope's effects. Changes is "none", "reversible"
// or "irreversible". PersonalData is required even when false.
type ScopeHint struct {
	Changes      string `json:"changes"`
	PersonalData *bool  `json:"personal_data"`
}

// Discovery holds a snapshot of the public documents, safe for concurrent use.
type Discovery struct {
	hosts       map[authority]documents
	manageOAuth bool
}

type documents struct {
	poppy, oauth []byte
}

type auth struct {
	Issuer     string               `json:"issuer"`
	Disabled   bool                 `json:"disabled,omitempty"`
	Scopes     map[string]string    `json:"scopes,omitempty"`
	ScopeHints map[string]ScopeHint `json:"scope_hints,omitempty"`
}

// New validates cfg and prepares both documents for each allowed host.
// No references to the caller's configuration are retained.
func New(cfg Config) (*Discovery, error) {
	hosts, err := cfg.validate()
	if err != nil {
		return nil, fmt.Errorf("poppy: %w", err)
	}
	extensions, err := cfg.parseExtensions()
	if err != nil {
		return nil, fmt.Errorf("poppy: %w", err)
	}
	doc := struct {
		ProtocolVersion   string                 `json:"protocol_version"`
		SupportedVersions map[string]string      `json:"supported_versions,omitempty"`
		Organization      Organization           `json:"organization"`
		Web               Web                    `json:"web"`
		APIs              []API                  `json:"apis,omitempty"`
		Agent             *Agent                 `json:"agent,omitempty"`
		Tasks             *Tasks                 `json:"tasks,omitempty"`
		Extensions        map[string][]extension `json:"extensions,omitempty"`
		Auth              *auth                  `json:"auth,omitempty"`
	}{
		ProtocolVersion: "1.0", SupportedVersions: cfg.SupportedVersions,
		Organization: cfg.Organization, Web: cfg.Web, APIs: cfg.APIs,
		Agent: cfg.Agent, Tasks: cfg.Tasks, Extensions: extensions,
	}
	if o := cfg.OAuth; o != nil {
		// Poppy §3.2 compares the published issuer character for character.
		doc.Auth = &auth{o.Issuer, o.Disabled, o.Scopes, o.ScopeHints}
	}
	for host := range hosts {
		doc.Organization.Domain = string(host)
		var bodies documents
		if o := cfg.OAuth; o != nil {
			metadata := struct {
				Resource             string   `json:"resource"`
				AuthorizationServers []string `json:"authorization_servers"`
				ScopesSupported      []string `json:"scopes_supported,omitempty"`
			}{"https://" + string(host), []string{o.Issuer}, o.ScopesSupported}
			bodies.oauth, err = json.Marshal(metadata)
			if err != nil {
				return nil, err
			}
		}
		bodies.poppy, err = json.Marshal(doc)
		if err != nil {
			return nil, err
		}
		hosts[host] = bodies
	}
	return &Discovery{hosts: hosts, manageOAuth: cfg.OAuth != nil || cfg.ManageOAuthRoute}, nil
}

// Handler owns both well-known paths. Mount it on the individual paths you
// want to serve, not at the root of an existing application.
func (d *Discovery) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.serve(w, r, r.URL.EscapedPath())
	})
}

// Middleware wraps an application. Without OAuth or ManageOAuthRoute,
// OAuthPath goes to next, just like any other application route.
func (d *Discovery) Middleware(next http.Handler) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		// URL.Path decodes aliases such as poppy%2Ejson; only claim the literal paths.
		if (path == DiscoveryPath || path == OAuthPath && d.manageOAuth) && r.URL.EscapedPath() == path {
			d.serve(w, r, path)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (d *Discovery) serve(w http.ResponseWriter, r *http.Request, path string) {
	docs := d.hosts[requestHost(r.Host)]
	var body []byte
	switch path {
	case DiscoveryPath:
		body = docs.poppy
	case OAuthPath:
		body = docs.oauth
	}
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Add("Vary", "Host")
	status := http.StatusOK
	// These documents have no entity tags, so only "*" can match.
	match := strings.TrimSpace(r.Header.Get("If-Match"))
	switch {
	case body == nil:
		status, body = http.StatusNotFound, []byte(`{"error":"not_found"}`)
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		status, body = http.StatusMethodNotAllowed, []byte(`{"error":"method_not_allowed"}`)
		h.Set("Allow", "GET, HEAD")
	case match != "" && match != "*":
		status, body = http.StatusPreconditionFailed, nil
	case strings.TrimSpace(r.Header.Get("If-None-Match")) == "*":
		status, body = http.StatusNotModified, nil
	}
	setCachePolicy(h, status == http.StatusOK || status == http.StatusNotModified)
	if body == nil {
		h.Del("Content-Length")
		w.WriteHeader(status)
		return
	}
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func setCachePolicy(h http.Header, public bool) {
	// Header.Get and Del miss noncanonical keys written directly by middleware.
	if public {
		for key := range h {
			if strings.EqualFold(key, "Set-Cookie") || strings.EqualFold(key, "Cache-Control") {
				public = false
				break
			}
		}
	}
	if public {
		h.Set("Cache-Control", "public, max-age=3600")
		return
	}
	for key := range h {
		switch http.CanonicalHeaderKey(key) {
		case "Cache-Control", "Cdn-Cache-Control", "Cloudflare-Cdn-Cache-Control", "Netlify-Cdn-Cache-Control", "Vercel-Cdn-Cache-Control", "Surrogate-Control":
			delete(h, key)
		}
	}
	h.Set("Cache-Control", "no-store")
}
