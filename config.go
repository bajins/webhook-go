package main

// 配置层：从 JSON 文件加载仓库 webhook 配置并逐条校验。
// 校验通过的配置以原子快照（atomic.Pointer）形式保存：Reload 生成全新 map 后整体替换，
// 读取方无需加锁；重载失败时保留上一份快照，避免一次写坏配置文件导致服务不可用。

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
)

// configPath 配置文件路径，相对进程工作目录。
const configPath = "data/config.json"

// Config 单个仓库的 webhook 配置。
type Config struct {
	Logfile  string   `json:"logfile"`
	Secret   string   `json:"secret"`
	Commands []string `json:"commands"`
}

// LogName 返回该仓库写日志时使用的日志文件名。
// repo 为配置键（仓库 full_name）；未配置 Logfile 时回退为 repo。
func (c Config) LogName(repo string) string {
	if c.Logfile == "" {
		return repo
	}
	return c.Logfile
}

// configStore 持有配置快照，Reload 成功后原子替换，Get 无锁读取。
type configStore struct {
	path    string
	current atomic.Pointer[map[string]Config]
}

// newConfigStore 加载并校验配置文件，并在启动时打印一次当前仓库列表（不输出密钥）。
// path 为配置文件路径；加载失败时返回错误，由调用方在启动阶段终止进程。
func newConfigStore(path string) (*configStore, error) {
	configs, err := loadConfig(path)
	if err != nil {
		return nil, err
	}
	log.Println("当前加载的仓库：", configRepoNames(configs))
	store := &configStore{path: path}
	store.current.Store(&configs)
	return store, nil
}

// configRepoNames 返回排序后的仓库名列表，用于启动日志。
// configs 为已校验的配置集合；只输出键，避免把包含 secret 的配置对象写入日志。
func configRepoNames(configs map[string]Config) []string {
	names := make([]string, 0, len(configs))
	for repo := range configs {
		names = append(names, repo)
	}
	sort.Strings(names)
	return names
}

// Reload 重新加载配置文件，成功时原子替换快照；失败时不改动现有快照。
func (s *configStore) Reload() error {
	configs, err := loadConfig(s.path)
	if err != nil {
		return err
	}
	s.current.Store(&configs)
	return nil
}

// Get 返回当前配置快照；尚未成功加载时返回 nil。
func (s *configStore) Get() map[string]Config {
	if p := s.current.Load(); p != nil {
		return *p
	}
	return nil
}

// loadConfig 读取并校验配置文件，仅返回有效条目。
// path 为配置文件路径；无效条目逐条记录日志后跳过，没有任何有效条目时返回错误。
func loadConfig(path string) (map[string]Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw map[string]Config
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}

	configs := make(map[string]Config, len(raw))
	for repo, cfg := range raw {
		// 逐条校验：仓库名取不到日志名、缺少 secret 或 commands、日志名含非法路径的条目一律跳过，
		// 避免错误配置在请求处理或部署阶段才暴露。
		switch {
		case repo == "":
			log.Printf("忽略无效配置：仓库名为空")
			continue
		case cfg.Secret == "":
			log.Printf("忽略无效配置 %q：secret 为空", repo)
			continue
		case len(cfg.Commands) == 0:
			log.Printf("忽略无效配置 %q：commands 为空", repo)
			continue
		case !validLogName(cfg.Logfile):
			log.Printf("忽略无效配置 %q：logfile %q 含非法路径", repo, cfg.Logfile)
			continue
		case cfg.Logfile == "" && !validLogName(repo):
			// 未配置 logfile 时仓库名本身就是日志名，同样需要路径安全校验
			log.Printf("忽略无效配置 %q：仓库名含非法路径", repo)
			continue
		}
		configs[repo] = cfg
	}
	if len(configs) == 0 {
		return nil, fmt.Errorf("配置文件 %s 中没有有效条目", path)
	}
	return configs, nil
}

// validLogName 判断日志名是否安全：非绝对路径、不含盘符、不含 .. 路径段。
// name 为日志名，允许带相对子目录（如 team/deploy.log）；空字符串合法，表示回退默认值。
func validLogName(name string) bool {
	if name == "" {
		return true
	}
	if filepath.IsAbs(name) || filepath.VolumeName(name) != "" {
		return false
	}
	for _, segment := range strings.FieldsFunc(name, func(r rune) bool { return r == '/' || r == '\\' }) {
		if segment == ".." {
			return false
		}
	}
	return true
}
