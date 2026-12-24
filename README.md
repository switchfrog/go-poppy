# go-poppy

```sh
go get github.com/switchfrog/go-poppy
```

Serve [Personal Agent Protocol 1.0](https://personalagentprotocol.org/docs/1.0/spec.md) (`/.well-known/poppy.json`) and [RFC 9728](https://www.rfc-editor.org/rfc/rfc9728) protected resource metadata from a Go HTTP server. Go 1.22 or newer, standard library only.

```go
package main

import (
    "log"
    "net/http"

    "github.com/switchfrog/go-poppy"
)

func main() {
    d, err := poppy.New(poppy.Config{
        Organization: poppy.Organization{Name: "Example", Domain: "example.com"},
        // Omit if your server already handles /.well-known/oauth-protected-resource.
        ManageOAuthRoute: true,
    })
    if err != nil {
        log.Fatal(err)
    }

    mux := http.NewServeMux()
    // Register your application routes here.
    log.Fatal(http.ListenAndServe("127.0.0.1:8080", d.Middleware(mux)))
}
```

`Domain` is your public hostname, not the local listen address, so pass a matching `Host` header when testing locally:

```sh
curl -i -H 'Host: example.com' http://127.0.0.1:8080/.well-known/poppy.json
```

```json
{"protocol_version":"1.0","organization":{"name":"Example","domain":"example.com"},"web":{}}
```

`web: {}` tells Personal Agents they can browse the site signed out. This package only serves public discovery documents; it does not verify sessions, authenticate users, or implement any of the endpoints you advertise.

## Routing

`d.Middleware(next)` always serves `/.well-known/poppy.json`. Without `OAuth`, it passes `/.well-known/oauth-protected-resource` straight through to `next` by default so an existing OAuth handler keeps working.

If nothing in your app serves that path, set `ManageOAuthRoute: true` to return a JSON `404` there instead of falling through to a catch-all route. An HTML home page makes a poor OAuth metadata document. Once you configure `OAuth`, the middleware claims the route and serves RFC 9728 metadata automatically.

Wrap CORS middleware outside `d.Middleware` so it can attach headers and answer `OPTIONS` preflights. Keep session, CSRF, and authentication middleware inside on `next` so `Set-Cookie` and auth checks stay off public discovery responses.

The middleware wraps any `http.Handler`, including `*http.ServeMux`, chi, gorilla/mux, Echo, and Gin. For explicit route registration, or to publish `OAuth` in `poppy.json` while your own handler serves `/.well-known/oauth-protected-resource`, mount `d.Handler()` only on the paths Poppy should own:

```go
package main

import (
    "net/http"

    "github.com/switchfrog/go-poppy"
)

func registerPoppy(mux *http.ServeMux) error {
    d, err := poppy.New(poppy.Config{
        Organization: poppy.Organization{Name: "Example", Domain: "example.com"},
        OAuth:        &poppy.OAuth{Issuer: "https://auth.example.com"},
    })
    if err != nil {
        return err
    }
    mux.Handle("GET "+poppy.DiscoveryPath, d.Handler())
    // Omit if another handler already serves /.well-known/oauth-protected-resource.
    mux.Handle("GET "+poppy.OAuthPath, d.Handler())
    return nil
}
```

In Go 1.22's `http.ServeMux`, `"GET "` matches both `GET` and `HEAD` and coexists with a `"GET /"` route without pattern conflicts; other methods on those paths are handled by your router rather than Poppy's JSON `405`. On Echo or Gin, mount `echo.WrapHandler(d.Handler())` or `gin.WrapH(d.Handler())` on `GET` and `HEAD`.

## Advertising sign-in

If you run an OAuth issuer, configure `OAuth`:

```go
package main

import "github.com/switchfrog/go-poppy"

func newOAuthDiscovery() (*poppy.Discovery, error) {
    personalData := true
    return poppy.New(poppy.Config{
        Organization: poppy.Organization{Name: "Example", Domain: "example.com"},
        OAuth: &poppy.OAuth{
            Issuer:          "https://auth.example.com",
            ScopesSupported: []string{"orders:read"},
            Scopes:          map[string]string{"orders:read": "Read your orders"},
            ScopeHints: map[string]poppy.ScopeHint{
                "orders:read": {Changes: "none", PersonalData: &personalData},
            },
        },
    })
}
```

`/.well-known/oauth-protected-resource` publishes `https://example.com` as `resource`, the issuer in `authorization_servers`, and `scopes_supported` when nonempty. Your issuer's metadata must list `https://example.com` (no trailing slash) in `protected_resources`.

Human-readable `Scopes` descriptions and `ScopeHints` (`Changes` of `"none"`, `"reversible"`, or `"irreversible"`, plus a non-nil `PersonalData` pointer even when `false`) are published in `poppy.json`. Set `Disabled: true` to keep the issuer as your company identifier while turning off new sign-ins.

## Other channels

Only advertise endpoints you already operate:

```go
package main

import (
    "encoding/json"

    "github.com/switchfrog/go-poppy"
)

func newChannelDiscovery() (*poppy.Discovery, error) {
    return poppy.New(poppy.Config{
        Organization: poppy.Organization{Name: "Example", Domain: "example.com"},
        Web:          poppy.Web{BrowserSessionEndpoint: "https://example.com/join"},
        APIs: []poppy.API{
            {Type: "openapi", URL: "https://example.com/openapi.json", Description: "Track orders"},
            {Type: "mcp", URL: "https://example.com/mcp", Description: "Search the catalog"},
        },
        Agent: &poppy.Agent{
            Protocols: []poppy.Protocol{
                {Type: "poppy", Endpoint: "https://example.com/chat", Description: "Arrange returns"},
            },
        },
        Tasks: &poppy.Tasks{Endpoint: "https://example.com/tasks"},
        Extensions: map[string][]json.RawMessage{
            "example.com/gift-wrap": {json.RawMessage(`{"version":"1","endpoint":"https://example.com/wrap"}`)},
        },
    })
}
```

Optional `Organization.LogoURI` and all endpoint URLs must use `https://` without credentials, `:443`, or fragments, and `OAuth.Issuer` and `Web.BrowserSessionEndpoint` cannot include query strings. When combining browser join with `OAuth`, support `poppy:browser-sign-in` at your issuer. Set `Web.Unscoped: true` only when browser join grants full account access rather than scoped permissions. Setting `Web.Disabled: true` requires at least one `APIs` entry or `Agent` and no browser join endpoint.

`Protocol.Access` (`"session"` or `"signed_in"`) applies only to `"poppy"` agent protocols, where `"signed_in"` requires enabled `OAuth`. A `"ucp"` agent protocol requires a single allowed host, `Endpoint` set to `https://<host>/.well-known/ucp`, and a `"ucp"` entry in `Extensions`.

Built-in `Extensions` names are `"browser-control"`, `"disclosures"`, `"links"`, `"mediated-sign-in"`, `"operations"`, and `"ucp"`; custom extensions use a lowercase domain prefix (`example.com/name`, no port). `"mediated-sign-in"` requires enabled `OAuth` (v1 needs non-empty `fields` and `scopes`), while `"browser-control"` v1 and `"operations"` v3 with an `"endpoint"` require `Web.BrowserSessionEndpoint`. Each entry needs a unique `"version"` string in printable ASCII without spaces.

`ProtocolVersion` defaults to `"1.0"` (the only version served here). On a single-host configuration, `SupportedVersions` maps other `major.minor` versions to distinct HTTPS document URLs on that serving host without `.` or `..` path segments.

## Deployment

Serve the well-known paths over HTTPS at the origin root, ahead of authentication, redirects, and HTML fallbacks. Preserve the incoming `Host` header at your reverse proxy; Poppy ignores `Forwarded` and `X-Forwarded-Host`.

By default, only `Organization.Domain` is served (leave `Hosts` nil; an empty `[]string{}` slice is rejected). Set `Hosts: []string{"example.com", "shop.example.com:8443"}` to replace that allowlist with exact dotted hostnames or canonical nonzero IPv4 addresses (omit `:443`, and use `127.0.0.1:8080` rather than `localhost` when testing without a domain). Each allowed host gets its own `organization.domain` and `resource` URL, so an OAuth issuer must list every allowed origin in `protected_resources`.

`poppy.New` validates and encodes the documents once, retaining no references to `Config`. Share the result across goroutines. To change metadata, build a new instance and purge the old responses from your cache.

Successful `GET` and `HEAD` responses (and `If-None-Match: *` `304`s) carry `Cache-Control: public, max-age=3600` and `Vary: Host` unless an outer handler already set `Cache-Control` or `Set-Cookie`, in which case Poppy strips competing CDN cache headers and sets `Cache-Control: no-store`. Keep the host and port in your cache key. On paths Poppy handles, an unlisted host or missing document gets a JSON `404`, non-`*` `If-Match` gets `412`, and under `Middleware` other methods on published documents get a JSON `405`, all with `Cache-Control: no-store`.

## Tests

Run `go test -race ./...` and `go vet ./...`. All 50 [configuration conformance vectors](https://github.com/switchfrog/poppy-conformance/blob/main/vectors/config-vectors.json) live in `testdata/`, so unit tests run offline.

Probe a running server with [poppy-conformance](https://github.com/switchfrog/poppy-conformance) (`npx poppy-conformance --url https://staging.example.com --host example.com`) and check your public HTTPS origin with the [official validator](https://personalagentprotocol.org/kit/company). Run live HTTP probes through your public-facing reverse proxy: on a bare Go server, a slash in `Host` triggers `net/http`'s `400` before any handler runs, and Go writes that error body even on `HEAD`, which Node's HTTP parser in `poppy-conformance` reports as data after `Connection: close`.

[MIT license](LICENSE)
