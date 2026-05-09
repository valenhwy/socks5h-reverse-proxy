# 构建、部署和使用文档

本文档说明如何构建、部署和使用 SOCKS5H Reverse Proxy。

## 1. 项目定位

本服务是一个只支持 SOCKS5H 出站的多端口 LLM API 反代网关。

核心链路：

```text
本地监听端口 -> 固定上游 target -> SOCKS5H 代理组 -> 上游 API
```

示例：

```text
0.0.0.0:9001 -> https://api.openai.com -> openai_group
0.0.0.0:9002 -> https://generativelanguage.googleapis.com -> gemini_group
```

它不是开放代理。客户端不能通过 path、query 或 header 指定任意上游 host。

## 2. 前置要求

本地构建需要：

```text
Go 1.22+
Docker
Docker Compose
```

运行环境需要：

```text
可用的 SOCKS5H 代理
可访问上游 API 的网络
配置文件 config.json
必要的环境变量
```

当前示例配置使用测试 SOCKS5 地址：

```text
127.0.0.1:1080
```

## 3. 配置文件

示例配置文件：

```text
config.example.json
```

生产建议复制一份独立配置：

```bash
cp config.example.json config.json
```

关键配置段：

```text
server          全局超时、并发、请求体大小、健康检查间隔
admin           管理面板监听和登录配置
health_checks   可复用健康检查策略
proxy_groups    SOCKS5H 代理组
routes          本地监听端口到固定 target 的反代规则
stats           48 小时内存统计
observability   /healthz /readyz /metrics
logging         日志脱敏配置
```

route 示例：

```json
{
  "name": "openai",
  "listen": "0.0.0.0:9001",
  "target": "https://api.openai.com",
  "proxy_group": "openai_group",
  "host_header": "api.openai.com",
  "sni": "api.openai.com",
  "allowed_methods": ["GET", "POST"],
  "allowed_path_prefixes": ["/v1/"],
  "debug_header": "X-SRP-Debug-IP",
  "debug_header_value": "1",
  "timeout_ms": 120000,
  "streaming_idle_timeout_ms": 300000,
  "max_concurrent_requests": 512,
  "streaming": true
}
```

## 4. 环境变量

配置文件支持 `${VAR_NAME}` 占位符。启动时只需要提供配置文件实际引用的环境变量；如果配置没有引用 `${OPENAI_API_KEY}` 或 `${GEMINI_API_KEY}`，则不需要设置它们。

示例：

```bash
export ADMIN_USERNAME=admin
export ADMIN_PASSWORD=change-me
```

常用变量：

```text
CONFIG_PATH       容器内配置文件路径，默认 /app/config.json
ADMIN_USERNAME    管理面板用户名
ADMIN_PASSWORD    管理面板密码
OPENAI_API_KEY    可选，仅在 route.headers 引用 ${OPENAI_API_KEY} 时用于网关注入
GEMINI_API_KEY    可选，仅在 route.headers 引用 ${GEMINI_API_KEY} 时用于网关注入
```

默认示例配置不注入 OpenAI/Gemini API key，会透传客户端请求自带的 `Authorization` 或 `x-goog-api-key` Header。如果希望由网关统一注入 key，可以在对应 route 中添加：

```json
"headers": {
  "Authorization": "Bearer ${OPENAI_API_KEY}"
}
```

或：

```json
"headers": {
  "x-goog-api-key": "${GEMINI_API_KEY}"
}
```

## 5. 配置检查

本地检查：

```bash
go run ./cmd/server -config config.example.json -config-check
```

期望输出：

```text
config ok
```

Docker 内检查：

```bash
docker build -t socks5h-reverse-proxy:latest .

docker run --rm \
  -e ADMIN_USERNAME=admin \
  -e ADMIN_PASSWORD=change-me \
  -v "$PWD/config.example.json:/app/config.json:ro" \
  socks5h-reverse-proxy:latest \
  -config-check
```

## 6. 本地运行

```bash
export ADMIN_USERNAME=admin
export ADMIN_PASSWORD=change-me

go run ./cmd/server -config config.example.json
```

默认端口：

```text
9001  OpenAI route
9002  Gemini route
8080  管理面板和运维端点
```

访问管理面板：

```text
http://localhost:8080/admin
```

## 7. Docker 构建

```bash
docker build -t socks5h-reverse-proxy:latest .
```

镜像特性：

```text
多阶段构建
Alpine runtime
非 root 用户运行
内置 healthcheck
默认 CONFIG_PATH=/app/config.json
```

## 8. Docker Compose 部署

开发或测试部署：

```bash
docker compose -f docker-compose.example.yml up --build
```

后台运行：

```bash
docker compose -f docker-compose.example.yml up -d --build
```

查看日志：

```bash
docker logs -f socks5h-reverse-proxy
```

停止：

```bash
docker compose -f docker-compose.example.yml down
```

## 9. 生产部署示例

生产建议先构建镜像：

```bash
docker build -t socks5h-reverse-proxy:latest .
```

准备环境变量：

```bash
export ADMIN_USERNAME=admin
export ADMIN_PASSWORD='replace-with-strong-password'
```

启动：

```bash
docker compose -f docker-compose.prod.example.yml up -d
```

生产 compose 示例默认：

```text
端口绑定 127.0.0.1
read_only: true
cap_drop: ALL
no-new-privileges: true
pids_limit: 512
mem_limit: 512m
```

如果需要公网访问，建议不要直接暴露管理面板，而是放在外层 HTTPS 反向代理之后，并加访问控制。

## 10. OpenAI 使用

OpenAI route 默认监听：

```text
http://localhost:9001
```

目标上游：

```text
https://api.openai.com
```

默认示例配置不注入 API key，客户端需要按 OpenAI 原有方式发送 `Authorization` Header。使用 curl 时示例：

```bash
curl http://localhost:9001/v1/models \
  -H 'Authorization: Bearer sk-xxx'
```

OpenAI SDK 通常会使用客户端进程中的 `OPENAI_API_KEY` 生成请求 Header；该变量不需要提供给反代服务进程。

如果希望由网关统一注入 key，可以在 OpenAI route 中添加：

```json
"headers": {
  "Authorization": "Bearer ${OPENAI_API_KEY}"
}
```

OpenAI SDK 可设置：

```bash
export OPENAI_BASE_URL=http://localhost:9001/v1
```

流式请求：

```bash
curl -N http://localhost:9001/v1/chat/completions \
  -H 'Authorization: Bearer sk-xxx' \
  -H 'Content-Type: application/json' \
  -d '{"model":"gpt-4.1-mini","stream":true,"messages":[{"role":"user","content":"hello"}]}'
```

## 11. OpenAI Realtime / WebSocket 使用

服务支持 WebSocket HTTP Upgrade。

只要 route 的 `allowed_path_prefixes` 允许对应路径，例如 `/v1/`，WebSocket 请求会通过同一个 OpenAI route 转发到固定上游，并在 `101 Switching Protocols` 后建立双向隧道。

行为：

```text
仍使用 SOCKS5H 代理组
仍覆盖 Host Header
仍设置 TLS SNI
仍应用已配置的 route.headers
仍执行 method/path 限制
不做任意目标代理
```

## 12. Gemini 使用

Gemini route 默认监听：

```text
http://localhost:9002
```

目标上游：

```text
https://generativelanguage.googleapis.com
```

默认示例配置不注入 API key，客户端需要按 Gemini 原有方式发送 `x-goog-api-key` Header 或使用 SDK 自己的认证配置。使用 curl 时示例：

```bash
curl http://localhost:9002/v1beta/models \
  -H 'x-goog-api-key: xxx'
```

如果希望由网关统一注入 key，可以在 Gemini route 中添加：

```json
"headers": {
  "x-goog-api-key": "${GEMINI_API_KEY}"
}
```

如果 SDK 支持自定义 endpoint 或 base URL，将其指向 `http://localhost:9002`。

## 13. 调试出口 IP

每个 route 默认支持调试 Header：

```text
X-SRP-Debug-IP: 1
```

当请求带上该 Header 时，服务不会请求 route 原始上游，而是通过当前 route 选中的 SOCKS5H 代理访问：

```text
https://ipinfo.io/ip
```

请求：

```bash
curl http://localhost:9001/anything -H 'X-SRP-Debug-IP: 1'
```

返回：

```json
{
  "public_ip": "203.0.113.10",
  "proxy": {
    "name": "test-socks-openai",
    "address": "127.0.0.1:1080"
  }
}
```

可在 route 中修改触发 Header：

```json
{
  "debug_header": "X-SRP-Debug-IP",
  "debug_header_value": "1"
}
```

## 14. 运维端点

默认挂在 admin server 上。

存活检查：

```bash
curl http://localhost:8080/healthz
```

就绪检查：

```bash
curl http://localhost:8080/readyz
```

`/readyz` 要求：

```text
route listener 已启动
每个 proxy_group 至少有一个 available proxy
```

Prometheus 文本指标：

```bash
curl http://localhost:8080/metrics
```

指标包括：

```text
route 请求数、成功数、失败数
route status_class
route error_type
proxy available
proxy selected count
proxy request success/failure
health check latency
health check success/failure
```

## 15. 管理面板

访问：

```text
http://localhost:8080/admin
```

页面：

```text
/admin          Overview
/admin/routes   Route 统计
/admin/proxies  Proxy Group 状态
```

登录账号密码来自：

```text
ADMIN_USERNAME
ADMIN_PASSWORD
```

安全属性：

```text
服务端内存 session
HttpOnly cookie
SameSite=Lax
可配置 Secure cookie
登录失败锁定
敏感 Header 只显示 configured
```

## 16. 健康检查策略

每个代理会绑定一个健康检查策略。

优先级：

```text
proxy.health_check
server.default_health_check
```

示例：

```json
{
  "name": "openai_models",
  "url": "https://api.openai.com/v1/models",
  "method": "GET",
  "expected_status": [200, 401],
  "timeout_ms": 5000,
  "fail_threshold": 2,
  "success_threshold": 2
}
```

状态切换：

```text
连续失败达到 fail_threshold 后标记 unavailable
连续成功达到 success_threshold 后标记 available
首次健康检查成功会立即标记 available
```

## 17. 安全建议

生产环境建议：

```text
admin.listen 绑定内网地址或 localhost
管理面板放在 HTTPS 反向代理后
使用强 ADMIN_PASSWORD
不要把 config.json 中的密钥提交到 Git
如果需要网关统一注入 API key，可在 route.headers 中使用环境变量
保留 log_request_body=false
保留 log_response_body=false
使用 allowed_methods 和 allowed_path_prefixes 限制 route 边界
不要启用 pprof 到公网地址
```

Docker 建议：

```text
read_only: true
cap_drop: ALL
security_opt: no-new-privileges:true
按实际流量设置 mem_limit 和 pids_limit
```

## 18. 常见排障

配置环境变量缺失：

```text
missing required environment variable: OPENAI_API_KEY
```

处理：

```bash
export OPENAI_API_KEY=sk-xxx
```

或者从配置文件中删除引用 `${OPENAI_API_KEY}` 的 `route.headers`，改为由客户端请求携带认证 Header。

配置校验失败：

```text
invalid config: routes[0].proxy_group references unknown proxy_group
```

处理：检查配置引用名称是否一致。

`/readyz` 返回 503：

```text
proxy_group openai_group has no available proxy
```

处理：

```text
检查 SOCKS5H 代理地址是否可达
检查健康检查 URL 是否能通过代理访问
查看 /admin/proxies 或 /metrics
```

请求返回 503：

```text
no available proxy in group ...
```

处理：等待健康检查恢复，或检查代理配置。

请求返回 502：

```text
SOCKS 连接失败、上游连接失败或 TLS 失败
```

处理：查看 JSON line 日志中的 `error_type`。

请求返回 504：

```text
上游超时
```

处理：调大 route 的 `timeout_ms` 或检查代理链路。

出口 IP 不符合预期：

```bash
curl http://localhost:9001/anything -H 'X-SRP-Debug-IP: 1'
```

检查返回的 `public_ip` 和 `proxy.name/address`。

## 19. 发布前检查清单

建议发布前执行：

```bash
go test ./...

export ADMIN_USERNAME=admin
export ADMIN_PASSWORD=change-me

go run ./cmd/server -config config.example.json -config-check

docker compose -f docker-compose.example.yml config
docker compose -f docker-compose.prod.example.yml config

docker build -t socks5h-reverse-proxy:latest .

docker run --rm --read-only --cap-drop ALL \
  --security-opt no-new-privileges:true \
  -e ADMIN_USERNAME=admin \
  -e ADMIN_PASSWORD=change-me \
  -v "$PWD/config.example.json:/app/config.json:ro" \
  socks5h-reverse-proxy:latest \
  -config-check
```

## 20. 运行态验收

启动服务后检查：

```bash
curl http://localhost:8080/healthz
curl http://localhost:8080/readyz
curl http://localhost:8080/metrics
```

检查 OpenAI route：

```bash
curl -i http://localhost:9001/v1/models \
  -H 'Authorization: Bearer sk-xxx'
```

如果使用测试 key，上游返回 `401 invalid_api_key` 也说明链路已经到达 OpenAI。

检查出口 IP：

```bash
curl http://localhost:9001/debug -H 'X-SRP-Debug-IP: 1'
```

检查管理面板：

```text
http://localhost:8080/admin
```
