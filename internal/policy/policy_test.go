package policy

import (
	"context"
	"errors"
	"testing"
)

func TestEval(t *testing.T) {
	ctx := context.Background()
	q, err := Prepare(ctx, "data.t.answer", Module{Name: "t.rego", Source: "package t\n\nanswer := input.n + 1 if input.n > 0\n"})
	if err != nil {
		t.Fatal(err)
	}
	v, err := q.Eval(ctx, map[string]any{"n": 1})
	if err != nil || v == nil {
		t.Fatalf("Eval = %v, %v", v, err)
	}
	if _, err := q.Eval(ctx, map[string]any{"n": 0}); !errors.Is(err, ErrUndefined) {
		t.Errorf("an undefined answer: %v", err)
	}
	if _, err := Prepare(ctx, "data.t.answer", Module{Name: "bad.rego", Source: "package t\n\nanswer := \n"}); err == nil {
		t.Error("a module that does not compile was prepared")
	}
}

func TestPackage(t *testing.T) {
	if p, err := Package(Module{Name: "p.rego", Source: "package cage.project\n"}); err != nil || p != "cage.project" {
		t.Errorf("Package = %q, %v", p, err)
	}
	if _, err := Package(Module{Name: "p.rego", Source: ""}); err == nil {
		t.Error("an empty module has a package")
	}
}
