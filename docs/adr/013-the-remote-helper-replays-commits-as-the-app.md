# ADR-013: remote helper はコミットを作者なしで作り直し、中身と手元の状態の一致を保つ

## Status

Accepted

## Context

[ADR-008](./008-commits-are-verified-by-github.md) では、エージェントの `git push` を remote helper（`git-remote-cage`）に回し、コミットを API で作り直して GitHub に署名させると決めた。試作して、`yagihash-cage-developer` の installation token で確かめたところ、次のことが分かった。

- GraphQL の `createCommitOnBranch` と、REST の Git Data API（blob、tree、commit）のどちらで作ったコミットも Verified になる。作者は App の bot になる。
- Git Data API で作者を指定すると、コミットは署名されない。
- `createCommitOnBranch` が表せるのはファイルの追加と削除だけである。Git Data API なら tree をそのまま組み立てられ、ファイルのモード（実行権限）やシンボリックリンクも作り直せる。
- git の SHA は中身から決まるので、作り直した tree の SHA は手元の tree の SHA と一致する。
- git は push のあと、リモートを追跡するブランチを手元の古い SHA で更新する。remote helper の側からこれを止める仕組みは、remote helper のプロトコルにない。git の `reference-transaction` hook で、更新の直後に作り直した SHA へ向け直せた。
- stacked PR では、子のブランチが親を作り直す前のコミットの上に積まれている。古い SHA と新しい SHA の対応を残しておけば、子を push するときに親のコミットを作り直さずに済んだ。

## Decision

- remote helper は、REST の Git Data API でコミットを作り直す。
- 作り直すコミットには、作者も日時も指定しない。作者は App の bot、日時は作り直した時刻になる。手元のコミットの作者と日時は引き継がない。
- 作り直したコミットごとに、tree の SHA が手元の tree の SHA と一致することを確かめる。一致しなければ push を失敗させる。
- 作り直したら、手元のブランチを作り直したコミットに付け替える。作り直したコミットは GitHub にしかないので、付け替える前に fetch する。
- リモートを追跡するブランチは、cage が用意する git の hooks（`reference-transaction`）で、作り直した SHA に向け直す。push が終わった時点で、手元、GitHub、追跡するブランチが同じ SHA を指すようにする。
- 古い SHA と作り直した SHA の対応は、同じリポジトリの全部の worktree で共有する場所に残す。push するときは、対応のあるコミットを作り直さず、作り直した SHA を親として使う。

## Alternatives

- GraphQL の `createCommitOnBranch` を使う案。ファイルのモードやシンボリックリンクを表せない。採用しない。
- 手元のコミットの作者を引き継ぐ案。作者を指定すると署名されない。採用しない。
- 追跡するブランチのずれを、エージェントに fetch させて直す案。エージェントが忘れると、次の push で同じコミットを作り直してしまう。採用しない。

## Consequences

- 手元のコミットの作者と日時は、GitHub には残らない。エージェントのコミットはもともと bot の名前で作るので、失うものは日時だけである。
- push のときに git が表示する SHA は、作り直す前のものになる。
- cage が用意する git の hooks がないと、追跡するブランチがずれる。エージェント用の git の設定（[ADR-012](./012-agents-get-only-what-cage-provides.md)）は、この hook を必ず含める。
- 対応の記録が失われると、stacked PR の子を push したときに親のコミットが二重に作り直される。

## Not decided here

- マージコミット（main を取り込んだコミット）とサブモジュールの扱い。Git Data API は親を複数指定できるので、マージコミットは扱える見込みである。
