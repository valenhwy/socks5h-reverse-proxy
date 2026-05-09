# SOCKS5H Reverse Proxy 开发总结

## 本次完成内容

本次已将项目从仅有实现计划推进到可运行、可测试、可 Docker 部署的第一版实现。核心目标是实现一个只支持 SOCKS5H 出站的多端口固定目标 API 反代服务，面向 OpenAI、Gemini 等 LLM API 网关场景。

### 1. 项目结构

已建立 Go 项目结构：

```text
cmd/server
internal/admin
internal/config
internal/health
internal/logging
internal/proxygroup
internal/reverseproxy
internal/socks
internal/stats
```

并补充：

```text
Dockerfile
docker-compose.example.yml
config.example.json
README.md
.gitignore
.dockerignore
go.mod
go.sum
```

### 2. 配置系统

已实现：

- JSON 配置加载。
- `${ENV_NAME}` 环境变量占位符替换。
- 环境变量缺失时启动失败。
- 默认值填充。
- 严格配置校验。
- 支持 server、admin、health_checks、proxy_groups、routes、stats、observability、logging 等配置段。

配置校验已覆盖：

- health check 名称、URL、方法、状态码、阈值。
- proxy group 名称、策略、代理地址、权重、health_check 引用。
- route 名称、监听地址、target、proxy_group 引用、Host、SNI、method、path prefix、header key、超时和并发限制。
- admin 登录配置。
- stats 第一版固定 `48h / 60min`。
- pprof 公网绑定保护。
- 脱敏 query 参数配置。

### 3. SOCKS5H 出站

已实现基于 `golang.org/x/net/proxy` 的 SOCKS5H transport：

- 出站只支持 SOCKS5H。
- Dial 时传递 `targetHost:targetPort`，不在服务本地解析目标域名。
- 每次请求基于所选代理创建独立 transport，避免跨代理连接池复用。
- HTTPS 请求支持 TLS SNI 覆盖。

### 4. 代理组和选择策略

已实现：

- 代理组运行时状态。
- 代理可用状态、最近延迟、最近错误、连续成功/失败次数。
- 被选中次数、请求成功/失败次数、健康检查成功/失败次数。
- `weighted_random`。
- `weighted_latency`，基于 `weight / latency` 形成加权随机选择。
- 只从 available 代理中选择。
- 无可用代理时返回 `503`。

### 5. 健康检查

已实现：

- 启动后立即执行一次健康检查。
- 定时健康检查。
- 健康检查通过对应 SOCKS5H 代理发起。
- 支持代理级 health_check 覆盖，否则使用全局默认策略。
- 连续失败达到阈值后标记不可用。
- 连续成功达到阈值后标记恢复。
- 首次健康检查成功会立即标记可用，避免服务启动后长时间无法 ready。
- 健康检查并发限制。
- 最近延迟和错误类型记录。

### 6. 反代核心

已实现：

- 多 route、多 listener。
- 固定 target 反代，不允许客户端控制上游 host。
- target path 和客户端 path/query 拼接。
- 请求 Header 复制。
- route headers 注入，当前支持 `override`。
- Host Header 覆盖。
- TLS SNI 覆盖。
- hop-by-hop header 移除。
- allowed_methods 限制。
- allowed_path_prefixes 限制。
- 全局并发限制。
- route 并发限制。
- 请求体大小限制。
- 上游响应状态码和 Header 透明透传。
- 上游 4xx/5xx 不视为代理失败。
- 不做请求重试。

### 7. 流式响应

已实现：

- 不使用 `io.ReadAll` 读取完整响应。
- 支持 SSE / chunked response 边读边写。
- 写入后尽量 flush。
- 支持 streaming idle timeout。
- 不解析、不修改 SSE 内容。

### 7.1 WebSocket / Realtime API

已实现：

- 支持 WebSocket HTTP Upgrade。
- 支持 OpenAI Realtime API 风格的 `/v1/` WebSocket 请求。
- Upgrade 请求仍走固定 target，不允许客户端指定任意上游。
- Upgrade 请求仍使用 route 的 SOCKS5H 代理组、Host Header、SNI 和注入 Header。
- `101 Switching Protocols` 后进行双向隧道转发。
- WebSocket 连接结束后记录 route/proxy 统计。

### 8. 统计

已实现内存统计：

- 最近 48 小时保留。
- 每小时一个 bucket。
- route 请求数、成功数、失败数、平均延迟。
- 上游 4xx / 5xx 计数。
- proxy error、timeout、streaming 计数。
- 容器重启后统计丢失，符合第一版内存统计范围。

### 9. 管理面板和运维端点

已实现：

- `/healthz`
- `/readyz`
- `/metrics`
- `/login`
- `/logout`
- `/admin`
- `/admin/routes`
- `/admin/proxies`
- `/api/admin/summary`
- `/api/admin/routes`
- `/api/admin/proxies`

管理面板能力：

- 账号密码登录。
- 服务端内存 session。
- HttpOnly cookie。
- SameSite=Lax。
- 可配置 Secure cookie。
- 登录失败锁定。
- Overview 页面。
- Routes 页面。
- Proxy Groups 页面。
- 注入 Header 只显示 configured，不显示明文。

### 10. 日志和脱敏

已实现：

- JSON line 日志。
- request_id 生成或透传。
- 记录 route、method、path、脱敏 query、status、latency、selected_proxy、error_type。
- 默认不记录请求 body。
- 默认不记录响应 body。
- Header/query 脱敏工具。

### 11. Docker 交付

已实现：

- 多阶段 Dockerfile。
- Alpine runtime 镜像。
- 非 root 用户运行。
- `CONFIG_PATH=/app/config.json`。
- 容器 healthcheck。
- docker-compose 示例。

### 12. 测试

已补充测试覆盖：

- 配置加载默认值。
- 环境变量替换。
- 配置校验错误。
- Header/query 脱敏。
- proxy health 状态阈值切换。
- weighted_random 只选择可用代理。
- weighted_latency 倾向低延迟代理。
- 统计 bucket 和 totals。
- URL 拼接。
- hop-by-hop header 移除。
- fake SOCKS5 server 集成测试。
- 反代通过 SOCKS5H 访问 fake upstream。
- Header 覆盖和请求体转发。
- 流式响应逐块返回。
- 无可用代理返回 503。
- method 不允许返回 405。
- path 不允许返回 404。
- 请求体过大返回 413。
- 上游 429 和 Retry-After 原样透传。

## 本次验证结果

已执行并通过：

```bash
go test ./...
go build ./cmd/server
go run ./cmd/server -config config.example.json -config-check
docker build -t socks5h-reverse-proxy:test .
docker run --rm ... socks5h-reverse-proxy:test -config-check
```

真实 SOCKS5H 连通性验证：

```bash
curl -I --socks5-hostname 192.168.11.199:1080 https://www.google.com/generate_204
```

结果：返回 `204`，说明测试 SOCKS5 可用。

运行态验证：

- 容器启动成功。
- `/healthz` 返回 `ok`。
- `/readyz` 返回 `ready`。
- 经 `9001` OpenAI route 请求 `/v1/models` 成功到达上游。
- 使用测试 key 时上游返回 `401 invalid_api_key`，符合预期，证明反代链路、Host/SNI、SOCKS5H 出站和上游 Header 透传可用。
- `/metrics` 能看到 route 和 proxy 指标。

## 未实现或待强化内容

以下内容尚未实现，或目前只是 MVP 级别实现：

### 1. Transport 连接池参数仍可配置化

当前已按 route 内的 proxy/SNI 缓存复用 `http.Transport`，并在关闭时清理 idle connections。

后续仍可继续增强：

- 将 `MaxIdleConns`、`MaxIdleConnsPerHost`、`MaxConnsPerHost` 暴露为配置项。
- 根据真实并发压测调整默认连接池参数。

### 2. streaming idle timeout 实现可优化

当前流式读取为了实现 idle timeout 使用 goroutine 包装阻塞 read。功能测试已通过，但长连接大量并发时不是最优模型。

后续建议：

- 基于底层连接 deadline 或自定义 body wrapper 优化。
- 降低每次 read 创建 goroutine 的开销。
- 补充客户端断开场景测试。

### 3. 管理面板仍是轻量 HTML

当前面板可用，但仍是 MVP：

- 没有图表组件。
- 48 小时统计以 HTML table 展示。
- 没有自动刷新。
- 没有更细的状态筛选和排序。

### 4. metrics 仍可继续细化

当前 `/metrics` 已输出核心指标、Prometheus HELP/TYPE、status_class、error_type、health check success/failure。

后续可补：

- route latency histogram。
- health check latency histogram。
- 当前并发 gauge。
- 按 route/proxy 的连接池状态指标。

### 5. 日志字段可继续增强

当前日志已记录上游 request id。

后续可补：

- `openai-processing-ms`
- Gemini 相关非敏感排障 Header。
- 更细的错误分类。

仍需保持敏感 Header/query/body 不进入日志。

### 6. 请求体处理可降低内存峰值

当前对带 `Content-Length` 和不带 `Content-Length` 的超限请求都会在连接上游前返回 `413`，并已有测试验证 chunked 超限不会触达上游。

后续可补：

- 内存阈值 + 临时文件 spool，避免较大合法请求全部进入内存。
- 上传中断测试。
- 更细的请求体读取错误分类。

### 7. 健康检查调度可继续增强

当前已有并发限制和 jitter，但还可以补：

- context cancellation 更完整地贯穿 Stop。
- 停止时不等待过久的健康检查。
- 每个代理健康检查耗时分布指标。
- 启动时服务与健康检查的 ready 策略可配置。

### 8. Admin API 可继续增加边界测试

当前 admin 包已覆盖登录成功/失败锁定、session cookie 属性、未登录跳转、API JSON 脱敏。

后续可补：

- session 过期测试。
- logout 后 session 失效测试。
- pprof 开关路由测试。

### 9. Docker 运行安全可继续加固

当前已非 root 运行，并在 compose 示例中增加只读 root filesystem、drop capabilities、no-new-privileges、生产端口本地绑定示例。后续可继续加：

- seccomp/apparmor 配置建议。
- SBOM 和镜像漏洞扫描。
- CI 中强制镜像扫描。

### 10. 暂未实现的计划外延功能

根据原计划第一版可以暂缓的内容，仍未实现：

- SQLite 或其他持久化统计。
- 复杂前端图表。
- 多用户管理。
- 请求重试。
- DNS 配置。
- 非 SOCKS5H 代理类型。
- 解析 prompt / completion 做 token 或成本统计。
- 默认 CORS。

## 第二轮推进结果

针对上一轮列出的 7 项下一步工作，本轮已完成：

1. 已重构 transport 管理：每个 route 内按 proxy/SNI 缓存复用 `http.Transport`，并在优雅关闭时关闭 idle connections。
2. 已补 admin 包测试：覆盖登录成功、登录失败锁定、未认证跳转、Secure/HttpOnly/SameSite cookie、API Header 脱敏。
3. 已强化 streaming 测试：覆盖长流式响应不受总超时影响、上游 idle timeout、客户端断开后的失败统计。
4. 已完善 metrics：增加 Prometheus `HELP` / `TYPE`、`status_class`、`error_type`、health check success/failure 指标。
5. 已增加上游 request id 日志字段：记录 `X-Request-Id` / `X-Goog-Request-Id` 等上游排障 id。
6. 已增加 chunked request body 超限测试：无 `Content-Length` 的超限请求会在连接上游前返回 `413`，测试验证上游不会收到请求。
7. 已优化 Docker/compose 安全参数：示例增加 `read_only`、`cap_drop: ALL`、`no-new-privileges`，并新增生产部署示例 `docker-compose.prod.example.yml`。

## 后续工作建议

建议按以下顺序推进：

1. 根据真实流量压测 transport 池参数，必要时将连接池大小配置化。
2. 将请求体超限读取从纯内存缓冲升级为内存阈值 + 临时文件 spool，降低超大合法请求的内存峰值。
3. 增加健康检查 Stop 的 context cancellation，避免关闭时等待慢探测。
4. 根据实际使用情况决定是否增加 HTTPS admin 反代示例、CORS 显式配置、统计持久化。
5. 如果需要对外发布镜像，补充版本号、SBOM、镜像扫描和 CI 发布流程。

## 当前可用结论

当前版本已经可以作为第一版 SOCKS5H LLM API 反代网关使用：支持 Docker 启动、多端口固定 target、SOCKS5H 出站、代理健康检查、流式响应、基础资源限制、运维端点、管理面板、48 小时内存统计和敏感信息脱敏。

生产使用前，优先建议用真实目标 API 和目标并发量做压测，并根据结果调整连接池、超时、并发和容器资源限制。
