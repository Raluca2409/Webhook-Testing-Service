package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Handler struct {
	store  *Store
	broker *Broker
	client *http.Client
}

func NewHandler(store *Store, broker *Broker) *Handler {
	return &Handler{
		store:  store,
		broker: broker,
		client: &http.Client{Timeout: 10 * time.Second},
	}
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /endpoints", h.createEndpoint)
	mux.HandleFunc("/hook/{token}", h.captureWebhook)
	mux.HandleFunc("/hook/{token}/{rest...}", h.captureWebhook)
	mux.HandleFunc("GET /endpoints/{id}/requests", h.listRequests)
	mux.HandleFunc("GET /endpoints/{id}/requests/{n}", h.getRequest)
	mux.HandleFunc("POST /endpoints/{id}/requests/{n}/replay", h.replayRequest)
	mux.HandleFunc("GET /endpoints/{id}/stream", h.streamRequests)
}

type createEndpointRequest struct {
	ResponseStatus  int      `json:"response_status"`
	ResponseHeaders []Header `json:"response_headers"`
	ResponseBody    string   `json:"response_body"`
}

func (h *Handler) createEndpoint(w http.ResponseWriter, r *http.Request) {
	var body createEndpointRequest
	if r.Body != nil {
		err := json.NewDecoder(r.Body).Decode(&body)
		if err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "validation", "invalid JSON request body")
			return
		}
	}

	if body.ResponseStatus != 0 && (body.ResponseStatus < 100 || body.ResponseStatus > 599) {
		writeError(w, http.StatusBadRequest, "validation", "response_status must be between 100 and 599")
		return
	}

	scheme := "http"
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		scheme = proto
	}
	host := r.Host
	if host == "" {
		host = "localhost:8080"
	}

	cfg := ResponseConfig{
		Status:  body.ResponseStatus,
		Headers: body.ResponseHeaders,
		Body:    body.ResponseBody,
	}

	ep, err := h.store.CreateEndpoint(scheme+"://"+host, cfg)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to generate endpoint token")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":    ep.ID,
		"token": ep.Token,
		"url":   ep.URL,
	})
}

func (h *Handler) captureWebhook(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if token == "" {
		writeError(w, http.StatusNotFound, "not_found", "endpoint not found")
		return
	}

	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "validation", "unable to read request body")
		return
	}

	captured := CapturedRequest{
		Method:  r.Method,
		Path:    r.URL.Path,
		Query:   r.URL.RawQuery,
		Headers: ExtractHeaders(r),
		RawBody: rawBody,
	}

	epID, saved, respCfg, err := h.store.Capture(token, captured)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "endpoint not found")
		return
	}

	h.broker.Publish(epID, saved)

	for _, hdr := range respCfg.Headers {
		w.Header().Add(hdr.Name, hdr.Value)
	}
	w.WriteHeader(respCfg.Status)
	_, _ = w.Write([]byte(respCfg.Body))
}

func (h *Handler) listRequests(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "validation", "endpoint id must be a positive integer")
		return
	}

	reqs, err := h.store.ListRequests(id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "endpoint not found")
		return
	}

	writeJSON(w, http.StatusOK, reqs)
}

func (h *Handler) getRequest(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "validation", "endpoint id must be a positive integer")
		return
	}

	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 {
		writeError(w, http.StatusBadRequest, "validation", "request id must be a positive integer")
		return
	}

	req, err := h.store.GetRequest(id, n)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "captured request not found")
		return
	}

	writeJSON(w, http.StatusOK, req)
}

type replayBody struct {
	Target string `json:"target"`
}

func (h *Handler) replayRequest(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "validation", "endpoint id must be a positive integer")
		return
	}

	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 {
		writeError(w, http.StatusBadRequest, "validation", "request id must be a positive integer")
		return
	}

	var payload replayBody
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || strings.TrimSpace(payload.Target) == "" {
		writeError(w, http.StatusBadRequest, "validation", "target URL is required")
		return
	}

	parsed, err := url.Parse(payload.Target)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		writeError(w, http.StatusUnprocessableEntity, "unprocessable", "target must be a valid http or https URL")
		return
	}

	captured, err := h.store.GetRequest(id, n)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "captured request not found")
		return
	}

	outReq, err := http.NewRequestWithContext(r.Context(), captured.Method, parsed.String(), bytes.NewReader(captured.RawBody))
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "unprocessable", "cannot construct outbound replay request")
		return
	}

	for _, hdr := range captured.Headers {
		if strings.EqualFold(hdr.Name, "Host") || strings.EqualFold(hdr.Name, "Content-Length") {
			continue
		}
		outReq.Header.Add(hdr.Name, hdr.Value)
	}

	resp, err := h.client.Do(outReq)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "unprocessable", "replay target failed: "+err.Error())
		return
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(resp.Body)
	writeJSON(w, http.StatusOK, map[string]any{
		"replayed_to":     parsed.String(),
		"status_code":     resp.StatusCode,
		"response_body":   string(respBytes),
		"response_base64": respBytes,
	})
}

func (h *Handler) streamRequests(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "validation", "endpoint id must be a positive integer")
		return
	}

	if !h.store.EndpointExists(id) {
		writeError(w, http.StatusNotFound, "not_found", "endpoint not found")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "streaming unsupported")
		return
	}

	// Disable the server's write deadline for this long-lived SSE connection.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	_, _ = fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	ch, unsubscribe := h.broker.Subscribe(id)
	defer unsubscribe()

	for {
		select {
		case <-r.Context().Done():
			return
		case req, open := <-ch:
			if !open {
				return
			}
			data, err := json.Marshal(req)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: request\ndata: %s\n\n", data)
			flusher.Flush()
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": code, "message": message})
}

// StartCleanup runs periodic TTL expiration until ctx is canceled.
func StartCleanup(ctx context.Context, store *Store, interval time.Duration) {
	ticker := time.NewTicker(interval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				store.PurgeExpired()
			}
		}
	}()
}