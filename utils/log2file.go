package utils

// 日志文件写入工具。
// 核心逻辑：把内容按「[时间戳]内容」单行格式追加写入 logsDir 下的指定日志文件，
// 文件名带子目录时自动创建目录。logsDir 是包级变量仅供测试覆盖，写入过程不修改它。

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

var (
	logsDir = "logs"
)

// Log2file 追加写入一行日志。
// content 为日志正文；logName 为相对 logsDir 的日志文件名，为空时使用 webhook-go.log。
func Log2file(content, logName string) {
	if logName == "" {
		logName = "webhook-go.log"
	}
	logPath := filepath.Join(logsDir, logName)
	// 日志文件可能带子目录，先确保父目录存在
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	// 单次写入整行，保证时间戳与正文在同一行内完成
	if _, err := fmt.Fprintf(f, "[%s]%s\n", time.Now().Format("2006-01-02 15:04:05"), content); err != nil {
		return
	}
}
