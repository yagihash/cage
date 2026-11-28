// Package cli dispatches the cage command line to the parts and the harness.
package cli

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/identity"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/proxy"
	"github.com/yagihash/cage/internal/remotehelper"
)

// Version is set at build time.
var Version = "dev"

// Env is what a command runs with.
type Env struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Getwd          func() (string, error)
}

type command struct {
	summary string
	run     func(ctx context.Context, env Env, args []string) error
}

var errNotImplemented = errors.New("not implemented yet")

func notYet(phase string) func(context.Context, Env, []string) error {
	return func(context.Context, Env, []string) error {
		return fmt.Errorf("%w (%s)", errNotImplemented, phase)
	}
}

var commands = map[string]command{
	"up":           {"run the harness for the project in the current directory", runUp},
	"setup":        {"set up a new project in a cages repository", notYet("Phase 9")},
	"proxy":        {"run the MITM proxy on its own", runProxy},
	"agent-config": {"generate the settings and environment for an agent", notYet("Phase 1")},
	"key":          {"create or show the machine's Secure Enclave key for ID tokens", runKey},
	"token":        {"mint a token through ghmint with an ID token", notYet("Phase 3")},
	"jwks":         {"export the JWKS and the OIDC discovery document", notYet("Phase 2")},
	"version":      {"print the version", runVersion},
}

// Main runs cage with os-style arguments: args[0] is the program name. When
// it is git-remote-cage, cage acts as the remote helper (ADR-016).
func Main(ctx context.Context, args []string, env Env) int {
	if len(args) > 0 && filepath.Base(args[0]) == remotehelper.Name {
		return remotehelper.Main(args[1:], env.Stdin, env.Stdout, env.Stderr)
	}
	if len(args) < 2 || args[1] == "help" || args[1] == "-h" || args[1] == "--help" {
		usage(env.Stderr)
		if len(args) < 2 {
			return 2
		}
		return 0
	}
	name := args[1]
	cmd, ok := commands[name]
	if !ok {
		fmt.Fprintf(env.Stderr, "cage: unknown command %q\n\n", name)
		usage(env.Stderr)
		return 2
	}
	if err := cmd.run(ctx, env, args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(env.Stderr, "cage %s: %v\n", name, err)
		return 1
	}
	return 0
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: cage <command> [arguments]")
	fmt.Fprintln(w)
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(w, "  %-14s %s\n", n, commands[n].summary)
	}
}

func runVersion(_ context.Context, env Env, _ []string) error {
	fmt.Fprintln(env.Stdout, "cage", Version)
	return nil
}

// runUp loads the project in the current directory, prepares its runtime
// data directory and runs until ctx is done (Ctrl-C).
func runUp(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet("cage up", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	dir, err := env.Getwd()
	if err != nil {
		return err
	}
	w, err := config.Load(dir)
	if err != nil {
		return err
	}
	if err := layout.CheckRoot(); err != nil {
		return err
	}
	if err := layout.CheckNotInOldPlace(w.Project.Name); err != nil {
		return err
	}
	l, err := layout.For(w.Project.Name)
	if err != nil {
		return err
	}
	if err := l.Ensure(); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "cage: project %s (%s)\n", w.Project.Name, strings.Join(w.Project.Repositories, ", "))
	fmt.Fprintf(env.Stdout, "cage: runtime data in %s\n", l.Base)
	fmt.Fprintln(env.Stdout, "cage: running; press Ctrl-C to stop")
	<-ctx.Done()
	fmt.Fprintln(env.Stdout, "cage: stopped")
	return nil
}

// runProxy runs the proxy on its own with proxy.yaml (ADR-015).
func runProxy(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet("cage proxy", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	configPath := fs.String("config", "proxy.yaml", "the proxy configuration file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	path := *configPath
	if !filepath.IsAbs(path) {
		wd, err := env.Getwd()
		if err != nil {
			return err
		}
		path = filepath.Join(wd, path)
	}
	cfg, err := proxy.LoadConfig(path)
	if err != nil {
		return err
	}
	return proxy.Run(ctx, cfg, newLogger(env.Stderr).With("component", "proxy"))
}

// keyFile is the blob of the machine's ID token key in layout.Keys().
const keyFile = "id-token.blob"

// runKey creates or shows the machine's Secure Enclave key and prints its
// public JWK, whose kid is the RFC 7638 thumbprint (ADR-004).
func runKey(ctx context.Context, env Env, args []string) error {
	const usageLine = "usage: cage key create|show [--blob path]"
	if len(args) == 0 {
		return errors.New(usageLine)
	}
	sub := args[0]
	if sub != "create" && sub != "show" {
		return fmt.Errorf("unknown subcommand %q\n%s", sub, usageLine)
	}
	fs := flag.NewFlagSet("cage key "+sub, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	blobFlag := fs.String("blob", "", "the key blob (default: "+keyFile+" in the cage key directory)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	blob := *blobFlag
	if blob == "" {
		if err := layout.CheckRoot(); err != nil {
			return err
		}
		dir, err := layout.Keys()
		if err != nil {
			return err
		}
		if sub == "create" {
			if err := layout.EnsurePrivateDir(dir); err != nil {
				return err
			}
		}
		blob = filepath.Join(dir, keyFile)
	} else if !filepath.IsAbs(blob) {
		wd, err := env.Getwd()
		if err != nil {
			return err
		}
		blob = filepath.Join(wd, blob)
	}
	// The blob signs as this machine: it must sit where only the user can
	// read or replace it (ADR-021), for --blob as well.
	if err := layout.CheckPrivateDir(filepath.Dir(blob)); err != nil {
		if sub == "show" && errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("there is no key at %s yet; create one with cage key create", blob)
		}
		return fmt.Errorf("the key blob must be in a private directory: %w", err)
	}
	if sub == "show" {
		if _, err := os.Lstat(blob); errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("there is no key at %s yet; create one with cage key create", blob)
		}
	}
	helper, err := identity.FindHelper()
	if err != nil {
		return err
	}
	var s *identity.Signer
	if sub == "create" {
		s, err = identity.Create(ctx, helper, blob)
	} else {
		s, err = identity.Open(ctx, helper, blob)
	}
	if err != nil {
		return err
	}
	jwk, err := identity.PublicJWK(s.Public().(*ecdsa.PublicKey))
	if err != nil {
		return err
	}
	if sub == "create" {
		fmt.Fprintf(env.Stderr, "cage: created a key in the Secure Enclave; its blob is %s\n", blob)
	}
	enc := json.NewEncoder(env.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(jwk)
}

// DefaultEnv is the environment of the running process.
func DefaultEnv() Env {
	return Env{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Getwd: os.Getwd}
}
