# フェーズ9 UX 改善（利用実績からの手直し）

各項目は「## <項目 ID>」の節を1つずつ持つ。GUI 版（Wails）と headless 版（Web 管理画面）は同じ frontend とコアを使うので、どの変更も両方に入る。

## u03

読むだけでも High・1本ずつ承認・理由が返らない／承認後の自動通過期間（加藤 K2）。利用実績では承認待ち35件中 High が32件で、`cat '<引用符付きパス>'` も High だった。

### 1. risk_reasons

- `analyzeCommand` が判定の理由（日本語の短い文）を集める。Low でも「`cat` は読み取り専用（許可一覧）」のように理由を返す。
- MCP: `execute_command`・`get_request_status`・`get_command_history` の要求に `risk_reasons`（文字列の配列）を付ける。保存はせず、表示のたびにコマンドから導く（AI セッションの行は従来どおり引用符を High とする判定で導く）。
- 画面: 承認待ちの一覧の各行に最初の理由、詳細に全部の理由を出す（`GetInitialData().requests[].riskReasons`）。見えない文字は `<U+XXXX>` で示す。

### 2. 単一引用符の引数

- `execute_command` のコマンドで、`'…'` の中身を文字どおりの値として判定する。`cat '/var/log/my app.log'` は Low。中身に `-delete` などがあれば従来どおり拾う。
- 受け付ける `'…'` は、どのシェル（sh・bash・zsh・fish・csh）でも同じ意味になるものだけ：空でない、`\` と `!` を含まない、制御文字・見えない文字を含まない。閉じていない引用符も High。
- 命令名・代入（`'rm' …`、`FOO='a b' ls`）に引用符があれば High。二重引用符・`$`・バッククォート・リダイレクトは従来どおり High。
- AI セッションの行（phase7 §3.2）は変えない（引用符は High のまま）。
- 前提：接続先のログインシェルが POSIX 風（sh 系・fish・csh）であること。Windows の cmd.exe では `'…'` が引用にならないため（`echo 'a & …'` が Low になりうる）、Windows の接続先は対象外。zsh の RC_QUOTES（`'a''b'`）も考えない。

### 3. 接続先の自動通過

- 承認画面（GUI・Web 共通）の「承認して実行」の横で「この接続先の <risk> 以下の命令を 8時間・24時間・7日間 自動で通す」を選べる。選ぶと確認ダイアログのあと `ApproveCommandWithAutoApproval(id, command, hours)` で承認・実行し、自動通過を作る。
- 範囲：同じ接続先 ID かつ承認時の `ユーザー@ホスト:ポート`（接続先を編集して実行先が変わると効かない）、承認したコマンドの risk 以下。**High は作れず、通しもしない（常に毎回承認）。** どのエージェントの要求にも効く。
- 効かない場合：`force_queue`、設定の承認必須ルール（sudo・本番タグ・書き込み系）に当たるコマンド。作る時点で必ず効かないもの（書き込み系ルールが有効な Medium、本番ルールが有効な本番タグの接続先）は `auto_rule` で断る。High は `auto_high`、AI セッションの行は `auto_unsupported`、期間が 8/24/168 以外は `invalid`。いずれも要求は承認待ちのまま。
- 監査：自動で通した要求も `command_requests` に `decided_by = auto:<AUTO-…>` で残る（`execute_command` の答えは `auto_executed=true`・`auto_approval_id`）。自動通過そのものは `conn_auto_approvals` 表に残し、期限切れ・取り消し（`revoked_at`）後も消さない。Web からの設定・取り消しは管理監査（admin_audit）にも残る。
- 一覧と取り消し：コマンド画面の「自動通過中」に有効なものを出し（接続先・範囲・期限・通した数・元の要求）、1件ずつ、またはすべてを即時に取り消せる（`RevokeConnAutoApproval` / `RevokeAllConnAutoApprovals`）。取り消し後の次の要求から承認待ちに戻る。
- 再起動後も有効なものは読み込み直す。表の追加だけなので DB の user_version は上げない。
