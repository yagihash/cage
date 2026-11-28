package proxy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, s string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "proxy.yaml")
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadConfig(t *testing.T) {
	p := writeConfig(t, "listen: 127.0.0.1:18080\nca_dir: ./ca\n")
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(filepath.Dir(p), "ca"); c.CADir != want {
		t.Errorf("CADir = %s, want %s (relative to the config file)", c.CADir, want)
	}
}

func TestLoadConfigErrors(t *testing.T) {
	for name, tt := range map[string]struct{ yaml, want string }{
		"unknown field":   {"listen: 127.0.0.1:1\nca_dir: ca\nlog: x\n", "log"},
		"no listen":       {"ca_dir: ca\n", "listen is required"},
		"not loopback":    {"listen: 0.0.0.0:18080\nca_dir: ca\n", "only on a loopback address"},
		"no port":         {"listen: 127.0.0.1\nca_dir: ca\n", "listen"},
		"no ca_dir":       {"listen: 127.0.0.1:18080\n", "ca_dir is required"},
		"public hostname": {"listen: example.com:18080\nca_dir: ca\n", "must be a loopback IP address and a port"},
		"localhost name":  {"listen: localhost:18080\nca_dir: ca\n", "must be a loopback IP address and a port"},
		"empty port":      {"listen: '127.0.0.1:'\nca_dir: ca\n", "must be a loopback IP address and a port"},
		"bad allow":       {"listen: 127.0.0.1:18080\nca_dir: ca\nallow_internal: [localhost]\n", "allow_internal \"localhost\""},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadConfig(writeConfig(t, tt.yaml))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
	if _, err := LoadConfig(writeConfig(t, "listen: '[::1]:18080'\nca_dir: ca\n")); err != nil {
		t.Errorf("IPv6 loopback refused: %v", err)
	}
	if _, err := LoadConfig(writeConfig(t, "listen: 127.0.0.1:18080\nca_dir: ca\nallow_internal: ['127.0.0.1:5432', '10.0.0.0/8', '[::1]:3000']\n")); err != nil {
		t.Errorf("valid allow_internal refused: %v", err)
	}
}
