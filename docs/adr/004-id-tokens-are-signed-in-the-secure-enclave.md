# ADR-004: ID Token は Secure Enclave の鍵で署名し、JWKS は GitHub Pages で公開する

## Status

Accepted

## Context

cage は、ghmint（と将来は Google Cloud の Workload Identity Federation）に渡す ID Token を自分で発行する。cage は 24 時間動き続けるので、`gcloud auth login` のように期限が切れるセッションには頼れない。一方で、サービスアカウントの鍵のような、長く使える秘密情報をローカルに置くのも避けたい。

macOS で Secure Enclave の鍵を使う方法を調べた。

- Security.framework で鍵を Keychain に保存する方式（cgo や、smallstep の mackms など既存の Go ライブラリも含む）は、`keychain-access-groups` などの entitlement、プロビジョニングプロファイル、`.app` 化が要る。`go build` で作っただけのバイナリでは動かない。
- CryptoKit の `SecureEnclave.P256.Signing.PrivateKey` の `dataRepresentation`（鍵を Secure Enclave の外で使えない形に包んだ blob）をファイルに保存する方式は、entitlement が要らない。age-plugin-se がこの方式で Homebrew から配布されている。Apple はこの使い方を、文書化されていない実装の詳細に依存するとしている。

## Decision

- ID Token は、マシンごとの Secure Enclave の鍵で ES256 で署名する。kid は公開鍵の RFC 7638 thumbprint にする。
- 鍵の生成、公開鍵の出力、署名は、CryptoKit を使う Swift の補助バイナリが担う。鍵は blob をファイルに保存する。Go の本体は cgo を使わず、補助バイナリを呼ぶ。
- 鍵は、署名のたびにユーザーの操作（Touch ID など）を求めない設定にする。最初のログインのあとは、画面がロックされていても使えるようにする。
- Go の側は `crypto.Signer` を境目にして、鍵の実装を差し替えられるようにする。
- JWKS と OIDC discovery の文書は、cages リポジトリの GitHub Pages に静的ファイルとして置く。issuer はその URL にする。鍵の追加と入れ替えは PR で行う。
- ID Token のクレームには、リポジトリの識別子（名前と ID）、役割、動いているホストを入れる。クレーム名は GitHub Actions の OIDC に合わせる。

## Alternatives

- Keychain に保存する方式。他のプロセスから鍵を使えないように強制できるが、Apple Developer Program、`.app` 化、配布の手間がかかる。今は採用しない。
- JWKS を cage 自身が配信し、Cloudflare Tunnel で公開する案。手元のマシンが止まると検証もできなくなり、トンネルの運用も増える。採用しない。

## Consequences

- blob はコード署名に結び付かない。同じユーザーのプロセスなら、blob を読めれば署名できる。エージェントには blob の置き場所を読ませてはならない（[ADR-007](./007-agents-run-inside-the-claude-code-sandbox.md)）。
- 再起動のあと、一度もログインしていない間は署名できない。cage は LaunchAgent にせず、ログインしたユーザーが起動し直す。
- 将来の macOS で blob の扱いが変わったら、Keychain の方式に移る必要がある。
- cage のビルドには、macOS で Swift の補助バイナリをビルドする工程が加わる。

## Not decided here

- 鍵を入れ替える周期と、漏れたときに失効させる手順。
