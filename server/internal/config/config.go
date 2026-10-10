// Package config 定义各组件的配置项、默认值与校验（AGENTS.md §3.7）。
//
// 配置来源优先级：环境变量（前缀 OPENGENT_，层级用双下划线分隔）> 配置文件（可选，YAML）> 默认值。
// 例如 OPENGENT_HTTP__ADDR 对应 http.addr。业务代码不直接读取 os.Getenv。
package config

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
)

// Server 是控制面（server 组件）的配置。
type Server struct {
	HTTP     HTTP     `koanf:"http"`
	Database Database `koanf:"database"`
	Log      Log      `koanf:"log"`
}

// HTTP 是 HTTP 服务配置。
type HTTP struct {
	Addr            string        `koanf:"addr"`
	ReadTimeout     time.Duration `koanf:"read_timeout"`
	ShutdownTimeout time.Duration `koanf:"shutdown_timeout"`
}

// Database 是 PostgreSQL 配置。
type Database struct {
	URL            string `koanf:"url"`
	MaxConns       int32  `koanf:"max_conns"`
	MigrateOnStart bool   `koanf:"migrate_on_start"`
	// AppRole 是应用查询时切换到的数据库角色，使行级安全生效；为空则不切换（仅限测试）。
	AppRole string `koanf:"app_role"`
}

// Log 是日志配置。
type Log struct {
	Level  string `koanf:"level"`
	Format string `koanf:"format"`
}

var serverDefaults = map[string]any{
	"http.addr":                 "127.0.0.1:8081",
	"http.read_timeout":         "30s",
	"http.shutdown_timeout":     "20s",
	"database.max_conns":        20,
	"database.migrate_on_start": true,
	"database.app_role":         "opengent_app",
	"log.level":                 "info",
	"log.format":                "json",
}

// LoadServer 读取控制面配置。configFile 为空时只使用环境变量与默认值。
func LoadServer(configFile string) (*Server, error) {
	k := koanf.New(".")
	if err := k.Load(confmap.Provider(serverDefaults, "."), nil); err != nil {
		return nil, err
	}
	if configFile != "" {
		if err := k.Load(file.Provider(configFile), yaml.Parser()); err != nil {
			return nil, fmt.Errorf("load config file %s: %w", configFile, err)
		}
	}
	envProvider := env.Provider(".", env.Opt{
		Prefix: "OPENGENT_",
		TransformFunc: func(key, value string) (string, any) {
			key = strings.ToLower(strings.TrimPrefix(key, "OPENGENT_"))
			return strings.ReplaceAll(key, "__", "."), value
		},
	})
	if err := k.Load(envProvider, nil); err != nil {
		return nil, err
	}
	var cfg Server
	if err := k.Unmarshal("", &cfg); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	return &cfg, cfg.Validate()
}

// Validate 校验配置。
func (c *Server) Validate() error {
	var errs []error
	if c.Database.URL == "" {
		errs = append(errs, errors.New("database.url is required (OPENGENT_DATABASE__URL)"))
	}
	if c.HTTP.Addr == "" {
		errs = append(errs, errors.New("http.addr is required"))
	}
	if c.Database.MaxConns <= 0 {
		errs = append(errs, errors.New("database.max_conns must be positive"))
	}
	return errors.Join(errs...)
}
