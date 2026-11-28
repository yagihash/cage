# ADR-008: エージェントのコミットは API で作り直し、GitHub の署名で Verified にする

## Status

Accepted
Partly replaced by ADR-019

Decision の「素の `git-receive-pack` は、proxy の組み込みの決まりで拒否する」は、ADR-019 で、全部のブランチの署名つきコミットの必須（ruleset）で GitHub が拒否することに置き換えた。

## Context

エージェントのコミットは Verified にしたい。GitHub App は GPG や SSH の署名鍵を登録できないので、手元で署名したコミットを push しても Verified にならない。App の installation token で API を使ってコミットを作ると、GitHub が署名して Verified になる。

エージェントに専用のコマンドを使わせる方法では、エージェントがそのコマンドの存在を忘れて素の `git push` を使うおそれがある。git の hook で止める方法では、push が失敗したように見える。

## Decision

- エージェントのコミットは、API で作り直して GitHub に署名させる。
- エージェントには、普段どおり `git push` をさせる。push だけを git の remote helper（`git-remote-cage`）に回し、remote helper がコミットを API で作り直す。作り直したあとは、手元のブランチを作り直したコミットに付け替える。
- 素の `git-receive-pack` は、proxy の組み込みの決まりで拒否する（[ADR-006](./006-built-in-invariants-override-project-policy.md)）。

## Alternatives

- 専用の CLI や MCP のツールで push させる案。エージェントが使い忘れる。採用しない。
- proxy が `git-receive-pack` の通信の中身を作り直す案。実装が重く、壊れやすい。採用しない。

## Consequences

- push のたびにコミットの SHA が変わる。手元のブランチの付け替えに失敗すると、手元と GitHub が食い違う。
- 積み重ねた PR（stacked PR）では、親のブランチを付け替えたら、子のブランチも付け直す必要がある。
- 作り直しの具体的な決まり（作者を指定しないこと、中身の一致の確かめ方、手元の状態の揃え方、stacked PR の扱い）は [ADR-013](./013-the-remote-helper-replays-commits-as-the-app.md) にある。
