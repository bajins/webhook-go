# webhook-go 稳定性与可维护性优化设计

日期：2026-12-30
状态：已确认（方案 C：修复 + 精简 + 增强）

## 背景与目标

webhook-go 是一个接收 GitHub / Gitea / Gogs push webhook 并执行部署脚本的小型服务。
代码审查与实测确认了以下问题：README 的 `-p` 用法必然失败；仓库缺少 `go.sum` 无法构建；
测试必然超时；HTTP handler 与部署任务中存在进程自杀、队列丢任务、数据竞争与可触发 panic 的路径。

目标：修复全部已确认缺陷，精简死代码与依赖，并在不改变配置结构的前提下增强可靠性
（命令超时、失败重试、按仓库串行队列、优雅退出），同步更新 CI 与文档。

## 非目标

- 不修改配置 JSON 结构。
- 不引入第三方依赖（完成后仅使用 Go 标准库）。
- 不新增 Web UI、数据库、持久化队列等组件。

## 约束

- 仅使用 Go 标准库。
- 配置结构保持：`{"<repo full_name>": {"logfile": string, "secret": string, "commands": []string}}`。
- HTTP 响应字段保持 `code` / `description` / `error`。
- 业务错误（签名错误、未知仓库、报文非法、事件不匹配、空 body）保持 HTTP 200，避免对端告警。
- 新增场景使用标准状态码：非 POST 405，请求体超限 413，队列满 429。
- 签名比较必须常量时间（`hmac.Equal`）。
- 同仓库串行、不同仓库并行；每仓库队列容量 100。
- 命令超时默认 10m，失败重试默认 2 次，退避 5s/10s。
- 进程不得因单次请求或部署失败退出；仅启动时配置无效允许退出。

## 关键设计决策

1. **配置与热加载**：启动时加载校验，失败退出。每次 webhook 请求重载配置，用
   `atomic.Pointer[map[string]Config]` 发布不可变快照，消除数据竞争；重载失败保留上一份
   有效配置并记录日志。校验规则：`secret` 非空、`commands` 非空、`logfile` 与默认日志名
   （仓库 full_name）不得为绝对路径或包含 `..` 路径段；无效条目跳过并记录，全部无效则报错。
2. **HTTP 层**：显式 `http.Server`（读写超时、`ReadHeaderTimeout`）；请求体上限 25 MiB；
   `Content-Type` 用 `mime.ParseMediaType` 解析，兼容 `; charset=utf-8`；响应统一 JSON 编码；
   业务错误 200，非 POST 405，超限 413，队列满 429。
3. **签名校验**：支持 `X-Hub-Signature-256`（优先）、`X-Hub-Signature`（sha1 兼容）、
   `X-Gitea-Signature`、`X-Gogs-Signature`；hex 解码后用 `hmac.Equal` 比较；畸形头安全拒绝。
4. **部署队列**：按仓库 FIFO，同仓库串行、跨仓库并行；容量 100，满则返回 429 并记录日志；
   任务持有入队时的配置快照。
5. **命令执行**：`exec.CommandContext` + 超时；`CombinedOutput` 保留 stderr；失败停止后续命令；
   整任务重试（默认 2 次，退避 5s/10s）；重试耗尽后记录失败，不退出进程。执行仍依赖 `sh`。
6. **优雅退出**：`SIGINT`/`SIGTERM` → HTTP Shutdown（30s）→ 等待在途任务最多 30s →
   取消命令上下文后退出。
7. **utils 精简**：删除未使用文件与失效测试；仅保留并修复 `Log2file`；签名逻辑迁入主包后
   删除哈希辅助函数；移除 mahonia、x/crypto 依赖。
8. **测试**：TDD 覆盖签名、请求解析、配置校验与热加载、队列串行/并行/重试/超时/队列满、
   日志写入；命令执行通过注入 runner 隔离真实 shell。CI 在 ubuntu 上执行 `go test -race ./...`。

## 兼容性与行为变化

- 不变：`-h` / `-p` 参数、配置 JSON 结构、响应字段、部署异步执行。
- 变化：失败会重试；同仓库串行、跨仓库并行；失败即停止后续命令；命令有超时；进程不再因
  单次失败退出；非 POST / 超限 / 队列满使用 405 / 413 / 429。

## 验收

`go build ./...`、`go vet ./...`、`go test ./...` 全绿（本地无 gcc，`-race` 由 CI 执行）；
httptest 覆盖正确/错误签名与队列满；README 中的启动命令实测可用；端到端冒烟：启动服务、
发送带签名的 webhook、脚本被执行、日志写入。
