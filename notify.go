package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Approval-wait notifications (u07, docs/spec/phase9-ux.md). A new pending
// request is announced three ways, each optional:
//   - the approvalPendingEvent event, which both front-ends receive (the GUI
//     through Wails, the headless Web admin through /api/events). The
//     frontend refreshes the queue at once and, in the headless build, shows
//     a browser notification when payload.browserNotify is true;
//   - an OS notification in the GUI build (platformNotify, notify_wails.go);
//   - a POST of a Teams-compatible MessageCard to NotifyWebhookURL.
// None of them can block or fail the request itself.

const (
	approvalPendingEvent = "approval:pending"

	// maxTitleRunes / maxPurposeRunes bound execute_command's title and
	// purpose arguments.
	maxTitleRunes   = 120
	maxPurposeRunes = 1000
	// maxWebhookURLLen bounds NotifyWebhookURL.
	maxWebhookURLLen = 2048
	// webhookTimeout bounds one webhook POST; maxWebhookPosts bounds the
	// POSTs in flight (more are dropped and logged, never queued).
	webhookTimeout  = 10 * time.Second
	maxWebhookPosts = 4
	// noticeCommandRunes bounds the command quoted in a notification.
	noticeCommandRunes = 200
)

// requestLabels are the agent's optional 件名 (title) and 用途 (purpose).
type requestLabels struct {
	Title   string
	Purpose string
}

// normalizeRequestLabels trims title and purpose and checks their length.
// The title is one line: line breaks and tabs become spaces. Other control
// characters are kept so the approval screen can mark them (hidden-char
// warning), exactly as for reason.
func normalizeRequestLabels(title, purpose string) (requestLabels, error) {
	title = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		return r
	}, title))
	purpose = strings.TrimSpace(purpose)
	if utf8.RuneCountInString(title) > maxTitleRunes {
		return requestLabels{}, fmt.Errorf("title must be at most %d characters", maxTitleRunes)
	}
	if utf8.RuneCountInString(purpose) > maxPurposeRunes {
		return requestLabels{}, fmt.Errorf("purpose must be at most %d characters", maxPurposeRunes)
	}
	return requestLabels{Title: title, Purpose: purpose}, nil
}

// validateWebhookURL accepts "" (off) or an absolute http(s) URL with a host.
func validateWebhookURL(raw string) error {
	if raw == "" {
		return nil
	}
	if len(raw) > maxWebhookURLLen {
		return fmt.Errorf("Webhook URL は %d 文字以内にしてください", maxWebhookURLLen)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return errors.New("Webhook URL は http:// か https:// で始まる URL にしてください")
	}
	if u.User != nil {
		return errors.New("Webhook URL にユーザー名・パスワードを含めないでください")
	}
	return nil
}

// pendingNotice is the payload of approvalPendingEvent and the source of the
// OS notification and the webhook message.
type pendingNotice struct {
	RequestID     string `json:"requestId"`
	Title         string `json:"title"`
	Purpose       string `json:"purpose"`
	Host          string `json:"host"`
	Agent         string `json:"agent"`
	Risk          string `json:"risk"`
	Command       string `json:"command"`
	RequestedAt   string `json:"requestedAt"`
	QueuePosition int    `json:"queuePosition"`
	QueueLength   int    `json:"queueLength"`
	// BrowserNotify tells the headless Web admin to show a browser
	// notification. False in the GUI, which notifies through the OS.
	BrowserNotify bool `json:"browserNotify"`
}

// headline is the one-line summary: the title, else the (redacted) command.
func (n pendingNotice) headline() string {
	if n.Title != "" {
		return n.Title
	}
	return n.Command
}

// body is the notification text under the headline.
func (n pendingNotice) body() string {
	var b strings.Builder
	if n.Purpose != "" {
		b.WriteString(ellipsize(n.Purpose, noticeCommandRunes))
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "%s / %s / risk %s", n.Host, n.Agent, n.Risk)
	return b.String()
}

// noticeCommand is the command as quoted in notifications: secrets masked
// (the AI session redaction rules, PEM private key blocks included, also
// unterminated ones), one line, at most noticeCommandRunes. Redaction runs
// on the whole command before it is cut, so a cut never shows key text.
func noticeCommand(command string) string {
	return ellipsize(strings.Join(strings.Fields(redactSecretText(command)), " "), noticeCommandRunes)
}

// ellipsize cuts s to max runes and marks the cut with "…".
func ellipsize(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return truncateRunes(s, max) + "…"
}

// queuePosition returns req's 1-based place among the pending requests,
// oldest first, and how many are pending. pos is 0 when id is not pending.
func (a *App) queuePosition(id string) (pos int, total int) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return queuePositionLocked(a.requests, id)
}

// queuePositionLocked works on a.requests (newest first). Ties in the
// request time keep the slice order, so the position is stable.
func queuePositionLocked(requests []CommandRequest, id string) (pos int, total int) {
	found := false
	after := 0 // pending requests newer than id
	for _, req := range requests {
		if req.Status != statePending {
			continue
		}
		total++
		if req.ID == id {
			found = true
			continue
		}
		if !found {
			after++
		}
	}
	if !found {
		return 0, total
	}
	return total - after, total
}

// withQueuePosition adds queue_position / queue_length to the view of a
// pending request.
func (a *App) withQueuePosition(view map[string]any, req CommandRequest) map[string]any {
	if req.Status != statePending {
		return view
	}
	if pos, total := a.queuePosition(req.ID); pos > 0 {
		view["queue_position"] = pos
		view["queue_length"] = total
	}
	return view
}

// announcePendingRequest is called once a new pending request is recorded.
// It never blocks on the network or the OS: the webhook and the OS
// notification run on their own goroutines.
func (a *App) announcePendingRequest(req CommandRequest) {
	a.mu.RLock()
	settings := a.mcp
	pos, total := queuePositionLocked(a.requests, req.ID)
	a.mu.RUnlock()

	headless := webHubFrom(a.ctx) != nil
	notice := pendingNotice{
		RequestID:     req.ID,
		Title:         req.Title,
		Purpose:       req.Purpose,
		Host:          req.Host,
		Agent:         req.RequestedBy,
		Risk:          req.Risk,
		Command:       noticeCommand(req.Command),
		RequestedAt:   req.RequestedAt,
		QueuePosition: pos,
		QueueLength:   total,
		BrowserNotify: settings.NotifyDesktop && headless,
	}
	a.emitEvent(approvalPendingEvent, notice)
	if settings.NotifyDesktop && !headless {
		a.sendDesktopNotification(notice)
	}
	if settings.NotifyWebhookURL != "" {
		a.postWebhook(settings.NotifyWebhookURL, notice)
	}
}

// platformNotify shows an OS notification. Set by notify_wails.go in the GUI
// build; nil in the headless-only build.
var platformNotify func(ctx context.Context, n pendingNotice) error

// sendDesktopNotification hands notice to the test hook a.desktopNotify, or
// to the Wails runtime. Like emitEvent, it never calls Wails with a ctx it
// did not create: test apps (a.emit set) and a ctx carrying the Web hub
// (--headless) are skipped.
func (a *App) sendDesktopNotification(notice pendingNotice) {
	if a.desktopNotify != nil {
		a.desktopNotify(notice)
		return
	}
	ctx := a.ctx
	if a.emit != nil || ctx == nil || platformNotify == nil || webHubFrom(ctx) != nil {
		return
	}
	go func() {
		if err := platformNotify(ctx, notice); err != nil {
			log.Printf("approval notification: %v", err)
		}
	}()
}

// webhookCard is a legacy Office 365 connector MessageCard. Teams incoming
// webhooks render it; Slack-style receivers read "text".
type webhookCard struct {
	Type       string           `json:"@type"`
	Context    string           `json:"@context"`
	Summary    string           `json:"summary"`
	ThemeColor string           `json:"themeColor"`
	Title      string           `json:"title"`
	Text       string           `json:"text"`
	Sections   []webhookSection `json:"sections"`
}

type webhookSection struct {
	Facts []webhookFact `json:"facts"`
}

type webhookFact struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// webhookEscape keeps agent-supplied text from becoming Markdown or HTML in
// the receiver (links, mentions, formatting): control characters become
// spaces and markup characters are backslash-escaped.
func webhookEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteString("\n")
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			b.WriteByte(' ')
		case strings.ContainsRune("\\`*_{}[]()<>#&|~", r):
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// plainLine is s with control and format characters turned into spaces.
func plainLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
}

func webhookThemeColor(risk string) string {
	switch risk {
	case "High":
		return "D13438"
	case "Medium":
		return "FFAA44"
	}
	return "0078D7"
}

// webhookPayload builds the MessageCard for notice.
func webhookPayload(n pendingNotice) webhookCard {
	headline := webhookEscape(n.headline())
	text := "ssh-gate: 承認待ちの要求があります"
	if n.Purpose != "" {
		text += "\n\n用途: " + webhookEscape(ellipsize(n.Purpose, noticeCommandRunes))
	}
	facts := []webhookFact{
		{Name: "件名", Value: webhookEscape(n.Title)},
		{Name: "接続先", Value: webhookEscape(n.Host)},
		{Name: "エージェント", Value: webhookEscape(n.Agent)},
		{Name: "リスク", Value: webhookEscape(n.Risk)},
		{Name: "コマンド", Value: webhookEscape(n.Command)},
		{Name: "要求 ID", Value: webhookEscape(n.RequestID)},
	}
	if n.QueueLength > 0 {
		facts = append(facts, webhookFact{Name: "承認待ち", Value: fmt.Sprintf("%d 件中 %d 番目", n.QueueLength, n.QueuePosition)})
	}
	kept := facts[:0]
	for _, f := range facts {
		if f.Value != "" {
			kept = append(kept, f)
		}
	}
	return webhookCard{
		Type:    "MessageCard",
		Context: "https://schema.org/extensions",
		// summary is plain text (the receiver's own notification line).
		Summary:    "ssh-gate 承認待ち: " + plainLine(n.headline()),
		ThemeColor: webhookThemeColor(n.Risk),
		Title:      "承認待ち: " + headline,
		Text:       text,
		Sections:   []webhookSection{{Facts: kept}},
	}
}

// webhookClient does not follow redirects: the configured URL is the only
// place a notification goes.
var webhookClient = &http.Client{
	Timeout: webhookTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// postWebhook sends notice in the background. At most maxWebhookPosts run at
// once; a notification over that is dropped (logged), never queued, so a slow
// receiver cannot pile up goroutines. Shutdown (appCtx) cancels them.
func (a *App) postWebhook(target string, notice pendingNotice) {
	body, err := json.Marshal(webhookPayload(notice))
	if err != nil {
		log.Printf("approval webhook: %v", err)
		return
	}
	if a.webhookInflight.Add(1) > maxWebhookPosts {
		a.webhookInflight.Add(-1)
		log.Printf("approval webhook: %d posts in flight; dropped the notice for %s", maxWebhookPosts, notice.RequestID)
		return
	}
	parent := a.appCtx
	if parent == nil {
		parent = context.Background()
	}
	go func() {
		defer a.webhookInflight.Add(-1)
		ctx, cancel := context.WithTimeout(parent, webhookTimeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
		if err != nil {
			log.Printf("approval webhook: %v", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := webhookClient.Do(req)
		if err != nil {
			// The URL may carry a secret (Teams/Slack put it in the path):
			// log the host only.
			var uerr *url.Error
			if errors.As(err, &uerr) {
				err = uerr.Err
			}
			log.Printf("approval webhook to %s: %v", webhookHost(target), err)
			return
		}
		res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode > 299 {
			log.Printf("approval webhook to %s: HTTP %d", webhookHost(target), res.StatusCode)
		}
	}()
}

func webhookHost(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Host
	}
	return "?"
}
