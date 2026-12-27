# Phase 9 UX 改善

利用実績から見つかった使いにくさを、GUI 版と headless 版（Web 管理画面）の両方で直す。1 項目 1 節。

## u07 承認待ちに人が気づけない・何の申請か分からない

**問題**: 承認待ちの上位 1 割が 27 分を超えていた。承認キューには REQ- の長い ID しか出ず、何の申請か分からない。外から承認待ちか実行中か分からない。

**決めたこと**

1. `execute_command`（と別名 `request_command_execution`）に任意の `title`（件名）と `purpose`（用途）を足す。
   - `title` は 1 行（改行・タブは空白に置換）、前後の空白を除き 120 文字まで。`purpose` は 1000 文字まで。超えたら invalid params（-32602）で何も登録しない。
   - `command_requests.title` / `purpose` 列（`TEXT NOT NULL DEFAULT ''`）に保存し、承認後も変えない。即時実行（承認省略）の要求にも保存する。
   - `get_request_status` / `get_command_history` / `execute_command` の応答に、空でなければ `title` / `purpose` を入れる。
2. 承認待ち（`state=pending`）の応答に `queue_position`（承認待ち全体の中で古い順に何番目か、1 始まり）と `queue_length`（承認待ちの総数）を付ける。対象は `execute_command`（重複送信の応答も）と `get_request_status`。AI セッションの行も承認待ちとして数える。
   - 数えるのは全エージェントの承認待ち。エージェント別トークンでも他のエージェントの要求の中身は見えないが、待っている件数は分かる（件数だけの漏れとして承知の上）。
3. 画面（GUI・Web 共通の frontend）
   - 承認キューの行は件名を見出しにし、ID はその下に小さく出す。件名が無ければ従来どおり ID。
   - 承認画面は件名を見出し、用途を「用途」欄（実行理由の前）に出す。見えない文字の警告は件名・用途も対象。
   - 履歴はコマンド欄に件名、理由欄に「用途: …」を足す。
   - 文書タイトルに承認待ちの件数を付ける（`(2) ssh-gete`）。ブラウザのタブで外から分かる。
4. 通知。新しい承認待ちが SQLite と一覧に載った直後（`recordCommandRequest`）に、次を出す。どれも要求の登録を待たせない・失敗させない。
   - イベント `approval:pending`（`requestId, title, purpose, host, agent, risk, command, requestedAt, queuePosition, queueLength, browserNotify`）。frontend は受けたらすぐ一覧を取り直す。
   - GUI 版: `MCPSettings.notifyDesktop`（既定 true）なら Wails の通知 API で OS 通知（macOS 通知センター・Windows トースト・Linux D-Bus）。初回に初期化と許可の確認をする。
   - headless 版: OS 通知は出さず、イベントの `browserNotify=true` で frontend がブラウザの Notification を出す（許可は設定画面のボタンから求める）。同じ要求は 1 ページ 1 回、`tag` でブラウザ全体でも 1 回。
   - Webhook: `MCPSettings.notifyWebhookURL`（空なら送らない）へ Teams 互換の MessageCard を POST する。10 秒で打ち切り、リダイレクトは追わない、同時 4 本まで（超えた分は記録して捨てる）。URL は http(s) で、ユーザー情報を含めない、2048 文字まで（保存時に検査、`invalid_webhook`）。ログには URL のホストだけを書く。
   - 通知に入れるコマンドは AI セッションと同じ規則で秘密情報を伏せ字にし、1 行・200 文字まで。Webhook ではエージェント由来の文字列の Markdown 記号をエスケープする。
   - 承認省略で即時実行された要求は通知しない（承認待ちではない）。
   - 制限（承知の上で残す）: Webhook は旧 Office 365 コネクタ向けの MessageCard だけを送る。Teams Workflows の Webhook（Adaptive Card を `attachments` で包む形）には未対応。宛先 URL は管理者だけが設定でき、社内 LAN・localhost も宛先にできる（エージェントからは変えられないので SSRF にはならない）。
   - GUI の OS 通知は初期化を 1 回だけ行い、失敗・利用不可・不許可の理由をログに書く。不許可だった場合は次の承認待ちのたびに許可を確かめ直す（OS の設定で後から許可すれば再起動なしで出る）。
5. 設定は「MCP待受設定」の「承認待ちの通知」（通知する／Webhook URL）。GUI と Web 管理画面で同じ画面・同じ保存（`SaveMCPSettings`）。

**試験**: `notify_test.go`（引数の検査、queue_position、MCP 経由の保存と応答、イベント・OS 通知・ブラウザ通知の振り分け、Webhook の中身とエスケープ・伏せ字、URL 検査、設定の永続化）、`frontend/src/notify.test.js`、`approvals.test.js` と `main.test.js` の u07 節。
