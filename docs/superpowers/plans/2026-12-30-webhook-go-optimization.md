# webhook-go 稳定性与可维护性优化 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 修复 webhook-go 已确认的正确性、稳定性与安全问题，精简死代码与依赖，并加入命令超时、失败重试、按仓库串行队列与优雅退出。

**Architecture:** 保持扁平 `main` 包，按职责分文件：`config.go` 负责不可变配置快照与热加载，`server.go` 负责 HTTP 路由、签名校验与报文解析，`task.go` 负责按仓库的部署队列与执行，`main.go` 负责启动与优雅退出。配置用 `atomic.Pointer` 发布，部署任务持有入队时的配置快照；HTTP 层与部署层通过 `deployer.Enqueue(task)` 解耦。

**Tech Stack:** Go 标准库（`net/http`、`context`、`os/exec`、`crypto/hmac`、`encoding/json`）；测试用 `testing` + `net/http/httptest`。

**Spec:** `docs/superpowers/specs/2026-12-30-webhook-go-optimization-design.md`

## Global Constraints

- 仅使用 Go 标准库；完成后 `go.mod` 不得有 `require` 第三方依赖。
- 配置 JSON 结构保持：`{"<repo full_name>": {"logfile": string, "secret": string, "commands": []string}}`。
- HTTP 响应字段保持 `code` / `description` / `error`；业务错误（签名错误、未知仓库、报文非法、事件不匹配、空 body）返回 HTTP 200。
- 新增场景状态码：非 POST → 405；请求体超过 25 MiB → 413；队列满 → 429。
- 签名比较必须常量时间（`hmac.Equal`），支持 `X-Hub-Signature-256`（优先）、`X-Hub-Signature`（sha1）、`X-Gitea-Signature`、`X-Gogs-Signature`。
- 同仓库串行、跨仓库并行；每仓库队列容量 100。
- 命令超时默认 10m，失败重试默认 2 次，退避 5s/10s。
- 进程不得因单次请求或部署失败退出；仅启动时配置无效允许退出。
- 本地验证：`go build ./... && go vet ./... && go test ./...`；本机无 gcc，`-race` 由 CI（ubuntu）执行。
- 注释用中文；提交遵循 Conventional Commits；提交信息不得包含 `Co-Authored-By` 行。
- 所有提交在 `refactor/webhook-go-hardening` 分支上进行（从 `master` 创建），不直接提交 `master`。

## Review Focus

- 队列打满时 webhook 请求不得阻塞、不得丢失进程，返回 429 并记录日志 —— `TestDeployerQueueFull`（Task 3）、`TestWebhookQueueFullReturns429`（Task 4）。
- 部署进行中同一仓库连续到达多个 push，必须排队串行执行且顺序不乱 —— `TestDeployerSerialPerRepo`（Task 3）。
- 配置热加载遇到半写入/非法 JSON 时，必须保留上一份有效配置继续服务 —— `TestConfigStoreReloadKeepsPreviousOnError`（Task 2）。
- 同时携带 `X-Hub-Signature-256` 与 `X-Hub-Signature` 时优先 256；256 错误时即使 sha1 正确也必须拒绝 —— `TestVerifySignatureHeaderPriority`（Task 4）。
- Gitea 旧版不带 `Content-Type` 的表单 webhook 必须仍能解析 —— `TestParsePayloadFormWithoutContentType`（Task 4）。

---

### Task 1: 精简 utils 并修复日志写入

**Files:**
- Delete: `utils/array.go`、`utils/bytes.go`、`utils/exec.go`、`utils/file.go`、`utils/http.go`、`utils/map.go`、`utils/number.go`、`utils/object.go`、`utils/string.go`、`utils/stringbuffer.go`、`utils/time.go`、`utils/utils.go`、`utils/utils_test.go`、`utils/hashmap/hashmap.go`
- Modify: `utils/encrypt.go`（仅保留 `ComputeHash1`、`ComputeHmacSha256`）
- Modify: `utils/log2file.go`（重写）
- Create: `utils/log2file_test.go`、`utils/encrypt_test.go`
- Modify: `go.mod`（`go mod tidy` 移除 mahonia、x/crypto）

**Interfaces:**
- Produces: `func ComputeHash1(message string, secret string) string`（HMAC-SHA1 hex）；`func ComputeHmacSha256(message string, secret string) string`（HMAC-SHA256 hex）；`func Log2file(content, logName string)`；包级变量 `var logsDir = "logs"`（测试可覆盖，调用不得修改它）。

- [ ] **Step 1: 写失败测试**

`utils/log2file_test.go`：

```go
package utils

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestLog2fileAppendsWithTimestamp(t *testing.T) {
	dir := t.TempDir()
	old := logsDir
	logsDir = dir
	defer func() { logsDir = old }()

	Log2file("first", "app.log")
	Log2file("second", "sub/app.log")

	if logsDir != dir {
		t.Fatalf("Log2file 修改了全局 logsDir: %q", logsDir)
	}
	data, err := os.ReadFile(filepath.Join(dir, "app.log"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`^\[\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\]first\n$`)
	if !re.Match(data) {
		t.Fatalf("日志格式不符: %q", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "app.log")); err != nil {
		t.Fatalf("子目录日志未创建: %v", err)
	}
}
```

`utils/encrypt_test.go`：

```go
package utils

import "testing"

func TestComputeHash1(t *testing.T) {
	if got := ComputeHash1("hello", "secret"); got != "5112055c05f944f85755efc5cd8970e194e9f45b" {
		t.Fatalf("HMAC-SHA1 = %s", got)
	}
}

func TestComputeHmacSha256(t *testing.T) {
	if got := ComputeHmacSha256("hello", "secret"); got != "88aab3ede8d3adf94d26ab90d3bafd4a2083070c3bcce9c014ee04a443847c0b" {
		t.Fatalf("HMAC-SHA256 = %s", got)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./utils/ -run 'TestLog2file|TestCompute' -v`
Expected: `TestLog2fileAppendsWithTimestamp` FAIL（`Log2file 修改了全局 logsDir`）；两个哈希测试 PASS（行为不变）。

- [ ] **Step 3: 实现**

`utils/log2file.go` 重写为：`logName` 为空时用 `webhook-go.log`；`logPath := filepath.Join(logsDir, logName)`；`os.MkdirAll(filepath.Dir(logPath), 0o755)`；`os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)` 后 `defer f.Close()`；用 `fmt.Fprintf(f, "[%s]%s\n", time.Now().Format("2006-01-02 15:04:05"), content)` 写入。不得重新赋值 `logsDir`，不得吞掉已打开文件的关闭。

`utils/encrypt.go` 仅保留两个 HMAC 函数（删除 MD5、NewPass、EncodeBase64 与 scrypt 导入）。
删除 Files 中列出的其余文件与 `utils/hashmap` 目录。
Run: `go mod tidy`，确认 `go.mod` 无 `require`。

- [ ] **Step 4: 验证通过**

Run: `go build ./... && go vet ./... && go test ./utils/ -v`
Expected: 全部 PASS；`go.mod` 无第三方依赖。

- [ ] **Step 5: 提交**

```bash
git add -A
git commit -m "refactor: 精简 utils 并修复日志写入缺陷"
```

---

### Task 2: 配置加载、校验与快照

**Files:**
- Modify: `config.go`（重写）
- Create: `config_test.go`
- Modify: `main.go`、`server.go`、`task.go`（最小接线）

**Interfaces:**
- Produces:
  - `const configPath = "data/config.json"`
  - `type Config struct { Logfile string `json:"logfile"`; Secret string `json:"secret"`; Commands []string `json:"commands"` }`
  - `func (c Config) LogName(repo string) string`（`Logfile` 为空时返回 `repo`）
  - `func newConfigStore(path string) (*configStore, error)`
  - `func (s *configStore) Reload() error`
  - `func (s *configStore) Get() map[string]Config`
  - `func loadConfig(path string) (map[string]Config, error)`
  - `func validLogName(name string) bool`
- Consumes: `utils.Log2file`（Task 1）。

- [ ] **Step 1: 写失败测试**

`config_test.go`：

```go
package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeConfigFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConfigSkipsInvalidEntries(t *testing.T) {
	path := writeConfigFile(t, `{
	  "owner/good": {"logfile": "good.log", "secret": "s", "commands": ["deploy.sh"]},
	  "owner/empty-secret": {"secret": "", "commands": ["deploy.sh"]},
	  "owner/no-commands": {"secret": "s"},
	  "owner/unsafe-log": {"secret": "s", "commands": ["deploy.sh"], "logfile": "../escape.log"},
	  "../evil": {"secret": "s", "commands": ["deploy.sh"]}
	}`)
	configs, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(configs) != 1 {
		t.Fatalf("应只保留 1 个有效条目，实际 %d: %v", len(configs), configs)
	}
	if _, ok := configs["owner/good"]; !ok {
		t.Fatal("有效条目 owner/good 被丢弃")
	}
}

func TestLoadConfigRejectsAllInvalid(t *testing.T) {
	path := writeConfigFile(t, `{"owner/repo": {"secret": "", "commands": ["a.sh"]}}`)
	if _, err := loadConfig(path); err == nil {
		t.Fatal("全部无效时应返回错误")
	}
}

func TestLoadConfigMalformedJSON(t *testing.T) {
	path := writeConfigFile(t, `{broken`)
	if _, err := loadConfig(path); err == nil {
		t.Fatal("非法 JSON 应返回错误")
	}
}

func TestConfigStoreReloadKeepsPreviousOnError(t *testing.T) {
	path := writeConfigFile(t, `{"owner/repo": {"secret": "s", "commands": ["a.sh"]}}`)
	store, err := newConfigStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err == nil {
		t.Fatal("期望重载失败")
	}
	if _, ok := store.Get()["owner/repo"]; !ok {
		t.Fatal("重载失败后应保留旧配置")
	}
}

func TestConfigLogName(t *testing.T) {
	if got := (Config{}).LogName("owner/repo"); got != "owner/repo" {
		t.Fatalf("LogName = %q", got)
	}
	if got := (Config{Logfile: "custom.log"}).LogName("owner/repo"); got != "custom.log" {
		t.Fatalf("LogName = %q", got)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test . -run 'TestLoadConfig|TestConfigStore|TestConfigLogName' -v`
Expected: 编译失败（`loadConfig`、`newConfigStore`、`Config.LogName` 未定义）。

- [ ] **Step 3: 实现 `config.go` 与最小接线**

`config.go`：
- `configStore{ path string; current atomic.Pointer[map[string]Config] }`；`Reload` 先 `loadConfig`，成功后 `Store`；`Get` 返回 `*current`（nil 时返回 nil）。
- `loadConfig`：`os.ReadFile` + `json.Unmarshal` 到 `map[string]Config`；逐条校验：`repo == ""`、`Secret == ""`、`len(Commands) == 0`、`!validLogName(Logfile)`、`Logfile == "" && !validLogName(repo)` 的条目 `log.Printf` 后跳过；有效条目为 0 时返回错误。
- `validLogName`：空字符串合法；`filepath.IsAbs` 或 `filepath.VolumeName(name) != ""` 非法；按 `/`、`\` 切分后任一段为 `..` 非法；其余合法。

接线（保持现有行为，仅换数据源）：
- `main.go`：`store, err := newConfigStore(configPath)`；失败 `log.Fatal("加载配置失败: ", err)`；调用 `StartService(Host(), Port(), store)`。
- `server.go`：`StartService(address, port string, store *configStore) error`；`http.HandleFunc("/webHooks", func(w, r) { webHooks(w, r, store) })`；`webHooks` 开头 `if err := store.Reload(); err != nil { log.Printf("重载配置失败，继续使用上一份配置: %v", err) }`，随后 `configs := store.Get()`；删除 handler 内的 `LoadConfig()` 与 `os.Exit(1)`；查找改为 `cfg, ok := configs[id]; if !ok { ... }`，用 `cfg.Secret`、`cfg.Logfile`。
- `task.go`：`TaskQueue{Id string; Config Config}`；`AddNewTask(id string, cfg Config)`；`startTask` 使用 `task.Config.Commands` 与 `task.Config.LogName(task.Id)`；删除 `GetLogName`。
- `grep -rn "GetLogName\|LoadConfig()" --include="*.go" .` 确认无残留。

- [ ] **Step 4: 验证通过**

Run: `go build ./... && go vet ./... && go test ./...`
Expected: 全部 PASS。

- [ ] **Step 5: 提交**

```bash
git add -A
git commit -m "feat: 配置校验、快照与热加载失败降级"
```

---

### Task 3: 按仓库部署队列、重试、超时与关闭

**Files:**
- Modify: `task.go`（重写）
- Modify: `server.go`（创建 deployer、入队、429）
- Modify: `main.go`（StartService 参数）
- Create: `task_test.go`

**Interfaces:**
- Produces:
  - `type commandRunner func(ctx context.Context, script string) (string, error)`
  - `func runShellCommand(ctx context.Context, script string) (string, error)`（`filepath.Abs` 后 `exec.CommandContext(ctx, "sh", absPath)`，`CombinedOutput`）
  - `var ErrQueueFull = errors.New("deploy queue is full")`、`var ErrDeployerClosed = errors.New("deployer is closed")`
  - `type task struct { repo string; config Config }`
  - `func newDeployer(ctx context.Context, run commandRunner, timeout time.Duration, retries int) *deployer`
  - `func (d *deployer) Enqueue(t task) error`
  - `func (d *deployer) Shutdown(ctx context.Context) error`
  - `deployer` 字段（测试可改）：`backoff time.Duration`（默认 5s）、`capacity int`（默认 100）。
- Consumes: `Config`、`Config.LogName`（Task 2）。

- [ ] **Step 1: 写失败测试**

`task_test.go` 核心（同包，直接构造 `deployer`）：

```go
package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeRunner struct {
	mu      sync.Mutex
	calls   []string
	fail    int
	started chan string
	release <-chan struct{}
}

func (f *fakeRunner) run(ctx context.Context, script string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, script)
	n := len(f.calls)
	f.mu.Unlock()
	if f.started != nil {
		f.started <- script
	}
	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if n <= f.fail {
		return "boom", errors.New("command failed")
	}
	return "ok", nil
}

func (f *fakeRunner) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("等待条件超时")
}

func newTestDeployer(t *testing.T, run commandRunner, retries int) *deployer {
	t.Helper()
	dep := newDeployer(context.Background(), run, time.Minute, retries)
	dep.backoff = time.Millisecond
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = dep.Shutdown(ctx)
	})
	return dep
}
```

测试用例（名称与断言）：
- `TestDeployerSerialPerRepo`：`started`/`release` 阻塞 runner；入队 `one.sh` → 收到 `one.sh`；再入队同仓库 `two.sh`；`select` 100ms 内不得收到第二个 started；`close(release)` 后收到 `two.sh`，`waitFor` 调用数为 2。
- `TestDeployerParallelAcrossRepos`：同一阻塞 runner，分别入队仓库 `a`、`b`；1s 内必须收到两个 started（未释放即启动，证明并行）；随后关闭 release。
- `TestDeployerRetriesUntilSuccess`：`fail: 2`、retries=2；入队单命令任务；`waitFor` 调用数达到 3。
- `TestDeployerStopsOnFirstFailure`：`fail` 足够大、retries=0、命令 `["a.sh","b.sh"]`；`waitFor` 调用数 ≥1 后等待 50ms，断言 calls 只有 `a.sh`。
- `TestDeployerCommandTimeout`：runner 在 `<-ctx.Done()` 后关闭 `done` 并返回 `ctx.Err()`；`dep.timeout = 20 * time.Millisecond`，retries=0；入队后 1s 内 `done` 必须关闭。
- `TestDeployerQueueFull`：阻塞 runner，`dep.capacity = 2`；入队 task1 并等待 started；再入队 2 个成功；第 4 个返回 `ErrQueueFull`。
- `TestDeployerShutdown`：阻塞 runner；入队并等待 started；`Shutdown` 传入 50ms 超时上下文，期望 `errors.Is(err, context.DeadlineExceeded)`；随后 `Enqueue` 返回 `ErrDeployerClosed`。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test . -run TestDeployer -v`
Expected: 编译失败（`newDeployer`、`task` 等未定义）。

- [ ] **Step 3: 实现 `task.go`**

关键并发语义（必须按此实现）：

```go
func (d *deployer) Enqueue(t task) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrDeployerClosed
	}
	ch, ok := d.queues[t.repo]
	if !ok {
		ch = make(chan task, d.capacity)
		d.queues[t.repo] = ch
		d.wg.Add(1)
		go d.worker(ch)
	}
	select {
	case ch <- t:
		return nil
	default:
		return ErrQueueFull
	}
}

func (d *deployer) Shutdown(ctx context.Context) error {
	d.mu.Lock()
	if !d.closed {
		d.closed = true
		for _, ch := range d.queues {
			close(ch)
		}
	}
	d.mu.Unlock()

	done := make(chan struct{})
	go func() { d.wg.Wait(); close(done) }()
	select {
	case <-done:
		d.cancel()
		return nil
	case <-ctx.Done():
		d.cancel() // 中断在途命令
		<-done
		return ctx.Err()
	}
}
```

`newDeployer` 内部 `context.WithCancel(ctx)`，初始化 `queues: map[string]chan task{}`、`backoff: 5 * time.Second`、`capacity: 100`。
`worker` 遍历 channel：`d.ctx.Err() != nil` 时直接返回，否则 `d.execute(t)`。
`execute`：最多 `1+retries` 次；第 n 次重试前 `select { case <-time.After(backoff*time.Duration(attempt)): case <-d.ctx.Done(): return }`；任一命令失败即返回 false；全部成功返回 true；每次失败与最终放弃都写 `utils.Log2file`（日志名用 `t.config.LogName(t.repo)`）。
`runTask`：逐条命令 `ctx, cancel := context.WithTimeout(d.ctx, d.timeout)`，`out, err := d.run(ctx, script)`，`cancel()`；写日志 `"%s执行结果：%s"`；失败写 `"部署失败：%s %s"` 并返回 false；成功写 `"部署成功：%s"`。
`runShellCommand`：`filepath.Abs(script)` 失败直接返回错误；`exec.CommandContext(ctx, "sh", absPath).CombinedOutput()`。

接线：
- `server.go`：`StartService(address, port string, store *configStore, commandTimeout time.Duration, retries int) error`，内部 `dep := newDeployer(context.Background(), runShellCommand, commandTimeout, retries)`，handler 闭包传 `dep`；把原 `AddNewTask(id)` 改为 `dep.Enqueue(task{repo: id, config: cfg})`；返回 `ErrQueueFull` 时 `w.WriteHeader(http.StatusTooManyRequests)` 并输出 `{"code":429, "error":"Deploy queue is full"}`，记录 `utils.Log2file("部署队列已满，任务被拒绝", cfg.LogName(id))`；成功后再输出 `OK` 并记录"验证通过,启动部署任务"。
- `main.go`：`StartService(Host(), Port(), store, 10*time.Minute, 2)`（Task 5 改为 flag）。

- [ ] **Step 4: 验证通过**

Run: `go build ./... && go vet ./... && go test . -run TestDeployer -v && go test ./...`
Expected: 全部 PASS。

- [ ] **Step 5: 提交**

```bash
git add -A
git commit -m "feat: 按仓库串行部署队列与超时重试"
```

---

### Task 4: HTTP 加固与 handler 测试

**Files:**
- Modify: `server.go`（重写 handler 与校验逻辑）
- Create: `server_test.go`
- Delete: `utils/encrypt.go`、`utils/encrypt_test.go`（签名改用标准库常量时间比较后不再引用）

**Interfaces:**
- Produces:
  - `var maxBodyBytes int64 = 25 << 20`（测试可临时调小）
  - `type webhookResponse struct { Code int `json:"code"`; Description string `json:"description,omitempty"`; Error string `json:"error,omitempty"` }`
  - `type webhookPayload struct { Repository struct { FullName string `json:"full_name"` } `json:"repository"` }`
  - `type app struct { configs *configStore; deployer *deployer }`
  - `func newHandler(store *configStore, dep *deployer) http.Handler`
  - `func verifySignature(h http.Header, body []byte, secret string) bool`
  - `func verifyEvent(h http.Header, event string) bool`
  - `func parsePayload(r *http.Request, body []byte) (string, error)`
  - `func writeJSON(w http.ResponseWriter, status int, resp webhookResponse)`
- Consumes: `configStore`、`deployer`、`task`、`ErrQueueFull`（Tasks 2–3）。

- [ ] **Step 1: 写签名、事件、报文解析的失败测试**

`server_test.go` 至少包含：

```go
func signSHA256(body []byte, secret string) string // hex(hmac-sha256)
func signSHA1(body []byte, secret string) string   // hex(hmac-sha1)
```

- `TestVerifySignatureHeaders`：对同一 body/secret，`X-Hub-Signature-256: sha256=<sha256>`、`X-Hub-Signature: sha1=<sha1>`、`X-Gitea-Signature: <sha256 原始 hex>`、`X-Gogs-Signature: <sha256 原始 hex>` 均返回 true；错误 secret 返回 false。
- `TestVerifySignatureMalformed`：`""`、`"nonsense"`、`"sha256="`、`"="`、`"sha256=zzzz"`、`"sha1=abc"` 均返回 false，且不得 panic。
- `TestVerifySignatureHeaderPriority`：同时设置 256 与 sha1，256 正确、sha1 错误 → true；256 错误、sha1 正确 → false。
- `TestVerifyEvent`：`X-GitHub-Event: push` → true；`Pull` → false；三种事件头的优先级 Gitea > Gogs > GitHub。
- `TestParsePayloadJSONWithCharset`：`Content-Type: application/json; charset=utf-8` + JSON body → 仓库名正确。
- `TestParsePayloadForm`：`application/x-www-form-urlencoded`，body 为 `url.Values{"payload": {json}}.Encode()` → 仓库名正确。
- `TestParsePayloadFormWithoutContentType`：不设置 Content-Type，表单 body → 仓库名正确（Gitea 旧版本兼容）。
- `TestParsePayloadErrors`：无 `payload` 字段、非法 JSON、`{}`（缺 full_name）、`text/plain` → 均返回 error。

- [ ] **Step 2: 运行确认失败**

Run: `go test . -run 'TestVerify|TestParsePayload' -v`
Expected: 编译失败（函数未定义）。

- [ ] **Step 3: 实现签名、事件、解析与响应**

`verifySignature`：按 `X-Hub-Signature-256` → `X-Hub-Signature` → `X-Gitea-Signature` → `X-Gogs-Signature` 顺序取第一个非空头；256/Gitea/Gogs 用 sha256，Hub 旧头用 sha1；无任何头返回 false。

```go
func verifyMAC(signature string, body []byte, secret string, hashFn func() hash.Hash) bool {
	signature = strings.TrimSpace(signature)
	if i := strings.IndexByte(signature, '='); i >= 0 {
		signature = signature[i+1:]
	}
	provided, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	mac := hmac.New(hashFn, []byte(secret))
	mac.Write(body)
	return hmac.Equal(provided, mac.Sum(nil))
}
```

`verifyEvent`：按 Gitea → Gogs → GitHub 取第一个非空头，`strings.EqualFold(strings.TrimSpace(e), event)`。

`parsePayload`：

```go
func parsePayload(r *http.Request, body []byte) (string, error) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType == "" {
		mediaType = "application/x-www-form-urlencoded" // Gitea 旧版本不带 Content-Type
	}
	var data []byte
	switch mediaType {
	case "application/json":
		data = body
	case "application/x-www-form-urlencoded":
		r.Body = io.NopCloser(bytes.NewReader(body))
		if err := r.ParseForm(); err != nil {
			return "", err
		}
		payload := r.PostFormValue("payload")
		if payload == "" {
			return "", errors.New("missing payload")
		}
		data = []byte(payload)
	default:
		return "", fmt.Errorf("unsupported content type %q", mediaType)
	}
	var p webhookPayload
	if err := json.Unmarshal(data, &p); err != nil {
		return "", err
	}
	if p.Repository.FullName == "" {
		return "", errors.New("missing repository.full_name")
	}
	return p.Repository.FullName, nil
}
```

`writeJSON`：设置 `Content-Type: application/json; charset=utf-8`，`WriteHeader(status)`，`json.NewEncoder(w).Encode(resp)`。

- [ ] **Step 4: 写 handler 失败测试**

`newHandler` 测试辅助：临时配置文件 + `fakeRunner`（复用 `task_test.go`）+ `newDeployer`，`t.Cleanup` 中 `Shutdown`。

- `TestWebhookRejectsNonPost`：GET `/webHooks` → 405，body `code` 为 405。
- `TestWebhookRejectsWrongEvent`：POST + `X-GitHub-Event: pull` → 200，`error` 为 `Unmatch x-github-event`。
- `TestWebhookEmptyBody`：POST + 正确事件 + 空 body → 200，`error` 为 `Response Body is empty`。
- `TestWebhookRejectsOversizedBody`：测试内临时 `maxBodyBytes = 1024`，发送 2048 字节 → 413，`code` 为 413；测试结束恢复原值。
- `TestWebhookVerifiesAndEnqueues`：JSON + `X-Hub-Signature-256` 正确 → 200 `description` 为 `OK`；`waitFor` 假 runner 收到配置中的命令。
- `TestWebhookRejectsBadSignature`：错误 secret 签名 → 200，`error` 为 `Signature error`。
- `TestWebhookUnknownRepo`：签名正确但仓库不在配置 → 200，`error` 为 `Config is not found`。
- `TestWebhookInvalidPayload`：body 为 `{}`（含正确签名）→ 200，`error` 为 `Unmatch Response Body`，不得 panic。
- `TestWebhookQueueFullReturns429`：`dep.capacity = 1`；阻塞 runner；第一个请求入队并等待 started；第二个请求占满缓冲；第三个请求 → 429，`code` 为 429。
- `TestIndex`：GET `/` → 200，`description` 为 `service running...`。

Run: `go test . -run 'TestWebhook|TestIndex' -v`
Expected: 编译失败或 404/行为不符（`newHandler` 未实现）。

- [ ] **Step 5: 实现 handler**

handler 流程（`handleWebhook`）：
1. `r.Method != http.MethodPost` → 405，`Error: "Error Method or unknow request url"`。
2. `!verifyEvent(r.Header, "push")` → 200，`Error: "Unmatch x-github-event"`。
3. `r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)`；`io.ReadAll`；`errors.As(err, &maxErr)` 为 `*http.MaxBytesError` → 413 `"Request body too large"`；其他读错误 → 200 `"Error Response Body"`。
4. `len(body) == 0` → 200 `"Response Body is empty"`。
5. `if err := a.configs.Reload(); err != nil { log.Printf(...) }`（保留旧配置）。
6. `repo, err := parsePayload(r, body)`；失败 → 200 `"Unmatch Response Body"`。
7. `cfg, ok := a.configs.Get()[repo]`；`!ok` → 200 `"Config is not found"`。
8. `!verifySignature(r.Header, body, cfg.Secret)` → 写日志 `验证失败`（`cfg.LogName(repo)`）→ 200 `"Signature error"`。
9. `err := a.deployer.Enqueue(task{repo: repo, config: cfg})`；`ErrQueueFull` → 日志 + 429 `"Deploy queue is full"`；其他错误（`ErrDeployerClosed`）→ 503？**不新增 503**，按 429 同路径记录并返回 429。
10. 成功 → 日志 `验证通过,启动部署任务` → 200 `Description: "OK"`。

`handleIndex`：`utils.Log2file(r.Host, "")` + 200 `Description: "service running..."`。
`newHandler`：`mux.HandleFunc("/", app.handleIndex)`、`mux.HandleFunc("/webHooks", app.handleWebhook)`。
删除 `utils/encrypt.go`、`utils/encrypt_test.go`；`grep -rn "ComputeHash1\|ComputeHmacSha256" --include="*.go" .` 必须无结果。

- [ ] **Step 6: 验证通过**

Run: `go build ./... && go vet ./... && go test ./... && go test . -run 'TestWebhook|TestVerify|TestParsePayload|TestIndex' -v`
Expected: 全部 PASS。

- [ ] **Step 7: 提交**

```bash
git add -A
git commit -m "fix: HTTP 签名校验、报文解析与响应加固"
```

---

### Task 5: 启动参数、HTTP 服务器与优雅退出

**Files:**
- Modify: `main.go`（重写）
- Modify: `server.go`（删除 `StartService`）

**Interfaces:**
- Consumes: `newConfigStore`、`newDeployer`、`runShellCommand`、`newHandler`、`Config.LogName`。
- Produces: 可执行程序入口；flag `-h`（地址，默认 `0.0.0.0`）、`-p`（端口，默认 `8000`）、`-timeout`（命令超时，默认 `10m`）、`-retries`（重试次数，默认 `2`）。

- [ ] **Step 1: 重写 `main.go`**

```go
func main() {
	host := flag.String("h", "0.0.0.0", "监听地址")
	port := flag.String("p", "8000", "监听端口")
	commandTimeout := flag.Duration("timeout", 10*time.Minute, "单条部署命令的超时时间")
	retries := flag.Int("retries", 2, "部署失败后的重试次数")
	flag.Parse()

	store, err := newConfigStore(configPath)
	if err != nil {
		utils.Log2file(err.Error(), "")
		log.Fatal("加载配置失败: ", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dep := newDeployer(ctx, runShellCommand, *commandTimeout, *retries)

	srv := &http.Server{
		Addr:              net.JoinHostPort(*host, *port),
		Handler:           newHandler(store, dep),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	utils.Log2file(fmt.Sprintf("service starting... %s", srv.Addr), "")
	log.Printf("service starting... %s", srv.Addr)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal("ListenAndServe error: ", err)
		}
	case sig := <-sigCh:
		log.Printf("收到信号 %s，开始优雅退出", sig)
		httpCtx, httpCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer httpCancel()
		if err := srv.Shutdown(httpCtx); err != nil {
			log.Printf("HTTP 服务关闭超时: %v", err)
		}
		deployCtx, deployCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer deployCancel()
		if err := dep.Shutdown(deployCtx); err != nil {
			log.Printf("部署任务未在期限内完成: %v", err)
		}
	}
}
```

删除 `Host()`、`Port()` 与 `StartService`；`server.go` 只保留 `newHandler` 及其依赖。

- [ ] **Step 2: 编译与静态检查**

Run: `go build ./... && go vet ./...`
Expected: 通过；`go run . -h 127.0.0.1 -p 18000` 能启动（历史 `-p` 失效问题修复）。

- [ ] **Step 3: 端到端冒烟**

在临时目录准备 `data/config.json`（仓库 `owner/repo`，secret `s3cret`，command `data/deploy.sh`）与可执行脚本 `data/deploy.sh`（`echo deployed > data/deployed.txt`），从该目录运行构建产物：

```bash
go build -o webhook-go.exe .
./webhook-go.exe -h 127.0.0.1 -p 18000 -timeout 30s -retries 1
```

另开终端：

```bash
BODY='{"repository":{"full_name":"owner/repo"}}'
SIG=$(python -c "import hmac,hashlib,sys; print(hmac.new(b's3cret', sys.argv[1].encode(), hashlib.sha256).hexdigest())" "$BODY")
curl -s http://127.0.0.1:18000/
curl -s -X POST http://127.0.0.1:18000/webHooks \
  -H "Content-Type: application/json" \
  -H "X-GitHub-Event: push" \
  -H "X-Hub-Signature-256: sha256=$SIG" \
  -d "$BODY"
```

Expected: `/` 返回 `code:200`；webhook 返回 `description:"OK"`；随后存在 `data/deployed.txt`，`logs/smoke.log` 含 `验证通过,启动部署任务` 与 `部署成功`。错误签名返回 `Signature error`。停止进程（Ctrl+C）不产生 panic。

- [ ] **Step 4: 提交**

```bash
git add -A
git commit -m "feat: 修复启动参数并加入优雅退出"
```

---

### Task 6: CI 与文档

**Files:**
- Modify: `.github/workflows/upload-to-release.yml`
- Modify: `go_pack_embed.sh`
- Modify: `README.md`

**Interfaces:**
- Consumes: 最终代码（Tasks 1–5）。

- [ ] **Step 1: 更新 workflow**

```yaml
name: Go Release

on:
  release:
    types: [created]

jobs:
  release-matrix:
    if: github.repository == 'bajins/webhook-go'
    name: Build and upload release assets
    runs-on: ubuntu-latest
    steps:
      - name: Check out source code
        uses: actions/checkout@v4
      - name: Install Go
        uses: actions/setup-go@v5
        with:
          go-version-file: go.mod
      - name: Verify
        run: |
          go vet ./...
          go test -race ./...
      - name: Build release binaries
        run: bash go_pack_embed.sh
      - name: Upload to release
        uses: xresloader/upload-to-github-release@v1
        env:
          GITHUB_TOKEN: ${{ secrets.PERSONAL_TOKEN }}
        with:
          file: "build/webhook-go*;*.tar.gz;*.zip"
          tags: true
          draft: false
          update_latest_release: true
```

- [ ] **Step 2: 清理构建脚本**

`go_pack_embed.sh`：保留原平台过滤规则（跳过 android/ios 与 darwin arm），删除注释掉的死代码与结尾 `go clean -cache`；`mkdir -p build`；循环内 `CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags="-s -w" -o "$binary_file"`；`set -euo pipefail`。
Run: `bash -n go_pack_embed.sh`
Expected: 无语法错误。

- [ ] **Step 3: 更新 README**

包含：功能简介（GitHub/Gitea/Gogs push 自动部署）；配置示例与字段说明（`logfile` 可省略、`secret` 必填、`commands` 为 `sh` 脚本路径列表）；校验规则与热加载说明（每次请求重载，失败沿用旧配置）；启动参数表（`-h`、`-p`、`-timeout`、`-retries`）；行为说明（同仓库串行、跨仓库并行、失败重试与退避、命令超时、队列上限 100、日志位于 `logs/`、业务错误仍返回 200）；平台依赖（需要 `sh`，Windows 使用 Git Bash/WSL）；构建与测试命令。

- [ ] **Step 4: 最终验证**

Run:

```bash
go build ./...
go vet ./...
go test ./...
bash -n go_pack_embed.sh
grep -rn "LoadConfig()\|GetLogName\|ComputeHash1\|ComputeHmacSha256\|AddNewTask" --include="*.go" .
```

Expected: 构建、vet、测试全部通过；脚本语法正确；grep 无结果（旧接口已清除）。

- [ ] **Step 5: 提交**

```bash
git add -A
git commit -m "chore: 更新 CI 与使用文档"
```
