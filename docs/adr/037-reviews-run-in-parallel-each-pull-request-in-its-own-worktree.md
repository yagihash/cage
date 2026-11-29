# ADR-037: reviewer は同時に何体か動かせ、PR ごとに自分の作業場所で動く

## Status

Accepted

## Context

[ADR-029](./029-the-gate-passes-on-the-reviewers-and-the-users-approvals.md) は、`cage review` が同時に動かす reviewer を 1 体にし、reviewer は 1 つの作業場所（`agent.yaml` の `worktree`）で動くと決めた。developer を並べて動かせるようになると（[ADR-035](./035-each-task-has-a-name-cage-gives-and-its-own-worktree.md)）、レビューを待つ PR が同時にいくつも出る。reviewer が 1 体だと、それらが順番を待つ。

reviewer を増やすと、1 つの作業場所と、役割ごとに 1 組の生成物（settings.json、gitconfig、hooks、キャッシュ）を共有できなくなる。1 つの作業場所に 2 体が入ると、互いの checkout を書き換える。生成物も、動いているエージェントの設定を別のエージェントの起動が書き換える。ADR-035 が developer について解いた問題と同じである。

## Decision

この ADR は、ADR-029 の次の 2 つの文を置き換える。ほかの決定は、ADR-029 と [ADR-031](./031-a-review-blocks-only-what-makes-main-worse.md) のままである。

- 「同時に動かす reviewer は 1 体にする」。
- 「reviewer は、developer とは別の作業場所（`git clone --shared`）で動く」の、作業場所が 1 つであること。

決めること:

- 同時に動かす reviewer の数は、`review.yaml` の `parallel` で決める。書かなければ 1 で、今までと同じである。`cage review` は、これを round のたびに読み直し、再起動は要らない（dispatcher も同じ形でこれを読む）。読み直した `review.yaml` が読めないときは、動いている数のままにして、警告を出す。設定を書き間違えて、レビューが止まらないようにするためである。空きがなければ、round は reviewer が終わるのを待ってから次の PR を見る。1 体のときの、PR を順に処理する動きを変えないためである。
- PR は、PR ごとに 1 つの作業場所でレビューする。作業場所は、ADR-035 のタスクと同じ仕組みで作る。土台の clone から `git clone --shared` し（[ADR-028](./028-each-task-works-in-its-own-shared-clone.md)）、cage の守った git で実行し、作ったあとの確かめも同じにする（[ADR-030](./030-the-worktree-stays-a-plain-clone.md)）。reviewer の生成物も PR ごとに置き、2 体の reviewer が作業場所も生成物も共有せず、上書きもしない。土台の clone は、reviewer の `agent.yaml` の `tasks:`（ADR-035）にあるものを使い、新しい設定は足さない。
- PR ごとの作業場所は、タスクのデータベース（[ADR-036](./036-the-task-store-gives-task-numbers-and-holds-their-state.md)）の、PR のタスクに属する。`cage agent run --task` は、データベースにあるタスクしか受けないからである。名前と番号はデータベースが付け、PR とタスクの対応は、タスクのタイトルが持つ。作業場所を作ったら、cage review がそのタスクを `running` にする（着手を待つ状態のままにして、developer の仕事として取られないため）。終わったタスク（PR が閉じられたあとで、また開かれた場合）は、もう動かさず、新しいタスクを作る。
- 同じ PR の次のコミットは、その PR の作業場所を使い回す。コミットごとの更新は、今までの `cage review` の checkout（fetch して、reset、clean、detached checkout）がする。
- PR がマージされるか閉じられたら、その作業場所と生成物を消す。マージか閉じたことを確かめたら、タスクの終わりをデータベースに書く（まだ着手されていないタスクは取り消す）。PR の状態も、土台の clone への fetch も、`cage review` が今 GitHub を読むのに使っているもの（これまでどおり）で読み、新しい資格情報は足さない。消すときは作業場所で git を実行しない（ADR-030）。reviewer が動いているタスクは、ロックがあるので消さない。開いている PR の一覧に出なくなっただけでは消さず、PR の状態を読んでマージか閉じたことを確かめてから消す（一覧が読めなかった、ページの途中までしか読めなかった、という場合に、開いている PR の作業場所を消さないため）。読めなかった PR は、次の round まで残す。
- 1 つの PR を、同時に 2 体の reviewer がレビューすることはない。PR のコミットが reviewer の動いている間に動いても、同じ PR には起動せず、終わってから新しいコミットを見る。
- そのほかは変えない。どの PR が reviewer を待つか、コミットごとの試行の回数、安全の止め（連続した Request changes のあとにユーザーへ渡す）、レポートの follow-ups、reviewer の process group と時間切れ（[ADR-034](./034-the-agents-group-is-stopped-when-it-ends.md)）。設定は `review.yaml` に置き、入力はこれまでどおり（`review.yaml`、reviewer の `agent.yaml`、GitHub の読み取り）で、出力もこれまでどおり（reviewer のレビュー、レビューごとのログ）である。

## Alternatives

- reviewer の数を固定して、cage review の起動のたびの引数にする案。変えるたびに再起動が要り、reviewer の止まっている間に溜まる。`review.yaml` に置き、読み直す。
- 1 つの作業場所のまま、PR ごとに checkout し直す案。2 体が同じ作業場所を書き換える。採用しない。
- reviewer の数だけ作業場所を固定で持ち、PR を割り当てる案。次のコミットが別の作業場所に当たるので、使い回しで得るものがなく、どの PR がどこにあるかの帳簿も要る。PR ごとに作る。
- PR ごとに `git worktree add` する案。ADR-028 で採用しないと決めた理由が、そのまま当てはまる。
- コミットごとに、作業場所と生成物を作り直す案。fetch と clone の時間を毎回使う。同じ PR の次のコミットの checkout は、すでに安全に動いている。
- PR がマージされるか閉じられても消さず、ユーザーが掃除する案。reviewer の作業場所は PR ごとに増え、マージのたびに残る。レビューが続く限り増えるので、cage review が消す。
- 開いている PR の一覧に出なくなったら、すぐ消す案。一覧が読めなかったり、途中までしか読めなかったりしたときに、開いている PR の作業場所を消す。PR の状態を読んで確かめる。
- reviewer を別の `cage review` のプロセスに分けて動かす案。どの PR を誰が見るかを決める仕組みが、プロセスの間に要る。1 つのプロセスが数を決める。

## Consequences

- PR のタスクは、`cage task list` に、PR の数だけ出る。developer のタスクと見分けるのはタイトルだけなので、dispatcher は、これを developer に割り当ててはならない。
- reviewer の `agent.yaml` に `tasks:`（`repository` と `base`）が要る。ないと `cage review` は起動しない。土台の clone の objects を、sandbox が読めるように `allow_read` にも書く（ADR-026、ADR-035）。`agent.yaml` の `worktree` は、`cage review` では使わなくなる。
- 土台の clone は 1 つなので、PR の作業場所を作るときの fetch は 1 つずつ行う。reviewer 自身は並ぶ。
- 複数のリポジトリを見るときも、土台の clone は 1 つである。ほかのリポジトリの PR の head は、その土台の clone から作った作業場所へ fetch する。
- reviewer の作業場所は、`cage agent clean` の対象ではない（`cage agent clean` は、タスクのブランチの PR で終わりを判断するが、reviewer の作業場所にはブランチの PR がない）。cage review が消す。
- 動かす reviewer の数だけ、proxy への接続と LLM の使用が並ぶ。上限は、ユーザーが `parallel` で決める。
- ログは、これまでどおりレビューごとのファイルに出る。並んだ reviewer の stderr は、同じ stderr に混ざる。
- この仕組みを守るコードとテストは、[internal/review](../../internal/review/) と [internal/cli](../../internal/cli/)、タスクの名前の部分は [internal/agent](../../internal/agent/) にある。

## Not decided here

- dispatcher が、reviewer の数をどう決めるか。
- PR のタスクを、developer のタスクと、タイトルでなく状態や種類で見分けること（データベースの形の変更になる）。
- 実際の 2 体の reviewer を、同時に動かしたときの確かめ（マージのあとに、ユーザーのセッションが試す）。
