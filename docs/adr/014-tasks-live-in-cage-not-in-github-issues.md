# ADR-014: タスクは GitHub の issue ではなく、cage のローカルなデータベースで管理する

## Status

Accepted

## Context

[ADR-011](./011-agents-start-work-without-human-approval.md) では、issue の assignee に dev の App が指定されたら着手すると決めた。実機で確かめたところ、GitHub App は issue の assignee にできなかった（「cannot be assigned to issues or pull requests」）。assign できる bot は、GitHub 自身の Copilot のエージェントだけだった。

GitHub の issue で着手の合図を出す代わりの方法（ラベルなど）もある。しかし、GitHub の issue には次の性質もある。

- 公開リポジトリの issue は公開される。脆弱性への対応のように、伏せておきたいタスクを書きにくい。
- 外部の人も issue を作れる。そのため、作った人と合図を出した人を確かめる仕組みが要る。
- タスクを作る役割（planner、auditor）に、GitHub への書き込みの権限が要る。

## Decision

- cage のタスクは、GitHub の issue ではなく、プロジェクトごとのローカルなデータベースで管理する。データベースは実行時のデータ（git の管理外）に置く。
- タスクを作れるのは、ユーザーと cage の役割（planner、auditor）だけにする。GitHub の issue からは着手しない。
- 着手、依存関係、状態は、このデータベースで管理する。cage は、着手できる状態になったタスクから開発エージェントを起動する。
- エージェントは、データベースのファイルに直接触れない。cage が用意する口を通してだけ、タスクを読み書きする。どの役割がどの操作をできるかは、cage が決める。
- ADR-011 のうち、次の決まりはこの ADR で置き換える。
  - 「issue の assignee に dev の App が指定されたら、cage が着手する。」
  - 「着手するのは、ユーザーか cage の役割が作り、ユーザーか cage の役割が assign した issue だけにする。」
- ADR-002 のうち、auditor の役割の「issue の作成」は、この ADR のタスクの作成で置き換える。

## Alternatives

- GitHub の issue のラベルで着手を指示する案。外部の人の issue を除く確かめが要り、伏せたいタスクを書けず、タスクを作る役割に GitHub の書き込みの権限が要る。採用しない。
- GitHub Projects の状態で着手を指示する案。issue を使う点で、ラベルの案と同じ問題がある。採用しない。
- タスクを cages リポジトリに置く案。cages リポジトリは JWKS を GitHub Pages で公開するために public になる見込みで、タスクも公開される。採用しない。

## Consequences

- タスクは GitHub の画面では見えない。進み具合は、cage の TUI と日報で確かめる。
- PR からタスクへのつながりは、GitHub の機能（「Closes #N」など）ではなく、cage が記録する。
- データベースはマシンの中にしかない。マシンを失うと、タスクも失う。
- タスクを伏せても、修正の PR とコミットは公開リポジトリに出る。脆弱性の修正を公開前に伏せるには、別の仕組み（GitHub の Security Advisory の private fork など）が要る。
- auditor と planner は、GitHub の issue への書き込みの権限を持たなくてよい。

## Not decided here

- データベースの形式と、エージェントがタスクを読み書きする口の具体的な形。[ADR-033](./033-tasks-are-kept-in-sqlite-and-reached-through-mcp.md) で決めた。
- 公開してよいタスクを、GitHub の issue に写すかどうか。
- 脆弱性の修正の進め方。
