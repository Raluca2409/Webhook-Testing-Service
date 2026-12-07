package webhook_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"atad-project/internal/webhook"
)

func setupTestServer() *httptest.Server {
	store := webhook.NewStore(webhook.DefaultEndpointTTL)
	broker := webhook.NewBroker()
	h := webhook.NewHandler(store, broker)

	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	mux.HandleFunc("POST /reset", func(w http.ResponseWriter, r *http.Request) {
		broker.Reset()
		store.Reset()
		w.WriteHeader(http.StatusNoContent)
	})
	return httptest.NewServer(mux)
}

func TestEndpointIsolationAndRepeatedHeaders(t *testing.T) {
	srv := setupTestServer()
	defer srv.Close()

	var ep1, ep2 struct {
		ID    int    `json:"id"`
		Token string `json:"token"`
	}
	res1, err := http.Post(srv.URL+"/endpoints", "application/json", nil)
	if err != nil {
		t.Fatalf("create ep1 failed: %v", err)
	}
	defer res1.Body.Close()
	if res1.StatusCode != http.StatusCreated {
		t.Fatalf("create ep1 status: got %d, want %d", res1.StatusCode, http.StatusCreated)
	}
	_ = json.NewDecoder(res1.Body).Decode(&ep1)

	res2, err := http.Post(srv.URL+"/endpoints", "application/json", nil)
	if err != nil {
		t.Fatalf("create ep2 failed: %v", err)
	}
	defer res2.Body.Close()
	if res2.StatusCode != http.StatusCreated {
		t.Fatalf("create ep2 status: got %d, want %d", res2.StatusCode, http.StatusCreated)
	}
	_ = json.NewDecoder(res2.Body).Decode(&ep2)

	// Send PUT with duplicate headers to endpoint 1.
	req, err := http.NewRequest(http.MethodPut, srv.URL+"/hook/"+ep1.Token+"?a=1&b=2", strings.NewReader("not json at all"))
	if err != nil {
		t.Fatalf("build hook request: %v", err)
	}
	req.Header.Add("X-Custom", "first")
	req.Header.Add("X-Custom", "second")
	hookResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("hook capture failed: %v", err)
	}
	defer hookResp.Body.Close()
	if hookResp.StatusCode != http.StatusOK {
		t.Fatalf("hook status: got %d, want %d", hookResp.StatusCode, http.StatusOK)
	}

	// Endpoint 1 sees the captured request and both repeated headers.
	list1, err := http.Get(fmt.Sprintf("%s/endpoints/%d/requests", srv.URL, ep1.ID))
	if err != nil {
		t.Fatalf("get ep1 requests: %v", err)
	}
	defer list1.Body.Close()

	var captured []webhook.CapturedRequest
	if err := json.NewDecoder(list1.Body).Decode(&captured); err != nil {
		t.Fatalf("decode ep1 requests: %v", err)
	}
	if len(captured) != 1 {
		t.Fatalf("expected 1 captured request, got %d", len(captured))
	}
	if captured[0].Method != http.MethodPut || captured[0].Query != "a=1&b=2" || captured[0].Body != "not json at all" {
		t.Errorf("unexpected request capture: %+v", captured[0])
	}

	var customValues []string
	for _, h := range captured[0].Headers {
		if strings.EqualFold(h.Name, "X-Custom") {
			customValues = append(customValues, h.Value)
		}
	}
	if len(customValues) != 2 || customValues[0] != "first" || customValues[1] != "second" {
		t.Errorf("expected repeated X-Custom headers [first second], got %v", customValues)
	}

	// Endpoint 2 must remain completely isolated.
	list2, err := http.Get(fmt.Sprintf("%s/endpoints/%d/requests", srv.URL, ep2.ID))
	if err != nil {
		t.Fatalf("get ep2 requests: %v", err)
	}
	defer list2.Body.Close()

	var ep2Reqs []webhook.CapturedRequest
	if err := json.NewDecoder(list2.Body).Decode(&ep2Reqs); err != nil {
		t.Fatalf("decode ep2 requests: %v", err)
	}
	if len(ep2Reqs) != 0 {
		t.Errorf("expected empty list for endpoint 2, got %d items", len(ep2Reqs))
	}
}

func TestNonUTF8BinaryBodyRoundTrip(t *testing.T) {
	srv := setupTestServer()
	defer srv.Close()

	var ep struct {
		ID    int    `json:"id"`
		Token string `json:"token"`
	}
	res, err := http.Post(srv.URL+"/endpoints", "application/json", nil)
	if err != nil {
		t.Fatalf("create endpoint: %v", err)
	}
	defer res.Body.Close()
	_ = json.NewDecoder(res.Body).Decode(&ep)

	binaryPayload := []byte{0xff, 0xfe, 0x00, 0x80, 0x41, 0x42}
	hookRes, err := http.Post(srv.URL+"/hook/"+ep.Token, "application/octet-stream", bytes.NewReader(binaryPayload))
	if err != nil {
		t.Fatalf("binary hook failed: %v", err)
	}
	defer hookRes.Body.Close()
	if hookRes.StatusCode != http.StatusOK {
		t.Fatalf("binary hook status: got %d, want %d", hookRes.StatusCode, http.StatusOK)
	}

	getRes, err := http.Get(fmt.Sprintf("%s/endpoints/%d/requests/1", srv.URL, ep.ID))
	if err != nil {
		t.Fatalf("get single request: %v", err)
	}
	defer getRes.Body.Close()

	var item webhook.CapturedRequest
	if err := json.NewDecoder(getRes.Body).Decode(&item); err != nil {
		t.Fatalf("decode single request: %v", err)
	}
	if !bytes.Equal(item.RawBody, binaryPayload) {
		t.Errorf("binary payload mangled: got %v, want %v", item.RawBody, binaryPayload)
	}
}

func TestRetentionLimitAndNewestFirst(t *testing.T) {
	srv := setupTestServer()
	defer srv.Close()

	var ep struct {
		ID    int    `json:"id"`
		Token string `json:"token"`
	}
	res, err := http.Post(srv.URL+"/endpoints", "application/json", nil)
	if err != nil {
		t.Fatalf("create endpoint: %v", err)
	}
	defer res.Body.Close()
	_ = json.NewDecoder(res.Body).Decode(&ep)

	for i := 1; i <= 55; i++ {
		r, err := http.Post(srv.URL+"/hook/"+ep.Token, "text/plain", strings.NewReader(fmt.Sprintf("msg-%d", i)))
		if err != nil {
			t.Fatalf("request %d failed: %v", i, err)
		}
		r.Body.Close()
	}

	listRes, err := http.Get(fmt.Sprintf("%s/endpoints/%d/requests", srv.URL, ep.ID))
	if err != nil {
		t.Fatalf("list requests: %v", err)
	}
	defer listRes.Body.Close()

	var items []webhook.CapturedRequest
	if err := json.NewDecoder(listRes.Body).Decode(&items); err != nil {
		t.Fatalf("decode requests: %v", err)
	}

	if len(items) != webhook.MaxRequestsPerEndpoint {
		t.Fatalf("expected %d retained requests, got %d", webhook.MaxRequestsPerEndpoint, len(items))
	}
	if items[0].ID != 55 || items[len(items)-1].ID != 6 {
		t.Errorf("expected newest-first IDs 55..6, got %d..%d", items[0].ID, items[len(items)-1].ID)
	}
}

func TestReplayCapturedRequest(t *testing.T) {
	var receivedBody []byte
	var receivedHeader string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeader = r.Header.Get("X-Replay-Check")
		receivedBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("replayed ok"))
	}))
	defer target.Close()

	srv := setupTestServer()
	defer srv.Close()

	var ep struct {
		ID    int    `json:"id"`
		Token string `json:"token"`
	}
	res, err := http.Post(srv.URL+"/endpoints", "application/json", nil)
	if err != nil {
		t.Fatalf("create endpoint: %v", err)
	}
	defer res.Body.Close()
	_ = json.NewDecoder(res.Body).Decode(&ep)

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/hook/"+ep.Token, strings.NewReader("payload-to-replay"))
	if err != nil {
		t.Fatalf("build hook request: %v", err)
	}
	req.Header.Set("X-Replay-Check", "verified")
	hookRes, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("hook request failed: %v", err)
	}
	defer hookRes.Body.Close()

	replayPayload := fmt.Sprintf(`{"target":%q}`, target.URL)
	repRes, err := http.Post(fmt.Sprintf("%s/endpoints/%d/requests/1/replay", srv.URL, ep.ID), "application/json", strings.NewReader(replayPayload))
	if err != nil {
		t.Fatalf("replay failed: %v", err)
	}
	defer repRes.Body.Close()
	if repRes.StatusCode != http.StatusOK {
		t.Fatalf("replay status: got %d, want %d", repRes.StatusCode, http.StatusOK)
	}

	if receivedHeader != "verified" || string(receivedBody) != "payload-to-replay" {
		t.Errorf("target received header=%q body=%q", receivedHeader, string(receivedBody))
	}
}