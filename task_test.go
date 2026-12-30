package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fakeRunner 可编排的部署命令执行器，记录调用并在需要时阻塞或失败。
type fakeRunner struct {
	mu      sync.Mutex
	calls   []string
	fail    int
	started chan string
	release <-chan struct{}
}

// run 记录一次调用；started 非空时通知测试，release 非空时阻塞到释放或上下文取消。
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

// callCount 返回累计调用次数。
func (f *fakeRunner) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// waitFor 在 timeout 内轮询 cond，超时则终止测试。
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

// newTestDeployer 创建测试用部署器：缩短退避，并在测试结束时关闭。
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

// TestDeployerSerialPerRepo 验证同一仓库的任务严格串行：前一个任务未完成时，后一个不得启动。
func TestDeployerSerialPerRepo(t *testing.T) {
	started := make(chan string, 4)
	release := make(chan struct{})
	run := &fakeRunner{started: started, release: release}
	dep := newTestDeployer(t, run.run, 0)

	if err := dep.Enqueue(task{repo: "owner/repo", config: Config{Commands: []string{"one.sh"}}}); err != nil {
		t.Fatalf("入队 one.sh 失败: %v", err)
	}
	select {
	case got := <-started:
		if got != "one.sh" {
			t.Fatalf("首个启动命令 = %q，期望 one.sh", got)
		}
	case <-time.After(time.Second):
		t.Fatal("等待 one.sh 启动超时")
	}

	if err := dep.Enqueue(task{repo: "owner/repo", config: Config{Commands: []string{"two.sh"}}}); err != nil {
		t.Fatalf("入队 two.sh 失败: %v", err)
	}
	select {
	case got := <-started:
		t.Fatalf("同仓库任务必须串行，one.sh 未完成时不应启动 %q", got)
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	select {
	case got := <-started:
		if got != "two.sh" {
			t.Fatalf("第二个启动命令 = %q，期望 two.sh", got)
		}
	case <-time.After(time.Second):
		t.Fatal("等待 two.sh 启动超时")
	}
	waitFor(t, time.Second, func() bool { return run.callCount() == 2 })
}

// TestDeployerParallelAcrossRepos 验证不同仓库的任务互不阻塞：两个任务在均未释放时都应启动。
func TestDeployerParallelAcrossRepos(t *testing.T) {
	started := make(chan string, 4)
	release := make(chan struct{})
	run := &fakeRunner{started: started, release: release}
	dep := newTestDeployer(t, run.run, 0)

	if err := dep.Enqueue(task{repo: "owner/a", config: Config{Commands: []string{"a.sh"}}}); err != nil {
		t.Fatalf("入队仓库 a 失败: %v", err)
	}
	if err := dep.Enqueue(task{repo: "owner/b", config: Config{Commands: []string{"b.sh"}}}); err != nil {
		t.Fatalf("入队仓库 b 失败: %v", err)
	}

	got := make(map[string]bool, 2)
	for len(got) < 2 {
		select {
		case script := <-started:
			got[script] = true
		case <-time.After(time.Second):
			t.Fatalf("等待跨仓库并行启动超时，已收到 %v", got)
		}
	}
	if !got["a.sh"] || !got["b.sh"] {
		t.Fatalf("应收到两个仓库的命令，实际 %v", got)
	}
	close(release)
}

// TestDeployerRetriesUntilSuccess 验证失败任务会按重试次数重新执行，直到成功。
func TestDeployerRetriesUntilSuccess(t *testing.T) {
	run := &fakeRunner{fail: 2}
	dep := newTestDeployer(t, run.run, 2)

	if err := dep.Enqueue(task{repo: "owner/repo", config: Config{Commands: []string{"deploy.sh"}}}); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	waitFor(t, time.Second, func() bool { return run.callCount() >= 3 })
}

// TestDeployerStopsOnFirstFailure 验证任务内任一命令失败后立即停止，不再执行后续命令。
func TestDeployerStopsOnFirstFailure(t *testing.T) {
	run := &fakeRunner{fail: 100}
	dep := newTestDeployer(t, run.run, 0)

	if err := dep.Enqueue(task{repo: "owner/repo", config: Config{Commands: []string{"a.sh", "b.sh"}}}); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	waitFor(t, time.Second, func() bool { return run.callCount() >= 1 })
	time.Sleep(50 * time.Millisecond)

	run.mu.Lock()
	calls := append([]string(nil), run.calls...)
	run.mu.Unlock()
	if len(calls) != 1 || calls[0] != "a.sh" {
		t.Fatalf("首条命令失败后应停止，实际调用 %v", calls)
	}
}

// TestRunShellCommandWaitDelay 验证脚本遗留的后台进程持有输出管道时，命令仍能在超时后经 WaitDelay 返回。
func TestRunShellCommandWaitDelay(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("环境缺少 sh，跳过")
	}
	scriptPath := filepath.Join(t.TempDir(), "hold_pipe.sh")
	// 后台 sleep 继承 stdout/stderr 并持有管道，wait 让 sh 存活到被超时杀掉
	if err := os.WriteFile(scriptPath, []byte("sleep 10 & echo started; wait\n"), 0o644); err != nil {
		t.Fatalf("写入测试脚本失败: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := runShellCommand(ctx, scriptPath)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("后台进程持有管道且命令已被超时取消，应返回错误")
	}
	if elapsed >= 4*time.Second {
		t.Fatalf("命令耗时 %s，后台进程持有管道时未在 WaitDelay 内返回", elapsed)
	}
}

// TestDeployerCommandTimeout 验证单条命令超时后上下文被取消，命令能感知并返回。
func TestDeployerCommandTimeout(t *testing.T) {
	done := make(chan struct{})
	run := commandRunner(func(ctx context.Context, script string) (string, error) {
		<-ctx.Done()
		close(done)
		return "", ctx.Err()
	})
	dep := newTestDeployer(t, run, 0)
	dep.timeout = 20 * time.Millisecond

	if err := dep.Enqueue(task{repo: "owner/repo", config: Config{Commands: []string{"slow.sh"}}}); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("命令未在超时后中断")
	}
}

// TestDeployerQueueFull 验证队列容量耗尽后入队立即失败，不阻塞调用方。
func TestDeployerQueueFull(t *testing.T) {
	started := make(chan string, 4)
	release := make(chan struct{})
	run := &fakeRunner{started: started, release: release}
	dep := newTestDeployer(t, run.run, 0)
	dep.capacity = 2

	if err := dep.Enqueue(task{repo: "owner/repo", config: Config{Commands: []string{"one.sh"}}}); err != nil {
		t.Fatalf("首个任务应入队成功: %v", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("等待首个任务启动超时")
	}

	// 首个任务已被 worker 取走，队列为空；再入队 2 个正好占满容量
	for i := 0; i < 2; i++ {
		if err := dep.Enqueue(task{repo: "owner/repo", config: Config{Commands: []string{"queued.sh"}}}); err != nil {
			t.Fatalf("第 %d 个排队任务应入队成功: %v", i+1, err)
		}
	}
	err := dep.Enqueue(task{repo: "owner/repo", config: Config{Commands: []string{"overflow.sh"}}})
	if !errors.Is(err, ErrQueueFull) {
		t.Fatalf("队列已满时应返回 ErrQueueFull，实际 %v", err)
	}
	close(release)
}

// TestDeployerShutdown 验证关闭超时会取消在途命令并返回上下文的超时错误，且之后拒绝新任务。
func TestDeployerShutdown(t *testing.T) {
	started := make(chan string, 4)
	release := make(chan struct{})
	run := &fakeRunner{started: started, release: release}
	dep := newTestDeployer(t, run.run, 0)

	if err := dep.Enqueue(task{repo: "owner/repo", config: Config{Commands: []string{"one.sh"}}}); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("等待任务启动超时")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := dep.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown 应返回 DeadlineExceeded，实际 %v", err)
	}

	err := dep.Enqueue(task{repo: "owner/repo", config: Config{Commands: []string{"late.sh"}}})
	if !errors.Is(err, ErrDeployerClosed) {
		t.Fatalf("关闭后入队应返回 ErrDeployerClosed，实际 %v", err)
	}
}
