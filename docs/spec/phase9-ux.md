# phase9 UX 改善

利用実績から見つかった使いにくさを 1 項目ずつ直す。GUI 版とヘッドレス版（Web 管理画面）の両方に入れる。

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
