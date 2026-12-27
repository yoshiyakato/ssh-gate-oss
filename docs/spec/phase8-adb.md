# フェーズ8 設計：Android 端末（adb）の接続先

- 目的：ssh-gete を動かしている PC に USB（または adb over TCP/IP）でつないだ Android 端末を、SSH の接続先と**同じ承認キュー・リスク判定・監査**を通して MCP から操作できるようにする。業務端末（例：Zebra TC52、Panasonic TOUGHBOOK FZ-N1）の調査・設定・アプリ入れ替えを、人の承認つきでエージェントに任せるための機能。
- 前提にする仕様：design-v1.md §5.3（MCP）、approval.go（`approve` / `transitionRequest` / `needsHumanApproval`）、risk.go（許可リスト方式）、phase4-serial-patch.md（第2の接続種別を足したときの作法）。
- 方針：**接続種別を1つ足すだけで、承認と監査の経路は増やさない。** adb の操作はすべて `command_requests` の1行になり、実行は `executeSSH` の入口で adb に振り分ける。ssh / serial の挙動は変えない。
- 実装：`adb_exec.go`（設定・adb の検出・端末の解決・実行・リスク・成果物）、`adb_mcp.go`（MCP ツール）、`adb_proc_*.go`（Windows でコンソール窓を出さない）。テストは `adb_test.go` と偽の adb（`adb_fake_test.go`）。

---

## 0. 結論（要約）

1. 接続種別 `ADB`（設定ファイルでは `type: adb`）を追加する。持つ値は `adbPath`（adb 実行ファイル。空なら自動検出）、`adbSerial`（端末のシリアル）、`adbTransport`（無線 adb の `ホスト:ポート`。空なら USB）。host・user・認証・シリアルポートの値は保存時に消す。
2. **端末への命令は必ず `adb -s <シリアル>` で送る。** `adbSerial` が空のときは、`adb devices -l` に出る端末がちょうど1台のときだけそのシリアルを使う。2台以上なら `adb_device_ambiguous` で止め、adb に選ばせることはしない。
3. `execute_command` は adb の接続先では `adb -s <シリアル> shell <コマンド>` になる。承認・承認省略・`client_request_id`・タイムアウト・出力上限は SSH と同じ。
4. ファイルとパッケージの操作は `#adb ...` という**指令**（§5.2）を承認キューに入れて行う。`#` で始まるので、シェルのコマンドと取り違えることはない。人は承認画面で指令の中身（APK のパス・SHA-256・端末のパス）を読める。
5. MCP ツール `adb_install` / `adb_uninstall` / `adb_push` / `adb_pull` / `adb_screencap` / `adb_logcat` は指令を組み立てて `execute_command` と同じ処理に渡す。`adb_fetch_artifact` は取得したファイル・画面を返し、`adb_devices` は接続中の端末を列挙する（どちらも端末を操作しないので承認なし）。
6. リスクは Android 向けの規則で判定する（§6）。`install` / `uninstall` は常に High（承認省略不可。人がエージェントのリスク上限を High にしていても承認待ち）。`pm uninstall`・`pm clear`・`reboot`・`rm` などは High、`settings put`・`am force-stop`・`input` などは Medium、`getprop`・`dumpsys`・`pm list`・`ls`・`cat`・`logcat -d` は Low。
7. 実行先の指紋は `adb:<シリアル>`。要求後に接続先のシリアルを変えると、承認は `target_changed` で拒まれる。
8. DB は user_version を 6 に上げ、`connections` に `adb_path` / `adb_serial` / `adb_transport` を足す。
9. GUI：接続先の編集画面に種別「ADB」、シリアル・無線 adb・adb のパスの欄、「検出」ボタン（`adb devices -l` の結果を候補に出す）を足す。「検出」（`ListADBDevices`）が起動するのは、空（自動検出）・保存済みの接続先の `adbPath`・ファイル名が `adb`（Windows は `adb.exe`）のパスだけで、ほかのパスは断る。Web 管理画面からの呼び出しは管理監査（admin_audit）に `adbPath` を残す。adb の接続先にはターミナルを開かない。

---

## 1. 想定する構成

```
Claude（Linux サーバー）──HTTP(MCP)──▶ ssh-gete（PC：macOS / Windows / Linux）──adb──USB──▶ Android 端末（1台以上）
                                               └─ 人がここで承認する
```

- 主な設置先は **MacBook Pro（macOS・Apple Silicon）で動く GUI 版**。Windows・Linux・headless 版でも同じコードで動く。
- 1台の PC に複数の端末（例：TC52 と FZ-N1）を同時につなぐことを前提にする。接続先1つにつき端末1台を `adbSerial` で結び付ける。

### 1.1 macOS での準備

1. platform-tools を入れる：`brew install --cask android-platform-tools`（`/opt/homebrew/bin/adb` に入る）。Android Studio の SDK（`~/Library/Android/sdk/platform-tools/adb`）でもよい。
2. 端末で「開発者向けオプション」→「USB デバッグ」を有効にする（Zebra は「設定 → 端末情報 → ビルド番号」を7回タップ、Panasonic も同様）。
3. USB-C ケーブルで Mac につなぐ。**macOS ではドライバは不要。**
4. 端末に出る「USB デバッグを許可しますか？」で、この Mac の RSA 鍵指紋を確認して許可する（「このパソコンからは常に許可」を推奨）。許可前は `unauthorized` と表示され、ssh-gete は `adb_unauthorized` を返す。
5. ssh-gete の接続先画面で種別「ADB」を選び、「検出」で端末を選んで保存し、「接続テスト」を押す。

> GUI アプリはログインシェルの PATH を受け継がないため、Homebrew の adb が PATH にあってもアプリからは見えないことがある。§3.2 の順で探すので通常は設定不要。見つからないときは `adbPath` に絶対パスを書く。

### 1.2 Windows（参考）

- Google の USB ドライバ（または端末メーカーのドライバ）が必要な場合がある。platform-tools の zip を展開し、`adbPath` に `C:\...\platform-tools\adb.exe` を書くか PATH に入れる。`%LOCALAPPDATA%\Android\Sdk\platform-tools\adb.exe` は自動で探す。
- adb.exe はコンソール窓を出さずに起動する（`CREATE_NO_WINDOW`）。

---

## 2. 用語

| 用語 | 意味 |
|---|---|
| シリアル | `adb devices` の左列。`adb -s` に渡す値。無線 adb では `ホスト:ポート` |
| 指令 | `#adb ` で始まるコマンド文字列。ゲート PC 側で adb のサブコマンドに変換する（§5.2） |
| 成果物 | `#adb pull` / `#adb screencap` が PC に保存したファイル（§7） |

---

## 3. 設定

### 3.1 接続先の項目

| 項目（JSON / YAML） | DB 列 | 既定 | 説明 |
|---|---|---|---|
| `type: ADB`（YAML は `adb`） | `type` | — | 大文字小文字は問わない。保存時は `ADB` |
| `adbPath` | `adb_path` | 空 | adb 実行ファイル。空なら §3.2 の順で自動検出。`~/` は展開する。ファイル名だけ（`adb`）なら PATH を引く |
| `adbSerial` | `adb_serial` | 空 | 端末のシリアル。表示可能な ASCII 1〜128 文字（空白不可）。**複数台をつなぐなら必須** |
| `adbTransport` | `adb_transport` | 空 | 無線 adb の `ホスト:ポート`（`tcp:` の接頭辞は外す）。空なら USB |
| `commandTimeout` | 既存 | 30 | 1回の実行のタイムアウト（秒）。`timeout_seconds` で上書きできる |
| `connectTimeout` | 既存 | 10 | 接続テストの待ち時間（秒）。端末探しの上限 15 秒に足す |

- 保存時（`saveConnection`）に host / user / credential / シリアルポート / 通信パラメータを空にし、認証方式を鍵（パスワードなし）に戻す。SSH や Serial に戻したときは adb の3項目を空にする。
- 検証エラーは `invalid_adb` と `field`（`adbSerial` / `adbTransport` / `adbPath`）で返し、編集画面がその欄を赤くする。

設定ファイル（`--config`）の例：

```yaml
connections:
  - name: tc52
    type: adb
    adbSerial: "20123B4567"
    description: Zebra TC52（倉庫）
  - name: fzn1
    type: adb
    adbSerial: "FZN1A00123"
  - name: tc52-wifi
    type: adb
    adbTransport: 192.168.1.20:5555
```

`type: adb` に host / port / user / auth / keyPath / パスワード類 / シリアルポート類を書くとエラー、ほかの種別に adb の項目を書いてもエラーにする。

### 3.2 adb の探し方（`resolveADBBinary`）

1. `adbPath` が書いてあればそれだけを使う（無ければ `adb_not_found`。ほかへは落ちない）。
2. PATH の `adb`。
3. `ANDROID_HOME` / `ANDROID_SDK_ROOT` の `platform-tools/adb`。
4. OS ごとの定位置：
   - macOS：`/opt/homebrew/bin/adb` → `/usr/local/bin/adb` → `~/Library/Android/sdk/platform-tools/adb`
   - Windows：`%LOCALAPPDATA%\Android\Sdk\platform-tools\adb.exe`
   - Linux：`/usr/local/bin/adb` → `/usr/bin/adb` → `~/Android/Sdk/platform-tools/adb`

見つかった場所と探し方（`source`：`config` / `PATH` / `homebrew` / `usr-local` / `android-sdk` など）は、`list_hosts` の `adb` 欄、`adb_devices`、接続テストの結果に出す。見つからなければ探した場所の一覧をエラーに出す。

---

## 4. 保存（storage.go）

- `connections` に `adb_path TEXT NOT NULL DEFAULT ''`、`adb_serial TEXT NOT NULL DEFAULT ''`、`adb_transport TEXT NOT NULL DEFAULT ''` を `addColumnIfMissing` で足す（既存の列の追加と同じ流儀）。
- `schemaVersion` を 6（`adbSchemaVersion`）に上げる。古い版は `type='ADB'` を SSH と読んでしまうため、v6 の DB を古い版で開かせない（既存の「新しいバージョンで作成されています」で止まる）。上げる前のバックアップ `*.bak-v5` は既存の仕組みで作られる。
- `command_requests` は変えない。adb の要求も同じ表の1行。
- v1.04 では u03〜u10（phase9-ux.md）の表・列も同じ v6 で入る（それらは版を上げていなかった）。v5 → v6 は 1 段で、adb の 3 列と u03〜u10 の列をまとめて足す。

### 4.1 v1.04（u01〜u10）との組み合わせ

phase9-ux.md の「integrate（adb の接続先との組み合わせ）」にまとめた。要点：自動通過は High と install / push を通さない、put_file / get_file と workDir・PATH・env・AI セッションは SSH だけ、中身を送った install / push は承認待ち最長 24 時間で出し直し不可、`adb_*` も `title` / `purpose` / `approval_ttl` を受け付ける。

---

## 5. 実行

### 5.1 端末の解決（`resolveADBTarget`）

1. §3.2 で adb を探す。
2. `adb devices -l` を実行する（上限 15 秒）。
3. `adbTransport` があり、そのアドレスが `device` 状態で出ていなければ `adb connect <アドレス>` を実行し、もう一度列挙する。
4. 使うシリアルを決める：
   - `adbSerial`（無ければ `adbTransport`）がある：その行を探す。無ければ `adb_device_not_found`、`unauthorized` なら `adb_unauthorized`、`offline` などは `adb_offline`。
   - どちらも空：全端末がちょうど1台で `device` 状態ならそれを使う。2台以上つながっていれば（状態を問わず）`adb_device_ambiguous` とし、メッセージに全端末のシリアルと機種を並べる。0台なら `adb_device_not_found`。
5. 以降の adb 呼び出しはすべて `-s <決めたシリアル>` を付ける。

実行先の指紋（`targetFingerprint`）は `adb:<adbSerial または adbTransport>`、どちらも空なら `adb:auto`。要求時と承認時で違えば `target_changed`。`adb:auto` の接続先には接続先の自動通過（u03）を設定できない（`auto_unsupported`。つなぐ端末が替わっても効いてしまうため。シリアルを設定する）。

### 5.2 コマンドと指令

| 要求されたコマンド | 実行する adb | 結果 |
|---|---|---|
| 普通のコマンド（例 `getprop ro.product.model`） | `adb -s S shell <コマンド>`（1引数で渡す） | stdout / stderr / 端末側の終了コード |
| `#adb install [-r] [-d] [-g] [-t] <src>` | `adb -s S install [...] <ファイル>` | adb の出力（`Success` / `Failure [...]`） |
| `#adb uninstall [-k] <パッケージ>` | `adb -s S uninstall [-k] <パッケージ>` | 同上 |
| `#adb push <src> <端末のパス>` | `adb -s S push <ファイル> <端末のパス>` | 同上 |
| `#adb pull <端末のパス>` | `adb -s S shell stat -c %s:%F '<パス>'` で通常ファイルかとサイズを確かめてから `adb -s S pull <パス> <成果物>` | 成果物（§7）の名前・サイズ・SHA-256 |
| `#adb screencap` | `adb -s S exec-out screencap -p` | PNG を成果物に保存 |
| `#adb logcat [-t N] [タグ:優先度 ...]` | `adb -s S logcat -d -t N [...]`（N 既定 500、上限 5000） | stdout（`maxOutputKB` で切り詰め） |

- `<src>` はゲート PC 上の**絶対パス**か `upload:<SHA-256>`（MCP で送られた中身、§7.2）。install のパスは `.apk` で終わること。
- 端末のパスは `/` で始め、`'` `"` `\` `` ` `` `$` と制御文字を含めない（`stat` に一重引用符で渡すため、また意味を変える文字を入れさせないため）。pull は末尾 `/` 不可（ディレクトリは拒否）。
- パッケージ名は `^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z0-9_]+)+$`。logcat のフィルタは `^(タグ|\*):[VDIWEFS]$`。
- 語の区切りは空白。`"..."` で囲むと空白を含められる（Windows のパス）。エスケープは無い。
- 指令の書式が不正なら、キューには入る（人の修正もあり得るため）がリスクは High、実行すれば `adb_invalid` で失敗する。MCP ツールからの不正な入力は、キューに入れる前に JSON-RPC の invalid params で返す。
- 人は承認画面で指令を書き換えられる。書き換え後のリスクは §6 で判定し直し、上がった場合は既存どおり確認が要る（`risk_increased`）。

### 5.3 MCP ツール

共通の入力：`host`（必須）、`reason`、`agent_name`、`client_request_id`、`force_queue`、`timeout_seconds`。応答は `execute_command` と同じ（`request_id`、`state`、`risk`、`requires_approval` ...）。

| ツール | 入力 | 指令 | リスク |
|---|---|---|---|
| `adb_install` | `apk_path` か `apk_base64`（どちらか一方）、`reinstall`(-r)、`allow_downgrade`(-d)、`grant_permissions`(-g)、`allow_test_apk`(-t) | `#adb install ...` | High |
| `adb_uninstall` | `package`、`keep_data`(-k) | `#adb uninstall ...` | High |
| `adb_push` | `local_path` か `content_base64`、`remote_path` | `#adb push ...` | `content_base64` は Medium、`local_path` は High |
| `adb_pull` | `remote_path`、`include_content` | `#adb pull ...` | Low |
| `adb_screencap` | `include_content` | `#adb screencap` | Low |
| `adb_logcat` | `lines`、`filter`（配列） | `#adb logcat -t N ...` | Low |
| `adb_fetch_artifact` | `request_id` | — | 承認なし |
| `adb_devices` | `host`（その接続先の adbPath を使う。省略可） | — | 承認なし |

- `adb_pull` / `adb_screencap` が承認省略で**その場で終わった**ときは、応答に `artifact`（`name` / `size` / `sha256` / `mime_type` / `content_base64`）を付け、PNG なら MCP の image ブロックも付ける。承認待ちになったときは、終わってから `adb_fetch_artifact` で受け取る。
- `adb_fetch_artifact` は、エージェント用トークンで認証した場合は自分の要求だけを返す（`get_request_status` と同じ、ほかは `not_found`）。終わっていなければ `not_finished`。
- `adb_devices` は `adb devices -l` を実行するだけで端末に命令しないため承認を挟まない（`list_hosts` と同じ扱い）。各端末について `serial` / `state` / `model` / `product` / `device` と、そのシリアルに結び付いた接続先名 `bound_hosts` を返す。
- adb の接続先以外を `host` にすると `not_adb_host`。
- `list_hosts` の adb の行：`name`、`type: "adb"`、`executable: true`、`tags`、`description`、`connected`（実行中があるか）、`inflight`、`pending_approvals`、`device_serial`、`transport`（`usb` / `tcp`）、`adb`（`found` / `source` / `path`）。端末への問い合わせはしない（遅くなるため。端末の状態は `adb_devices` で見る）。
- `execute_command` のツール説明に「adb の接続先では adb shell」を書き足す。

### 5.4 承認と監査

- 承認キュー・承認省略・期限切れ・`DisconnectConnection` による中止・終了時の中断・`interrupted` の扱いは SSH と同じ（実行の予約 `reserveExec` も同じ）。
- `RequireApprovalSudo` は adb の判定（`commandUsesSudoFor`）を使う。`su` は High なので常に人の承認になる。
- 監査は `command_requests` にそのまま残る（要求・実際に実行した指令・承認者・stdout/stderr・終了コード・error_kind）。アップロードは SHA-256 が指令に入るので、どの中身を入れたかが追える。
- エージェントに返す stderr のうち、ゲート側のエラー詳細（PC 上のパスなど）は `agentStderr` が error_kind ごとの固定文に置き換える（§8）。

---

## 6. リスク判定

### 6.1 指令

| 指令 | リスク | 理由 |
|---|---|---|
| install / uninstall | High | アプリの入れ替えは端末の挙動を変える。承認省略の対象にしない（人がリスク上限を High にした強制の承認省略でも承認待ち） |
| push（`upload:`） | Medium | 端末への書き込み |
| push（ゲート PC のパス） | High | ゲート PC の任意のファイルを端末に出せてしまう（pull と組むと持ち出せる）。install / uninstall と同じく、強制の承認省略でも承認待ち |
| pull / screencap / logcat | Low | 読むだけ |
| 書式が不正 | High | 読めないものは High（既存の方針）。強制の承認省略でも承認待ち |

`needsHumanApproval` は、承認省略（強制の High を含む）を見る前に、install / uninstall / ゲート PC のパスの push / 不正な指令を承認待ちにする（`adbAlwaysHumanDirective`。put_file / get_file と同じ扱い）。中身を送った push（`upload:`）は Medium で、通常の承認省略の規則に従う。

### 6.2 adb shell のコマンド（`analyzeADBCommand`）

既存の `analyzeCommand` と同じく、クォート・`$`・リダイレクトなど読めないものは High、`;` `|` `&&` で区切った各部分の最大を取る。各部分は、先頭の `VAR=値` と既存の判定が知っている包み語（`env`・`nice`・`ionice`・`timeout`・`nohup`・`xargs`・`command`・`stdbuf`・`time`・`sudo`・`doas`、再監査で足した `setsid`・`taskset`・`chrt`・`chroot`・`nsenter`・`unshare`・`flock`・`logwrapper`・`watch`・`strace`・`ltrace`・`sg`・`runuser`（`-u` の形だけ）・`setpriv`・`prlimit`・`systemd-run`）を外したあとの命令に Android の規則を当て、該当しなければ既存の規則（`ls`・`cat` は Low、`rm`・`reboot`・`kill` は High など）に落とす（`analyzeSegmentWith` に Android の規則 `androidSegmentRule` を渡す）。包み語を挟むと既定の Medium に落ちていた（最終監査で指摘）。包み語を通したものは Low にはならない（Medium 以上）。

| コマンド | リスク |
|---|---|
| `getprop`、`dumpsys`（状態を変える使い方を除く。下記）、`pm list|path|dump`、`cmd package list ...`、`settings get|list`、`wm size|density`（値なし）、`logcat -d`、`screencap`（ファイル指定なし）、`content query` | Low |
| `setprop`、`input`、`am`（下記以外）、`settings put|delete|reset`、`pm` のその他（install・disable・grant など）、`svc`、`cmd` のその他、`monkey`、`screenrecord`、`uiautomator`、`ime`、`logcat`（`-d` なし、または `-c` など）、`wm` の変更 | Medium |
| `pm uninstall|clear|reset-permissions|trim-caches`、`cmd package uninstall ...`、`cmd activity broadcast ... MASTER_CLEAR`、`cmd power reboot|shutdown`、`setprop sys.powerctl ...`、`am ... REBOOT / ACTION_SHUTDOWN / REQUEST_SHUTDOWN`、`svc power reboot|shutdown`、`am broadcast ... MASTER_CLEAR / FACTORY_RESET`、`wipe`、`recovery`、`vdc`、`sm format|partition|forget`、`su`（既存の interpreter 扱い）、`rm`・`reboot` など既存の破壊的コマンド | High |

`toybox <cmd>` と `busybox <cmd>` は `<cmd>` として判定する（包み語の後ろでも、`toybox nice pm clear` のように中に包み語があっても同じ）。`busybox` だけ・オプション付きは既存どおり High（interpreter 扱い）。

- `cmd package …` は `pm …`、`cmd activity …` は `am …` として判定する（`cmd -w …` のように先頭のオプションは読み飛ばす）。
- `run-as <パッケージ> <コマンド…>` は包み語として扱い、パッケージ名（と `--user <番号>`）を読み飛ばして中のコマンドを判定する。結果は Medium 以上。コマンドが無い（アプリの権限でシェルを開く）・読めないオプションは High。
- `dumpsys` は端末の状態を変える使い方を Medium にする: `set`・`reset`・`unplug`・`force-idle`・`unforce`・`step`・`enable`・`disable`・`whitelist`・`tempwhitelist`・`set-standby-bucket`・`run`・`--reset`・`--enable`・`--disable` などの語、`+` で始まる引数、`deviceidle`・`battery`・`jobscheduler`・`usagestats`・`power`・`netpolicy` のサービス名の後ろに引数があるもの。`dumpsys battery`・`dumpsys meminfo <pkg>` のような読み取りは Low のまま。
- `mksh`・`ash`・`hush`・`toysh`・`newgrp` も既存の interpreter（High）に足した（SSH の判定にも効く）。`su -c`・`script -c` は従来どおり interpreter で High。
- 再監査で足した包み語は、オプションを一覧で読み、読めないオプション・シェルを起こすオプション（`flock -c`・`sg -c`・`runuser -c / -l`・`systemd-run -S`・`taskset -p`・`chrt -p`・`setpriv -d` など）・コマンドが無い形（`chroot <root>`・`nsenter`・`unshare`・`runuser`・`setpriv`・`prlimit`・`systemd-run` だけ。シェルが起きる）は High。前に読む語（`taskset` のマスク、`chrt` の優先度、`chroot` の root、`flock` のファイル、`sg` のグループ）は読み飛ばす。`chroot`・`nsenter`・`unshare`・`sg`・`runuser`・`setpriv`・`systemd-run` は `sudo` と同じく `RequireApprovalSudo` の対象。SSH の判定（`risk.go` の `wrappers`）も同じ表を使う。`toolbox`（古い Android の multi-call）は `toybox` と同じ。
- **後ろの語の保険**（`laterHighCommand`）: 知らない命令（既定の Medium）や Android の規則で Medium になった命令の後ろに、それだけで High の命令名（`rm`・`dd`・`reboot`・`mkfs*` など `destructiveCommand` の名前、interpreter、adb では High になる `pm`・`svc`・`wipe`・`sm`・`am`・`cmd`・`setprop` など）があれば High にする。包み語の一覧から漏れたものが出ても High が Medium に下がらないようにするため（引数を命令として実行するかは分からないので、厳しい側に倒す）。代わりに `git rm -r x`・`docker rm -f c`・`pip install dd`・`cp a /etc/passwd`（`passwd` と読む）・`input text kill` なども High になる。読み取り専用の許可一覧（`ls`・`cat`・`grep` など）に当たる命令は対象外で Low のまま。命令名のような語が 64 を超える部分は High（判定の手間を抑えるため）。
- **引用符の中の命令**（2 回目の再監査）: `watch`（`-x` / `--exec` なし）と `sg` は後ろを `sh -c` に渡すので、後ろの語をつないで 1 行のシェルとして判定し直す（`watch -n1 'rm -rf /x'`・`sg grp 'rm -rf /'` は High）。包み語の後ろの命令名が空白を含む（引用符で囲まれた）ときも同じ。知らない命令（または Android の規則で Medium）の後ろの、空白を含む語（単一引用符の引数）も 1 行として判定し、中が High なら High（`ssh host 'rm -rf /'`・`tmux new '…'`・`capsh -- -c '…'`・`parallel '…'`・`foo -c '…'`）。読み取り専用の許可一覧の命令（`grep 'rm -rf' f`・`echo '…'`）は対象外で Low のまま。二重引用符は従来どおり High、adb ではどの引用符も High。
- 引数が名前・検索語で実行されない命令（`man`（`-P` / `-H` / `--pager` / `--html` なし）・`type`・`whatis`・`apropos`・`locate`・`whereis`・`git grep`（`-O` なし）・`dpkg -l / -s / -L / -S`・`apt` / `apt-cache` の `show` / `search` / `policy` / `list` など・`rpm -q`）は後ろの語の保険の対象外（`man rm` は Medium のまま）。
- **引数の中に隠れた命令の一般則**（3 回目の再監査。SSH・adb 共通の `laterHighCommand`）: 読み取り専用の許可一覧に無い命令では、後ろの各語について (a) 語全体、(b) 最初の `=` の後ろ、(c) `-` と英字 1 文字で始まる語ではその文字の後ろ、を見る。どれかにシェルの記号（`;` `&` `|` `$` `` ` `` `(` `)` `{` `}` `<` `>` 改行。`${IFS}` も `$` で当たる）があれば High。無ければ、空白を含むものは 1 行のシェルとして判定し、High なら High（`ssh host 'id;reboot'`・`foo --cmd='rm -rf /'`・`foo -e'rm -rf /'` など）。読み取り専用の命令（`grep 'a|b'`・`echo 'a;b'`）は対象外で Low のまま。`git commit` / `git tag` / `git merge` の `-m` / `--message` の文は実行されないので見ない。厳しい側に倒すため `jq '.a | .b'`・`sed 's/(a)/b/'`・`curl -d 'a=1&b=2'`・`kubectl … -o jsonpath='{…}'` なども High になる。
- **命令を起動するオプション**は値の形（続けて書く・`=`・次の語）や中身に関係なく High: `man -P` / `--pager` / `-H` / `--html`（省略形 `--pag` なども）、`git grep -O` / `--open-files-in-pager`（`--open`）、`git -c` の `core.pager`・`core.sshCommand`・`core.editor`・`alias.*`・`pager.*`・`credential.helper` など、`ssh` / `scp` / `sftp` の `-o ProxyCommand`・`LocalCommand`・`KnownHostsCommand`・`PermitLocalCommand`・`RemoteCommand`・`Match`・`Include` と `-F`。
- **限界**: リスク判定は文字列の型を見る最善努力の検査で、すべての危険な命令を見分けられるわけではない。承認省略や接続先の自動通過を Medium まで許すと、判定が High と見抜けなかった命令は人の目を通らずに実行されうる。Medium の自動通過・承認省略は、それが許される接続先だけで使うこと。
- `am` の `REBOOT`・`ACTION_SHUTDOWN`・`REQUEST_SHUTDOWN` の intent は `svc power reboot` と同じく High。
- `cmd power reboot|shutdown` と `setprop sys.powerctl …` は `svc power reboot` と同じく High。

---

## 7. 成果物とアップロード（サイズ上限）

| 上限 | 値 | 対象 |
|---|---|---|
| `adbMaxLocalFileBytes` | 256 MiB | install / push で読むゲート PC 上のファイル |
| `adbMaxUploadBytes` | 64 MiB | `apk_base64` / `content_base64` の復号後。実際には MCP の `maxBodyKB`（既定 256 KiB）が先に効く。大きな APK は `apk_path` を使うか maxBodyKB を上げる |
| `adbMaxArtifactBytes` | 32 MiB | pull するファイル（事前に stat で確認）、screencap の PNG |
| `adbMaxInlineBytes` | 8 MiB | 1回の応答で base64 で返す量。超えたら中身を省き `content_omitted` を付ける |
| logcat | 5000 行 | `-t` の上限（既定 500）。出力は `maxOutputKB` で切る |

### 7.1 成果物

- 置き場：`<データディレクトリ>/adb-artifacts/<request_id>/<ファイル名>`（ディレクトリ 0700、ファイル 0600）。ファイル名は端末のパスの末尾（OS で使えない文字は `_`）、画面は `screencap.png`。
- stdout には `artifact: <名前>` `size:` `sha256:` と受け取り方を書く（GUI の履歴にも出る）。
- 24 時間より古いものは、次に成果物を書くときに消す。

### 7.2 アップロード

- `<データディレクトリ>/adb-uploads/<SHA-256>.apk` に置き（install が `.apk` を要求するため、push でも同じ名前にする）、指令には `upload:<SHA-256>` と書く。同じ中身は1つにまとめ、使い直すと期限が延びる。24 時間で消える。期限切れの `upload:` を承認すると `adb_invalid`。

---

## 8. エラーの種類（error_kind）

既存の `connect` / `timeout` / `exit_nonzero` / `canceled` などに加えて：

| error_kind | いつ | エージェントへの固定文の要旨 |
|---|---|---|
| `adb_not_found` | adb 実行ファイルが無い | platform-tools を入れるか adbPath を設定するよう人に頼む |
| `adb_device_not_found` | 結び付けた端末が `adb devices` に無い・`adb connect` 失敗・0台 | USB でつなぐよう人に頼む |
| `adb_device_ambiguous` | シリアル未設定で2台以上 | adbSerial の設定を人に頼む（`adb_devices` で一覧） |
| `adb_unauthorized` | 端末がこの PC を許可していない | 端末の「USB デバッグを許可」を人に頼む |
| `adb_offline` | offline / no permissions など | 挿し直しを人に頼む |
| `adb_invalid` | 指令の書式・パス・パッケージ名の誤り、pull 先が通常ファイルでない、期限切れの upload | — |
| `adb_too_large` | §7 の上限超え | — |
| `adb_local_io` | ゲート PC のファイルを読み書きできない、adb を起動できない | — |
| `adb_bad_output` | `adb devices` の失敗、screencap が PNG でない、stat を読めない | — |

- 端末側のコマンドの非ゼロ終了（`adb shell` の終了コード、install の `Failure`、pull 元が無いなど）は `exit_nonzero`（SSH の非ゼロ終了と同じく「結果」として扱い、承認操作自体は成功）。
- タイムアウトは `timeout`。adb の子プロセスは止め、`WaitDelay`（2秒）で adb サーバーがパイプを握っていても戻る。
- GUI の接続テストは、上の error_kind を `ActionResult.Code` にして返す。

---

## 9. 画面とその他の結線

- 接続先の編集：種別に「ADB（Android 端末）」。欄は「端末のシリアル」（候補つき入力欄と「検出」ボタン）、「無線 adb（ホスト:ポート）」、「adb のパス」、「コマンドのタイムアウト」。「検出」は新しい公開メソッド `ListADBDevices(adbPath)`（`adb devices -l`）を呼び、全端末を「シリアル 機種 [状態]」で並べる。1台だけでシリアルが空なら自動で入れる。ホスト鍵の欄は出さない。
- 一覧のバッジは「ADB」、副題は `adb <シリアル>`。サイドバーの種別は `adb`（電話のアイコン）、ラベルは `adb <シリアル>`。
- adb の接続先ではターミナルを開かない（`StartTerminal` は `adb_not_interactive`、「ターミナルを開く」と新しいシェルの選択肢から外す）。対話シェルは将来の課題。
- AI 専用セッション（`open_session`）は adb では開かない（1行ずつ `execute_command` を使う）。
- ホスト鍵・キーチェーン・パスワード関連の処理は SSH の接続先だけに効くよう、`connectionType() == "Serial"` で分けていた箇所を `hasSSH()` に揃えた。
- Web 管理画面（headless）の許可表 `webCallable` に `ListADBDevices` を足した。指定したパスの adb をゲート PC 上で起動するので、管理監査（admin_audit）に残す（`adbPath` を記録。最終監査で読み取り扱いから変更）。

---

## 10. テスト

偽の adb（`adb_fake_test.go`）：テストのバイナリ自身が、環境変数 `SSH_GETE_FAKE_ADB_DIR` があるとき adb として振る舞う（`TestMain` で分岐）。どの OS でも同じ偽物が使え、余計なビルドが要らない。端末・ファイル・インストール済みパッケージは一時ディレクトリの JSON とファイルに持ち、呼ばれた引数はすべて `calls.log` に残す。`devices -l`、`connect`、`-s`、`shell`（echo / getprop / exit N / sleep / stat / pm list）、`install`、`uninstall`、`push`、`pull`、`exec-out screencap -p`、`logcat -d -t` を真似る。`-s` 無しで2台以上なら本物と同じく失敗する。

| テスト | 確かめること |
|---|---|
| `TestParseADBDevices` | `-l` の行、`\r\n`、デーモン起動の行、unauthorized / no permissions |
| `TestADBDirectiveRoundTrip` | 指令の組み立てと解釈の往復、不正な指令はすべて High |
| `TestClassifyADBRisk` | §6 の表、SSH の判定が変わらないこと |
| `TestResolveADBBinary`、`TestADBCandidatesIncludeMacLocations` | 設定・PATH・定位置の順、設定が無効なら落ちないこと、macOS の定位置 |
| `TestValidateADBConnection`、`TestADBConfigFileEntries` | 項目の検証、設定ファイルの `type: adb` |
| `TestADBConnectionSaveAndReload` | 保存で SSH の残りが消える、再読込、user_version 6、種別を戻すと adb 項目が消える |
| `TestADBTestConnectionAndListDevices` | 接続テスト、2台でシリアル未設定は ambiguous、`ListADBDevices`、ターミナル拒否 |
| `TestADBListHosts` | `type: adb`・`executable: true`・`device_serial`・`adb.source` |
| `TestADBExecuteCommandThroughApproval` | 承認前は adb を呼ばない、`-s` 付きの shell、非ゼロ終了、High 判定、承認画面の対象 |
| `TestADBTwoDevicesBoundBySerial` | **2台（TC52 と FZ-N1）同時接続**：各接続先が自分の端末にだけ届く、未設定は ambiguous で端末に届かない、エージェントには固定文、`adb_devices` の `bound_hosts` |
| `TestADBDeviceStates` | unauthorized / 未接続 / adb 無し |
| `TestADBTargetChangedRefusesApproval` | 要求後にシリアルを変えると承認できない |
| `TestADBWirelessTransportConnects` | 無線 adb で `adb connect` してから `-s ホスト:ポート` |
| `TestADBScreencapAndFetchArtifact`、`TestADBScreencapNotPNG` | 画面取得、未完了では受け取れない、image ブロック、ほかのエージェントは not_found、PNG でない出力 |
| `TestADBPullPushInstallUninstallLogcat` | 各操作の指令・リスク・adb の引数・結果、ディレクトリ pull の拒否、install 失敗 |
| `TestADBToolInputErrors` | adb 以外の接続先、入力の誤りはキューに入らない |
| `TestADBBypassScreencapInline` | 承認省略で Low はその場で結果（画面つき）、High は承認待ち |
| `TestADBRiskThroughWrappers` / `TestADBWrappedHighNeverBypassed`（final_audit_1227_test.go） | 包み語・toybox / busybox・`cmd activity`・`run-as` を挟んでも High は High、Medium の承認省略と自動通過で通らない |
| `TestADBForcedHighBypassStillQueuesInstallUninstallLocalPush` | リスク上限 High の承認省略でも install / uninstall / ゲート PC のパスの push / 不正な指令は承認待ち |
| `TestHiddenCommandsInArgumentsGenericRule` | 引数の値・オプションに付いた値の記号と命令、命令を起動するオプションは High、読み取りと git のメッセージは変わらない |
| `TestQuotedCommandsInsideArgumentsStayHigh` | `watch` / `sg` / `ssh host '…'` などの引用符の中の High は High、`grep 'rm -rf'`・`man rm` などは変わらない、am の再起動・停止の intent は High |
| `TestMoreExecWrappersStayHigh` | 再監査の例（`setsid`・`taskset`・`chrt`・… を挟んだ pm uninstall / rm -rf など）と後ろの語の保険が SSH・adb とも High、読み取りは Low のまま |
| `TestADBUnboundRefusesConnAutoApproval` / `TestListADBDevicesRestrictsPath` / `TestADBDumpsysStateChangesNotLow` | `adb:auto` に自動通過を作らない、「検出」は adb だけを起動、状態を変える dumpsys は Medium 以上 |
| `TestADBTimeout`、`TestADBNoAISession`、`TestADBToolsListed` | タイムアウト、AI セッション拒否、ツール一覧 |
| frontend `editor.test.js` / `model.test.js` | ADB の欄・検出ボタン（2台の候補、1台なら自動入力）・保存内容・SSH の保存内容に adb 項目が混ざらない・変更検知 |

実機での確認（このリポジトリの CI では行わない）：macOS に TC52 と FZ-N1 を同時につなぎ、それぞれの接続先で `getprop ro.product.model`、`adb_screencap`、`adb_logcat` が承認後に返ること、シリアル未設定の接続先が `adb_device_ambiguous` になること、USB を抜くと `adb_device_not_found` になることを見る。
