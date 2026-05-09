# SOCKS5H 多端口 API 反代服务实现计划

## 1. 项目目标

实现一个使用 Go 编写、可 Docker 部署的多端口 API 反代服务。

服务的核心能力是：

```text
本地监听端口 -> 固定目标域名 -> 指定 SOCKS5H 代理组 -> 上游 API
```

典型用途：

```text
0.0.0.0:9001 -> https://api.openai.com -> openai_proxy_group
0.0.0.0:9002 -> https://generativelanguage.googleapis.com -> gemini_proxy_group
```

本服务只做固定目标反代，不做任意 URL 代理，避免变成开放代理。

---

## 2. 明确范围

### 2.1 必须支持

- Go 实现。
- Docker 部署。
- JSON 配置文件。
- 支持环境变量占位符，例如 `${OPENAI_API_KEY}`。
- 多个 route，每个 route 监听一个独立端口。
- 每个 route 固定一个上游 target。
- 每个 route 可指定一个 SOCKS5H 代理组。
- 只支持 SOCKS5H 出站代理。
- 支持代理组内多个代理。
- 每个代理支持权重。
- 支持可复用的健康检查策略。
- 支持全局默认健康检查策略。
- 支持每个代理单独指定健康检查策略。
- 启动时检测代理可用性和延迟。
- 定时检测代理可用性和延迟，默认每 300 秒。
- 连续 2 次健康检查失败后标记代理不可用。
- 连续 2 次健康检查成功后标记代理恢复可用。
- 支持 `weighted_latency` 和 `weighted_random` 两种代理选择策略。
- 支持流式响应，包括 SSE 和 chunked response。
- 支持 Host Header 覆盖。
- 支持 TLS SNI 覆盖。
- 支持额外 Header 注入，例如 API key。
- 支持请求级超时配置。
- 不支持请求重试。
- 提供监控面板。
- 监控面板支持账号密码登录，账号密码通过配置或环境变量传入。
- 面板显示代理组状态、反代列表、统计图表。
- 保存最近 48 小时统计数据。
- 统计粒度为每小时一个 bucket。
- 日志和面板必须对敏感 Header 脱敏。
- 支持基础资源限制，避免请求体、Header 或并发请求无限增长。
- 提供 `/healthz`、`/readyz` 和 `/metrics` 运维端点。
- Docker 镜像默认使用非 root 用户运行。

### 2.2 明确不支持

- 不支持 HTTP 代理。
- 不支持 HTTPS 代理。
- 不支持 `socks5` 本地 DNS 模式。
- 不支持请求重试。
- 不支持任意目标 URL 代理。
- 不支持透明代理。

---

## 3. 核心设计原则

### 3.1 只支持 SOCKS5H

SOCKS5H 的语义是：

```text
反代服务不解析目标域名。
反代服务把目标域名原样交给 SOCKS5 代理。
由 SOCKS5 代理端解析 DNS 并连接目标服务器。
```

因此本服务不需要实现自定义 DNS 模块。

### 3.2 固定目标反代

每个 route 只能转发到配置中的固定 target。

例如：

```json
{
  "name": "openai",
  "listen": "0.0.0.0:9001",
  "target": "https://api.openai.com"
}
```

客户端请求：

```text
http://localhost:9001/v1/chat/completions
```

应被转发到：

```text
https://api.openai.com/v1/chat/completions
```

客户端不能通过 query/path/header 指定任意上游 URL。

### 3.3 不做请求重试

任何请求失败后直接返回错误，不自动换代理重试。

原因：OpenAI / Gemini 等 API 多数是 POST 请求，自动重试可能造成重复调用、重复扣费或重复生成。

### 3.4 必须支持流式响应

OpenAI 和 Gemini 都可能使用 SSE 或 chunked response。

反代实现不能缓存完整响应后再返回，必须边读边写、及时 flush。

---

## 4. 推荐项目结构

```text
/cmd/server
/internal/config
/internal/reverseproxy
/internal/socks
/internal/proxygroup
/internal/health
/internal/stats
/internal/admin
/internal/logging
/internal/util
/web
Dockerfile
docker-compose.example.yml
config.example.json
README.md
```

### 4.1 模块职责

| 模块 | 职责 |
|---|---|
| `cmd/server` | 程序入口，加载配置，启动 route server、健康检查、管理面板 |
| `config` | JSON 配置加载、环境变量替换、配置校验 |
| `reverseproxy` | 多端口反代、Host/SNI/Header 处理、流式转发 |
| `socks` | SOCKS5H dialer 封装 |
| `proxygroup` | 代理组、代理选择策略、状态管理 |
| `health` | 代理健康检查、延迟测试、状态切换 |
| `stats` | 48 小时滚动统计 |
| `admin` | 管理面板和 JSON API |
| `logging` | 结构化日志、敏感字段脱敏 |
| `util` | 通用工具函数 |
| `web` | 静态面板资源，可嵌入到 Go binary |

---

## 5. 配置文件设计

### 5.1 完整配置示例

```json
{
  "server": {
    "health_check_interval_seconds": 300,
    "default_health_check": "google_204",
    "shutdown_timeout_seconds": 10,
    "read_header_timeout_seconds": 10,
    "idle_timeout_seconds": 120,
    "max_header_bytes": 1048576,
    "max_request_body_bytes": 104857600,
    "max_concurrent_requests": 1024
  },
  "admin": {
    "enabled": true,
    "listen": "0.0.0.0:8080",
    "username": "${ADMIN_USERNAME}",
    "password": "${ADMIN_PASSWORD}",
    "session_cookie_secure": false,
    "login_max_failures": 5,
    "login_lockout_seconds": 300
  },
  "health_checks": [
    {
      "name": "google_204",
      "url": "https://www.google.com/generate_204",
      "method": "GET",
      "expected_status": [204, 200],
      "timeout_ms": 5000,
      "fail_threshold": 2,
      "success_threshold": 2
    },
    {
      "name": "openai_models",
      "url": "https://api.openai.com/v1/models",
      "method": "GET",
      "expected_status": [200, 401],
      "timeout_ms": 5000,
      "fail_threshold": 2,
      "success_threshold": 2
    },
    {
      "name": "gemini_discovery",
      "url": "https://generativelanguage.googleapis.com/$discovery/rest?version=v1beta",
      "method": "GET",
      "expected_status": [200, 403],
      "timeout_ms": 5000,
      "fail_threshold": 2,
      "success_threshold": 2
    }
  ],
  "proxy_groups": [
    {
      "name": "openai_group",
      "strategy": "weighted_latency",
      "proxies": [
        {
          "name": "hk-openai-1",
          "address": "127.0.0.1:1080",
          "username": "",
          "password": "",
          "weight": 10,
          "health_check": "openai_models"
        },
        {
          "name": "jp-openai-1",
          "address": "127.0.0.1:1081",
          "weight": 5
        }
      ]
    },
    {
      "name": "gemini_group",
      "strategy": "weighted_latency",
      "proxies": [
        {
          "name": "hk-gemini-1",
          "address": "127.0.0.1:1082",
          "weight": 10,
          "health_check": "gemini_discovery"
        }
      ]
    }
  ],
  "routes": [
    {
      "name": "openai",
      "listen": "0.0.0.0:9001",
      "target": "https://api.openai.com",
      "proxy_group": "openai_group",
      "host_header": "api.openai.com",
      "sni": "api.openai.com",
      "allowed_methods": ["GET", "POST"],
      "allowed_path_prefixes": ["/v1/"],
      "headers": {
        "Authorization": "Bearer ${OPENAI_API_KEY}"
      },
      "header_mode": "override",
      "timeout_ms": 120000,
      "streaming_idle_timeout_ms": 300000,
      "max_concurrent_requests": 512,
      "streaming": true
    },
    {
      "name": "gemini",
      "listen": "0.0.0.0:9002",
      "target": "https://generativelanguage.googleapis.com",
      "proxy_group": "gemini_group",
      "host_header": "generativelanguage.googleapis.com",
      "sni": "generativelanguage.googleapis.com",
      "allowed_methods": ["GET", "POST"],
      "allowed_path_prefixes": ["/v1beta/"],
      "headers": {
        "x-goog-api-key": "${GEMINI_API_KEY}"
      },
      "header_mode": "override",
      "timeout_ms": 120000,
      "streaming_idle_timeout_ms": 300000,
      "max_concurrent_requests": 512,
      "streaming": true
    }
  ],
  "stats": {
    "enabled": true,
    "retention_hours": 48,
    "bucket_minutes": 60
  },
  "observability": {
    "healthz_enabled": true,
    "readyz_enabled": true,
    "metrics_enabled": true,
    "pprof_enabled": false
  },
  "logging": {
    "level": "info",
    "redact_headers": [
      "Authorization",
      "Proxy-Authorization",
      "x-api-key",
      "x-goog-api-key",
      "Cookie",
      "Set-Cookie",
      "OpenAI-Organization",
      "OpenAI-Project"
    ],
    "redact_query_params": [
      "key",
      "api_key",
      "access_token"
    ],
    "log_request_body": false,
    "log_response_body": false
  }
}
```

---

## 6. 配置字段说明

### 6.1 `server`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---:|---|
| `health_check_interval_seconds` | int | `300` | 代理健康检查间隔 |
| `default_health_check` | string | 必填 | 全局默认健康检查策略名称 |
| `shutdown_timeout_seconds` | int | `10` | 优雅关闭等待时间 |
| `read_header_timeout_seconds` | int | `10` | HTTP server 读取请求 Header 超时 |
| `idle_timeout_seconds` | int | `120` | HTTP keep-alive 空闲连接超时 |
| `max_header_bytes` | int | `1048576` | 单个请求 Header 最大字节数 |
| `max_request_body_bytes` | int | `104857600` | 单个请求 body 最大字节数 |
| `max_concurrent_requests` | int | `1024` | 全局最大并发请求数，`0` 表示不限制 |

### 6.2 `admin`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---:|---|
| `enabled` | bool | `true` | 是否启用管理面板 |
| `listen` | string | `127.0.0.1:8080` | 管理面板监听地址 |
| `username` | string | 无 | 登录用户名 |
| `password` | string | 无 | 登录密码 |
| `session_cookie_secure` | bool | `false` | 是否给 session cookie 设置 Secure；如果面板位于 HTTPS 反代后应设为 `true` |
| `login_max_failures` | int | `5` | 同一来源连续登录失败次数上限 |
| `login_lockout_seconds` | int | `300` | 超过失败上限后的锁定时间 |

### 6.3 `health_checks`

`health_checks` 是可复用的健康检查策略列表。每个代理可以通过名称引用其中一个策略；如果代理没有单独配置，则使用 `server.default_health_check`。

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---:|---|
| `name` | string | 必填 | 健康检查策略名称，全局唯一 |
| `url` | string | 必填 | 健康检查 URL |
| `method` | string | `GET` | 健康检查方法 |
| `expected_status` | array<int> | `[200, 204]` | 认为成功的 HTTP 状态码 |
| `timeout_ms` | int | `5000` | 健康检查超时 |
| `fail_threshold` | int | `2` | 连续失败多少次标记不可用 |
| `success_threshold` | int | `2` | 连续成功多少次标记恢复 |

健康检查必须通过对应 SOCKS5H 代理访问 URL。`fail_threshold` 和 `success_threshold` 属于健康检查策略，代理绑定到某个策略后，同时使用该策略的探测目标、超时、成功状态码和状态切换阈值。

策略引用优先级：

```text
proxy.health_check
-> server.default_health_check
```

也就是说，代理没有显式设置 `health_check` 时，统一使用全局默认策略；代理设置了 `health_check` 时，只覆盖该代理自身。

### 6.4 `proxy_groups`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---:|---|
| `name` | string | 必填 | 代理组名称 |
| `strategy` | string | `weighted_random` | 代理选择策略 |
| `proxies` | array | 必填 | 代理列表 |

支持的 `strategy`：

```text
weighted_latency
weighted_random
```

### 6.5 `proxies`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---:|---|
| `name` | string | 必填 | 代理名称 |
| `address` | string | 必填 | SOCKS5 代理地址，例如 `127.0.0.1:1080` |
| `username` | string | 空 | SOCKS5 用户名 |
| `password` | string | 空 | SOCKS5 密码 |
| `weight` | int | `1` | 权重，必须大于 0 |
| `health_check` | string | 全局默认策略 | 当前代理使用的健康检查策略名称 |

注意：配置中不需要 `type` 字段，因为本项目只支持 SOCKS5H。

### 6.6 `routes`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---:|---|
| `name` | string | 必填 | route 名称 |
| `listen` | string | 必填 | 监听地址，例如 `0.0.0.0:9001` |
| `target` | string | 必填 | 固定上游地址，例如 `https://api.openai.com` |
| `proxy_group` | string | 必填 | 使用的代理组 |
| `host_header` | string | target hostname | 覆盖 HTTP Host |
| `sni` | string | host_header 或 target hostname | 覆盖 TLS SNI |
| `allowed_methods` | array<string> | 空 | 允许的 HTTP 方法列表，空表示不限制 |
| `allowed_path_prefixes` | array<string> | 空 | 允许的请求 path 前缀，空表示不限制 |
| `headers` | map<string,string> | 空 | 额外注入的 Header |
| `header_mode` | string | `override` | Header 注入模式 |
| `timeout_ms` | int | `120000` | 请求超时 |
| `streaming_idle_timeout_ms` | int | `300000` | 流式响应空闲超时，超过该时间没有收到上游数据则取消 |
| `max_concurrent_requests` | int | `0` | 当前 route 最大并发请求数，`0` 表示只使用全局限制 |
| `streaming` | bool | `true` | 是否启用流式转发 |

第一版只需要支持：

```text
header_mode = override
```

行为：配置中的 header 覆盖客户端传入的同名 header。

LLM 流式请求可能持续数分钟。`timeout_ms` 可用于非流式请求或等待上游首包的总体保护；流式响应开始后，应主要使用 `streaming_idle_timeout_ms` 判断上游是否长时间无数据。

### 6.7 `stats`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---:|---|
| `enabled` | bool | `true` | 是否开启统计 |
| `retention_hours` | int | `48` | 保留小时数 |
| `bucket_minutes` | int | `60` | 统计桶粒度 |

第一版固定支持 48 小时、每小时一个 bucket 即可。

### 6.8 `logging`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---:|---|
| `level` | string | `info` | 日志级别 |
| `redact_headers` | array<string> | 见示例 | 需要脱敏的 Header |
| `redact_query_params` | array<string> | `["key","api_key","access_token"]` | 需要脱敏的 query 参数 |
| `log_request_body` | bool | `false` | 是否记录请求 body，LLM 场景默认必须关闭 |
| `log_response_body` | bool | `false` | 是否记录响应 body，LLM 场景默认必须关闭 |

### 6.9 `observability`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---:|---|
| `healthz_enabled` | bool | `true` | 是否启用 `/healthz` 存活检查 |
| `readyz_enabled` | bool | `true` | 是否启用 `/readyz` 就绪检查 |
| `metrics_enabled` | bool | `true` | 是否启用 `/metrics` Prometheus 文本指标 |
| `pprof_enabled` | bool | `false` | 是否启用 pprof，默认关闭 |

第一版可以把这些端点挂在 admin server 上。`/healthz` 只表示进程存活；`/readyz` 应至少要求配置已加载、route listener 已启动，并且每个 proxy_group 至少有一个可用代理。

---

## 7. 配置校验规则

启动时必须执行严格校验。校验失败时打印明确错误并退出。

必须校验：

```text
proxy_groups 至少有 1 个
每个 proxy_group.name 不能为空且不能重复
每个 proxy_group 至少有 1 个 proxy
health_checks 至少有 1 个
每个 health_check.name 不能为空且不能重复
server.default_health_check 必须存在于 health_checks
proxy.name 在同一个组内不能重复
proxy.address 必须是 host:port 格式
proxy.weight 必须大于 0
proxy.health_check 如果填写，必须存在于 health_checks
strategy 只能是 weighted_latency 或 weighted_random
每个 health_check.url 必须是合法 http/https URL
每个 health_check.method 第一版只支持 GET 或 HEAD
每个 health_check.expected_status 必须至少包含 1 个合法 HTTP 状态码
每个 health_check.timeout_ms 必须大于 0
每个 health_check.fail_threshold 必须大于 0
每个 health_check.success_threshold 必须大于 0
routes 至少有 1 个
route.name 不能为空且不能重复
route.listen 不能为空且不能重复
route.target 必须是合法 URL
route.target scheme 只允许 http 或 https
route.proxy_group 必须存在
route.host_header 如果填写，必须是合法 Host
route.sni 如果填写，必须是合法 hostname
route.allowed_methods 如果填写，只能包含合法 HTTP 方法
route.allowed_path_prefixes 如果填写，每项必须以 / 开头
route.headers 的 key 必须是合法 HTTP Header 名称
route.timeout_ms 必须大于 0
route.streaming_idle_timeout_ms 必须大于 0
route.max_concurrent_requests 不能小于 0
admin.enabled=true 时 username/password 不能为空
health_check_interval_seconds 不能小于 30
read_header_timeout_seconds 必须大于 0
idle_timeout_seconds 必须大于 0
max_header_bytes 必须大于 0
max_request_body_bytes 必须大于 0
max_concurrent_requests 不能小于 0
login_max_failures 必须大于 0
login_lockout_seconds 必须大于 0
stats.retention_hours 第一版应固定或校验为 48
stats.bucket_minutes 第一版应固定或校验为 60
pprof_enabled=true 时，admin.listen 不应绑定公网地址
logging.redact_query_params 中的名称不能为空
生产默认配置中 log_request_body 和 log_response_body 应为 false
```

配置错误信息应尽量包含精确路径，例如：

```text
invalid config: proxy_groups[0].proxies[1].health_check references unknown health_check "foo"
```

---

## 8. 环境变量替换

配置加载时需要支持 `${VAR_NAME}` 格式替换。

例如：

```json
{
  "Authorization": "Bearer ${OPENAI_API_KEY}"
}
```

启动时从环境变量读取：

```bash
OPENAI_API_KEY=sk-xxx
```

替换后实际 Header 为：

```text
Authorization: Bearer sk-xxx
```

如果环境变量不存在，建议启动失败，而不是替换为空。

错误示例：

```text
missing required environment variable: OPENAI_API_KEY
```

---

## 9. 反代请求处理流程

每个 route 启动一个 HTTP server 或在同一个程序中启动多个 listener。

单次请求流程：

```text
1. 客户端请求进入 route listener
2. 根据 listener 找到 route 配置
3. 拼接上游 URL：route.target + 原始 path + 原始 query
4. 复制客户端请求 method/body/header
5. 移除 hop-by-hop header
6. 注入或覆盖配置中的 route.headers
7. 设置 HTTP Host：route.host_header 或 target host
8. 设置 TLS SNI：route.sni 或 route.host_header 或 target host
9. 从 route.proxy_group 选择一个 available 代理
10. 使用 SOCKS5H 通过代理连接 target hostname:port
11. 发起上游请求
12. 将上游响应 header/status/body 返回给客户端
13. 如果是流式响应，必须边读边写并 flush
14. 记录 route、proxy、统计信息
```

进入反代逻辑前需要先做基础资源保护：

```text
1. 如果全局并发达到 max_concurrent_requests，返回 503
2. 如果 route 并发达到 route.max_concurrent_requests，返回 503
3. 如果 method 不在 route.allowed_methods 中，返回 405
4. 如果 path 不匹配 route.allowed_path_prefixes，返回 404
5. 如果请求 body 超过 max_request_body_bytes，返回 413
6. Header 大小由 http.Server.MaxHeaderBytes 限制
```

---

## 10. URL 拼接规则

假设：

```json
{
  "target": "https://api.openai.com"
}
```

客户端请求：

```text
POST /v1/chat/completions?debug=1
```

上游请求应为：

```text
POST https://api.openai.com/v1/chat/completions?debug=1
```

如果 target 包含 path：

```json
{
  "target": "https://example.com/base"
}
```

客户端请求：

```text
GET /v1/test
```

则上游请求为：

```text
https://example.com/base/v1/test
```

需要避免重复或丢失 `/`。

---

## 11. Host 和 SNI 规则

### 11.1 Host Header

优先级：

```text
route.host_header
-> target hostname
```

如果配置：

```json
{
  "target": "https://api.openai.com",
  "host_header": "api.openai.com"
}
```

则上游请求 Host 为：

```text
api.openai.com
```

### 11.2 TLS SNI

优先级：

```text
route.sni
-> route.host_header
-> target hostname
```

SNI 用于 TLS 握手中的 `ServerName`。

### 11.3 target 使用 IP 的场景

如果：

```json
{
  "target": "https://1.2.3.4",
  "host_header": "api.example.com",
  "sni": "api.example.com"
}
```

则：

```text
TCP 连接：1.2.3.4:443
TLS SNI：api.example.com
HTTP Host：api.example.com
```

注意：由于本项目只支持 SOCKS5H，如果 target 是域名，则域名由代理端解析；如果 target 是 IP，则直接让代理连接该 IP。

---

## 12. Header 注入规则

第一版只实现 `override` 模式。

规则：

```text
先复制客户端请求 Header
再写入 route.headers
如果同名 Header 已存在，route.headers 覆盖客户端 Header
```

示例：

```json
{
  "headers": {
    "Authorization": "Bearer ${OPENAI_API_KEY}",
    "OpenAI-Beta": "assistants=v2"
  },
  "header_mode": "override"
}
```

注意：

- 不要在日志中输出明文 Authorization。
- 不要在面板中显示明文 Authorization。
- Header key 应使用标准 canonical 处理，但匹配时需要大小写不敏感。

### 12.1 Hop-by-hop Header

反代转发请求和响应时必须移除 hop-by-hop header，避免连接级语义错误透传到上游或客户端。

至少移除：

```text
Connection
Proxy-Connection
Keep-Alive
TE
Trailer
Transfer-Encoding
Upgrade
```

如果 `Connection` Header 中声明了额外 header 名称，也要一并移除。

### 12.2 Forwarded Header

第一版默认不新增 `X-Forwarded-For`、`X-Forwarded-Host`、`X-Forwarded-Proto` 和 `Via`，避免泄露内网信息或客户端地址。后续如果需要，可通过显式配置开启。

---

## 13. SOCKS5H 实现要求

需要确保目标域名由 SOCKS5 代理端解析，而不是 Go 程序本地解析。

实现建议：

- 可以使用 `golang.org/x/net/proxy`。
- Dial 时传入 `targetHost:targetPort`，其中 `targetHost` 是域名，不应提前解析成 IP。
- 对 HTTPS 请求，需要自定义 `http.Transport.DialContext`。
- TLS 配置中设置 `ServerName` 为 route.sni。
- 每个 proxy 应拥有独立的 `http.Transport` / dialer 连接池，避免不同 SOCKS5H 代理之间复用连接。
- `Transport` 需要设置合理的连接池和超时参数，例如 `MaxIdleConns`、`MaxIdleConnsPerHost`、`MaxConnsPerHost`、`IdleConnTimeout`、`TLSHandshakeTimeout`、`ResponseHeaderTimeout`。

伪代码：

```go
func dialViaSocks5H(ctx context.Context, socksAddr string, auth *proxy.Auth, targetAddr string) (net.Conn, error) {
    dialer, err := proxy.SOCKS5("tcp", socksAddr, auth, proxy.Direct)
    if err != nil {
        return nil, err
    }

    ctxDialer, ok := dialer.(proxy.ContextDialer)
    if ok {
        return ctxDialer.DialContext(ctx, "tcp", targetAddr)
    }

    type result struct {
        conn net.Conn
        err  error
    }
    ch := make(chan result, 1)
    go func() {
        conn, err := dialer.Dial("tcp", targetAddr)
        ch <- result{conn: conn, err: err}
    }()

    select {
    case <-ctx.Done():
        return nil, ctx.Err()
    case r := <-ch:
        return r.conn, r.err
    }
}
```

如果使用的库不支持 ContextDialer，需要自行处理超时和 goroutine 泄露风险。

---

## 14. 代理组状态模型

每个代理运行时状态建议包含：

```go
type ProxyRuntimeState struct {
    Name                    string
    Address                 string
    Weight                  int
    HealthCheckName         string
    HealthCheckURL          string
    FailThreshold           int
    SuccessThreshold        int
    Available               bool
    LastLatencyMs           int64
    LastError               string
    LastCheckedAt           time.Time
    ConsecutiveFailures     int
    ConsecutiveSuccesses    int
    SelectedCount           uint64
    RequestSuccessCount     uint64
    RequestFailureCount     uint64
}
```

状态切换规则：

```text
健康检查成功：
  ConsecutiveSuccesses++
  ConsecutiveFailures = 0
  如果 ConsecutiveSuccesses >= resolved_health_check.success_threshold，则 Available = true

健康检查失败：
  ConsecutiveFailures++
  ConsecutiveSuccesses = 0
  如果 ConsecutiveFailures >= resolved_health_check.fail_threshold，则 Available = false
```

启动时代理初始状态可以是 `unknown`，但对外展示时可以显示为：

```text
checking
available
unavailable
```

启动时应立即执行一次健康检查。

---

## 15. 代理选择策略

### 15.1 只从可用代理中选择

选择代理时，只能选择 `Available = true` 的代理。

如果代理组没有可用代理，则 route 返回：

```text
503 Service Unavailable
```

响应 body 可为：

```json
{
  "error": "no available proxy in group openai_group"
}
```

### 15.2 weighted_random

按权重随机。

例如：

```text
proxy A weight = 10
proxy B weight = 5
```

A 被选中的概率约为 B 的 2 倍。

### 15.3 weighted_latency

结合权重和健康检查延迟。

建议简单评分：

```text
score = weight / max(latency_ms, 1)
```

然后按 score 做加权随机，而不是永远选 score 最高的代理。

这样可以避免所有请求集中到单个代理。

如果某个代理还没有 latency，可以给一个默认 latency，例如 1000ms。

---

## 16. 健康检查实现

健康检查必须经过被检测的 SOCKS5H 代理发起。

调度要求：

- 启动时应立即执行一次健康检查，但不能无限阻塞服务启动。
- 定时健康检查应加入少量 jitter，避免所有代理在同一秒同时探测。
- 健康检查并发需要有限制，第一版可以使用固定 worker 数或 semaphore。
- 最近错误应记录错误类型，例如 `socks_error`、`tls_error`、`timeout`、`unexpected_status`。

每个代理运行时需要先解析出最终健康检查策略：

```text
如果 proxy.health_check 非空：
  使用 proxy.health_check 指向的 health_checks 策略
否则：
  使用 server.default_health_check 指向的 health_checks 策略
```

流程：

```text
1. 对每个 proxy 建立经过 SOCKS5H 的 HTTP client
2. 解析该 proxy 使用的 health_check 策略
3. 请求 resolved_health_check.url
4. 设置超时 resolved_health_check.timeout_ms
5. 判断响应状态码是否在 resolved_health_check.expected_status 中
6. 记录延迟
7. 按 resolved_health_check.fail_threshold / success_threshold 更新代理状态
```

建议健康检查不读取大 body，最多读取很小一部分后关闭。

默认健康检查策略可以使用：

```text
https://www.google.com/generate_204
```

注意：如果用户的代理主要用于某些特定 API，应通过 `proxies[].health_check` 让该代理绑定到更贴近实际用途的健康检查策略。

---

## 17. 流式响应实现要求

必须支持：

```text
Content-Type: text/event-stream
Transfer-Encoding: chunked
长时间持续响应
边读边写
客户端断开后取消上游请求
```

实现要点：

- 不要使用 `io.ReadAll(resp.Body)`。
- 使用 `io.CopyBuffer` 或循环读取 body。
- 如果 `ResponseWriter` 支持 `http.Flusher`，每次写入后 flush。
- 使用请求的 context，当客户端断开时取消上游请求。
- 对流式响应使用 `streaming_idle_timeout_ms` 判断上游是否长时间无数据，不要用过短的总超时杀死正常长回答。
- 不要强制设置 `Content-Length`。
- 不要对流式响应做 gzip 解压再压缩。
- 不要解析或改写 SSE event 内容，包括 `data: [DONE]`。

推荐逻辑：

```go
func streamResponse(w http.ResponseWriter, resp *http.Response) error {
    copyHeaders(w.Header(), resp.Header)
    w.WriteHeader(resp.StatusCode)

    flusher, _ := w.(http.Flusher)
    buf := make([]byte, 32*1024)

    for {
        n, readErr := resp.Body.Read(buf)
        if n > 0 {
            if _, writeErr := w.Write(buf[:n]); writeErr != nil {
                return writeErr
            }
            if flusher != nil {
                flusher.Flush()
            }
        }
        if readErr != nil {
            if readErr == io.EOF {
                return nil
            }
            return readErr
        }
    }
}
```

---

## 18. 错误处理规则

由于不支持重试，错误直接返回。

建议映射：

| 错误类型 | HTTP 状态码 |
|---|---:|
| 没有可用代理 | `503` |
| SOCKS 连接失败 | `502` |
| 上游连接失败 | `502` |
| TLS 握手失败 | `502` |
| 上游超时 | `504` |
| 配置错误 | 启动失败，不在运行期返回 |
| 上游返回 4xx / 5xx | 原样返回 |

注意：上游返回 401、403、429、500 等状态码时，反代应原样转发，不应视为代理连接失败。

客户端错误响应不要暴露代理地址、代理用户名、代理密码、注入 Header 值或上游连接细节。详细错误只写入已脱敏的结构化日志；返回给客户端的 body 使用稳定、简短的错误码即可。

---

## 19. LLM API 生产注意事项

本服务主要用于 OpenAI / Gemini 等 LLM API 反代，因此默认行为应偏向“透明转发 + 隐私保护”。

### 19.1 上游兼容性

- 不解析、不改写请求 JSON body，避免破坏不同模型、版本或供应商的私有字段。
- 不解析、不改写响应 JSON 或 SSE 内容。
- 保留上游状态码和响应 header，特别是 `Retry-After`、`x-ratelimit-*`、`x-request-id`、`openai-*`、`x-goog-*` 等排障和限流相关 header。
- 上游返回 401、403、404、429、500、503 时原样透传，不把它们当成代理失败。
- 保留客户端传入的 `Idempotency-Key` 等请求 header，不做自动重试。

### 19.2 上游访问边界

虽然本服务不会让客户端指定任意 target host，但带 API key 的 route 仍然不应默认变成上游整个域名的通行证。生产配置建议为每个 LLM route 设置：

```text
allowed_methods
allowed_path_prefixes
```

例如 OpenAI route 可以先限制到 `/v1/`，Gemini route 可以先限制到 `/v1beta/`。如果后续要支持文件上传、batch、responses、embeddings 等新 API，只需要扩展 path 前缀或保持 `/v1/` 级别的粗粒度允许。

### 19.3 隐私和数据最小化

- 默认不记录请求 body，因为其中可能包含 prompt、文件内容、工具参数或用户隐私数据。
- 默认不记录响应 body，因为其中可能包含模型输出、推理结果或敏感业务数据。
- 默认不按 model、user、prompt 内容做统计，避免为了观测性去解析 LLM 请求体。
- query 参数中的 `key`、`api_key`、`access_token` 等必须脱敏；Gemini API key 可能出现在 query 中。
- 管理面板只显示 Header 是否 configured，不显示 API key、Authorization 或完整 query secret。

### 19.4 限流和容量保护

第一版不实现复杂的令牌桶限流，但需要提供足够的保护能力：

```text
全局最大并发
route 最大并发
最大请求体
流式响应空闲超时
上游 429 原样透传
```

如果后续需要做成本控制，可以在 route 层增加简单 QPS / 并发限制，而不是解析 prompt token 或响应 token。

### 19.5 浏览器调用和 CORS

第一版默认不启用 CORS，避免把带有上游 API key 的本地网关直接暴露给任意网页。后续如果需要浏览器直连，应显式配置允许的 origin、method 和 header，不能使用 `Access-Control-Allow-Origin: *` 搭配凭证。

---

## 20. 统计设计

### 20.1 保留规则

- 保留最近 48 小时。
- 每小时一个 bucket。
- 超过 48 小时的数据自动丢弃。
- 第一版可以只保存在内存中，容器重启后丢失。

### 20.2 route 统计

每个 route 每小时记录：

```go
type RouteHourlyStats struct {
    HourStart          time.Time
    RequestCount       uint64
    SuccessCount       uint64
    FailureCount       uint64
    AvgLatencyMs       float64
    TotalLatencyMs     uint64
    Upstream4xxCount   uint64
    Upstream5xxCount   uint64
    ProxyErrorCount    uint64
    TimeoutCount       uint64
    StreamingCount     uint64
}
```

成功/失败建议定义：

```text
成功：成功收到上游响应并完成转发。上游返回 4xx/5xx 也算一次完成的上游响应，但可单独统计 Upstream4xx/5xx。
失败：未能连接上游、代理连接失败、TLS 失败、超时、转发中断等。
```

### 20.3 proxy 统计

每个 proxy 记录：

```text
被选中次数
请求成功次数
请求失败次数
健康检查成功次数
健康检查失败次数
最近健康检查延迟
最近错误
连续成功次数
连续失败次数
```

---

## 21. 管理面板

### 21.1 登录

生成一个简单的登录页面

访问所有 `/admin` 页面和 `/api/admin/*` 接口都需要认证。

登录安全要求：

- 使用随机 session id，session 只保存在服务端内存中。
- session cookie 必须设置 `HttpOnly` 和 `SameSite=Lax`。
- 如果 `admin.session_cookie_secure=true`，session cookie 必须设置 `Secure`。
- 连续登录失败超过 `login_max_failures` 后，同一来源锁定 `login_lockout_seconds`。
- 登录失败响应不要区分用户名不存在和密码错误。
- 生产部署建议让 admin 只监听内网地址，或放在 HTTPS 反向代理之后。

### 21.2 页面需求

可以先做简单 HTML 页面，不要求复杂前端框架。

至少包含 3 个页面：

```text
/admin
/admin/routes
/admin/proxies
```

也可以单页展示。

### 21.3 Overview 页面

展示：

```text
总请求数
总成功数
总失败数
平均响应时间
当前可用代理数
当前不可用代理数
最近 1 小时请求数
最近 1 小时失败数
```

### 21.4 Routes 页面

每个 route 展示：

```text
名称
监听地址
目标地址
代理组
Host Header
SNI
注入 Header 名称，值必须脱敏或仅显示 configured
请求数
成功数
失败数
平均响应时间
最近 48 小时每小时统计
```

每个 route 需要一个小图表或简易表格显示 48 小时数据：

```text
请求次数
平均响应时间
成功次数
失败次数
```

MVP 可以先用 HTML table，后续再换成图表。

### 21.5 Proxy Groups 页面

展示每个代理组：

```text
代理组名称
策略
可用代理数 / 总代理数
```

每个代理展示：

```text
名称
地址，密码部分不能显示
状态
权重
健康检查策略
健康检查 URL
最近延迟
连续失败次数
连续成功次数
最近错误
最近检测时间
被选中次数
请求成功次数
请求失败次数
```

---

## 22. 日志要求

建议使用结构化日志。

每个请求记录：

```text
request_id
upstream_request_id，如果上游返回
route
method
path
query，敏感参数必须脱敏
status
latency_ms
selected_proxy
error_type
```

不要记录完整敏感 Header。
不要记录 LLM 请求和响应 body，除非显式开启并确认不会进入生产环境。

默认脱敏 Header：

```text
Authorization
Proxy-Authorization
x-api-key
x-goog-api-key
Cookie
Set-Cookie
OpenAI-Organization
OpenAI-Project
```

默认脱敏 query 参数：

```text
key
api_key
access_token
```

如果需要显示 Header 值，必须显示为：

```text
***redacted***
```

日志还应遵守：

- 默认输出 JSON line，便于容器日志采集。
- 每个请求生成或透传 `request_id`。
- 如果上游返回 `x-request-id`、`x-goog-request-id` 等 request id，应记录到单独字段，便于向供应商排障。
- 错误日志可以包含脱敏后的错误类型和 route/proxy 名称，但不能包含代理密码、API key 或完整 Authorization。

---

## 23. 运维端点和指标

第一版提供轻量级运维端点即可，不需要引入复杂依赖。

### 23.1 `/healthz`

返回进程存活状态。只要进程能处理 HTTP 请求即可返回 `200 OK`。

### 23.2 `/readyz`

返回服务就绪状态。建议规则：

```text
配置已加载
所有 route listener 已启动
每个 proxy_group 至少有 1 个 available proxy
```

如果不满足，返回 `503 Service Unavailable`，body 中只输出简短原因，不包含敏感信息。

### 23.3 `/metrics`

使用 Prometheus text exposition format 输出基础指标：

```text
route 请求数 / 成功数 / 失败数
route 请求延迟
route 上游 4xx / 5xx / 429 次数
proxy 可用状态
proxy 被选中次数
proxy 请求成功数 / 失败数
health_check 成功数 / 失败数
health_check 最近延迟
```

指标 label 不应包含 prompt、完整 path query、API key、用户输入或模型输出。第一版可以按 route、proxy、status_class、error_type 维度统计。

### 23.4 pprof

`pprof_enabled` 默认必须为 `false`。如果开启，建议仅允许 admin listen 绑定在 `127.0.0.1` 或内网地址时使用。

---

## 24. Docker 要求

### 24.1 Dockerfile

要求：

- 多阶段构建。
- 最终镜像尽量小。
- 支持通过环境变量指定配置文件路径。
- 最终镜像使用非 root 用户运行。
- 配置文件以只读方式挂载。
- 容器需要声明 healthcheck，优先检查 `/healthz`。

建议：

```text
CONFIG_PATH=/app/config.json
```

### 24.2 docker-compose 示例

提供 `docker-compose.example.yml`：

```yaml
services:
  socks5h-reverse-proxy:
    build: .
    container_name: socks5h-reverse-proxy
    environment:
      CONFIG_PATH: /app/config.json
      ADMIN_USERNAME: admin
      ADMIN_PASSWORD: change-me
      OPENAI_API_KEY: sk-xxx
      GEMINI_API_KEY: xxx
    volumes:
      - ./config.example.json:/app/config.json:ro
    ports:
      - "9001:9001"
      - "9002:9002"
      - "8080:8080"
    healthcheck:
      test: ["CMD", "/app/socks5h-reverse-proxy", "-healthcheck", "http://127.0.0.1:8080/healthz"]
      interval: 30s
      timeout: 5s
      retries: 3
    restart: unless-stopped
```

---

## 25. 命令行参数

建议支持：

```text
-config /app/config.json
-config-check
-healthcheck http://127.0.0.1:8080/healthz
```

`-config-check` 只加载、替换环境变量并校验配置，不启动 listener。`-healthcheck` 用于容器 healthcheck，访问指定 URL 成功时退出码为 0，否则为非 0。

优先级：

```text
命令行 -config
-> 环境变量 CONFIG_PATH
-> 默认 ./config.json
```

---

## 26. 优雅关闭

收到 `SIGINT` 或 `SIGTERM` 时：

```text
1. 停止接受新请求
2. 等待正在处理的请求完成
3. 停止健康检查 goroutine
4. 关闭管理面板 server
5. 超过 shutdown_timeout_seconds 后强制退出
```

---

## 27. 测试计划

### 27.1 单元测试

必须覆盖：

```text
配置加载
环境变量替换
配置校验
URL 拼接
Host/SNI 优先级
Header override
hop-by-hop Header 移除
allowed_methods / allowed_path_prefixes
加权随机选择
weighted_latency 选择
代理状态切换
统计 bucket 滚动
敏感 Header 脱敏
敏感 query 参数脱敏
资源限制配置默认值
log_request_body / log_response_body 默认关闭
```

### 27.2 集成测试

建议覆盖：

```text
启动一个 fake upstream server
启动一个 fake socks5 server 或使用测试用 socks5 server
通过 route 请求 fake upstream
确认 path/query/body/header 正确转发
确认 Host header 正确
确认流式响应逐块返回
确认流式响应长时间正常输出时不会被总超时误杀
确认上游 500 原样返回
确认上游 429 和 Retry-After 原样返回
确认无可用代理时返回 503
确认代理连接失败时返回 502
确认超时时返回 504
确认请求体超限时返回 413
确认并发超限时返回 503
确认 method 不允许时返回 405
确认 path 不允许时返回 404
确认 /healthz、/readyz、/metrics 可访问且不泄露敏感信息
确认请求和响应 body 不进入日志
```

### 27.3 手工测试

使用 curl 测试：

```bash
curl -v http://localhost:9001/v1/models
```

测试流式响应：

```bash
curl -N http://localhost:9001/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"gpt-4.1-mini","stream":true,"messages":[{"role":"user","content":"hello"}]}'
```

如果 route 已经注入 Authorization，则 curl 不需要传 API key。

---

## 28. 验收标准

项目完成后应满足：

```text
1. 可以通过 Docker 启动。
2. 可以加载 JSON 配置和环境变量。
3. 可以同时监听多个端口。
4. 每个端口可以反代到独立 target。
5. 所有出站请求通过配置的 SOCKS5H 代理组。
6. SOCKS5H 代理端负责 DNS 解析。
7. 可以正确覆盖 Host Header。
8. 可以正确设置 TLS SNI。
9. 可以注入 Authorization / x-goog-api-key 等 Header。
10. Header 注入值不会在日志和面板明文展示。
11. OpenAI / Gemini 普通请求可以通过。
12. OpenAI / Gemini 流式响应可以边生成边返回。
13. 上游 429、Retry-After 和 request id 等排障 Header 可以原样透传。
14. 日志和面板不会记录 prompt、completion、请求 body、响应 body 或 query secret。
15. route 可以限制允许的 method 和 path 前缀。
16. 代理健康检查能正确标记 available / unavailable。
17. 未单独配置 health_check 的代理使用全局默认健康检查策略。
18. 单独配置 health_check 的代理使用自身指定的健康检查策略。
19. 连续 2 次失败后代理不可用。
20. 连续 2 次成功后代理恢复。
21. 无可用代理时 route 返回 503。
22. 请求失败时不自动重试。
23. 管理面板可以登录。
24. 管理面板能看到代理组状态。
25. 管理面板能看到 route 状态。
26. 管理面板能看到最近 48 小时统计。
27. 超大请求体会被拒绝。
28. hop-by-hop Header 不会透传。
29. `/healthz`、`/readyz`、`/metrics` 可以用于基础运维监控。
30. Docker 镜像使用非 root 用户运行。
31. `-config-check` 可以只校验配置不启动服务。
32. 服务支持 SIGTERM 优雅关闭。
```

---

## 29. 推荐实现顺序

建议 Codex 按以下顺序实现：

```text
1. 初始化 Go 项目结构
2. 定义 config struct
3. 实现 JSON 配置加载
4. 实现环境变量占位符替换
5. 实现配置校验
6. 实现 health_checks 策略注册和代理级策略解析
7. 实现代理组和代理运行时状态
8. 实现 SOCKS5H dialer
9. 实现健康检查
10. 实现代理选择策略
11. 实现单 route reverse proxy
12. 实现多 route listener 启动
13. 实现资源限制和并发限制
14. 实现 Host/SNI/Header 覆盖、allowed path/method 和 hop-by-hop Header 移除
15. 实现 LLM 流式响应转发和 streaming idle timeout
16. 实现上游限流 / request id 等 Header 透明透传
17. 实现统计模块
18. 实现运维端点 `/healthz`、`/readyz`、`/metrics`
19. 实现管理面板 API
20. 实现简单 HTML 管理面板
21. 实现日志和 query 参数脱敏
22. 实现 Dockerfile
23. 实现 docker-compose.example.yml
24. 补充 README 和测试
```

---

## 30. 第一版可以暂缓的内容

以下内容不要在第一版实现，避免范围膨胀：

```text
复杂 Prometheus 指标和告警规则
SQLite 统计持久化
复杂前端图表
多用户管理
请求重试
DNS 配置
非 SOCKS5H 代理类型
解析 prompt / completion 做 token 或成本统计
默认启用 CORS
WebSocket / Realtime API 代理
```

---

## 31. 关键注意事项

### 31.1 不要本地解析 DNS

由于只支持 SOCKS5H，target 是域名时必须把域名传给 SOCKS5 代理。

不要在反代服务内主动调用 `net.LookupHost(targetHost)`。

### 31.2 不要破坏流式响应

不要为了统计而读取完整响应 body。

统计响应时间可以记录从请求开始到响应 body 转发结束的耗时。

不要解析或改写 SSE 内容，尤其是 OpenAI 风格的 `data: ...` 和 `data: [DONE]`。

### 31.3 不要记录敏感信息

尤其是：

```text
Authorization
x-goog-api-key
x-api-key
Cookie
key
api_key
access_token
```

LLM 请求 body 和响应 body 默认都属于敏感数据，不能为了调试或统计写入日志。

### 31.4 不要做自动重试

即使请求失败，也不要自动换代理重试。

### 31.5 不要做开放代理

route 的上游 target 必须来自配置文件。

客户端不能控制上游 host。

---

## 32. README 最少需要包含

README 中至少写明：

```text
项目用途
功能列表
不支持内容
配置示例
Docker 启动方式
OpenAI 使用方式
Gemini 使用方式
管理面板访问方式
健康检查和 metrics 使用方式
安全提醒
LLM 请求和响应隐私说明
常见错误排查
```

OpenAI 示例：

```bash
export OPENAI_BASE_URL=http://localhost:9001/v1
```

Gemini 示例：

```text
将 SDK 的 base URL 或 endpoint 指向 http://localhost:9002
如果 SDK 不方便改 base URL，可使用本服务作为本地 API 网关，按 SDK 支持情况接入。
```

---

## 33. 最终一句话定义

本项目是一个只支持 SOCKS5H 出站的多端口 LLM API 反代网关。它通过 JSON 配置将不同本地端口绑定到固定上游域名，并为每个 route 指定代理组、Host、SNI 和注入 Header。服务支持流式响应、代理健康检查、基础资源限制、运维端点、48 小时滚动统计、敏感数据脱敏和管理面板，不实现 DNS 配置、不支持请求重试，也不允许客户端代理任意目标地址。
