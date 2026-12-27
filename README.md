# ssh-gate

**AI エージェントの SSH 実行に、人間の承認をはさむゲートウェイ。**

`ssh-gate`（リポジトリ名 `ssh-gate-oss`）は、AI エージェント（Claude などの MCP クライアント）の SSH 越しのコマンド実行を **承認キューにためる**、ローカル完結のデスクトップアプリです。エージェントが `execute_command` を呼んでも、人間が GUI で承認するまで実行されません。既定では Low リスクのコマンドでも自動実行しません（secure by default）。自動で通すのは、人が期限付きで許したときだけです。

SSH に加えて、**シリアルポート**の対話コンソールも内蔵しています（こちらは人間の直接操作専用）。
さらに、PC に USB でつないだ **Android 端末（adb）** も接続先にでき、SSH と同じ承認キューを通してエージェントから操作できます。

> `gate` は「ゲート（門番）」。エージェントと実機の間に立つ承認関門です。v1.04 までは内部の名前が `ssh-gete`（打ち間違い）でした。v1.05 で `ssh-gate` にそろえ、旧名のデータ・環境変数・キーチェーンは引き継ぎます（[旧名 ssh-gete からの移行](#旧名-ssh-gete-からの移行)）。

---

## なぜ必要か

一般的な MCP の SSH サーバーは、エージェントの指示をそのまま実行します。判断ミスやプロンプトインジェクション一発が、`rm -rf` や `systemctl stop` を本番で走らせ得ます。`ssh-gate` はその間に「人間が見て承認する画面」を1枚はさみます。

| | 素の SSH ツール | ssh-gate |
|---|---|---|
| エージェントの指示 | 即実行 | 承認キューに保留 |
| Low リスクのコマンド | 自動で実行 | 既定は承認必須（自動で通すのは人が期限付きで選んだときだけ） |
| 誰が・何を・なぜ | 残りにくい | 全件 SQLite に記録 |
| 信頼できるエージェント | — | 人が期限付きで承認省略・接続先の自動通過を付与 |
| 通信範囲 | — | 既定 127.0.0.1 のみ |

---

## 主な機能

- **人間承認ゲートウェイ** — 要求は承認キューへ。GUI で確認し、必要ならコマンドを微修正して実行。
- **MCP サーバー内蔵** — JSON-RPC 2.0 over HTTP で `list_hosts` / `execute_command` / `request_command_execution` / `get_command_history` を提供。
- **リスク分類** — コマンドを High / Medium / Low に推定し、その理由（`risk_reasons`）と一緒に承認画面とエージェントへ返す。`cat '/var/log/my app.log'` のような単一引用符の引数は中身を文字どおりに読むので、読み取り系なら Low のまま。
- **接続先の自動通過** — 承認画面で「この接続先の、承認したリスク（Low か Medium）以下の命令を 8時間・24時間・7日間 自動で通す」を選べる。その接続先への MCP の呼び出しすべて（どのエージェント・トークンからでも）に効く。High、設定の承認必須ルール（既定では `sudo`・Medium の書き込み系・本番タグの接続先）、ファイルの受け渡し、adb の install・uninstall・push は常に毎回承認。自動で通した分も履歴に `auto:` 付きで残り、「自動通過中」の一覧からすぐ取り消せる（GUI・Web 管理画面とも）。
- **承認待ちの通知** — 要求に件名（`title`）と用途（`purpose`）を付けられ、承認画面・一覧・履歴に表示。承認待ちが来ると OS の通知（GUI）／ブラウザ通知（headless）と、任意の Webhook（Teams 互換）で知らせます。
- **監査ログ** — 全要求・実行結果・所要時間を SQLite に記録。接続先を消しても履歴は残す。
- **Android 端末（adb）** — `adb -s <シリアル> shell`、APK のインストール／アンインストール、ファイルの送受信、画面取得、logcat を承認キュー経由で実行。複数台を同時につなげる（接続先ごとに端末のシリアルを結び付ける）。詳細は [docs/spec/phase8-adb.md](docs/spec/phase8-adb.md)。
- **ライブターミナル（SSH / シリアル）** — 承認フローとは別に、人間が直接操作する対話端末。接続先に種別（SSH/Serial）を持たせ、ターミナルはそれに従属する。
- **ローカル完結・最小保持** — 既定の待受は `127.0.0.1:8787`。SSH 鍵パスフレーズは保存せずメモリのみ。任意で Bearer 認証。

---

## ダウンロード

[GitHub Releases](../../releases) から各 OS のバイナリを入手できます。

- **macOS（Apple Silicon / Universal）**：`.app`（zip）。未署名のため初回は `.app` を右クリック →「開く」で許可。
- **Windows（x64）**：`.exe`（zip）。

紹介ページ（ランディングページ）は `web/`（`web/index.html`）にあります。

### 旧名 ssh-gete からの移行

v1.04 までは内部の名前が `ssh-gete`（gate の打ち間違い）でした。v1.05 で実行ファイル・データ・環境変数などの名前を `ssh-gate` にそろえました。**上げるだけで、これまでのデータ・設定・保存したパスワードはそのまま使えます。** 旧名のものは消しません。

| 何が | v1.04 まで | v1.05 から | 引き継ぎ |
|---|---|---|---|
| アプリ・実行ファイル | `ssh-gete.app` / `ssh-gete.exe` / `ssh-gete` | `ssh-gate.app` / `ssh-gate.exe` / `ssh-gate` | 旧アプリは動作を確かめてから消してください |
| データ（GUI） | `<ユーザー設定>/ssh-gete/ssh-gete.sqlite` | `<ユーザー設定>/ssh-gate/ssh-gate.sqlite` | 初回起動で旧ディレクトリの中身をコピー（移動しない）。旧ディレクトリに `MIGRATED-TO-ssh-gate.txt` を置く |
| 環境変数 | `SSH_GETE_*` | `SSH_GATE_*` | 新しい名前が無ければ旧名を読む（起動時に警告を 1 行）。両方あって値が違えば新しい名前を使う（警告を出す）。書き換えを推奨 |
| キーチェーンのサービス名 | `ssh-gete` | `ssh-gate` | 新しい名前に無ければ旧名から読み、新しい名前へコピー（旧名の項目は残す） |
| MCP のサーバー名 | `ssh-gete` | `ssh-gate` | URL は同じなので `claude mcp add ssh-gete …` の登録のまま使える |
| Bundle ID（macOS） | `com.wails.ssh-gete` | `com.wails.ssh-gate` | macOS からは別のアプリに見える（下記） |

- `<ユーザー設定>` は macOS が `~/Library/Application Support`、Linux が `~/.config`、Windows が `%AppData%` です（無いときは `~/.ssh-gete` → `~/.ssh-gate`）。
- **コピーの前に旧版（ssh-gete）を終了してください。** 旧版が動いている間は v1.05 がデータを引き継がずに「旧版（v1.04 以前の ssh-gete）が同じデータを使用中です」と表示して止まります（headless は終了コード 3）。終了してから起動し直せばコピーされます。v1.05 が動いている間は、同じデータで旧版を起動しても旧版が止まります。
- headless を既定の場所（`--data-dir` などの指定なし）で動かしている場合も、同じように旧名のディレクトリからコピーします。
- 移行前のバックアップ（`ssh-gete.sqlite.bak-vN`）と `connections.json.migrated` は平文のパスワードを含むことがあるのでコピーしません。旧名の場所のまま「平文バックアップの削除」に出るので、そこから消せます。
- 新しい場所にすでに `ssh-gate.sqlite` があるときは、何もコピーしません（上書きしません）。
- macOS では別のアプリとして扱われるため、通知の許可・初回の「開く」の確認をもう一度求められます。
- Web 管理画面（headless）は Cookie の名前が変わるため、上げた後に一度ログインし直しになります（再起動でもともとログアウトされます）。
- MCP の登録し直しは任意です。し直すときは `claude mcp remove ssh-gete` のあと、設定画面の「Claude Code に登録するコマンド」（`claude mcp add --transport http ssh-gate …`）を貼ってください。ツール名が `mcp__ssh-gate__…` に変わるので、許可リストに `mcp__ssh-gete__…` を書いていれば合わせて直します。
- 旧版に戻すと、旧版は旧ディレクトリ（コピーした時点）のデータを使います。v1.05 で変えた内容は入りません。
- Docker のイメージは `SSH_GATE_MCP_ADDR` を持っているので、`-e SSH_GETE_MCP_ADDR=…` で上書きしていた場合は `SSH_GATE_MCP_ADDR` に書き換えてください（旧名のままでは効きません）。compose の例のサービス名とボリューム名は旧名 `ssh-gete` / `ssh-gete-data` のまま据え置いています。
- headless（systemd・Docker）の上げ方は [docs/headless.md の「12. v1.04（旧名 ssh-gete）から上げるとき」](docs/headless.md#12-v104旧名-ssh-geteから上げるとき) を見てください。

---

## ソースからビルド

必要環境：Go 1.26 以降、Node.js、[Wails v2](https://wails.io/)。

```bash
# Wails CLI（未導入なら）
go install github.com/wailsapp/wails/v2/cmd/wails@latest

# 開発（ホットリロード）
wails dev

# 配布ビルド（build/bin/ に生成）
wails build
```

SQLite ドライバはピュア Go の `modernc.org/sqlite` を使うため、cgo の C コンパイラは不要です。

```bash
go test ./...   # バックエンドのテスト
```

---

## エージェント（MCP クライアント）からの接続

アプリを起動し、「MCP待受設定」で待受を有効化します（既定 `http://127.0.0.1:8787/mcp`）。MCP クライアント側に、GUI が生成する `mcpServers` 設定（Bearer 有効時は `Authorization` ヘッダ付き）を貼り付けます。

Claude Code なら、設定画面の「エージェントをつなぐ」に出る次の1行をコピーして実行するだけです（URL はこの端末の IP とポート入り）。

```sh
claude mcp add --transport http ssh-gate http://<この端末のIP>:<port>/mcp --header "Authorization: Bearer <token>"
```

トークンは ssh-gate が動いている端末で、起動したまま表示できます（画面に macOS / Linux / Windows 用のコマンドが出ます）。

| 取り出すもの | コマンド |
|---|---|
| 共有 Bearer トークン（管理者用） | `ssh-gate --print-mcp-token` |
| エージェントトークン（発行・作り直し） | `ssh-gate --issue-agent-token <名前>` |
| Web 管理画面の管理トークン（headless） | `ssh-gate --print-admin-token` |

- トークンを作り直しても、前のトークンは「作り直し後の旧トークン猶予」（既定 10 分）の間は使えます。その間に設定を差し替えてください。
- **漏れたトークンをすぐ止めたいときは作り直しでは足りません。** エージェントトークンは「失効」を使ってください。共有 Bearer トークンには失効が無いので、先に猶予を 0 にして保存してから作り直してください。
- 401 の応答には理由（`token_mismatch` / `token_rotated` / `token_revoked` など）と、このサーバーの待受ポートが入ります。`token_mismatch` のときは、別のポートで動く別の ssh-gate に向けていないかを確かめてください。

提供ツール：

| ツール | 役割 |
|---|---|
| `list_hosts` | 登録済み接続先の一覧（`type` で ssh / serial / adb を判別。作業フォルダ `cwd`・AI セッションを使えるか `ai_session_available` も返す） |
| `execute_command` | 実行要求を承認キューへ登録（adb の接続先では `adb shell`。シリアル接続先は実行不可）。`approval_ttl`（`1h` / `8h` / `24h` / `7d` など）で承認待ちの期限を選べる |
| `request_command_execution` | 同上 |
| `get_request_status` | 要求の状態と結果を取得。`wait_seconds` で終わるまで待てる。承認待ちなら `queue_position` / `queue_length` も返す。期限切れは `state=expired`・`expired=true` |
| `resubmit_request` | 期限切れなどの要求を、同じ中身の新しい要求として出し直す（新旧の `request_id` を返す） |
| `get_command_history` | 承認キューと履歴を取得（`client_request_id` で絞り込める） |
| `adb_install` / `adb_uninstall` / `adb_push` / `adb_pull` / `adb_screencap` / `adb_logcat` | Android 端末の操作を承認キューへ登録（`title` / `purpose` / `approval_ttl` は `execute_command` と同じ） |
| `adb_fetch_artifact` | 終わった `adb_pull` / `adb_screencap` の結果（base64・PNG は画像）を受け取る |
| `adb_devices` | PC につながっている Android 端末の一覧（シリアル・機種・結び付いた接続先） |
| `put_file` / `get_file` | SSH の接続先へ SFTP でファイルを書き込む / 読み取る（adb の接続先では `adb_push` / `adb_pull` を使う。必ず承認キュー経由。承認画面にファイル名・サイズ・方向・SHA-256 を表示。上限は「ファイル転送の上限（KB）」、既定 1024 KB。上書きは `overwrite=true` のときだけ） |

`get_request_status` の `wait_seconds` は **30〜45 秒を推奨**します（最大 45。多くの MCP クライアントは 1 回の呼び出しを約 60 秒で打ち切るため）。範囲外の値は拒否せず 0〜45 に丸め、結果の `wait.clamped` / `wait.applied_seconds` で知らせます。終わったかどうかは各要求の `finished`（`true` なら終端状態で、これ以上変わらない）か `all_finished` で判定し、`false` の間は同じ呼び出しを繰り返してください。終端状態の一覧は結果の `final_states` に入ります。

`get_request_status` の `request_id` は、末尾が欠けていても一意に決まる前方一致（`REQ-<13桁の時刻>-` を含む）なら引けます（`resolved_from` に元の値。複数当たると `ambiguous_request_id`）。見つからないときは `not_found` に理由の候補（`hint`）が付きます。エージェント用トークンでは、別のトークンで作った要求は見えません。

`execute_command` の `client_request_id` は 24 時間有効な冪等キーです。同じ接続先・同じコマンドの再送は既存の要求を `deduplicated: true` で返し、接続先かコマンドが違うと `idempotency_conflict` になります。`put_file` / `get_file` も同じで、向き・パス・中身（SHA-256）・上書きの有無・接続先のどれかが違えば `idempotency_conflict` です。GUI 版・headless 版とも同じです。

`execute_command` には任意で `title`（件名・1行・120 文字まで）と `purpose`（用途・1000 文字まで）を付けられます。承認する人は REQ- の ID ではなく件名で要求を見分けられ、通知にも件名が出ます。

```json
{"host": "db-01", "command": "pg_dump -s app", "agent_name": "claude-desktop",
 "title": "P-252 スキーマ取得", "purpose": "移行前のスキーマ差分を確認するため", "reason": "読み取りのみ"}
```

承認待ちの通知は「MCP待受設定」の「承認待ちの通知」で設定します（GUI は OS の通知、headless はブラウザ通知。Webhook URL は両方で使えます）。

> シリアル接続先は対話 GUI 専用で、MCP からは実行できません。

base64 をコマンドに貼り込む代わりに `put_file` / `get_file` を使ってください。`get_file` の内容は `get_request_status` の `content_base64` で受け取ります（メモリにだけ保持）。`execute_command` の `redact`（正規表現の配列）を指定すると、出力の一致箇所を `[REDACTED]` にしてから保存・返却します（署名付き URL やトークンを伏せる用途）。

> 承認待ちの期限は既定 24 時間です。エージェントが選べる上限は「MCP待受設定」の「承認待ち期限の上限（時間）」（既定 168 時間 = 7 日、headless は `mcp.maxApprovalHours`）で決めます。期限の近い要求は承認キューで赤く強調され、期限が近づくと画面に通知が出ます。

結果の読み方（`execute_command` / `get_request_status` / `send_line` 共通）：

| `outcome` | 意味 | `isError` |
|---|---|---|
| `completed` | コマンドが最後まで実行された。終了コードは `exit_code`（`grep` の 1 や意図した `exit 2` など、非ゼロでも `completed`） | 付かない |
| `gate_failed` | ゲート側で実行できなかった（拒否・期限切れ・取り下げ・接続不可・認証失敗・ホスト鍵など。理由は `gate_reason`） | 即時実行のときだけ付く |
| `aborted` | 実行が途中で止まった（タイムアウト・中断。理由は `gate_reason`） | 即時実行のときだけ付く |
| `pending` / `running` | 承認待ち / 実行中 | 付かない |

互換のため `state`（非ゼロ終了は `failed` / `auto_failed`）と `error_kind`（`exit_nonzero`）は従来どおり返します。GUI・Web 管理画面では、非ゼロ終了は「完了（終了コード N）」と表示します。

接続先の編集画面の「AI からのコマンドの実行環境」で、作業フォルダ・PATH に足すフォルダ・環境変数を登録できます（GUI とヘッドレス版の Web 画面のどちらでも、設定ファイルでは `workDir` / `pathPrepend` / `env`）。MCP のコマンドと AI セッションはそこで始まるので、エージェントが毎回 `cd` や `export PATH=...` を付ける必要はありません。

cd や環境変数を保ったまま複数行を送る AI セッション（`open_session` / `send_line` ほか）は既定で無効です。使うときは人が「AI セッション」→「設定」→「AI セッションを有効にする」で有効にします（ヘッドレス版の設定ファイルでは `aiSession.enabled: true`）。

### Android 端末（adb）を使う（macOS の例）

1. `brew install --cask android-platform-tools` で adb を入れる（GUI アプリは PATH を受け継がないため、`/opt/homebrew/bin/adb` → `/usr/local/bin/adb` → `~/Library/Android/sdk/platform-tools/adb` の順にも自動で探します。見つからなければ接続先の「adb のパス」に書く）。
2. 端末で「開発者向けオプション」→「USB デバッグ」を有効にし、USB-C ケーブルで Mac につなぐ（macOS はドライバ不要）。
3. 端末に出る「USB デバッグを許可しますか？」で許可する。
4. 接続先を新規作成し、種別「ADB」→「検出」で端末を選んで保存 →「接続テスト」。**複数台（例：Zebra TC52 と Panasonic FZ-N1）をつなぐときは、接続先ごとに端末のシリアルを必ず設定します。** 未設定のまま2台以上つながっていると、どの端末にも送らず `adb_device_ambiguous` で止まります。

`apk_base64` / `content_base64` で送れる大きさは MCP の `maxBodyKB`（既定 256 KiB）までです。大きな APK は PC 上のパス（`apk_path`）で渡してください。

adb の接続先と v1.04 の機能の関係：

- 接続先の自動通過（承認画面の 8時間・24時間・7日間）は adb の接続先にも使えますが、High の操作（`adb_install` / `adb_uninstall` / `pm uninstall` など）と、端末へファイルを送る `adb_push` は対象外で、毎回承認が要ります。シリアルも無線 adb のアドレスも決めていない接続先（つないだ 1 台に自動で送る設定）には自動通過を設定できません。
- `adb_install` / `adb_uninstall` とゲート PC 上のパスを指定した `adb_push` は、人がエージェントの承認省略のリスク上限を High にしていても、必ず承認待ちになります。
- adb shell のリスクは、`env` / `nice` / `timeout` / `nohup` / `xargs` / `command` / `setsid` / `taskset` / `chrt` / `chroot` / `nsenter` / `strace` などの包み語、`toybox` / `busybox`、`run-as <パッケージ>` を外した中の命令で判定します（`nice pm uninstall …` も `pm uninstall …` と同じ High）。`cmd activity …` は `am …`、`cmd package …` は `pm …` と同じ扱いです。状態を変える `dumpsys`（`dumpsys deviceidle whitelist +…`・`dumpsys battery unplug` など）は Medium、`cmd power reboot`・`setprop sys.powerctl …` は High です。知らない命令の後ろに `rm` や `pm uninstall` のような High の命令名があれば、その行は High にします（SSH の接続先も同じ。`git rm -r` なども High になります）。`watch` / `sg` や `ssh host '…'` のように引用符の中の命令が実行されうる場合は、中の命令で判定します（`grep 'rm -rf' ファイル` のような読み取りは Low のまま）。
- `put_file` / `get_file`・作業フォルダ／PATH／環境変数（`workDir` / `pathPrepend` / `env`）・AI セッションは SSH の接続先だけです。
- 中身を送った `adb_install`（`apk_base64`）/ `adb_push`（`content_base64`）は、送られた中身を 24 時間だけ保持するので、承認待ちの期限も最長 24 時間で、`resubmit_request` では出し直せません（もう一度ツールを呼んでください）。
- `outcome=completed` の `exit_code` は adb の終了コードです。Android 6 以前の端末では `adb shell` が端末側の終了コードを返さず 0 になることがあるので、出力で確かめてください。


---

## セキュリティ設計（要点）

- MCP 経由のコマンドは既定ではリスクに関係なく承認キュー行き（`AutoExecuteLowRisk` は UI から有効化不可）。例外は人が与えた承認省略と接続先の自動通過だけ。
- 要求には `agent_name` 必須。承認省略は人間が明示付与したエージェントのみ。
- 接続先の自動通過は人間が承認画面で期間（8時間・24時間・7日間）を選んだときだけ。範囲はその接続先（ユーザー@ホスト:ポート）と承認したリスク以下に限り、High と設定の承認必須ルール（sudo・本番・書き込み）に当たるコマンドは対象外。承認した要求のエージェントに限らず、その接続先へのどの呼び出しにも効く。
- エージェント用トークンで認証したときは、`agent_name` がトークンの名前と違ってもトークン側の名前に置き換えて続けます（結果に `warning`。その要求は承認省略せず承認キューへ）。
- リスク判定は文字列の型を見る最善努力の検査です。承認省略や接続先の自動通過を Medium まで許すと、判定が High と見抜けなかった命令は人の承認なしに実行されることがあります。Medium の自動通過・承認省略は、それが許される接続先だけで使ってください。
- 知らない命令の引数（引用符の中・`=` の後ろ・オプションに付けた値）にシェルの記号（`;` `&` `|` `$` など）があれば High、`man -P`・`git grep -O`・`git -c core.pager=…`・`ssh -o ProxyCommand=…` のように命令を起動するオプションは値に関係なく High です（`jq '.a | .b'` なども High になります）。
- 承認待ちの通知（OS 通知・ブラウザ通知・Webhook）に載せるコマンドは、AI セッションと同じ規則で伏せ字にします（PEM の秘密鍵はブロックごと）。件名（`title`）と用途（`purpose`）はそのまま載るので、秘密を書かないでください。
- 出力上限・接続/コマンドのタイムアウト・SIGKILL。
- 既定はローカル待受。任意で Bearer 認証・ボディ上限・CORS 制限。
- 鍵パスフレーズは DB 非保存（メモリのみ）。トークンはマスク表示。
- ホスト鍵検証は既定オフ（`SSH_GATE_STRICT_HOSTKEY=1` で厳格化）。

詳細な設計・コード解説は [`docs/解説.md`](docs/%E8%A7%A3%E8%AA%AC.md) を参照してください。

---

## 開発元

[QuickIterate Co., Ltd.](https://quickiterate.com)

## ライセンス

[MIT](LICENSE)
