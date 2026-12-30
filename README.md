# webhook-go

> 当前仓库已归档，请使用 [bajins/tool-gin](https://github.com/bajins/tool-gin)。
>
> 新库的 Webhook 自动部署支持以下第三方平台：GitHub、Gitea、Gogs、Forgejo、GitLab、Gitee、Bitbucket Cloud / Data Center、Azure DevOps、CODING。

接收 GitHub、Gitea、Gogs 的 push webhook，校验签名后在服务器上自动执行部署脚本。仅使用 Go 标准库，单二进制即可运行。

## 快速开始

1. 复制 `data/config.example.json` 为 `data/config.json`，按仓库填写配置。
2. 在仓库的 Webhook 设置中填写地址 `http://<服务器地址>:8000/webHooks`，触发事件选择 push。
3. 启动服务：

```bash
./webhook-go -h 0.0.0.0 -p 8000
```

## 配置

配置路径固定为 `data/config.json`，键为仓库的 `full_name`（如 `owner/repo`）：

```json
{
  "owner/repo": {
    "logfile": "owner-repo.log",
    "secret": "在 Webhooks 中设定的 secret",
    "commands": [
      "data/update_repo.sh"
    ]
  }
}
```

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `logfile` | 否 | 该仓库的日志文件名，位于 `logs/` 下，可带相对子目录（如 `team/deploy.log`）；省略时使用仓库名 |
| `secret` | 是 | 与 Webhook 设置一致的密钥，用于 HMAC 签名校验 |
| `commands` | 是 | 部署脚本路径列表，按顺序逐个通过 `sh` 执行；相对路径相对于服务进程工作目录 |

### 校验规则与热加载

启动时逐条校验配置，以下条目会被跳过并记录日志：仓库名为空、`secret` 为空、`commands` 为空、`logfile` 为绝对路径/含盘符/含 `..` 路径段（省略 `logfile` 时同样校验仓库名）。没有任何有效条目时启动失败。

服务在每次收到 webhook 请求时重新加载配置：重载成功后立即生效，无需重启；重载失败（如配置文件写坏）时记录日志并继续使用上一份配置。

签名按 `X-Hub-Signature-256`（sha256）→ `X-Hub-Signature`（sha1）→ `X-Gitea-Signature`（sha256）→ `X-Gogs-Signature`（sha256）的顺序取第一个非空头校验，使用常量时间比较；事件按 `X-Gitea-Event` → `X-Gogs-Event` → `X-GitHub-Event` 取第一个非空头，须为 `push`。请求报文同时支持 JSON 与表单编码。

## 启动参数

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-h` | `0.0.0.0` | 监听地址 |
| `-p` | `8000` | 监听端口 |
| `-timeout` | `10m` | 单条部署命令的超时时间 |
| `-retries` | `2` | 部署失败后的重试次数 |

## 行为说明

- **调度**：同一仓库的部署任务严格串行，不同仓库之间并行执行；每个仓库的队列上限 100，队列满时立即拒绝，不阻塞 HTTP 请求。
- **重试与超时**：部署失败时按 5s、10s 的退避间隔重试，最多重试 2 次；每条命令独立计算超时，超时后中断该命令。
- **日志**：运行日志位于 `logs/` 目录，每个仓库按 `logfile`（省略时为仓库名）写入独立文件；启动时仅配置加载失败写入 `logs/webhook-go.log`，监听失败（如端口被占用）由 `log.Fatal` 输出到标准错误。
- **HTTP 响应**：验证通过并成功入队返回 200；业务错误（事件不匹配、报文无法解析、仓库未配置、签名错误等）仍返回 200，通过响应体中的 `error` 字段说明原因；非 POST 请求返回 405，报文超过 25 MiB 返回 413，队列满或服务关闭中返回 429。
- **优雅退出**：收到 `SIGINT`/`SIGTERM` 后停止接收新请求，HTTP 服务关闭（含在途请求处理）最多等待 30s，随后等待已入队部署任务完成同样最多 30s（最坏约 60s），超时后中断在途命令退出。

## 平台依赖

部署命令通过 `sh` 执行，运行环境必须提供 `sh`。Linux/macOS 自带；Windows 需在 Git Bash 或 WSL 环境中运行服务。若部署脚本在后台启动常驻进程，请重定向其 stdout/stderr（如 `./server >/dev/null 2>&1 &`），否则后台进程会一直持有命令的输出管道，导致命令在结束后仍等待约 2s 并被判定失败。

## 构建与测试

```bash
go build ./...
go vet ./...
go test ./...
```

CI 在发布时还会运行 `go test -race ./...`。发布流程（`.github/workflows/upload-to-release.yml`）在推送 `v*` tag 时触发：执行校验后通过 `go_pack_embed.sh` 交叉编译全部受支持平台，由 `release_notes.sh` 按提交类型生成发布说明，上传产物并自动创建 Release。
