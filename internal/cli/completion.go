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
)

// completeCommand is the hidden command the completion scripts call. It is
// not in commands, so cage's usage does not list it.
const completeCommand = "__complete"

// subcommands are the commands' subcommands, for completion.
var subcommands = map[string][]string{
	"agent":   {"run", "clean", "check"},
	"task":    {"add", "list", "show", "cancel", "move", "depend", "revise", "retry"},
	"key":     {"create", "show"},
	"token":   {"id", "mint"},
	"jwks":    {"export"},
	"project": {"info", "check"},
	"skill":   {"check"},
	"review":  {"follow-ups", "retry", "list"},
	"pr":      {"approve", "request-changes"},
}

// Flags whose value is one of a few words, or the name of a task.
var (
	flagWords = map[string][]string{
		"--role":  {"dev", "review", "plan"},
		"--state": {"open", "closed", "all"},
	}
	taskNameFlags = map[string]bool{"--before": true, "--after": true, "--on": true, "--remove": true, "--depends-on": true, "--task": true}
	// The task subcommands whose argument is a task's name.
	taskNameArgs = map[string]bool{"show": true, "cancel": true, "move": true, "depend": true, "revise": true, "retry": true}
)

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
// cage not on PATH completes as itself. An empty answer falls back to file
// names, for flags such as --config and --body.
var completionScripts = map[string]string{
	"zsh": `#compdef cage
_cage() {
  local -a words_
  words_=("${(@f)$("${words[1]}" __complete "${(@)words[2,CURRENT]}" 2>/dev/null)}")
  words_=(${words_:#})
  if (( ${#words_} )); then
    compadd -- "${words_[@]}"
  else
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
  local IFS=$'\n'
  COMPREPLY=($("${COMP_WORDS[0]}" __complete "${args[@]}" 2>/dev/null))
  if [ ${#COMPREPLY[@]} -eq 0 ]; then
    COMPREPLY=($(compgen -f -- "$cur"))
  fi
}
complete -o filenames -F _cage cage
`,
	"fish": `function __cage_complete
  set -l words (commandline -opc)
  set -l answer ($words[1] __complete $words[2..-1] (commandline -ct) 2>/dev/null)
  if test (count $answer) -eq 0
    __fish_complete_path (commandline -ct)
  else
    printf '%s\n' $answer
  end
end
complete -c cage -f -a '(__cage_complete)'
`,
}

// runComplete prints the words that may come next, one a line: args are the
// words after cage, the last being the one typed so far. Nothing printed
// means "complete a file name".
func runComplete(ctx context.Context, env Env, args []string) {
	if len(args) == 0 {
		args = []string{""}
	}
	prev, cur := args[:len(args)-1], args[len(args)-1]
	var words []string
	switch {
	case len(prev) == 0:
		for name := range commands {
			words = append(words, name)
		}
		words = append(words, "help")
	case len(prev) == 1 && subcommands[prev[0]] != nil && !strings.HasPrefix(cur, "-"):
		words = subcommands[prev[0]]
	case strings.HasPrefix(cur, "-"):
		words = flagsOf(ctx, env, prev)
	default:
		last := prev[len(prev)-1]
		switch {
		case flagWords[last] != nil:
			words = flagWords[last]
		case taskNameFlags[last] && (prev[0] == "task" || prev[0] == "agent"):
			words = taskNames(ctx, env)
		case prev[0] == "task" && len(prev) >= 2 && taskNameArgs[prev[1]] && !strings.HasPrefix(last, "-"):
			words = taskNames(ctx, env)
		}
	}
	sort.Strings(words)
	for _, w := range words {
		if strings.HasPrefix(w, cur) {
			fmt.Fprintln(env.Stdout, w)
		}
	}
}

var flagLine = regexp.MustCompile(`(?m)^ {2}-([A-Za-z][A-Za-z0-9-]*)`)

// flagsOf asks the command in prev for its help and reads its flags.
func flagsOf(ctx context.Context, env Env, prev []string) []string {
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
	var flags []string
	for _, m := range flagLine.FindAllStringSubmatch(help.String(), -1) {
		flags = append(flags, "--"+m[1])
	}
	return flags
}

// taskNames are the names of the tasks of the project in the current
// directory, as cage task list --json gives them.
func taskNames(ctx context.Context, env Env) []string {
	var out bytes.Buffer
	quiet := env
	quiet.Stdout, quiet.Stderr = &out, io.Discard
	if Main(ctx, []string{"cage", "task", "list", "--json"}, quiet) != 0 {
		return nil
	}
	var ts []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(out.Bytes(), &ts); err != nil {
		return nil
	}
	names := make([]string, 0, len(ts))
	for _, t := range ts {
		names = append(names, t.Name)
	}
	return names
}
