# ADR-009: マージしてよいかは gate の check run だけで決め、マージは auto-merge に任せる

## Status

Accepted

## Context

人のレビューは極力減らしたい。CODEOWNERS には GitHub App を指定できないので、承認を CODEOWNERS で必須にすると自動でマージできない。

マージを止める理由は、レビューの結果だけではない。main の CI が失敗しているとき、指標が劣化したとき、ゴールからずれたときにも止めたい。

## Decision

- main の ruleset では、`cage/gate` の check を必須にする。この check を出せる App は `yagihash-cage-gate` だけにする。承認の数は要件にしない。bypass は設けない。
- gate は、LLM ではない cage 本体のコードとして動く。判定は Rego で書く。判定の入力は、レビューの結果、ユーザーの approve、main の健全さ、CI の結果、変更したファイル、PR の base、依存先の PR の状態である。
- ユーザーの approve が必要な PR は、プロジェクトのポリシーで決める。必要な PR では、gate が approve があるかを確かめる。
- gate は、条件がそろうまで check を通さない。監視がマージを止めたら、開いている PR の check を通さない状態に戻す。
- gate は、PR の base が default branch でなければ通さない。PR の本文に書いた依存先（`Depends-On: #N`）がマージされていなければ通さない。
- マージは GitHub の auto-merge に任せる。auto-merge は、cage の外で GitHub Actions のワークフローが有効にする。cage の App はマージに関わらない。
- マージの方式は merge commit にする。依存関係のある作業は、原則として stacked PR で進める。
- gate の動かし方、reviewer との受け渡し、ユーザーの承認が要る PR、bypass の扱いは、[ADR-029](./029-the-gate-passes-on-the-reviewers-and-the-users-approvals.md) で決める。

## Alternatives

- CODEOWNERS でユーザーの承認を必須にする案。App を指定できず、自動でマージできない。採用しない。
- gate が自分でマージする案。gate に `contents:write` が要る。gate は判定だけに専念させる。採用しない。
- merge queue を使う案。gate が merge group にも対応する必要があり、作りが重くなる。今は採用しない。
- squash merge にする案。stacked PR の子 PR に、毎回 rebase が要る。採用しない。

## Consequences

- check を通してから実際にマージされるまでの間に、監視が止めても間に合わないことがある。gate は、マージの直前まで check を通さない作りにする。
- 本文の `Depends-On` の記述は、待つ方向にしか働かない。書き間違えても守りは緩まない。書き忘れても、base の条件があるので、親より先に main に入ることはない。
- 「マージした人」の記録は、auto-merge を有効にしたワークフローの identity になる。
- cage が扱うリポジトリには、ruleset、auto-merge、ブランチの自動削除などの GitHub 側の設定が要る。`cage up` は起動時にそれを確かめ、満たさないリポジトリには着手しない。
