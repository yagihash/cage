# ADR-029: gate は Mac の上で動き、reviewer の承認と、大事な変更ではユーザーの承認を確かめて通す

## Status

Accepted
Partly replaced by ADR-037

## Context

[ADR-009](./009-merges-are-decided-by-the-gate.md) は、マージを gate の check（`cage/gate`）で決め、GitHub の auto-merge に任せると決めた。その中身は Phase 6 で決めることになっていた。

sandbox の中の developer が PR を作れるようになった（Phase 4）。いま、マージのたびにユーザーが admin の bypass か approve をしている。ユーザーはスマホから見ていることが多い。レビューは、sandbox の外のセッションが手で回している。そこで、Phase 5（開発ループ）より先に、gate と reviewer を作る（2026-11-29）。

main の ruleset は、いまは approve を 1 件必須にして、エージェントの App が自分の PR をマージできないようにしている（[ADR-019](./019-github-operations-are-guarded-on-github.md)）。

## Decision

- gate は、ユーザーの Mac の上で、`cage gate` として動かし続ける。Mac は止めない前提である。gate は、対象のリポジトリの開いている PR を、決まった間隔で GitHub に問い合わせて見る。gate の App（`yagihash-cage-gate`）のトークンは、ほかの役割と同じく、Secure Enclave の鍵で署名した ID Token を ghmint で引き換えて取る（ADR-024）。gate の通信は cage の proxy を通さない。
- draft の PR は「作業中」とみなす。developer は PR を draft で作り、CI を待ち（sandbox の中で確かめられないテストも、ここで確かめる）、失敗したら直す。作業が終わって CI が通ったら、draft を外す。reviewer の Request changes を受けたら、draft に戻して直し、CI が通ってから外す。gate は、draft の PR では reviewer を起動せず、check も通さない。draft を外すことが「レビューしてよい」の合図になり、途中の push のたびに reviewer が動くことはない。大きなタスクでは、developer は実装の前に、方針だけの draft の PR を出して、ユーザーの意見を聞いてよい（マージせずに閉じることもある）。
- reviewer のエージェントを起動するのは、gate とは別のプロセスの `cage review` である。`cage review` も Mac の上で動かし続け、draft でない PR で、reviewer の App のレビューがまだない最新のコミットを見つけたら、reviewer を sandbox の中で起動する（`cage agent run` と同じ閉じ込め。役割は reviewer）。同時に動かす reviewer は 1 体にする。CI（`ci-ok`）がまだ通っていない PR では起動しない（通らない PR は gate も通さず、レビューは無駄になる）。reviewer は、developer とは別の作業場所（`git clone --shared`）で動き、`cage review` が起動の前に、その PR の最新のコミットを checkout する。reviewer がレビューを出さずに終わったときは、同じコミットにはもう 1 回だけ起動し、それでも出なければ、新しい push まで待つ（失敗し続ける PR で起動を繰り返さないため）。gate は判定と check だけを行い、LLM を起動しない。分けておくと、gate を小さく決まった動きのままにでき、reviewer の起動が止まっても gate の判定は止まらず、gate の App のトークンを使うプロセスがエージェントを起動することもない。
- reviewer は、PR の最新のコミットに対して、GitHub のレビューを出す。通してよければ Approve、直すべきところがあれば Request changes にする。
- reviewer は、大事な場所の変更（下の一覧）だと分かったら、自分のレビューを最後まで終えて Approve を出したあとで、ユーザーにレビューを依頼する（`requested_reviewers`）。大事な場所でなくても、人に見てほしいと判断したら、同じく依頼する。
- gate は、PR の最新のコミットに `cage/gate` の check を出す。次の条件がすべてそろうまで通さない（`in_progress` のままにする）。
  - PR が draft でない。
  - PR の base が default branch である。
  - 最新のコミットで、CI の `ci-ok` が通っている。
  - 最新のコミットに対する reviewer の App のレビューが Approve で、そのあとに Request changes がない。
  - 大事な場所を変えている、または reviewer の App がユーザーにレビューを依頼した（PR の履歴にその出来事がある）なら、最新のコミットに対するユーザーの Approve がある。
  - 本文の `Depends-On: #N` に書いた PR が、すべてマージ済みである。
  - ユーザーが Request changes を出したままになっていない（大事な場所の変更でなくても）。ユーザー以外が却下（dismiss）した Request changes や、誰が却下したか分からないものは、出たままとみなす（書き込みの権限を持つエージェントは、レビューを却下できる）。
  - 止める信号が 1 つもない。
- gate は、判定が変わったときだけ check を書き換える。判定できなかった PR（読めない、判定に失敗した）は、check を待ちに戻す。`cage gate` は起動したとき、最初の判定の前に、開いている PR の通った check を一度だけ待ちに戻す（止まる前に出した通過が、もう当てはまらないことがある）。判定のたびに待ちに戻すことはしない。auto-merge は通った瞬間にマージするので、通ったまま残る PR はほとんどなく、完了した check は待ちに戻せないので、戻すたびに check を作り直すことになるからである。
- 止める信号（stop）は、PR に関わらずマージを止めるものである。Mac の上で動かすテスト、GitHub の scheduled workflow、監視（D）などが出す。gate は、信号の出どころ（source）ごとに集める口を持ち、出どころはあとから足せるようにする。出どころに問い合わせられなかったときは、それ自体を止める信号とみなす。
- 判定のポリシーは、決まった組み込み関数だけを使い、入力だけから結果が決まるようにする（外への通信、時刻、乱数は使えない）。`Depends-On` に似た言葉（`Depends on`、`DependsOn` など）で始まり、`:` か `#` が続く行（箇条書き、引用、太字、コードの中も。`Depends-On` に触れるだけの文は含めない）で、決まった形（`Depends-On: #N`、`#N` は並べてよい）で読めないものは、読み飛ばさずに通さない理由にする。変更したファイルの一覧が、GitHub の数えた数より少ないときは判定しない。止める信号のうち外を見に行くもの（scheduled workflow の結果など）は、ポリシーではなく、止める信号の出どころとして作る。
- 大事な場所を変えたかどうかは、gate が PR の変更したファイルの一覧から、決まった規則（Rego）で判定する。reviewer の判断にも、PR の本文やラベルにも頼らない。大事な場所は、次のとおりにする。
  - 本体に組み込む決まり（外せない）: `.github/**`（ghmint のポリシー、ワークフローなど）と、GitHub が読む場所の CODEOWNERS（`CODEOWNERS`、`docs/CODEOWNERS`）。
  - プロジェクトの設定（`cages/<project>/`）で足すもの。cage のリポジトリでは、`docs/adr/**` と、gate 自身の判定のコードとポリシー。
- ユーザーの名義の PR（sandbox の外のセッションが出すものも含む）が大事な場所を変えるときは、gate は通さない。ユーザーは自分の PR を承認できないからである。その PR は、ユーザーが admin の bypass（PR からのマージに限る）でマージする。大事な場所を変えない PR は、ほかの PR と同じく、reviewer と gate を通る。
- main の ruleset は、`cage/gate`（出してよいのは gate の App だけ）を必須の check にし、承認の数の要件は 0 にする。bypass は、admin の PR からのマージ（上の PR のため）と、gh-infra の App（ADR-019 の前から、空のリポジトリへの最初の配布のため）に限る。ADR-009 の「bypass は設けない」は、この形に改める。
- auto-merge は、ADR-009 のとおり、cage の外で有効にする。GitHub Actions のワークフロー（`pull_request_target` の `opened`、`reopened`、`ready_for_review`。draft には有効にしない）が、`gh pr merge --auto --merge` を実行する。`pull_request_target` は既定のブランチのワークフローの定義で動くので、PR からは書き換えられない。トークンは ghmint-action で、ghmint の既定の App から取る。ポリシー（`.github/ghmint/auto-merge.rego`）は、このワークフローを既定のブランチの上で、専用の environment の中で動かしたときだけトークンを出す。`GITHUB_TOKEN` は使わない。`GITHUB_TOKEN` で有効にした auto-merge のマージは、ほかのワークフロー（main への push で動く tagpr など）を起動しないからである。
- auto-merge を有効にすること自体は守りにならない。マージできるかは、必須の `cage/gate` が決める。そのため、すべての PR に有効にする。gate を通らない PR（ユーザーの名義で大事な場所を変えるものなど）は、待ったままになる。

## Alternatives

- gate が reviewer も起動する案（1 つのプロセス）。gate が LLM のエージェントの起動と管理まで受け持ち、判定の部分が大きくなる。採用しない。
- gate を GitHub Actions で動かす案。Mac が止まっていても動く。PR がワークフローや判定を書き換えられないように、既定のブランチの定義だけで動かす工夫が要る。Mac は止めないので、採用しない。
- reviewer が人に見てほしいときに、`needs-human` のラベルを付ける案。誰が付けたかを確かめる必要があり、スマホに通知も届かない。レビューの依頼にする。
- ユーザーの名義の PR は、作者がユーザーであることを承認の代わりにする案。sandbox の外のセッションが書いた `.github/ghmint/` の変更が、ユーザーが見ないまま入りうる。採用しない。
- push のたびに reviewer を起動する案。作業の途中や CI の失敗を直している間にもレビューが走り、無駄が多い。draft を外すことを合図にする。
- ユーザーが付けたラベル（`owner-approved` など）を承認の代わりにする案。ユーザーが bypass でマージするのと手間が変わらず、仕組みが増える。採用しない。
- 大事な場所の変更かどうかを、reviewer に判断させる案。reviewer は LLM なので、見落としうる。gate が決まった規則で判定し、reviewer の依頼は承認を求める方向にだけ働かせる。

## Consequences

- Mac が止まっているあいだ、レビューもマージも進まない。`cage gate` と `cage review` の両方を動かしておく必要がある。
- gate が問い合わせる間隔のぶん、マージが遅れる。
- reviewer がユーザーへの依頼を忘れても、大事な場所の変更は、ユーザーの Approve がなければ通らない。ユーザーが気づくのが遅れるだけである。
- reviewer が依頼したことは PR の履歴に残る。ユーザーが Approve すると依頼の一覧からは消えるので、gate は履歴を見る。
- ユーザーの名義の PR で大事な場所を変えるものは、これまでどおりユーザーが手でマージする。
- draft を外したあとで CI が落ちた（main が進んだなど）ときは、gate は通さないが、developer の会話はもう終わっている。Phase 5 ができるまでは、気づいた人が会話を続けて直させる。
