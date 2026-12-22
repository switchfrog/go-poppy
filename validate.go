package poppy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type authority string

var (
	dnsName    = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)+$`)
	numericEnd = regexp.MustCompile(`\.([0-9]+|0[xX][a-fA-F0-9]*)$`)
	version    = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)
	dotSegment = regexp.MustCompile(`(?i)(^|/)(\.|%2e){1,2}(/|$)`)
	escape     = regexp.MustCompile(`%[a-fA-F0-9]{2}`)
	unreserved = regexp.MustCompile(`^[A-Za-z0-9._~-]$`)
	fieldName  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// Poppy-Extensions sends names and versions as RFC 9651 strings.
	extensionToken = regexp.MustCompile(`^[!-~]+$`)
	scope          = regexp.MustCompile(`^[\x21\x23-\x5b\x5d-\x7e]+$`)
	absoluteURL    = regexp.MustCompile(`^https://([a-zA-Z0-9._~:/?@!$&'()*+,;=-]|%[a-fA-F0-9]{2})+$`)
)

func parseHost(raw string) (authority, error) {
	name, port, hasPort := strings.Cut(raw, ":")
	if len(name) > 253 || !dnsName.MatchString(name) {
		return "", errors.New("expected an exact dotted hostname or IPv4 address")
	}
	// Browsers can interpret numeric DNS labels as octal, hex or abbreviated IPv4.
	if numericEnd.MatchString(name) {
		ip, err := netip.ParseAddr(name)
		if err != nil || !ip.Is4() || ip.IsUnspecified() {
			return "", errors.New("expected a canonical nonzero IPv4 address")
		}
	}
	if hasPort {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 443 || port[0] == '0' {
			return "", errors.New("expected a non-default port from 1 to 65535; omit :443")
		}
	}
	return authority(strings.ToLower(raw)), nil
}

func requestHost(raw string) authority {
	// Unicode lowercasing can turn non-ASCII characters into allowed DNS letters.
	for i := range raw {
		if raw[i] >= utf8.RuneSelf {
			return ""
		}
	}
	if name, port, _ := strings.Cut(raw, ":"); port == "443" {
		raw = name
	}
	return authority(strings.ToLower(raw))
}

func https(field, raw string) (*url.URL, error) {
	// net/url permits fragments, raw spaces, bad query escapes and credentials.
	u, err := url.Parse(raw)
	if err != nil || !absoluteURL.MatchString(raw) || u.User != nil {
		return nil, fmt.Errorf("%s: expected an HTTPS URL without credentials or fragments", field)
	}
	host, err := parseHost(u.Host)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", field, err)
	}
	u.Host = string(host)
	return u, nil
}

func text(s string) bool {
	// Go's JSON encoder replaces invalid bytes, and TrimSpace leaves the BOM.
	return s != "" && utf8.ValidString(s) && strings.TrimSpace(s) == s && !strings.ContainsRune(s, '\uFEFF') && strings.IndexFunc(s, unicode.IsControl) < 0
}

func versionTarget(escaped, query string) string {
	if escaped == "" {
		escaped = "/"
	}
	if query != "" {
		escaped += "?" + query
	}
	// RFC 3986: normalize unreserved escapes, but keep encoded separators distinct.
	return escape.ReplaceAllStringFunc(escaped, func(code string) string {
		ch, _ := url.PathUnescape(code)
		if unreserved.MatchString(ch) {
			return ch
		}
		return strings.ToUpper(code)
	})
}

func (c Config) validate() (map[authority]documents, error) {
	if c.ProtocolVersion != "" && c.ProtocolVersion != "1.0" {
		return nil, errors.New("only protocol_version 1.0 is supported")
	}
	if !text(c.Organization.Name) {
		return nil, errors.New("organization.name: expected a nonempty name without surrounding whitespace")
	}
	domain, err := parseHost(c.Organization.Domain)
	if err != nil {
		return nil, fmt.Errorf("organization.domain: %w", err)
	}
	hosts := make(map[authority]documents)
	if c.Hosts == nil {
		hosts[domain] = documents{}
	} else if len(c.Hosts) == 0 {
		return nil, errors.New("hosts must not be empty")
	}
	for i, raw := range c.Hosts {
		host, err := parseHost(raw)
		if err != nil {
			return nil, fmt.Errorf("hosts[%d]: %w", i, err)
		}
		hosts[host] = documents{}
	}
	if logo := c.Organization.LogoURI; logo != "" {
		if _, err := https("organization.logo_uri", logo); err != nil {
			return nil, err
		}
	}
	if len(c.SupportedVersions) > 0 && len(hosts) != 1 {
		return nil, errors.New("supported_versions requires exactly one host")
	}
	targets := make(map[string]bool)
	for v, link := range c.SupportedVersions {
		if !version.MatchString(v) || v == "1.0" {
			return nil, errors.New("supported_versions: expected another major.minor version")
		}
		u, err := https("supported_versions", link)
		if err != nil {
			return nil, err
		}
		// Path decodes %2F, changing which segment a browser removes for "..".
		escaped := u.EscapedPath()
		if dotSegment.MatchString(escaped) {
			return nil, errors.New("supported_versions: dot segments are not allowed")
		}
		clean := path.Clean(u.Path)
		if _, ok := hosts[authority(u.Host)]; !ok || clean == DiscoveryPath || clean == OAuthPath {
			return nil, errors.New("supported_versions: link to a separate document on the serving host")
		}
		target := versionTarget(escaped, u.RawQuery)
		if targets[target] {
			return nil, errors.New("supported_versions: each version needs its own URL")
		}
		targets[target] = true
	}
	if c.OAuth != nil {
		if err := c.OAuth.validate(); err != nil {
			return nil, err
		}
	}
	if err := c.validateChannels(hosts); err != nil {
		return nil, err
	}
	return hosts, nil
}

func (o OAuth) validate() error {
	if _, err := https("oauth.issuer", o.Issuer); err != nil {
		return err
	}
	if strings.Contains(o.Issuer, "?") {
		return errors.New("oauth.issuer cannot contain a query")
	}
	for i, s := range o.ScopesSupported {
		if !scope.MatchString(s) {
			return fmt.Errorf("oauth.scopes_supported[%d]: expected an RFC 6749 scope token", i)
		}
	}
	for s, description := range o.Scopes {
		if !scope.MatchString(s) {
			return errors.New("oauth.scopes: expected an RFC 6749 scope token")
		}
		if !text(description) {
			return fmt.Errorf("oauth.scopes[%q]: expected a description", s)
		}
	}
	for s, hint := range o.ScopeHints {
		if !scope.MatchString(s) {
			return errors.New("oauth.scope_hints: expected an RFC 6749 scope token")
		}
		if hint.PersonalData == nil {
			return fmt.Errorf("oauth.scope_hints[%q]: personal_data is required", s)
		}
		if hint.Changes != "none" && hint.Changes != "reversible" && hint.Changes != "irreversible" {
			return fmt.Errorf("oauth.scope_hints[%q]: expected changes of none, reversible or irreversible", s)
		}
	}
	return nil
}

func (c Config) validateChannels(hosts map[authority]documents) error {
	join := c.Web.BrowserSessionEndpoint
	if join != "" {
		if _, err := https("web.browser_session_endpoint", join); err != nil {
			return err
		}
		if c.Web.Disabled || strings.Contains(join, "?") {
			return errors.New("browser join requires enabled web and a URL without a query")
		}
	} else if c.Web.Unscoped {
		return errors.New("web.unscoped requires browser_session_endpoint")
	}
	if c.Web.Disabled && len(c.APIs) == 0 && c.Agent == nil {
		return errors.New("web.disabled requires an API or agent")
	}
	for i, api := range c.APIs {
		if (api.Type != "mcp" && api.Type != "openapi") || !text(api.Description) {
			return fmt.Errorf("apis[%d]: expected mcp or openapi with a description", i)
		}
		if _, err := https(fmt.Sprintf("apis[%d].url", i), api.URL); err != nil {
			return err
		}
	}
	if c.Tasks != nil {
		if _, err := https("tasks.endpoint", c.Tasks.Endpoint); err != nil {
			return err
		}
	}
	signIn := c.OAuth != nil && !c.OAuth.Disabled
	if c.Agent == nil {
		return nil
	}
	if len(c.Agent.Protocols) == 0 {
		return errors.New("agent.protocols must not be empty")
	}
	for i, p := range c.Agent.Protocols {
		if !text(p.Type) || !text(p.Description) {
			return fmt.Errorf("agent.protocols[%d]: expected type and description", i)
		}
		u, err := https(fmt.Sprintf("agent.protocols[%d].endpoint", i), p.Endpoint)
		if err != nil {
			return err
		}
		if p.Type == "ucp" {
			if len(hosts) != 1 {
				return errors.New("UCP requires exactly one host")
			}
			if _, ok := hosts[authority(u.Host)]; !ok || u.String() != "https://"+u.Host+"/.well-known/ucp" || len(c.Extensions["ucp"]) == 0 {
				return errors.New("UCP requires extensions.ucp and the serving host's /.well-known/ucp profile")
			}
		}
		if p.Access != "" && (p.Type != "poppy" || !(p.Access == "session" || p.Access == "signed_in" && signIn)) {
			return fmt.Errorf("agent.protocols[%d].access: only poppy supports session or signed_in access; signed_in requires enabled OAuth", i)
		}
	}
	return nil
}

type extension map[string]any

func (c Config) parseExtensions() (map[string][]extension, error) {
	out := make(map[string][]extension, len(c.Extensions))
	for name, entries := range c.Extensions {
		if err := c.validateExtensionName(name); err != nil {
			return nil, err
		}
		if len(entries) == 0 {
			return nil, fmt.Errorf("extensions[%s]: expected at least one version", name)
		}
		seen := make(map[string]bool)
		for i, raw := range entries {
			// Struct decoding folds key case, and forwarding raw bytes preserves duplicate keys.
			var entry extension
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&entry); err != nil {
				return nil, fmt.Errorf("extensions[%s][%d]: %w", name, i, err)
			}
			if !utf8.Valid(raw) || len(bytes.Trim(raw[dec.InputOffset():], " \t\r\n")) != 0 {
				return nil, fmt.Errorf("extensions[%s][%d]: expected one JSON object", name, i)
			}
			v, _ := entry["version"].(string)
			if !extensionToken.MatchString(v) || seen[v] {
				return nil, fmt.Errorf("extensions[%s][%d]: expected a unique printable ASCII version without spaces", name, i)
			}
			seen[v] = true
			if err := entry.validate(name, v, c.Web.BrowserSessionEndpoint != ""); err != nil {
				return nil, fmt.Errorf("extensions[%s][%d]: %w", name, i, err)
			}
			out[name] = append(out[name], entry)
		}
	}
	return out, nil
}

func (c Config) validateExtensionName(name string) error {
	switch name {
	case "browser-control", "disclosures", "links", "operations", "ucp":
	case "mediated-sign-in":
		if c.OAuth == nil || c.OAuth.Disabled {
			return errors.New("mediated-sign-in requires enabled OAuth")
		}
	default:
		domain, suffix, _ := strings.Cut(name, "/")
		if host, err := parseHost(domain); err != nil || string(host) != domain || strings.Contains(domain, ":") || !extensionToken.MatchString(suffix) {
			return errors.New("namespace custom extensions with a lowercase domain as example.com/name")
		}
	}
	return nil
}

func (e extension) validate(name, v string, join bool) error {
	if raw, ok := e["endpoint"]; ok {
		endpoint, _ := raw.(string)
		if _, err := https("endpoint", endpoint); err != nil {
			return err
		}
	}
	if !join && (name == "browser-control" && v == "1" || name == "operations" && v == "3" && e["endpoint"] != nil) {
		return errors.New("requires web.browser_session_endpoint")
	}
	if name != "mediated-sign-in" || v != "1" {
		return nil
	}
	fields, _ := e["fields"].([]any)
	scopes, _ := e["scopes"].([]any)
	if len(fields) == 0 || len(scopes) == 0 {
		return errors.New("expected fields and scopes")
	}
	names := make(map[string]bool)
	for _, item := range fields {
		field, _ := item.(map[string]any)
		key, _ := field["name"].(string)
		label, _ := field["label"].(string)
		_, secret := field["secret"].(bool)
		if !fieldName.MatchString(key) || !text(label) || !secret {
			return errors.New("each field needs name, label and secret")
		}
		if names[key] {
			return errors.New("duplicate sign-in field name")
		}
		names[key] = true
		switch key {
		case "grant_type", "scope", "client_id", "client_secret", "client_assertion", "client_assertion_type", "resource", "sign_in_id", "one_time_code":
			return errors.New("reserved sign-in field name")
		}
	}
	for _, item := range scopes {
		s, _ := item.(string)
		if !scope.MatchString(s) {
			return errors.New("expected RFC 6749 scope tokens")
		}
	}
	return nil
}
