# フェーズ9 UX 改善

利用実績から拾った使い勝手の直し。1 項目 1 節。GUI 版と headless 版は同じコア（MCP サーバー）を使うので、ここに書く動作は両方に入る。

## u08

agent_name 不一致で実行が止まる（利用実績で `unauthorized_bypass` 12 回）。

- **エージェント用トークン**で認証した呼び出しで、`agent_name`（`requested_by` も同じ）がトークンの名前と違うときは、エラーにせず**トークン側の名前で上書き**して続ける。結果に `warning`（宣言した名前・使った名前・直し方）を付ける。対象は `execute_command` / `request_command_execution` / `get_command_history`。
- 上書きした実行要求は**承認省略しない**（`force_queue` と同じ扱いで承認キューへ）。名前の食い違いは設定ミスの兆候なので、人が一度目で見る。`agent_name` を省略するかトークン名に揃えれば、これまでどおり承認省略が効く。
- 上書き後にエラー（`host_not_found` など）になった場合も `warning` は付く。「承認キューに入れた」旨の一文は、新しく承認待ちを作ったときだけ付ける（エラーや、同じ `client_request_id` の既存要求を返す重複応答には付けない）。
- **管理者トークン（共有 Bearer）・未認証**の扱いは現状維持。エージェント用トークンを持つ名前を名乗るとこれまでどおり `unauthorized_bypass` で止める。メッセージにはその `agent_name` を出し、そのエージェントのトークンで認証するか別の名前を使うよう案内する。
- 実装：`resolveTokenAgentName` / `withToolWarning`（mcp_server.go）。試験：agent_name_override_test.go。
