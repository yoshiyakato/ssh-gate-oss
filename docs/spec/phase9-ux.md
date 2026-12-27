# phase9-ux — 使い勝手の改善（項目ごとの仕様）

各項目は `## <項目ID>` の節に短くまとめる。GUI 版と headless 版（Web 管理画面）は同じ frontend を使うので、画面の変更は両方に入る。

## u01

トークンの取り出し・差し替えを手作業にしない／つながらない理由を返す（加藤 K1）。

- **登録コマンド**: 設定画面に「エージェントをつなぐ」カードを置き、そのまま貼れる
  `claude mcp add --transport http ssh-gate <URL> --header "Authorization: Bearer <token>"` とコピーボタンを出す。
  URL は LAN から届くとき（待受が 0.0.0.0 か LAN の IP）はこの端末の IP（`lanURL`）、それ以外は `localURL`。
  共有トークンは発行直後だけ値が入り、それ以外は `<発行したトークン>`。エージェント欄では発行直後の表示に、そのエージェントのトークン入りの同じ行を出す。
- **端末に出すコマンド**: macOS / Linux / Windows（PowerShell）の3行を、動作中の OS を先頭に出す（コピーボタン付き）。
  動作中の OS の行は実行ファイルの実パス（`cliPath`）と `--data-dir`（`dataDir`）入り。
  - 共有 Bearer（管理者用）: `ssh-gate --print-mcp-token` … DB を読み取り専用で開くので起動中でも使える。`SSH_GATE_TOKEN` があればそれを出す。
  - エージェント: `ssh-gate --issue-agent-token <名前>` … 発行（あれば作り直し）して1度だけ表示。既存の bypass フラグは引き継ぎ、新規は bypass なし。起動中の ssh-gate は SQLite の `PRAGMA data_version` の変化で読み直すので再起動は要らない。
  - Web 管理画面の管理トークン（headless のときだけ表示）: `ssh-gate --print-admin-token`。
  - GUI 版のバイナリでもこれらのフラグで headless の1回実行に入る。Windows の GUI 版は `| Write-Output` を付けて PowerShell に出力を待たせる。
- **作り直し後の猶予**: 共有 Bearer（発行・手入力の変更とも）とエージェントトークンの作り直し後、前のトークンを `tokenGraceMinutes`（既定 10 分、0 で無効、上限 1440）の間だけ受け付ける。
  前のトークンはハッシュだけをメモリに持つ（再起動で消える）。猶予中のエージェントトークンでは承認省略は効かない。失効（revoke）は猶予なしで即時。
  猶予中は設定画面に終わりの時刻（`prevTokenUntil`）を出す。
- **漏れたときの止め方**: 作り直しでは漏れた値が猶予の間まだ使える。すぐ止めるには、エージェントトークンは「失効」、共有 Bearer（失効の手段なし）は先に猶予を 0 にして保存してから作り直す。
  作り直しの確認ダイアログと設定画面（GUI・ヘッドレス Web 管理画面とも）にこの旨を出す。
- **401 の理由**: MCP と Audit の 401 は `error.message` を `unauthorized: <日本語の説明>` にし、`error.data` に
  `reason`（`missing_token` / `malformed_header` / `token_mismatch` / `token_rotated` / `token_revoked`）・`port`・`mcp_path`・`hint` を入れる。
  `token_mismatch` の説明にはこのサーバーの待受ポートと「別の ssh-gate（別ポート・別端末）のトークン」の可能性を書く。
  作り直し・失効の記録は 7 日・256 件まで。受け取った値が管理トークンかどうかなど、別の種類の秘密に当たるかは言わない。
- **ログ**: 401 は `mcp: 401 <reason> from <host> <path>` だけを記録する。トークンの値はどのログにも出さない（試験あり）。
- 派生値 `hostOS` / `cliPath` / `dataDir` / `headless` / `prevTokenUntil` は DB に保存しない。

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
- 効かない場合：`force_queue`、設定の承認必須ルール（sudo・本番タグ・書き込み系）に当たるコマンド。作る時点で必ず効かないもの（書き込み系ルールが有効な Medium、本番ルールが有効な本番タグの接続先）は `auto_rule` で断る。High は `auto_high`、AI セッションの行・ファイル転送・adb の install / push の要求と、シリアルも無線 adb のアドレスも決めていない adb の接続先（指紋 `adb:auto`）は `auto_unsupported`、期間が 8/24/168 以外は `invalid`。いずれも要求は承認待ちのまま。
- **注意（正直な限界）**: リスク判定は文字列の型を見る最善努力の検査で、すべての危険な命令を見分けられるわけではない。承認省略や接続先の自動通過を Medium まで許すと、判定が High と見抜けなかった命令は人の目を通らずに実行されうる。Medium の自動通過・承認省略は、それが許される接続先だけで使うこと。
- 監査：自動で通した要求も `command_requests` に `decided_by = auto:<AUTO-…>` で残る（`execute_command` の答えは `auto_executed=true`・`auto_approval_id`）。自動通過そのものは `conn_auto_approvals` 表に残し、期限切れ・取り消し（`revoked_at`）後も消さない。Web からの設定・取り消しは管理監査（admin_audit）にも残る。
- 一覧と取り消し：コマンド画面の「自動通過中」に有効なものを出し（接続先・範囲・期限・通した数・元の要求）、1件ずつ、またはすべてを即時に取り消せる（`RevokeConnAutoApproval` / `RevokeAllConnAutoApprovals`）。取り消し後の次の要求から承認待ちに戻る。
- 再起動後も有効なものは読み込み直す。表の追加だけなので DB の user_version は上げない。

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

## u05

承認待ちの期限切れに気づけず、出し直しが手作業だった（加藤 K3。expired 3 件、P156-04 は 12/09 に切れたのに気づけず resubmit.sh を自作）。

- **期限を選ぶ**: `execute_command`（と旧名 `request_command_execution`）に `approval_ttl`。`1h` / `8h` / `24h` / `7d` のような長さ（Go の時間表記か日数 `Nd`、最短 5m・最長 30d）。省略時は従来どおり 24h。承認省略で即時実行された要求には効かない。
- **上限は人が決める**: `MCPSettings.MaxApprovalHours`（1〜720、既定 168 = 7 日）。GUI / Web の「MCP待受設定」と headless の `mcp.maxApprovalHours`。上限を超える `approval_ttl` は上限に切り詰め、`notice` で知らせる（誤りにはしない）。省略時の 24h が上限を超えるときも上限に切り詰める（notice なし）。
- **expired を明示**: `get_request_status` は期限を過ぎた要求を、30 秒ごとの掃除を待たずにその場で `state=expired` にして返す。`expired: true` と、`resubmit_request` を案内する `next_action` を付ける。出し直せない種類（ファイル転送、中身を送った `adb_install` / `adb_push`、AI セッションの行）の `next_action` は、`resubmit_request` ではなく元のツール（put_file / get_file、中身を付けて adb_install / adb_push、send_line）で送り直すよう案内する。待機中（`wait_seconds`）に期限が来たら、その時点で待機を終えて返す。承認待ちの要求には `expires_at` と `expires_in_seconds` を付ける。
- **出し直し**: MCP 道具 `resubmit_request(request_id, approval_ttl?, reason?, agent_name?)`。元の要求の接続先（ID で引く）・コマンド・理由・timeout_seconds で新しい要求を作り、必ず人の承認キューに入れる（承認省略は使わない）。`approval_ttl` を省略すると元の要求と同じ長さ（上限で切り詰め）。返り値は新しい `request_id` と `resubmitted_from`（元の ID）、`original_state`。
  - 出し直せる状態: expired / withdrawn / interrupted / failed / auto_failed。rejected（人が拒否した）と未完了の要求は `not_resubmittable`。
  - 同じ元 ID の出し直しが承認待ちで残っていれば、それを `deduplicated: true` で返す（二重に積まない）。出し直しが承認待ちでなくなった後（失敗など）に同じ元 ID で再度出し直すと、もう 1 件作る（どの写しも人の承認が要る）。
  - エージェント用トークンでは自分の要求だけ。ほかのエージェントの要求・AI セッションの行は `not_found`。共有トークンでは `agent_name` が元の要求元と一致すること。専用トークンを持つエージェント名は共有トークンで使えない（N14 と同じ）。
  - 接続先が消えていれば `host_not_found`。
  - 新しい要求は `command_requests.resubmitted_from` に元 ID を持つ（列を追加）。
- **client_request_id**: 重複判定は従来の 24 時間に加え、承認待ちで期限内の要求なら 24 時間を過ぎても同じ要求を返す（7d の要求の再送で二重に積まない）。
- **画面（GUI と Web で同じ frontend）**: 承認キューの各行と詳細に承認期限と残り時間を出す。残りが「承認時間の 1/4（最大 6 時間）」を切った要求は、行を赤い縁取り・「期限間近」バッジにし、キューの上に件数の警告を出し、サイドバーの件数バッジを赤にする。その要求ごとに 1 回、警告トーストを出し、ブラウザが許可していればデスクトップ通知も出す。詳細には「出し直し元」「出し直し先」を出し、出し直されていない expired には resubmit_request の案内を出す。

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
   - 文書タイトルに承認待ちの件数を付ける（`(2) ssh-gate`）。ブラウザのタブで外から分かる。
4. 通知。新しい承認待ちが SQLite と一覧に載った直後（`recordCommandRequest`）に、次を出す。どれも要求の登録を待たせない・失敗させない。
   - イベント `approval:pending`（`requestId, title, purpose, host, agent, risk, command, requestedAt, queuePosition, queueLength, browserNotify`）。frontend は受けたらすぐ一覧を取り直す。
   - GUI 版: `MCPSettings.notifyDesktop`（既定 true）なら Wails の通知 API で OS 通知（macOS 通知センター・Windows トースト・Linux D-Bus）。初回に初期化と許可の確認をする。
   - headless 版: OS 通知は出さず、イベントの `browserNotify=true` で frontend がブラウザの Notification を出す（許可は設定画面のボタンから求める）。同じ要求は 1 ページ 1 回、`tag` でブラウザ全体でも 1 回。
   - Webhook: `MCPSettings.notifyWebhookURL`（空なら送らない）へ Teams 互換の MessageCard を POST する。10 秒で打ち切り、リダイレクトは追わない、同時 4 本まで（超えた分は記録して捨てる）。URL は http(s) で、ユーザー情報を含めない、2048 文字まで（保存時に検査、`invalid_webhook`）。ログには URL のホストだけを書く。
   - 通知に入れるコマンドは AI セッションと同じ規則で秘密情報を伏せ字にし、1 行・200 文字まで。PEM の秘密鍵は BEGIN 行から END 行まで（END が無ければ最後まで、BEGIN の見出しが途中で切れていても）1 つの `[REDACTED:private_key:…]` にまとめる（`redactSecretText`。`aiPEMBegin` / `aiPEMEnd` と同じ形・同じ印。伏せ字は 200 文字に切る前に全体へかける）。OS 通知・ブラウザ通知・Webhook の題名・要約・コマンド欄のどれにも鍵の本文は載らない。Webhook ではエージェント由来の文字列の Markdown 記号をエスケープする。
   - 承認省略で即時実行された要求は通知しない（承認待ちではない）。
   - 制限（承知の上で残す）: Webhook は旧 Office 365 コネクタ向けの MessageCard だけを送る。Teams Workflows の Webhook（Adaptive Card を `attachments` で包む形）には未対応。宛先 URL は管理者だけが設定でき、社内 LAN・localhost も宛先にできる（エージェントからは変えられないので SSRF にはならない）。
   - GUI の OS 通知は初期化を 1 回だけ行い、失敗・利用不可・不許可の理由をログに書く。不許可だった場合は次の承認待ちのたびに許可を確かめ直す（OS の設定で後から許可すれば再起動なしで出る）。
5. 設定は「MCP待受設定」の「承認待ちの通知」（通知する／Webhook URL）。GUI と Web 管理画面で同じ画面・同じ保存（`SaveMCPSettings`）。

**試験**: `notify_test.go`（引数の検査、queue_position、MCP 経由の保存と応答、イベント・OS 通知・ブラウザ通知の振り分け、Webhook の中身とエスケープ・伏せ字、URL 検査、設定の永続化）、`frontend/src/notify.test.js`、`approvals.test.js` と `main.test.js` の u07 節。

## u08

agent_name 不一致で実行が止まる（利用実績で `unauthorized_bypass` 12 回）。

- **エージェント用トークン**で認証した呼び出しで、`agent_name`（`requested_by` も同じ）がトークンの名前と違うときは、エラーにせず**トークン側の名前で上書き**して続ける。結果に `warning`（宣言した名前・使った名前・直し方）を付ける。対象は `execute_command` / `request_command_execution` / `get_command_history`。
- 上書きした実行要求は**承認省略しない**（`force_queue` と同じ扱いで承認キューへ）。名前の食い違いは設定ミスの兆候なので、人が一度目で見る。`agent_name` を省略するかトークン名に揃えれば、これまでどおり承認省略が効く。
- 上書き後にエラー（`host_not_found` など）になった場合も `warning` は付く。「承認キューに入れた」旨の一文は、新しく承認待ちを作ったときだけ付ける（エラーや、同じ `client_request_id` の既存要求を返す重複応答には付けない）。
- **管理者トークン（共有 Bearer）・未認証**の扱いは現状維持。エージェント用トークンを持つ名前を名乗るとこれまでどおり `unauthorized_bypass` で止める。メッセージにはその `agent_name` を出し、そのエージェントのトークンで認証するか別の名前を使うよう案内する。
- 実装：`resolveTokenAgentName` / `withToolWarning`（mcp_server.go）。試験：agent_name_override_test.go。

## u09

request_id を見失う・client_request_id の重複が分からない（not_found 5 回は末尾欠けの ID、重複 8 組）。MCP の共通部分（`mcp_server.go` / `mcp_request_lookup.go`）の変更なので両方のビルドに同じく効く。

- `get_request_status`: 存在しない ID が `REQ-` で始まり `REQ-<13桁の時刻>-`（18 バイト）以上なら前方一致で引く。読める要求（エージェント用トークンなら自分の要求だけ、他エージェントの AI セッション行は除く）が 1 件なら解決し、`request_id` に完全な ID・`resolved_from` に元の値を入れる。複数なら `error_kind=ambiguous_request_id` と `candidate_request_ids`（最大 10）。0 件なら `not_found`。前方一致は字面どおり（LIKE の `%` `_` は効かない・大文字小文字を区別）。時刻まで必須なので、同じミリ秒の要求しか候補にならず一覧には使えない。
- `not_found` には `hint` を付ける（末尾欠け・別のトークンで作った要求・`get_command_history` の `client_request_id`）。他エージェントの要求と未知の ID は同じ形のまま。
- `get_command_history`: `client_request_id` で絞り込める（24 時間の期限なし、呼び出し元エージェントの範囲は従来どおり）。
- `execute_command`: 同じ `agent_name` と `client_request_id`（24 時間）で、接続先（名前、または同じ接続に解決される参照）とコマンドが同じなら既存を `deduplicated: true` で返す。違えば `idempotency_conflict`（`existing_request_id` / `existing_connection` / `existing_command`）を返し、新しい要求は作らない。理由と `timeout_seconds` は比べない。
- `put_file` / `get_file` も同じ: 向き・パス・中身（put の sha256）・上書きの有無・接続先が同じなら `deduplicated`、違えば（execute_command や adb_* で使ったキーも含め）`idempotency_conflict`。理由・`timeout_seconds`・`max_bytes` は比べない（以前は中身が違っても古い要求を deduplicated で返し、人が古い中身を承認するおそれがあった）。

## u10

**問題**: エージェントが毎回 `cd /path && export PATH=...:$PATH && ...` を前置し、4 段以上の詰め込みが 271 回あった。AI セッション（open_session ほか）は実呼び出しが 0 件で、有効にする場所が道具からは分からなかった。

**接続先ごとの実行環境（SSH のみ）**

- `Connection` に `workDir`（作業フォルダ）・`pathPrepend`（PATH の先頭に足すフォルダ）・`env`（`NAME=値`）を持たせる。DB は `connections.work_dir` / `path_prepend_json` / `env_json`（列追加のみ。既定は空で、現状と同じ動き）。
- 編集: GUI と Web 管理画面の接続先編集「AI からのコマンドの実行環境」、設定ファイルの `connections[].workDir` / `pathPrepend` / `env`（`env` は YAML の map）。
- 検査: `workDir` と `pathPrepend` は `/...`・`~`・`~/...` だけ、改行・NUL 不可、`pathPrepend` は `:` 不可で 16 件まで。`env` は 32 件まで、名前は英字・数字・`_`、`PATH` は不可（`pathPrepend` を使う）、重複不可、値に改行不可。誤りは `invalid_env`（field 付き）。シリアルでは保存時に空にする。
- 適用: `execute_command` は承認・リスク判定の後、実行の直前に `cd -- <dir> || { echo ...; exit 201; }`・`export PATH=...:"$PATH"`・`export NAME='値'` を前に付ける（`executeSSH`）。要求の `command` / `executed_command` はエージェントの文字列のまま（`modified_by_human` に影響しない）。移動できなければコマンドは実行せず終了コード 201。
- AI セッション exec モードは最初の `pwd -P` の前に同じ export と cd を流し、初期 cwd を `workDir` にする。各行の台本ではゲートウェイ自身の cwd・上書き環境より前に export を置くので、エージェントの `export` / `unset` が勝つ。接続先の変数はゲートウェイの環境上書きに入れないため、行のリスクは上がらない。`workDir` に入れないときは `connect_failed`（error_kind `workdir_missing`）。shell モードは初期化行の前に `cd ... 2>/dev/null; export ...;` を付ける（入れなければ元のフォルダのまま）。
- リモートのログインシェルは POSIX 互換（sh / bash / zsh / dash）が前提。
- `env` の値は秘密にならない。`list_hosts` は名前しか返さないが、エージェントは `printenv` / `env`（Low リスク）で値を読め、bypass や AI セッションの自動承認で人の目を通らないこともある。DB にも平文で入る。秘密は書かない（GUI・Web 画面の説明と `docs/headless.md` にも同じ注意）。

**list_hosts**: ssh の行に `cwd`・`path_prepend`・`env_names`（名前だけ。値は返さない）・`ai_session_available`（AI セッション機能が有効か）・`ai_session_shell`（mode=shell を許可済みか）を足す。serial の行は従来どおり 4 項目だけ。

**AI セッションの有効化場所**: `ai_session_disabled` の文言、AI セッション道具の説明、`initialize` の instructions に「サイドバーの「AI セッション」→「設定」→「AI セッションを有効にする」（GUI・Web 管理画面）、または設定ファイルの `aiSession.enabled: true`」と `list_hosts` の `ai_session_available` を書く。

**既定値の設定**: 設定ファイルに `aiSession.enabled` を足す（他の節と同じ `seed` / `enforce` の扱い、`config_applied` の kind は `aiSession`）。書かなければ DB の値で、初期値は無効のまま。

## integrate（項目どうしの組み合わせ・v1.04）

u01〜u10 を 1 本にまとめたときに決めたこと。どれも共有のコアに入るので GUI 版と headless 版の両方に効く。

- **ファイル転送（u04）× 自動通過（u03）**: ファイル転送の要求からは接続先の自動通過を設定できない（`auto_unsupported`）。get_file は Medium なので、許すと Medium のコマンドが人の目を通らずに通ってしまうため。画面の選択肢も無効にする（`appr.auto.transferDisabled`）。転送の `risk_reasons` は転送の向きから出す（put は High、get は Medium）。
- **ファイル転送（u04）× 出し直し（u05）**: `resubmit_request` はファイル転送を出し直さない（`not_resubmittable`）。要約の 1 行をコマンドとして承認キューに入れないためと、put_file の中身は終わったあと持っていないため。put_file / get_file を呼び直す。
- **出し直し（u05）× redact（u04）・件名（u07）**: 出し直した要求は元の `redact`・`title`・`purpose` を引き継ぐ。答えには `queue_position` / `queue_length` も付く。
- **execute_command**: `redact`（u04）・`approval_ttl`（u05）・`title` / `purpose`（u07）を同じ要求に一緒に付けられる。agent_name の食い違い（u08）で承認キューに回るときも同じ。
- **agent_name の食い違い（u08）**: put_file / get_file と resubmit_request でも、エージェント用トークンならトークンの名前に置き換えて `warning` を返す（どちらも必ず人の承認を通る）。
- **作業フォルダ（u10）× ファイル転送（u04）**: put_file / get_file の相対パスは SFTP のログインフォルダからで、接続先の作業フォルダ（`workDir`）は使わない。

## integrate（adb の接続先との組み合わせ・v1.04）

feat/adb（phase8-adb.md）を v1.04 に取り込んだときに決めたこと。

- **データベース**: u03〜u10 は表・列を足すだけで版を上げていなかった。adb が v6 に上げるので、v1.04 の移行は **v5 → v6 の 1 段**（`addColumnIfMissing` で adb の 3 列と u03〜u10 の表・列をまとめて足す。移行前に `*.bak-v5` を作る）。v6 の DB は v1.03 では開けない（従来どおり「新しいバージョン（v6）」で止まる）。
- **自動通過（u03）× adb**: 判定は adb の規則（`classifyRiskFor`）。High は従来どおり通さない。`adb_install` / `adb_push`（端末へ書き込む指令）は u04 のファイル転送と同じく自動通過の対象外で、その要求から自動通過も設定できない（`auto_unsupported`）。シリアルも無線 adb のアドレスも無い接続先（`adb:auto`）にも自動通過は作れない（`auto_unsupported`）。照合でも当てない。`RequireApprovalSudo` は adb の判定（`commandUsesSudoFor`）で見る。`risk_reasons` も adb の規則から出す（指令ごとの理由、Android の命令は「Android の pm は High（adb の規則）」の形）。
- **ファイル転送（u04）× adb**: `put_file` / `get_file` は SFTP なので SSH だけ。adb の接続先では `adb_not_supported`（`adb_push` / `adb_pull` を案内）。
- **期限（u05）× adb**: `adb_*` も `approval_ttl` を受け付ける。中身を送った `adb_install`（`apk_base64`）/ `adb_push`（`content_base64`）は中身を 24 時間（`adbFileTTL`）しか持たないので、承認待ちの期限を 24 時間に切り詰めて `notice` で知らせ、`resubmit_request` は `not_resubmittable`（put_file と同じ）。パス指定の指令と adb shell は出し直せる。出し直しの risk は接続先の種類に合わせて判定し直す（以前は SSH の規則で判定していた）。
- **非ゼロ終了（u06）× adb**: adb の終了コードが非ゼロなら `exit_nonzero` → `outcome=completed`。adb の不在・端末の未接続などは `gate_failed`。Android 6 以前の端末は `adb shell` が端末側の終了コードを返さない（shell_v2 が無い）ので 0 になり得る。ツールの説明と README に書いた。
- **件名（u07）・agent_name（u08）× adb**: `adb_*` は `execute_command` を通るので `title` / `purpose` と agent_name の置き換え（`warning`・承認省略しない）がそのまま効く。スキーマにも足した。
- **request_id（u09）× adb**: `adb_fetch_artifact` も get_request_status と同じ前方一致で引ける（複数当たれば `ambiguous_request_id`）。同じ client_request_id で別の adb 操作を送ると `idempotency_conflict`（アップロードは SHA-256 で名前が決まるので、同じ中身の再送は同じ指令になり deduplicated）。
- **作業フォルダ・環境（u10）× adb**: SSH だけ。adb の接続先では保存時に空にし（`normalizeConnEnv`）、設定ファイルに書くと誤り、編集画面にも欄を出さない。`list_hosts` の adb の行は `cwd` などを返さず `ai_session_available: false`。

- **テスト**: `integrate_adb_ux_test.go`（`TestMigrateV103DatabaseToV6`＝v1.03 の実コードで作った `testdata/v1.03.sqlite` を開いて v6 にし、新規の v6 と表・列が一致すること・バックアップ・旧行の読み込み、`TestNewerDatabaseStillRefused`、`TestADBConnAutoApprovalRules`、`TestFileTransferRefusesADBHost`、`TestADBResubmitRules`、`TestADBExitCodeOutcome`、`TestADBToolsTitlePurposeAgentName`、`TestADBFetchArtifactByPrefix`、`TestADBIgnoresConnEnv`）、frontend `editor.test.js`（adb の行に作業フォルダの欄を出さず、空で送る）。v1.03 の実バイナリが移行後の DB を「新しいバージョン（v6）」で拒み、`*.bak-v5` なら開けることは手で確かめた。
