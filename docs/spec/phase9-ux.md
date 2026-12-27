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
- 効かない場合：`force_queue`、設定の承認必須ルール（sudo・本番タグ・書き込み系）に当たるコマンド。作る時点で必ず効かないもの（書き込み系ルールが有効な Medium、本番ルールが有効な本番タグの接続先）は `auto_rule` で断る。High は `auto_high`、AI セッションの行は `auto_unsupported`、期間が 8/24/168 以外は `invalid`。いずれも要求は承認待ちのまま。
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
