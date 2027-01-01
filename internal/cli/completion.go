package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/state"
)

// completeCommand is the hidden command the completion scripts call. It is
// not in commands, so cage's usage does not list it.
const completeCommand = "__complete"

// subcommands are the commands' subcommands (cage completion's are its
// shells), for completion. A test holds them against the usage lines.
var subcommands = map[string][]string{
	"agent":   {"run", "clean", "check"},
	"task":    {"add", "list", "show", "cancel", "move", "depend", "revise", "retry", "extra", "note"},
	"goal":    {"add", "list", "show", "planned", "assign", "decide", "end"},
	"key":     {"create", "show"},
	"token":   {"id", "mint"},
	"jwks":    {"export"},
	"project": {"info", "check"},
	"skill":   {"check"},
	"review":  {"follow-ups", "retry", "list"},
	"pr":      {"approve", "request-changes"},
	"remind":  {"add", "list", "drop"},
	"promise": {"add", "list", "show", "move", "link", "unlink", "close"},

	"completion": {"bash", "zsh", "fish"},
}

// Flags whose value is one of a few words, or the name of a task, and the
// subcommands whose argument is a task's name. A task is offered where its
// state passes: an ended one cannot be moved or waited for, but it can be
// shown, cleaned up, or no longer be depended on.
var (
	flagWords = map[string][]string{
		"--role":  {"dev", "review", "plan"},
		"--state": {"open", "closed", "all"},
		"--kind":  {"policy", "later"},
	}
	taskNameFlags = map[string]func(state.State) bool{
		"--before": notEnded, "--after": notEnded, "--on": notEnded, "--depends-on": notEnded,
		"--when-ended": notEnded, "--remove": anyState, "--task": anyState,
	}
	taskNameArgs = map[string]func(state.State) bool{
		"show": anyState, "cancel": notEnded, "move": notEnded, "depend": notEnded, "revise": notEnded, "extra": notEnded,
		"retry": func(s state.State) bool { return s == state.ReviewStuck },
		"note": func(s state.State) bool {
			return s == state.Running || s == state.PROpen || s == state.ReviewStuck
		},
	}
)

func anyState(state.State) bool   { return true }
func notEnded(s state.State) bool { return !s.Ended() }

const completionUsage = "usage: cage completion bash|zsh|fish"

// runCompletion prints the completion script of a shell. The script asks
// cage itself for the words (cage __complete), so that it follows cage's
// commands and flags as they change.
func runCompletion(_ context.Context, env Env, args []string) error {
	fs := newFlagSet(env, "completion", "cage completion", completionUsage+"\n\n"+
		"  zsh:  source <(cage completion zsh)    (or put it in a file on $fpath as _cage)\n"+
		"  bash: source <(cage completion bash)\n"+
		"  fish: cage completion fish | source")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New(completionUsage)
	}
	script, ok := completionScripts[fs.Arg(0)]
	if !ok {
		return fmt.Errorf("no completion for %q\n%s", fs.Arg(0), completionUsage)
	}
	_, err := io.WriteString(env.Stdout, script)
	return err
}

// The scripts call the cage the user typed (the first word), so that a
// cage not on PATH completes as itself. An empty answer with exit status 0
// falls back to file names, for flags such as --config and --body.
var completionScripts = map[string]string{
	"zsh": `#compdef cage
_cage() {
  local answer files=1
  # (Q): the words as cage would get them, not as they are quoted.
  answer=$("${words[1]}" __complete "${(@Q)words[2,CURRENT]}" 2>/dev/null) || files=0
  if [[ -n $answer ]]; then
    compadd -- "${(@f)answer}"
  elif (( files )); then
    _files
  fi
}
if [ "$funcstack[1]" = "_cage" ]; then
  _cage "$@"
else
  compdef _cage cage
fi
`,
	"bash": `_cage() {
  local cur="${COMP_WORDS[COMP_CWORD]}"
  # Slice before IFS changes: bash 3.2 joins a sliced array with IFS.
  local -a args=("${COMP_WORDS[@]:1:COMP_CWORD}")
  local answer files=1
  answer=$("${COMP_WORDS[0]}" __complete "${args[@]}" 2>/dev/null) || files=0
  local IFS=$'\n'
  COMPREPLY=($answer)
  if [ -z "$answer" ] && [ $files -eq 1 ]; then
    COMPREPLY=($(compgen -f -- "$cur"))
  fi
}
complete -o filenames -F _cage cage
`,
	"fish": `function __cage_complete
  set -l words (commandline -opc)
  set -l answer ($words[1] __complete $words[2..-1] (commandline -ct) 2>/dev/null)
  set -l code $status
  if test (count $answer) -gt 0
    printf '%s\n' $answer
  else if test $code -eq 0
    __fish_complete_path (commandline -ct)
  end
end
complete -c cage -f -a '(__cage_complete)'
`,
}

// runComplete prints the words that may come next, one a line: args are the
// words after cage, the last being the one typed so far. It returns the exit
// status: when nothing is printed, 0 means "complete a file name" and 1
// "nothing goes here".
func runComplete(ctx context.Context, env Env, args []string) int {
	args = joinEquals(args)
	if len(args) == 0 {
		args = []string{""}
	}
	prev, cur := args[:len(args)-1], args[len(args)-1]
	var words []string
	files := false
	switch {
	case len(prev) == 0:
		for name := range commands {
			words = append(words, name)
		}
		words = append(words, "help")
	case len(prev) == 1 && subcommands[prev[0]] != nil && !strings.HasPrefix(cur, "-"):
		words = subcommands[prev[0]]
	case strings.HasPrefix(cur, "-"):
		for name := range flagsOf(ctx, env, prev) {
			words = append(words, name)
		}
	case len(prev) >= 2:
		words, files = valuesOf(ctx, env, prev)
	default:
		files = true
	}
	sort.Strings(words)
	code := 1
	if files {
		code = 0
	}
	for _, w := range words {
		if strings.HasPrefix(w, cur) {
			fmt.Fprintln(env.Stdout, w)
			code = 0
		}
	}
	return code
}

// joinEquals puts --flag=value back together, which bash 4 and later splits
// into three words. At the end, where the value is being typed, it is the
// flag and its value.
func joinEquals(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] != "=" || len(out) == 0 || !strings.HasPrefix(out[len(out)-1], "-") || strings.Contains(out[len(out)-1], "=") {
			out = append(out, args[i])
			continue
		}
		switch i {
		case len(args) - 1:
			out = append(out, "")
		case len(args) - 2: // the value is the next word
		default:
			i++
			out[len(out)-1] += "=" + args[i]
		}
	}
	return out
}

// valuesOf are the words for the value of the flag that ends prev, or else
// for the argument of prev's subcommand; files reports that a file name may
// go there instead.
func valuesOf(ctx context.Context, env Env, prev []string) (words []string, files bool) {
	at := position(prev[2:], flagsOf(ctx, env, prev))
	cmd := prev[0] + " " + prev[1]
	takesName := cmd == "review retry" || prev[0] == "task" && taskNameArgs[prev[1]] != nil
	switch {
	case flagWords[at.flag] != nil:
		return flagWords[at.flag], false
	case cmd == "agent run" && at.flag == "--review":
		return reviews(ctx, env, at.config, func(r state.PullReview) string { return r.Name }), false
	case taskNameFlags[at.flag] != nil && (prev[0] == "task" || prev[0] == "agent" || prev[0] == "remind"):
		names := taskNames(ctx, env, at.config, taskNameFlags[at.flag])
		if cmd == "agent run" {
			names = append(names, agent.TaskNew)
		}
		return names, false
	case at.flag == "" && at.args > 0 && (cmd == "promise link" || cmd == "promise unlink"):
		return taskNames(ctx, env, at.config, anyState), false
	case at.flag != "" || !takesName:
		return nil, true
	case at.args > 0: // the name is there
		return nil, false
	case prev[0] == "task":
		return taskNames(ctx, env, at.config, taskNameArgs[prev[1]]), false
	}
	return reviews(ctx, env, at.config, func(r state.PullReview) string {
		if r.GaveUpHead == "" {
			return ""
		}
		return r.String()
	}), false
}

// place is where in a command line the next word goes.
type place struct {
	flag   string // the flag that waits for its value (as --name), or ""
	args   int    // how many arguments that are not flags came before
	config string // the value of --config, or ""
}

// position reads the words after a subcommand, whose flags are flags.
func position(words []string, flags map[string]bool) place {
	var p place
	for i, w := range words {
		switch {
		case p.flag != "":
			if p.flag == "--config" {
				p.config = w
			}
			p.flag = ""
		case w == "--":
			p.args += len(words) - i - 1
			return p
		case len(w) > 1 && w[0] == '-':
			// -name is --name to the flag package.
			name, value, has := strings.Cut("--"+strings.TrimLeft(w, "-"), "=")
			if has && name == "--config" {
				p.config = value
			}
			if !has && flags[name] {
				p.flag = name
			}
		default:
			p.args++
		}
	}
	return p
}

// A flag in the help: its name, and the kind of its value if it takes one.
var flagLine = regexp.MustCompile(`(?m)^ {2}-([A-Za-z][A-Za-z0-9-]*)( \S+)?`)

// flagsOf asks the command in prev for its help and reads its flags, as
// --name, and whether each takes a value.
func flagsOf(ctx context.Context, env Env, prev []string) map[string]bool {
	if _, ok := commands[prev[0]]; !ok {
		return nil
	}
	args := []string{"cage", prev[0]}
	if len(prev) > 1 && !strings.HasPrefix(prev[1], "-") {
		args = append(args, prev[1])
	}
	var help bytes.Buffer
	quiet := env
	quiet.Stdout, quiet.Stderr = io.Discard, &help
	Main(ctx, append(args, "-h"), quiet)
	flags := map[string]bool{}
	for _, m := range flagLine.FindAllStringSubmatch(help.String(), -1) {
		flags["--"+m[1]] = m[2] != ""
	}
	return flags
}

// taskNames are the names of the tasks whose state passes offer, of the
// agent.yaml config's project, or without it the current directory's.
func taskNames(ctx context.Context, env Env, config string, offer func(state.State) bool) []string {
	var ts []struct {
		Name  string      `json:"name"`
		State state.State `json:"state"`
	}
	readJSON(ctx, env, config, &ts, "task", "list", "--json")
	var names []string
	for _, t := range ts {
		if offer(t.State) {
			names = append(names, t.Name)
		}
	}
	return names
}

// reviews are the words that word gives for the open reviews, of the same
// project as taskNames; "" is left out.
func reviews(ctx context.Context, env Env, config string, word func(state.PullReview) string) []string {
	var rs []state.PullReview
	readJSON(ctx, env, config, &rs, "review", "list", "--json")
	var words []string
	for _, r := range rs {
		if w := word(r); w != "" {
			words = append(words, w)
		}
	}
	return words
}

// readJSON runs cage with args, and --config if there is one, and reads the JSON it prints into v, which
// stays empty when cage fails: there is then nothing to complete.
func readJSON(ctx context.Context, env Env, config string, v any, args ...string) {
	if config != "" {
		args = append(args, "--config", config)
	}
	var out bytes.Buffer
	quiet := env
	quiet.Stdout, quiet.Stderr = &out, io.Discard
	if Main(ctx, append([]string{"cage"}, args...), quiet) == 0 {
		_ = json.Unmarshal(out.Bytes(), v)
	}
}
