# ADR-019: エージェントの GitHub の操作は、proxy ではなく GitHub の側で制限する

## Status

Accepted

## Context

[ADR-006](./006-built-in-invariants-override-project-policy.md) では、エージェントにマージの API、check run の書き込み、cages リポジトリへのアクセス、素の git push をさせない決まりを、cage の本体（proxy）に組み込むとした。[ADR-008](./008-commits-are-verified-by-github.md) でも、素の `git-receive-pack` は proxy で拒否するとした。

proxy でこれらを止めるには、通信の中身まで見る必要がある。たとえば GraphQL のマージ（`mergePullRequest`）は、メタデータだけでは `POST /graphql` にしか見えない。ボディを読んで解析すれば、大きなボディを毎回読むことになり、ストリーミングのリクエストも止めてしまう。

一方、これらの操作は GitHub の側でも制限できる。

- main の ruleset で、gate の App が出した `cage/gate` の check を必須にできる（[ADR-009](./009-merges-are-decided-by-the-gate.md)）。そうすれば、gate を通らない PR は、どの API でもマージできない。同じ名前の status をリポジトリの管理者が出しても通らないことを、実機で確かめた。
- 署名つきコミットの必須を全部のブランチにかければ、Verified でない push は GitHub が拒否する。
- エージェントのトークンに `checks` と `statuses` の権限を渡さなければ、check run も status も書けない。
- cages リポジトリには cage 用の ghmint のポリシーを置かないので、cages リポジトリ向けのトークンは発行されない。

## Decision

- エージェントの GitHub の操作（マージ、check run と status の書き込み、素の git push、cages リポジトリ）は、proxy では止めない。GitHub の側（ruleset と、ghmint のポリシーで決まるトークンの権限）で制限する。
- ADR-006 のうち、次の決まりはこの ADR で置き換える。
  - 「dev、review、auditor の役割に、マージに関わる API（マージ、auto-merge の有効化など）を使わせない。」
  - 「gate 以外の役割に、check run を書かせない。」
  - 「エージェントに、cages リポジトリへアクセスさせない。」
  - 「エージェントに、素の git push（`git-receive-pack`）をさせない。」
- ADR-008 の「素の `git-receive-pack` は、proxy の組み込みの決まりで拒否する」も、この ADR で置き換える。
- そのため、cage が扱うリポジトリと ghmint のポリシーは、次を満たさなければならない。`cage setup` はこれを設定し、`cage up` は起動のときに確かめ、満たさないリポジトリには着手しない。
  - 全部のブランチで、署名つきコミットを必須にする。
  - main で、gate の App が出す `cage/gate` を必須の check にする（ADR-009）。
  - dev、review、auditor のトークンに、`checks` と `statuses` の書き込みの権限を渡さない。読み取りは渡してよい（reviewer は、CI が通ったかを読む）。
  - cages リポジトリに、cage 用の ghmint のポリシーを置かない。
- 内側のアドレスへの接続の拒否は、proxy の本体に残す（[ADR-017](./017-the-proxy-never-passes-what-it-cannot-read.md)）。GitHub の側では守れないからである。

## Alternatives

- proxy が通信の中身（GraphQL のオペレーションなど）を見て止める案。ボディを毎回読んで解析する必要があり、ストリーミングのリクエストを止める。GitHub の側で守れる操作のために、proxy を重くすることになる。採用しない。
- GitHub の操作の制限を、proxy と GitHub の両方に持たせる案。エラーは早く分かりやすくなるが、同じ決まりを 2 か所で持つと、食い違ったときにどちらが正しいか分からなくなる。採用しない。

## Consequences

- yagihash/cage は、gate ができるまで（Phase 6）、`cage/gate` を必須にできない。その間は、main の ruleset で承認を 1 件必須にして、エージェントの App が自分の PR をマージできないようにする（2026-11-29。yagihash/.github #130）。App は自分の PR を承認できない。承認のあとの push は承認を消す（`dismiss_stale_reviews_on_push`、`require_last_push_approval`）。利用者（admin）は、PR を通したマージに限って bypass する（自分の PR を承認できないため）。これで、developer の App のトークンを持つエージェントに実際の作業をさせてよい。ghmint は既定のブランチからポリシーを読むので、`.github/ghmint/` を書き換える PR は、利用者がマージする前に必ず読む。署名つきコミットの必須は、まだ main にしかかかっていない。

- GitHub の側の設定がずれると、制限が外れる。`cage up` の起動のときの確認が、守りの一部になる。
- エージェントが禁じられた操作を試すと、proxy ではなく GitHub がエラーを返す。
- 単体で proxy を使う人は、GitHub の側の制限を自分で用意する必要がある。
