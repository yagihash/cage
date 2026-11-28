# ADR-031: レビューの往復が続いたら、auditor が範囲を決め、そのあとはユーザーの承認でマージする

## Status

Accepted

## Context

reviewer（[ADR-029](./029-the-gate-passes-on-the-reviewers-and-the-users-approvals.md)）は、PR の最新のコミットごとにレビューを出す。直すたびに新しいコミットができ、reviewer はまたレビューする。#60（作業場所を守る仕組み、[ADR-030](./030-the-worktree-stays-a-plain-clone.md)）では、reviewer が穴を 1 つ見つけ、それを直すと次の穴が見つかる、ということが続いた。指摘はどれも正しかった。けれども、問題そのものが「穴をふさぎ続けても終わらない種類」だった。それに気づいて、やり方を変えたのはユーザーだった（「永遠に終わらんね」）。reviewer は最新のコミットを見るので、往復の全体を見て、範囲や方針を見直す役がいない。

design.md の auditor は、reviewer の App を共用する役割である。

## Decision

- `cage review` は、PR ごとに、往復の回数を数える。最後の auditor の判断か、reviewer の最後の Approve よりあとで、reviewer が Request changes を出した、違う最新のコミットの数である。却下（dismiss）された Request changes も数える。却下できる側が、回数を抑えられないようにするためである。数えるのは、PR のレビューの一覧から決まった規則で行い、LLM に判断させない（[internal/review](../../internal/review/)）。
- 回数が 3 に達し、最新のコミットに reviewer の結論（Approve か Request changes）がなければ、`cage review` は reviewer の代わりに auditor を起動する。auditor は、reviewer と同じ閉じ込めの中で（`cage agent run` の review の役割、reviewer の App）、auditor のプロンプトで動く。
- auditor は、PR、全部のレビューとスレッド、関係する ADR を読み、判断を最新のコミットへのレビューのコメント（COMMENTED）として出す。本文は、決まった印（`<!-- cage:audit -->`）で始める。この印のあるコメントが、往復の回数を 0 に戻す。gate は、コメントを数えない。
- auditor が決めてよいのは、範囲である。指摘を、この PR で直すものと、あとに回すものに分ける。あとに回すものは、判断のコメントに並べる。cage のタスク（[ADR-014](./014-tasks-live-in-cage-not-in-github-issues.md)）ができたら、タスクにする。
- やり方や守りの範囲を変える判断（設計の方針、ADR の決定、何を守りとするか）は、auditor は決めない。選択肢と自分の勧めを判断のコメントに書き、ユーザーにレビューを依頼する。
- auditor が判断を出さないまま、同じ最新のコミットで試行を使い切ったら、`cage review` は reviewer に戻す。PR が、誰の結論もないまま止まらないようにするためである。
- auditor は、判断を出したら、必ずユーザーにレビューを依頼する。
- auditor の判断が出た PR では、そこから先はユーザーが決める。gate は、reviewer の Approve を求めず、かわりに最新のコミットへのユーザーの Approve を求める（[internal/gate](../../internal/gate/)）。`cage review` は、その PR に、reviewer も auditor も、もう起動しない。auditor の判断より先に reviewer の Approve を待つと、同じ往復に戻りうるからである。これは gate の条件を緩めるものではない。bot の Approve を、ユーザーの Approve に置き換える。ユーザーの名義の PR は、これまでどおり、ユーザーが admin の bypass でマージする。
- auditor はマージを決めない。

## Alternatives

- 往復の回数を、reviewer や developer に数えさせる案。LLM は数え間違えるし、往復を止めたくない側が数えることになる。`cage review` が決まった規則で数える。
- auditor に方針まで決めさせる案。方針の変更は、ADR や守りの範囲を変えることが多く、ユーザーが決めることである（[ADR-029](./029-the-gate-passes-on-the-reviewers-and-the-users-approvals.md) の大事な場所）。auditor は勧めを書いて上げる。
- 回数で止めて、ユーザーにだけ知らせる案。範囲の振り分けのように、ユーザーが決めなくてよいことまで、ユーザーの手を待つことになる。
- reviewer のプロンプトで、「指摘が続いたら一歩引け」と頼む案。reviewer は最新のコミットを見る役で、同じ役に往復の見直しを任せると、どちらも甘くなる。役を分ける。

## Consequences

- 回数のしきい値は、設定にせず、`cage review` の中に持つ。プロジェクトごとに変えたくなったら、そのときに設定に出す。
- auditor の判断は、reviewer の App の名前で出る。reviewer の Request changes と、auditor の判断は、印で見分ける。reviewer が印を付けたコメントを出せば、その PR は auditor の判断が出たものとして扱われ、ユーザーの Approve が要るようになる。同じ App なので、これは防げないが、ユーザーの承認が要る側にしか働かない。reviewer のプロンプトで、印を使わないように書く。
- auditor の判断が出た PR は、ユーザーが Approve するまでマージされない。auditor が入るたびに、ユーザーの手が要る。
- auditor のプロンプトがなければ、auditor は起動せず、往復はこれまでどおり続く。
