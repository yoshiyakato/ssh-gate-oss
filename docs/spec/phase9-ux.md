# Phase 9 UX 改善

利用記録から拾った使いにくさの直し。各項目は GUI 版（Wails）と headless 版（`-tags headless`）の両方に入る。

## u09

request_id を見失う・client_request_id の重複が分からない（not_found 5 回は末尾欠けの ID、重複 8 組）。MCP の共通部分（`mcp_server.go` / `mcp_request_lookup.go`）の変更なので両方のビルドに同じく効く。

- `get_request_status`: 存在しない ID が `REQ-` で始まり `REQ-<13桁の時刻>-`（18 バイト）以上なら前方一致で引く。読める要求（エージェント用トークンなら自分の要求だけ、他エージェントの AI セッション行は除く）が 1 件なら解決し、`request_id` に完全な ID・`resolved_from` に元の値を入れる。複数なら `error_kind=ambiguous_request_id` と `candidate_request_ids`（最大 10）。0 件なら `not_found`。前方一致は字面どおり（LIKE の `%` `_` は効かない・大文字小文字を区別）。時刻まで必須なので、同じミリ秒の要求しか候補にならず一覧には使えない。
- `not_found` には `hint` を付ける（末尾欠け・別のトークンで作った要求・`get_command_history` の `client_request_id`）。他エージェントの要求と未知の ID は同じ形のまま。
- `get_command_history`: `client_request_id` で絞り込める（24 時間の期限なし、呼び出し元エージェントの範囲は従来どおり）。
- `execute_command`: 同じ `agent_name` と `client_request_id`（24 時間）で、接続先（名前、または同じ接続に解決される参照）とコマンドが同じなら既存を `deduplicated: true` で返す。違えば `idempotency_conflict`（`existing_request_id` / `existing_connection` / `existing_command`）を返し、新しい要求は作らない。理由と `timeout_seconds` は比べない。
