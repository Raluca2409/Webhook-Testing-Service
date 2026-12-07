# Webhook Testing Service

A self-hosted HTTP service that generates disposable webhook URLs on demand without sign-up, captures every incoming request with byte-for-byte fidelity, streams arrivals to an open browser tab in real time, and replays captured requests to a target URL.

- **Student:** Murariu Raluca, group []
- **Project:** 8 — Webhook Testing Service
- **Language:** Go

## What it does

Testing webhook integrations from payment providers, git hosts, or external APIs normally requires deploying a public endpoint before you have working application code. This service solves that problem by issuing isolated, unguessable `/hook/{token}` URLs that accept any HTTP method and record the exact incoming method, path, raw query string, all headers (including duplicates), and raw body bytes without reformatting or assuming valid UTF-8.

Captured requests are retained per endpoint (up to the most recent $K = 50$ requests) and pushed immediately to open viewers over Server-Sent Events (SSE). Each endpoint's traffic is isolated behind its own token and identifier, and any captured request can be replayed to a user-supplied URL.

## How to run it

Run the published container image on port `8080`:

```bash
docker run --rm -p 8080:8080 ghcr.io/raluca2409/webhook-testing-service:latest
```
