# phase9 UX 改善

利用実績から出た使い勝手の直し。1 項目 1 節で、決めたことだけを書く。

## u05

承認待ちの期限切れに気づけず、出し直しが手作業だった（加藤 K3。expired 3 件、P156-04 は 12/09 に切れたのに気づけず resubmit.sh を自作）。

- **期限を選ぶ**: `execute_command`（と旧名 `request_command_execution`）に `approval_ttl`。`1h` / `8h` / `24h` / `7d` のような長さ（Go の時間表記か日数 `Nd`、最短 5m・最長 30d）。省略時は従来どおり 24h。承認省略で即時実行された要求には効かない。
- **上限は人が決める**: `MCPSettings.MaxApprovalHours`（1〜720、既定 168 = 7 日）。GUI / Web の「MCP待受設定」と headless の `mcp.maxApprovalHours`。上限を超える `approval_ttl` は上限に切り詰め、`notice` で知らせる（誤りにはしない）。省略時の 24h が上限を超えるときも上限に切り詰める（notice なし）。
- **expired を明示**: `get_request_status` は期限を過ぎた要求を、30 秒ごとの掃除を待たずにその場で `state=expired` にして返す。`expired: true` と、`resubmit_request` を案内する `next_action` を付ける。待機中（`wait_seconds`）に期限が来たら、その時点で待機を終えて返す。承認待ちの要求には `expires_at` と `expires_in_seconds` を付ける。
- **出し直し**: MCP 道具 `resubmit_request(request_id, approval_ttl?, reason?, agent_name?)`。元の要求の接続先（ID で引く）・コマンド・理由・timeout_seconds で新しい要求を作り、必ず人の承認キューに入れる（承認省略は使わない）。`approval_ttl` を省略すると元の要求と同じ長さ（上限で切り詰め）。返り値は新しい `request_id` と `resubmitted_from`（元の ID）、`original_state`。
  - 出し直せる状態: expired / withdrawn / interrupted / failed / auto_failed。rejected（人が拒否した）と未完了の要求は `not_resubmittable`。
  - 同じ元 ID の出し直しが承認待ちで残っていれば、それを `deduplicated: true` で返す（二重に積まない）。出し直しが承認待ちでなくなった後（失敗など）に同じ元 ID で再度出し直すと、もう 1 件作る（どの写しも人の承認が要る）。
  - エージェント用トークンでは自分の要求だけ。ほかのエージェントの要求・AI セッションの行は `not_found`。共有トークンでは `agent_name` が元の要求元と一致すること。専用トークンを持つエージェント名は共有トークンで使えない（N14 と同じ）。
  - 接続先が消えていれば `host_not_found`。
  - 新しい要求は `command_requests.resubmitted_from` に元 ID を持つ（列を追加）。
- **client_request_id**: 重複判定は従来の 24 時間に加え、承認待ちで期限内の要求なら 24 時間を過ぎても同じ要求を返す（7d の要求の再送で二重に積まない）。
- **画面（GUI と Web で同じ frontend）**: 承認キューの各行と詳細に承認期限と残り時間を出す。残りが「承認時間の 1/4（最大 6 時間）」を切った要求は、行を赤い縁取り・「期限間近」バッジにし、キューの上に件数の警告を出し、サイドバーの件数バッジを赤にする。その要求ごとに 1 回、警告トーストを出し、ブラウザが許可していればデスクトップ通知も出す。詳細には「出し直し元」「出し直し先」を出し、出し直されていない expired には resubmit_request の案内を出す。
