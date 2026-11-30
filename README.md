# cage

cage は、ローカルの Mac で、AI のコーディングエージェントに開発を任せるハーネスです。エージェントは sandbox の中で、ユーザーとは別の GitHub App として動きます。

- **developer**：タスクを実装して PR を作ります。
- **reviewer**：PR をレビューします。
- **gate**：マージしてよいかを判定し、`cage/gate` の check を出します。LLM ではありません。

GitHub の auto-merge は、`cage/gate` が通った PR だけをマージします。開発した AI が自分でマージすることはなく、ユーザーは AI の PR を自分のものとしてではなく、レビューする側として扱えます。

設計は [docs/design.md](docs/design.md) に、決定は [docs/adr/](docs/adr/) にあります。

## 必要なもの

- Apple Silicon の macOS（鍵は Secure Enclave に置きます）、[Homebrew](https://brew.sh/)
- [gh](https://cli.github.com/)（ユーザー本人の login で。準備と確かめに使います）
- [Claude Code](https://docs.anthropic.com/en/docs/claude-code)
- [ghmint](https://github.com/yagihash/ghmint)：ID Token を GitHub App のトークンに引き換えます。cage の 3 つの App を扱えるものを動かしておきます。
- GitHub App を 3 つ（developer、reviewer、gate）。対象リポジトリにインストールしておきます。App の slug と ID（App の設定画面にあります）を控えておきます。
- cages リポジトリ：cage の設定を置く git リポジトリです。GitHub Pages で JWKS を公開します。

## 使い方

### 1. cage を入れて、マシンの鍵を作る

```sh
brew install yagihash/tap/cage
cage key create     # Secure Enclave に鍵を作る
cage key show       # 公開鍵と、このマシンの sub を表示する
```

### 2. cages リポジトリを用意する

```sh
mkdir cages && cd cages && git init
cage jwks export --issuer https://<owner>.github.io/<cages> --out .pages
```

`.pages/` を GitHub Pages で公開します（Actions のワークフローで `.pages` をアップロードします）。公開したら、`<issuer>/.well-known/openid-configuration` と `<issuer>/jwks.json` が取れることを確かめます。ルートに `cages.yaml` を置きます。

```yaml
version: 1
github:
  issuer: https://<owner>.github.io/<cages>   # JWKS を公開した場所
  # audience: sts.example.com                 # ghmint のホスト名。省くと sts.yagihash.dev
defaults:                                      # 新しいプロジェクトの cage.yaml に写す値
  github:
    user: <あなたの login>
    apps:
      developer: {slug: <developer の App>, id: <ID>}
      reviewer:  {slug: <reviewer の App>,  id: <ID>}
      gate:      {slug: <gate の App>,      id: <ID>}
```

### 3. プロジェクトを作る

対象リポジトリ 1 つにつき、cages の下にディレクトリを 1 つ作ります。

```
cages/
  cages.yaml
  practice/
    cage.yaml
    prompts/developer.md   # developer への指示
    prompts/reviewer.md    # reviewer への指示
    policy/gate.rego       # 任意。gate のプロジェクトのポリシー
```

```yaml
# practice/cage.yaml
name: practice                       # ディレクトリの名前と同じにする
repositories: [<owner>/<repo>]       # 今は 1 つだけ
claude: ~/.local/bin/claude          # 省くと PATH の claude
github:                              # cages.yaml の defaults を写す
  user: <あなたの login>
  apps:
    developer: {slug: <developer の App>, id: <ID>}
    reviewer:  {slug: <reviewer の App>,  id: <ID>}
    gate:      {slug: <gate の App>,      id: <ID>}
developer: {port: 18201, model: claude-sonnet-5-5, parallel: 2}   # parallel: 0 で着手を止める
reviewer:  {port: 18202, model: claude-opus-5-5,  parallel: 1}
```

ポートは、同時に動かすプロジェクトごとに分けます。

プロンプトには、cage の流れに合わせて少なくとも次を書きます。
- developer：PR は draft で作り、CI が通ったら `gh pr ready` で draft を外す。レビューで変更を求められたら、同じ会話の続きで直す。
- reviewer：最新のコミットに Approve か Request changes のレビューを出す。人に見てほしいときは、ユーザーにレビューを依頼する。

### 4. 対象リポジトリの GitHub の側をそろえる

プロジェクトのディレクトリで、埋める値を出します。

```sh
cd practice
cage project info    # リポジトリとオーナーの ID、マシンの sub、issuer、役割ごとの App と ghmint のポリシー名
```

対象リポジトリに、次を用意します。例は、このリポジトリの [.github/ghmint/](.github/ghmint/) と [.github/workflows/](.github/workflows/) にあります。

- `.github/ghmint/cage-developer.rego`、`cage-reviewer.rego`、`cage-gate.rego`：役割ごとのトークンを出すポリシー。issuer、App、`cage project info` の値（sub、`cage_role`、リポジトリとオーナーの ID）を埋めます。developer と reviewer には、`checks` と `statuses` の書き込みを渡しません。
- `ci-ok` を出す CI：gate は、`ci-ok` が通るのを待ちます。
- auto-merge：draft でない PR の auto-merge を有効にするワークフローと、そのトークンを出す ghmint のポリシー（例は `auto-merge.yml` と `auto-merge.rego`）。ワークフローの environment は、default branch だけが使えるようにします。

リポジトリの設定と ruleset を、次の形にします。

- auto-merge を許し、マージは merge commit にする。
- default branch の ruleset：必須の check に `cage/gate` を入れ、出してよい App を gate の App の ID にする。
- 署名つきコミット：1 つの ruleset で、全部のブランチ（`~ALL`、除外なし）に求める。
- どちらの ruleset も、developer と reviewer の App を bypass に入れない。

そろったか確かめます。全部が `holds` になるまで直します。

```sh
cage project check
```

### 5. タスクを積んで動かす

```sh
cage task add "README を書く" --body task.md   # 積む。--help で順番や依存も指定できる
cage task list
cage up                                         # 前面で動く。Ctrl-C で止まる
```

`cage up` は、`cage project check` が全部 `holds` でなければ起動しません。起動すると、proxy、gate、review、dispatch が動きます。dispatch は、待っているタスクで developer を起動します。PR ができると reviewer がレビューし、gate が判定し、auto-merge でマージされます。

## operator の skill

cages リポジトリで Claude Code に cage を扱わせるときは、skill を入れます。

```sh
cd cages
gh skill install yagihash/cage cage-ops-usage --agent claude-code
```

skill は cage と同じタグで配ります。`cage skill check` で、skill と cage のバージョンが合っているかを確かめられます。

## ライセンス

MIT
