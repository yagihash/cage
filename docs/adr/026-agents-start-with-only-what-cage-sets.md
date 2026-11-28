# ADR-026: エージェントは、cage が決めた設定と環境変数だけで起動し、読めるのは許した場所だけにする

## Status

Accepted

## Context

[ADR-012](./012-agents-get-only-what-cage-provides.md) では、ホーム全体の読み取りを禁止し、cage が用意したものだけをエージェントに使わせるとした。Phase 3 の確かめ（sandbox の中の Claude Code）で、次のことが分かった。

- sandbox は、Claude Code を起動したシェルの環境変数を、そのまま引き継いだ。ssh-agent、cmux、Claude Code のメッセージの Unix ソケットは、パスが見えても接続を拒否された。
- ホームの外にある、利用者の一時ディレクトリ（`/var/folders/<…>/`）と `/private/tmp` は読めた。そこに、cmux の computer use の認証ファイルがあった。
- `/` 全体の読み取りを禁止して、システムのディレクトリだけを許可しても、gh と git は動いた。
- sandbox の中のコマンドの `TMPDIR` は、Claude Code の `CLAUDE_CODE_TMPDIR` の下になる。ただし、パスが長いと（59 文字で起きた。20 文字では起きなかった）、利用者のすべての Claude Code のセッションが共有する `/tmp/claude-<uid>` に戻る。Claude Code はこの下に Unix ソケットを作るので、パスの長さの制限があると考えられる。
- settings.json の `env` は、Claude Code 本体にも効く。`HOME` を変えると、Claude Code のログインが壊れた。
- `/usr/bin/git` などの macOS の版は `xcrun` を通り、利用者の一時ディレクトリにキャッシュを書こうとする。
- Read と Edit のツールは sandbox の対象外である。範囲は、許可の規則だけで決まる（下の `dontAsk` の決まり）。`permissions` では禁止が許可より強いので、ホーム全体を禁止すると、ホームの下の worktree まで読めなくなる。

## Decision

- エージェントは `cage agent run --config agent.yaml --role <role>` で起動する。設定は、cage の側の設定（`agent.yaml` と `proxy.yaml`）から、起動のたびに作り直す。生成したものは `<data_dir>/agent/<role>/` に置く（`agent.yaml` の `data_dir`。既定は `agent.yaml` のディレクトリ。cages リポジトリに `agent.yaml` を置くときは、git の外の `~/.local/share/cage/projects/<project>` を指す）。生成したものを手で編集しても残らない。変えたいことは、cage の側の設定に足す。設定を作るだけのコマンドは作らない。中身は `--dry-run` で確かめる。
- Claude Code には、cage が決めた環境変数だけを渡す（`HOME`、`USER`、`LOGNAME`、`TERM`、`LANG`、`COLORTERM`、`PATH`（エージェント用の `bin/` と固定の並び）、役割のポートを指す `HTTPS_PROXY`、`NODE_EXTRA_CA_CERTS`、`CLAUDE_CODE_TMPDIR`）。起動したシェルの環境変数は引き継がない。`HOME` は変えない。
- sandbox の読み取りは、`/` 全体を禁止し、許した場所だけにする。許すのは、システムのディレクトリ（`/usr`、`/bin`、`/sbin`、`/System`、`/Library`、`/opt/homebrew`、`/etc`、`/private/etc`、`/dev`、`/bin/sh` がシェルを選ぶリンクのある `/private/var/select`）、worktree、エージェント用の git の設定と gh の設定、CA の証明書、一時ディレクトリ、`agent.yaml` の `allow_read`、エージェント用の `hooks/` と `bin/`、cage の実行ファイルそのもの（起動したときのパスと、リンクをたどった先）である。`bin/` には cage を指す `git-remote-cage` のリンクだけを置き、cage を入れたディレクトリは開かない。書き込みは、worktree、gh の設定、一時ディレクトリ、エージェント用の `cache/` だけにする。
- sandbox の `allowLocalBinding` は有効にしない。有効にすると、テストが 127.0.0.1 で待ち受けられるようになるが、sandbox の外で動いている手元のほかのサービスにも、エージェントからつながるようになった（実機で確かめた）。役割ごとのポートの分離（ADR-023）が崩れる。ポートを開くテストは、sandbox の中では失敗するので、CI と sandbox の外の reviewer で確かめる。
- Read、Edit、Write、Grep、Glob の道具は、sandbox の中ではなく Claude Code の中で動き、許可の規則だけがその範囲を決める。許可のモードは `dontAsk`（allow の規則に合わないものは、聞かずに断る）にする。allow の規則は、Bash（sandbox が範囲を決める）、sandbox が Bash に読ませる場所への Read、worktree の中への Edit だけにする。`-p` で起動したエージェントには答える人がいないので、何も聞かない形にする（`acceptEdits` では、つないだ Bash のコマンドが承認待ちで止まった）。worktree の中でも、開いた人の手元で動く設定（`.git/` の config と hooks、`.claude/`、`.vscode/`、`.idea/`）への Edit は、deny の規則で断る（Claude Code 自身も、allow の規則があってもこれらを断り、リンクの先が外を指すシンボリックリンクの読み書きも断ることを、実機で確かめた。cage はそれに頼らない）。`.git/` の中で断るのは、誰かが sandbox の外でそこに git を実行したときに、コマンドを動かすもの、またはほかの場所の config や hooks を読ませるものにする。`config`、`config.worktree`、`hooks/`、`commondir`（common dir をほかの場所にする）、`modules/` と `worktrees/`（それぞれの config と hooks を持つ）、`rebase-merge/`、`rebase-apply/`、`sequencer/`（途中の rebase などの todo に、`exec` の行を書ける）、`info/attributes` である。`.git/` 全体は断らない。Claude Code は Edit の deny の規則を sandbox の書き込みの禁止にも使うので、全体を断ると、git が objects、refs、index、`HEAD`、`FETCH_HEAD` を書けず、fetch もコミットもできなくなる（v0.1.3 で起きた）。`.git` そのものも、deny には書かない（下の全体の禁止として扱われる）。下に断る場所があるので、sandbox は `.git` の名前を変えることも断る（実機で確かめた）。起動のとき、worktree の `.git/commondir` があれば断る。エージェントの git は、新しいブランチに上流を設定しない（`branch.autoSetupMerge=false` を、リポジトリの設定より強い環境変数の `GIT_CONFIG_COUNT` で渡す）。上流は `.git/config` に書かれるので、設定しようとすると、ブランチと index だけができて HEAD が動かないまま失敗するからである。規則に書くパスに、パターンとして読まれる文字（`*`、`[` など）があれば、起動を断る。`auto` のモードは採用しない。判定の仕組みが、worktree の外の読み取りや書き換え（`~/.zshrc` など、sandbox の外で効くもの）を通しうるからである。
- ツールのキャッシュは、worktree（タスク）ごとの `<data_dir>/agent/<role>/cache/<worktree>/` に置き、同じタスクの起動をまたいで残す。タスクどうしでは共有しない（あるタスクのエージェントが、共有のモジュールのキャッシュを通して、ほかのタスクのビルドを変えられないように。ADR-028）。利用者のホームのキャッシュは、sandbox の中で書けず、共有もしない。Go は `GOPATH`、`GOMODCACHE`、`GOCACHE` をそこに向け、`GOFLAGS=-modcacherw` で消せるようにする。staticcheck の `STATICCHECK_CACHE` も、そこに向ける（macOS の Go の道具は `XDG_CACHE_HOME` を見ないので、道具ごとの変数を足していく）。
- worktree の `.git/objects/info/alternates`（`git clone --shared` の土台の objects、ADR-028）の先（git と同じく 5 段までたどる）が、worktree か `allow_read` に入っていなければ、起動を断り、足す場所を示す。sandbox が開けない場所（一時ディレクトリなど）なら、そう示す。`.git` がファイルの worktree（`git worktree add`）は断る。cage は alternates を確かめるだけで、読める場所を自動では足さない。alternates はエージェントが書けるファイルなので、自動で足すと、エージェントが次の起動で読める場所を広げられてしまう。
- 一時ディレクトリは、起動のたびに `/private/tmp/cage.XXXX` を作り（0700）、`CLAUDE_CODE_TMPDIR` にし、終わったら消す。cage のデータの置き場所はパスが長すぎるので使わない。
- `PATH` は Homebrew を先にする（`xcrun` を通らない git を使う）。
- Read と Edit のツールは、allow の規則に合わないものを断る（`dontAsk`）。そのうえで、とくに大事な場所（`~/.ssh`、`~/.config`、`~/.aws`、`~/.gnupg`、`~/Library`、`~/.claude`、鍵の置き場所、CA とログの置き場所、`~/.netrc`、`~/.git-credentials`）は、`permissions.deny` で拒否する。対話の画面で worktree の外を読む許可を求められても、許可しない。

## Alternatives

- 設定を作るだけのコマンド（`cage agent-config`）を別に作る案。起動まで含めないと、環境変数の持ち込みを防げない。中身を見る用事は `--dry-run` で足りる。今は作らない。
- 読み取りを、ホーム、利用者の一時ディレクトリ、`/private/tmp` を挙げて禁止する案。挙げていない場所（`/Volumes` や `/opt` の下の設定など）は読める。ADR-012 で退けた「挙げて禁止する」形に近い。採用しない。
- sandbox の中の `HOME` をエージェント用の場所に変える案。Claude Code 本体のログインが壊れる。採用しない。
- Read と Edit のツールで、ホーム全体を禁止する案。ホームの下の worktree まで読めなくなる。採用しない。

## Consequences

- 生成する設定はエージェントから読めない（`agent/<role>/settings.json` は許した場所に入らない）。
- エージェントの git の hook は、cage が用意したもの（`core.hooksPath`）だけになり、対象リポジトリの `.git/hooks` やリポジトリが決めた hook は動かない（ADR-012。秘密情報を検査する hook なども、cage の用意するものに加える）。
- ツールが新しい場所を読む必要が出たら、`allow_read` に足す。足さない限り読めない。
- Go などのツールが、ホームの下の設定を読もうとして警告を出すことがある（Go のテレメトリ）。ツールチェーンを mise で入れ直すときに片づける。
- Read と Edit のツールの守りは、allow の規則（sandbox が Bash に読ませる場所と、worktree）と、挙げた場所の拒否に頼る。対話の画面で起動しても、規則に合わないものは聞かれずに断られる。
- `cage agent run` が対話の画面を開いているあいだ、Ctrl-C は Claude Code が受け取る。cage は、SIGTERM と SIGHUP を Claude Code に渡し、終わるのを待ってから一時ディレクトリを消す。
- 対話の画面で人が `!` を付けて打つコマンドは、sandbox の外で、利用者の権限で動く（試しのセッションで、ホームの下のファイルが読めた）。閉じ込めの対象は、エージェントがツールで実行するものである。
- 生成する設定の置き場所が、worktree や `allow_read` の下に入るときは起動しない（エージェントが自分の設定を書き換えられるため）。`allow_read` に、ホームやその上、一時ディレクトリ、守る場所と重なるものは書けない。役割のポートは `127.0.0.1` に限る。
- 実装は [internal/agent](../../internal/agent/) にある。
