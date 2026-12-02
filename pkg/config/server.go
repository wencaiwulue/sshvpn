package config

import (
	"fmt"
	"os"

	log "github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"
)

// ServerConfig is the server-side configuration.
type ServerConfig struct {
	ListenAddr string `yaml:"listen-addr"`
	LogLevel   string `yaml:"log-level"`
}

func DefaultServerConfig() *ServerConfig {
	return &ServerConfig{
		ListenAddr: DefaultServerListenAddr(),
		LogLevel:   "info",
	}
}

func LoadServerConfig(path string) (*ServerConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	cfg := DefaultServerConfig()
	if err := yaml.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	return cfg, nil
}

// Apply validates and applies the log level.
func (c *ServerConfig) Apply() error {
	if c.ListenAddr == "" {
		return fmt.Errorf("listen-addr must not be empty")
	}
	if lvl, err := log.ParseLevel(c.LogLevel); err == nil {
		log.SetLevel(lvl)
	} else {
		log.Warnf("invalid log-level %q, using info", c.LogLevel)
		log.SetLevel(log.InfoLevel)
	}
	return nil
}
