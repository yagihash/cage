# ADR-022: ID Token は短い期間だけ有効にし、JWKS には鍵を足すだけにする

## Status

Accepted

## Context

[ADR-004](./004-id-tokens-are-signed-in-the-secure-enclave.md) では、cage が Secure Enclave の鍵で ID Token に署名し、JWKS を GitHub Pages で公開するとした。ID Token は、ghmint に渡して GitHub App のトークンと引き換える。

- ID Token が漏れると、有効な間は、それを持つ人が cage として ghmint にトークンを求められる。
- JWKS から鍵を外すと、その鍵で署名した ID Token は検証できなくなる。複数のマシンの鍵や、入れ替えの途中の新旧の鍵が、同じ JWKS に並ぶ。
- cage はほかの人も使えるパーツなので、issuer（JWKS を公開する場所）は使う人ごとに違う。

## Decision

- ID Token の有効期間は短い定数にし、設定にしない。ghmint との 1 回のやりとりのために発行して、使い捨てる。`jti` は毎回ランダムにする。
- クレームは、GitHub Actions の OIDC と同じ意味のものは同じ名前にする（`repository`、`repository_id`、`repository_owner`、`repository_owner_id`）。cage だけのものは `cage_` で始める。`sub` は、署名したマシンの鍵の kid（Secure Enclave の公開鍵の RFC 7638 thumbprint）にする。`sub` は「どのマシンから来たか」だけを示し、何のためのトークンかは `cage_role` や `repository` などのほかのクレームで判断する。検証する側は、`sub` がヘッダーの kid と同じかを確かめる。JWKS に複数のマシンの鍵が並ぶと、あるマシンが自分の鍵で署名しながら、別のマシンの kid を `sub` に書けてしまうからである。役割は小文字の英数字とハイフン、リポジトリは GitHub が名前に許す文字に限る。リポジトリの名前は、GitHub が返す名前（大文字と小文字、リネームや移管のあとの名前）にそろえる。
- issuer は cage に埋め込まず、使う人が渡す。https の URL に限る。`aud` は、cage のトークンを引き換える ghmint（`https://sts.yagihash.dev`）を既定値にし、差し替えられるようにする。issuer と違って、既定値のまま別の ghmint に渡しても、その ghmint が `aud` を確かめて拒否するので、間違ったトークンが通ることはないからである。
- `cage jwks export` は、すでにある JWKS に鍵を足すだけにし、鍵を置き換えたり消したりしない。鍵を外すのは、JWKS を直接編集する PR で行う。cage が作れない鍵（ES256 の P-256 でないもの、kid が RFC 7638 の thumbprint でないもの、曲線の上にない点）が入った JWKS は、書き出さずに止める。
- リポジトリの ID を調べるときは、認証なしで GitHub の API を呼ぶ。ユーザーの資格情報を使わない（[ADR-012](./012-agents-get-only-what-cage-provides.md) の考え方と同じく、cage の中に人の資格情報を持ち込まない）。

## Alternatives

- 有効期間を設定にする案。長くすると、漏れたときの被害の期間が延びる。cage は毎回発行できるので、長くする理由がない。採用しない。
- `cage jwks export` が、このマシンの鍵だけの JWKS を書き出す案。ほかのマシンの鍵や、入れ替え中の古い鍵を消してしまい、それで署名した ID Token が検証できなくなる。採用しない。
- issuer の既定値を cage に入れる案。ほかの人が使うと、知らずに作者の issuer で ID Token を発行してしまう。採用しない。
- `sub` に、役割とリポジトリ（と、その変わらない ID）を入れる案。GitHub Actions では、GitHub という第三者が `sub` の中身を保証するので、名前の再利用に備えて ID を入れる意味がある。cage の ID Token は cage 自身が署名するので、鍵を持つ人は `sub` に何でも書ける。ID を入れても、その正しさは誰も保証しない。採用しない。
- 鍵の kid とは別に、マシンの識別子（ハードウェアの UUID など）を入れる案。Secure Enclave に由来せず、ほかのプロセスからも読めて、偽れる。kid なら、そのマシンの Secure Enclave の鍵でしか、その kid で検証できる署名を作れない。採用しない。

## Consequences

- ghmint などの検証する側は、`aud`、`sub`、`repository_id` などを自分のポリシーで確かめる必要がある。cage は、誰に向けたトークンかを検証しない。
- 使わなくなった鍵は、人が PR で JWKS から外すまで残る。
- private なリポジトリの ID は、認証なしでは調べられないので、渡してもらう必要がある。
- 実装は [internal/identity](../../internal/identity/) にある。

## Not decided here

- 宛先のリポジトリを特定できない通信のための、プロジェクト全体の ID Token のクレーム（`cage_project`、`repositories`）。Phase 3 で決める。
- 鍵を入れ替える周期と、漏れたときに失効させる手順（ADR-004 から引き続き）。
