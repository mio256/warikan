# わりかん帳

2人ずつの貸し借りを「払った／貰った」で記録する Web アプリ。記録はすぐ残高に入り、記録した本人が取り消せる。
相手の記録には「指摘」できる。指摘は打ち消し用の逆向きの記録（revert tx）で、理由・リンク・写真を付けられ、指摘への指摘で元の記録が復活する。
グループは無く、相手ごとのチャネル残高を積み上げる（ブロックチェーンの Layer2 のペイメントチャネルのイメージ）。
「払った」は複数人での割り勘にも使え、自分を含めるか・各人の割合（1〜99）を選べる。
3人以上で借りが一周しているときは循環相殺できる。

- Go（標準 net/http）＋ SQLite（modernc.org/sqlite）、静的ファイルは `//go:embed`
- Google ログイン（Google Identity Services の ID トークンをサーバーで検証）
- UI はデジタル庁デザインシステム（DADS）準拠。トークンは `@digital-go-jp/design-tokens`（MIT）の値を使用（`static/index.html` 1ファイル、ビルドなし）

## 動かす

```bash
go build -o warikan .
ADDR=:8000 DATA_DIR=./data ./warikan
```

`GOOGLE_CLIENT_ID` を設定すると Google ログインになる（`.env.example`）。未設定のときは開発用のメールだけのログイン。

## 本番

`deploy/warikan.service` を `/etc/systemd/system/` に置く。更新は:

```bash
go build -o warikan . && sudo systemctl restart warikan
```
