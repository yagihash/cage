# ADR-007: エージェントは Claude Code の sandbox の中で動かし、cage が設定を生成する

## Status

Accepted
Partly replaced by ADR-012

Decision の「次の場所は、エージェントに読ませない」という決まりは、ADR-012 の「ホーム全体の読み取りを禁止し、必要な場所だけを許可する」に置き換えた。

## Context

proxy でトークンを差し込んでも、エージェントがユーザーの認証情報（`~/.config/gh`、`~/.ssh`、Keychain）を使えたり、proxy を通らずに外へ出られたりすれば、identity を分けた意味がなくなる。

cage が自分でエージェントを閉じ込める仕組み（macOS の `sandbox-exec` など）を作る案や、別のユーザーや VM で動かす案もある。

## Decision

- エージェントは、Claude Code を画面のない子プロセス（`claude -p`）として起動する。sandbox を有効にする。
- 通信は、すべて cage の proxy を通す。
- 次の場所は、エージェントに読ませない。
  - ユーザーの認証情報
  - cage の実行時データ（CA、ログ、Secure Enclave の鍵の blob を含む）
  - cages リポジトリ
- 書き込みは、担当の worktree の中だけに許可する。
- cage は、sandbox、proxy、CA、ダミーの認証情報の設定を生成して、エージェントに渡す。

## Alternatives

- cage が `sandbox-exec` などで、もう一重閉じ込める案。作る量が増える。今は採用しない。
- エージェントを別のユーザーや VM で動かす案。ユーザーの認証情報が届かない場所になるが、環境の準備と運用が重くなる。今は採用しない。

## Consequences

- 閉じ込めの強さは、Claude Code の sandbox の実装に依存する。sandbox を抜けられると、Secure Enclave の鍵の blob で ID Token を発行できてしまう（[ADR-004](./004-id-tokens-are-signed-in-the-secure-enclave.md)）。
- Claude Code 以外のエージェントに対応するには、同じ閉じ込めを実現する方法を別に用意する必要がある。

## Not decided here

- sandbox の中から Secure Enclave に届くかどうか（実機で確かめる）。
