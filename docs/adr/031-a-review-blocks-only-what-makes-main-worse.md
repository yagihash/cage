# ADR-031: レビューは、マージで main が悪くなるものだけを止める

## Status

Accepted

## Context

reviewer（[ADR-029](./029-the-gate-passes-on-the-reviewers-and-the-users-approvals.md)）は、PR の最新のコミットごとにレビューを出し、直すべきところがあれば Request changes にする。#60（作業場所の `.git` をエージェントの git が書けるようにした PR、[ADR-030](./030-the-worktree-stays-a-plain-clone.md)）では、レビューが 6 回以上往復しても収束しなかった。指摘はどれも正しかった。けれども、完了の物差しがなく、正しい指摘の全部が止める理由になった。直した部分の周りを毎回深く見るので、そのたびに次の指摘が出た。往復を止めたのはユーザーだった。

往復の回数を数えて auditor を呼ぶ案（#62）も作ったが、往復の元（全部が止める理由になること）は変わらなかった。

#60 の指摘を、下の決まりで振り分け直した。PR が名乗った範囲は「v0.1.3 で fetch もコミットもできなくなったのを直し、`.git` の config と hooks はこれまでどおり守る」である。

- 止める指摘は 5 つだった。`.git/commondir`、`modules/`、`worktrees/` を書けるようにしたこと、`rebase-merge/` に `exec` の行を書けるようにしたこと、commondir で alternates の確かめを素通りできること（1 回目）、`.git/HEAD` を書けるようにしたために作業場所が bare リポジトリになり、`cage review` の checkout が上のリポジトリで動くこと（2 回目）。どれも、この差分が既存の守り（`.git` 全体の禁止）を弱めたものである。
- 止めない指摘は、残りの全部だった。大文字と小文字によるすり抜けと入れ子のリポジトリは、もとから main にある。`--track` や rebase が使えないことは退行ではない（前は何もできなかった）。3 回目からの指摘は、ほとんどが、この PR で新しく作った見張り（gitcheck）の網の穴で、網に穴があっても main は悪くならない。
- 決まりに従えば、1 回目のレビューが止める指摘を全部見つけていれば、1 回の Request changes のあと、2 回目で Approve になった。実際の見つかり方でも、2 回の Request changes のあと、3 回目で Approve になった。gitcheck はこの PR では作らず、続きのタスクになった。

## Decision

- reviewer の物差しは、「マージすると、マージしない場合より main が悪くなるか」である。完璧かどうかは問わない。
- 止める指摘（Request changes にする）は、次のものに限る。
  - この差分が持ち込んだ退行やバグ。
  - Accepted な ADR に反するもの。
  - PR の本文が名乗った範囲（`## Scope` の「Does」）を満たさないもの。
  - 既存の守りを弱めるもの。
- 止めない指摘は、もとから main にある問題、範囲の外の固め、より良い書き方である。reviewer は Approve したうえで、これらを続きのタスクとして並べる。
- 2 回目からのレビューでは、前の止める指摘が直ったかと、前にレビューしたコミットからの差分だけを見る。変わっていない場所で新しく見つけたものは、止めないものに回す。前にどのコミットをレビューし、何で止めたかは、reviewer に探させない。`cage review` が、タイムラインの reviewer のいちばん新しい結論（Approve か Request changes）から決まった規則で見つけ、起動のメッセージに、そのコミットと、Request changes なら本文と行ごとのコメントを入れて渡す（[internal/review](../../internal/review/)）。LLM が探すと、見誤ることがあり、時間もかかるからである。
- 人に上げるのは、方針や守りの範囲の判断だけにする。同じ種類の指摘が続き、ふさいでも次が出ると reviewer が判断したら、Request changes の代わりに、決まった印（`<!-- cage:ask-user -->`）で始まるコメントを出し、ユーザーにレビューを依頼する。依頼は、既存の `reviewer_requested_user` として gate に効く。
- gate は変えない。reviewer の Approve を求めるのも、今のままである。
- 止めない指摘は、cage のタスク（[ADR-014](./014-tasks-live-in-cage-not-in-github-issues.md)）ができるまで、レビューの本文の、決まった印（`<!-- cage:follow-ups -->`）の付いた節に、1 行に 1 つずつ、Markdown の箇条書きで並べる。reviewer は、レビューのたびに、まだ残っているものを並べ直す。数えるのは、PR ごとに、reviewer のいちばん新しい節だけである。`cage review` は、reviewer が終わるたびに、最後の報告（エージェントの JSON の `result`）からこの節を読み、項目ごとに、リポジトリ、PR の番号、head のコミット、そのときの PR の状態（open、merged、closed）、時刻を付けて、プロジェクトの `state/` の下の JSON Lines のファイルに追記する。`cage review follow-ups` は、GitHub でなくこのファイルから、PR ごとに最後のレビューの項目を並べる（[internal/review](../../internal/review/)）。閉じた PR には reviewer を起動しない。
- 安全装置として、`cage review` は往復を決まった規則で数える。reviewer の Approve かユーザーの言葉（コメントかレビュー）のあとで、reviewer が Request changes を出した、違う最新のコミットの数である。却下されたレビューは、数えも 0 に戻しもしない（GitHub は、もとが Approve だったかを残さない）。数が 3 に達したら、`cage review` は reviewer を起動せず、`<!-- cage:ask-user -->` で始まるコメントを出して、ユーザーにレビューを依頼する。この印のあとは、ユーザーがコメントするかレビューするまで、reviewer を起動しない。安全装置は、レビューの判断をしない。止めて、人に渡すだけである。ユーザーへの依頼は、reviewer が上げたときと同じく、gate に `reviewer_requested_user` として効く。その PR は、reviewer の Approve に加えて、ユーザーの Approve でマージされる。
- developer は、PR の本文の `## Scope` に、「Does」（やること）と「Does not」（やらないこと、守らないもの）を書く（[.github/pull_request_template.md](../../.github/pull_request_template.md)）。reviewer は、それを物差しにする。守りの境目を変える PR では、守るものと守らないものを、ここではっきりさせる。

## Alternatives

- 往復の回数を数えて、auditor が範囲を決め、そのあとはユーザーの Approve でマージする案（#62）。結局ユーザーの Approve が要り、LLM の段を 1 つ増やしても、往復の元（全部が止める理由になること）は変わらない。gate も、レビューの本文の印を読んで判定を変えることになり、小さく保てなくなる。採用しない。
- 回数を数えるだけで止め、物差しは変えない案。止めたあとのユーザーの判断が毎回要り、自律して前に進む力は上がらない。安全装置としてだけ残す。
- reviewer に、すべての指摘で止めさせ、developer に全部直させる案。#60 で収束しなかった。採用しない。

## Consequences

- reviewer が甘くなる、という懸念には、次のことで答える。止める指摘の定義が具体的であること（この差分が持ち込んだもの、ADR、名乗った範囲、既存の守り）。大事な場所の変更には、これまでどおりユーザーの Approve が要ること（ADR-029）。main 全体を見る auditor（design.md）が、あとで拾うこと。
- 残るリスクは、本物のバグを、止めない指摘に分けてしまうことである。とくに「この差分が持ち込んだか」を見誤るとそうなる。reviewer は、迷ったら止める指摘にする。
- 止めない指摘が、たまって放置されるおそれがある。`cage review follow-ups` の件数を、日報（あとで作る）に出す。
- PR の本文の `## Scope` が曖昧だと、物差しも曖昧になる。reviewer は、範囲が書かれていない PR では、範囲を書くように求めてよい（名乗った範囲が分からないことは、止める指摘に当たる）。
- 往復の回数のしきい値は、設定にせず、`cage review` の中に持つ。
