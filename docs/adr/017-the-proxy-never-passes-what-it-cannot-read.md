# ADR-017: proxy は読めない通信を通さず、ポリシーが見る宛先と実際の宛先を一致させる

## Status

Accepted

## Context

proxy は全 HTTPS 通信を中継して復号し、ポリシーで判定し、ボディまで記録する（[ADR-005](./005-the-proxy-intercepts-all-https-traffic.md)）。CONNECT を受けた proxy は、本来はトンネルの中身を知らない。中身が TLS でなければ、proxy は何も読めないまま中継することになる。

TLS の SNI、HTTP の Host ヘッダー、CONNECT の宛先は、それぞれクライアントが自由に書ける。食い違っていると、ポリシーが判定した宛先と、実際に通信する相手がずれる（domain fronting など）。

proxy は、トークンを差し込み、通信の中身を復号する。既存の MITM proxy のライブラリを使うと、その部分を外部のコードに任せることになる。

## Decision

- MITM の部分は、Go の標準ライブラリ（`net/http`、`crypto/tls`、`httputil.ReverseProxy`）で自分で作る。
- CONNECT のトンネルは、必ず TLS として復号して中継する。中身が TLS で始まらないトンネルは切断する。読めない通信を素通しする経路は作らない。
- SNI が CONNECT の宛先と違えば、TLS のハンドシェイクを失敗させる。復号したリクエストの Host ヘッダーが CONNECT の宛先と違えば、`421` で拒否する。ポリシーが判定する宛先は、CONNECT の宛先にする。
- 外へのリクエストに、`X-Forwarded-For` などの、こちらの情報を付け足すヘッダーは足さない。
- 外への通信には、環境変数の proxy の設定を使わない。
- proxy は、ループバックのアドレスでしか待ち受けない。
- CA は proxy ごとに 1 つ作って保存し、所有者しか読めないようにする。宛先ごとの証明書は、CA で署名してメモリの中で使い回す。
- ストリーミングの応答は、届いたそばから流す。
- これらの決まりは、[proxy のテスト](../../internal/proxy/proxy_test.go)と[設定のテスト](../../internal/proxy/config_test.go)で守る。

## Alternatives

- 既存の MITM proxy のライブラリ（elazarl/goproxy など）を使う案。作る量は減るが、認証情報を扱う部分を外部のコードに任せ、判定や差し込みを入れる位置もライブラリの作りに縛られる。採用しない。
- トークンを差し込まないホストのトンネルは、復号せずに通す案。中身を記録できず、ポリシーも宛先のホストでしか判定できない（ADR-005 で採用しなかった）。採用しない。

## Consequences

- TLS 以外のプロトコルを CONNECT で通すツール（SSH over 443 など）は、proxy の前では使えない。
- 証明書のピンニングをするツールは使えない（ADR-005）。
- HTTP/2、WebSocket、ヘッダーの細かい扱いは、標準ライブラリの振る舞いに頼る。標準ライブラリで扱えないものが出たら、自分で対応する必要がある。
