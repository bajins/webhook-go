package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
	"webhook-go/utils"
)

// StartService 启动服务
// commandTimeout 为单条部署命令的超时时间，retries 为部署失败后的重试次数。
func StartService(address string, port string, store *configStore, commandTimeout time.Duration, retries int) error {
	dep := newDeployer(context.Background(), runShellCommand, commandTimeout, retries)
	http.HandleFunc("/", index)
	http.HandleFunc("/webHooks", func(w http.ResponseWriter, r *http.Request) {
		webHooks(w, r, store, dep)
	})

	utils.Log2file(fmt.Sprintf("service starting... %s:%s", address, port), "")
	return http.ListenAndServe(fmt.Sprintf("%s:%s", address, port), nil)
}

// 首页
func index(w http.ResponseWriter, r *http.Request) {
	utils.Log2file(string(r.URL.Host), "")
	fmt.Fprintln(w, "{\"code\":200, \"description\":\"service running...\"}")
}

// 自动编译
func webHooks(w http.ResponseWriter, r *http.Request, store *configStore, dep *deployer) {
	// 每次请求尝试热加载配置；失败时记录日志并继续使用上一份快照
	if err := store.Reload(); err != nil {
		log.Printf("重载配置失败，继续使用上一份配置: %v", err)
	}
	configs := store.Get()
	if strings.ToUpper(r.Method) != "POST" {
		fmt.Fprintln(w, "{\"code\":200, \"error\":\"Error Method or unknow request url\"}")
		return
	}
	if !VerifyEvent(r.Header, "push") {
		fmt.Fprintln(w, "{\"code\":200, \"error\":\"Unmatch x-github-event\"}")
		return
	}
	bodyContent, err := io.ReadAll(r.Body)
	if err != nil {
		fmt.Fprintln(w, "{\"code\":200, \"error\":\"Error Response Body\"}")
		return
	}
	defer r.Body.Close()
	if len(bodyContent) <= 0 {
		fmt.Fprintln(w, "{\"code\":200, \"error\":\"Response Body is empty\"}")
		return
	}

	var contentMap map[string]interface{}

	ct := r.Header.Get("Content-Type")
	// 针对`Gitea`请使用`v1.10.0-rc2`以下版本issue
	// https://github.com/go-gitea/gitea/issues/7700
	if ct == "" || len(ct) <= 0 {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		ct = r.Header.Get("Content-Type")
	}
	ct = strings.ToLower(ct)
	if ct == "application/x-www-form-urlencoded" {
		// 恢复Body内容
		r.Body = io.NopCloser(bytes.NewBuffer(bodyContent))
		// 解析参数，填充到Form、PostForm
		err = r.ParseForm()
		if r.Form == nil || len(r.Form) <= 0 {
			fmt.Fprintln(w, "{\"code\":200, \"error\":\"Response Body is empty\"}")
			return
		}
		payload := r.Form["payload"][0]
		json.Unmarshal([]byte(payload), &contentMap)
	} else if ct == "application/json" {
		err = json.Unmarshal(bodyContent, &contentMap)
		if err != nil {
			fmt.Fprintln(w, "{\"code\":200, \"error\":\"Unmatch Response Body\"}")
			return
		}
	}
	if contentMap == nil || contentMap["repository"] == nil {
		fmt.Fprintln(w, "{\"code\":200, \"error\":\"Unmatch Response Body\"}")
		return
	}
	id := contentMap["repository"].(map[string]interface{})["full_name"].(string)
	//id = strings.ToLower(id)
	cfg, ok := configs[id]
	log.Println("full_name：", id, "，当前配置：", cfg)
	if !ok {
		fmt.Fprintln(w, "{\"code\":200, \"error\":\"Config is not found\"}")
		return
	}

	if !VerifySignature(r.Header, string(bodyContent), cfg.Secret) {
		utils.Log2file("验证失败", cfg.Logfile)
		fmt.Fprintln(w, "{\"code\":200, \"error\":\"Signature error\"}")
		return
	}
	// 入队成功后再响应 OK；队列已满或部署器已关闭时拒绝任务并返回 429
	if err := dep.Enqueue(task{repo: id, config: cfg}); err != nil {
		if errors.Is(err, ErrQueueFull) {
			utils.Log2file("部署队列已满，任务被拒绝", cfg.LogName(id))
		} else {
			utils.Log2file("部署服务已关闭，任务被拒绝", cfg.LogName(id))
		}
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprintln(w, "{\"code\":429, \"error\":\"Deploy queue is full\"}")
		return
	}
	fmt.Fprintln(w, "{\"code\":200, \"description\":\"OK\"}")
	utils.Log2file("验证通过,启动部署任务", cfg.Logfile)
}

// VerifySignature 验证Signature
func VerifySignature(header http.Header, data string, secret string) bool {
	signature := header.Get("X-Hub-Signature")
	if signature != "" && len(signature) > 0 {
		signature = strings.Split(signature, "=")[1]
		return signature == utils.ComputeHash1(data, secret)
	}
	signature = header.Get("X-Gitea-Signature")

	if signature == "" || len(signature) <= 0 {
		signature = header.Get("X-Gogs-Signature")
	}
	return signature == utils.ComputeHmacSha256(data, secret)
}

// VerifyEvent 验证Event
func VerifyEvent(header http.Header, event string) bool {
	e := header.Get("X-Gitea-Event")

	if e == "" || len(e) <= 0 {
		e = header.Get("X-Gogs-Event")
	}
	if e == "" || len(e) <= 0 {
		e = header.Get("X-GitHub-Event")
	}
	return event == strings.Trim(e, "UTF-8")
}
