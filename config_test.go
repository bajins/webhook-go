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
