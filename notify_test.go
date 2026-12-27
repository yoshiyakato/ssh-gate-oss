package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// u07: title / purpose, queue_position and approval-wait notifications
// (docs/spec/phase9-ux.md).

func TestNormalizeRequestLabels(t *testing.T) {
	got, err := normalizeRequestLabels("  DB\tバックアップ\r\n確認 ", "  何のため\n二行目  ")
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "DB バックアップ  確認" || got.Purpose != "何のため\n二行目" {
		t.Fatalf("labels = %+v", got)
	}
	if _, err := normalizeRequestLabels(strings.Repeat("あ", maxTitleRunes), strings.Repeat("い", maxPurposeRunes)); err != nil {
		t.Fatalf("limits are inclusive: %v", err)
	}
	if _, err := normalizeRequestLabels(strings.Repeat("あ", maxTitleRunes+1), ""); err == nil {
		t.Fatal("title over the limit must be refused")
	}
	if _, err := normalizeRequestLabels("", strings.Repeat("い", maxPurposeRunes+1)); err == nil {
		t.Fatal("purpose over the limit must be refused")
	}
}

func TestQueuePositionLocked(t *testing.T) {
	// a.requests is newest first.
	reqs := []CommandRequest{
		{ID: "r4", Status: statePending},
		{ID: "r3", Status: stateSucceeded},
		{ID: "r2", Status: statePending},
		{ID: "r1", Status: statePending},
	}
	for id, want := range map[string]int{"r1": 1, "r2": 2, "r4": 3, "r3": 0, "nope": 0} {
		pos, total := queuePositionLocked(reqs, id)
		if pos != want || total != 3 {
			t.Errorf("%s: pos=%d total=%d, want %d/3", id, pos, total, want)
		}
	}
}

func TestExecuteCommandTitlePurposeAndQueuePosition(t *testing.T) {
	app := newTestApp(t)
	conn := addTestConnection(t, app, Connection{Name: "lab", Host: "127.0.0.1", Port: 22, User: "u"})

	first, isErr := callTool(t, app, "execute_command",
		`{"host":"lab","command":"pg_dump app","agent_name":"agent-a","title":"P-252 DB バックアップ","purpose":"夜間バックアップが\n取れているかの確認"}`)
	if isErr || first["state"] != statePending {
		t.Fatalf("first: %v", first)
	}
	if first["title"] != "P-252 DB バックアップ" || first["purpose"] != "夜間バックアップが\n取れているかの確認" {
		t.Fatalf("labels missing from execute_command: %v", first)
	}
	if first["queue_position"] != float64(1) || first["queue_length"] != float64(1) {
		t.Fatalf("first queue position: %v", first)
	}
	second, _ := callTool(t, app, "execute_command", `{"host":"lab","command":"df -h","agent_name":"agent-a"}`)
	if second["queue_position"] != float64(2) || second["queue_length"] != float64(2) {
		t.Fatalf("second queue position: %v", second)
	}
	if _, ok := second["title"]; ok {
		t.Fatalf("no title given, none expected: %v", second)
	}

	firstID, secondID := first["request_id"].(string), second["request_id"].(string)
	st := statusOf(t, app, secondID, 0)
	if st["queue_position"] != float64(2) || st["queue_length"] != float64(2) {
		t.Fatalf("status of second: %v", st)
	}
	if r := app.RejectCommand(firstID); !r.OK {
		t.Fatal(r.Message)
	}
	st = statusOf(t, app, secondID, 0)
	if st["queue_position"] != float64(1) || st["queue_length"] != float64(1) {
		t.Fatalf("second moves up after the first is decided: %v", st)
	}
	st = statusOf(t, app, firstID, 0)
	if _, ok := st["queue_position"]; ok || st["title"] != "P-252 DB バックアップ" {
		t.Fatalf("decided request: no queue_position, keeps its title: %v", st)
	}

	hist, isErr := callTool(t, app, "get_command_history", `{"agent_name":"agent-a"}`)
	if isErr {
		t.Fatalf("history: %v", hist)
	}
	found := false
	for _, item := range hist["requests"].([]any) {
		row := item.(map[string]any)
		if row["request_id"] == firstID {
			found = row["title"] == "P-252 DB バックアップ" && row["purpose"] != nil
		}
	}
	if !found {
		t.Fatalf("history must carry title and purpose: %v", hist)
	}

	// Stored in SQLite: the GUI history and a restart keep them.
	stored, ok, err := app.store.loadCommandRequest(firstID)
	if err != nil || !ok || stored.Title != "P-252 DB バックアップ" || stored.Purpose != "夜間バックアップが\n取れているかの確認" {
		t.Fatalf("stored = %+v ok=%v err=%v", stored, ok, err)
	}
	_ = conn
}

func TestExecuteCommandRefusesLongTitle(t *testing.T) {
	app := newTestApp(t)
	addTestConnection(t, app, Connection{Name: "lab", Host: "127.0.0.1", Port: 22, User: "u"})
	args, _ := json.Marshal(map[string]any{"host": "lab", "command": "id", "agent_name": "a", "title": strings.Repeat("x", maxTitleRunes+1)})
	rec := app.serveTest(t, mcpCall{body: toolCall("execute_command", string(args))})
	if !strings.Contains(rec.Body.String(), "title must be at most") {
		t.Fatalf("expected invalid params: %s", rec.Body.String())
	}
	if n := len(app.GetInitialData().Requests); n != 0 {
		t.Fatalf("nothing should be queued, got %d", n)
	}
}

func TestToolSchemaListsTitlePurposeQueuePosition(t *testing.T) {
	for _, tool := range mcpTools() {
		switch tool["name"] {
		case "execute_command", "request_command_execution":
			props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
			if props["title"] == nil || props["purpose"] == nil {
				t.Errorf("%s: title/purpose missing from inputSchema", tool["name"])
			}
		case "get_request_status":
			items := tool["outputSchema"].(map[string]any)["properties"].(map[string]any)["requests"].(map[string]any)["items"].(map[string]any)
			props := items["properties"].(map[string]any)
			if props["queue_position"] == nil || props["queue_length"] == nil || props["title"] == nil {
				t.Errorf("get_request_status: queue_position/title missing from outputSchema")
			}
		}
	}
}

type noticeRecorder struct {
	mu      sync.Mutex
	events  []pendingNotice
	desktop []pendingNotice
}

func (r *noticeRecorder) install(app *App) {
	app.emit = func(name string, payload any) {
		if name != approvalPendingEvent {
			return
		}
		r.mu.Lock()
		r.events = append(r.events, payload.(pendingNotice))
		r.mu.Unlock()
	}
	app.desktopNotify = func(n pendingNotice) {
		r.mu.Lock()
		r.desktop = append(r.desktop, n)
		r.mu.Unlock()
	}
}

func (r *noticeRecorder) counts() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events), len(r.desktop)
}

func TestPendingRequestAnnounced(t *testing.T) {
	app := newTestApp(t)
	addTestConnection(t, app, Connection{Name: "lab", Host: "127.0.0.1", Port: 22, User: "u"})
	rec := &noticeRecorder{}
	rec.install(app)

	out, _ := callTool(t, app, "execute_command",
		`{"host":"lab","command":"mysql -u root --password=hunter2 -e 'select 1'","agent_name":"agent-a","title":"件名A","purpose":"用途A"}`)
	events, desktop := rec.counts()
	if events != 1 || desktop != 1 {
		t.Fatalf("events=%d desktop=%d, want 1/1", events, desktop)
	}
	n := rec.events[0]
	if n.RequestID != out["request_id"] || n.Title != "件名A" || n.Purpose != "用途A" || n.Host != "lab" || n.Agent != "agent-a" ||
		n.QueuePosition != 1 || n.QueueLength != 1 {
		t.Fatalf("notice = %+v", n)
	}
	if n.BrowserNotify {
		t.Fatal("the GUI notifies through the OS, not the browser")
	}
	if strings.Contains(n.Command, "hunter2") || !strings.Contains(n.Command, "REDACTED") {
		t.Fatalf("secrets must be masked in notifications: %q", n.Command)
	}

	// Off: the event still goes out (the queue refreshes), no OS notice.
	app.mu.Lock()
	app.mcp.NotifyDesktop = false
	app.mu.Unlock()
	callTool(t, app, "execute_command", `{"host":"lab","command":"id","agent_name":"agent-a"}`)
	if events, desktop = rec.counts(); events != 2 || desktop != 1 {
		t.Fatalf("NotifyDesktop=false: events=%d desktop=%d", events, desktop)
	}
}

func TestBypassedRunIsNotAnnounced(t *testing.T) {
	app := newTestApp(t)
	rec := &noticeRecorder{}
	rec.install(app)
	_, token := bypassAgent(t, app)
	out := bypassExec(t, app, token, map[string]any{"host": "lab", "command": "echo hi", "title": "即時"})
	if out["auto_executed"] != true || out["title"] != "即時" {
		t.Fatalf("bypassed run: %v", out)
	}
	if events, desktop := rec.counts(); events != 0 || desktop != 0 {
		t.Fatalf("no approval wait, no notice: events=%d desktop=%d", events, desktop)
	}
}

// fakeSink is an eventSink: a ctx carrying it is the headless Web admin.
type fakeSink struct {
	mu     sync.Mutex
	events []string
	last   any
}

func (s *fakeSink) publish(name string, payload any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, name)
	s.last = payload
}

func TestHeadlessAnnouncesToBrowser(t *testing.T) {
	app := newTestApp(t)
	addTestConnection(t, app, Connection{Name: "lab", Host: "127.0.0.1", Port: 22, User: "u"})
	sink := &fakeSink{}
	app.ctx = withWebHub(context.Background(), sink)
	desktop := 0
	app.desktopNotify = func(pendingNotice) { desktop++ }

	callTool(t, app, "execute_command", `{"host":"lab","command":"id","agent_name":"agent-a","title":"t"}`)
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.events) != 1 || sink.events[0] != approvalPendingEvent {
		t.Fatalf("hub events = %v", sink.events)
	}
	if n := sink.last.(pendingNotice); !n.BrowserNotify || n.Title != "t" {
		t.Fatalf("headless notice = %+v", n)
	}
	if desktop != 0 {
		t.Fatal("headless must not call the OS notifier")
	}
}

func TestPendingRequestWebhook(t *testing.T) {
	app := newTestApp(t)
	addTestConnection(t, app, Connection{Name: "lab", Host: "127.0.0.1", Port: 22, User: "u"})
	got := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var card map[string]any
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(body, &card) != nil {
			t.Errorf("bad webhook request: %s %s %s", r.Method, r.Header.Get("Content-Type"), body)
		}
		got <- card
	}))
	defer srv.Close()

	settings := app.GetInitialData().MCP
	settings.NotifyWebhookURL = "  " + srv.URL + "/hook  "
	if r := app.SaveMCPSettings(settings); !r.OK {
		t.Fatalf("save: %s", r.Message)
	}
	if app.mcp.NotifyWebhookURL != srv.URL+"/hook" {
		t.Fatalf("URL not trimmed: %q", app.mcp.NotifyWebhookURL)
	}
	callTool(t, app, "execute_command",
		`{"host":"lab","command":"echo ghp_abcdefghijklmnopqrstuvwxyz0123","agent_name":"agent-a","title":"[click](http://evil) *b*","purpose":"用途"}`)

	var card map[string]any
	select {
	case card = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("webhook not called")
	}
	if card["@type"] != "MessageCard" || !strings.Contains(card["title"].(string), "承認待ち") {
		t.Fatalf("card = %v", card)
	}
	raw, _ := json.Marshal(card)
	text := string(raw)
	// title / facts are Markdown in Teams: the agent's text is escaped.
	// summary is plain text and keeps it as written.
	if title := card["title"].(string); title != `承認待ち: \[click\]\(http://evil\) \*b\*` {
		t.Fatalf("title must be escaped: %q", title)
	}
	if strings.Contains(text, `"value":"[click]`) {
		t.Fatalf("facts must be escaped: %s", text)
	}
	if strings.Contains(text, "ghp_abcdefghijklmnopqrstuvwxyz0123") {
		t.Fatalf("secret leaked to the webhook: %s", text)
	}
	for _, want := range []string{"用途", "lab", "agent-a"} {
		if !strings.Contains(text, want) {
			t.Fatalf("card lacks %q: %s", want, text)
		}
	}
}

func TestWebhookURLValidation(t *testing.T) {
	for _, ok := range []string{"", "https://example.webhook.office.com/webhookb2/x", "http://127.0.0.1:9000/hook"} {
		if err := validateWebhookURL(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"ftp://x/y", "example.com/hook", "https://", "javascript:alert(1)", "https://u:p@example.com/h",
		"https://example.com/" + strings.Repeat("a", maxWebhookURLLen)} {
		if err := validateWebhookURL(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
	app := newTestApp(t)
	settings := app.GetInitialData().MCP
	settings.NotifyWebhookURL = "ftp://example.com/hook"
	if r := app.SaveMCPSettings(settings); r.OK || r.Code != "invalid_webhook" {
		t.Fatalf("bad URL saved: %+v", r)
	}
}

func TestNotifySettingsPersist(t *testing.T) {
	isolateEnv(t)
	app := NewApp()
	if !app.mcp.NotifyDesktop {
		t.Fatal("desktop notifications are on by default")
	}
	settings := app.GetInitialData().MCP
	settings.NotifyDesktop = false
	settings.NotifyWebhookURL = "https://example.com/hook"
	if r := app.SaveMCPSettings(settings); !r.OK {
		t.Fatal(r.Message)
	}
	app.shutdown(context.Background())
	reloaded := NewApp()
	defer reloaded.shutdown(context.Background())
	if reloaded.mcp.NotifyDesktop || reloaded.mcp.NotifyWebhookURL != "https://example.com/hook" {
		t.Fatalf("reloaded = desktop %v url %q", reloaded.mcp.NotifyDesktop, reloaded.mcp.NotifyWebhookURL)
	}
}

func TestWebhookEscapeAndThrottle(t *testing.T) {
	if got := webhookEscape("a<b>\x07c‮"); got != `a\<b\> c ` {
		t.Fatalf("escape = %q", got)
	}
	app := &App{}
	app.webhookInflight.Store(maxWebhookPosts)
	// Over the limit: dropped without a goroutine or a request.
	app.postWebhook("http://127.0.0.1:1/never", pendingNotice{RequestID: "REQ-x"})
	if n := app.webhookInflight.Load(); n != maxWebhookPosts {
		t.Fatalf("inflight = %d", n)
	}
}
