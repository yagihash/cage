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
		"unknown field":      {"listen: 127.0.0.1:1\nca_dir: ca\nbogus: x\n", "bogus"},
		"log not a map":      {"listen: 127.0.0.1:1\nca_dir: ca\nlog: x\n", "log"},
		"no listen":          {"ca_dir: ca\n", "listen is required"},
		"not loopback":       {"listen: 0.0.0.0:18080\nca_dir: ca\n", "only on a loopback address"},
		"no port":            {"listen: 127.0.0.1\nca_dir: ca\n", "listen"},
		"no ca_dir":          {"listen: 127.0.0.1:18080\n", "ca_dir is required"},
		"public hostname":    {"listen: example.com:18080\nca_dir: ca\n", "must be a loopback IP address and a port"},
		"localhost name":     {"listen: localhost:18080\nca_dir: ca\n", "must be a loopback IP address and a port"},
		"empty port":         {"listen: '127.0.0.1:'\nca_dir: ca\n", "must be a loopback IP address and a port"},
		"bad allow":          {"listen: 127.0.0.1:18080\nca_dir: ca\nallow_internal: [localhost]\n", "allow_internal \"localhost\""},
		"log without path":   {"listen: 127.0.0.1:18080\nca_dir: ca\nlog: {}\n", "log.path is required"},
		"policy without dir": {"listen: 127.0.0.1:18080\nca_dir: ca\npolicy: {mode: observe}\n", "policy.dir is required"},
		"bad policy mode":    {"listen: 127.0.0.1:18080\nca_dir: ca\npolicy: {dir: p, mode: audit}\n", `policy.mode "audit"`},
		"bad policy default": {"listen: 127.0.0.1:18080\nca_dir: ca\npolicy: {dir: p, default: maybe}\n", `policy.default "maybe"`},
		"unknown log key":    {"listen: 127.0.0.1:18080\nca_dir: ca\nlog: {path: a.jsonl, bodies: all}\n", "bodies"},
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
