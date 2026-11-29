# ADR-031: レビューの往復が続いたら、auditor が範囲を決め、そのあとはユーザーの承認でマージする

## Status

Accepted

## Context

reviewer（[ADR-029](./029-the-gate-passes-on-the-reviewers-and-the-users-approvals.md)）は、PR の最新のコミットごとにレビューを出す。直すたびに新しいコミットができ、reviewer はまたレビューする。#60（作業場所を守る仕組み、[ADR-030](./030-the-worktree-stays-a-plain-clone.md)）では、reviewer が穴を 1 つ見つけ、それを直すと次の穴が見つかる、ということが続いた。指摘はどれも正しかった。けれども、問題そのものが「穴をふさぎ続けても終わらない種類」だった。それに気づいて、やり方を変えたのはユーザーだった（「永遠に終わらんね」）。reviewer は最新のコミットを見るので、往復の全体を見て、範囲や方針を見直す役がいない。

design.md の auditor は、reviewer の App を共用する役割である。

## Decision

- `cage review` は、PR ごとに、往復の回数を数える。最後の auditor の判断か、reviewer の最後の Approve よりあとで、reviewer が Request changes を出した、違う最新のコミットの数である。却下（dismiss）されたレビューは、数えも 0 に戻しもしない。GitHub は、却下されたレビューがもとは Approve（push で古くなったものは、ruleset が却下する）だったか Request changes だったかを残さないからである。developer が Request changes を却下すれば回数を少なく見せられるが、延びるのは往復だけで、gate の判定は甘くならない。数えるのは、PR のレビューの一覧から決まった規則で行い、LLM に判断させない（[internal/review](../../internal/review/)）。
- 回数が 3 に達し、最新のコミットに reviewer の結論（Approve か Request changes）がなければ、`cage review` は、まず最新のコミットに、決まった印（`<!-- cage:audit -->`）で始まるコメントを、reviewer の App で出し、ユーザーにレビューを依頼する。それから、auditor を 1 回だけ起動する。印が出せなければ、auditor は起動しない。依頼は、出せなくても auditor を起動する（印がもう、ユーザーが決めることを示している）。ユーザーの名義の PR には、依頼を出さない（GitHub が断る）。auditor は、reviewer と同じ閉じ込めの中で（`cage agent run` の review の役割、reviewer の App）、auditor のプロンプトで動く。印は、auditor ではなく `cage review` が、auditor より先に出す。auditor が何を出しても（Approve でも）、その時点で PR はユーザーが決めるものになっているようにするためである。印は、レビューの状態によらず数える。
- auditor は、PR、全部のレビューとスレッド、関係する ADR を読み、判断を最新のコミットへのコメントとして出す。
- auditor が決めてよいのは、範囲である。指摘を、この PR で直すものと、あとに回すものに分ける。あとに回すものは、判断のコメントに並べる。cage のタスク（[ADR-014](./014-tasks-live-in-cage-not-in-github-issues.md)）ができたら、タスクにする。
- やり方や守りの範囲を変える判断（設計の方針、ADR の決定、何を守りとするか）は、auditor は決めない。選択肢と自分の勧めを判断のコメントに書き、ユーザーにレビューを依頼する。
- auditor が判断を出さずに終わっても、もう一度は起動しない。PR は、すでにユーザーが決めるものになっている。
- 印の出た PR では、そこから先はユーザーが決める。gate は、reviewer の Approve を求めず、かわりに最新のコミットへのユーザーの Approve を求める（[internal/gate](../../internal/gate/)）。`cage review` は、その PR に、reviewer も auditor も、もう起動しない。reviewer の Approve を待つと、同じ往復に戻りうるからである。これは gate の条件を緩めるものではない。bot の Approve を、ユーザーの Approve に置き換える。ユーザーの名義の PR は、これまでどおり、ユーザーが admin の bypass でマージする。
- auditor はマージを決めない。

## Alternatives

- 往復の回数を、reviewer や developer に数えさせる案。LLM は数え間違えるし、往復を止めたくない側が数えることになる。`cage review` が決まった規則で数える。
- auditor に方針まで決めさせる案。方針の変更は、ADR や守りの範囲を変えることが多く、ユーザーが決めることである（[ADR-029](./029-the-gate-passes-on-the-reviewers-and-the-users-approvals.md) の大事な場所）。auditor は勧めを書いて上げる。
- 回数で止めて、ユーザーにだけ知らせる案。範囲の振り分けのように、ユーザーが決めなくてよいことまで、ユーザーの手を待つことになる。
- reviewer のプロンプトで、「指摘が続いたら一歩引け」と頼む案。reviewer は最新のコミットを見る役で、同じ役に往復の見直しを任せると、どちらも甘くなる。役を分ける。

## Consequences

- 回数のしきい値は、設定にせず、`cage review` の中に持つ。プロジェクトごとに変えたくなったら、そのときに設定に出す。
- auditor の判断は、reviewer の App の名前で出る。reviewer の Request changes と、auditor の判断は、印で見分ける。reviewer や auditor が印を付けたものを出せば、その PR はユーザーの Approve が要るものになる。同じ App なので、これは防げないが、ユーザーの承認が要る側にしか働かない。
- 印の出た PR は、ユーザーが Approve するまでマージされない。auditor が入るたびに、ユーザーの手が要る。
- auditor のプロンプトがなければ、auditor は起動せず、往復はこれまでどおり続く。
