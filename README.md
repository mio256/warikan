# わりかん帳

2人ずつの貸し借りを「払った／貰った」で記録する Web アプリ。記録はすぐ残高に入り、記録した本人が取り消せる。
相手の記録には「指摘」できる。指摘は打ち消し用の逆向きの記録（revert tx）で、理由・リンク・写真を付けられ、指摘への指摘で元の記録が復活する。
グループは無く、相手ごとのチャネル残高を積み上げる（ブロックチェーンの Layer2 のペイメントチャネルのイメージ）。
「払った」は複数人での割り勘にも使え、自分を含めるか・各人の割合（1〜99）を選べる。
3人以上で借りが一周しているときは循環相殺できる。

- Go（標準 net/http）＋ SQLite（modernc.org/sqlite）、静的ファイルは `//go:embed`
- Google ログイン（Google Identity Services の ID トークンをサーバーで検証）
- UI はデジタル庁デザインシステム（DADS）準拠。トークンは `@digital-go-jp/design-tokens`（MIT）の値を使用（`static/index.html` 1ファイル、ビルドなし）

## 15秒CM

縦型 1080×1920、15秒。サムネイルをクリックすると動画が開く。

| A: なのだ口調 | B: 落ち着いた紹介 | C: 気まずいあるある | D: 勢いで煽る | Open JTalk 版 |
|:-:|:-:|:-:|:-:|:-:|
| [![A](promo/thumb-A.jpg)](promo/cm-zundamon-A.mp4) | [![B](promo/thumb-B.jpg)](promo/cm-zundamon-B.mp4) | [![C](promo/thumb-C.jpg)](promo/cm-zundamon-C.mp4) | [![D](promo/thumb-D.jpg)](promo/cm-zundamon-D.mp4) | [![Open JTalk](promo/thumb-openjtalk.jpg)](promo/cm-openjtalk.mp4) |

- A〜D の台本は Claude が書いた。声は VOICEVOX:ずんだもん（A あまあま / B セクシー / C なみだめ / D ノーマル）
- Open JTalk 版の声は Open JTalk（HTS voice nitech-jp-atr503-m001）
- BGM・効果音はプログラムで合成したもの
- 映像はアプリの実際の画面（デモデータ）を HTML でアニメーションさせて書き出した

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
