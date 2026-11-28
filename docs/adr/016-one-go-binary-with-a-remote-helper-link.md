# ADR-016: Go のバイナリは cage 1 つにし、remote helper はその symlink にする

## Status

Accepted

## Context

git は、remote helper を `git-remote-<名前>` という名前で PATH から探す。Secure Enclave の補助バイナリは Swift で書くので、Go とは別のバイナリになる（[ADR-004](./004-id-tokens-are-signed-in-the-secure-enclave.md)）。配布は Homebrew で行いたい。Homebrew の formula は、1 つで複数のバイナリと symlink を入れられる。

パーツ同士には取り決めが多い。たとえば、ハーネスが作る proxy の設定の形、remote helper が残す SHA の対応の形、それを読む git の hook の動きである（[ADR-013](./013-the-remote-helper-replays-commits-as-the-app.md)）。

## Decision

- Go のバイナリは `cage` 1 つにする。パーツはサブコマンドとして持つ（[ADR-015](./015-parts-run-on-their-own.md)）。
- `git-remote-cage` は `cage` への symlink にする。`cage` は、起動されたときの名前が `git-remote-cage` なら remote helper として動く。
- Secure Enclave の補助バイナリ（`cage-se`）は、別のバイナリにする。
- Homebrew の formula は 1 つにし、`cage`、`git-remote-cage` の symlink、`cage-se` を一緒に入れる。

## Alternatives

- パーツごとに別のバイナリにする案。小さくなり、必要なものだけを入れられる。しかし、パーツ同士の版がずれる可能性があり、ビルドと配布物と formula が増える。今は採用しない。
- パーツごとに formula を分ける案。proxy だけが古いままになるなど、版がずれる。採用しない。

## Consequences

- パーツ同士の版は、いつも同じになる。取り決めを変えても、古い版と組み合わさることはない。
- バイナリは、OPA などを含むので大きくなる。`git push` のたびに、その大きなバイナリが remote helper として起動する。
- 起動の遅さや大きさが問題になったら、パーツを別のバイナリに分ける。ADR-015 の依存の向きを守っていれば、分けるのは難しくない。
- `cage-se` は macOS でビルドする必要がある。配布の工程に、macOS でのビルドが加わる。
