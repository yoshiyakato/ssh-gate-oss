# 変更履歴

版は `Ver.年月日-その日の通し番号` です。2026-10-31 より前の版は、`main` へ取り込んだコミットの日付から割り当てました。

## Ver.20261227-01（v1.04）

GUI 版・headless 版（Web 管理画面）の両方に入ります（コアと画面を共有しています）。

- トークンの取り出し・差し替えを楽に（u01）: 設定画面に Claude Code へ貼れる登録コマンドとコピーボタン。`--print-mcp-token` / `--issue-agent-token` / `--print-admin-token`。作り直し後も前のトークンを猶予（既定 10 分）の間だけ受け付ける。漏れたときの止め方を確認ダイアログと設定画面に表示。401 に理由（`error.data.reason`・`port`・`hint`）を返す
- 待ち方（u02）: `get_request_status` の `wait_seconds` は最大 45 秒（推奨 30〜45）。範囲外は拒否せず丸めて `wait` で知らせる。各要求に `finished`、結果に `all_finished` / `final_states`
- リスクの理由と接続先の自動通過（u03）: `risk_reasons` を返し承認画面にも表示。単一引用符の引数の読み取り系は Low。承認画面から接続先ごとに 8時間・24時間・7日間の自動通過（High は対象外・すぐ取り消せる）
- ファイルの受け渡し（u04）: `put_file` / `get_file`（SFTP・必ず人の承認）。`execute_command` の `redact` で出力を伏せ字に
- 期限切れ（u05）: `approval_ttl` で承認待ちの期限を選べる（上限は `maxApprovalHours`、既定 168 時間）。期限の近い要求を強調・通知。期限切れは `state=expired` で返し、`resubmit_request` で出し直せる
- 非ゼロ終了を失敗扱いしない（u06）: `outcome`（completed / gate_failed / aborted）と `gate_reason`。画面では「完了（終了コード N）」
- 承認待ちの通知と件名（u07）: `title` / `purpose` を承認画面・一覧・履歴・通知に表示。OS 通知（GUI）／ブラウザ通知（headless）と Webhook。`queue_position` / `queue_length`
- agent_name の食い違いで止めない（u08）: エージェント用トークンではトークンの名前に置き換えて `warning` を返す（その要求は承認省略しない）
- request_id を見失わない（u09）: 前方一致で引ける・`not_found` に `hint`・`get_command_history` を `client_request_id` で絞り込める。同じキーで中身が違うと `idempotency_conflict`
- 接続先ごとの作業フォルダ・PATH・環境変数（u10）: MCP のコマンドと AI セッションに自動で適用。`list_hosts` に `cwd` / `ai_session_available` ほか
- 項目どうしの組み合わせ: ファイル転送の要求からは自動通過を設定できない／`resubmit_request` はファイル転送を出し直さず、`redact`・件名・用途を引き継ぐ／ファイル転送と出し直しでも agent_name の食い違いは `warning` で続行

## Ver.20261102-01（v1.03）

- 画面左下にバージョンが表示されない不具合を修正
- Windows で起動時のウィンドウを画面に収めるように修正（タイトルバーが画面外に出ていた）。最小サイズを 1000x560 に変更
- 依存を更新: Wails 2.17、admin-lte 4.10、vitest 5.0.5、GitHub Actions ほか
- admin-lte の自動ダークモードを無効化
- CI の Node を 24 に変更

## Ver.20261031-02（v1.02）

- 画面左下の QuickIterate の上にバージョンを表示

## Ver.20261031-01

- コマンド実行（非ゼロ終了を含む）や AI セッションの接続に成功したときも、古い「接続エラー」の表示を消すように修正

## Ver.20261028-02（v1.01）

- セキュリティキー（Secure Enclave / FIDO）の鍵を ssh-agent 経由で使えるように変更
- 接続テストに成功したら、古いターミナルのエラー表示を消すように修正

## Ver.20261028-01

- v1: 安全性の作り直し、マルチセッション、headless / Web 管理、AI 専用セッション、シグナル送信

## Ver.20260707-01（v0.1.0）

- 初回公開
