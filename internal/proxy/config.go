package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"github.com/goccy/go-yaml"
)

// Config is the content of proxy.yaml, the proxy's own configuration (ADR-015).
type Config struct {
	// Listen is the address to accept proxy connections on. It must be a loopback address.
	Listen string `yaml:"listen"`
	// CADir holds the local CA. A relative path is relative to the config file.
	CADir string `yaml:"ca_dir"`
}

// LoadConfig reads and checks a proxy.yaml file.
func LoadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := yaml.NewDecoder(bytes.NewReader(b), yaml.DisallowUnknownField()).Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	if c.CADir != "" && !filepath.IsAbs(c.CADir) {
		abs, err := filepath.Abs(filepath.Join(filepath.Dir(path), c.CADir))
		if err != nil {
			return c, err
		}
		c.CADir = abs
	}
	if err := c.Validate(); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Validate checks a configuration.
func (c Config) Validate() error {
	var errs []error
	if c.Listen == "" {
		errs = append(errs, errors.New("listen is required"))
	} else if host, _, err := net.SplitHostPort(c.Listen); err != nil {
		errs = append(errs, fmt.Errorf("listen %q: %w", c.Listen, err))
	} else if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		// The proxy decrypts traffic and will hold tokens; nothing outside this machine may reach it.
		errs = append(errs, fmt.Errorf("listen %q: the proxy listens only on a loopback address", c.Listen))
	}
	if c.CADir == "" {
		errs = append(errs, errors.New("ca_dir is required"))
	}
	return errors.Join(errs...)
}
