package main

// MCP tools for adb connections (docs/spec/phase8-adb.md §5.3). Every tool
// except adb_devices and adb_fetch_artifact queues a "#adb ..." directive
// through executeCommandTool, so approval, approval bypass, risk, the
// client_request_id deduplication and the audit record are exactly those of
// execute_command.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// adbToolArgs is the union of the adb_* tools' inputs.
type adbToolArgs struct {
	Host            string `json:"host"`
	Reason          string `json:"reason"`
	AgentName       string `json:"agent_name"`
	ClientRequestID string `json:"client_request_id"`
	ForceQueue      bool   `json:"force_queue"`
	TimeoutSeconds  int    `json:"timeout_seconds"`
	// The same labels and approval time as execute_command (u05, u07).
	ApprovalTTL string `json:"approval_ttl"`
	Title       string `json:"title"`
	Purpose     string `json:"purpose"`

	// adb_install / adb_push
	APKPath       string `json:"apk_path"`
	APKBase64     string `json:"apk_base64"`
	Reinstall     bool   `json:"reinstall"`
	Downgrade     bool   `json:"allow_downgrade"`
	GrantPerms    bool   `json:"grant_permissions"`
	AllowTestAPK  bool   `json:"allow_test_apk"`
	LocalPath     string `json:"local_path"`
	ContentBase64 string `json:"content_base64"`
	RemotePath    string `json:"remote_path"`
	// adb_uninstall
	Package  string `json:"package"`
	KeepData bool   `json:"keep_data"`
	// adb_logcat
	Lines  int      `json:"lines"`
	Filter []string `json:"filter"`
	// adb_fetch_artifact
	RequestID string `json:"request_id"`
	// adb_pull / adb_screencap: return the bytes when the run finished
	// within this call (default true).
	IncludeContent *bool `json:"include_content"`
}

func (a *App) callADBTool(ctx context.Context, caller mcpCaller, params toolCallParams) (any, *rpcError) {
	var args adbToolArgs
	if err := decodeToolArgs(params.Arguments, &args); err != nil {
		return nil, err
	}
	switch params.Name {
	case "adb_devices":
		return a.adbDevicesTool(args), nil
	case "adb_fetch_artifact":
		return a.adbFetchArtifactTool(caller, args)
	}
	host := strings.TrimSpace(args.Host)
	if host == "" {
		return nil, invalidParams("host is required")
	}
	if conn, _, ok := a.resolveConnection(host); ok && !conn.isADB() {
		return toolError("not_adb_host", "this connection is not type=adb; use execute_command", nil), nil
	}
	op := adbOp{kind: strings.TrimPrefix(params.Name, "adb_")}
	switch params.Name {
	case "adb_install":
		src, rpcErr, toolErr := adbSource(args.APKPath, args.APKBase64, "apk_path", "apk_base64")
		if rpcErr != nil || toolErr != nil {
			return toolErr, rpcErr
		}
		op.src = src
		for flag, on := range map[string]bool{"-r": args.Reinstall, "-d": args.Downgrade, "-g": args.GrantPerms, "-t": args.AllowTestAPK} {
			if on {
				op.flags = append(op.flags, flag)
			}
		}
		op.flags = sortedFlags(op.flags)
	case "adb_uninstall":
		op.pkg = strings.TrimSpace(args.Package)
		if args.KeepData {
			op.flags = []string{"-k"}
		}
	case "adb_push":
		src, rpcErr, toolErr := adbSource(args.LocalPath, args.ContentBase64, "local_path", "content_base64")
		if rpcErr != nil || toolErr != nil {
			return toolErr, rpcErr
		}
		op.src = src
		op.remote = strings.TrimSpace(args.RemotePath)
	case "adb_pull":
		op.remote = strings.TrimSpace(args.RemotePath)
	case "adb_screencap":
	case "adb_logcat":
		op.lines = args.Lines
		if op.lines == 0 {
			op.lines = adbDefaultLogcatLines
		}
		op.filters = args.Filter
	default:
		return nil, invalidParams("unknown tool: " + params.Name)
	}
	command := op.String()
	if _, err := parseADBDirective(command); err != nil {
		return nil, invalidParams(err.Error())
	}
	result, rpcErr := a.executeCommandTool(ctx, caller, executeCommandArgs{
		Host: host, Command: command, Reason: args.Reason, AgentName: args.AgentName,
		ClientRequestID: args.ClientRequestID, TimeoutSeconds: args.TimeoutSeconds, ForceQueue: args.ForceQueue,
		ApprovalTTL: args.ApprovalTTL, Title: args.Title, Purpose: args.Purpose,
	})
	if rpcErr != nil || (op.kind != "pull" && op.kind != "screencap") || (args.IncludeContent != nil && !*args.IncludeContent) {
		return result, rpcErr
	}
	return withInlineArtifact(result), nil
}

func sortedFlags(flags []string) []string {
	order := []string{"-r", "-d", "-g", "-t"}
	out := make([]string, 0, len(flags))
	for _, f := range order {
		for _, g := range flags {
			if f == g {
				out = append(out, f)
			}
		}
	}
	return out
}

// adbSource turns a path or base64 bytes into a directive source. Exactly
// one must be given.
func adbSource(pathArg, b64 string, pathName, b64Name string) (string, *rpcError, any) {
	pathArg, b64 = strings.TrimSpace(pathArg), strings.TrimSpace(b64)
	switch {
	case pathArg != "" && b64 != "":
		return "", invalidParams(pathName + " and " + b64Name + " are exclusive"), nil
	case pathArg != "":
		return pathArg, nil, nil
	case b64 != "":
		data, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return "", invalidParams(b64Name + " is not valid base64"), nil
		}
		src, err := storeADBUpload(data)
		if err != nil {
			return "", nil, toolError(adbErrorKind(err), err.Error(), nil)
		}
		return src, nil, nil
	}
	return "", invalidParams(pathName + " or " + b64Name + " is required"), nil
}

// withInlineArtifact adds the artifact of a request that already succeeded
// (an approval-bypassed run) to the tool result: a screenshot as an MCP
// image block, any file as content_base64 (§5.3).
func withInlineArtifact(result any) any {
	wrapped, ok := result.(map[string]any)
	if !ok {
		return result
	}
	value, ok := wrapped["structuredContent"].(map[string]any)
	if !ok {
		return result
	}
	state, _ := value["state"].(string)
	id, _ := value["request_id"].(string)
	if (state != stateSucceeded && state != stateAutoSucceeded) || id == "" {
		return result
	}
	art, found, err := loadADBArtifact(id)
	if err != nil || !found {
		return result
	}
	return artifactResult(value, art, false)
}

// artifactResult answers with value plus the artifact. The text block
// carries the JSON without the bytes; the bytes travel once in
// structuredContent (and once more as an image block for PNG).
func artifactResult(value map[string]any, art adbArtifact, isError bool) any {
	meta := map[string]any{"name": art.Name, "size": len(art.Data), "sha256": art.SHA256, "mime_type": art.MIME}
	text := map[string]any{}
	for k, v := range value {
		text[k] = v
	}
	if len(art.Data) > adbMaxInlineBytes {
		meta["content_omitted"] = fmt.Sprintf("larger than %d bytes; not returned inline", adbMaxInlineBytes)
		value["artifact"] = meta
		return toolResult(value, isError)
	}
	text["artifact"] = meta
	full := map[string]any{}
	for k, v := range meta {
		full[k] = v
	}
	encoded := base64.StdEncoding.EncodeToString(art.Data)
	full["content_base64"] = encoded
	value["artifact"] = full
	payload, _ := json.MarshalIndent(text, "", "  ")
	content := []map[string]any{{"type": "text", "text": string(payload)}}
	if art.MIME == "image/png" {
		content = append(content, map[string]any{"type": "image", "data": encoded, "mimeType": "image/png"})
	}
	out := map[string]any{"content": content, "structuredContent": value}
	if isError {
		out["isError"] = true
	}
	return out
}

// adbFetchArtifactTool returns the stored result of an adb_pull or
// adb_screencap request. An agent token reads only its own requests.
func (a *App) adbFetchArtifactTool(caller mcpCaller, args adbToolArgs) (any, *rpcError) {
	id := strings.TrimSpace(args.RequestID)
	if id == "" {
		return nil, invalidParams("request_id is required")
	}
	// The same prefix lookup as get_request_status (u09).
	id, ambiguous := a.resolveRequestID(caller, id)
	if ambiguous != nil {
		return toolResult(ambiguous, true), nil
	}
	owner, ok := a.requestOwner(id)
	if !ok || (caller.Agent != "" && owner != caller.Agent) {
		return toolError("not_found", "request not found", nil), nil
	}
	req, ok := a.findRequest(id)
	if ok && !requestIsFinal(req.Status) {
		return toolError("not_finished", "the request has not finished; wait with get_request_status", map[string]any{"state": req.Status}), nil
	}
	art, found, err := loadADBArtifact(id)
	if err != nil {
		return toolError(adbErrorKind(err), err.Error(), nil), nil
	}
	if !found {
		return toolError("not_found", "no artifact for this request (not adb_pull / adb_screencap, failed, or expired after 24h)", nil), nil
	}
	return artifactResult(map[string]any{"request_id": id}, art, false), nil
}

// adbDevicesTool lists the devices attached to the gate PC and which adb
// connections are bound to them. It runs `adb devices -l` only (read-only,
// no approval, §5.3).
func (a *App) adbDevicesTool(args adbToolArgs) any {
	adbPath := ""
	a.mu.RLock()
	conns := cloneConnections(a.conns)
	a.mu.RUnlock()
	if host := strings.TrimSpace(args.Host); host != "" {
		conn, _, ok := a.resolveConnection(host)
		if !ok || !conn.isADB() {
			return toolError("not_adb_host", "host is not a type=adb connection", nil)
		}
		adbPath = conn.AdbPath
	}
	list := a.ListADBDevices(adbPath)
	adbInfo := map[string]any{"found": list.ADB.Found, "source": list.ADB.Source}
	if list.ADB.Found {
		adbInfo["path"] = list.ADB.Path
	}
	devices := make([]map[string]any, 0, len(list.Devices))
	for _, d := range list.Devices {
		bound := []string{}
		for _, c := range conns {
			if c.isADB() && adbBoundSerial(c) == d.Serial {
				bound = append(bound, c.Name)
			}
		}
		entry := map[string]any{"serial": d.Serial, "state": d.State, "bound_hosts": bound}
		for k, v := range map[string]string{"model": d.Model, "product": d.Product, "device": d.Device} {
			if v != "" {
				entry[k] = v
			}
		}
		devices = append(devices, entry)
	}
	value := map[string]any{"adb": adbInfo, "devices": devices}
	if !list.OK {
		value["error_kind"] = "adb_not_found"
		if list.ADB.Found {
			value["error_kind"] = "adb_bad_output"
		}
		value["message"] = list.Message
		return toolResult(value, true)
	}
	return toolResult(value, false)
}

func adbTools() []map[string]any {
	str := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	boolean := func(description string) map[string]any {
		return map[string]any{"type": "boolean", "description": description}
	}
	common := func(extra map[string]any) map[string]any {
		props := map[string]any{
			"host":              str("type=adb の接続先名（list_hosts の name）"),
			"reason":            str("実行理由（承認者に表示されます）"),
			"agent_name":        str("要求元エージェント名（エージェント用トークンで認証した場合は省略可。トークンの名前と違う値を渡すとトークン側の名前に置き換えて warning を返し、その要求は承認省略せず承認キューへ入れます）"),
			"client_request_id": map[string]any{"type": "string", "maxLength": maxClientRequestIDLen, "description": "冪等キー（execute_command と同じ。同じ値で別の操作を送ると idempotency_conflict）"},
			"force_queue":       boolean("承認省略が許可されていても承認キューに入れる"),
			"timeout_seconds":   map[string]any{"type": "integer", "minimum": 1, "maximum": 3600, "description": "実行タイムアウト（省略時は接続先の設定）"},
			"approval_ttl":      approvalTTLSchema(),
			"title":             map[string]any{"type": "string", "maxLength": maxTitleRunes, "description": "件名（任意・1行）。execute_command の title と同じく承認画面・一覧・履歴・通知に表示されます"},
			"purpose":           map[string]any{"type": "string", "maxLength": maxPurposeRunes, "description": "用途（任意）。execute_command の purpose と同じ"},
		}
		for k, v := range extra {
			props[k] = v
		}
		return props
	}
	schema := func(props map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": append([]string{"host"}, required...), "additionalProperties": false}
	}
	queued := "execute_command と同じ承認キューに入り、request_id を返します。結果は get_request_status で待って取得してください。approval_ttl・title・purpose・resubmit_request も execute_command と同じです。"
	write := map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": true}
	read := map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": false, "openWorldHint": true}
	ann := func(title string, base map[string]any) map[string]any {
		out := map[string]any{"title": title}
		for k, v := range base {
			out[k] = v
		}
		return out
	}
	includeContent := boolean("承認省略で即時に終わったとき、結果のファイルを content_base64（PNG は画像ブロックも）で返す（既定 true）")
	return []map[string]any{
		{
			"name":        "adb_devices",
			"title":       "Android 端末一覧",
			"description": "ゲート PC に接続された Android 端末を adb devices -l で列挙し、シリアル・状態・機種と、そのシリアルに結び付いた接続先名を返します。端末の操作はしないため承認は不要です。複数台を接続しているときの確認に使います。",
			"annotations": ann("Android 端末一覧", map[string]any{"readOnlyHint": true, "idempotentHint": true, "openWorldHint": false}),
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
				"host": str("この adb 接続先の adbPath を使う（省略時は自動検出の adb）"),
			}, "additionalProperties": false},
		},
		{
			"name":        "adb_install",
			"title":       "APK をインストール",
			"description": "type=adb の接続先の端末に APK をインストールします（adb -s <シリアル> install）。apk_path（ゲート PC 上の .apk の絶対パス）か apk_base64（APK の中身。上限はMCP の maxBodyKB）のどちらかを指定します。リスクは常に High で、承認省略（人がリスク上限を High にした場合も含む）も接続先の自動通過も効きません。apk_base64 で送った場合、承認待ちは最長 24 時間（送られた中身の保存期間）で、resubmit_request はできません（もう一度 adb_install を呼んでください）。" + queued,
			"annotations": ann("APK をインストール", write),
			"inputSchema": schema(common(map[string]any{
				"apk_path":          str("ゲート PC 上の APK の絶対パス"),
				"apk_base64":        str("APK の中身（base64）"),
				"reinstall":         boolean("-r: 既存アプリを置き換える"),
				"allow_downgrade":   boolean("-d: バージョンを下げるのを許す"),
				"grant_permissions": boolean("-g: 実行時権限をすべて付与する"),
				"allow_test_apk":    boolean("-t: テスト用 APK を許す"),
			})),
		},
		{
			"name":        "adb_uninstall",
			"title":       "アプリをアンインストール",
			"description": "type=adb の接続先の端末からパッケージをアンインストールします（adb -s <シリアル> uninstall）。リスクは常に High で、承認省略（人がリスク上限を High にした場合も含む）も接続先の自動通過も効かず、必ず人の承認を通ります。" + queued,
			"annotations": ann("アプリをアンインストール", write),
			"inputSchema": schema(common(map[string]any{
				"package":   str("パッケージ名（例: com.example.app）"),
				"keep_data": boolean("-k: データとキャッシュを残す"),
			}), "package"),
		},
		{
			"name":        "adb_push",
			"title":       "端末へファイルを送る",
			"description": "端末へファイルを送ります（adb -s <シリアル> push）。content_base64（中身。リスク Medium）か local_path（ゲート PC 上の絶対パス。ゲート PC のファイルを持ち出せるためリスク High。承認省略はリスク上限を High にしたエージェントでも効きません）のどちらかと remote_path を指定します。put_file と同じく接続先の自動通過は効きません。content_base64 で送った場合、承認待ちは最長 24 時間（送られた中身の保存期間）で、resubmit_request はできません（もう一度 adb_push を呼んでください）。" + queued,
			"annotations": ann("端末へファイルを送る", write),
			"inputSchema": schema(common(map[string]any{
				"local_path":     str("ゲート PC 上の送るファイルの絶対パス"),
				"content_base64": str("送るファイルの中身（base64）"),
				"remote_path":    str("端末上の書き込み先の絶対パス（例: /sdcard/Download/a.txt）"),
			}), "remote_path"),
		},
		{
			"name":        "adb_pull",
			"title":       "端末からファイルを取る",
			"description": fmt.Sprintf("端末上のファイル 1 つを取得します（adb -s <シリアル> pull）。通常のファイルで %d MiB までです。リスク Low。%s終了後、adb_fetch_artifact に request_id を渡すと中身（base64）を返します（24 時間保存）。", adbMaxArtifactBytes>>20, queued),
			"annotations": ann("端末からファイルを取る", read),
			"inputSchema": schema(common(map[string]any{
				"remote_path":     str("端末上のファイルの絶対パス"),
				"include_content": includeContent,
			}), "remote_path"),
		},
		{
			"name":        "adb_screencap",
			"title":       "画面を撮る",
			"description": "端末の画面を PNG で撮ります（adb -s <シリアル> exec-out screencap -p）。リスク Low。" + queued + "終了後、adb_fetch_artifact に request_id を渡すと PNG を画像ブロックと base64 で返します。",
			"annotations": ann("画面を撮る", read),
			"inputSchema": schema(common(map[string]any{"include_content": includeContent})),
		},
		{
			"name":        "adb_logcat",
			"title":       "ログを取る",
			"description": fmt.Sprintf("端末のログを取り出します（adb -s <シリアル> logcat -d -t <行数> [フィルタ]）。ストリームはせず、その時点の末尾だけです。結果は stdout に入り、MCP の maxOutputKB で切り詰められます。リスク Low。%s", queued),
			"annotations": ann("ログを取る", read),
			"inputSchema": schema(common(map[string]any{
				"lines":  map[string]any{"type": "integer", "minimum": 1, "maximum": adbMaxLogcatLines, "description": fmt.Sprintf("末尾から何行（既定 %d）", adbDefaultLogcatLines)},
				"filter": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "logcat のフィルタ（例: [\"ActivityManager:I\", \"*:S\"]）"},
			})),
		},
		{
			"name":        "adb_fetch_artifact",
			"title":       "取得したファイルを受け取る",
			"description": fmt.Sprintf("終了した adb_pull / adb_screencap の結果を返します（content_base64、PNG は画像ブロックも）。request_id は get_request_status と同じく一意に決まる前方一致でも引けます。%d MiB を超えるものは中身を返しません。エージェント用トークンで認証した場合、ほかのエージェントの要求は not_found になります。", adbMaxInlineBytes>>20),
			"annotations": ann("取得したファイルを受け取る", map[string]any{"readOnlyHint": true, "idempotentHint": true, "openWorldHint": false}),
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
				"request_id": str("adb_pull / adb_screencap の request_id"),
			}, "required": []string{"request_id"}, "additionalProperties": false},
		},
	}
}
