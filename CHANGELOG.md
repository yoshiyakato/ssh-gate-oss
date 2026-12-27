# 変更履歴

版は `Ver.年月日-その日の通し番号` です。2026-10-31 より前の版は、`main` へ取り込んだコミットの日付から割り当てました。

## Ver.20261227-02（v1.05）

名前の打ち間違いを直しました。v1.04 までは内部の名前が `ssh-gete` でしたが、製品名どおり `ssh-gate` にそろえます。**上げるだけでデータ・設定・保存したパスワードはそのまま使えます**（Docker の compose だけは `.env` の `SSH_GATE_TOKEN` への書き換えが要ります。README の「旧名 ssh-gete からの移行」、docs/headless.md の 12 章）。

- 名前の変更: アプリ・実行ファイル（`ssh-gate.app` / `ssh-gate.exe` / `ssh-gate`。リリースの zip / tar.gz の中身も）、Bundle ID（`com.wails.ssh-gate`。macOS からは別のアプリに見えるので、通知の許可などをもう一度求められます）、データディレクトリ（`<ユーザー設定>/ssh-gate`、`~/.ssh-gate`）、データベース（`ssh-gate.sqlite`）、ロックファイル、環境変数（`SSH_GATE_*`）、キーチェーンのサービス名、MCP のサーバー名（`serverInfo.name`）と設定画面の `claude mcp add` の行、Web 管理画面の Cookie（`__Host-ssh-gate-admin` / `ssh-gate-admin-<ポート>`）と独自ヘッダー（`X-SSH-Gate-*`）、systemd の unit（`ssh-gate.service`）、Docker のイメージ名の例（`ssh-gate:headless`）、Go のモジュール名、紹介ページ（web/）の表記
- 旧名からの引き継ぎ:
  - データベース: 新しい場所に `ssh-gate.sqlite` が無く旧名の `ssh-gete.sqlite` があれば、起動時にコピーする（移動・上書きはしない。`-wal` / `-shm` と、旧ディレクトリなら known_hosts・管理トークン・secrets.json・adb の保存物なども）。GUI も headless の既定の場所も、ユーザーごとの旧ディレクトリ（`<ユーザー設定>/ssh-gete`）から引き継ぐ。旧ディレクトリに `MIGRATED-TO-ssh-gate.txt` を置き、2 回目はコピーしない。headless は secrets.json・管理トークンを読む前にコピーする
  - 平文のパスワードを含みうる移行前のバックアップ（`ssh-gete.sqlite.bak-vN`）と `connections.json.migrated` はコピーせず、旧名の場所のまま「平文バックアップの削除」の一覧に出す（削除もできる）
  - 旧版との同時起動: 旧版が動いている間は引き継がずに止まる（headless は終了コード 3）。v1.05 が動いている間は旧名のロックも持つので、同じデータで v1.04 を起動すると v1.04 が止まる
  - 環境変数: `SSH_GATE_X` が無ければ `SSH_GETE_X` を読む（起動時に警告を 1 行）。両方あって値が違えば `SSH_GATE_X` を使い、`SSH_GETE_X` を使わないことを警告する（名前だけ。値は出さない）
  - キーチェーン: 新しいサービス名に無ければ旧名 `ssh-gete` から読み、新しい名前へコピーする（旧名の項目は残す。削除は両方から）
  - headless: 設定ファイルの `dataDir` が `…/ssh-gate` で DB が無く `…/ssh-gete` にあればそちらを使う。`--data-dir` と環境変数は指定どおり（旧名に DB があれば案内を出す）。`--config` のファイルが無く旧名の場所にあれば案内を出す。`--print-mcp-token` などの単発コマンドは、まだ移行していない旧名のデータベースも読む
- Web 管理画面は Cookie の名前が変わるため、上げた後に一度ログインし直しになります（旧名の Cookie は無視します）
- MCP の URL は変わらないので、`claude mcp add ssh-gete …` で登録したままでも使えます。登録し直しは任意です（し直すとツール名が `mcp__ssh-gate__…` になります）
- Docker: 例の compose のサービス名 `ssh-gete` とボリューム名 `ssh-gete-data`（`docker run` の例も）は、v1.04 のデータをそのまま使えるよう旧名のまま据え置きました。`.env` の `SSH_GETE_TOKEN` は `SSH_GATE_TOKEN` に書き換えてください（例の compose が `SSH_GATE_TOKEN` を求めます）。イメージは `SSH_GATE_MCP_ADDR` を持つので、`-e SSH_GETE_MCP_ADDR` で上書きしていた場合は `SSH_GATE_MCP_ADDR` に書き換えが要ります（旧名のままでは効きません。警告は出ます）
- systemd を新しい名前に移す手順（docs/headless.md 12 章）では、所有者が `ssh-gete` の鍵を `ssh-gate` に直す

## Ver.20261227-01（v1.04）

GUI 版・headless 版（Web 管理画面）の両方に入ります（コアと画面を共有しています）。

- トークンの取り出し・差し替えを楽に（u01）: 設定画面に Claude Code へ貼れる登録コマンドとコピーボタン。`--print-mcp-token` / `--issue-agent-token` / `--print-admin-token`。作り直し後も前のトークンを猶予（既定 10 分）の間だけ受け付ける。漏れたときの止め方を確認ダイアログと設定画面に表示。401 に理由（`error.data.reason`・`port`・`hint`）を返す
- 待ち方（u02）: `get_request_status` の `wait_seconds` は最大 45 秒（推奨 30〜45）。範囲外は拒否せず丸めて `wait` で知らせる。各要求に `finished`、結果に `all_finished` / `final_states`
- リスクの理由と接続先の自動通過（u03）: `risk_reasons` を返し承認画面にも表示。単一引用符の引数の読み取り系は Low。承認画面から接続先ごとに 8時間・24時間・7日間の自動通過（High は対象外・すぐ取り消せる）
- ファイルの受け渡し（u04）: `put_file` / `get_file`（SFTP・必ず人の承認）。`execute_command` の `redact` で出力を伏せ字に
- 期限切れ（u05）: `approval_ttl` で承認待ちの期限を選べる（上限は `maxApprovalHours`、既定 168 時間）。期限の近い要求を強調・通知。期限切れは `state=expired` で返し、`resubmit_request` で出し直せる
- 非ゼロ終了を失敗扱いしない（u06）: `outcome`（completed / gate_failed / aborted）と `gate_reason`。画面では「完了（終了コード N）」
- 承認待ちの通知と件名（u07）: `title` / `purpose` を承認画面・一覧・履歴・通知に表示。OS 通知（GUI）／ブラウザ通知（headless）と Webhook。`queue_position` / `queue_length`
- agent_name の食い違いで止めない（u08）: エージェント用トークンではトークンの名前に置き換えて `warning` を返す（その要求は承認省略しない）
- request_id を見失わない（u09）: 前方一致で引ける・`not_found` に `hint`・`get_command_history` を `client_request_id` で絞り込める。同じキーで中身が違うと `idempotency_conflict`
- 接続先ごとの作業フォルダ・PATH・環境変数（u10）: MCP のコマンドと AI セッションに自動で適用。`list_hosts` に `cwd` / `ai_session_available` ほか
- Android 端末（adb）の接続先（`docs/spec/phase8-adb.md`）: 種別「ADB」を追加。`execute_command` は `adb -s <シリアル> shell` になり、`adb_install` / `adb_uninstall` / `adb_push` / `adb_pull` / `adb_screencap` / `adb_logcat` / `adb_fetch_artifact` / `adb_devices` を追加。すべて既存の承認キュー・リスク判定（Android 用の規則）・監査を通る（`adb_devices` と `adb_fetch_artifact` は端末を操作しないので承認なし）。複数台の同時接続に対応し、接続先ごとに端末のシリアルを結び付ける（未設定で 2 台以上なら `adb_device_ambiguous` で止める）。adb の自動検出（PATH → Homebrew → /usr/local → Android SDK）。接続先の編集画面に「検出」ボタン（`adb devices -l`）
- adb と u01〜u10 の組み合わせ: `adb_*` にも `title` / `purpose` / `approval_ttl` と agent_name の扱い（u08）が効く。接続先の自動通過は High の adb 操作と `adb_install` / `adb_push`（端末へのファイル送信）を通さず、それらの要求から自動通過も設定できない。`put_file` / `get_file` は SSH だけ（adb では `adb_not_supported`。`adb_push` / `adb_pull` を使う）。中身を送った `adb_install` / `adb_push` は承認待ちが最長 24 時間で `resubmit_request` できない。`resubmit_request` は adb の要求を Android の規則で判定し直す。作業フォルダ・PATH・環境変数（u10）と AI セッションは SSH だけ（adb の接続先では設定できず、`list_hosts` は `ai_session_available: false`）。`adb_fetch_artifact` も request_id の前方一致で引ける
- データベースを v6 に更新: v1.03（v5）の DB は起動時にバックアップを取ってから 1 段で v6 にする（adb の列と、上の u03〜u10 の表・列）。v6 の DB は v1.03 以前の版では開けません（「新しいバージョン（v6）で作成されています」で止まる。戻すときは移行前のバックアップを使う）
- 項目どうしの組み合わせ: ファイル転送の要求からは自動通過を設定できない／`resubmit_request` はファイル転送を出し直さず、`redact`・件名・用途を引き継ぐ／ファイル転送と出し直しでも agent_name の食い違いは `warning` で続行
- 出す前の最終監査で直したこと:
  - adb shell のリスク判定: `env` / `nice` / `timeout` / `nohup` / `xargs` / `command` / `stdbuf` / `time` などの包み語、`toybox` / `busybox`、`run-as <パッケージ>` を挟むと Android の規則が当たらず Medium になっていたのを、外した中の命令で判定するよう修正（`nice pm uninstall` などは High）。`cmd activity` は `am` と同じ判定。状態を変える `dumpsys`（`deviceidle whitelist +…`・`force-idle`・`battery set / unplug / reset` など）は Medium。`mksh` / `ash` / `hush` / `toysh` を interpreter（High）に追加
  - `adb_install` / `adb_uninstall`・ゲート PC のパスの `adb_push`・不正な adb 指令は、承認省略のリスク上限を High にしたエージェントでも承認待ちにする（仕様どおり承認省略の対象外）
  - 承認待ちの通知・Webhook のコマンドで PEM の秘密鍵をブロックごと伏せる（END の無いもの・切れたものも）
  - 401 の `hint` の誤りを修正: `--issue-agent-token` は確かめるだけでなくトークンを作り直す（前の値は猶予の間だけ有効）
  - `put_file` / `get_file` の `client_request_id` を別の中身・パス・向き・上書き・接続先で使い回すと `idempotency_conflict`
  - シリアルも無線 adb のアドレスも無い adb の接続先（`adb:auto`）には接続先の自動通過を設定できない（`auto_unsupported`）
  - 接続先の編集の「検出」（`ListADBDevices`）が起動するのは adb（ファイル名 `adb` / `adb.exe`）か保存済みの接続先の adbPath だけ。Web 管理画面からの呼び出しは管理監査に残す
  - 再監査: `setsid` / `taskset` / `chrt` / `chroot` / `nsenter` / `unshare` / `flock` / `logwrapper` / `watch` / `strace` / `ltrace` / `sg` / `runuser` / `setpriv` / `prlimit` / `systemd-run`（と Android の `toolbox`）を包み語として読む（SSH・adb とも。`setsid rm -rf /` などが Medium だった）。読めないオプション・シェルを起こす形は High。`newgrp` は High。知らない命令の後ろに High の命令名（`rm`・`dd`・`reboot`・`pm uninstall`・`svc power reboot` など）があれば High にする保険を追加（厳しい側に倒すため `git rm -r`・`docker rm -f`・`sort -o /etc/passwd` なども High になる）。`cmd power reboot / shutdown` と `setprop sys.powerctl` は High。`adb_uninstall` と `adb_push`（local_path）のツール説明に、承認省略（リスク上限 High でも）が効かないことを書いた
  - 2 回目の再監査: `watch`（`-x` なし）と `sg` は後ろを `sh -c` で実行するので、引用符の中も 1 行のシェルとして判定（`watch -n1 'rm -rf /x'` が Medium だった）。知らない命令の後ろの引用符の引数（`ssh host 'rm -rf /'`・`tmux new '…'` など）も中が High なら High。`grep 'rm -rf'` のような読み取りは変わらない。`man rm`・`type rm`・`git grep reboot`・`dpkg -l kill`・`apt show passwd`・`whatis` / `apropos` / `locate` は保険の対象から外す（Medium のまま）。adb の `am` の `REBOOT`・`ACTION_SHUTDOWN`・`REQUEST_SHUTDOWN` は High
  - 3 回目の再監査: 例ごとの手当てをやめて一般則にした。読み取り専用でない命令の引数（語全体・`=` の後ろ・`-x` に付けた値）にシェルの記号があれば High、空白を含めば 1 行のシェルとして判定（`ssh host 'id;reboot'`・`foo --cmd='rm -rf /'` が Medium だった）。`man -P/--pager/-H/--html`・`git grep -O`・`git -c core.pager=…` など・`ssh -o ProxyCommand=…` / `-F` は値に関係なく High。`git commit/tag/merge -m` の文は見ない。代わりに `jq '.a | .b'`・`sed 's/(a)/b/'`・`curl -d 'a=1&b=2'`・`git -c core.pager=x log` なども High になる
  - リスク判定は最善努力の検査で、Medium まで自動通過・承認省略を許すと High と見抜けなかった命令が人の承認なしに実行されうる。Medium の窓はそれが許される接続先だけで使うこと
  - 期限切れの要求の `next_action` は、出し直せない種類（ファイル転送・中身を送った `adb_install` / `adb_push`・AI セッションの行）に `resubmit_request` を案内しない

## Ver.20261102-01（v1.03）

- 画面左下にバージョンが表示されない不具合を修正
- Windows で起動時のウィンドウを画面に収めるように修正（タイトルバーが画面外に出ていた）。最小サイズを 1000x560 に変更
- 依存を更新: Wails 2.17、admin-lte 4.10、vitest 5.0.5、GitHub Actions ほか
- admin-lte の自動ダークモードを無効化
- CI の Node を 24 に変更

## Ver.20261031-02（v1.02）

- 画面左下の QuickIterate の上にバージョンを表示

## Ver.20261031-01

- コマンド実行（非ゼロ終了を含む）や AI セッションの接続に成功したときも、古い「接続エラー」の表示を消すように修正

## Ver.20261028-02（v1.01）

- セキュリティキー（Secure Enclave / FIDO）の鍵を ssh-agent 経由で使えるように変更
- 接続テストに成功したら、古いターミナルのエラー表示を消すように修正

## Ver.20261028-01

- v1: 安全性の作り直し、マルチセッション、headless / Web 管理、AI 専用セッション、シグナル送信

## Ver.20260707-01（v0.1.0）

- 初回公開
