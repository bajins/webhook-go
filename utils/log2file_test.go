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
