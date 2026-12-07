package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"atad-project/internal/version"
	"atad-project/internal/webhook"
)

var started = time.Now()

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	for _, a := range os.Args[1:] {
		if a == "--version" || a == "-v" {
			return version.WriteJSON(os.Stdout)
		}
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store := webhook.NewStore(webhook.DefaultEndpointTTL)
	broker := webhook.NewBroker()
	webhook.StartCleanup(ctx, store, time.Minute)

	mux := http.NewServeMux()

	// ---- Common contract routes ---------------------------------------------

	mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = version.WriteJSON(w)
	})

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":         "ok",
			"uptime_seconds": int(time.Since(started).Seconds()),
		})
	})

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, indexHTML, version.Current().App, version.Current().App)
	})

	mux.HandleFunc("POST /reset", func(w http.ResponseWriter, r *http.Request) {
		broker.Reset()
		store.Reset()
		w.WriteHeader(http.StatusNoContent)
	})

	// ---- Project 8 routes ---------------------------------------------------

	whHandler := webhook.NewHandler(store, broker)
	whHandler.RegisterRoutes(mux)

	srv := &http.Server{
		Addr:        ":8080",
		Handler:     mux,
		ReadTimeout: 10 * time.Second,
		IdleTimeout: 60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", srv.Addr, "commit", version.Current().Commit)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

const indexHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>%s</title>
<style>
  body { font-family: system-ui, sans-serif; max-width: 860px; margin: 2rem auto; padding: 0 1rem; line-height: 1.5; }
  button { padding: 0.5rem 1rem; cursor: pointer; }
  pre { background: #f4f4f5; padding: 0.75rem; border-radius: 6px; overflow-x: auto; }
  .card { border: 1px solid #d4d4d8; border-radius: 6px; padding: 0.75rem; margin-top: 0.75rem; }
</style>
</head>
<body>
  <h1>%s</h1>
  <p>Murariu Raluca, group</p>
  <p>Project 8: Webhook Testing Service</p>
  <hr>
  <button id="createBtn">Generate New Webhook URL</button>
  <div id="endpointInfo"></div>
  <h2>Live Incoming Requests (No Refresh Needed)</h2>
  <div id="feed"></div>
<script>
let es = null;
document.getElementById('createBtn').onclick = async () => {
  const res = await fetch('/endpoints', { method: 'POST' });
  const ep = await res.json();
  document.getElementById('endpointInfo').innerHTML =
    '<p><strong>Endpoint ID:</strong> ' + ep.id + '<br><strong>Webhook URL:</strong> <code>' + ep.url + '</code></p>';
  document.getElementById('feed').innerHTML = '';
  if (es) es.close();
  es = new EventSource('/endpoints/' + ep.id + '/stream');
  es.addEventListener('request', (e) => {
    const req = JSON.parse(e.data);
    const div = document.createElement('div');
    div.className = 'card';
    div.innerHTML = '<strong>#' + req.id + ' ' + req.method + ' ' + req.path +
      (req.query ? '?' + req.query : '') + '</strong><pre>' +
      JSON.stringify(req, null, 2) + '</pre>';
    document.getElementById('feed').prepend(div);
  });
};
</script>
</body>
</html>`