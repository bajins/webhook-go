package main

// 部署层：按仓库维护串行队列，跨仓库并行执行部署命令。
// 每个仓库首次入队时创建独立 worker 与带缓冲通道，保证同仓库任务严格串行、不同仓库互不阻塞；
// 队列满时立即返回 ErrQueueFull，绝不阻塞 HTTP 请求。命令执行带超时与有限重试，第 n 次重试前等待 backoff*n。
// Shutdown 关闭全部队列并等待 worker 退出；等待超时则取消上下文以中断在途命令，再等待 worker 回收。

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"webhook-go/utils"
)

var (
	// ErrQueueFull 表示目标仓库的部署队列已满，任务被拒绝。
	ErrQueueFull = errors.New("deploy queue is full")
	// ErrDeployerClosed 表示部署器已关闭，不再接受新任务。
	ErrDeployerClosed = errors.New("deployer is closed")
)

// commandRunner 执行一条部署命令并返回合并后的输出。
// ctx 用于超时与取消；script 为脚本路径。
type commandRunner func(ctx context.Context, script string) (string, error)

// commandWaitDelay 限制 shell 被终止后等待输出管道关闭的时长。
// 脚本可能留下持有 stdout/stderr 的后台进程，只杀 sh 不会让管道 EOF；
// 该上限到期后强制关闭管道，避免命令超时与优雅退出被无限期阻塞。
const commandWaitDelay = 2 * time.Second

// runShellCommand 通过 sh 执行脚本，返回标准输出与标准错误合并后的内容。
// ctx 用于控制命令超时与取消；script 为脚本路径，相对路径先解析为绝对路径。
func runShellCommand(ctx context.Context, script string) (string, error) {
	absPath, err := filepath.Abs(script)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "sh", absPath)
	// 上下文取消只杀 sh 本身，后台进程仍可能持有输出管道；
	// WaitDelay 到期后强制关闭管道，保证 CombinedOutput 不会无限等待 EOF。
	cmd.WaitDelay = commandWaitDelay
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// task 表示一次部署任务。
// config 为入队时刻的配置快照，避免任务执行期间被热加载改动。
type task struct {
	repo   string
	config Config
}

// deployer 按仓库调度部署任务：同仓库串行、跨仓库并行。
type deployer struct {
	ctx     context.Context
	cancel  context.CancelFunc
	run     commandRunner
	timeout time.Duration
	retries int

	backoff  time.Duration // 重试退避基数，第 n 次重试前等待 backoff*n
	capacity int           // 每个仓库队列的缓冲容量

	mu     sync.Mutex
	closed bool
	queues map[string]chan task
	wg     sync.WaitGroup
}

// newDeployer 创建部署器。
// ctx 为部署器生命周期的父上下文；run 为命令执行函数；
// timeout 为单条命令超时；retries 为失败后的重试次数。
func newDeployer(ctx context.Context, run commandRunner, timeout time.Duration, retries int) *deployer {
	dctx, cancel := context.WithCancel(ctx)
	return &deployer{
		ctx:      dctx,
		cancel:   cancel,
		run:      run,
		timeout:  timeout,
		retries:  retries,
		backoff:  5 * time.Second,
		capacity: 100,
		queues:   make(map[string]chan task),
	}
}

// Enqueue 尝试把任务放入对应仓库的队列。
// t 为待入队任务。部署器已关闭时返回 ErrDeployerClosed；队列已满时返回 ErrQueueFull。
// 发送在持有互斥锁时以非阻塞方式进行，与 Shutdown 关闭通道互斥，避免向已关闭通道发送。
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

// Shutdown 停止接受新任务并等待所有 worker 退出。
// ctx 为关闭期限；期限内未完成时取消部署器上下文以中断在途命令，等待 worker 回收后返回 ctx 的错误。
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
	go func() {
		d.wg.Wait()
		close(done)
	}()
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

// worker 串行消费单个仓库队列中的任务，队列关闭或部署器被取消后退出。
// ch 为该仓库的任务通道。
func (d *deployer) worker(ch <-chan task) {
	defer d.wg.Done()
	for t := range ch {
		// 关闭流程已取消上下文时，剩余排队任务不再执行
		if d.ctx.Err() != nil {
			return
		}
		d.execute(t)
	}
}

// execute 执行一个任务，失败时按退避策略重试，所有尝试失败后放弃并返回 false。
// t 为待执行任务。
func (d *deployer) execute(t task) bool {
	logName := t.config.LogName(t.repo)
	for attempt := 0; attempt <= d.retries; attempt++ {
		if attempt > 0 {
			// 第 attempt 次重试前退避 backoff*attempt，期间部署器关闭则放弃
			select {
			case <-time.After(d.backoff * time.Duration(attempt)):
			case <-d.ctx.Done():
				return false
			}
		}
		if d.runTask(t) {
			return true
		}
		if attempt == d.retries {
			utils.Log2file("部署失败，已达最大重试次数，放弃任务", logName)
		} else {
			utils.Log2file(fmt.Sprintf("部署失败，%s 后进行第 %d 次重试", d.backoff*time.Duration(attempt+1), attempt+1), logName)
		}
	}
	return false
}

// runTask 依次执行任务中的全部命令，任一命令失败立即返回 false。
// t 为待执行任务；每条命令独立超时，超时或部署器关闭都会中断命令。
func (d *deployer) runTask(t task) bool {
	logName := t.config.LogName(t.repo)
	for _, script := range t.config.Commands {
		ctx, cancel := context.WithTimeout(d.ctx, d.timeout)
		out, err := d.run(ctx, script)
		cancel()
		utils.Log2file(fmt.Sprintf("%s执行结果：%s", script, out), logName)
		if err != nil {
			utils.Log2file(fmt.Sprintf("部署失败：%s %s", script, err), logName)
			return false
		}
		utils.Log2file(fmt.Sprintf("部署成功：%s", script), logName)
	}
	return true
}
