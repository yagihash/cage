# cage ロードマップ

設計は [design.md](./design.md) を参照する。GitHub への対応を優先し、Google Cloud への対応は最後に回す。

各 Phase の「完了条件」を満たしたら、次の Phase に進む。

Phase 4 のあとは、Phase 6（gate）と Phase 7 のうちの review（B）を、Phase 5（開発ループ）より先に作る（2026-11-29）。sandbox の中の developer に、sandbox の外のセッションが手でタスクを渡す形が動いたので、残りの手間はマージ（利用者がスマホから見ていることが多く、毎回の bypass か approve が要る）とレビューだからである。その間、Phase 5 の役目（タスクを渡す、レビューのあとに会話を続ける）は、cages の `cage/task.sh` で手で回す。

## Phase 0: 骨組みと事前検証

- Go module、CLI の骨組み（`cage setup` / `cage up` / `cage proxy` / `cage agent run` などのサブコマンドの入口、`git-remote-cage` として起動されたときの切り替え）、CI（test / lint）を作る（ADR-016）。
- パーツからハーネスのパッケージへの import を禁止するテストを作る（ADR-015）。
- `cages.yaml`（ルートの目印）と `cage.yaml` を読み込み、検証する。実行時データのディレクトリ（`~/.local/share/cage/projects/<project>/`）を用意する。
- 事前検証（2026-11-28 に完了。結果は ADR-012〜014 と design.md にある）:
  - GitHub App を issue の assignee にできるか → できない。タスクは cage で管理する（ADR-014）
  - ruleset の必須 check で、出してよい App を指定できるか → できる
  - Claude Code の sandbox の proxy の設定項目と、読み取り・書き込みの制限の書き方 → ADR-012
  - Verified コミットと remote helper → ADR-013
  - Secure Enclave → ADR-004、ADR-012

完了条件: `cage up` が設定を読み込んで起動し、終了できる。事前検証の結果を design.md に反映している。

## Phase 1: proxy の中核

- `cage proxy --config proxy.yaml` として、ハーネスなしで単体で動かせるようにする（ADR-015）。
- プロジェクトごとのローカル CA を生成する。全 HTTPS 通信を MITM する。
- ~~Rego のポリシーで宛先を許可・拒否する~~ 見送った（ADR-020）。GitHub の操作は GitHub の側で制限する（ADR-019）。
- JSON Lines のアクセスログを出力する。残すのはメタデータだけで、クエリ、ヘッダー、ボディは記録しない（ADR-018）。
- アクセスログを大きさで切り替え、古いものを圧縮して決めた数だけ残す（ADR-018 で決めていない部分）。遅くとも Phase 5 より前に作る。
- ~~役割ごとの接続を受け付ける~~ 済み（Phase 3 の 3-1。役割ごとのポート。ADR-023）。
- ~~`cage agent-config`~~ 済み: `cage agent run` で、`agent.yaml` と `proxy.yaml` から Claude Code 用の settings.json と git の設定を作り、決めた環境変数だけで起動する（ADR-026）。読み取りは `/` 全体を禁止して、許した場所だけにする。
- エージェント用のディレクトリ（git の設定と hooks、`cages/<project>/mise.toml` から入れるツールチェーン、キャッシュ、PATH）を用意する（ADR-012）。

完了条件: `cage proxy` を単体で起動し、sandbox の中の Claude Code の通信が全部 proxy を通ってログに残る。

## Phase 2: identity（Secure Enclave と ID Token）

- `cage-se`（Swift と CryptoKit）を作る。鍵の生成、公開鍵の出力、署名を担う。`cage key create` / `cage key show` で使う（2-1）。
- Go 側に `crypto.Signer` を実装して、ID Token（ES256）を発行する（`cage token id`、2-2）。
- `cage jwks export` で JWKS と OIDC discovery を出力する（2-2）。cages リポジトリの Pages で公開する（2-3）。
- 実機で検証する（Phase 0 の試作で確かめた。design.md の「Secure Enclave」）:
  - 画面のロック中に署名できるか（約 1 分のロックでは署名できた。長時間のロックは未確認）
  - sandbox の中から Secure Enclave に届くか（届かない。blob を読めても署名できない）
  - blob を別のプロセスから使えるか（使える。そのため blob の置き場所を sandbox で読ませない）

完了条件: 発行した ID Token を、公開した JWKS で外部から検証できる。

済み（2026-11-28）: cages の Pages（`https://yagihash.github.io/cages`）に JWKS と discovery の文書を公開し、本番の鍵で発行した ID Token を go-oidc（ghmint と同じ）で検証できた。`aud` の違うトークンと、署名を書き換えたトークンは拒否された。

## Phase 3: GitHub App Token の差し込み

前提: ghmint が複数の App に対応している（ghmint 側で開発する）。

進め方:

- 3-1: proxy が役割ごとのポートで待ち受け、通信の役割を知る（ADR-023）。済み。
- 3-2: ID Token を ghmint で GitHub App のトークンに引き換え、キャッシュする（`internal/token`、`cage token mint`。ADR-024）。済み。
- 3-3: 宛先のリポジトリを判定して、トークンを差し込む。エージェントが送ったダミーの認証は捨てる（ADR-025）。済み。
- 3-4: sandbox の中の Claude Code で、`gh` と `git fetch` が developer の App で動くことを確かめる。sandbox が、エージェントを自分の役割のポートにしか通信させないことも確かめる（ADR-023）。エージェントが、鍵の blob（`~/.local/share/cage/keys/`）と `cage-se` を使えないことも確かめる（使えると、ID Token を自分で署名して、どの役割のトークンも取れてしまう）。確かめは試しのセッションだけで行う（ADR-019）。main で承認を 1 件必須にしてからは（2026-11-29）、トークンを持つエージェントに実際の作業をさせてよい。

- ghmint の `TokenSource` を作る。通信ごとに宛先のリポジトリを判定し、リポジトリ単位のトークンを取る。宛先を特定できない通信には、`github.repositories` の最初のリポジトリのトークンを使う（ADR-025）。
- トークンをキャッシュし、期限が切れる前に更新する。
- `api.github.com` には `Authorization` ヘッダーで、git には Basic 認証で差し込む。エージェントにはダミーのトークンを渡す。
- ghmint のポリシーの雛形（`cage-developer.rego` など）を作る。最初は手で配置する。

完了条件: sandbox の中の Claude Code が、`gh` と `git fetch` を developer の App の identity で使える。

済み（2026-11-28）: 手で書いた sandbox の設定で、headless の Claude Code を試しのセッションとして動かした。

- 本物の ghmint で、`cage-developer` のポリシーから developer の App のトークンが出た（`cage token mint`）。
- sandbox の中で、`gh api /installation/repositories`（yagihash/cage だけが返った）、`gh pr list`（GraphQL）、`git fetch`、`git push --dry-run`（認証が要る）が、developer の App で動いた。エージェントが渡されたのはダミーのトークンだけである。
- ほかの役割のポート、役割のないポート、proxy を通さない通信、ssh での GitHub への接続（sandbox の SOCKS の proxy が拒否した）は、どれも届かなかった。アクセスログでは、通信は全部 `dev` の役割だった。
- 鍵の blob、`cage-se`、`~/.config/gh/hosts.yml`、CA の秘密鍵、proxy のログは読めなかった。
- sandbox は、起動したシェルの環境変数をそのまま引き継いだ。ssh-agent、cmux、Claude Code のメッセージの Unix ソケットは、パスが見えても接続を拒否された。一方、ホームの外にある利用者の一時ディレクトリ（`/var/folders/<…>/`）と `/private/tmp` は読めた。cmux の computer use の認証ファイルも読めた（ソケットに届かないので使えないが、proxy を通して外に送り出せる）。
- Claude Code の Datadog へのテレメトリは、proxy で失敗した。

ここで分かったことは、`cage agent run`（Phase 1 の 1-5、ADR-026）に引き継いだ。

- `denyRead` に、ホームに加えて、利用者の一時ディレクトリ（`/var/folders/<…>/`）と `/private/tmp` を入れ、エージェント用の一時ディレクトリだけを許す。
- エージェントは、決めた環境変数だけで起動する。起動したシェルの環境変数を引き継がせない。
- テレメトリを切るかどうかを決める。

## エージェントの活動の記録（OpenTelemetry）

- proxy が、cage 専用の名前（`otel.cage.internal` など）への通信を外に送らずに受け、Claude Code の OpenTelemetry のログとメトリクスを受け取る。どの役割の活動かは、受け付けたポートで決まる（ADR-023）。
- エージェントのプロンプトとツールの引数を含めて、Claude Code が出せるものを全部残す。人ではなくエージェントのプロンプトであり、機微な情報が入るなら、それ自体が問題だからである。中身を含むので、エージェントに見せない `logs/` の下に、0600 で残す。アクセスログ（ADR-018 のメタデータだけの決まり）とは分ける。ADR に残す。
- 最初は JSON Lines に残すだけにし、あとで collector に送り直せるようにする。`cage agent run` は、OpenTelemetry を有効にする環境変数を渡す。
- Claude Code 自身が Anthropic に送るテレメトリを切るかどうかも、ここで決める。

## Phase 4: Verified コミット

- `git-remote-cage` を作る。push するコミットを Git Data API で作り直し、手元のブランチを付け替える（ADR-013）。済み（4-1）。
- 追跡ブランチを向け直す `reference-transaction` hook と、`pushInsteadOf` の設定を、エージェント用の git の設定に含める。済み（4-2）。
- マージコミットに対応する。済み（4-1）。
- 素の `git-receive-pack` は、全部のブランチの署名つきコミットの必須（ruleset）で GitHub が拒否する（ADR-019）。

完了条件: エージェントが `git push` と `gh pr create` を実行すると、developer の App 名義で、Verified のコミットを含む PR ができる。

この時点で、手動で起動したエージェント 1 体が、identity を分けた状態で PR を作れるようになる。

済み（2026-11-28）: `cage agent run` で起動した sandbox の中のエージェントが、2 回 `git push` し、`gh pr create --draft` で PR（#38、確かめたあと閉じた）を作った。PR の作者は `app/yagihash-cage-developer`、2 つのコミットはどちらも Verified（作者は `yagihash-cage-developer[bot]`、committer は GitHub）で、実行権限の変更も届いた。手元、追跡ブランチ、GitHub のブランチは同じ作り直したコミットを指した。

## Phase 5: 開発ループ（A）

- `cage up` の TUI を作る（proxy、監視対象、エージェントの状態、ログ）。画面は 1 つで、状態 DB、`up.log`、developer の stream-json のファイルだけから作る。`cage up` が端末で出し、`cage watch` が横から出す。済み: developer の stream-json のファイル、画面、`cage watch`、`cage up` の画面。最初の版は見るだけ（[ADR-20261205T051926Z-05a1ad1b](./adr/draft/20261205T051926Z-05a1ad1b.md)）。
- 状態 DB と、ユーザーとエージェントがタスクを読み書きする口を作る（ADR-014）。上限の制御を作る。
  - 5-1（[ADR-036](./adr/036.md)）: 済み。SQLite のデータベース（`internal/state`（当時は `internal/task`））、ユーザーの口 `cage task add|list|show|cancel`、タスクの番号と名前の付与、状態（着手待ち、実行中、PR あり、マージ済み、閉じた、取り消し）。`cage agent run --task` と `cage agent clean` が状態を動かす。
  - 残り: エージェントの口（MCP サーバー）。
  - 5-3（[ADR-037](./adr/037.md)）: dispatcher の骨組み。`cage dispatch --config dispatch.yaml [--once] [--dry-run]`、ループ（`internal/dispatch`）、起こす理由のインタフェース（実装は何もしない 1 つだけ）、ロック、並行数の設定（既定 2）、設計の相談待ちの状態、起こした回数の数え。動作は、ログに書くだけ。
  - 5-3 の着手（`AgentActor`、`internal/cli/actor.go`）: 待っているタスクのうち `Startable` が返すものを、空きの数だけ、キューの順に、`cage agent run --task NAME`（developer のプロンプトと、タスクのタイトルと本文）で背景で起動する。developer がタスクのロックを取ったら `Start` は戻る。developer が終わると、JSON の結果を `state/sessions/` に残し、`session_id` をタスクに記録する（データベースの形 4）。いまは、結果の代わりに stream-json の流れを残し、最後の `result` のイベントから読む（[ADR-20261205T051926Z-05a1ad1b](./adr/draft/20261205T051926Z-05a1ad1b.md)）。`--dry-run` はデータベースを作らず、上げず、読むだけ。`Ready` のフックはなくした。
  - 5-3 の起こす（`AgentActor.Wake`）: 記録した session を、起こすメッセージ（見つかった理由すべて）つきで `--resume` する。session がない、`--resume` が session なしで終わる、または session が見つからないと言うときは、タスクのタイトルと本文、PR（番号と URL）、起こすメッセージで新しい session を始め、記録する（ログに書く）。session が長すぎるときの作り直しは、まだ。`cage dispatch --once` は、起こした developer も終わるまで待つ。
  - 5-3 の見回りごとの状態合わせ: 着手したタスクの PR を読み、マージ済み・閉じたものを `merged`・`closed` にして作業場所を消し（`cage agent clean` と同じコード。先にデータベースに書き、あとでファイルを消す。#90 のレビュー）、開いている PR のあるタスクを `pr_open` にする。`--dry-run` は何も書かない。
  - 5-3 の残り（1 つずつ小さな PR で差す）: 起こす理由（main とのコンフリクト、`ci-ok` の失敗、reviewer の止める指摘、設計の問いへの答え、親 PR のマージ）、長くなった会話の作り直し（session が消えたかを判定するところに足す）。
  - 5-3 の残りがそろって dispatcher が実際に developer を起動し、起こすようになったら、利用者がその振る舞いをしっかりレビューする（何を着手し、いつ何の理由で起こし、いつ止めて相談待ちにしたか。ログと状態 DB で追う）。それまでは、`cage/task.sh` と利用者のセッションの見回りを残し、developer の同時の数も上げない。レビューで出た直しは、5-3 の続きとして積む。
  - developer の最後の報告から、自分ではできないことや決めてほしいことを書いた節（印を付ける。reviewer の止めない指摘と同じ形）を読み取り、タスクを設計の相談待ちにする（MCP のサーバーができるまでの差し戻しの口）。今は、報告を読むのが利用者のセッションだけで、dispatcher に任せると誰にも読まれない。
  - 5-4（[ADR-039](./adr/039.md)）: 済み。タスクの全体で 1 つの順番（`cage task move`）と、依存関係（`cage task depend`）。`internal/state`（当時は `internal/task`） が、着手してよいタスクを順番に返す。
- reviewer の止めない指摘（ADR-031 の `<!-- cage:follow-ups -->`）を、状態 DB に積む処理に組み込む（仕分けは auditor。Phase 7）。それまでは、利用者のセッションが `cage review follow-ups` を見て、cage の代わりに仕分ける。
- base clone と、タスクごとの worktree を管理する。
  - 5-2（[ADR-035](./adr/035.md)）: タスクの名前（`00042-brave-otter`）、作業場所、ブランチ（`cage/<名前>`）、生成物を、cage がタスクごとに作る。`cage agent run --task new|<名前>`、PR が終わったタスクを消す `cage agent clean`。ブランチの名前は、エージェントに決めさせない。cage が、sandbox の外で作業場所を作り、ブランチを切ってから渡す（守りは ADR-028、ADR-030）。
  - 残り: 土台の clone を作る、更新する、掃除する管理。
- push できるブランチを `git-remote-cage` で絞ることは、エージェントを 1 つずつ見分けて、そのエージェントが触ってよいブランチと突き合わせられるようになるまでは、しない（今は役割しか見分けられず、いくつものエージェントが並んで動くと、取り違えて正しい push を断りやすい）。
- `claude -p` を起動して管理する（stream-json の読み取り、resume）。
- dev が、作業の途中で自分だけでは決められない設計の判断に当たったときに、相談を上げる経路を作る。決めた方向（2026-11-29。ADR は作るときに書く）:
  - 相談は、タスクの状態で表す。dev は、タスクに問い、選択肢、自分の勧めを書き残し、タスクを「設計の相談待ち」にして、一度終わる。待つあいだ、セッションと sandbox を占めない。
  - 相談を受けるのは、まず auditor か planner である。決められれば、答えをタスクに書き、タスクを着手できる状態に戻す。ユーザーには相談しない。
  - auditor や planner だけでは決められないとき（ゴールや守りの範囲に関わるときなど）に、ユーザーに上げる。cage は、TUI の「人の判断が要るもの」と、外出先でも気づけるように GitHub（その PR へのコメントなど）で知らせる。
  - 答えが出たら、cage が、その答えを渡して dev の同じ会話を続けて起動する。
  - ADR-033 は、dev にタスクの口を渡さないと決めている。相談を書き残してタスクの状態を変える口を dev に渡すときは、その決定を改める。
  - auditor（Phase 7）と planner（Phase 8）ができるまでは、developer のプロンプトの「方針の相談」の draft の PR を、ユーザーのセッションが auditor の代わりに受け、要るときだけユーザーに上げる。
- stacked PR に対応する（`Depends-On`、親 PR がマージされたあとの再起動、コンフリクトへの対応）。済み: 1 つのタスクが `cage/<名前>/<番号>` のブランチで PR を積み、ready の head を PR ごとに持ち、developer が ready で終えた PR がすべて終わってからタスクを終える（[ADR-071](./adr/071.md)）。GitHub の stacked PR は auto-merge できないと分かり、今は使わない。base だけを積み、マージは auto-merge のまま（[ADR-074](./adr/074.md)）。残り: stack を使うなら、main 以外に向いた PR を gate が通しても、developer が付け替えて自分でマージできないようにする（main を更新できる者を絞るなど）。

完了条件: 着手できる状態にしたタスクから、PR が自動でできる。

## Phase 6: gate

- `cage/gate` の check run を出す。Rego で判定する（base、`Depends-On`、人の approve、CI、変更したファイル、本体に組み込む決まり）。proxy の宛先のポリシーの試作とレビューで分かったこと（ADR-020）を引き継ぐ。
- 停止の状態（D から受け取る）を反映する。
- `cage up` の起動時に、GitHub 側の設定を確かめる。
- yagihash/.github に、ruleset、auto-merge、auto-merge を有効にするワークフローを入れる（最初は手で PR を作る）。

完了条件: 条件を満たした PR だけが auto-merge される。

進み具合:
- 判定（`internal/gate`、`internal/policy`）: 済み（#54）。
- `cage gate`（PR を見回り、`cage/gate` の check を出す。`--once`、`--dry-run`）と、gate の App の ghmint のポリシー（#55）、auto-merge のワークフロー（#56）: 済み。
- `cage review`（reviewer を sandbox の中で起動する）と、reviewer の App の ghmint のポリシー（`.github/ghmint/cage-reviewer.rego`）。
- yagihash/.github の ruleset: main で `cage/gate`（gate の App に限る）と `ci-ok` を必須にし、承認の数の要件を 0 にした（yagihash/.github#132）。大事な場所に触らない PR は、reviewer の Approve で gate が通すと、auto-merge で入る。
- 残り: 止める信号の出どころ（Mac のテスト、scheduled workflow）。見回りをイベントに置き換えることは、下の「GitHub のイベントで動かす」でする。
- PR の大きさ（[ADR-041](./adr/041.md)）: 済み。コード（テストと docs を除く）の行数を、プロジェクトのポリシーの上限（cage 自身は 400）で止める。
  - 残り: 行数に加えて、コードの複雑さの増え方を見る。変えた関数の複雑さ（cognitive complexity など）を CI で測って gate に渡し、上限を超えたら止める。行数はレビューの手間を、複雑さは保守のしにくさを測るので、置き換えずに両方を見る（利用者と決めた方向、2026-11-29。ADR は作るときに書く）。ドキュメント（ADR）の重さは行数で測らず、1 つの ADR の決定の数などを regomark で見ることを考える。

## GitHub のイベントで動かす

Phase 5 の dispatcher のあとに作る。決めた方向（2026-11-29。ADR は作るときに書く）:

- gate、review、dispatcher の見回りを、GitHub の webhook のイベントで起こす形に置き換える。
  - gate: PR の更新、レビュー、check の完了で判定し直す。
  - review: `ci-ok` が通った、draft が外れた、レビューを頼まれた、で reviewer を起動する。
  - dispatcher: CI が終わった、レビューが出た、で dev の会話を続ける。dev は CI やレビューを自分で待たず、push したら一度終わる。待つあいだ、セッションと sandbox を占めない。PR が閉じたら、タスクの作業場所を片付ける。
- webhook は Cloudflare Worker で受け、App ごとの webhook secret の署名を確かめてから、キュー（Queues か Durable Object）にためる。cage は、キューを取りに行く。Mac にインターネットからの入り口を作らず、Mac が寝ているあいだのイベントもキューに残るので、起動し直したときの見回りが要らない。Cloudflare Tunnel で Mac が直に受ける案は、Mac の上の受け口に誰でも届き、寝ているあいだのイベントを失うので、採らない。
- イベントは合図として扱い、中身は信用しない。受けたら GitHub の API で今の状態を読み直して判断する（今の見回りの判定をそのまま使う）。イベントは、届かない、2 回届く、順番が入れ替わることがあるので、判定は何度やっても同じ結果になるようにする。
- キューに入る前に失われたイベントに備えて、ゆっくりした見回りを残すかは、作るときに決める。webhook secret を Cloudflare に置くことは、信頼する範囲に入れる。
- ADR に書くこと（#80 のレビューから）:
  - ADR-029 の「決まった間隔で見回る」と、dev が draft の PR で CI を待つことを、改める範囲として挙げる。design.md の同じ記述も直す。
  - `cage gate` を起動したときに、通した check を一度取り下げること（ADR-029）は残す。これは古い「通した」を防ぐためのもので、イベントの取りこぼしとは別だからである。
  - Cloudflare に置く秘密（App ごとの webhook secret と、cage がキューから取り出すための資格情報）を挙げ、偽のキューの中身や、繰り返し送られた中身で何が起きうるかを、イベントを合図として扱うことでどう抑えるかを書く。

## Phase 7: review（B）と auditor

- reviewer エージェントがレビューを投稿し、`needs_human` を gate に渡す。
- auditor エージェントが main をレビューし、タスクを作る。
- 決めた方向（2026-11-29。ADR は実装のときに書く）:
  - auditor は、タスクを積むほか、まだ着手していないタスクの順番を変え、保留にできる。開発の向きを直すためである。ユーザーのタスクは取り消さない。
  - reviewer の止めない指摘（ADR-031）は、`cage review` が決まった規則で読み取り、着手しない「候補」として状態 DB に入れる。auditor が、タスクにする、ほかのタスクにまとめる、捨てるを決める（それまでは、ユーザーのセッションが仕分ける）。決まった規則でそのままタスクにすると、もう済んだものや見た目だけのものまで着手される。
  - auditor が積んだタスクは、そのまま着手の対象になる。

完了条件: タスクの作成から、実装、レビュー、マージまでが人の手を介さずに回る。

## Phase 8: D と planner

- 指標を集める（main の CI、カバレッジ、ベンチマークなど。プロジェクトごとに拡張できる）。止めるルールを Rego で評価する。
- ゴールからのズレを LLM で判定する。
- 日報を作る。
- planner が `goals.md` からタスクを切り出し、依存関係を登録する。済み（[ADR-061](./adr/061.md)。`cage.yaml` の `planner`）。
- 決めた方向（2026-11-29。ADR は実装のときに書く）:
  - planner は、ゴール全体を一度に切り出さない。着手できるタスクが決まった数より少なくなったら起動され、goals.md、今の main、最近マージされた PR を見て、次の何個かを積む。先のタスクほど、前提の main が変わってゴールからずれるからである。
  - planner が積んだタスクは、そのまま着手の対象になる。止める仕組みは、着手の数の上限、D の止める条件、ユーザーの保留と取り消しである。

完了条件: ゴールの文書だけを与えれば開発が進み、日報で状況を確認できる。

## Phase 9: `cage setup`

- 対象リポジトリの選定、`cages/<project>/` の作成、yagihash/.github と各対象リポジトリへの PR を自動化する。
- 手動で行う作業の一覧を出す。

## Phase 10: Google Cloud

- `*.googleapis.com` への差し込み、ダミーの認証情報、`oauth2.googleapis.com/token` の横取りを作る。
- WIF と SA の impersonation でトークンを取得する。
