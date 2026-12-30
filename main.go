package main

// 程序入口：解析启动参数，加载配置并构建部署器与 HTTP 服务器。
// 收到 SIGINT/SIGTERM 后先停止接收新请求并等待在途请求结束，再等待部署任务完成，实现优雅退出；
// 仅启动阶段参数校验或配置加载失败会终止进程。

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"webhook-go/utils"
)

// main 解析启动参数并启动 webhook 服务。
// -h 为监听地址（默认 0.0.0.0）；-p 为监听端口（默认 8000）；
// -timeout 为单条部署命令的超时时间（默认 10m）；-retries 为部署失败后的重试次数（默认 2）。
func main() {
	host := flag.String("h", "0.0.0.0", "监听地址")
	port := flag.String("p", "8000", "监听端口")
	commandTimeout := flag.Duration("timeout", 10*time.Minute, "单条部署命令的超时时间")
	retries := flag.Int("retries", 2, "部署失败后的重试次数")
	flag.Parse()

	// 非法值会让超时/重试逻辑失去意义，启动阶段直接拒绝
	if *retries < 0 || *commandTimeout <= 0 {
		log.Fatalf("启动参数无效: -retries 必须 >= 0，-timeout 必须 > 0（当前 -retries=%d, -timeout=%s）", *retries, *commandTimeout)
	}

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
		// 只有非正常关闭的监听错误才终止进程
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal("ListenAndServe error: ", err)
		}
	case sig := <-sigCh:
		log.Printf("收到信号 %s，开始优雅退出", sig)
		// 先关闭 HTTP 服务并等待在途请求处理完，再等待部署队列中的任务完成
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
