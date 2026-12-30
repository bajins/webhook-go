package main

// HTTP 层：接收 GitHub / Gitea / Gogs 的 push webhook，校验事件与签名后把部署任务交给 deployer。
// 处理顺序：方法 → 事件头 → 限长读取报文 → 热加载配置 → 解析仓库 → 校验签名 → 入队 → 响应。
// 业务错误沿用 HTTP 200 与 code/description/error 响应结构；仅非 POST 405、报文超限 413、队列满或部署器关闭 429。
// 请求体上限 25 MiB，签名使用 hmac.Equal 常量时间比较，报文同时支持 JSON 与表单编码。

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"
	"time"

	"webhook-go/utils"
)

// maxBodyBytes webhook 请求体大小上限（25 MiB）。
// 变量形式便于测试临时调小。
var maxBodyBytes int64 = 25 << 20

// webhookResponse 统一 JSON 响应结构。
type webhookResponse struct {
	Code        int    `json:"code"`                  // 业务状态码，与 HTTP 状态码保持一致或沿用 200
	Description string `json:"description,omitempty"` // 成功描述
	Error       string `json:"error,omitempty"`       // 错误描述
}

// webhookPayload 仅声明处理所需字段，避免解析整个报文。
type webhookPayload struct {
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

// app 持有 HTTP 层依赖：配置快照与部署器。
type app struct {
	configs  *configStore
	deployer *deployer
}

// StartService 启动服务。
// address/port 为监听地址与端口；store 提供配置快照；
// commandTimeout 为单条部署命令的超时时间；retries 为部署失败后的重试次数。
func StartService(address string, port string, store *configStore, commandTimeout time.Duration, retries int) error {
	dep := newDeployer(context.Background(), runShellCommand, commandTimeout, retries)
	utils.Log2file(fmt.Sprintf("service starting... %s:%s", address, port), "")
	return http.ListenAndServe(fmt.Sprintf("%s:%s", address, port), newHandler(store, dep))
}

// newHandler 构建 HTTP 路由：/ 返回服务状态，/webHooks 接收 push webhook。
// store 为配置快照存储；dep 为部署器。
func newHandler(store *configStore, dep *deployer) http.Handler {
	a := &app{configs: store, deployer: dep}
	mux := http.NewServeMux()
	mux.HandleFunc("/", a.handleIndex)
	mux.HandleFunc("/webHooks", a.handleWebhook)
	return mux
}

// handleIndex 响应首页，用于存活探测。
func (a *app) handleIndex(w http.ResponseWriter, r *http.Request) {
	utils.Log2file(r.Host, "")
	writeJSON(w, http.StatusOK, webhookResponse{Code: http.StatusOK, Description: "service running..."})
}

// handleWebhook 处理 push webhook。
// 依次校验请求方法、事件头、报文大小与内容，热加载配置后按仓库校验签名并入队部署。
func (a *app) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, webhookResponse{Code: http.StatusMethodNotAllowed, Error: "Error Method or unknow request url"})
		return
	}
	if !verifyEvent(r.Header, "push") {
		writeJSON(w, http.StatusOK, webhookResponse{Code: http.StatusOK, Error: "Unmatch x-github-event"})
		return
	}

	// 读取阶段即限制请求体大小，超限时不再继续解析
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, webhookResponse{Code: http.StatusRequestEntityTooLarge, Error: "Request body too large"})
			return
		}
		writeJSON(w, http.StatusOK, webhookResponse{Code: http.StatusOK, Error: "Error Response Body"})
		return
	}
	if len(body) == 0 {
		writeJSON(w, http.StatusOK, webhookResponse{Code: http.StatusOK, Error: "Response Body is empty"})
		return
	}

	// 每次请求尝试热加载配置；失败时记录日志并继续使用上一份快照
	if err := a.configs.Reload(); err != nil {
		log.Printf("重载配置失败，继续使用上一份配置: %v", err)
	}

	repo, err := parsePayload(r, body)
	if err != nil {
		writeJSON(w, http.StatusOK, webhookResponse{Code: http.StatusOK, Error: "Unmatch Response Body"})
		return
	}
	cfg, ok := a.configs.Get()[repo]
	if !ok {
		writeJSON(w, http.StatusOK, webhookResponse{Code: http.StatusOK, Error: "Config is not found"})
		return
	}
	if !verifySignature(r.Header, body, cfg.Secret) {
		utils.Log2file("验证失败", cfg.LogName(repo))
		writeJSON(w, http.StatusOK, webhookResponse{Code: http.StatusOK, Error: "Signature error"})
		return
	}

	// 入队成功后再响应 OK；队列已满或部署器已关闭时拒绝任务并返回 429
	if err := a.deployer.Enqueue(task{repo: repo, config: cfg}); err != nil {
		logName := cfg.LogName(repo)
		switch {
		case errors.Is(err, ErrQueueFull):
			utils.Log2file("部署队列已满，任务被拒绝", logName)
		case errors.Is(err, ErrDeployerClosed):
			utils.Log2file("部署服务已关闭，任务被拒绝", logName)
		default:
			utils.Log2file(fmt.Sprintf("部署任务入队失败：%v", err), logName)
		}
		writeJSON(w, http.StatusTooManyRequests, webhookResponse{Code: http.StatusTooManyRequests, Error: "Deploy queue is full"})
		return
	}
	utils.Log2file("验证通过,启动部署任务", cfg.LogName(repo))
	writeJSON(w, http.StatusOK, webhookResponse{Code: http.StatusOK, Description: "OK"})
}

// verifySignature 校验 webhook 签名。
// h 为请求头；body 为原始请求体；secret 为仓库密钥。
// 按 X-Hub-Signature-256 → X-Hub-Signature → X-Gitea-Signature → X-Gogs-Signature
// 取第一个非空头；前三个与 Gitea/Gogs 使用 sha256，Hub 旧头使用 sha1；无任何头返回 false。
func verifySignature(h http.Header, body []byte, secret string) bool {
	if signature := h.Get("X-Hub-Signature-256"); signature != "" {
		return verifyMAC(signature, body, secret, sha256.New)
	}
	if signature := h.Get("X-Hub-Signature"); signature != "" {
		return verifyMAC(signature, body, secret, sha1.New)
	}
	if signature := h.Get("X-Gitea-Signature"); signature != "" {
		return verifyMAC(signature, body, secret, sha256.New)
	}
	if signature := h.Get("X-Gogs-Signature"); signature != "" {
		return verifyMAC(signature, body, secret, sha256.New)
	}
	return false
}

// verifyMAC 以常量时间比较签名与 HMAC 摘要。
// signature 为头中的签名值，可带 "sha256="/"sha1=" 前缀；body 为原始请求体；
// secret 为密钥；hashFn 为摘要算法构造函数。
func verifyMAC(signature string, body []byte, secret string, hashFn func() hash.Hash) bool {
	signature = strings.TrimSpace(signature)
	// 去掉 "sha256="/"sha1=" 之类的算法前缀，Gitea/Gogs 的裸十六进制不受影响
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

// verifyEvent 校验事件类型。
// h 为请求头；event 为期望的事件名。
// 按 Gitea → Gogs → GitHub 取第一个非空事件头比较，大小写不敏感。
func verifyEvent(h http.Header, event string) bool {
	e := h.Get("X-Gitea-Event")
	if e == "" {
		e = h.Get("X-Gogs-Event")
	}
	if e == "" {
		e = h.Get("X-GitHub-Event")
	}
	return strings.EqualFold(strings.TrimSpace(e), event)
}

// parsePayload 解析 webhook 报文中的仓库 full_name。
// r 为原始请求（表单解析时会复位 Body）；body 为已读取的原始请求体。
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
		// 补齐 Content-Type 后复位 Body，保证 ParseForm 按表单解析（含缺省头的旧版 Gitea）
		r.Header.Set("Content-Type", mediaType)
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

// writeJSON 以 JSON 格式写出响应。
// w 为响应写入器；status 为 HTTP 状态码；resp 为响应体。
func writeJSON(w http.ResponseWriter, status int, resp webhookResponse) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}
