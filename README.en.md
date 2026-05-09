# SOCKS5H Reverse Proxy

English | [Simplified Chinese](README.md)

A multi-port reverse proxy gateway with SOCKS5H-only outbound access. Each local listening port is bound to a fixed upstream target from the configuration and uses a selected SOCKS5H proxy group. Clients cannot choose arbitrary upstream URLs through paths, query strings, or headers.

This project was mainly developed through vibe coding and has been validated with local configuration checks and Go tests. Review the code and configuration against your own network, authentication, and security requirements before production use.

## Features

- Implemented in Go with a multi-stage Docker build and a non-root runtime image.
- JSON configuration with `${ENV_NAME}` environment variable placeholders.
- Multiple routes and ports, fixed upstream targets, Host header override, and TLS SNI override.
- SOCKS5H outbound access, with DNS resolved by the proxy side.
- Proxy group strategies: `weighted_random` and `weighted_latency`.
- Startup and periodic health checks with consecutive failure/success thresholds.
- SSE and chunked streaming support without buffering full upstream responses by default.
- WebSocket / OpenAI Realtime-style HTTP Upgrade tunneling.
- Basic resource controls: global concurrency, route concurrency, request body size, and header size.
- Operational endpoints: `/healthz`, `/readyz`, and `/metrics`.
- Password-protected admin UI showing routes, proxy groups, and recent 48-hour stats.
- Sensitive header and query redaction in logs and the admin UI. Request and response bodies are not logged by default.

## Not Supported

- HTTP/HTTPS proxy mode is not supported. Only SOCKS5H is supported.
- Local DNS mode, transparent proxying, and arbitrary URL proxying are not supported.
- Request retries are not supported, to avoid duplicated POST calls and duplicated billing.
- CORS is disabled by default. Prompt, completion, and token cost parsing are not implemented.

## Quick Start

```bash
export ADMIN_USERNAME=admin
export ADMIN_PASSWORD=change-me
go run ./cmd/server -config config.example.json
```

The example configuration uses a test SOCKS5 address: `127.0.0.1:1080`. The admin UI is available at `http://localhost:8080/admin` by default.

For your own local configuration, copy the example first:

```bash
cp config.example.json config.json
go run ./cmd/server -config config.json
```

Configuration check:

```bash
go run ./cmd/server -config config.example.json -config-check
```

Docker:

```bash
docker compose -f docker-compose.example.yml up --build
```

For a more conservative production-style example:

```bash
docker build -t socks5h-reverse-proxy:latest .
docker compose -f docker-compose.prod.example.yml up -d
```

The production example binds ports to `127.0.0.1` and enables `read_only`, `cap_drop: ALL`, `no-new-privileges`, process limits, and memory limits. If public access is required, put the service behind an HTTPS reverse proxy with access control.

## OpenAI Usage

The example OpenAI route listens on `9001` and targets `https://api.openai.com`. The default example configuration does not inject an API key. It forwards the client-provided `Authorization` header.

```bash
export OPENAI_BASE_URL=http://localhost:9001/v1
curl http://localhost:9001/v1/models \
  -H 'Authorization: Bearer sk-xxx'
```

Streaming request:

```bash
curl -N http://localhost:9001/v1/chat/completions \
  -H 'Authorization: Bearer sk-xxx' \
  -H 'Content-Type: application/json' \
  -d '{"model":"gpt-4.1-mini","stream":true,"messages":[{"role":"user","content":"hello"}]}'
```

Realtime / WebSocket requests can use the same OpenAI route. For example, paths under `/v1/` are forwarded to the fixed upstream target, and a bidirectional tunnel is established after `101 Switching Protocols`. Configured route headers and method/path restrictions still apply.

## Debug Egress IP

Each route supports a debug header by default:

```text
X-SRP-Debug-IP: 1
```

When a request contains that header, the service does not call the route's original upstream. Instead, it requests `https://ipinfo.io/ip` through the selected SOCKS5H proxy and returns the public egress IP and proxy information:

```bash
curl http://localhost:9001/anything -H 'X-SRP-Debug-IP: 1'
```

Example response:

```json
{
  "public_ip": "203.0.113.10",
  "proxy": {
    "name": "test-socks-openai",
    "address": "127.0.0.1:1080"
  }
}
```

You can customize the trigger header on each route with `debug_header` and `debug_header_value`.

## Gemini Usage

The Gemini route listens on `9002` and targets `https://generativelanguage.googleapis.com`. The default example configuration does not inject an API key. It forwards the client-provided `x-goog-api-key` header. Point your SDK endpoint or base URL to `http://localhost:9002`.

```bash
curl http://localhost:9002/v1beta/models \
  -H 'x-goog-api-key: xxx'
```

## Operations

```bash
curl http://localhost:8080/healthz
curl http://localhost:8080/readyz
curl http://localhost:8080/metrics
```

`/readyz` requires all route listeners to be running and every proxy group to have at least one available proxy.

## Security Notes

- Do not expose the admin UI directly to the public internet. In production, bind it to an internal address or place it behind an HTTPS reverse proxy.
- Public repositories should only commit `config.example.json`. Do not commit local `config.json`, `.env`, or real secrets.
- If you want the gateway to inject API keys, reference environment variables from `route.headers`. Logs and the admin UI only show `configured`, never plaintext values.
- Request and response bodies are not logged by default to avoid storing prompts, files, tool parameters, and model outputs.
- Use `allowed_methods` and `allowed_path_prefixes` to restrict the upstream access boundary of each route.

## Documentation

More complete build, deployment, and usage notes are available in [docs/build_deploy_usage.md](docs/build_deploy_usage.md). That document is currently written in Chinese.

## FAQ

- `missing required environment variable`: the configuration references `${VAR}`, but the process environment does not define it.
- `/readyz` returns 503: usually because health checks have not passed yet, or the SOCKS5H proxy cannot reach the health check URL.
- Request returns 503 `no available proxy`: the route's proxy group has no currently available proxy.
- Request returns 502/504: SOCKS5 connection, TLS, upstream connection, or timeout failure. Check the JSON line logs and `error_type`.
