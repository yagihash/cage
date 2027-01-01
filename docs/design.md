# cage 設計

cage は、ローカルマシン上で AI エージェントに自律的にソフトウェア開発をさせるためのハーネスである。認証プロキシ、エージェントの起動と管理、レビュー、マージ判定（gate）、監視をひとつのツールとして提供する。

この文書は、2026-11 時点で合意した設計をまとめたものである。未決の項目は末尾の「未決事項」に挙げる。

## 目的

- ユーザー本人の identity でエージェントに PR を作らせると、ユーザーはその PR を自分で approve できない。また、ユーザーの権限をすべてエージェントに渡すことになる。
- そこで、AI（開発）、AI（レビュー）、マージ判定、ユーザーの identity を分ける。開発した AI が自分でマージする流れをなくす。
- 人のレビューは極力減らす。大きなゴールに向けたタスクの切り出しから、実装、レビュー、マージまでを AI に任せる。ユーザーは日次で成果を確認して、方向を修正する。

## 役割

| 役割 | 担うこと | 実行主体 | GitHub App |
|---|---|---|---|
| planner | `goals.md` から次のタスクを積み、依存を付け、着手を待つタスクの順番を入れ替える | LLM エージェント | ghmint の既定の App（読み取りだけのポリシー） |
| dev | タスクを実装して、コミット、push、PR の作成をする | LLM エージェント | `yagihash-cage-developer` |
| review | PR をレビューする。人の確認が必要かどうかを判断する | LLM エージェント | `yagihash-cage-reviewer` |
| auditor | main に入ったコードや、main 全体をレビューしてタスクを作る | LLM エージェント | `yagihash-cage-reviewer`（共用） |
| gate | マージしてよいかを判定して、check run を出す | cage 本体（LLM ではない） | `yagihash-cage-gate` |
| D（監視） | main の健全さとゴールからのズレを監視する。日報を作る。必要ならマージを止める | cage 本体 + LLM | — |

- 役割と App の対応は `cage.yaml` で設定する。App と役割は 1 対 1 ではない。
- 同じ役割のエージェントは複数並行して動くが、cage はそれらを区別しない（同じ identity と同じポリシーを使う）。
- 役割は区別する。proxy は役割ごとに、差し込むトークンを切り替える。

## 使い方

### ディレクトリ構成

設定は git で管理する（例: `yagihash/cages` リポジトリ）。実行時のデータは、そのリポジトリの外に置く。

```
yagihash/cages/                   (git 管理)
  cages.yaml                      # cages リポジトリのルートを示す目印
  rivus/                          # プロジェクトごとのディレクトリ
    cage.yaml                     # 対象リポジトリ（複数可）、役割と App の対応、proxy、エージェント、指標
    policy/*.rego                 # gate / dispatch / 監視 のポリシー
    prompts/                      # 各役割のプロンプト
    skills/<役割>/<名前>/SKILL.md  # 各役割に渡す skill（任意。developer には cage の pr skill が既定で付く）
    goals.md                      # ゴールと方針（planner が読む。ユーザーか operator が書き、cage のエージェントは書けない）

~/.local/share/cage/projects/rivus/   (git 管理外)
  ca/ logs/ state/                # エージェントに見せない（state/ に状態 DB state.sqlite と、タスクごとのロック state/tasks/）
  agent/                          # エージェントが使う（git の設定と hooks、mise、キャッシュ）。タスクのものは agent/<役割>/tasks/<タスク名>/
  repos/<owner>/<repo>/           # base clone
  worktrees/00042-brave-otter/    # タスクごとの作業場所（repos/ からの `git clone --shared`。ブランチは cage/00042-brave-otter）
~/.local/share/cage/keys/             # マシン全体の Secure Enclave の鍵 blob
```

- CA の秘密鍵、ログ、state、clone、worktree は、cages リポジトリに入れない。
- 1 つのプロジェクトで複数のリポジトリを扱える。複数のプロジェクトを同時に起動できる（proxy、TUI、ポート、CA はプロジェクトごとに分ける）。
- 全プロジェクト共通の設定（`_shared/`）は、必要になるまで作らない。

### コマンド

```
$ cd cages && cage setup          # ユーザーが手で実行する
$ cd cages/rivus && cage up       # 前面で TUI を表示して稼働する。Ctrl-C で、動いている developer をツールの区切りで一時停止させてから止まる（番を終えて裏のコマンドだけを待つ developer は、待たずに止める）。2 回目の Ctrl-C で developer をすぐに止める
```

`cage setup` は、ユーザー本人の権限（gh の認証）で動き、proxy を通らない。次の作業を行う。

1. 対象リポジトリを選ぶ。
2. `cages/<project>/` の雛形を作る（cages リポジトリへの PR）。
3. yagihash/.github（gh-infra）に、ruleset やリポジトリ設定の PR を作る。
4. 各対象リポジトリに、ghmint のポリシー（`.github/ghmint/cage-*.rego`）とワークフローを置く PR を作る。
5. 手動で行う作業の一覧を出す（App のインストール、`allowed_merge_methods` など）。

GitHub 側の設定を反映する方法（gh-infra への PR か、API での直接設定か）は差し替えられるようにする。

`cage setup` はまだない（Phase 9）。今は、operator（ユーザーの identity で cages リポジトリで動く Claude Code）が、cage の skill（`cage-ops-init`、`cage-ops-setup`）に沿って同じことを行い、`cage project check` が結果を確かめる。

`cage up` は、起動時に GitHub 側の設定を読み取って確かめる。条件を満たさないリポジトリには着手しない。条件は次のとおり。

- main の ruleset で、gate の App が出す `cage/gate` が必須の check になっている。
- 全部のブランチで、署名つきコミットが必須になっている。
- dev、review、auditor の ghmint のポリシーが、`checks` と `statuses` の書き込みの権限を渡さない（読み取りはよい。reviewer は CI の結果を読む）。
- cages リポジトリに、cage 用の ghmint のポリシーがない。
- auto-merge が有効で、App がインストールされている。

1 つのプロジェクトで動く `cage up` は 1 つだけ。状態ディレクトリの `up.lock` を flock で持ち、2 つ目は何も書かずに断る。落ちた `cage up` のロックは、カーネルがプロセスと一緒に放す。

`cage up` は LaunchAgent にしない。マシンを再起動したら、ログイン後にユーザーが `cage up` し直す。

### パーツを単体で使う

パーツは、ハーネスの設定なしで動くサブコマンドとしても使える。ハーネス（`cage up`）は、`cage.yaml` から各パーツの設定を作り、パーツを起動して組み合わせる。

```
$ cage proxy --config proxy.yaml      # MITM proxy（ログ、トークンの差し込み）
$ cage token github ...               # ID Token を作り、ghmint から installation token を取る
$ cage agent run --config agent.yaml --role dev   # 役割の sandbox で Claude Code を起動する
$ cage agent run --config agent.yaml --role dev --task new      # タスクを作り（名前は cage が付ける）、その作業場所で起動する
$ cage agent run --config agent.yaml --role dev --task NAME     # そのタスクの作業場所で、もう一度起動する
$ cage agent clean --config agent.yaml                         # PR がすべて終わったタスクの作業場所と生成物（developer の stream-json も）を消し、タスクの状態に書く
$ cage task add "タイトル" [--body FILE] --config agent.yaml   # タスクを積む（名前はデータベースが付ける）
$ cage task list|show NAME [--json] --config agent.yaml       # タスクを読む（タスクは developer のものだけ）。状態 DB を作らず、古い形式を上げもしない（上げるのは cage up と、タスクを変えるコマンド）
$ cage task cancel NAME --config agent.yaml                    # 着手を待つタスク、設計の相談待ちのタスクを取り消す（作業場所も消す。消せなかった分は cage up の見回りが消す）
$ cage task cancel NAME --force --config agent.yaml            # 終わっていないタスクを、何をしていても取り消す（developer を止め、開いている PR を閉じ、作業場所を消す。ブランチは残す）
$ cage task move NAME --before|--after NAME2 | --top | --bottom  # 着手を待つタスクの順番を変える
$ cage task depend NAME --on NAME2 | --remove NAME2            # 依存を足す、外す。add にも --depends-on がある
$ cage goal add|list|show|planned|assign|decide|end            # ゴールの名前と、どのタスクがどのゴールのものかを持つ（本数を数えるため。ゴールの中身は goals.md）
$ cage promise add TEXT|--body FILE --kind policy|later [--goal GOAL]... [--decided DATE]  # ユーザーの決めた方針と、後に回した約束を残し、番号を出す
$ cage promise list [--all] [--json] | show N                  # 開いているもの（--all で終わったものも）を、行き先のゴールの今の状態と一緒に出す
$ cage promise move N GOAL...|none | link|unlink N TASK...     # 行き先を置き換える、タスクと結ぶ、外す
$ cage promise close N --reason TEXT --user TEXT               # 理由とユーザーの言葉を残して終える。消しはしない
$ cage task extra NAME [--model MODEL | --off]                 # タスクを追加の枠に置く（developer の数の設定を超えて動かす。同時に 1 つ。--off で外す。--model で、枠にある間のモデルを決める）
$ cage task note NAME TEXT | --body FILE | --drop              # 着手したタスクの developer に、次に起こすときの一言を残す（このために起こしはしない。--drop で取り消す）
$ cage task retry NAME                                         # cage review があきらめた head に、reviewer を起動し直す
$ cage remind add TEXT --when-ended NAME | --at TIME           # 知らせを登録し、番号を出す。タスクが終わったとき、またはその時刻に、cage notices で 1 回だけ知らせる
$ cage remind list [--json] | drop N                           # まだ知らせていないものを出す、取り消す
$ cage review list [--all] [--json]                            # レビューのキューを読む（あきらめた head も出す）
$ cage review retry OWNER/NAME#N                               # タスクのない PR で、同じことをする
$ cage agent run --config agent.yaml --role review --review NAME  # レビューのキューの行の作業場所で起動する（cage review が使う）
$ cage jwks export                    # JWKS と OIDC discovery の文書を出す
git-remote-cage                        # git が push のときに呼ぶ remote helper
```

## 配布とパッケージ構成

- Go のバイナリは `cage` 1 つにする。`git-remote-cage` は `cage` への symlink で、起動されたときの名前で remote helper として動く。Secure Enclave の補助バイナリ `cage-se`（Swift）は別にする。
- Homebrew の formula を 1 つにし（yagihash/homebrew-tap）、3 つを一緒に入れる。

```
cmd/cage/                 # 入口。argv[0] で remote helper に切り替える
se/                       # cage-se（Swift、CryptoKit）
internal/
  # パーツ（単体で動く。ハーネスのパッケージを import しない）
  proxy/                  # MITM、ローカル CA、役割ごとの接続、アクセスログ
  policy/                 # OPA の組み込み、gate / dispatch / 監視 のポリシー
  identity/               # cage-se を使う crypto.Signer、ID Token、JWKS
  token/                  # ghmint の TokenSource、キャッシュ、宛先リポジトリの判定
  remotehelper/           # git-remote-cage
  agent/                  # Claude Code の起動、settings / git の設定 / mise / PATH の生成
  # ハーネス（パーツを組み合わせる）
  config/                 # cages.yaml / cage.yaml の読み込みと検証、パーツの設定の生成
  layout/                 # 実行時データの置き場所
  state/                  # 状態 DB
  dispatch/ gate/ github/ review/ audit/ monitor/ planner/
  tui/
```

- パーツからハーネスへの import は、テストで禁止する。
- パッケージの名前と分け方は、実装を始めるときに見直す。上の表は出発点である。

## GitHub App Token の発行

### 流れ

```
cage-se (Secure Enclave) ─sign→ ID Token (ES256)
  → ghmint POST /token (scope, policy)
      ID Token を JWKS で検証する
      対象リポジトリの .github/ghmint/<policy>.rego を評価する
      → app, permissions, repositories
  → GitHub App installation token
  → cage proxy がリクエストに差し込む
```

- ghmint を複数の App に対応させる。Rego ポリシーの出力 `app` で、発行に使う App を選ぶ（省略時は default の App）。
- cage 用の App は全リポジトリにインストールする。権限の絞り込みは ghmint のポリシーで行う。絞り込みが手元の外（Cloud Run）で効くので、手元が破られても被害はポリシーの範囲にとどまる。
- 検討して採用しなかった案:
  - cage が KMS で直接 App JWT を作る案。App を全リポジトリにインストールする前提だと、手元が破られたときに全権限が漏れる。
  - cage 用に ghmint をもう 1 つデプロイする案。2 つの ghmint が同じ `.github/ghmint/*.rego` を読んでしまう。

### ID Token

```json
{
  "iss": "https://yagihash.github.io/cages",
  "sub": "cage:machine:<SHA-256(\"cage-machine:\" + IOPlatformUUID) の hex>",
  "aud": "sts.yagihash.dev",
  "repository": "yagihash/rivus",
  "repository_id": "…",
  "repository_owner": "yagihash",
  "repository_owner_id": "…",
  "cage_role": "dev",
  "cage_host": "<host>",
  "iat": 0, "exp": 0, "jti": "…"
}
```

- ヘッダーは `{"alg":"ES256","kid":"<マシンごとの鍵の RFC 7638 thumbprint>","typ":"JWT"}`。
- 有効期間は 5 分で、`nbf` は `iat` と同じにする。`jti` は毎回ランダムにする。1 回の ghmint とのやりとりのために発行して、使い捨てる。
- `cage token id` で発行できる（`--issuer`、`--role`、`--repo`）。`aud` の既定値は `sts.yagihash.dev`（cage のトークンを引き換える ghmint。ghmint の audience はスキームのないホスト名）で、`--aud` で差し替えられる。issuer は cage に埋め込まず、渡す。公開リポジトリの ID は、認証なしの GitHub の API で調べる。private なリポジトリは `--repo-id` と `--owner-id` で渡す。
- クレーム名は GitHub Actions の OIDC に合わせる。
- `sub` は `cage:machine:<hex>` にする。`<hex>` は、マシンのハードウェア UUID（IOPlatformUUID）に `cage-machine:` を前に付けた文字列の SHA-256 である。UUID そのものは公開しない。`cage key show` が、このマシンの `sub` を出力する。`sub` は「どのマシンから来たか」だけを示し、何のためのトークンかは `cage_role` や `repository` などのクレームで判断する。`sub` は自己申告で、JWKS に複数のマシンの鍵が並ぶと、あるマシンがほかのマシンの UUID を書けてしまう。
- cage は通信ごとに宛先のリポジトリを判定して、リポジトリ単位のトークンを取る（REST の `/repos/{owner}/{repo}/…`、git の `github.com/{owner}/{repo}.git/…`）。
- 宛先のリポジトリを特定できない通信（GraphQL、`/user`、`/search` など）には、`proxy.yaml` の `github.repositories` の最初のリポジトリのトークンを使う。トークンは、トンネルの宛先が GitHub のホストと完全に一致するときだけ付ける。

### トークンの引き換えとキャッシュ

- ghmint の `/token` を RFC 7523 の形で呼ぶ（`grant_type=jwt-bearer`、`assertion=<ID Token>`、`scope=<owner>/<repo>:<policy>`）。答えの `expires_in` から期限を決める。
- トークンは cage のメモリの中だけに置き、ログ、エラー、端末に出さない。役割、リポジトリ、ポリシーの組ごとに 1 つ持ち、期限の 10 分前を過ぎたら取り直す。同じ組を同時に求められたら、ghmint には 1 回だけ問い合わせる。
- `cage token mint` で、ghmint で引き換えられるかを確かめられる（トークンは出さず、期限だけを出す）。実装は `internal/token`。

### JWKS

- GitHub Pages（cages リポジトリ）に、`/.well-known/openid-configuration` と `jwks.json` を静的ファイルとして置く。
- 鍵の追加や入れ替えは PR で行う（`cage jwks export --issuer <URL> --out <dir>`）。すでにある `jwks.json` には、このマシンの鍵を足すだけで、ほかの鍵を消さない。鍵を入れ替えている間も、古い鍵で署名した ID Token を検証できるようにするためである。cage が作れない鍵（ES256 の P-256 でないもの、kid が thumbprint でないもの）が入っていれば、書き出さずに止める。
- PR の前に、足した kid が `cage key show` の kid と同じかを確かめる（すり替えた `cage-se` の鍵を載せないため）。

### Secure Enclave

- CryptoKit を使う Swift の補助バイナリ（`cage-se`）が、鍵の生成、公開鍵の出力、署名を担う。Go の本体は `CGO_ENABLED=0` のまま stdio で呼ぶ。
- 鍵は `SecureEnclave.P256.Signing.PrivateKey` の `dataRepresentation`（blob）をファイルに保存する（`0600`）。
  - この方式は entitlement も Developer ID も要らない。
  - Keychain に保存する方式は、`keychain-access-groups` などの entitlement、プロビジョニングプロファイル、`.app` 化が必須になる。
- アクセス制御は `.privateKeyUsage` だけにする（Touch ID は求めない）。`AfterFirstUnlockThisDeviceOnly` を明示する。
- 再起動後、一度もログインしていない間は署名できない。これは受け入れる（`cage up` し直す運用）。
- CryptoKit の `rawRepresentation` が、そのまま ES256 の r‖s（64 バイト）になる。
- Go 側は `crypto.Signer` を境目にして、将来 Keychain 方式に移れるようにする。
- `cage-se` は SHA-256 の digest に署名する（`create` / `public-key` / `sign`）。Go の側は、返った署名を公開鍵で検証してから使う。鍵は作り直さない。
- `cage key create` で鍵を作り、`cage key show` で公開鍵の JWK（kid は RFC 7638 の thumbprint）を出力する。鍵の blob は `~/.local/share/cage/keys/id-token.blob` に置く。
- リスク: blob はコード署名に結び付かない。同じユーザーのプロセスなら、blob を読めれば署名できる（識別子の違う別のバイナリや、別の場所にコピーした blob でも署名できることを試作で確かめた）。そのため、エージェントの sandbox で blob の置き場所の読み取りを禁止する。
- sandbox の中からは、blob を読める場所に置いても署名できなかった（Secure Enclave を仲介する `com.apple.ctkd.token-client` への接続を sandbox が拒否する）。この二重の守りを保つため、sandbox の分離を弱める設定は有効にしない。
- 試作では、ad-hoc 署名だけのバイナリで鍵の生成と署名ができ、約 1 分の画面のロック中も署名できた。
- Apple は、blob をファイルに保存する使い方を「文書化されていない実装の詳細」としている。将来の OS で動かなくなる可能性がある。

## proxy

- 全 HTTPS 通信を、プロジェクトごとのローカル CA で MITM する。
- WebSocket などの Upgrade は通さない。内側のアドレスは、IANA の特殊用途の範囲、IPv4 を埋め込んだ IPv6、この Mac のアドレスとリンクのプレフィックスまで含めて判定する。
- proxy は、宛先の許可と拒否のポリシーを持たない（試作は見送った）。止めるのは、内側のアドレスへの接続と、宛先のすり替え（SNI と Host の食い違い）だけである。
- エージェントの GitHub の操作（マージ、check run と status、素の git push、cages リポジトリ）は、proxy ではなく GitHub の側（ruleset とトークンの権限）で制限する。
- developer のトークンは `contents: write` を持つので、ブランチの ruleset だけでは、リリースのタグ（`v*`）と Release を、レビューなしに作れる。タグの作成・更新・削除を制限し、エージェントの App を bypass に入れない ruleset を、どのプロジェクトにも求める。`cage project check` の `release-tags` は、それがないときも、読めないときも `warning` にとどめ、`cage up` は止めない。リリースのしかたはプロジェクトごとに違い、すでに動いているプロジェクトを急に止めないためである。
- アクセスログは JSON Lines で出力する。残すのはメタデータ（宛先、メソッド、パス、ステータス、大きさ、時間、結果）だけで、クエリ、ヘッダー、ボディは記録しない。パスは、よく知られた認証情報の形を伏せてから残す。ファイルの権限は `0600` にする。10 MB を超えたら `access.jsonl.1` に回し、古いものは 5 個まで残す。
- GitHub が役割のレート制限（二次的な制限も含む）を使い切ったと答えたら、proxy は `up.log` に WARN を出す。役割、resource、いつまで続くかを書き、同じ制限はリセットまで 1 回だけにする。エージェントには 403 か 429 しか見えず、ユーザーにはタスクが遅いだけに見えるからである。
- GitHub: `api.github.com` には `Authorization` ヘッダーで、`github.com` の git には Basic 認証（`x-access-token`）で差し込む。エージェントには `GH_TOKEN=dummy` などのダミーを渡す。差し込んだトークンを取り消す `/installation/token` と、送ったヘッダーを返しうる TRACE は、GitHub に送らず 403 で断る（トークンは、同じ役割の全エージェントで共有する）。
- 役割は、proxy が受け付けたポートで区別する（`proxy.yaml` の `roles`）。役割のない `listen` のポートの通信には、トークンを差し込まない。区別はポートだけで、接続してきた相手は確かめない。この Mac の loopback に接続できるほかのユーザーやコンテナは、その役割のトークンを使えるので、信頼できるものだけを動かす。

### ポリシーの層

cage の中で評価するポリシーには、gate、dispatch（A）、監視（D）がある（proxy の宛先のポリシーは見送った）。

1. **cage 本体に組み込む決まり**（設定で外せない）
   - proxy は、内側のアドレスに接続しない（`allow_internal` に明示したものを除く）。
   - `.github/**`、CODEOWNERS、一番上の `CLAUDE.md`、`.claude/**`、`.tagpr` を変える PR には、ユーザーの approve を必須にする（gate）。`cage.yaml` の `gate.user_review: guards` では、ghmint のポリシー（`.github/ghmint/**`）、CI の workflow（`gate.ci_workflow`）、`.tagpr` だけにする（下の「gate とマージ」）。
   - マージ、check run と status の書き込み、素の git push、cages リポジトリへのアクセスは、本体ではなく GitHub の側で制限する。
2. **`<project>/policy/*.rego`**（プロジェクトごとの設定）

1 で拒否したものは、2 で許可しても通らない。

## 閉じ込め

- エージェントは Claude Code を headless（`claude -p --output-format stream-json`）で子プロセスとして起動する。sandbox を有効にする。
- 通信は全部 cage の proxy を通す（`sandbox.network.httpProxyPort`）。Claude Code 本体の通信も、起動時の `HTTPS_PROXY` と `NODE_EXTRA_CA_CERTS` で proxy を通す。cage は、そのための settings.json を生成し、決めた環境変数だけで Claude Code を起動する（`cage agent run`）。
- エージェントには、ユーザーの環境を引き継がせない。
  - エージェントの settings には `autoCompactWindow` を書く（`cage.yaml` の `developer.compact_window` と `reviewer.compact_window`。既定は 150000、下限は 100000）。書かないと、1M の文脈のモデルでは約 367k まで要約されず、起こすたびに resume する developer のセッションはそこまで育ち、毎回の呼び出しがそれを全部読む。
  - `cage.yaml` の `developer.effort`・`reviewer.effort`・`planner.effort` は、`claude --effort` に渡す（`low`、`medium`、`high`、`xhigh`、`max`）。書かなければ渡さず、Claude Code のモデルごとの既定に任せる。
  - reviewer のプロンプトキャッシュは 5 分だけ持たせる（`CLAUDE_CODE_PROMPT_CACHE_TTL=5m`）。Claude Code の既定は、サブスクリプションでは 1 時間で、書き込みの値段が入力の 2 倍になる（5 分なら 1.25 倍）。レビューは resume しない 1 つのセッションで、呼び出しの間が 5 分を超えることはほとんどないので、1 時間の分は元が取れない。developer はテストを待ち、CI のあとに resume されるので、既定のままにする。
- 読み取りは、`/` 全体を禁止し（`sandbox.filesystem.denyRead: ["/"]`）、システムのディレクトリ、worktree、エージェント用のディレクトリ、CA の証明書、一時ディレクトリだけを許可する。Homebrew は、入れたプログラムと設定（`/opt/homebrew/etc`。プログラムが読むため）を読ませ、サービスのデータ（`/opt/homebrew/var`）は読ませない。`/dev` はサンドボックスの中のコマンドにだけ開き、サンドボックスの外で動く Read ツールには開かない（ユーザーの端末がある）。ほかに読ませたい場所（ディレクトリかファイル）は、`cage.yaml` の `allow_read` に書く。`cage.yaml` の `go_mod_cache` に Go のモジュールキャッシュを書くと、そこを読み取りだけで許し、`GOPROXY` をその `cache/download`、次に既定の proxy にする。書き込み先（`GOMODCACHE`）はタスクごとのままで、使うモジュールはそこへ展開する。キャッシュにあるモジュールの版の一覧もキャッシュが答えるので、`go get -u` はキャッシュより新しい版を見つけない。`GOPRIVATE` と `GONOPROXY` に合うモジュールは `GOPROXY` を通らない。ユーザーが mise で入れた arbitre（と、前の名前の jactionlint）は、いつも読ませ、PATH にも置く。
  - エージェントのコマンドに渡す環境変数は、`cage.yaml` の `env`（プロジェクト全体）と `developer.env`・`reviewer.env`（役割ごと）で足せる。planner には渡さない。値は文字列で直接書き、cage が設定する名前と sandbox を外しうる名前は断る。
  - Claude Code は `--settings <cage が生成したもの> --setting-sources "" --strict-mcp-config` で起動する。ユーザーとプロジェクトの設定、hooks、ユーザーの CLAUDE.md、claude.ai のコネクターは読み込ませない。developer と reviewer には、対象リポジトリの一番上の `CLAUDE.md` と `.claude/rules/**/*.md` を、cage が既定のブランチ（土台の clone に fetch したもの）から読んで、`--append-system-prompt-file` で渡す。PR の head からは読まない。これらは gate の本体に組み込む大事な場所である。skill は、cage が起動のたびに作る読み取り専用の plugin（`--plugin-dir`）で渡す。developer には cage の `pr` skill（ラベルの付け方）が既定で付き、プロジェクトの `skills/<役割>/<名前>/` で足したり、同じ名前で置き換えたりできる。
  - git は `GIT_CONFIG_GLOBAL=<エージェント用>` と `GIT_CONFIG_NOSYSTEM=1` で、cage が用意した設定だけを使わせる。エージェント用の git の設定には、`pushInsteadOf`（push を `git-remote-cage` に回す）、`core.hooksPath`（`reference-transaction` hook）、`push.default = current` を入れる。sandbox が `.git/config` への書き込みを止めるので、上流のブランチは設定せず、ブランチは同じ名前で push する。`git-remote-cage` は、エージェント用の `bin/` に cage を指すリンクとして置き、`PATH` の先頭にする（cage を入れたディレクトリは開かない）。
  - Read と Edit は sandbox の対象外なので、`permissions.deny` でも同じ場所を禁止する。
- 書き込みは、担当の worktree と、エージェント用のディレクトリ（キャッシュなど）だけに許可する。エージェントは worktree そのものをシンボリックリンクに置き換えられるので、設定の `worktree` は、その場所にあるリンクをたどらずに読む（上のディレクトリのリンクはたどる）。リンクになった worktree では起動せず、planner の clone を作り直すときはリンクだけを消す。
- タスクの作業場所は、土台の clone から `git clone --shared` で作る。`.git` は作業場所の中にあり、土台の objects は読むだけで共有する。`git worktree` は使わない（common dir への書き込みを許すと、土台の `.git/config` を書かれ、sandbox の外の git で任意のコマンドが動くため）。土台では objects を消さない。タスクの名前、作業場所、ブランチは cage が決め、エージェントはブランチを選ばない。
- cage が sandbox の外で作業場所に git を実行するのは、なるべく避ける。要るときは、設定や属性から任意のコマンドが動かないようにして呼ぶ。
- 実行時のデータは、エージェントに見せない場所（`ca/`、`logs/`、`state/`、鍵）と、エージェントが使う場所（`agent/`: git の設定と hooks、mise のツールチェーン、Go などのキャッシュ）に分ける。
- ツールチェーンは `cages/<project>/mise.toml` で決め、`MISE_DATA_DIR` をエージェント用のディレクトリに向けて入れる。cage が sandbox の外で読むのは、この設定だけにする。
- ユーザーの環境にならって渡すもの: commit の前に gitleaks で秘密情報を検査する hook、秘密情報を含みうるファイルを無視する設定。gitleaks の hook は cage が書くもので、ユーザーの hook と違い、gitleaks がないときも commit を止める。
- ユーザーの skills は渡さない。エージェント向けに作り直した skills を、`cages/<project>/` か、全プロジェクト共通の `_shared/` に置く。
- ユーザーの permissions の拒否（`npx` などのパッケージマネージャー）は持ち込まない。sandbox で制御する。
- エージェントは、ユーザーの Mac を取り切らないよう、macOS の `taskpolicy` の QoS の上限の下で動く。上限は、エージェントが起動するもの（ビルド、テスト、git）にも引き継がれる。既定は `utility` で、`cage.yaml` の役ごとの `resources`（`qos: utility|background|maintenance|off`、`io: throttle`）で変えられる。上限は引き継がれる既定で、子が自分で付け直せば `utility` に戻せる。launchd を通して動くものには効かない。

## コミット

- コミットは Verified を必須にする。GitHub App は署名鍵を登録できないので、API でコミットを作り直して、GitHub に署名させる。
- git の remote helper（`git-remote-cage`）を作り、`url."cage::https://github.com/".pushInsteadOf` で push だけを差し替える。fetch は通常の HTTPS のまま。
  - エージェントは普段どおり `git push` する（新しいブランチ、追加の push、force push、stacked PR を試作で確かめた）。
  - remote helper は、REST の Git Data API（blob、tree、commit）で、作者を指定せずにコミットを作り直す。作者を指定すると署名されない。
  - 作り直した tree の SHA が、手元の tree の SHA と一致することを確かめる。
  - UTF-8 のテキストのファイルは、blob を 1 つずつ作らず、中身を tree の要求に入れて送る。レート制限で断られたら、GitHub が言うだけ待って送り直す。
  - 作り直したコミットを fetch して、手元のブランチを付け替える。
  - git が push のあとに古い SHA で更新する追跡ブランチは、cage が用意する `reference-transaction` hook で向け直す。
  - 古い SHA と作り直した SHA の対応を `git rev-parse --git-common-dir` の下に残し、stacked PR の子を push するときに親を作り直さない。
  - 通常の `git-receive-pack` で push した、Verified でないコミットは、全部のブランチの署名つきコミットの必須（ruleset）で GitHub が拒否する。
  - 扱えるのは、ブランチの push（新しいブランチ、追加、force push（`--force-with-lease` は、更新の直前に GitHub の ref が期待どおりかを確かめ、違えば `stale info` で断る）、stacked PR）、ブランチの削除、マージコミット（1 つ目の親の tree を土台に作り直し、親は全部、作り直した SHA に置き換える）である。タグ、根のコミット、サブモジュール、UTF-8 でないパスは扱わず、push を失敗させる。
  - remote helper はトークンを持たない。GitHub の API への通信は、cage の proxy が役割のトークンを差し込む。proxy の外で使うときは `GH_TOKEN` を使う。

## gate とマージ

gate と reviewer は、Phase 5 より先に作る。

- main の ruleset:
  - 必須の check は `cage/gate` で、出してよい App は `yagihash-cage-gate` だけにする。
  - 承認の数の要件は 0 にする。
  - bypass は、admin の PR からのマージ（ユーザーの名義で大事な場所を変える PR を、+1 を使わずに通すため）と、gh-infra の App に限る。
- gate は、ユーザーの Mac の上で `cage gate` として動かし続け、開いている PR を決まった間隔で見る。一覧を読んだあとにマージされた PR は、判定せず、マージされた head の check をそのままにする（それより前に離れたコミットの pass は、いつもどおり取り消す）。GitHub は CI の実行を開いている PR にしか結び付けないので、判定すると、通っていた check を待ちに戻してしまうからである。
- reviewer のエージェントは、gate とは別のプロセスの `cage review` が起動する。draft でない PR で、reviewer の App のレビューがない最新のコミットを見つけたら、sandbox の中で起動する（同時に動かす数は `review.yaml` で決め、既定は 1 体。PR ごとの作業場所で動く）。gate は LLM を起動しない。レビューの間に PR の head か base が動いたら、元に戻っていても（force push の回数と base の変更の回数を timeline で数える）、判定を投稿しない。reviewer が GitHub で読んだ差分が、その head と base のものとは限らないからである。差分は、`gh pr diff` ではなく、head のコミットを名指しした比較で読ませる。draft の PR は作業中とみなし、reviewer も gate も扱わない。tagpr のリリース PR には、reviewer を起動しない。reviewer が同じ head でレビューを出さずに決まった回数終わったら（レビューを出した回は数えない）、`cage review` はその head をあきらめたことを、状態 DB のレビューのキューの、その PR の行に記録する。レビューはタスクではなく、PR ごとの作業場所もこの行に属する。ユーザーが `cage task retry`（タスクのない PR なら `cage review retry`）で記録を消すか、新しい push が来るまで、その head には起動しない。dispatcher は、それをユーザーの番とし、developer のタスクを `review_stuck` にする。reviewer は、最新のコミットに Approve か Request changes のレビューを出す。大事な場所の変更なら、自分の Approve のあとで、ユーザーにレビューを依頼する。人に見てほしいときも依頼する。ユーザーの Request changes が古いコミットに残ったまま reviewer が head を Approve したときも、依頼し直す。
  - reviewer は、自分が判定（Approve か Request changes）を出した head を、ふつうは二度と読まない。ただし、reviewer の最新の判定がその head の Request changes で、そのあと developer がその PR に、本文の先頭が `<!-- cage:rereview -->` のコメント（PR のコメントか、developer のレビューの本文。行コメントへの返信は timeline に出ないので読まない）を書いたら、`cage review` は同じ head でもう一度 reviewer を起動し、そのコメントを「developer の答え」としてプロンプトに渡す。コードを変えずに変更依頼に答えるためで、空のコミットを push して読み直させると CI が全部回り直るので、そうさせない。数えるのは developer の App のログイン（`<slug>[bot]`。reviewer やユーザーと同じく、ログインを大文字小文字を区別せずに比べる）のコメントだけで、ほかの誰が印を書いても数えない。Approve のあとの印は読まない（読み直す指摘が残っておらず、gate はその head を通す）。dispatcher も、その head が developer の ready で終えた head なら、developer の番ではなく reviewer の番とする。developer は返信を最後に書き、PR を ready のままにして ready で終わる。`cage review` は developer が終わるのを待たずに読み直すので、dispatcher が reviewer の番を見る前に次の変更依頼が来ることがある。そのため、読み直しで出た変更依頼は、head が同じでも新しい出来事とみなす（起こしたときの記録にそのレビューの ID を含め、「起こしたのに head が動かなかった」で止めない。`wait` の取り消しも同じ）。
  - 次のレビューに渡す「前回の指摘」は、GitHub の行コメントからではなく、cage が `log_dir` に残した reviewer の出力から取る（投稿されたレビューの本文と一致するもの）。GitHub の行コメントは、PR に書ける者が消したり書き換えたりできるからである。一致する記録がなければ、GitHub にあるものを渡し、欠けているかもしれないことを伝えて、PR の全体をもう一度読ませる。ユーザー以外が dismiss した変更依頼も、前回の判定として渡す。ほかの者が書いた文は、囲みの要素を閉じられないようにして渡す。タスクの文は引数ではなく標準入力で渡し、developer の答えの長さには上限を置く（古いものから省く）。引数の上限を超えて reviewer が起動できなくなるのを防ぐためである。
  - 前回の判定のあとに、ブランチが base を取り込んだか作り直されていたら（GitHub の比較で、merge base が違うか分からない）、2 つのコミットの差分は見せない。base の変更を head が落としていても、その差分には出ないからである。代わりに cage が、base に対する PR の変更を前回と今とでファイルごとに比べ、違うファイル（バイナリのように比べられないものを含む）だけを、変更の全体を読むものとして reviewer に渡す。落とした base の変更は、PR 自身の変更として現れるので、ここに入る。比べられないとき（変更が 300 ファイル以上、違うファイルが 100 を超える、コミットが読めない、diff が GitHub のファイルの一覧と合わない）は、PR の全体をもう一度読ませる。
  - 安全装置: reviewer が続けて決まった回数（3 回）変更依頼したら、`cage review` は reviewer を起動せず、PR をユーザーに渡す（本文の先頭が `<!-- cage:ask-user -->` のコメントとユーザーへのレビュー依頼）。数えるのは、reviewer の最後の Approve かユーザーの最後の発言より後の変更依頼で、変更依頼した head ごとに 1 回と、developer の印で同じ head を読み直して再び変更依頼した回数である。同じ head の読み直しもここで数えるので、1 つの head の読み直しは既定で 2 回までになり、別の上限は置かない。数は状態 DB に持たず、毎回 PR の timeline から数える。base の変更より前の変更依頼と、ユーザー以外が dismiss した変更依頼は、それぞれ 1 回と数える（どちらも developer のトークンでできるので、数を戻させない）。読み直しでも reviewer がレビューを出さずに決まった回数終われば、ふつうの head と同じくあきらめ、タスクは `review_stuck` になる。
- gate は、条件を満たすまで check を通さない（`in_progress` にしておく）。通すときは、待たせていた run を `cancelled` で閉じて、`success` の run を新しく出す。待たせていた run を `success` に書き換えるだけでは、オートマージが動かなかった。D が停止したら、開いている PR の check を failure に戻す。
- 判定の条件（すべて最新のコミットについて）:
  - base が default branch であること（stacked PR の子 PR が、判定されないまま親のブランチにマージされるのを防ぐ。通ったあとで base を付け替えて、判定していない差分を main に入れることも防ぐ。GitHub の stacked PR は、このため今は使わない）。
  - gate が見た base の変更の回数が、GitHub の timeline にある回数より多くないこと。多いときは、どの Approve が最後の変更より前のものかを決められないので、判定しない。
  - CI の `ci-ok` が通っていること。`ci-ok` は、その PR の `pull_request` イベントで動いた CI ワークフロー（`.github/workflows/ci.yml`、または `gate.ci_workflow`）の実行のジョブであるものだけを数える。名前と App（`github-actions`）だけでは、`checks: write` を持つ別のワークフローの実行が API で作った check run や、別のワークフローの同名のジョブと区別できない。このために gate のトークンは `actions: read` を持つ。
    - 実行は、それが作られたときの base へのマージを試したものだが、そのあと base が変わっても数える。base の変更だけでは CI は動かず、数えないと、stacked PR の上の PR が、base を取り込んで push するまで止まるからである。新しい base と組み合わせた結果は試されていないことがあるが、base が先へ進んだ PR と同じく、マージ後の CI で見つける。Approve は、base が変わると取り直しになる。CI の `pull_request` の `types` に `edited` は足さない。タイトルや本文の編集でも実行ができ、GitHub のマージの画面で、コミットを試した実行を隠すからである。
    - 同じブランチの別の PR のイベントで動いたかもしれない実行も数える。GitHub の実行の一覧は、どの PR のイベントで動いたかを示さず、数えないと、PR を閉じて同じブランチで開き直したときに、push するまで止まるからである。
  - reviewer の App のレビューが Approve であること。
  - 大事な場所を変えている、または reviewer の App がユーザーにレビューを依頼したなら、ユーザーの Approve があること。
  - 別のリポジトリ（fork）からの PR は、何を変えていても、どちらのモードでもユーザーの Approve が要る。誰でも開けるので、プロジェクトのロールの下で書かれたものではない。reviewer も、ユーザーがその head を GitHub で Approve する（またはユーザー自身が開いた PR である）まで起動しない。レビューは head の中身（ビルドやテスト）を動かすため。
  - PR 本文の `Depends-On: #N` に書いた PR がすべてマージ済みであること。
  - プロジェクトのポリシーが上限（`max_code_lines`）を決めているなら、コードの変更（`not_code` に当たらないファイルの追加と削除の行数の合計）がそれを超えていないこと。理由に、行数と上限を書く。
  - cage のタスクのブランチ（`cage/<名前>/<番号>`、前の形の `cage/<名前>`）の PR なら、タスクが着手中（`running`、`pr_open`、`review_stuck`）で、developer が ready で終えたときにその PR について記録した head（状態 DB の ready の head）が、PR の head と同じであること。1 つのタスクは、積み重ねた PR をいくつも持てる。gate は状態 DB のタスクを読むだけで、読めないときは通さない。gate が書くのは、自分の表（PR ごとの head と +1 の記録）だけである。
- tagpr のリリース PR（リポジトリの `tagpr-from-*` ブランチの PR。作者は見ない）は、reviewer が見ない。gate は、reviewer の承認も、大事な場所のユーザーの承認も、コードの行数の上限も求めない。代わりに、変えたファイルによらず、`gate.user_review` が `all` でも `guards` でも、ユーザーの GitHub の Approve を head について求める。+1 はその代わりにならない。設定は要らない。`cage.yaml` に残った `gate.tagpr_app` は受け付けて、無視する。
- gate が Rego に渡す入力のうち、変更したファイルは 2 つある。`files` は、パスの一覧である（名前の変更は両方のパス）。`changes` は、ファイルごとの `path`、`previous_path`（名前の変更だけ）、`status`、`additions`、`deletions` である。GitHub の PR のファイルの一覧（3000 件まで）を読む。それより多い PR は、gate が判定しない。
- 大事な場所は、gate が変更したファイルの一覧から決まった規則（Rego）で判定する。本体に組み込む決まりは `.github/**`、CODEOWNERS（`docs/CODEOWNERS` も）、一番上の `CLAUDE.md`、`.claude/**`、`.tagpr`（tagpr が自分のトークンで実行するコマンドを書ける）。`.github` と `.claude` は、その名前そのもの（シンボリックリンクや submodule として 1 エントリになったもの。GitHub はその名前だけを変更として返し、`/**` には一致しない）も含む。プロジェクトの設定（`policy/gate.rego` の `key_paths`）で足す。どの場所も、大文字と小文字を区別せずに当てる。macOS のファイルシステムは区別しないので、ユーザーの Mac では `claude.md` が `CLAUDE.md` になるからである。ユーザーの承認を外す側（`not_code`、`key_paths_existing` の追加したファイル）は、書いたとおりの名前にだけ当てる。
  - `cage.yaml` の `gate.user_review: guards` では、本体に組み込む大事な場所を、エージェントのトークンができることを決める ghmint のポリシー（`.github/ghmint/**`）と、マージを止める CI の workflow（`gate.ci_workflow`。既定は `.github/workflows/ci.yml`）、tagpr のトークンでコマンドを実行させられる `.tagpr`、1 エントリとしての `.github` だけにする。プロジェクトの `key_paths` は残る。ほかの `.github/`（auto-merge や tagpr の workflow）、`CLAUDE.md`、`.claude/` は、reviewer の承認だけで入る。トークンは ghmint のポリシーが許す先にしか届かないからである。reviewer は自分で Approve か Request changes を決め、ユーザーにレビューを頼むのは、それらの場所だけにする。tagpr のリリース PR は、どちらでもユーザーの承認が要る（上）。
  - 「既存のファイルへの変更だけが要る」場所は、プロジェクトの設定の `key_paths_existing` で足す。PR が追加したファイル（`changes` の `status` が `added`）は、ユーザーの承認を要らない。変更、削除、名前の変更（両方のパス）は要る。
- GitHub を読み書きするコードは、境目で 2 つに分ける。gate の判定と check run が依存するもの（HTTP クライアント本体、gate の入力を作る読み取り、`cage/gate` の書き込み）は `internal/gate` に置く。dispatcher と `cage review` だけが使う読み取りと書き込み（CI の失敗、conflict、レビューのコメント、PR の状態など）は `internal/github` に置き、gate のクライアントの上に作る。`internal/gate` は `internal/github` を import しない（`internal/archtest` が確かめる）。後者を変えても、gate の判定は変わらない。
- ユーザーは、PR の説明に +1 を付けて、その head を承認できる。+1 は、gate がそれより前の見回りで見ていた head に結び付き、新しい head が push されるまで効く。ユーザーの名義の PR（operator が立てたものも）が大事な場所を変えるときも、+1 で通る。+1 のある PR では、止める信号を見ない。reviewer の承認と CI は、+1 があっても要る。gate は、+1 の記録を状態 DB の gate の表に置き、それが書けないときは、どの PR も判定しない。admin の bypass でのマージも、これまでどおりできる。
- ユーザーは、`cage.yaml` の `operator: {approve: true}` で、タスクの PR のレビューをオペレーターに任せられる。オペレーターは、プロジェクトのディレクトリで `cage pr approve`（`cage pr request-changes`）を使い、ユーザーの gh で、読んだ head のコミットを名指ししてレビューを出す。コマンドは、設定がないとき、gh のログインが `github.user` でないとき、PR が開いていないとき、そのリポジトリの `cage/*` のブランチでないとき、developer の App が開いたものでないとき、head が読んだコミットでないとき、base が変わったことがあるのに `--base`（差分を読んだときの base）がないか、今の base と違うときに断る。マージも +1 もしない。gate から見ると、それはユーザーの Approve である。
- ユーザーは、`cage.yaml` の `gate.stops` に、止める信号を出すローカルのコマンドを書ける。gate は、main が動いたとき、または決まった間隔で、main の checkout でそれを sandbox の外で回し、失敗している間（結果がまだないときも）、どの PR も通さない。main のコードの多くはエージェントが書いたものなので、ユーザーの環境は引き継がせず、`PATH`、`HOME`、ロケール、`TMPDIR`、`XDG_*_HOME` など決めた変数と、`CAGE_MAIN_SHA`、`CAGE_REPOSITORY` だけを渡す。結果は状態 DB の gate の表に置き、`cage task list` にも出す。
- マージは GitHub の auto-merge に任せる。auto-merge の有効化は、守りの面では意味を持たないので、cage の外で行う（GitHub Actions のワークフローと既存の ghmint）。cage の 3 つの App は、マージに関わらない。ただし、auto-merge を付けても安全なのは、必須の check がある default branch に入る PR だけである。stacked PR の上の PR は、下の PR のブランチに入り、そこには必須の check がない。auto-merge が付いているとすぐにマージされるので、ワークフローは base が default branch の PR にだけ auto-merge を付け、ほかの base の PR では外す。tagpr のリリース PR（リポジトリの `tagpr-from-*` ブランチ）には付けず、push されるたびに外す。リリースを出すかはユーザーが決め、ユーザーがマージする。上の PR には、下の PR がマージされて base が default branch に付け替わったとき（`edited`）に付ける。
- マージの方式は merge commit にする。依存関係のある作業は、原則として stacked PR で進める。ただし PR は base だけを積み、GitHub の stacked PR（`gh stack`）ではつながない。

## 自律ループ

- **タスク**: GitHub の issue は使わず、cage のローカルなデータベース（`state/` の下）で管理する。SQLite に置き、エージェントは cage が渡す MCP サーバーで読み書きする。タスクの番号と名前と状態はこのデータベースが持ち、ユーザーは `cage task` で読み書きする（MCP サーバーはまだない）。タスクには全体で 1 つの順番と依存関係がある。GitHub App を issue の assignee にできないことを、実機で確かめた。
  - タスクを作れるのは、ユーザーと planner / auditor だけ。GitHub の issue からは着手しない。
  - エージェントはデータベースに直接触れず、cage が用意する口を通して読み書きする。
- **A（dispatch）**: 着手できる状態のタスクから、dev を起動する。
  - タスクの依存関係と `Depends-On` を見て、着手の順番を決める。
  - コンフリクトした PR や、親 PR がマージされた子 PR があれば、dev をもう一度起動する。
  - 同時に動く developer の数に上限を設ける（設定、既定は 2。レビュー待ちとユーザー待ちは数えない）。1 日に着手するタスクの数の上限は設けない（できるだけ速く進めるため）。1 日に作るタスクの数の上限は、planner と auditor ができてから決める。上限に達したら TUI に表示する。
  - `cage dispatch` が、状態 DB を読んで回るループとして動かす。待っているタスクは `Startable` の順に、`cage agent run --task` で背景に起動し、developer が終わったら、その session id をタスクに記録する（のちに起こすとき、`--resume` で続ける）。着手したタスクは、見回りのたびに、タスクのブランチと、その開いている PR（積んだものも全部）を 1 回ずつ読み、PR ごとに誰の番か（developer、CI、reviewer、ユーザー、マージ、終わり）を決めてまとめる。どれかが developer の番なら developer の番、そうでなくどれかで `cage review` があきらめていれば `review_stuck` である。下の PR がマージされて base がそのブランチに残った PR も、developer の番にする。ほかの者の番として並べたもの以外は、すべて developer の番である。ほかの者の番は、developer が ready で終えた head（PR ごとにタスクに記録する）の上でだけ成り立つ。developer が ready で終えたと見るのは、開いている PR がすべて ready for review のときだけである。developer は push したら CI を待たずに ci で終わり、dispatcher はそのときの開いている PR の head を「CI を待つ head」として記録する。その head では、draft かどうかより先に CI の結果で番を決める。結果がなければ CI の番で、ci で終えてから決まった時間（10 分）を過ぎても結果がなければ developer の番にする。ただし、その head の CI の workflow（cage.yaml の `gate.ci_workflow`。既定は `.github/workflows/ci.yml`。gate と同じ glob として合わせる。CI 以外にも合う広い glob なら、その run でも待つ）の run が終わっていない（runner の空き待ちで queued、または動いている）あいだは、より長い時間（2 時間）まで CI の番のままにする。ready で終えた head にも同じ 2 つの時間を当てる（CI が走らない head で止まったままにしない）。こちらは、結果がないのを見回りが初めて見てから数える（あとで CI を走らせ直すことがあるため）。この起こしは回数に数えるので、続けば設計の相談待ちになり、ユーザーに伝わる。落ちていれば developer の番、通っていれば developer を起こす（stack ではすべての CI を待ってから 1 回）。通ったことで起こすのは起こした回数に数えず、同じ head の決まりはどれにも当てない。CI を待つタスクは、developer が動いていなくても数に入れ、起こすときはその枠を使う。developer の番なら、1 つのゴール（PR を ready for review にするか、ユーザーへの問いで終わる）と、読んだ事実を渡して起こす。developer は、構造化出力で終わり方を返す。起こした回数は、タスクごとに数え、dispatcher が戻さない。戻るのは、設計の相談待ちに答えてタスクを組み直したときだけである。上限の回数まで起こしても developer の番のとき、また、developer が動いた起こしのあとタスクのブランチの head がどれも動かず、まだ developer の番のときは、起こすのをやめ、タスクを設計の相談待ちにする。ほかの者の番のあいだは、最後に起こした head だけを忘れる。設計の相談待ちには、タスクを組み直して答える（`cage task revise` で書き直す、`cage task cancel` で取り消す、`cage task add --depends-on` で分ける）。書き直したタスクは、待ちの列の元の場所に戻り、着手すると、記録された session を、書き直されたことを伝えて resume する。起こしたときは、タスク、誰の番かの理由、PR の番号、head、続ける session（なければ新しい session）をログ（Info）に書く。
  - 見回りの最初に、着手したタスク（`running`、`pr_open`、`review_stuck`）の状態を GitHub に合わせる。開いている PR がなくなったタスクは、終わりを 1 つの規則で決める（`cage agent clean` も同じ規則を使う）。developer が最後に ready で終えた PR がすべてマージされていれば `merged`、1 つでもマージされずに閉じていれば `closed` にする。default branch でないブランチへのマージは、必須のチェックを通っていないことがあるので、それだけでは `merged` にしない。マージ先のブランチの PR がそのあと default branch に入ったか、マージのコミットが default branch にあれば `merged`、マージ先の PR がまだ開いていれば開いている扱い、どちらでもなければ `closed` にする。ready の記録がなければ、ブランチごとに最後の PR で同じように決める。終えたタスクの作業場所と生成物は、`cage agent clean` と同じコードで消す。これで、そのタスクに依存するタスクが同じ見回りで着手できる。開いている PR があって developer が動いていない `running` のタスクは、`pr_open` にする。developer が動いているタスクには触らない。GitHub の読み取りが失敗したタスクはそのままにして、ログに書き、ほかのタスクへ進む。読んでいる間にブランチや PR が動いたタスク（たいていはマージとブランチの削除）も、半端な状態で判断せずにそのままにするが、警告にはせず、間隔を待たずに 5 秒後に読み直す。同じタスクが次の見回りでも動いていたら、警告にして、いつもの間隔に戻す。`--dry-run` は、動かすはずのものをログに書くだけで、何も書かない。
  - 状態 DB の timers の表は、dispatcher が決まった時刻にすることを持つ（種類、対象のタスク、時刻、繰り返しの間隔、起きた回数、何についてかの `ref`）。見回りのたびに、タスクを読む前に、時刻が来た timer を処理する。繰り返す timer は now より後の次の時刻へ進め、繰り返さないものは消す。`cage up` が止まっていた間に過ぎた分は、まとめて 1 回だけ起きる。`Run` の待ち時間は、次の timer が interval より早ければそこまでに縮める。最初の使い道は `review_stuck` の再試行で、タスクが `review_stuck` になると 30 分、1、2、4 時間の間（上限 4 回）で `cage task retry` と同じ処理を自動で行う。上限のあとは利用者を待つ。新しい push（`ref` の head が変わる）、利用者の retry、タスクの終わりで数え直すか消える。`cage task show` が次の timer を出す。前の cage が残した、進み具合の報告（今はない）の timer（種類 `report`）は、時刻が来たら消す。
  - developer は `wait`（待つ理由と、`wake_at` か `wait_minutes`。5 分から 7 日の範囲に収める）で終われる。外の release や他リポジトリの変更のように、タスクの外を待つ仕事のためで、`wake` の timer（`ref` に終わりの head と理由を JSON で持つ）を置く。CI 待ちと違い、待っている間は `developers` の枠を占めない（数日待つタスクが他を止めないように）。時刻が来たら理由を添えて起こす（枠が空いていること。developer 自身が頼んだ起こしなので `MaxWakes` に数えない）。その前に、タスクのブランチへの push、または待ち始めになかった利用者かレビュアーの変更依頼があれば、待ちを取り消して今起こす。待ち始めにあった変更依頼は、developer が終わったときに読み、レビューの ID で `ref` に置く（`cage up` が止まっている間に来た依頼も新しいとわかり、いくつかのうち 1 つが消えただけでは起こさない）。CI の失敗と競合では取り消さない（待つ理由が CI に要るものかもしれない）。設計の質問（`AskDesign`）、merged、closed、cancelled で timer は消える。裏のタスクを残したまま `wait` で終わった run を `cage up` の停止が止めたときは、待つ相手が run と一緒に消えたかもしれないので、timer を置かず、cage が止めた run と同じに扱って次の起動ですぐ起こす（数えない）。見分けは stream のイベントでし、待つ理由の文は読まない。
  - 追加の枠: operator は `cage task extra NAME` で、タスクを 1 つだけ、developer の数の設定（`developer.parallel`。0 でも）を超えて動かせる。急ぐタスクのために設定を変えて戻す手間と、戻し忘れをなくすためである。operator は原則として、タスクの内容を添えてユーザーの了承を得たとき、またはユーザーがそのタスクをこの枠で動かすよう明示的に指示したときだけ使う（cage は確かめない。skill の決まりである）。枠はタスクが終わる（merged、closed、cancelled）か `--off` で外すまでそのタスクのもので、着手も、そのあとの起こしも、ふつうの枠を待たない。そのタスクは設定の数に数えない。同時に動く developer は「設定 + 1」までで、外したタスクの developer がまだ動いているなどで設定より多く動いている間は、追加の枠も待つ。依存するタスクが merged でないものは置けない。利用枠で止めている間は、追加の枠も起こさない。timers の表に、時刻のない行（種類 `extra`、タスクなし、`ref` にタスクの名前）として置く。種類とタスクの組は 1 行なので、枠は 1 つに決まり、タスクの timer を消す処理（設計の質問、retry）でも消えない。
  - 追加の枠のモデル: `cage task extra NAME --model MODEL` で、そのタスクの developer を `developer.model` と別のモデルで動かせる。難しいタスク 1 つのために設定を変えると、ほかのタスクの developer のモデルも変わるためである。`MODEL` は `claude --model` にそのまま渡す。cage はモデル名の一覧を持たず、照合しない（空の値、`-` で始まる値、空白や制御文字を含む値だけを断る。claude の別のオプションとして読まれないようにするため）。効くのは、タスクが枠を持っている間に始まる run のすべて（着手、起こし、再開、セッションが消えたときの新しいセッション）で、いま動いている run は変えない。モデルは run を始める直前に状態 DB から読み、`cage agent run --model` で agent.yaml の `model` と差し替える。枠を持つタスクにもう一度打つと、最後のコマンドの内容になる（`--model` がなければ `developer.model` に戻る）。タスクが終わるか `--off` で枠を外しても戻る。`developer.model` がないときは、再開に `--model default` を渡す。`--model` なしで再開したセッションは、最後に動いたモデルのまま続くためである。そのモデルだけの利用枠を使い切ったと claude が言うと、そのタスクの developer だけを止める（「利用枠」の「モデルだけの枠」）。effort は `developer.effort` のままである。timers の表に、枠と同じ形のもう 1 行（種類 `extra_model`、`ref` は「タスクの名前 モデル」）として、枠と同じトランザクションで書き、消す。`ref` にタスクの名前も入れるのは、この行を知らない古い cage が枠だけを移しても、前のタスクのモデルを次のタスクに使わないためである。
  - 次に起こすときの一言: 着手したタスクの本文は書き直せない（`cage task revise` は着手を待つタスクと設計の相談待ちのタスクだけ）。本文の間違いに着手のあとで気付いたとき、operator は `cage task note NAME` で一言を残せる。dispatcher は、次にその developer を起こすメッセージの最後にそれを入れ、developer が起動したら消す。起こす直前に DB から取り出すので、見回りの途中で書き換えた一言も新しいほうが渡り、取り出したあとの `--drop` は「一言はない」と断られ、起動の間に書いた一言は次の起こしまで残る。起動しなければ戻す（タスクのロックを取ったあと、claude が何も出さずに終わった回も含む）。渡すのは 1 回だけで、タスクの本文は変えない。あとで session が失われて新しい session で続けるとき、その developer が読むのは本文だけである。残せるのは `running`、`pr_open`、`review_stuck` のタスクで、1 つのタスクに 1 つ（もう一度残すと置き換わる）。**一言だけのために developer を起こさない**。CI、レビュー、マージなどほかの者の番と、developer が頼んだ待ちのあいだは待ち、起こしのないままマージされれば渡されずに終わる。マージを止めたいときは変更依頼を使う。一言は新しい出来事ではないので、起こす回数の上限、push なしに終わったかの判定、developer の枠は変わらない。渡していない一言は `cage task show` に出す。planner にも見せる（planner は本文をここで読むので、一言が正した間違いの上に計画しないように）。timers の表に、時刻のない行（種類 `note/<タスクの名前>`、タスクなし、`ref` に文）として置くので、タスクの timer を消す処理（設計の質問、retry）では消えない。設計の質問のあいだは operator が読めるように残し、`revise` で答えたときに消す（一言は前の本文に向けたもので、答えは新しい本文に書くため）。タスクが終わったときも消す。
  - `pr_open` は、PR が開いていて、developer が動いていない（レビューやユーザーを待っている）状態である。developer の数は、状態ではなくタスクのロックで数えるので、`pr_open` のタスクは数に入らない。逆に、起動した developer がロックを取ってから worktree を作り終えるまで（fetch などで数秒）のタスクは、状態はまだ `waiting` だが、数に入れ、もう一度は始めない。ただし、CI を待つタスクは数に入る。起こした developer が `cage agent run --task` で動くと `running` に戻り、次の見回りで、また動いていなければ `pr_open` になる。
- **planner**: `cage.yaml` に `planner` があり、`goals.md` があるプロジェクトで、dispatcher が見回りのたびに起動するかを決める。着手できるタスクと着手したタスクが決まった数より少なく、前の答えのあとで `goals.md` かタスクが変わったときに、バックグラウンドで 1 つだけ起動する。planner は、毎回作り直す main の clone の上で、読み取りだけのトークンで動き、構造化出力で「積む」「待つ」「届いた」のどれかを返す。cage がそれを確かめて、タスクの追加、依存、着手を待つタスクの並べ直しを 1 つのトランザクションで書く。答えを書けない回が続いたら、`goals.md` が変わるまで止める。planner の状態は状態 DB に置き、`cage task list` に出す。
  - planner にも developer にもできないこと（`.claude/`、`.github/ghmint/`、ruleset、リポジトリの設定の変更、今あるタスクの分割や依存の付け替え）は、答えの `asks` に 1 件ずつ書かせ、dispatcher が `planner_ask` で operator に知らせる。`report` に書かせていたころは、次の回で上書きされ、見落とされた。答えのタスクを書けなかった回の頼みも知らせる。planner は毎回新しく始まり、済んでいない頼みをまた書くので、空白の違いを除いて同じ文の頼みは 1 回だけ知らせる。言い回しが変わると防げないので、知らせ済みの頼みのうち新しい 20 件を `notices.jsonl` から読んで planner に渡し、済んでいないものは同じ文で書かせる。済んだかどうかは cage には分からないので、記録しない。済んだあとでまた要るようになった頼みは、そう分かる新しい文で書かせる。上限（新しい頼み 10 件と、渡した 20 件のくり返しの分、1 件 1000 文字）を超えた分は切るか落とし、答えは捨てない。
  - planner の入力（`planMessage`）は、タスクが増えても大きくならないようにする。終わっていないタスクは名前、タイトル、状態、キューの位置、依存だけを渡し、本文は渡さない。終わったタスクは、最後に終わった 20 件と、終わっていないタスクが依存しているものだけを、名前、タイトル、状態で渡す。残り（本文、設計の相談の問い、終わった日、古いタスク）は、planner がサンドボックスの中で `cage task show NAME` と `cage task list --ended`（`--since`、`--grep`）で、要る分だけ引く。全タスクを本文つきで渡していたころは、終わったタスクが 730 件のプロジェクトで 1 回の起動の入力が約 138k トークンになり、終わるたびに増えていた。
  - サンドボックスは状態 DB を開けない。SQLite の WAL では読むだけでも `-shm` に書くので、開ければストアに書ける穴になる。タスクの一覧をファイルに書いて渡すこともしない。代わりに、planner の proxy が `http://cage.invalid/`（`.invalid` はどこにも解決しない名前）への平文の http の要求に cage 自身で答える（`/tasks` と `/tasks/NAME`、GET と HEAD だけ）。答えるのは `proxy.yaml` の `roles.<role>.tasks` があるリスナーだけで、cage up は planner の役割にだけそれを書く（developer と reviewer の proxy では、この名前もほかの名前と同じく中継され、どこにも届かない）。答えは cage の外での `cage task show` / `list` と同じ文字列で、表示できない文字は除いてある。タスク名、クエリは境界で確かめ、知らないクエリは断る。状態 DB は要求ごとに読み取り専用で開く（`state.OpenCurrentReadOnly`）。agent.yaml の `task_lookup` で、planner の `bin` に `cage` のリンクを置き、Bash の環境に `CAGE_TASK_PROXY`（その proxy の URL）を入れる。この変数があると、`cage task` は `show` と `list` だけを proxy に問い合わせ、ほかのサブコマンドは断る。proxy は部品なので状態 DB を読まず、答える handler は `cage proxy` が `roles.<role>.tasks` の agent.yaml から作って渡す。
- **ゴールの本数**: ゴールの中身は `goals.md` に自由文で書き、cage は名前だけを持つ（状態 DB の `goals` の表。`cage goal add`）。タスクは、どのゴールのものかと、どこから積まれたか（`follow-up`、`answer`、`split`、`other` と、元のタスクか PR）を持つ（`task_goals` の表）。`goals.md` やタイトルの書き方から読み取ることはしない。書き方が決まっておらず、付け忘れを見分けられないためである（rivus のタイトルは 3 割ほどに印がなかった）。開いているゴールが 1 つでもあれば、`cage task add` は `--goal`（どれのものでもなければ `none`）と `--from` がなければ断り、planner の答えも JSON schema で同じ 2 つを必須にする。ゴールを 1 つも作っていないプロジェクトは、これまでと変わらない。`split` を分けるのは、分割は本数を増やしても仕事の量を増やさないためである。`cage goal planned` は、ゴールを立てたときの本数を残す。設計のタスクは何回かに分けて積まれ、自動では区切れないので、operator が言う。
  - 知らせ: 見回りの最後に、開いているゴールごとに終わっていないタスクを数え、cage.yaml の `goal_tasks.limit`（既定 15）を超えたら `goal_tasks` で operator に 1 回知らせる。そこから `goal_tasks.step`（既定 10）増えるごとに、もう 1 回知らせる。数え直すのは、線より `step` 以上（多くても線の半分まで）減ってからである（線の前後で 1 本増減するたびに知らせないため）。もう 1 つ、マージ済みと終わっていないタスクの合計が、立てたときの本数（`cage goal planned`）をその半分（少なくとも 3）以上超えたときも知らせ、さらに半分増えるごとに、もう 1 回知らせる。ゴールは 10〜15 本ほどで達成できる大きさに立てるので、消化しても追加で見積もりから離れていくなら、ゴールが遠すぎたか曖昧だったか、タスクが大きすぎたとわかる。これは、その見誤りに気付くための保険である。時間では見ない（10 本ほどのゴールは数時間で終わり、24 時間の増え方では何も知らせられなかった）。取り消したタスクは数えない。立てたときの本数を記録していないゴールは、比べるものがないので、こちらでは知らせない。積むことも作業も止めない。
  - 知らせには、立てたときの本数と今の本数、そのあと足した分の出どころごとの数、終わっていないタスクの依存をたどったいちばん長い並びと、その先頭が何を待っているかを入れる。ゴールの外のタスクも、ゴールがそれを待っていれば並びに入れる。
  - operator は、ゴールを分ける、一部を後に回す、このまま進める、のどれかを `cage goal decide` で理由と一緒に残す。知らせたことと答えは状態 DB に置く。答えのない知らせと、「このまま進める」が続いた回数を `cage goal list` に、理由を `cage goal show` に出し、ユーザーがあとから読めるようにする。
- **ユーザーの決めたこと**: ユーザーの決めた方針（`policy`）と、「〜の後で直す」と後に回したこと（`later`）は、`cage promise` で状態 DB に持つ（`promises`、`promise_goals`、`promise_tasks` の表）。operator は `goals.md` を書き換え、ゴールを分け、区切っていくので、文書にだけ書いたものは、気付かないうちにどのゴールにも無くなる（あるプロジェクトで 11 件あった）。抜け方は 3 つあった。後回しの文書にだけ残る。「G31 の後」と書いたが、G31 を分けたので、いつ来るか決まらない。関わるタスクを取り消すと、約束も一緒に消える。
  - 1 件は、ユーザーの言葉、決めた日、行き先のゴールの名前、結んだタスクを持つ。行き先には、まだ `cage goal add` していない名前も書ける（外部キーにしない）。後のゴールは、番が来るまで作らないためである。打ち間違いと、名前を変えたまま忘れたものに気付けるように、まだ無い名前は書いたときに stderr で言い、`list` では行き先を決めた日を並べる。結んだタスクが取り消されても、約束と結びつきは残る。
  - `cage goal end` は、開いている約束がそのゴールを行き先に持つ間は断り、番号と、`move` か `close` をすることを言う。ほかに開いたゴールを行き先に持つ約束でも断る。確認は終わりの書き込みと同じ transaction でする。押し切る flag は無い。押し切れば、約束は終わったゴールと一緒に見えなくなるためである。約束の無いプロジェクトの `cage goal end` は変わらない。
  - 終えた約束は、理由とユーザーの言葉と一緒に残る。その言葉が本当にユーザーのものかは、cage には確かめられない。operator の書いたままを記録し、ユーザーがあとから読めるようにするだけである。
  - 知らせ: 開いている約束を進めるものが何も無くなったら、`promise_adrift` で operator に知らせる。当てはまるのは 2 つで、両方のときも、することは同じなので 1 つの通知にまとめる。行き先のゴールが 1 つも無い（または全部終わっている）とき。結んだタスクが全部終わり、その中に cancelled か closed があるとき。まだ無いゴールを行き先に持つものは、正しい使い方なので知らせない。全部 merged のときと、終わっていないタスクが残るときも知らせない。見回りの最後に、タスクの状態を GitHub に合わせた後で見る。
    - 最後に約束を変えたとき、または結んだタスクが最後に変わったときから 30 分待つ（`task_blocked` と同じ）。取り消した人が、続けて別のタスクを結ぶ時間を置くためである。時刻は DB のものを使うので、再起動しても待ち直さない。
    - 同じ状態では 1 回だけ知らせる。直ってからまた同じになったときと、別のタスクも失われたときは、もう 1 回知らせる。そのために、知らせたことのうち今も当てはまるものを `promises` の行に持つ（`told_no_goal`、`told_tasks`、`told_at`）。通知のファイルだけでは、rotate で消え、直ったことも分からない。通知を書けなかったら記録せず、次の見回りでもう一度試す。書いた後に記録できなくても、通知のキーで 2 回目は書かない。見回りと見回りの間に直って元に戻ったものは、見えないので知らせない。
  - 管理するのは operator だけで、planner、developer、reviewer には何も渡さない。planner の読むものを少なく保つためである。ゴールと同じく、状態 DB は sandbox から届かないので、エージェントは読み書きできない。
- **operator の知らせ**: operator は `cage remind add` で、「タスク X が終わったら上限を戻す」「12-28 にもう一度比べる」のような約束を登録する。自分で覚えていると、会話の要約や再起動で抜けるためである。dispatcher が、その時に通知（種類 `reminder`）を 1 回だけ書いて、登録を消す。タスクを待つものは、merged、closed、cancelled のどれで終わっても知らせ、どう終わったかを文に入れる。取り消されたときに、黙って待ち続けないためである。timers の表に、登録ごとに 1 行（種類 `remind/<番号>`、タスクなし、`ref` に文と対象のタスクの JSON）として置くので、タスクの timer を消す処理では消えない。番号は行の id で、消したものと重ならない。タスクを待つものは時刻がないので、見回りごとに、タスクの状態を GitHub に合わせた後で確かめる。通知を書けなかったら登録を残し、次の見回りでもう一度試す。書いた後に登録を消せなくても、通知のキー（番号と、登録した時刻）で 2 回目は書かない。
- **利用枠**: dispatcher は、見回りのたびに developer の stream の `rate_limit_event` から、Claude のアカウントの 5 時間と 7 日の窓の使用率を読み、状態ディレクトリの `usage.json` に置く。窓の使用率が `cages.yaml` の `usage` のしきい値（既定は 5 時間が 95%、7 日が 98%）以上になるか、claude が使い切ったと言ったら、その窓が戻るまで、developer を始めず起こさず、planner も始めない。`cage review` も同じファイルを読んで、reviewer を始めない。書かれた時刻が今より先の報告と、窓の長さより先に戻ると言う報告は読まない（時計のずれなどで、止め続けたり、新しい報告を隠したりしないように）。動いている run は最後まで続ける。判断はプロジェクトごとで、止めている間は `cage task list` の stderr に出す。止めている間は developer が動かず、新しい `rate_limit_event` が来ないので、30 分ごとの繰り返しの timer（`usage_probe`）で、ごく小さな `claude -p`（最小のモデル、ツールなし、developer と同じ login、auto memory なし）を 1 回走らせ、その stream（`sessions/usage-probe.jsonl`）を、developer のものと同じ規則で読む。利用者が窓をリセットしたり使用率が下がったりすれば、その見回りで止めるのをやめ、timer を消す。確かめは sandbox にも proxy にも通さない（ツールがなく、読むものも渡すものもないので、囲うものがない）。結果は `cage up` のログに出す。
  - モデルだけの枠: 一部のモデルは、5 時間と 7 日の窓のほかに、自分だけの利用枠を持つ。追加の枠で指定したモデルで動いた run の stream が、その枠が尽きたと言ったら（`usageScopes` の `claimed` の `at_limit` が true、または 5 時間と 7 日以外の窓が `rejected`）、枠が戻る時刻まで、追加の枠を持ち、そのモデルを指定されたタスクの developer だけを、始めず起こさない。1 つのタスクのために選んだモデルの枠で、ほかのタスクまで止めないためである。ほかの developer、planner、reviewer は続け、動いている run も止めない。`at_limit` は、有料の追加利用で run が続けられるときも true になりうるが、それでも止める（知らないうちに有料で動かさないため）。run が途中で枠を使い切り、structured output なしに終わったとき（その run の stream が、尽きたと言っているとき）は、cage が止めた run と同じに扱う。終わり方を判定せず、枠が戻るかモデルが変わったあとの次の起こしは、数えずに続きから始める。ただし、枠が戻る前に始まった run が、余裕があると一度も言わずに同じモデルでまた尽きたときは、止められていないので、ふつうの終わりとして数える（数えない起こしを繰り返さないため）。5 時間と 7 日の窓は、どの run から読んでも全員を止める。追加の枠のモデルでない run が、知らない窓が `rejected` だと言ったときも、プロジェクトのモデルの枠なので全員を止める。
  - どの run が追加の枠のモデルで動いたかは、タスクの今の指定では分からない（あとで変わりうる）。cage が run を始めるときに、指定されたモデルを stream の隣のファイル（`<stream の名前>.extra-model`）に書く。別名（`fable`）と正式名の対応は、stream の init イベントのモデルから取る。
  - 解けるのは、枠が戻る時刻を過ぎたとき、operator がタスクのモデルを変えるか外すか `--off` にしたとき、同じモデルの run の新しい報告が尽きていないと言ったとき、尽きたという報告よりあとに始まった別の run（`usage_probe` も）が、同じ id の枠に余裕があると言ったときである。先に始まった run の報告では解かない（claude は前の応答の値を繰り返すことがある）。止めている間、タスクは追加の枠を持ったままで、cage が別のモデルに切り替えることはない。止め始めと終わりをログに 1 回ずつ出し、`cage task list` の stderr、`cage task show`、`cage up` の画面に、待っているタスク、モデル、時刻、`developer.model` で動かすコマンドを出す。
  - `usage.json` には項目を足すだけで、`form` は上げない。古い cage は足した項目を読み飛ばし、これを書かない。新しい cage は、この項目がない `usage.json` を読むと、stream を読み直す。
- **使った量の記録**: developer、reviewer、planner の run が終わるたびに、claude の result イベント（developer は stream-json の最後の result、reviewer と planner は `--output-format json` の出力そのもの）から、トークン（input、cache creation、cache read、output）、コスト（USD）、`num_turns`、使ったモデルを、developer の stream からは compact の回数（`compact_boundary` のイベントの数）も読み、役割（`developer`、`reviewer`、`planner`。前の cage の記録には、今はない進み具合の報告の `report` もあり、`cage usage` はそれも集計する）、タスク、時刻と合わせて、状態ディレクトリの `usage.jsonl`（JSON Lines、1 run 1 行）に足す。developer の stream はタスクの片付けで消えるので、終わったときに取っておく。reviewer の run は、レビューした pull request の番号と、その pull request を持つ developer のタスク（同じリポジトリの `cage/<task>` ブランチのとき）で記録し、タスクの合計に入れる。数は run 自身の分を取る。resume した session の result の `total_cost_usd` と `modelUsage` は、それまでの run の分も含むからである。そのため `model_usage_since_last_result` がある result ではそのモデルごとの数とコストの合計を使い、ないときは `modelUsage`（session を始めた run）を使い、それもなければ `usage` と `total_cost_usd` を使う。result の値は読むときに一度だけ確かめる（負の数、有限でないコスト、表示できない文字を含むモデル名は捨てる）。書き手は複数のプロセスなので、1 行を `O_APPEND` で開いたファイルへの 1 回の write で書き、行が混ざらないようにする。記録できなくても run は失敗にせず、うまく終わった run の分だけログに出す。state store は使わない（schema を変えずに済み、run の記録は追記だけで足りる）。`cage usage [--since DURATION]` が全体、役割ごと、タスクごとの合計を出す。compact の回数は、数えられた run の分だけを足し、数えられた run がなければ `-` と出す（reviewer と planner の出力は result だけで、回数が分からない。前の cage の記録も同じ）。`cage task show` は、そのタスクの developer の分を出す（planner が proxy 越しに見るものには出さない）。端末に出す文字列は制御文字を除く。利用枠の `usage.json` とは別のファイルである。
- **長く動かないタスク**: developer が 2 時間続けて動いているタスクと、developer が動いておらず、同じ者の番が同じ head のまま 6 時間続いているタスクを、dispatcher が `task_stalled` で operator に知らせる。run ごと、番ごとに 1 回だけで、何も止めない。時間は dispatcher が見回りごとに足していき、DB には持たない（再起動すると数え直す）。Mac が眠っていた時間と、cage 自身が止めていた時間は足さない。同じことの繰り返しかどうかは cage には見分けられないので、時間だけで決める。だれの番でも数える（マージ待ちに見えて gate が別の理由で止めている、のように、番の見立てと実際に止まっている所が違うことがあるため）。外すのは、`user_review` を知らせ済みで、まだ gate が通していない head と、`review_stuck` と、developer が自分で頼んだ待ちだけである。
- **始まらないタスク**: 取り消されたタスクに依存して待つタスクを、取り消しから 30 分たっても依存が直っていなければ `task_blocked` で知らせる（取り消した人が続けて直す時間を置く。閉じられた PR のタスクを待つものは、閉じたときに知らせている）。また、開いているゴールの、終わりまでいちばん長い並び（2 本以上）の先頭が、始められるのに 2 時間 developer が空くのを待っていたら `task_stalled` で知らせる。後ろのタスクがすべてそれを待つので、ほかのタスクより先に動かすべきだからである。それぞれ 1 回だけで、順番は変えない。
- **通知**: operator に今すぐ伝えることは、状態ディレクトリの `notices.jsonl`（JSON Lines）に書く。書くのは、dispatcher（設計の相談待ち、`review_stuck`、planner の「届いた」と停止と頼み、長く動かないタスク、本数の多いゴール、operator が登録した知らせ、進めるものの無い約束）、gate（ユーザーの承認を待つ head と、マージされた tagpr のリリース PR）、`cage review`（ユーザーへの引き渡しと、ユーザーの古い Request changes が残ったままの Approve での依頼し直し）である。書き手は複数のプロセスなので、`notices.jsonl.lock` の flock を取って順に書き、時刻はそのロックの下で、ファイルの最後の通知より前にならないように付ける。ユーザーを待つ通知は、head と頼みごとごとに 1 回だけ書き、ファイルに残る記録で、再起動しても繰り返さない。マージを知らせるのはリリース PR だけである（`release_merged`）。gate は、前の周期で開いていた PR の記録（`gate_pulls`）のうち、開いていないものを読んで見つけるので、cage が止まっている間のマージも、次に動いたときに知らせる（周期の間に開いてマージされた PR は記録がなく、知らせない）。読めないか書けなかったものは記録を残し、次の周期でもう一度見る。大きくなったら `notices.jsonl.1` に回す。operator は `cage notices --next` を背景のコマンドとして動かし、通知が来るとそれが終わって起こされる。各行にカーソルが付き、次の `--next --after <カーソル>` は、その間に来たものをすぐに出すので、失うことも 2 回出すこともない。
- **イベント**: `cage up` の中の dispatcher、gate、`cage review` は、間隔の見回りに加えて、開いている PR ごとに GitHub の event subscription（プレビュー）を 1 つ作って共有し（`internal/events`。アカウントが持てる数に上限（100）があるため）、その PR が変わった（レビュー、push、CI の結果、マージ、コンフリクト）と知らされたら、すぐに見回る。sandbox の外の `cage up` が、ユーザーの gh のログインで `gh event` を使う。エージェントにはトークンを渡さない。イベントは合図で、見回りはいつもどおり GitHub を読み直す。購読は 24 時間で切れ、聞いていないあいだのイベントは届かないので、間隔の見回りを網として残す。断られた PR（権限がない、購読の数の上限）は、5 分ごとに作り直しを試みる。PR が閉じたとき、`cage up` が止まるときは購読を消す。`--once` では購読を作らない。`cage.yaml` の `events: false` で切る。購読する PR は、dispatcher が着手したタスクの PR を、gate がそのリポジトリの開いている PR（リリース PR なども。多ければ新しい方から 30 件まで。上限はアカウントのすべてのプロジェクトで分け合うので、タスクの PR の分を残す）を言う。ほかのリポジトリ（fork）からの PR は、誰でも開けて購読の数を使い切れるので、購読しない。dispatcher は自分のタスクの PR のイベントでだけ起き、gate と `cage review` はすべてで起きる。gate と `cage review` は、イベントのあと 5 秒待ってから読む（続くイベントをまとめ、GitHub の読み取りが追いつくのを待つ）。gate がイベントで回る見回りは、head とユーザーの +1 を記録しない。+1 は「前の見回りで見た head」にだけ結び付くので、push の直後に見回って head を記録すると、前の head を見て付けた +1 が新しい head に結び付く隙ができるからである。その見回りは記録済みのものだけで判定し、新しい +1 は次の間隔の見回りで見る。+1 のリアクション、PR の本文の変更、`gate.stops` の結果はイベントにならないので、間隔の見回りだけが見る。`cage gate`、`cage dispatch` などを単独で動かすときは、dispatch だけが自分の購読を持つ。
- **auditor**: main をレビューしてタスクを作る。作ったタスクは、すべて自動で着手の対象にする。
- **D（監視）**:
  - 止める条件: main の CI の失敗、指標の劣化（カバレッジ、ベンチマーク、静的解析など）、ゴールからのズレ（LLM が判定し、ユーザーが確認して再開する）。そのほか、プロジェクトごとの条件。
  - 指標の集め方と止めるルールは、`cage.yaml` とプロジェクトのポリシーで追加できる。

## GitHub 側の設定

yagihash/.github（gh-infra）で管理するもの:

- ruleset（上記）。main の `cage/gate` の必須の check と、全部のブランチの署名つきコミットの必須
- `allow_auto_merge`、`delete_branch_on_merge`、マージ方式の設定
- auto-merge を有効にするワークフローの配布（FileSet）
- ghmint のポリシーの配布

手動で行うもの:

- App のインストール
- ruleset の `allowed_merge_methods`（manifest に書けない）
- Pages の設定の一部

## Google Cloud（後回し）

- `*.googleapis.com` の `Authorization` を差し替える方式にする。
- gcloud には `CLOUDSDK_AUTH_ACCESS_TOKEN` でダミーを渡す。ADC にはダミーの `authorized_user` を渡し、`oauth2.googleapis.com/token` を cage が横取りする。
- 実際のトークンは、Secure Enclave の ID Token、WIF、SA の impersonation で取得する。
- 上記で対応できないツールがあれば、metadata server を真似る方式を追加する。

## 未決事項

- reviewer がレビューする観点（`prompts/` で定義する。B を作るときに決める）。
- auditor の App の割り当て。
- remote helper でのマージコミットとサブモジュールの扱い。
- 実機で確かめること:
  - 画面を長時間ロックしたときに Secure Enclave で署名できるか（約 1 分のロックでは署名できた）
- 確かめ終わったこと（2026-11-28）:
  - ruleset の必須 check で、出してよい App を指定できる。gate の App が出した `cage/gate` だけが認められ、同じ名前の status をリポジトリの管理者が出してもマージは拒否された（「was not set by the expected GitHub app」）。既存の `Required checks` の ruleset も、同じ仕組み（`integration_id`）で gh-infra から管理している。
  - GitHub App は issue の assignee にできない。
- TUI。画面は 1 つで、ファイル（状態 DB、`up.log`、developer の stream-json）だけから作り、`cage up` が端末で出し、`cage watch` が横から出す。最初の版は見るだけで、上に `cage up` が動いているか、左に終わっていないタスクの一覧（人の判断が要るものを先に）、右に選んだタスクの developer の最新の動き、右の列の上には、始まっているタスクの open な PR（draft も）を、リンクにして並べる。選んだタスクの PR には印を付けるが、並べ替えはしない。多いときは、選んだタスクの PR が見える所まで窓をずらす。dispatch が round ごとに書く `pulls.json` から読む。下に `cage up` の部品ごとの最新の記録と最新の警告、キーの案内を出す。これから足したい機能:
  - cage の設定を編集するための Claude Code のセッションを、cage の外（sandbox の外、ユーザーの権限）で、cages リポジトリのプロジェクトのディレクトリに立ち上げる。
  - 設定を読み直す。動いているエージェントの設定は起動したときのままで、次に起動するエージェントから効く。proxy のポートや役割が変わるときは、proxy を立て直す。
- 動いているエージェントのセッションに、人が加わる方法（auditor との相談など）。案:
  1. cage の TUI が取り次ぐ。headless の Claude Code に、標準入力から stream-json でメッセージを渡す（`--input-format stream-json`）。cage は出力を全部読める。
  2. 区切りのいいところで止め、同じ sandbox の設定で、続きを対話の画面で開く（`claude --resume <session-id>`）。話しているあいだ、そのエージェントは止まる。
  3. ターミナルエミュレーター（cmux など）のペインで、対話の Claude Code として動かし、ペインに切り替えて加わる。cage は出力を構造化された形で受け取りにくく、ターミナルごとの対応が要る。
  
  エージェントを動かす場所を差し替えられるようにし、既定を 1、対応するターミナルがあれば 3 も選べる、という形を考えている。2 は、どちらの形でも逃げ道として使える。
