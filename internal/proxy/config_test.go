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
	if c.Log != nil {
		t.Errorf("Log = %+v, want nil when the config has no log", c.Log)
	}

	p = writeConfig(t, "listen: 127.0.0.1:18080\nca_dir: ./ca\nlog:\n  path: logs/access.jsonl\n")
	if c, err = LoadConfig(p); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(filepath.Dir(p), "logs", "access.jsonl"); c.Log.Path != want {
		t.Errorf("Log.Path = %s, want %s", c.Log.Path, want)
	}
}

func TestLoadConfigErrors(t *testing.T) {
	for name, tt := range map[string]struct{ yaml, want string }{
		"unknown field":    {"listen: 127.0.0.1:1\nca_dir: ca\nbogus: x\n", "bogus"},
		"log not a map":    {"listen: 127.0.0.1:1\nca_dir: ca\nlog: x\n", "log"},
		"no listen":        {"ca_dir: ca\n", "listen or roles is required"},
		"not loopback":     {"listen: 0.0.0.0:18080\nca_dir: ca\n", "only on a loopback address"},
		"no port":          {"listen: 127.0.0.1\nca_dir: ca\n", "listen"},
		"no ca_dir":        {"listen: 127.0.0.1:18080\n", "ca_dir is required"},
		"public hostname":  {"listen: example.com:18080\nca_dir: ca\n", "must be a loopback IP address and a port"},
		"localhost name":   {"listen: localhost:18080\nca_dir: ca\n", "must be a loopback IP address and a port"},
		"empty port":       {"listen: '127.0.0.1:'\nca_dir: ca\n", "must be a loopback IP address and a port"},
		"bad allow":        {"listen: 127.0.0.1:18080\nca_dir: ca\nallow_internal: [localhost]\n", "allow_internal \"localhost\""},
		"log without path": {"listen: 127.0.0.1:18080\nca_dir: ca\nlog: {}\n", "log.path is required"},
		"unknown log key":  {"listen: 127.0.0.1:18080\nca_dir: ca\nlog: {path: a.jsonl, bodies: all}\n", "bodies"},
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

func TestLoadConfigExpandsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	if err := os.WriteFile(path, []byte("listen: 127.0.0.1:18090\nca_dir: ~/data/ca\nlog: {path: ~/data/logs/access.jsonl}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.CADir != filepath.Join(home, "data", "ca") || c.Log.Path != filepath.Join(home, "data", "logs", "access.jsonl") {
		t.Errorf("ca_dir = %s, log = %s", c.CADir, c.Log.Path)
	}
}

func TestLoadConfigRefusesOtherTildes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	os.WriteFile(path, []byte("listen: 127.0.0.1:18090\nca_dir: ~root/ca\n"), 0o600)
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "only ~/") {
		t.Errorf("ca_dir: ~root/ca was taken: %v", err)
	}
}
