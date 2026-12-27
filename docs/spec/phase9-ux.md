# phase9-ux — 使い勝手の改善（項目ごとの仕様）

各項目は `## <項目ID>` の節に短くまとめる。GUI 版と headless 版（Web 管理画面）は同じ frontend を使うので、画面の変更は両方に入る。

## u01

トークンの取り出し・差し替えを手作業にしない／つながらない理由を返す（加藤 K1）。

- **登録コマンド**: 設定画面に「エージェントをつなぐ」カードを置き、そのまま貼れる
  `claude mcp add --transport http ssh-gete <URL> --header "Authorization: Bearer <token>"` とコピーボタンを出す。
  URL は LAN から届くとき（待受が 0.0.0.0 か LAN の IP）はこの端末の IP（`lanURL`）、それ以外は `localURL`。
  共有トークンは発行直後だけ値が入り、それ以外は `<発行したトークン>`。エージェント欄では発行直後の表示に、そのエージェントのトークン入りの同じ行を出す。
- **端末に出すコマンド**: macOS / Linux / Windows（PowerShell）の3行を、動作中の OS を先頭に出す（コピーボタン付き）。
  動作中の OS の行は実行ファイルの実パス（`cliPath`）と `--data-dir`（`dataDir`）入り。
  - 共有 Bearer（管理者用）: `ssh-gete --print-mcp-token` … DB を読み取り専用で開くので起動中でも使える。`SSH_GETE_TOKEN` があればそれを出す。
  - エージェント: `ssh-gete --issue-agent-token <名前>` … 発行（あれば作り直し）して1度だけ表示。既存の bypass フラグは引き継ぎ、新規は bypass なし。起動中の ssh-gete は SQLite の `PRAGMA data_version` の変化で読み直すので再起動は要らない。
  - Web 管理画面の管理トークン（headless のときだけ表示）: `ssh-gete --print-admin-token`。
  - GUI 版のバイナリでもこれらのフラグで headless の1回実行に入る。Windows の GUI 版は `| Write-Output` を付けて PowerShell に出力を待たせる。
- **作り直し後の猶予**: 共有 Bearer（発行・手入力の変更とも）とエージェントトークンの作り直し後、前のトークンを `tokenGraceMinutes`（既定 10 分、0 で無効、上限 1440）の間だけ受け付ける。
  前のトークンはハッシュだけをメモリに持つ（再起動で消える）。猶予中のエージェントトークンでは承認省略は効かない。失効（revoke）は猶予なしで即時。
  猶予中は設定画面に終わりの時刻（`prevTokenUntil`）を出す。
- **漏れたときの止め方**: 作り直しでは漏れた値が猶予の間まだ使える。すぐ止めるには、エージェントトークンは「失効」、共有 Bearer（失効の手段なし）は先に猶予を 0 にして保存してから作り直す。
  作り直しの確認ダイアログと設定画面（GUI・ヘッドレス Web 管理画面とも）にこの旨を出す。
- **401 の理由**: MCP と Audit の 401 は `error.message` を `unauthorized: <日本語の説明>` にし、`error.data` に
  `reason`（`missing_token` / `malformed_header` / `token_mismatch` / `token_rotated` / `token_revoked`）・`port`・`mcp_path`・`hint` を入れる。
  `token_mismatch` の説明にはこのサーバーの待受ポートと「別の ssh-gete（別ポート・別端末）のトークン」の可能性を書く。
  作り直し・失効の記録は 7 日・256 件まで。受け取った値が管理トークンかどうかなど、別の種類の秘密に当たるかは言わない。
- **ログ**: 401 は `mcp: 401 <reason> from <host> <path>` だけを記録する。トークンの値はどのログにも出さない（試験あり）。
- 派生値 `hostOS` / `cliPath` / `dataDir` / `headless` / `prevTokenUntil` は DB に保存しない。
