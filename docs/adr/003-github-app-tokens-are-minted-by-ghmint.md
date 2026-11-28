# ADR-003: GitHub App Token は ghmint で発行し、権限の絞り込みは ghmint のポリシーに任せる

## Status

Accepted

## Context

cage の GitHub App は、新しいプロジェクトのたびにインストール先を増やす手間を避けるため、全リポジトリにインストールする。そのため、App のインストール先は権限の上限として働かない。権限をどこで絞るかが、手元が破られたときの被害の大きさを決める。

ghmint は、OIDC の ID Token と対象リポジトリの `.github/ghmint/*.rego` のポリシーから、範囲を絞った installation token を発行する STS である。ただし、扱える App は 1 つだけで、その App は他の用途にも使っている。

## Decision

- cage は、ID Token を ghmint に渡して installation token を受け取る。どのリポジトリにどの権限を与えるかは、ghmint のポリシーが決める。
- ghmint を、複数の App を扱えるように拡張する。発行に使う App は、ポリシーの出力 `app` で選ぶ（省略したら default の App）。呼び出し方は変えない。
- cage は、通信ごとに宛先のリポジトリを判定し、リポジトリ単位のトークンを取る。宛先を特定できない通信には、プロジェクトの対象リポジトリ全体のトークンを使う。

## Alternatives

- cage が Cloud KMS で App JWT を作り、自分で installation token を発行する案。権限の絞り込みが手元の cage の中だけで行われるので、手元が破られたら、全リポジトリに App の全権限が及ぶ。採用しない。
- cage 用に ghmint をもう 1 つデプロイする案。2 つの ghmint が同じ `.github/ghmint/*.rego` を読むので、片方に向けて書いたポリシーをもう片方でも使えてしまう。防ぐには全ポリシーで `aud` を確かめる必要があり、書き忘れが穴になる。採用しない。
- ghmint が issuer ごとに App を割り当てる案。呼び出し元の identity と発行するトークンの identity が固定で結び付き、ghmint の設定に判断が増える。採用しない。

## Consequences

- GitHub App Token を差し込む機能は、ghmint の複数 App 対応が終わるまで使えない。
- `.github/ghmint/**` を書き換えれば、エージェントが自分の権限を広げられる。この変更には、ユーザーの approve を必ず求める（[ADR-006](./006-built-in-invariants-override-project-policy.md)）。
- ghmint が止まると、cage は GitHub に書き込めない。
