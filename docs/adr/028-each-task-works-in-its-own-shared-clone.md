# ADR-028: タスクごとの作業場所は `git clone --shared` で作り、sandbox の外の git は設定のコマンドを動かさない

## Status

Accepted

## Context

設計では、エージェントの作業場所を、土台の clone（`repos/<owner>/<repo>/`）から `git worktree add` で作る（`worktrees/task-N/`）としていた。`git worktree` の作業場所の `.git` は、土台の common dir（`repos/.../.git/worktrees/<name>`）を指す。コミットには、common dir（objects、refs、logs）への書き込みが要る。

- common dir への書き込みを許すと、エージェントは土台の `.git/config` や hooks を書ける。`core.fsmonitor` などに書いたコマンドは、cage や利用者が sandbox の外でそのリポジトリに git を実行したときに動く。sandbox の外に出る道になる。
- 全部のタスクが common dir を共有するので、あるエージェントが、ほかのタスクのブランチや objects を書き換えられる。
- Phase 3 と 4 の確かめでは、ふつうの clone を使った。Claude Code の sandbox は、作業場所の中の `.git/config` と `.git/hooks` への書き込みを止めた（上流のブランチの設定が書けなかった）。コミットと push はできた。

## Decision

- タスクの作業場所は、土台の clone から `git clone --shared` で作る。`.git` は作業場所の中に置き、objects は土台のものを読むだけで共有する（alternates）。sandbox には、土台の objects の読み取りだけを許し、書き込みは許さない。読み取りは `agent.yaml` の `allow_read` で人間が許し、cage は起動のときに、alternates の先がそこに入っているかだけを確かめる（ADR-026）。
- 土台の clone では、作業場所が頼る objects を消さない（`gc.auto=0` にし、`prune` を動かさない）。土台の掃除は、作業場所がないときだけにする。
- cage が sandbox の外で、エージェントが書けるリポジトリ（作業場所）に git を実行するのは、なるべく避ける。要るときは、設定や属性から任意のコマンドが動かないようにして呼ぶ（`GIT_CONFIG_GLOBAL=/dev/null`、`GIT_CONFIG_NOSYSTEM=1`、`-c core.fsmonitor=false`、`-c core.hooksPath=/dev/null`、`-c core.sshCommand=false` などを付け、diff、filter、merge のドライバーや pager や editor を使う操作はしない）。タスクのブランチは、作業場所ではなく GitHub から土台に fetch して扱う。
- 作業場所の `.git/config` と `.git/hooks` は、Claude Code の sandbox が書き込みを止める。cage はこれを頼りにしつつ、上の守りも重ねる。

## Alternatives

- `git worktree` のまま、common dir への書き込みを許し、config と hooks だけを禁止する案。禁止が sandbox の設定で書けるかが分からず、タスクどうしが objects と refs を共有するので、ほかのタスクを壊せる。採用しない。
- 土台と何も共有しない、ふつうの clone にする案。いちばん単純だが、タスクごとにディスクと clone の時間を使う。今は採用しない。
- `git clone --local`（objects をハードリンクする）案。エージェントがハードリンクされた objects のファイルを書き換えると、土台の objects も変わる。採用しない。

## Consequences

- 作業場所は、`git worktree list` には出ない。作業場所の一覧は cage が持つ。
- 土台の objects を消すと、作業場所が壊れる。土台の gc は、cage の管理の下で行う。
- 実行時のデータの `worktrees/` は、実体はタスクごとの clone になる。名前は、ハーネスを作るとき（Phase 5）に見直す。
