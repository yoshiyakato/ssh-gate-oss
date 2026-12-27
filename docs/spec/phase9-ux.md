# フェーズ9 設計：使い勝手の改善（UX）

利用実績から拾った使いにくさを、項目ごとに 1 節で記す。GUI 版と headless 版（Web 管理画面）は同じバックエンドと同じ画面（frontend/dist）を使うので、どの項目も両方に同時に入る。

## u04

**ファイルの受け渡しが無い。** 実績ではコマンドへの base64 貼り込みが 53 回・385 KB・9 セッション、S3 の署名 URL で代用して伏せ字を自作していた。

- MCP 道具 `put_file` / `get_file`（SSH の接続先だけ。SFTP サブシステムを使う。`file_transfer.go`）。
  - 要求は `command_requests` の 1 行（`transfer_json` に方向・パス・サイズ・SHA-256・上書き可否）。`command` には一行の要約（`put_file <path> (<n> bytes, …)` / `get_file <path>`）が入り、一覧・履歴・監査はそのまま使える。
  - **必ず承認キューに入る。** 承認省略（エージェント用トークン・リスク上限）は効かない。転送の要求から承認省略を許可しようとすると `transfer_no_bypass`。承認時のコマンド修正は無視する（見せた転送だけを実行する）。リスクは put = High、get = Medium。
  - 大きさの上限は `MCPSettings.MaxTransferKB`（既定 1024、上限 102400。設定画面・設定ファイル `mcp.maxTransferKB`）。`get_file` は `max_bytes` でさらに絞れる。超えると `file_too_large`。`put_file` の内容は要求ボディに入るので `MaxBodyKB` にも収まる必要がある（base64 で約 4/3 倍）。
  - 応答とget_request_status の `transfer.sha256` に SHA-256 を返す。`put_file` は `sha256` を渡すと受け付け時に照合する。
  - パスは `..` の区切り・`\`・制御文字と見えない文字・先頭の `~`・末尾の `/` を受け付けない（invalid params）。相対パスは SFTP のログインディレクトリから。これは紛らわしいパスを断るためのもので、置き場の閉じ込めではない（絶対パスとシンボリックリンクは通る）。実際の歯止めは承認画面に出したパスを人が見て承認すること。
  - 既存のファイルは `overwrite=true` のときだけ上書きする（false なら `O_EXCL` と事前の Lstat で `file_exists`）。
  - バイト列はメモリにだけ置く（`CommandRequest.TransferContent`、`json:"-"`）。承認待ちの put は 16 件まで。再起動で失われた put は承認時に `content_unavailable` で失敗し、何も書かない。get の結果は新しい 16 件・合計 256 MiB まで保持し、`get_request_status`（include_output）の `content_base64` で返す。保持していなければ `content_available=false`。履歴（get_command_history）と監査エンドポイントには内容を出さない。
  - エラー種別を追加: `file_exists` / `file_too_large` / `content_unavailable` / `transfer`。エージェント向け stderr は接続先のパスと SFTP の状態だけで、アドレス等のローカルの詳細は出さない。
- `execute_command` に `redact`（RE2 の正規表現、16 個まで・各 256 バイトまで・空文字列に一致する式は不可）。stdout / stderr の一致箇所を `[REDACTED]` に置き換えてから保存する（キャプチャグループがあれば 1 番目だけ。その一致で 1 番目のグループが働かなかったときは一致全体）。伏せ字は MaxOutputKB で切った後にかけるので、切り詰められた出力では印の直前の行の途中部分（秘密が切れ目にまたがったかもしれない所）も丸ごと伏せる。承認待ちの後でも効くよう `redact_json` に保存する。承認省略で即時実行した場合も同じ。伏せ字前の出力はどこにも残らない。
- 承認画面（GUI / Web 共通）に「ファイル転送（SFTP）」の枠: 方向・ファイル名（見えない文字は `<U+XXXX>`）・サイズ（get は読み取り後に確定、上限を表示）・SHA-256・上書きの有無。転送の要求は編集欄が読み取り専用で、承認省略ボタンは押せない。`redact` があれば「出力の伏せ字」の枠にパターンを出す。
- DB: `command_requests` に `transfer_json`・`redact_json`（TEXT、既定 ''）を足すだけ。user_version は変えない。
