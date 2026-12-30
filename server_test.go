package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// signSHA256 计算 body 的 HMAC-SHA256 并返回十六进制字符串。
// body 为待签名内容；secret 为签名密钥。
func signSHA256(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// signSHA1 计算 body 的 HMAC-SHA1 并返回十六进制字符串。
// body 为待签名内容；secret 为签名密钥。
func signSHA1(body []byte, secret string) string {
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// TestVerifySignatureHeaders 验证四种签名头在签名正确时通过、密钥错误时拒绝。
func TestVerifySignatureHeaders(t *testing.T) {
	body := []byte(`{"repository":{"full_name":"owner/repo"}}`)
	secret := "s3cret"
	cases := []struct {
		name   string
		header string
		value  string
	}{
		{"X-Hub-Signature-256", "X-Hub-Signature-256", "sha256=" + signSHA256(body, secret)},
		{"X-Hub-Signature", "X-Hub-Signature", "sha1=" + signSHA1(body, secret)},
		{"X-Gitea-Signature", "X-Gitea-Signature", signSHA256(body, secret)},
		{"X-Gogs-Signature", "X-Gogs-Signature", signSHA256(body, secret)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := http.Header{}
			h.Set(c.header, c.value)
			if !verifySignature(h, body, secret) {
				t.Fatalf("%s 正确签名应通过校验", c.header)
			}
			if verifySignature(h, body, "wrong-secret") {
				t.Fatalf("%s 错误密钥应拒绝", c.header)
			}
		})
	}
}

// TestVerifySignatureMalformed 验证畸形签名头一律安全拒绝且不 panic。
func TestVerifySignatureMalformed(t *testing.T) {
	body := []byte(`{"repository":{"full_name":"owner/repo"}}`)
	for _, value := range []string{"", "nonsense", "sha256=", "=", "sha256=zzzz", "sha1=abc"} {
		h := http.Header{}
		if value != "" {
			h.Set("X-Hub-Signature-256", value)
		}
		if verifySignature(h, body, "s3cret") {
			t.Fatalf("畸形签名 %q 应被拒绝", value)
		}
	}
}

// TestVerifySignatureHeaderPriority 验证 X-Hub-Signature-256 优先于 X-Hub-Signature：
// 256 正确时即使 sha1 错误也通过，256 错误时即使 sha1 正确也必须拒绝。
func TestVerifySignatureHeaderPriority(t *testing.T) {
	body := []byte(`{"repository":{"full_name":"owner/repo"}}`)
	secret := "s3cret"

	h := http.Header{}
	h.Set("X-Hub-Signature-256", "sha256="+signSHA256(body, secret))
	h.Set("X-Hub-Signature", "sha1="+signSHA1(body, "wrong-secret"))
	if !verifySignature(h, body, secret) {
		t.Fatal("256 头正确时应忽略错误的 sha1 头并通过")
	}

	h = http.Header{}
	h.Set("X-Hub-Signature-256", "sha256="+signSHA256(body, "wrong-secret"))
	h.Set("X-Hub-Signature", "sha1="+signSHA1(body, secret))
	if verifySignature(h, body, secret) {
		t.Fatal("256 头错误时即使 sha1 正确也必须拒绝")
	}
}

// TestVerifyEvent 验证事件头匹配与优先级：Gitea > Gogs > GitHub，大小写不敏感。
func TestVerifyEvent(t *testing.T) {
	h := http.Header{}
	h.Set("X-GitHub-Event", "push")
	if !verifyEvent(h, "push") {
		t.Fatal("X-GitHub-Event: push 应匹配 push")
	}
	if verifyEvent(h, "Pull") {
		t.Fatal("事件名与期望不一致时应拒绝")
	}

	h = http.Header{}
	h.Set("X-GitHub-Event", "Pull")
	if verifyEvent(h, "push") {
		t.Fatal("pull 事件不应匹配 push")
	}

	h = http.Header{}
	h.Set("X-GitHub-Event", "PUSH")
	if !verifyEvent(h, "push") {
		t.Fatal("事件比较应大小写不敏感")
	}

	// Gitea 优先于 Gogs/GitHub
	h = http.Header{}
	h.Set("X-Gitea-Event", "pull")
	h.Set("X-Gogs-Event", "push")
	h.Set("X-GitHub-Event", "push")
	if verifyEvent(h, "push") {
		t.Fatal("存在非空 X-Gitea-Event 时应以其为准")
	}

	// Gogs 优先于 GitHub
	h = http.Header{}
	h.Set("X-Gogs-Event", "push")
	h.Set("X-GitHub-Event", "pull")
	if !verifyEvent(h, "push") {
		t.Fatal("X-Gogs-Event 应优先于 X-GitHub-Event")
	}

	if verifyEvent(http.Header{}, "push") {
		t.Fatal("无事件头应拒绝")
	}
}

// newPayloadRequest 构造带指定 Content-Type 的 POST 请求。
// contentType 为空表示不设置 Content-Type；body 为请求体。
func newPayloadRequest(contentType string, body []byte) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/webHooks", bytes.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	return r
}

// TestParsePayloadJSONWithCharset 验证带 charset 参数的 JSON 报文能正确解析仓库名。
func TestParsePayloadJSONWithCharset(t *testing.T) {
	body := []byte(`{"repository":{"full_name":"owner/repo"}}`)
	repo, err := parsePayload(newPayloadRequest("application/json; charset=utf-8", body), body)
	if err != nil {
		t.Fatalf("解析 JSON 报文失败: %v", err)
	}
	if repo != "owner/repo" {
		t.Fatalf("仓库名 = %q，期望 owner/repo", repo)
	}
}

// TestParsePayloadForm 验证表单编码报文能正确解析 payload 字段中的仓库名。
func TestParsePayloadForm(t *testing.T) {
	body := []byte(url.Values{"payload": {`{"repository":{"full_name":"owner/repo"}}`}}.Encode())
	repo, err := parsePayload(newPayloadRequest("application/x-www-form-urlencoded", body), body)
	if err != nil {
		t.Fatalf("解析表单报文失败: %v", err)
	}
	if repo != "owner/repo" {
		t.Fatalf("仓库名 = %q，期望 owner/repo", repo)
	}
}

// TestParsePayloadFormWithoutContentType 验证缺少 Content-Type 时按表单解析（兼容旧版 Gitea）。
func TestParsePayloadFormWithoutContentType(t *testing.T) {
	body := []byte(url.Values{"payload": {`{"repository":{"full_name":"owner/repo"}}`}}.Encode())
	repo, err := parsePayload(newPayloadRequest("", body), body)
	if err != nil {
		t.Fatalf("缺少 Content-Type 的表单报文应能解析: %v", err)
	}
	if repo != "owner/repo" {
		t.Fatalf("仓库名 = %q，期望 owner/repo", repo)
	}
}

// TestParsePayloadErrors 验证各类非法报文均返回错误。
func TestParsePayloadErrors(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		body        string
	}{
		{"无 payload 字段", "application/x-www-form-urlencoded", url.Values{"other": {"x"}}.Encode()},
		{"非法 JSON", "application/json", `{broken`},
		{"缺少 full_name", "application/json", `{}`},
		{"不支持的类型", "text/plain", `{"repository":{"full_name":"owner/repo"}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := []byte(c.body)
			if _, err := parsePayload(newPayloadRequest(c.contentType, body), body); err == nil {
				t.Fatalf("非法报文（%s）应返回错误", c.name)
			}
		})
	}
}

// testConfigJSON 测试用配置：仓库 owner/repo，密钥 s3cret，部署命令 deploy.sh。
const testConfigJSON = `{"owner/repo": {"logfile": "test-repo.log", "secret": "s3cret", "commands": ["deploy.sh"]}}`

// newTestHandler 构建使用临时配置与假命令执行器的 handler。
// run 为假命令执行器，用于捕获部署命令；configJSON 为临时配置文件内容。
func newTestHandler(t *testing.T, run *fakeRunner, configJSON string) (http.Handler, *deployer) {
	t.Helper()
	store, err := newConfigStore(writeConfigFile(t, configJSON))
	if err != nil {
		t.Fatalf("加载测试配置失败: %v", err)
	}
	dep := newTestDeployer(t, run.run, 0)
	return newHandler(store, dep), dep
}

// performRequest 通过 handler 发送请求并解析 JSON 响应。
// h 为待测 handler；method/path/body 为请求要素；headers 为附加请求头。
// 返回 HTTP 状态码与解析后的响应体。
func performRequest(t *testing.T, h http.Handler, method, path string, body []byte, headers map[string]string) (int, webhookResponse) {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var resp webhookResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是合法 JSON：%q，错误 %v", rec.Body.String(), err)
	}
	return rec.Code, resp
}

// validWebhookHeaders 返回签名正确、事件为 push 的 JSON 请求头。
// body 为请求体；secret 为签名密钥。
func validWebhookHeaders(body []byte, secret string) map[string]string {
	return map[string]string{
		"Content-Type":        "application/json",
		"X-GitHub-Event":      "push",
		"X-Hub-Signature-256": "sha256=" + signSHA256(body, secret),
	}
}

// TestWebhookRejectsNonPost 验证非 POST 请求返回 405 与统一错误描述。
func TestWebhookRejectsNonPost(t *testing.T) {
	h, _ := newTestHandler(t, &fakeRunner{}, testConfigJSON)
	code, resp := performRequest(t, h, http.MethodGet, "/webHooks", nil, nil)
	if code != http.StatusMethodNotAllowed {
		t.Fatalf("HTTP 状态码 = %d，期望 405", code)
	}
	if resp.Code != http.StatusMethodNotAllowed {
		t.Fatalf("响应 code = %d，期望 405", resp.Code)
	}
	if resp.Error != "Error Method or unknow request url" {
		t.Fatalf("error = %q，期望 Error Method or unknow request url", resp.Error)
	}
}

// TestWebhookRejectsWrongEvent 验证非 push 事件返回 200 与事件不匹配错误。
func TestWebhookRejectsWrongEvent(t *testing.T) {
	h, _ := newTestHandler(t, &fakeRunner{}, testConfigJSON)
	body := []byte(`{"repository":{"full_name":"owner/repo"}}`)
	headers := map[string]string{"Content-Type": "application/json", "X-GitHub-Event": "pull"}
	code, resp := performRequest(t, h, http.MethodPost, "/webHooks", body, headers)
	if code != http.StatusOK || resp.Code != http.StatusOK {
		t.Fatalf("状态码 = %d/%d，期望 200/200", code, resp.Code)
	}
	if resp.Error != "Unmatch x-github-event" {
		t.Fatalf("error = %q，期望 Unmatch x-github-event", resp.Error)
	}
}

// TestWebhookEmptyBody 验证空请求体返回 200 与空报文错误。
func TestWebhookEmptyBody(t *testing.T) {
	h, _ := newTestHandler(t, &fakeRunner{}, testConfigJSON)
	headers := map[string]string{"X-GitHub-Event": "push"}
	code, resp := performRequest(t, h, http.MethodPost, "/webHooks", nil, headers)
	if code != http.StatusOK || resp.Code != http.StatusOK {
		t.Fatalf("状态码 = %d/%d，期望 200/200", code, resp.Code)
	}
	if resp.Error != "Response Body is empty" {
		t.Fatalf("error = %q，期望 Response Body is empty", resp.Error)
	}
}

// TestWebhookRejectsOversizedBody 验证超过上限的请求体返回 413。
func TestWebhookRejectsOversizedBody(t *testing.T) {
	oldMax := maxBodyBytes
	maxBodyBytes = 1024
	t.Cleanup(func() { maxBodyBytes = oldMax })

	h, _ := newTestHandler(t, &fakeRunner{}, testConfigJSON)
	headers := map[string]string{"Content-Type": "application/json", "X-GitHub-Event": "push"}
	body := bytes.Repeat([]byte("a"), 2048)
	code, resp := performRequest(t, h, http.MethodPost, "/webHooks", body, headers)
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("HTTP 状态码 = %d，期望 413", code)
	}
	if resp.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("响应 code = %d，期望 413", resp.Code)
	}
	if resp.Error != "Request body too large" {
		t.Fatalf("error = %q，期望 Request body too large", resp.Error)
	}
}

// TestWebhookVerifiesAndEnqueues 验证签名正确的请求返回 OK，且部署任务按配置命令入队执行。
func TestWebhookVerifiesAndEnqueues(t *testing.T) {
	started := make(chan string, 1)
	run := &fakeRunner{started: started}
	h, _ := newTestHandler(t, run, testConfigJSON)
	body := []byte(`{"repository":{"full_name":"owner/repo"}}`)
	code, resp := performRequest(t, h, http.MethodPost, "/webHooks", body, validWebhookHeaders(body, "s3cret"))
	if code != http.StatusOK || resp.Code != http.StatusOK {
		t.Fatalf("状态码 = %d/%d，期望 200/200", code, resp.Code)
	}
	if resp.Description != "OK" {
		t.Fatalf("description = %q，期望 OK", resp.Description)
	}
	select {
	case got := <-started:
		if got != "deploy.sh" {
			t.Fatalf("执行的命令 = %q，期望 deploy.sh", got)
		}
	case <-time.After(time.Second):
		t.Fatal("等待部署任务启动超时")
	}
}

// TestWebhookRejectsBadSignature 验证签名错误返回 200 与签名错误，且任务不入队。
func TestWebhookRejectsBadSignature(t *testing.T) {
	run := &fakeRunner{}
	h, _ := newTestHandler(t, run, testConfigJSON)
	body := []byte(`{"repository":{"full_name":"owner/repo"}}`)
	code, resp := performRequest(t, h, http.MethodPost, "/webHooks", body, validWebhookHeaders(body, "wrong-secret"))
	if code != http.StatusOK || resp.Code != http.StatusOK {
		t.Fatalf("状态码 = %d/%d，期望 200/200", code, resp.Code)
	}
	if resp.Error != "Signature error" {
		t.Fatalf("error = %q，期望 Signature error", resp.Error)
	}
	if run.callCount() != 0 {
		t.Fatal("签名错误时不应执行部署命令")
	}
}

// TestWebhookUnknownRepo 验证仓库不在配置中时返回 200 与未找到错误。
func TestWebhookUnknownRepo(t *testing.T) {
	run := &fakeRunner{}
	h, _ := newTestHandler(t, run, testConfigJSON)
	body := []byte(`{"repository":{"full_name":"other/repo"}}`)
	code, resp := performRequest(t, h, http.MethodPost, "/webHooks", body, validWebhookHeaders(body, "s3cret"))
	if code != http.StatusOK || resp.Code != http.StatusOK {
		t.Fatalf("状态码 = %d/%d，期望 200/200", code, resp.Code)
	}
	if resp.Error != "Config is not found" {
		t.Fatalf("error = %q，期望 Config is not found", resp.Error)
	}
	if run.callCount() != 0 {
		t.Fatal("未知仓库不应执行部署命令")
	}
}

// TestWebhookInvalidPayload 验证缺少 repository.full_name 的报文返回 200 与报文错误且不 panic。
func TestWebhookInvalidPayload(t *testing.T) {
	h, _ := newTestHandler(t, &fakeRunner{}, testConfigJSON)
	body := []byte(`{}`)
	code, resp := performRequest(t, h, http.MethodPost, "/webHooks", body, validWebhookHeaders(body, "s3cret"))
	if code != http.StatusOK || resp.Code != http.StatusOK {
		t.Fatalf("状态码 = %d/%d，期望 200/200", code, resp.Code)
	}
	if resp.Error != "Unmatch Response Body" {
		t.Fatalf("error = %q，期望 Unmatch Response Body", resp.Error)
	}
}

// TestWebhookQueueFullReturns429 验证仓库队列满时第三个请求返回 429。
func TestWebhookQueueFullReturns429(t *testing.T) {
	started := make(chan string, 4)
	release := make(chan struct{})
	defer close(release)
	run := &fakeRunner{started: started, release: release}
	h, dep := newTestHandler(t, run, testConfigJSON)
	dep.capacity = 1

	body := []byte(`{"repository":{"full_name":"owner/repo"}}`)
	headers := validWebhookHeaders(body, "s3cret")

	code, resp := performRequest(t, h, http.MethodPost, "/webHooks", body, headers)
	if code != http.StatusOK || resp.Description != "OK" {
		t.Fatalf("首个请求应入队成功，实际 %d/%q", code, resp.Description)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("等待首个部署任务启动超时")
	}

	// worker 忙于首个任务，第二个请求占满容量为 1 的缓冲队列
	code, resp = performRequest(t, h, http.MethodPost, "/webHooks", body, headers)
	if code != http.StatusOK || resp.Description != "OK" {
		t.Fatalf("第二个请求应入队成功，实际 %d/%q", code, resp.Description)
	}

	code, resp = performRequest(t, h, http.MethodPost, "/webHooks", body, headers)
	if code != http.StatusTooManyRequests {
		t.Fatalf("HTTP 状态码 = %d，期望 429", code)
	}
	if resp.Code != http.StatusTooManyRequests {
		t.Fatalf("响应 code = %d，期望 429", resp.Code)
	}
	if resp.Error != "Deploy queue is full" {
		t.Fatalf("error = %q，期望 Deploy queue is full", resp.Error)
	}
}

// TestWebhookClosedDeployerReturns429 验证部署器已关闭时同样返回 429 与队列满描述。
func TestWebhookClosedDeployerReturns429(t *testing.T) {
	h, dep := newTestHandler(t, &fakeRunner{}, testConfigJSON)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := dep.Shutdown(ctx); err != nil {
		t.Fatalf("关闭部署器失败: %v", err)
	}

	body := []byte(`{"repository":{"full_name":"owner/repo"}}`)
	code, resp := performRequest(t, h, http.MethodPost, "/webHooks", body, validWebhookHeaders(body, "s3cret"))
	if code != http.StatusTooManyRequests || resp.Code != http.StatusTooManyRequests {
		t.Fatalf("状态码 = %d/%d，期望 429/429", code, resp.Code)
	}
	if resp.Error != "Deploy queue is full" {
		t.Fatalf("error = %q，期望 Deploy queue is full", resp.Error)
	}
}

// TestIndex 验证首页返回服务运行状态。
func TestIndex(t *testing.T) {
	h, _ := newTestHandler(t, &fakeRunner{}, testConfigJSON)
	code, resp := performRequest(t, h, http.MethodGet, "/", nil, nil)
	if code != http.StatusOK || resp.Code != http.StatusOK {
		t.Fatalf("状态码 = %d/%d，期望 200/200", code, resp.Code)
	}
	if resp.Description != "service running..." {
		t.Fatalf("description = %q，期望 service running...", resp.Description)
	}
}
