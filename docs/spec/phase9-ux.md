# Phase 9 UX 改善

使われ方の記録から拾った小さな改善を 1 項目 1 節で書く。GUI 版と headless 版は同じコアと同じ画面を使うので、どの項目も両方に入る。

## u02

**問題**：`get_request_status` の `wait_seconds=60` が MCP クライアント側の約 60 秒の打ち切りとぶつかる（60 指定の 43% が `The operation timed out`）。また、終わったかを `state` の文字で判定させており、終端状態の一覧が結果に無い。

**変更**：

- 実際に待つ上限を 45 秒にする（`mcpStatusMaxWait`）。範囲外の `wait_seconds` は拒否せず 0〜45 に丸める（負は 0、46 以上は 45）。入力スキーマから `minimum` / `maximum` を外す（クライアントが 60 を送る前に弾かないように）。
- 結果に `wait: {requested_seconds, applied_seconds, clamped, message?}` を入れる。丸めたときだけ `message` を付ける。
- 各要求に `finished`（終端状態なら true）を入れる。`requestView` に足すので `execute_command` と `get_command_history` にも出る。
- 結果に `final_states`（終端状態の一覧：succeeded / failed / rejected / expired / withdrawn / interrupted / auto_succeeded / auto_failed）と `all_finished`（全要求が終端または not_found）を入れる。not_found はこれ以上変わらないので終わり扱い。
- ツール説明・`next_action`・AI セッションの `send_line` の案内に「30〜45 秒を推奨」「finished が true になるまで繰り返す」を書く。
- 画面（MCP 設定の使い方の表、GUI と headless 共通）、README、docs/headless.md、LP の記述を 45 秒・推奨 30〜45 秒に直す。

**試験**：`mcp_status_wait_test.go`（丸め上下・60 を拒否しない・範囲内は丸めない・finished/all_finished・final_states と `requestIsFinal` の一致・tools/list の説明とスキーマ）。
