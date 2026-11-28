# ADR-002: 役割ごとに GitHub App を分け、開発した AI はマージに関わらない

## Status

Accepted
Partly replaced by ADR-014

auditor の役割の「issue の作成」は、ADR-014 で cage のタスクの作成に置き換えた。

## Context

ユーザー本人の identity でエージェントに PR を作らせると、ユーザーはその PR を自分で approve できない。また、ユーザーの権限をすべてエージェントに渡すことになる。開発した AI が自分の PR をマージできる状態も避けたい。

GitHub では、PR の作者と同じ identity は、その PR を approve することも Request changes することもできない。開発とレビューを同じ identity にすると、レビューはコメントしか残せない。

## Decision

- 役割ごとに identity を分ける。GitHub App は次の 3 つにする。
  - `yagihash-cage-developer`: dev の役割（実装、コミット、push、PR の作成）。
  - `yagihash-cage-reviewer`: review の役割（PR のレビュー）と auditor の役割（main のレビューと issue の作成）。
  - `yagihash-cage-gate`: gate の役割（マージの判定と check run）。LLM ではない cage 本体のコードだけが使う。
- 役割と App は 1 対 1 ではない。対応は `cage.yaml` で設定する。同じ App を使う役割でも、ID Token の `cage_role` を分け、ghmint のポリシーで権限を分ける。
- 同じ役割のエージェントが複数並行して動いても、cage はそれらを区別しない。同じ identity とポリシーを使う。
- ユーザー本人の identity は、エージェントに使わせない。

## Alternatives

- App を 1 つにして、役割ごとに ghmint のポリシーだけを分ける案。PR の作者とレビューする側が同じ identity になり、レビューがコメントしか残せない。採用しない。
- gate を reviewer の App で動かす案。プロンプトインジェクションを受けたレビューエージェントの通信を、proxy のポリシーだけで止めることになり、守りが一重になる。GitHub の画面上でも、AI のレビューと機械的な判定が区別できない。採用しない。

## Consequences

- 役割を足すときは、`cage_role` を足し、ghmint のポリシーと proxy のポリシーで権限を決める。App を増やすかどうかは別に判断する。
- dev の役割は push のために `contents:write` を持つ。マージに関わる操作は、proxy の組み込みの決まりで止める（[ADR-006](./006-built-in-invariants-override-project-policy.md)）。

## Not decided here

- planner の役割に割り当てる App。
