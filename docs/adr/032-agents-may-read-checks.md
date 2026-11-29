# ADR-032: エージェントのトークンは、check と status を読んでよい

## Status

Accepted

## Context

[ADR-019](./019-github-operations-are-guarded-on-github.md) は、dev、review、auditor のトークンに、`checks` と `statuses` の権限を渡さないと決めた。gate の check（`cage/gate`）を出せるのが gate の App だけであるようにするためである。

reviewer は、CI が通ったか（`ci-ok`）を読む（`gh pr checks` など）。check を読むには `checks` の読み取りの権限が要る。#58 で reviewer のポリシーに `checks: read` を渡したとき、ADR-019 の文をその場で書き換えてしまった。Accepted の ADR の決定を書き換えないという決まり（`.claude/rules/adr.md`）に反するので、この ADR で決定として改める。

## Decision

- ADR-019 の「dev、review、auditor のトークンに、`checks` と `statuses` の権限を渡さない」を、次のように置き換える。dev、review、auditor のトークンに、`checks` と `statuses` の書き込みの権限を渡さない。読み取りの権限は、要る役割に渡してよい。
- 書き込みを渡さないことは変えない。gate の check を必須にする ruleset は、check を出した App を gate の App に限っている（[ADR-029](./029-the-gate-passes-on-the-reviewers-and-the-users-approvals.md)）が、エージェントが同じ名前の check や status を出せると、人やほかの仕組みが見誤るからである。
- 読み取りで分かるのは、CI と gate の結果だけで、資格情報や、ほかの人に見せていないものは含まない。どの役割に読み取りを渡すかは、ghmint のポリシー（[.github/ghmint](../../.github/ghmint/)）で決める。

## Alternatives

- 読み取りも渡さず、CI が通ったかを `cage review` が調べて reviewer に伝える案。reviewer が自分で CI のログを読めず、失敗の理由を確かめられない。採用しない。
- ADR-019 の文を書き換えたままにする案。Accepted の ADR を書き換えると、いつ、なぜ決定が変わったかが残らない。採用しない。

## Consequences

- 新しい役割のポリシーを書くときは、`checks` と `statuses` に `write` を書かない。読み取りは、その役割が要るときだけ書く。
