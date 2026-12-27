# 変更履歴

版は `Ver.年月日-その日の通し番号` です。2026-10-31 より前の版は、`main` へ取り込んだコミットの日付から割り当てました。

## 未リリース

- Android 端末（adb）の接続先を追加（`docs/spec/phase8-adb.md`）。`execute_command` は `adb -s <シリアル> shell` になり、`adb_install` / `adb_uninstall` / `adb_push` / `adb_pull` / `adb_screencap` / `adb_logcat` / `adb_fetch_artifact` / `adb_devices` を追加。すべて既存の承認キュー・リスク判定・監査を通る（`adb_devices` と `adb_fetch_artifact` は端末を操作しないので承認なし）
- 複数台の同時接続に対応。接続先ごとに端末のシリアルを結び付け、未設定で2台以上なら `adb_device_ambiguous` で止める
- adb の自動検出（PATH → Homebrew → /usr/local → Android SDK）。macOS の GUI 版でも見つかる
- 接続先の編集画面に種別「ADB」と「検出」ボタン（`adb devices -l`）を追加
- データベースを v6 に更新（`connections` に `adb_path` / `adb_serial` / `adb_transport`）。v6 の DB は以前の版では開けません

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
