# ADR-027: proxy は Upgrade を通さず、内側のアドレスを広く判定する

## Status

Accepted

## Context

[ADR-017](./017-the-proxy-never-passes-what-it-cannot-read.md) は、proxy が読めない通信を素通しせず、内側のアドレスには接続しないと決めた。見直して、次のことが分かった。

- WebSocket などの Upgrade は、`101` のあとに両側のバイトをそのまま流すだけになる。`httputil.ReverseProxy` はそれを中継するので、中身は読めず、アクセスログにも残らない。gh、git、Claude Code の API の通信は Upgrade を使わない。
- 内側のアドレスの判定（`netip` の分類と、いくつかの範囲）を、次のアドレスが素通りした。
  - IPv6 に IPv4 を埋め込む形式。NAT64 の `64:ff9b::/96`（`64:ff9b::7f00:1` は `127.0.0.1`）、6to4 の `2002::/16`、Teredo の `2001::/32`、IPv4-compatible の `::/96`、SIIT の `::ffff:0:0:0/96`。NAT64 と DNS64 のある環境（iPhone のテザリングなど）では、実際に IPv4 の宛先に届く。
  - 公開のインターネットの宛先ではない特殊用途の範囲（site-local の `fec0::/10`、文書用、ベンチマーク用、ORCHID など）。
  - LAN の機器のグローバル IPv6 アドレス、この Mac 自身のグローバルなアドレス（`0.0.0.0` や `::` で待ち受ける手元のサービスに届く）。範囲の表では塞げない。

## Decision

- Upgrade を求めるリクエスト（`Upgrade` ヘッダーか、`Connection` に `upgrade` を含むもの）は、中継する前に `403` で拒否し、アクセスログに残す。CONNECT のトンネルの中でも、平文の http でも同じにする。
- 内側とみなすアドレスを、次のように広げる。`allow_internal` に明示したものは、これまでどおり通す。
  - IANA の Special-Purpose Address Registry（IPv4 と IPv6）で「Globally Reachable」が False の範囲を、そのまま表にする。廃止された範囲（site-local、ORCHID、6to4 relay anycast）も入れる。
  - IPv4 を埋め込む形式は、埋め込まれた IPv4 を取り出して、同じ判定に掛け直す。内側の IPv4 を埋め込んだものだけを拒否し、NAT64 での公開の宛先への通信は止めない。Teredo は、サーバーとクライアントの両方を確かめる。
  - この Mac のインターフェースのアドレスと、そのリンクのプレフィックスに入る宛先を、内側とみなす。ネットワークは変わるので、短い間（2 秒）ごとに読み直す。ただし、IPv4 で /16、IPv6 で /48 より広いプレフィックスは、リンクとはみなさない（VPN の広い経路で、インターネット全体が内側にならないようにする）。

## Alternatives

- Upgrade を例外として通し、ADR-017 に書く案。通した先の中身は読めず、ログにも残らない。今は要るものがないので、採用しない。要るものが出たら、宛先を限って通すことを考える。
- IPv4 を埋め込む形式をまとめて拒否する案。NAT64 の環境では、IPv4 しかない公開の宛先に届かなくなる。採用しない。

## Consequences

- WebSocket を使うツールは、proxy の先で動かない。
- ルーターの WAN 側のアドレス（hairpin NAT で、ルーターの管理画面やポート転送の先に届くことがある）は、手元からは確実に分からないので、塞げない。
- 公開のアドレスを持つリンク（公開の IPv4 を直接持つ回線など）では、同じリンクの公開のアドレスにも届かなくなる。
- 実装は [internal/proxy/internal.go](../../internal/proxy/internal.go) と [internal/proxy/proxy.go](../../internal/proxy/proxy.go)、テストは [internal_test.go](../../internal/proxy/internal_test.go) にある。
