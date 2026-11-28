# ADR-023: 通信の役割は、proxy が受け付けたポートで決める

## Status

Accepted

## Context

proxy は、役割（dev、review など）ごとに違う GitHub App のトークンを差し込む（[ADR-002](./002-each-role-acts-as-its-own-github-app.md)）。そのため、届いた通信がどの役割のエージェントのものかを知る必要がある。

見分け方には、役割ごとに別のポートで待ち受ける方法と、1 つのポートで `Proxy-Authorization` の合言葉を受け取る方法がある。合言葉は、エージェントの環境変数（`HTTPS_PROXY`）に入るので、エージェントから読める。エージェントが別の役割の合言葉を知れば、その役割を名乗れる。

## Decision

- proxy は、役割ごとに別のポートで待ち受ける（`proxy.yaml` の `roles`）。通信の役割は、それを受け付けたポートで決まる。CONNECT のトンネルの中で復号したリクエストも、トンネルを受け付けたポートの役割を引き継ぐ。通信の中身（ヘッダーなど）から役割を決めることはしない。
- 役割のない `listen` のポートも残す。ここに届いた通信には、トークンを差し込まない。proxy を単体で使う人のためである（[ADR-015](./015-parts-run-on-their-own.md)）。
- 同じポートを、2 つの役割や、役割と `listen` で使うことはできない（IPv4 と IPv4 射影の IPv6、IPv6 のゾーンの有無のように、同じアドレスの別の書き方も同じとみなす）。役割の名前は、空の文字列を含めて、決まった形（小文字の英数字とハイフン）に限る。どのポートもループバックのアドレスに限る。
- アクセスログには、役割を残す（メタデータの範囲。[ADR-018](./018-the-access-log-keeps-only-metadata.md)）。

## Alternatives

- `Proxy-Authorization` の合言葉で見分ける案。合言葉がエージェントの環境変数に入って読めるので、別の役割の合言葉を知ったエージェントが、その役割を名乗れる。採用しない。

## Consequences

- エージェントが、別の役割のポートにつながらないようにするのは、sandbox の役目になる（[ADR-007](./007-agents-run-inside-the-claude-code-sandbox.md)）。sandbox が、エージェントの役割のポートにしか通信させないことを、Phase 3 の確かめ（sandbox の中の Claude Code）で確かめる必要がある。
- 役割を増やすと、ポートも増える。
- 実装は [internal/proxy](../../internal/proxy/) にある。
