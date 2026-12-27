# headless モードと Web 管理画面

ssh-gate はウィンドウを出さずに動かせます（`--headless`）。その場合、MCP サーバーと Web 管理画面だけが動き、承認・接続先の編集・ターミナル・設定はブラウザから操作します。Linux サーバー、コンテナ、macOS / Windows で常駐させるときに使います。

設計の詳細は [docs/spec/phase6-headless.md](spec/phase6-headless.md)（REQ-015）にあります。この文書は使い方だけをまとめたものです。

## 1. どのバイナリを使うか

| 成果物 | 中身 | GUI | `--headless` | 必要なもの |
|---|---|---|---|---|
| `ssh-gate-mac-universal-v1.05.zip` / `ssh-gate-win-*-v1.05.zip` | GUI 版（Wails） | あり | 使える | macOS / Windows のデスクトップ |
| `ssh-gate-linux-x64-headless-v1.05.tar.gz` | headless 専用（Linux amd64） | なし | 常に headless | なし（静的リンク。GTK / WebKit 不要） |
| `ssh-gate-linux-arm64-headless-v1.05.tar.gz` | headless 専用（Linux arm64） | なし | 常に headless | なし |
| `ssh-gate-mac-arm64-headless-v1.05.zip` / `ssh-gate-mac-x64-headless-v1.05.zip` | headless 専用（macOS Apple シリコン / Intel） | なし | 常に headless | なし（署名なし） |
| `ssh-gate-win-x64-headless-v1.05.zip` / `ssh-gate-win-arm64-headless-v1.05.zip` | headless 専用（Windows。コンソールアプリ） | なし | 常に headless | なし |

- Linux の GUI 版は GTK と WebKit を動的リンクするので、サーバーでは headless 専用ビルドを使ってください。
- headless 専用の tar.gz には `ssh-gate`、systemd の unit（`ssh-gate.service`）、設定ファイルの例（`headless.example.yaml`）、この文書が入っています。zip（macOS / Windows）には unit を除いた同じものが入っています。
- headless 専用ビルドはどれも cgo を使わない（`CGO_ENABLED=0`）単体の実行ファイルです。Wails を含まないので、WebView も要りません。
- macOS の headless 専用ビルドは署名していません。ダウンロードしたものは、展開した後に `xattr -d com.apple.quarantine ssh-gate` で隔離属性を外してから起動してください。
- どのアーカイブも、release に添付される `SHA256SUMS.txt` で照合できます（`shasum -a 256 -c SHA256SUMS.txt --ignore-missing`）。
- 自分でビルドする場合（`frontend/dist` が必要。GUI 版のビルドで作られます）:

  ```sh
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -tags headless -trimpath -o ssh-gate .
  ```

  `-tags headless` を付けると Wails を import しないので、C コンパイラも GTK / WebKit の開発用ライブラリも要りません。Linux 以外の OS からでも同じコマンドでクロスビルドできます（`GOOS` は `linux` / `darwin` / `windows`、`GOARCH` は `amd64` / `arm64`）。`frontend/dist` は GUI 版と同じ `cd frontend && npm ci --ignore-scripts && npm run build` で作れます（その前に `wails generate module` で `frontend/wailsjs` を作る必要があります）。

## 2. 起動

```sh
ssh-gate --headless --config /etc/ssh-gate/config.yaml --data-dir /var/lib/ssh-gate
```

| フラグ | 意味 | 既定 |
|---|---|---|
| `--headless` | ウィンドウを出さない（headless 専用ビルドでは省略可） | GUI 版では off |
| `--config <path>` | YAML の設定ファイル。環境変数 `SSH_GATE_CONFIG` でも可。暗黙の探索はしない | なし（DB だけで動く） |
| `--listen <addr>` | Web 管理画面の待受。`web.listen` より優先 | `127.0.0.1:8788` |
| `--data-dir <dir>` | DB・known_hosts・管理トークン・TLS 鍵・`secrets.json` の場所 | OS の設定ディレクトリ |
| `--tls-cert` / `--tls-key` | TLS の証明書と鍵（PEM） | なし |
| `--tls-self-signed` | 自己署名証明書を自動で作って使う | off |
| `--print-admin-token` | 管理トークンを表示して終了（無ければ作る） | — |
| `--rotate-admin-token` | 管理トークンを作り直して終了。動作中のプロセスのログインもすべて無効になる | — |
| `--print-mcp-token` | MCP の共有 Bearer トークンを表示して終了。動作中でも使える（DB を読み取り専用で開く）。`SSH_GATE_TOKEN` があればその値 | — |
| `--issue-agent-token <名前>` | エージェントトークンを発行（あれば作り直し）して1度だけ表示し、終了。動作中のプロセスは再起動なしで読み直す。前のトークンは猶予（既定 10 分）の間だけ使える。漏れた値をすぐ止めるには Web 画面の「失効」を使う | — |
| `--set-admin-password` | 管理パスワードを標準入力から読んで設定して終了（端末では確認の入力あり）。削除は Web 画面の `POST /api/admin/password` で | — |
| `--check-config` | 設定ファイルを検証し、DB にどう反映されるかを表示して終了（DB には書かない） | — |
| `--version` | 版を表示して終了 | — |

作り直し後の旧トークン猶予（`tokenGraceMinutes`）は設定ファイルには項目が無く、Web 管理画面の設定ページでだけ変えられます（設定ファイルを読み込んでも値は保たれます）。

優先順位は「フラグ > 環境変数（`SSH_GATE_*`）> 設定ファイル > DB > 既定値」です。

終了コード: 0 正常、1 実行時エラー、2 設定・引数の誤り（安全でない待受の拒否を含む）、3 同じデータディレクトリで別のプロセスが動作中。

停止は SIGINT / SIGTERM（Windows は Ctrl+C）です。実行中の Web の呼び出しを最大5秒待ち、MCP を止め、DB を閉じてから終了します。2回目のシグナルで即座に終了します。SIGHUP では設定を読み直しません。設定を変えたら再起動してください。

## 3. Web 管理画面へのログイン

1. 管理トークンを表示します。トークンは起動ログには出ません。

   ```sh
   ssh-gate --print-admin-token --data-dir /var/lib/ssh-gate
   ```

2. ブラウザで `http://127.0.0.1:8788/`（TLS のときは `https://…`）を開き、トークンを入力します。
3. ログインは 127.0.0.1 からでも必須です。同じ PC の他のユーザーや、別のポートで動くページからの操作を防ぐためです。
   - ブラウザは管理の Cookie を同じホストの別のポート（開発サーバーなど）にも送ります。そのため Cookie だけでは `/api/*` を呼べないようにしてあり、ログインのたびに渡すセッション鍵（このオリジンの localStorage に置き、Cookie には入れない）も要ります。ブラウザの設定でサイトのデータ（localStorage）を禁止していると、ログインしても画面が動きません。
4. トークンが漏れたかもしれないときは `--rotate-admin-token` で作り直します。

### 承認画面の自動通過

Web 管理画面の承認画面は GUI 版と同じです。「承認して実行」の横で「この接続先の <risk> 以下の命令を 8時間・24時間・7日間 自動で通す」を選ぶと、その期間は同じ接続先・同じリスク以下（High は除く）のコマンドが承認なしで実行されます。有効な自動通過はコマンド画面の「自動通過中」に出て、そこからすぐ取り消せます。設定と取り消しは管理監査ログにも残り、自動で通したコマンドは履歴に `auto:<ID>` 付きで残ります。各要求のリスクの理由（`risk_reasons`）も承認画面に出ます。

### 管理パスワード（任意）

トークンの代わりに、覚えやすいパスワードでもログインできます。既定では設定されておらず、トークンだけが使えます。

- 設定は2通りです。
  - サーバーで `ssh-gate --set-admin-password --data-dir /var/lib/ssh-gate` を実行し、標準入力から入れる（端末では確認のためもう一度入力します。入力した文字は画面に表示されます）。
  - トークンでログインしてから `POST /api/admin/password {"current":"<今のトークンかパスワード>","password":"<新しいパスワード>"}` を呼ぶ。`password` を空にすると削除です。
- 12 文字以上、1024 バイト以下。前後の空白、制御文字、`sgadm_` で始まる値（管理トークンと紛らわしいもの）は受け付けません。MCP の Bearer トークンやエージェント用トークンと同じ値も受け付けません（MCP クライアントがそのまま管理者としてログインできてしまうため）。
- 保存は argon2id のハッシュだけで、`<dataDir>/admin-password`（0600）に置きます。場所は `web.adminPasswordFile` で変えられます。0600 より広い mode や壊れた中身のときは、パスワードでのログインを止めます（トークンは使えます）。
- 設定・変更・削除をすると、全員のログインが無効になります。ファイルを外から書き換えた場合も数秒以内に同じく無効になります。
- ログイン画面は、`sgadm_` で始まる入力をトークン、それ以外をパスワードとして送ります。総当たりのロックはトークンと共通です。同時に送られた試行も結果が出る前から数えるので、1つの接続元から一度に照合されるのは 10 件、全体でも 100 件までです（それを超えた分は 429）。
- パスワードはトークンより推測されやすいので、LAN に公開するときは長いものにしてください。トークンはいつでも復旧手段として使えます。

MCP の Bearer トークン（エージェント用）と管理トークンは別物で、互いに通りません。同じ値にすると起動を拒否します。動作中も、Web 画面の MCP 設定で管理トークンや管理パスワードを Bearer として保存することはできません。

### キーボードショートカット（ブラウザでは Alt+Shift）

ブラウザは Cmd+T / Cmd+W（macOS）、Ctrl+Shift+T / Ctrl+Shift+W（Windows・Linux）やタブの切り替えを自分で使い、ページには渡しません（Cmd+W なら管理画面のタブそのものが閉じます）。そのため Web 管理画面では、ターミナルのショートカットをどの OS でも **Alt+Shift**（macOS では Option+Shift）にしています。

| 操作 | GUI 版（macOS / その他） | Web 管理画面 |
|---|---|---|
| 新しいシェル | Cmd+T / Ctrl+Shift+T | Alt+Shift+T |
| タブを閉じる | Cmd+W / Ctrl+Shift+W | Alt+Shift+W |
| 次・前のタブ | Cmd+Shift+] [ / Ctrl+Shift+] [ | Alt+Shift+] [（または PageDown / PageUp） |
| n 番目のタブ | Cmd+1..9 / Ctrl+Shift+1..9 | Alt+Shift+1..9 |
| 次・前のサーバー、すべて | Cmd+Alt+→ ← 0 / Ctrl+Shift+Alt+→ ← 0 | Alt+Shift+→ ← 0 |

Cmd+W などを押してブラウザのタブを閉じても、サーバー側の SSH セッションは残り、次に開いたときに戻ります。

### 承認待ちの通知（ブラウザ通知・Webhook）

エージェントの要求が承認待ちになると、開いている管理画面のタブにすぐ反映され、タブのタイトルに件数が付きます（例: `(2) ssh-gate`）。

- **ブラウザ通知**: 「MCP待受設定」の「承認待ちを通知する」をオンにし（既定オン）、同じ画面の「このブラウザで通知を許可」を押してブラウザの許可を出します。管理画面のタブを開いている間だけ届きます（タブを閉じると届きません）。ブラウザは HTTPS か `localhost` でないと通知を出さないことがあります。通知を押すとその要求の承認画面を開きます。
- **Webhook**: 「Webhook URL（Teams 互換）」に Teams の Incoming Webhook などの URL を入れて保存すると、承認待ちごとに MessageCard 形式の JSON を POST します。件名・用途・接続先・エージェント・リスク・コマンド（パスワードやトークンらしき部分は伏せ字）・要求 ID を送ります。ブラウザを開いていなくても届くので、常駐サーバーではこちらが確実です。
  - 送るのは旧来の Office 365 コネクタ（Incoming Webhook）向けの MessageCard です。Microsoft はこのコネクタを廃止予定で、Teams の Workflows（「Webhook 要求を受信したとき」）は Adaptive Card を求めるため、そのままでは表示されないことがあります。
  - URL は管理者だけが設定でき、宛先の制限はありません（社内 LAN や localhost の宛先にも送れます）。

GUI 版では同じ設定で OS の通知（macOS の通知センター、Windows のトースト）が出ます。

### 平文 HTTP で使うときの制限

127.0.0.1 の平文 HTTP では、ブラウザの同時接続数（1ホスト6本）の制限のため、ターミナルのタブを6枚以上開くと操作が詰まります。5枚までにするか、TLS（`--tls-self-signed` でも可）を使ってください。

### MCP クライアントの登録

Web 管理画面の「MCP待受設定」→「エージェントをつなぐ」に、そのまま貼れる `claude mcp add --transport http ssh-gate http://<この端末のIP>:<port>/mcp --header "Authorization: Bearer <token>"` と、トークンを端末に出すコマンド（macOS / Linux / Windows）が出ます。サーバーの端末では次のように取り出せます。

```sh
ssh-gate --print-mcp-token --data-dir /var/lib/ssh-gate          # 共有 Bearer
ssh-gate --issue-agent-token builder --data-dir /var/lib/ssh-gate # エージェント用（作り直し）
```

systemd では `sudo -u ssh-gate ssh-gate --print-mcp-token --data-dir /var/lib/ssh-gate`、Docker では `docker run --rm -v ssh-gete-data:/data ssh-gate:headless --print-mcp-token` のように、動作中のプロセスと同じデータディレクトリを指定します。MCP の 401 には理由（`error.data.reason`）と待受ポートが入ります。

## 4. LAN から使う（TLS 必須）

127.0.0.1 以外で待ち受けるときは TLS が必須で、無ければ起動を拒否します。

```yaml
web:
  listen: 0.0.0.0:8788
  publicURL: https://gate.example.lan:8788   # ホスト名でアクセスするとき
  tls:
    mode: self-signed      # または files（cert / key を指定）
```

自己署名のときは、起動ログに出る SHA-256 の指紋をブラウザの証明書の指紋と照らし合わせてから例外を許可してください。リバースプロキシの後ろに置くときは `publicURL` に外から見える URL を書きます。`https://gate.example.lan:443` のように既定のポート（https の 443、http の 80）を書いた場合は、ブラウザに合わせてポートなし（`https://gate.example.lan`）として扱います。

`Strict-Transport-Security`（HSTS）は、https の `publicURL` がホスト名（localhost・IP 以外）のときに、そのホスト名あての要求にだけ付けます。HSTS はポートを区別しないので、`https://localhost:8788` で開いたときに付けると、同じ PC の `http://localhost:<別のポート>`（開発サーバーや MCP の `http://localhost:8787`）まで 1 年間 https に書き換えられてしまうためです。

## 5. 設定ファイル

例: [deploy/headless.example.yaml](../deploy/headless.example.yaml)。主な規則は次のとおりです。

- 形式は YAML（`version: 1`）。知らないキーは誤りになり、起動を拒否します。平文のパスワードを書くキーはありません。
- `${VAR}` が展開されるのはパスを表すキー（`*File`、`keyPath`、`tls.cert`、`tls.key`、`dataDir`）だけです。
- Unix では、設定ファイルに group / other の書き込み権があると起動を拒否します。
- `web:` は DB に入らず、設定ファイルとフラグだけで決まります。
- エージェントの承認バイパスとエージェント用トークンは設定ファイルでは扱いません（Web 画面からだけ操作します）。
- `mcp.maxTransferKB`（既定 1024）は MCP の `put_file` / `get_file`（SFTP）で 1 回に送受信できるファイルの上限です。`put_file` は内容が要求ボディに入るので `mcp.maxBodyKB` も合わせて上げてください（base64 で約 4/3 倍）。ファイル転送は承認省略の対象外で、必ず Web 画面（GUI 版と同じ承認画面）での承認が要ります。承認画面には方向・ファイル名・サイズ・SHA-256 が出ます。
- `mcp.maxApprovalHours`（1〜720、既定 168）は、エージェントが `approval_ttl` で選べる承認待ちの期限の上限です。Web 画面の「MCP待受設定」でも変えられます。期限の近い要求は Web 画面の承認キューで強調され、通知が出ます（GUI 版と同じ）。期限が切れた要求は `resubmit_request` で出し直せます。
- 接続先の `workDir`・`pathPrepend`・`env`（ssh のみ）で、MCP のコマンドと AI セッションの作業フォルダ・PATH の先頭に足すフォルダ・環境変数を決められます。Web 画面の接続先編集の「AI からのコマンドの実行環境」と同じ値です。`workDir` は `/` で始まる絶対パスか `~/...`、`env` の値は DB に平文で入り、エージェントも `printenv` などで読めるので（`list_hosts` が名前しか返さなくても）、秘密は書かないでください。リモートのログインシェルは sh / bash / zsh などの POSIX 互換が前提です。
- 接続先に `type: adb`（Android 端末。[docs/spec/phase8-adb.md](spec/phase8-adb.md)）を書けます。項目は `adbPath`（省略で自動検出）・`adbSerial`・`adbTransport`（無線 adb の `ホスト:ポート`）だけで、`host` / `user` / `workDir` / `pathPrepend` / `env` などは書けません（誤りとして起動を拒否します）。adb の実行ファイルは headless を動かすマシンに要ります（Docker のイメージには入っていません）。`adb_*` ツールと承認・自動通過・`resubmit_request` の扱いは GUI 版と同じです。v1.04 のデータベースは v6 で、起動時に v1.03（v5）の DB をバックアップしてから移行します。移行後の DB は v1.03 では開けません。
- `aiSession.enabled: true` で AI セッション（`open_session` など）を有効にできます。省略時は DB の値で、初期値は無効のままです。Web 画面では「AI セッション」→「設定」→「AI セッションを有効にする」です。

### 設定ファイルと Web 画面での変更の関係（`apply`）

| `apply` | 動き |
|---|---|
| `seed`（既定） | 設定ファイルは起動時の初期値です。設定ファイルの項目が前回の起動から変わっていなければ、Web 画面での変更（DB）を優先します。変わっていれば、その項目に書かれたキーだけを上書きします |
| `enforce` | 起動のたびに設定ファイルの内容で上書きします。Web 画面で変えた値は次の起動で戻ります（GitOps 向け） |

- 設定ファイルから消した接続先は、既定では DB に残ります。`prune: true` のときだけ、設定ファイルが作った接続先を消します（Web 画面で作った接続先は消しません）。
- 反映の前に `--check-config` で「作成・上書き・維持・削除」の予定を確認できます。

## 6. パスワードと秘密情報の保存先（`secrets.backend`）

| `secrets.backend` | 保存先 | Web 画面からの保存 | 向いている場面 |
|---|---|---|---|
| `keychain`（既定） | OS のキーチェーン（macOS キーチェーン、Windows 資格情報マネージャー、Linux Secret Service） | できる。キーチェーンが使えなければ拒否（「このセッションだけ使う」は可） | macOS / Windows / デスクトップの Linux |
| `file` | `<dataDir>/secrets.json`（0600） | できる | キーチェーンの無い Linux サーバー |
| `env` | 設定ファイルで対応づけた環境変数だけ | できない（読み取り専用） | コンテナ、systemd の `LoadCredential` |

- 環境変数 `SSH_GATE_KEYRING`（`keychain` / `file` / `env`）があれば、設定ファイルより優先します（緊急時のため）。
- `memory`（メモリだけに置く）はテスト専用です。通常の実行では `secrets.backend: memory` は設定の誤りとして起動を拒否し、`SSH_GATE_KEYRING=memory` は警告を出して無視します。
- `secrets.file` は `backend: file` のときだけ書けます。省略時は `<dataDir>/secrets.json`、相対パスは `dataDir` からの相対です。
- 既に DB に平文で残っていたパスワードは、起動時に選んだ保存先へ移ります。
- サーバーで `keychain` のまま起動し、キーチェーンが使えないときは、起動ログに「パスワードは保存できません」と出ます。起動は続き、鍵認証と ssh-agent は使えます。

### `secrets.json` について

- 中身は暗号化していません（復号の鍵を同じマシンに置くことになり、意味がないため）。**このファイルを読める人はパスワードを読めます。** データディレクトリはサービス用のユーザーだけが読めるようにしてください（systemd の unit では `StateDirectoryMode=0700`、`UMask=0077`）。
- Unix で mode が 0600 より広いと読み込まず、パスワードの読み書きが失敗します（ログに `chmod 600` の案内が出ます）。直せば再起動しなくても使えるようになります。
- 書き込みは一時ファイル → fsync → rename で行うので、途中で止まっても前の内容が残ります。
- 上限は1項目 64 KiB、ファイル全体 8 MiB です。

### 環境変数やファイルからパスワードを渡す

接続先ごとに、どの backend でも次の2つが使えます。

```yaml
connections:
  - name: legacy-db
    auth: password
    passwordEnv: LEGACY_DB_PASSWORD                    # 環境変数から
  - name: legacy-db-2
    auth: password
    passwordFile: ${CREDENTIALS_DIRECTORY}/legacy-db-2 # 0600 のファイルから（末尾の改行1つは取り除く）
```

- `passwordEnv` / `passphraseEnv` で対応づけた値は、保存先の値より優先して使われます。Web 画面で別の値に変えることはできません（環境変数を変えて再起動してください）。
- `passwordFile` は group / other が読めると拒否します。値は `backend` が `file` / `keychain` ならそこへ保存し、`env` ならメモリにだけ置きます（起動のたびに読み直します）。

Linux では、鍵認証（鍵ファイルはサービス用ユーザーだけが読める場所に置く）か ssh-agent を基本にし、パスワードが必要な接続先だけ `LoadCredential=` か `passwordEnv` を使うことを勧めます。

## 7. systemd（Linux）

unit の例: [deploy/systemd/ssh-gate.service](../deploy/systemd/ssh-gate.service)

```sh
sudo useradd --system --home-dir /var/lib/ssh-gate --shell /usr/sbin/nologin ssh-gate
sudo install -m 0755 ssh-gate /usr/local/bin/ssh-gate
sudo install -d -m 0750 -o root -g ssh-gate /etc/ssh-gate
sudo install -m 0640 -o root -g ssh-gate headless.example.yaml /etc/ssh-gate/config.yaml
sudoedit /etc/ssh-gate/config.yaml
sudo -u ssh-gate ssh-gate --headless --config /etc/ssh-gate/config.yaml --data-dir /var/lib/ssh-gate --check-config
sudo install -m 0644 ssh-gate.service /etc/systemd/system/ssh-gate.service
sudo systemctl daemon-reload
sudo systemctl enable --now ssh-gate
sudo -u ssh-gate ssh-gate --print-admin-token --data-dir /var/lib/ssh-gate
journalctl -u ssh-gate -f
```

- `ProtectHome=yes` なので、SSH の鍵は `/etc/ssh-gate/keys/`（`ssh-gate` ユーザーだけが読める 0600）などに置きます。ssh-agent を使うときは `SSH_AUTH_SOCK` を渡し、`ProtectHome` を調整します。
- パスワードは `LoadCredential=<name>:/etc/ssh-gate/secrets/<name>` と `passwordFile: ${CREDENTIALS_DIRECTORY}/<name>` の組み合わせで渡せます。
- MCP の Bearer トークンは `EnvironmentFile=/etc/ssh-gate/env`（root:root 0600、`SSH_GATE_TOKEN=…`）で渡します。
- シリアルを使うときは `SupplementaryGroups=dialout` と `DeviceAllow=` のコメントを外します。

## 8. Docker

Dockerfile: [deploy/docker/Dockerfile](../deploy/docker/Dockerfile)（distroless の nonroot。シェルはありません）。イメージの中ではビルドせず、release の headless バイナリを入れます。

```sh
mkdir -p dist/linux-amd64 dist/linux-arm64
tar -xzf ssh-gate-linux-x64-headless-v1.05.tar.gz   -C dist/linux-amd64 ssh-gate
tar -xzf ssh-gate-linux-arm64-headless-v1.05.tar.gz -C dist/linux-arm64 ssh-gate
docker buildx build --platform linux/amd64,linux/arm64 -f deploy/docker/Dockerfile -t ssh-gate:headless --load .

# ボリューム名 ssh-gete-data は v1.04 からの旧名のまま（v1.04 のデータをそのまま使えるように据え置き。新しく作るなら名前は自由）
docker volume create ssh-gete-data
docker run --rm -v ssh-gete-data:/data ssh-gate:headless --print-admin-token

# 設定ファイルなしで試す（接続先は Web 画面で登録する）
docker run -d --name ssh-gate \
  -p 127.0.0.1:8788:8788 -p 127.0.0.1:8787:8787 \
  -v ssh-gete-data:/data \
  -e SSH_GATE_TOKEN \
  ssh-gate:headless

# 設定ファイルを使う（CMD を書き直すときは --listen と --tls-self-signed も書く）
docker run -d --name ssh-gate \
  -p 127.0.0.1:8788:8788 -p 127.0.0.1:8787:8787 \
  -v ssh-gete-data:/data -v "$PWD/config.yaml:/config/config.yaml:ro" \
  -e SSH_GATE_TOKEN -e LEGACY_DB_PASSWORD \
  ssh-gate:headless --config /config/config.yaml --listen 0.0.0.0:8788 --tls-self-signed
```

ブラウザでは `https://127.0.0.1:8788/` を開きます（自己署名なので、起動ログ `docker logs ssh-gate` の指紋を確かめてから例外を許可します）。

- 既定の CMD は `--listen 0.0.0.0:8788 --tls-self-signed` だけで、設定ファイルなしで起動します。コンテナの中で 127.0.0.1 に待ち受けてもホストから届かないので 0.0.0.0 にしており、127.0.0.1 以外なので TLS が必須です。ホストでは `-p 127.0.0.1:…` でループバックにだけ公開することを勧めます。
- 設定ファイルを渡すときは CMD を丸ごと書き直すので、`--config` に加えて `--listen 0.0.0.0:8788 --tls-self-signed` も書いてください（`--config` だけにすると Web が 127.0.0.1 で待ち受け、ホストから届きません）。設定ファイルが無いパスを `--config` に渡すと終了コード2で止まります。
- MCP は、イメージの環境変数 `SSH_GATE_MCP_ADDR=0.0.0.0:8787` で全インターフェースに待ち受けます。127.0.0.1 以外なので Bearer が必須で、`SSH_GATE_TOKEN` を渡す（または Web 画面でトークンを設定する）までは MCP は待受を始めません（Web 管理画面は動きます）。この環境変数は設定ファイルの `mcp.listenAddress` / `mcp.port` より優先します。変えるときは `-e SSH_GATE_MCP_ADDR=…` で上書きしてください。
- ホスト側のポートを変える（`-p 127.0.0.1:9443:8788` など）か、LAN の別の PC からホストの IP やホスト名でアクセスするときは、ブラウザから見た URL がコンテナの中からは分からないので、`web.publicURL`（例: `https://gate.example.lan:8788`）を設定ファイルに書いてください。書かないと Host / Origin の検査で 403 になります。
- `/data` はイメージの中で nonroot（uid 65532）の 0700 として作ってあり、新しい名前付きボリュームはこの所有者と mode を引き継ぎます。ホストのディレクトリを bind mount するときは、先に `chown 65532:65532` と `chmod 0700` をしておいてください（root のままだと書き込めずに止まります）。
- キーチェーンは無いので、`secrets.backend: env`（Docker の secret を環境変数に）か `file`（`/data/secrets.json`）を選んでください。何も選ばないと、パスワードは保存できません（鍵認証と ssh-agent は使えます）。
- 設定ファイルは group / other に書き込み権があると起動を拒否します（ホスト側で `chmod 0640` か `0600`）。
- docker compose の例: [deploy/docker/compose.example.yaml](../deploy/docker/compose.example.yaml)

## 9. macOS / Windows で常駐させる

- GUI 版のバイナリに `--headless` を付けて起動できます。macOS では `ssh-gate.app/Contents/MacOS/ssh-gate --headless …`。
- Windows の GUI 版は `--headless` のとき親のコンソールにつなぎ直してログを出します。サービスとしての登録はまだ用意していないので、タスクスケジューラ（ログオン時に実行）か NSSM を使ってください。
- GUI 版と headless を同じデータディレクトリで同時に動かさないでください（MCP のポートも競合します）。headless は2つ目の起動を終了コード3で拒否します。

## 10. MCP で結果を待つ（GUI 版と同じ）

headless でも MCP のツールは GUI 版と同じです。承認待ちの要求は `get_request_status` の `wait_seconds` で待ちます。**30〜45 秒を推奨**します（最大 45。範囲外は 0〜45 に丸め、`wait.clamped` で知らせます）。各要求の `finished` が `true`（終端状態）になるまで繰り返してください。終端状態の一覧は結果の `final_states` に入ります。

MCP の結果の読み方（`outcome` / `exit_code` / `isError`）は GUI 版と同じです（README の「エージェント（MCP クライアント）からの接続」）。コマンドが非ゼロで終了しても `isError` にはならず `outcome=completed` と `exit_code` が返ります。Web 管理画面の履歴でも「完了（終了コード N）」と表示します。

## 11. うまく動かないとき

| 症状 | 確認すること |
|---|---|
| 終了コード2で止まる | 起動ログの理由。知らないキー、設定ファイルの権限、127.0.0.1 以外で TLS なし、MCP と Web の待受の衝突、管理トークンと `SSH_GATE_TOKEN` が同じ |
| 終了コード3で止まる | 同じデータディレクトリで別の ssh-gate が動いていないか |
| パスワードが保存できない | `secrets.backend`。サーバーでは `file` か `env` を選ぶ。`file` なら `secrets.json` の mode が 0600 か |
| ブラウザで 403 になる | `publicURL` と実際にアクセスしている URL（ホスト名・ポート）が一致しているか |
| ログインしてもすぐログイン画面に戻る | ブラウザでこのサイトのデータ（localStorage）が禁止されていないか |
| Docker で「ロックを取れません」や EACCES で止まる | `/data` に bind mount したホストのディレクトリが uid 65532 のものか |
| タブを増やすと固まる | 平文 HTTP の同時接続数の制限。TLS にする |
| MCP クライアントが 401 になる | 応答の `error.data.reason`。`token_mismatch` なら接続 URL のポートが待受ポート（`error.data.port`）と同じか・別の ssh-gate のトークンでないか、`token_rotated` / `token_revoked` なら、共有トークンは `--print-mcp-token` で今の値を出して差し替える。エージェントトークンは `--issue-agent-token` で作り直して新しい値を差し替える（確かめるだけのコマンドではない。前の値は猶予の間だけ使える） |
| MCP の結果に `warning`（agent_name does not match the agent token）が出る | エージェント用トークンの名前と `agent_name` が違う。要求はトークン側の名前で承認キューに入っている。`agent_name` を省略するかトークン名に揃えると承認省略も効く（GUI 版も同じ） |
| MCP の `get_request_status` が `not_found` を返す | ID の末尾が欠けていないか（一意に決まる前方一致なら引けます。`REQ-<13桁の時刻>-` までは必要）。要求を作ったときと同じエージェント用トークンで呼んでいるか（別のトークンで作った要求は `not_found` になります）。`client_request_id` を付けていれば `get_command_history` の `client_request_id` で引けます。GUI 版でも同じです |
| `execute_command` が `idempotency_conflict` を返す | 24 時間以内に同じ `client_request_id` を別の接続先かコマンドで使っています。新しいコマンドには新しい値を付けてください（`existing_request_id` が先の要求です）。同じ接続先・同じコマンドの再送なら既存の要求が `deduplicated: true` で返ります |

## 12. v1.04（旧名 ssh-gete）から上げるとき

v1.05 で内部の名前を `ssh-gete` から `ssh-gate` にそろえました（実行ファイル・データベース `ssh-gate.sqlite`・環境変数 `SSH_GATE_*`・systemd の unit）。**データは消さず、旧名のものも読みます。** 上げる前に v1.04 を止めてください。

- **データベース**: データディレクトリに `ssh-gate.sqlite` が無く `ssh-gete.sqlite` があれば、起動時に同じディレクトリへ `ssh-gate.sqlite` としてコピーします（`-wal` / `-shm` も。元のファイルは残し、`MIGRATED-TO-ssh-gate.txt` を置きます）。移行前のバックアップ（`ssh-gete.sqlite.bak-vN`）と `connections.json.migrated` は平文のパスワードを含むことがあるのでコピーせず、旧名のまま Web 画面の「平文バックアップの削除」に出します。
- **旧版との同時起動**: 旧版がそのディレクトリを使用中なら、引き継がずに終了コード 3 で止まります。v1.05 が動いている間は、同じデータディレクトリ（と、既定の場所なら旧名のユーザーディレクトリ）の旧名のロックも持つので、v1.04 を起動すると v1.04 が「別の ssh-gete が動作中」で止まります。
- **データディレクトリ**: 指定が無いとき（ユーザーごとの既定の場所 `~/.config/ssh-gate` など）は、GUI 版と同じく旧名のディレクトリ（`~/.config/ssh-gete` など）の中身を起動時にコピーします。`--data-dir` と `SSH_GATE_CONFIG_DIR` は指定どおりに使います（そこに DB が無く、名前を `ssh-gete` にした隣のディレクトリに DB があればログに案内を出します）。設定ファイルの `dataDir` が `…/ssh-gate` で DB が無く、`…/ssh-gete` に DB があれば、そちらをそのまま使います（移動しません）。
- **単発コマンド**（`--print-mcp-token` など）: まだ v1.05 を一度も起動していなくても、旧名のデータベースを読みます。
- **環境変数**: `SSH_GATE_X` が無ければ `SSH_GETE_X` を読みます（警告を 1 行出します）。**両方あって値が違うときは `SSH_GATE_X` を使い、`SSH_GETE_X` は使いません**（名前だけを警告に出します）。`mcp.tokenEnv: SSH_GETE_TOKEN` のままでも `SSH_GATE_TOKEN` があれば動きます。
- **`--config`**: 指定したファイルが無く、`ssh-gete` に読み替えた場所にあれば、その場所を案内して止まります（読み替えては使いません）。

### systemd

いちばん手軽なのは **unit・ユーザー・ディレクトリを旧名のまま使う** 方法です。新しいバイナリを旧名のパスに置くだけで動きます（`/var/lib/ssh-gete/ssh-gete.sqlite` は初回起動で同じディレクトリに `ssh-gate.sqlite` としてコピーされます）。

```sh
sudo install -m 0755 ssh-gate /usr/local/bin/ssh-gete
sudo systemctl restart ssh-gete
journalctl -u ssh-gete -n 50   # SSH_GETE_* の警告が出たら EnvironmentFile を SSH_GATE_* に直す
```

新しい名前（`ssh-gate` ユーザー・`/var/lib/ssh-gate`・`/etc/ssh-gate`・`ssh-gate.service`）に移すときは、止めてからコピーします（旧ディレクトリは残ります）。

```sh
sudo systemctl disable --now ssh-gete
sudo useradd --system --home-dir /var/lib/ssh-gate --shell /usr/sbin/nologin ssh-gate
# 移す先が既にあっても入れ子にならないよう、先に作ってから中身（/.）をコピーする
sudo install -d -m 0700 -o ssh-gate -g ssh-gate /var/lib/ssh-gate && sudo cp -a /var/lib/ssh-gete/. /var/lib/ssh-gate/ && sudo chown -R ssh-gate:ssh-gate /var/lib/ssh-gate
sudo install -d -m 0750 -o root -g ssh-gate /etc/ssh-gate && sudo cp -a /etc/ssh-gete/. /etc/ssh-gate/ && sudo chgrp -R ssh-gate /etc/ssh-gate
# 鍵（/etc/ssh-gete/keys/ の 0600 など）は所有者が ssh-gete のままでは新しいユーザーが読めない。
# 所有者が ssh-gete のものだけ ssh-gate に直す（root:root 0600 の env・secrets はそのまま）
sudo find /etc/ssh-gate -user ssh-gete -exec chown ssh-gate {} +
sudoedit /etc/ssh-gate/config.yaml   # dataDir・keyPath・passwordFile などの /etc/ssh-gete・/var/lib/ssh-gete を書き換える
sudoedit /etc/ssh-gate/env           # 使っていれば SSH_GETE_TOKEN を SSH_GATE_TOKEN に
sudo install -m 0755 ssh-gate /usr/local/bin/ssh-gate
sudo -u ssh-gate ssh-gate --headless --config /etc/ssh-gate/config.yaml --data-dir /var/lib/ssh-gate --check-config
sudo install -m 0644 ssh-gate.service /etc/systemd/system/ssh-gate.service
sudo systemctl daemon-reload && sudo systemctl enable --now ssh-gate
```

- `keyPath` や `passwordFile` で `/etc/ssh-gete` の外を指しているファイルも、所有者が `ssh-gete` なら `ssh-gate` に直してください（`--check-config` は鍵を読まないので、ここでは気づけません）。
- 旧 unit で変えていた所（`EnvironmentFile`・`LoadCredential`・`SupplementaryGroups` / `DeviceAllow` のコメント外しなど）は、新しい unit にも同じように書いてください（パスの `ssh-gete` は `ssh-gate` に）。
- 新しい unit は `ProtectSystem=strict` で `/var/lib/ssh-gate` にしか書けないため、新しい unit のまま `/var/lib/ssh-gete` を使うことはできません（上のどちらかにしてください）。

### Docker

データは名前付きボリュームの `/data` にあり、`/data/ssh-gete.sqlite` は起動時に `/data/ssh-gate.sqlite` としてコピーされます。例の compose のサービス名 `ssh-gete` とボリューム名 `ssh-gete-data`、8 章の `docker run` のボリューム名 `ssh-gete-data` は、v1.04 のデータをそのまま使えるように**旧名のまま据え置いています**。

- **compose**: 新しいイメージを作ってから（8 章の `docker buildx build … -t ssh-gate:headless`）、`.env` の `SSH_GETE_TOKEN` を `SSH_GATE_TOKEN` に書き換えて、いつもの `docker compose -f deploy/docker/compose.example.yaml up -d` を打ちます（書き換えないと compose が「set SSH_GATE_TOKEN」で止まります）。サービス名を自分で `ssh-gate` などに変えるときは、先に旧版で `docker compose … down` するか、変えた後に `up -d --remove-orphans` で旧コンテナを止めてください（残るとポートを掴んだままになります）。ボリュームを別の名前にするときは、`volumes:` に `external: true` と `name: <前のボリューム名>`（`docker volume ls` で確かめる。compose が作ったものは `<プロジェクト名>_ssh-gete-data`）を書きます。書かないと空の新しいボリュームになります。
- **docker run**: 先に旧コンテナを止めて消し（`docker stop ssh-gete && docker rm ssh-gete` など、付けていた名前で）、**`-v ssh-gete-data:/data` のまま**新しいイメージで起動します（ボリュームは作り直さない）。
- **環境変数**: イメージは `SSH_GATE_MCP_ADDR`（と `SSH_GATE_CONFIG_DIR`）を持っているので、**`-e SSH_GETE_MCP_ADDR=…` や compose の `SSH_GETE_MCP_ADDR:` で上書きしていたときは必ず `SSH_GATE_MCP_ADDR` に書き換えてください。旧名のままでは効きません**（起動ログに警告が 1 行出ます）。`SSH_GETE_TOKEN` などイメージが持たない変数は旧名でも読みますが、`SSH_GATE_*` への書き換えを勧めます。
