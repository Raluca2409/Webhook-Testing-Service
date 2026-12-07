package webhook

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"sort"
	"sync"
	"time"
)

const (
	MaxRequestsPerEndpoint = 50
	DefaultEndpointTTL     = 24 * time.Hour
)

var (
	ErrEndpointNotFound = errors.New("endpoint not found")
	ErrRequestNotFound  = errors.New("request not found")
)

// Header stores a single header name/value pair so repeated headers are preserved.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ResponseConfig defines how /hook/{token} responds to incoming callers.
type ResponseConfig struct {
	Status  int      `json:"status"`
	Headers []Header `json:"headers,omitempty"`
	Body    string   `json:"body"`
}

// CapturedRequest stores every detail of an incoming webhook without normalization.
type CapturedRequest struct {
	ID         int       `json:"id"`
	ReceivedAt time.Time `json:"received_at"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Query      string    `json:"query"`
	Headers    []Header  `json:"headers"`
	RawBody    []byte    `json:"raw_body_base64"`
	Body       string    `json:"body"`
	BodySize   int       `json:"body_size"`
}

// Endpoint represents an isolated disposable webhook receiver.
type Endpoint struct {
	ID        int            `json:"id"`
	Token     string         `json:"token"`
	URL       string         `json:"url"`
	CreatedAt time.Time      `json:"created_at"`
	ExpiresAt time.Time      `json:"expires_at"`
	Response  ResponseConfig `json:"-"`

	nextReqID int
	requests  []CapturedRequest
}

// Store holds all active endpoints and their bounded request histories.
type Store struct {
	mu        sync.RWMutex
	nextID    int
	ttl       time.Duration
	endpoints map[int]*Endpoint
	byToken   map[string]int
}

func NewStore(ttl time.Duration) *Store {
	if ttl <= 0 {
		ttl = DefaultEndpointTTL
	}
	return &Store{
		nextID:    1,
		ttl:       ttl,
		endpoints: make(map[int]*Endpoint),
		byToken:   make(map[string]int),
	}
}

// Reset discards all state and resets ID numbering back to 1.
func (s *Store) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.nextID = 1
	s.endpoints = make(map[int]*Endpoint)
	s.byToken = make(map[string]int)
}

// CreateEndpoint allocates a new endpoint with a 128-bit random token.
func (s *Store) CreateEndpoint(baseURL string, cfg ResponseConfig) (*Endpoint, error) {
	token, err := generateToken()
	if err != nil {
		return nil, err
	}

	if cfg.Status == 0 {
		cfg.Status = http.StatusOK
		cfg.Headers = []Header{{Name: "Content-Type", Value: "application/json"}}
		cfg.Body = `{"received":true}`
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	id := s.nextID
	s.nextID++

	now := time.Now().UTC()
	ep := &Endpoint{
		ID:        id,
		Token:     token,
		URL:       baseURL + "/hook/" + token,
		CreatedAt: now,
		ExpiresAt: now.Add(s.ttl),
		Response:  cfg,
		nextReqID: 1,
		requests:  make([]CapturedRequest, 0, MaxRequestsPerEndpoint),
	}

	s.endpoints[id] = ep
	s.byToken[token] = id
	return ep, nil
}

// Capture records an incoming request for the endpoint matching token, keeping at most K=50.
func (s *Store) Capture(token string, req CapturedRequest) (int, CapturedRequest, ResponseConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	id, ok := s.byToken[token]
	if !ok {
		return 0, CapturedRequest{}, ResponseConfig{}, ErrEndpointNotFound
	}
	ep, ok := s.endpoints[id]
	if !ok || time.Now().UTC().After(ep.ExpiresAt) {
		return 0, CapturedRequest{}, ResponseConfig{}, ErrEndpointNotFound
	}

	req.ID = ep.nextReqID
	ep.nextReqID++
	req.ReceivedAt = time.Now().UTC()
	req.Body = string(req.RawBody)
	req.BodySize = len(req.RawBody)

	if len(ep.requests) >= MaxRequestsPerEndpoint {
		ep.requests = append(ep.requests[1:], req)
	} else {
		ep.requests = append(ep.requests, req)
	}

	return ep.ID, req, ep.Response, nil
}

// EndpointExists reports whether an active endpoint with the given ID exists.
func (s *Store) EndpointExists(id int) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	ep, ok := s.endpoints[id]
	return ok && !time.Now().UTC().After(ep.ExpiresAt)
}

// ListRequests returns captured requests for endpoint id, ordered newest first.
func (s *Store) ListRequests(id int) ([]CapturedRequest, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	ep, ok := s.endpoints[id]
	if !ok || time.Now().UTC().After(ep.ExpiresAt) {
		return nil, ErrEndpointNotFound
	}

	out := make([]CapturedRequest, len(ep.requests))
	for i := range ep.requests {
		out[i] = ep.requests[len(ep.requests)-1-i]
	}
	return out, nil
}

// GetRequest returns a single captured request n belonging to endpoint id.
func (s *Store) GetRequest(id, n int) (CapturedRequest, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	ep, ok := s.endpoints[id]
	if !ok || time.Now().UTC().After(ep.ExpiresAt) {
		return CapturedRequest{}, ErrEndpointNotFound
	}

	for _, r := range ep.requests {
		if r.ID == n {
			return r, nil
		}
	}
	return CapturedRequest{}, ErrRequestNotFound
}

// PurgeExpired removes endpoints past their TTL.
func (s *Store) PurgeExpired() {
	now := time.Now().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	for id, ep := range s.endpoints {
		if now.After(ep.ExpiresAt) {
			delete(s.byToken, ep.Token)
			delete(s.endpoints, id)
		}
	}
}

func generateToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ExtractHeaders flattens an http.Request's headers into an ordered slice, keeping duplicates.
func ExtractHeaders(r *http.Request) []Header {
	var headers []Header
	if r.Host != "" {
		headers = append(headers, Header{Name: "Host", Value: r.Host})
	}

	keys := make([]string, 0, len(r.Header))
	for k := range r.Header {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		for _, v := range r.Header[k] {
			headers = append(headers, Header{Name: k, Value: v})
		}
	}
	if headers == nil {
		return []Header{}
	}
	return headers
}