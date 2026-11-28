# ADR-021: cage-se は digest に署名し、鍵を作り直さない

## Status

Accepted

## Context

[ADR-004](./004-id-tokens-are-signed-in-the-secure-enclave.md) では、ID Token の鍵を Secure Enclave に置き、CryptoKit を使う Swift の補助バイナリ（`cage-se`）を Go の本体から呼ぶとした。Go の側は `crypto.Signer` を境目にする。作り始めるにあたって、`cage-se` と Go の本体の間の約束、鍵の置き場所、`cage-se` の見つけ方を決める必要があった。

- `crypto.Signer` の `Sign` は、メッセージではなくハッシュしたあとの digest を受け取る。CryptoKit の `signature(for:)` に `Digest` を渡すと、もう一度ハッシュせずにそのまま署名する。手元の Secure Enclave で、Go の `ecdsa.VerifyASN1` で検証できることを確かめた。
- 鍵の blob はマシンに 1 つで、どのプロジェクトからも使う。プロジェクトの実行時データは、これまで `~/.local/share/cage/<project>/` に置いていた。この配置では、`keys` という名前のプロジェクトが鍵の置き場所とぶつかる。
- 公開した JWKS に載っている鍵を作り直すと、それまでに発行した ID Token が検証できなくなり、ghmint などの検証する側の設定も直す必要が出る。

## Decision

- `cage-se` は、SHA-256 の digest（32 バイト）を標準入力から受け取って署名する。メッセージは受け取らない。署名は r‖s で返し、Go の側で ASN.1 DER に直す。
- Go の側は、`cage-se` が返した署名を、`cage-se` が返した公開鍵で検証してから使う。報告した公開鍵と違う鍵で署名する、壊れた補助バイナリを見つけるためである。公開鍵も同じ補助バイナリから受け取るので、自分の鍵を報告してその鍵で署名する、すり替えた補助バイナリはここでは見つけられない。
- Go の側は、`cage-se` を空の環境変数で呼び、出力の大きさに上限を設け、時間を区切る。
- 鍵は作り直さない。`cage-se` は blob を `O_EXCL` と `O_NOFOLLOW` で作り、ファイルがあれば失敗する。Go の側も、blob（壊れたリンクも含む）があれば `cage-se` を呼ばずに止める。鍵を入れ替えるときは、別の名前の blob を作る。
- マシン全体で共有するもの（鍵の blob など）と、プロジェクトの実行時データを、ディレクトリで分ける。鍵は `~/.local/share/cage/keys/`、プロジェクトは `~/.local/share/cage/projects/<project>/` に置く（`XDG_DATA_HOME` があればそれに従う）。どちらも、自分の持ち物でないディレクトリや、持ち主以外が読み書きできるディレクトリは使わない（`--blob` で場所を指定したときも同じ。ただし `--blob` では、blob のすぐ上のディレクトリだけを確かめる。場所を選んだ人が、その上の安全を受け持つ）。blob そのものも、自分の持ち物の普通のファイルで、他人が読めないものに限る。`projects/` もこの決まりで確かめる。その上の `~/.local/share/cage` は、自分の持ち物で、他人が書き込めないことだけを確かめる（`0755` は通す。他人が書き込めなければ、`keys/` や `projects/` をすり替えられないからである）。古い場所（`~/.local/share/cage/<project>/`）からの移行は作らない。この配置に変えたのは、cage を一度もリリースしていないときで、古い場所のデータを持つ利用者はいないからである。置き場所は [internal/layout](../../internal/layout/) が持つ。
- `cage-se` は、環境変数 `CAGE_SE`（絶対パスに限る）、`cage` と同じディレクトリ、PATH の順に探す。

## Alternatives

- `cage-se` にメッセージを渡して、CryptoKit にハッシュさせる案。Go の `crypto.Signer` の形に合わず、JWT のライブラリなどと組み合わせられない。採用しない。
- プロジェクトの実行時データの場所は変えず、`keys` などの名前をプロジェクト名に使えないようにする案。マシン全体のものを足すたびに、使えない名前が増える。採用しない。
- `cage key create` に、すでにある鍵を上書きするフラグを付ける案。うっかり実行すると、公開した JWKS の鍵が使えなくなる。採用しない。

## Consequences

- 鍵を入れ替える手順（新しい blob を作り、JWKS に両方を載せ、古い鍵を外す）は、別に作る必要がある。
- `CAGE_SE` や PATH を書き換えられる人は、別の補助バイナリを呼ばせられる。その補助バイナリは自分の鍵で署名でき、cage の手元の検証では止まらない。ただし、その鍵は公開した JWKS に載っていないので、ID Token は検証する側（ghmint など）で拒否される。JWKS に載せる鍵は PR で入れるので、`cage key show` が出した kid を、PR の前に確かめる必要がある。
- `cage-se` の署名は、CI の macOS のランナーには Secure Enclave がないので、CI では試せない。手元の Mac で試す（[internal/identity/se_test.go](../../internal/identity/se_test.go) の `CAGE_SE_TEST`）。

## Not decided here

- 鍵を入れ替える周期と、漏れたときに失効させる手順（ADR-004 から引き続き）。
