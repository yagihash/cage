# ADR-019: proxy のポリシーは宛先だけを決め、GitHub の操作の制限は GitHub の側で守る

## Status

Accepted

## Context

proxy は、どの通信を通すかをポリシー（Rego）で決める（[ADR-005](./005-the-proxy-intercepts-all-https-traffic.md)）。[ADR-006](./006-built-in-invariants-override-project-policy.md) では、エージェントにマージの API、check run の書き込み、cages リポジトリへのアクセス、素の git push をさせない決まりを cage の本体に組み込むとした。proxy でこれらを止めるには、通信の中身（GraphQL のオペレーションなど）まで見る必要がある。

ポリシーにボディを渡すと、大きなボディを毎回読んで解析することになり、ストリーミングのリクエストも止めてしまう。ボディをメタデータだけで見分けられない GraphQL のマージ（`mergePullRequest`）は、proxy では止められない。

一方、これらの操作は GitHub の側でも守れる。

- main の ruleset は、gate の App が出した `cage/gate` の check を必須にしている（[ADR-009](./009-merges-are-decided-by-the-gate.md)）。gate を通らない PR は、どの API でもマージできない。同じ名前の status を管理者が出しても通らないことを、実機で確かめた。
- 署名つきコミットの必須を全部のブランチにかければ、Verified でない push は GitHub が拒否する。
- dev のトークンに `checks` と `statuses` の権限を渡さなければ、check run も status も書けない。
- cages リポジトリには cage 用の ghmint のポリシーを置かないので、cages リポジトリ向けのトークンは発行されない。

## Decision

- proxy のポリシーには、メタデータ（役割、scheme、ホスト、ポート、メソッド、パス、クエリ）だけを渡す。ヘッダーとボディは渡さない。
- ポリシーは `package cage.proxy` に書く。`deny` に理由が 1 つでもあれば拒否し、そうでなければ `allow` が真なら通し、どちらでもなければ設定の既定（`deny` か `allow`。初期値は `deny`）に従う。評価に失敗したら拒否する。
- `package cage.proxy` のファイルがない、または `allow` も `deny` もないポリシーは、読み込まずに起動を止める。名前を書き間違えたポリシーが、何も決めないまま既定だけで動くのを防ぐためである。
- ポリシーに渡すパスは、上流が読むパスと同じでなければならない。`.` や `..` の区切り、空の区切り（`//`）、エンコードされた `/` `\` `.` を含むパスは、ポリシーに渡さずに `400` で拒否する。観測モードでも拒否する。
- 観測モードでは、拒否するはずの通信も通し、アクセスログにそのことと理由を残す（中継の失敗の理由とは別の項目に残す）。強制モードでは `403` を返す。モードの初期値は強制モードとする。
- 設定にポリシーを書かなければ、ポリシーでは何も止めない（内側のアドレスの拒否だけが効く）。そのときは、起動のときに警告を出す。
- 動作のログに出す理由も、アクセスログと同じく伏せ字を通す。
- proxy には、GitHub の操作（マージ、check run と status の書き込み、素の git push、cages リポジトリ）を止める組み込みの決まりを持たせない。これらは GitHub の側（ruleset と、ghmint のポリシーで決まるトークンの権限）で守る。ADR-006 のうち、次の決まりはこの ADR で置き換える。
  - 「dev、review、auditor の役割に、マージに関わる API（マージ、auto-merge の有効化など）を使わせない。」
  - 「gate 以外の役割に、check run を書かせない。」
  - 「エージェントに、cages リポジトリへアクセスさせない。」
  - 「エージェントに、素の git push（`git-receive-pack`）をさせない。」
- [ADR-008](./008-commits-are-verified-by-github.md) の「素の `git-receive-pack` は、proxy の組み込みの決まりで拒否する」も、この ADR で置き換える。
- そのため、cage が扱うリポジトリと ghmint のポリシーは、次を満たさなければならない。`cage setup` はこれを設定し、`cage up` は起動のときに確かめる。
  - 全部のブランチで、署名つきコミットを必須にする。
  - main で、gate の App が出す `cage/gate` を必須の check にする（ADR-009）。
  - dev、review、auditor のトークンに、`checks` と `statuses` の権限を渡さない。
  - cages リポジトリに、cage 用の ghmint のポリシーを置かない。
- 内側のアドレスへの接続の拒否は、proxy の本体に残す（[ADR-017](./017-the-proxy-never-passes-what-it-cannot-read.md)）。GitHub の側では守れないからである。

## Alternatives

- ポリシーに、GraphQL のオペレーションなど、ボディから取り出した情報も渡す案。ボディを毎回読んで解析する必要があり、ストリーミングのリクエストを止める。GitHub の側で守れる操作のために、proxy を重くすることになる。採用しない。
- GitHub の操作の制限を、proxy と GitHub の両方に持たせる案。エラーは早く分かりやすくなるが、同じ決まりを 2 か所で持つと、食い違ったときにどちらが正しいか分からなくなる。採用しない。

## Consequences

- GitHub の側の設定がずれると、守りが外れる。`cage up` の起動のときの確認が、守りの一部になる。
- エージェントが禁じられた操作を試すと、proxy ではなく GitHub がエラーを返す。エージェントへのエラーの見え方は、GitHub の応答に任せる。
- 単体で proxy を使う人は、GitHub の側の守りを自分で用意する必要がある。
- ポリシーはメタデータしか見ないので、同じ宛先とパスへの通信を、ボディの中身で区別できない。

## Not decided here

- ポリシーのファイルを変えたときに、proxy を止めずに読み直すかどうか。
- 役割ごとのポリシーの書き分け（役割は 1-4 で区別する。それまで `input.role` は空である）。
