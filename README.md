# SOCKS5H Reverse Proxy

[English](README.en.md) | 简体中文

这是一个只支持 SOCKS5H 出站的多端口 LLM API 反代网关。每个本地监听端口绑定到配置中的固定上游域名，并使用指定 SOCKS5H 代理组访问上游，客户端不能指定任意目标 URL。

本项目主要通过 vibe coding 方式开发，并经过本地配置检查和 Go 测试验证。代码和配置仍建议在生产使用前按实际网络、认证和安全策略复核。

## 功能

- Go 实现，Docker 多阶段构建，最终镜像非 root 运行。
- JSON 配置，支持 `${ENV_NAME}` 环境变量占位符。
- 多 route、多端口、固定 target、Host Header 覆盖、TLS SNI 覆盖。
- SOCKS5H 出站，代理端解析 DNS。
- 代理组支持 `weighted_random` 和 `weighted_latency`。
- 启动和定时健康检查，连续失败/成功阈值控制可用状态。
- 支持 SSE/chunked 流式响应，默认不读取完整响应体。
- 支持 WebSocket / OpenAI Realtime API 风格的 HTTP Upgrade 隧道。
- 基础资源保护：全局并发、route 并发、请求体大小、Header 大小。
- `/healthz`、`/readyz`、`/metrics` 运维端点。
- 管理面板账号密码登录，展示 route、代理组和最近 48 小时统计。
- 日志和面板对敏感 Header/query 参数脱敏，默认不记录请求体和响应体。

## 不支持

- 不支持 HTTP/HTTPS 代理，只支持 SOCKS5H。
- 不支持本地 DNS 模式、透明代理、任意 URL 代理。
- 不支持请求重试，避免 POST 重复调用和重复扣费。
- 默认不启用 CORS，不解析 prompt、completion 或 token 成本。

## 快速开始

```bash
export ADMIN_USERNAME=admin
export ADMIN_PASSWORD=change-me
go run ./cmd/server -config config.example.json
```

示例配置使用测试 SOCKS5 地址 `127.0.0.1:1080`。管理面板默认在 `http://localhost:8080/admin`。

如需使用自己的配置，建议复制示例文件后修改：

```bash
cp config.example.json config.json
go run ./cmd/server -config config.json
```

配置检查：

```bash
go run ./cmd/server -config config.example.json -config-check
```

Docker：

```bash
docker compose -f docker-compose.example.yml up --build
```

生产部署可参考更保守的 compose 示例：

```bash
docker build -t socks5h-reverse-proxy:latest .
docker compose -f docker-compose.prod.example.yml up -d
```

生产示例默认将端口绑定到 `127.0.0.1`，并启用 `read_only`、`cap_drop: ALL`、`no-new-privileges`、进程数和内存限制。需要公网访问时，建议放在外层 HTTPS 反向代理之后。

## OpenAI 使用

配置中的 OpenAI route 监听 `9001`，目标是 `https://api.openai.com`。默认示例配置不注入 API key，会透传客户端请求自带的 `Authorization` Header。

```bash
export OPENAI_BASE_URL=http://localhost:9001/v1
curl http://localhost:9001/v1/models \
  -H 'Authorization: Bearer sk-xxx'
```

流式请求：

```bash
curl -N http://localhost:9001/v1/chat/completions \
  -H 'Authorization: Bearer sk-xxx' \
  -H 'Content-Type: application/json' \
  -d '{"model":"gpt-4.1-mini","stream":true,"messages":[{"role":"user","content":"hello"}]}'
```

Realtime / WebSocket 请求可继续指向同一个 OpenAI route，例如路径位于 `/v1/` 下时会被转发到固定上游，并通过所选 SOCKS5H 代理建立 `101 Switching Protocols` 后的双向隧道。服务仍会应用已配置的 route Header 和 method/path 限制。

## 调试出口 IP

每个 route 默认支持调试 Header：

```text
X-SRP-Debug-IP: 1
```

当请求带上该 Header 时，服务不会访问 route 原始上游，而是通过当前 route 选中的 SOCKS5H 代理请求 `https://ipinfo.io/ip`，并返回出口公网 IP 和代理信息：

```bash
curl http://localhost:9001/anything -H 'X-SRP-Debug-IP: 1'
```

返回示例：

```json
{
  "public_ip": "203.0.113.10",
  "proxy": {
    "name": "test-socks-openai",
    "address": "127.0.0.1:1080"
  }
}
```

可在每条 route 中通过 `debug_header` 和 `debug_header_value` 修改触发 Header。

## Gemini 使用

Gemini route 监听 `9002`，目标是 `https://generativelanguage.googleapis.com`。默认示例配置不注入 API key，会透传客户端请求自带的 `x-goog-api-key` Header。将 SDK 的 base URL 或 endpoint 指向 `http://localhost:9002`。

```bash
curl http://localhost:9002/v1beta/models \
  -H 'x-goog-api-key: xxx'
```

## 运维

```bash
curl http://localhost:8080/healthz
curl http://localhost:8080/readyz
curl http://localhost:8080/metrics
```

`/readyz` 要求所有 route listener 已启动，且每个 proxy group 至少有一个可用代理。

## 安全提醒

- 不要把 admin 暴露到公网；生产建议只监听内网地址或放在 HTTPS 反代后。
- 如需由网关统一注入 API key，可在 route.headers 中引用环境变量；日志和面板只显示 configured，不显示明文。
- 默认不记录 LLM 请求体和响应体，避免 prompt、文件内容、工具参数和模型输出进入日志。
- 使用 `allowed_methods` 和 `allowed_path_prefixes` 限制 route 的上游访问边界。

## 文档

更完整的构建、部署和使用说明见 [docs/build_deploy_usage.md](docs/build_deploy_usage.md)。

## 常见问题

- `missing required environment variable`：配置引用了 `${VAR}`，但启动环境没有设置该变量。
- `/readyz` 返回 503：通常是健康检查尚未通过，或 SOCKS5H 代理无法访问健康检查 URL。
- 请求返回 503 `no available proxy`：当前 route 的代理组没有可用代理。
- 请求返回 502/504：SOCKS5 连接、TLS、上游连接或超时失败；查看 JSON line 日志中的 `error_type`。
