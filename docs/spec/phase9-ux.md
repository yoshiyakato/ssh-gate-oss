# Phase 9: 使い勝手の改善

## u06

終了コード≠0 を失敗扱いしない。

- 問題: `exit_nonzero` が 33 件。`grep` の 1 や意図した `exit 2` まで即時実行の `execute_command` が `isError` になっていた。
- 仕様: 要求の結果に `outcome` を足す（`execute_command` / `get_request_status` / `get_command_history` / AI セッションの `send_line`）。
  - `completed`: コマンドが最後まで実行された。終了コードは `exit_code`。非ゼロ（`error_kind=exit_nonzero`）も completed。
  - `gate_failed`: ゲート側で実行できなかった。`gate_reason` に `rejected` / `expired` / `withdrawn` / `connect` / `auth` / `credential_unavailable` / `hostkey` / `hostkey_unknown` など。
  - `aborted`: 実行が途中で止まった。`gate_reason` に `timeout` / `canceled` / `interrupted` / `incomplete_line`。
  - `pending` / `running`: 承認待ち / 実行中。
- `isError`: 即時実行（承認省略）の `execute_command` と `send_line` で、`outcome` が `gate_failed` / `aborted` のときだけ。非ゼロ終了では付けない。承認キュー経由の要求は従来どおり `isError` を付けない。
- 互換: `state`（非ゼロ終了は `failed` / `auto_failed`）と `error_kind`（`exit_nonzero`）は変えない。`state` での絞り込みも従来どおり。
- 画面（GUI・headless の Web 管理画面で共通）: 非ゼロ終了の要求のバッジを「完了（終了コード N）」/「自動実行済み（終了コード N）」（灰色）にする。ゲート側の失敗は従来どおり赤の「失敗」。AI セッション画面の行一覧と承認画面の「直前の行」も同じで、`failed` / `auto_failed` に終了コードがある行（サーバーは最後まで実行された行にだけ終了コードを入れる）は「完了（終了コード N）」と表示する。
- 実装: `mcp_outcome.go`（`requestOutcome`）、`executeFailed`・`sendLineFailed`、`frontend/src/approvals.js`（`requestBadge`）、`frontend/src/aisessions.js`（`aiSessionLineLabel`）。
- 試験: `mcp_outcome_test.go`、`TestDeduplicatedFailureKeepsIsError`、`TestAISessionSendLineStates`、`TestAISessionExecTransportOverSSH`、`approvals.test.js`（requestBadge）、`aisessions.test.js`（aiSessionLineLabel）。
