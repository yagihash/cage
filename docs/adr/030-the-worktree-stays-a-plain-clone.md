# ADR-030: エージェントの作業場所は、ふつうの clone のままであることを確かめ続ける

## Status

Accepted
Partly replaced by ADR-034

## Context

エージェントは、sandbox の中で、作業場所（worktree）の git を使う。git が `.git` に objects、refs、index、`HEAD` を書けなければ、fetch もコミットもできない（[ADR-026](./026-agents-start-with-only-what-cage-sets.md)。v0.1.3 では、`.git` の全体を書けなくしたために、developer が動けなくなった）。

一方で、エージェントが `.git` や作業場所を細工すると、誰かが sandbox の外でそこに git を実行したときに、エージェントの決めたコマンドが動く。sandbox の外で git を実行するのは、cage 自身（`cage review` が reviewer の作業場所に最新のコミットを checkout する、[ADR-029](./029-the-gate-passes-on-the-reviewers-and-the-users-approvals.md)）、ユーザー、ユーザーのエディタ（VS Code は、入れ子のリポジトリも自分で見つけて `git status` を実行する）である。道はいくつもある。

- `.git/config` の `core.fsmonitor` などに書いたコマンドは、`git status` で動く。
- `.git/commondir` は、config、hooks、objects を、ほかのディレクトリから読ませる。`.git/modules/`、`.git/worktrees/` も、それぞれ自分の config と hooks を持つ。
- 途中の rebase（`.git/rebase-merge/` など）の todo の `exec` の行は、`git rebase --continue` で動く。
- `.git` が壊れていると（`HEAD` が読めないなど）、git はそれをリポジトリと見なさず、作業場所のいちばん上を bare リポジトリとして読み、なければ上のディレクトリのリポジトリを探す。作業場所のいちばん上に `HEAD`、`objects/`、`refs/`、`config` を置けば、その `config` が使われる。GMO Flatt Security の RyotaK が、Google Cloud の Looker で、この形の攻撃を示している（[Remote Command Execution in Google Cloud with Single Directory Deletion](https://flatt.tech/research/posts/remote-command-execution-in-google-cloud-with-single-directory-deletion/)、2026-03-23）。そこでは `.git` を消す API の不備が入り口で、作業場所に置いた `config` の `core.fsmonitor` が、次の `git status` で動いた。cage では、エージェントが `.git/HEAD` を書けるので、`.git` を消さなくても同じことが起きる。
- 作業場所の下の `sub/.git` や、bare リポジトリの形をしたディレクトリも、そこで git を実行すればリポジトリになる。
- 大文字と小文字を区別しない APFS では、`.git/Rebase-Merge` は `.git/rebase-merge` と同じディレクトリである。

書けない場所を Claude Code の deny の規則で並べるだけでは、これらを全部はふさげない。deny の規則は決まったパスにしか効かず、`.git` そのものを断ると `.git` の下の全体を断ることになる（実機で確かめた）。

## Decision

- ADR-026 の「worktree の中でも、開いた人の手元で動く設定（`.git/` の config と hooks、…）への Edit は、deny の規則で断る」を、次のように置き換える。`.git/` の全体は断らない。git が objects、refs、index、`HEAD` を書けるようにするためである。`.git/` の中で deny の規則で断るのは、git にコマンドを動かさせる場所や、ほかの場所の config や hooks を読ませる場所のうち、分かりやすいもの（`config`、`hooks/`、`commondir` など。一覧は [internal/agent](../../internal/agent/) にある）だけにする。`.git` そのものは deny の規則に書かない（`.git` の下の全体を断ることになる）。作業場所のいちばん上の `HEAD` への Edit も断り、起動のときにそれがあれば断る。git は `HEAD` のないディレクトリをリポジトリと見なさないので、`.git` が壊れても、作業場所そのものが bare リポジトリにならない。守りの本体は、次の確かめである。
- cage は、作業場所が「ふつうの clone のまま」であることを、決まった規則で確かめる（[internal/gitcheck](../../internal/gitcheck/)、`cage agent check`）。確かめは、ファイルを読むだけで、git を含めて何も実行しない。作業場所は細工されているかもしれないからである。確かめは、許すものを並べる形にする（断るものを並べる形にしない）。
  - `.git` が、シンボリックリンクでもファイルでもない、ディレクトリである。
  - `.git` の下にあるのは、clone が持つ名前だけで、シンボリックリンクがない。名前は大文字と小文字を区別して比べる。
  - `HEAD` が、ブランチかコミットを指している。
  - `.git/config` には、`git clone` が書く設定だけがある。include も断る。
  - 作業場所の下に、ほかの `.git`（大文字と小文字によらない）も、bare リポジトリの形のディレクトリもない。作業場所の外のディレクトリや、`.git` の中（大文字と小文字によらない）を指すシンボリックリンクも断る（作業場所の、`.git` でない場所を指すものの先は、確かめの中で見ている）。`.git` の `refs/`、`logs/`、`objects/` の下にも、`.git` も bare リポジトリの形のディレクトリもない。読めないディレクトリがあれば、それも断る（git は、名前を知っていれば読めなくてもたどれる）。
- 確かめるのは、次のときである。
  - エージェントを起動する前（`cage agent run`）。通らなければ起動しない。
  - エージェントが Bash や編集のツールを使うたび（Claude Code の PostToolUse の hook）。通らなければ、終了コード 2 で、エージェントに何がおかしいかと、元に戻すように伝える。hook は sandbox の外で動くので、hook が実行するのは cage 自身の `cage agent check` だけにする。
  - エージェントが終わったとき。通らなければ、そこで sandbox の外の git を実行しないように知らせ、`cage agent run` は失敗で終わる。
  - `cage review` が reviewer の作業場所を checkout する前。通らなければ checkout しない。
- 作業場所では、sandbox の外で git を実行しない。ユーザーも、エディタ（VS Code の git の機能など）もである。作業場所は、エージェントが書ける、信用しない場所として扱う。
- 守りの本体は、cage 自身が sandbox の外で作業場所に git を実行するとき（`cage review` の checkout）の git の呼び方である（下の項目）。それだけで安全になるようにし、確かめには頼らない。
- 確かめは、気づくためのものであり、守りではない。git がリポジトリと見なす形は多く（リンク、大文字と小文字、入れ子、bare、`.git` の中）、ファイルの形を確かめるだけで全部をふさぐことはできないからである。確かめをすり抜ける形が見つかったら、確かめに足す。ただし、それは守りの穴ではなく、気づくための網の目を細かくすることとして扱う。エージェントが裏に残したプロセス（`nohup` や `setsid`）は、終わったときの確かめのあとにも作業場所を書き換えられる。
- cage が sandbox の外で作業場所に git を実行するときは、git の場所を決めて渡す（`GIT_DIR`、`GIT_WORK_TREE`、`GIT_CEILING_DIRECTORIES`、`safe.bareRepository=explicit`）。ユーザーとシステムの設定を読まず、hooks、fsmonitor、ssh のコマンドを止め、`.git/config` に clone が書く設定のほかがあれば実行しない（[ADR-028](./028-each-task-works-in-its-own-shared-clone.md)、[internal/cli](../../internal/cli/)）。確かめをすり抜けたものがあっても、上のディレクトリのリポジトリや、作業場所の中のほかのリポジトリで git が動かず、エージェントの決めたコマンドも動かないようにするためである。
- エージェントの git は、新しいブランチに上流を設定しない（`branch.autoSetupMerge=false` を、リポジトリの設定より強い形で渡す）。上流は `.git/config` に書かれ、書けないので、ブランチと index だけができて `HEAD` が動かないまま失敗するからである。
- エージェントは、`.git` の書けない場所を使う git の操作をできない。rebase、`git am`、いくつものコミットの cherry-pick と revert、上流のブランチの設定（`--track`、`git branch -u`、`git push -u`、`gh pr checkout`）である。main を取り込むときは、rebase ではなく merge にする。

## Alternatives

- deny の規則に、危ない場所を足し続ける案。上に並べたとおり道が多く、壊れた `HEAD`、入れ子のリポジトリ、大文字と小文字の違いは、決まったパスの deny では防げない。採用しない。
- 確かめを、ユーザーが sandbox の外で作業場所に git を実行しても安全にする守りとして、穴が見つかるたびに直し続ける案。#60 のレビューで、穴を 1 つふさぐたびに次の形が見つかり、終わらなかった。採用しない。作業場所では sandbox の外で git を実行しないと決め、確かめは気づくためのものにする。
- 確かめを、起動と終わりのときだけにする案。エージェントの途中の細工に、終わるまで気づけない。PostToolUse の hook で Bash のたびに確かめる。
- 確かめの中で git を使う案（`git fsck`、`git config --list` など）。細工された作業場所で git を実行することになり、確かめそのものが入り口になる。ファイルを読むだけにする。

## Consequences

- ユーザーは、エージェントの作業場所を、sandbox の外の git やエディタで開いてはいけない。開けば、確かめをすり抜けた細工が動きうる。
- エージェントが `.git` を細工すると、ふつうは次の Bash のあとにエージェント自身に伝わり、終わったときにユーザーに伝わる。裏に残したプロセスが終わったあとに書き換えたものは、次の起動か checkout で断られるまで、誰にも伝わらない。そのあいだに、ユーザーやエディタが sandbox の外で git を実行すると、守れない。エージェントのプロセスを、終わるときにまとめて止めるかどうかは、ここでは決めない。
- 確かめは、作業場所の全体をたどるので、Bash のたびに少し時間がかかる。
- clone が持つ名前の一覧にないものを git の新しい版が作るようになったら、確かめが断る。そのときは、一覧に足す前に、その名前で git が何を読むかを確かめる。
- 確かめは、Claude Code の hook が動くことに頼る。hook が動かなくても、起動と終わりのときの確かめは残る。
