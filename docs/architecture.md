# Architecture — Webhook Testing Service

## The shape

The service is a single Go 1.27 HTTP server rooted in `cmd/app/main.go` using the standard library `net/http.ServeMux` on port `8080`. It serves the four common contract routes (`/health`, `/version`, `/`, and `POST /reset`) alongside the Project 8 routes (`/endpoints`, `ANY /hook/{token}`, `/endpoints/{id}/requests`, `/endpoints/{id}/requests/{n}`, `/endpoints/{id}/requests/{n}/replay`, and `/endpoints/{id}/stream`).

When an external sender calls `ANY /hook/{token}`, the handler resolves `{token}` through `internal/webhook/store.go`, reads the raw request body bytes and ordered headers, appends the captured request to that endpoint's bounded history, notifies active SSE subscribers via `internal/webhook/broker.go`, and returns the configured response (defaulting to `200 OK` with `{"received":true}`). Open browser viewers subscribed to `GET /endpoints/{id}/stream` receive the serialized request immediately over `text/event-stream` without polling.

## The data

All state lives in memory inside a thread-safe store protected by a `sync.RWMutex`:

- **Endpoints:** Stored in a map keyed by integer `id` (assigned sequentially starting at `1`) plus a secondary lookup index mapping each cryptographically random `token` to its endpoint `id`. Each endpoint holds its creation timestamp, 24-hour TTL expiration timestamp, optional custom response configuration (`status`, `headers`, `body`), and a bounded slice of captured requests.
- **Captured requests:** Each endpoint keeps at most the last $K = 50$ requests, evicting the oldest entry when a 51st request arrives. Each request stores its per-endpoint sequence number `id` (starting at `1`), arrival timestamp, HTTP method, full path, raw query string, headers as an ordered slice of `{name, value}` pairs, and raw body as `[]byte` (serialized in JSON as Base64 alongside a UTF-8 string view).
- **Persistence:** Storage is intentionally ephemeral in memory—nothing survives a container restart. Calling `POST /reset` clears all endpoints, token mappings, and active SSE channels, and resets the endpoint ID sequence back to `1`.

## Three decisions

1. **Ordered slice of `{name, value}` pairs for headers instead of `map[string][]string`:** Standard maps canonicalize header casing and group values by key, losing exact arrival ordering and casing. Storing a slice of `{name, value}` structs preserves duplicate headers and exact wire order as received.
2. **Base64-encoded raw `[]byte` payloads in JSON instead of plain strings:** Webhook bodies can contain arbitrary binary bytes or invalid UTF-8 sequences. Keeping `[]byte` and serializing it as `raw_body_base64` preserves every byte intact without UTF-8 replacement corruption.
3. **Server-Sent Events (`GET /endpoints/{id}/stream`) over WebSockets:** The route specification requires SSE, and updates only flow one way from server to browser. SSE uses standard HTTP responses with `http.Flusher` and native browser `EventSource`, avoiding WebSocket handshake complexity and external dependencies.

## What is not built yet

- Persistent storage across container restarts (intentionally out of scope for this in-memory testing service).
- Browser UI controls on `/` for setting custom response status/headers or triggering request replays directly from the page (currently available through the REST API).
