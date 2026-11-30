package dispatch

import (
	"context"
	"errors"
	"fmt"

	"github.com/yagihash/cage/internal/task"
)

// noBranch is the head NoPull reports when the task's branch is not on
// GitHub: a fixed value, so that a wake after which there is still no
// branch counts as one that did not move the head (ADR-037), and the task
// goes to the user after one more try instead of after MaxWakes.
const noBranch = "(no branch)"

// NoPull holds when a running task has no open pull request and no
// developer runs in it: the developer did not start (claude was not
// found), was stopped (cage up was stopped), or ended without opening one.
// It is Fix: the developer is woken to go on. A wake after which the head
// of the branch has not moved sends the task to the user, as for every
// reason (ADR-037, ADR-20261130T174424Z-f5b36006).
type NoPull struct{}

func (NoPull) Name() string { return "no-pr" }

func (NoPull) Check(ctx context.Context, in Input) (*Finding, error) {
	if in.Task.State != task.Running {
		return nil, nil
	}
	if in.GitHub == nil {
		return nil, errors.New("no GitHub to read")
	}
	p, err := in.GitHub.OpenPull(ctx, in.Repo, in.Branch)
	if err != nil || p.Number != 0 {
		return nil, err
	}
	head, err := in.GitHub.BranchHead(ctx, in.Repo, in.Branch)
	if err != nil {
		return nil, err
	}
	if head == "" {
		head = noBranch
	}
	msg := "Your task has no open pull request, and you are not running: you did not start, were stopped, or ended without opening one. " +
		"Go on with the task from where its branch is, and open the pull request as a draft as your instructions say. " +
		"If you cannot go on (the task needs a decision, or cannot be done), say why in your report and stop."
	return &Finding{Reason: "no-pr", Kind: Fix, Head: head, Message: msg}, nil
}

// Draft holds when the task's open pull request is still a draft and no
// developer runs in it: the developer was stopped before it marked the
// pull request ready, or stopped on purpose to ask the user (a draft for a
// decision). It is Fix: the developer is woken once to mark it ready when
// its work is done. One that ends without a push does not move the head,
// so the task goes to the user (ADR-037): a draft for a decision ends up
// as the design question it is (ADR-20261130T174424Z-f5b36006).
type Draft struct{}

func (Draft) Name() string { return "draft" }

func (Draft) Check(ctx context.Context, in Input) (*Finding, error) {
	if in.GitHub == nil {
		return nil, errors.New("no GitHub to read")
	}
	p, err := in.GitHub.OpenPull(ctx, in.Repo, in.Branch)
	if err != nil || p.Number == 0 || !p.Draft {
		return nil, err
	}
	msg := fmt.Sprintf("Pull request #%d is still a draft, and you are not running. "+
		"If your work is done, wait for CI as your instructions say and mark it ready (gh pr ready). "+
		"If it is not done, go on with it. If you are waiting for the user's decision, say so in your report and stop.", p.Number)
	return &Finding{Reason: "draft", Kind: Fix, Pull: p.Number, Head: p.Head, Message: msg}, nil
}
