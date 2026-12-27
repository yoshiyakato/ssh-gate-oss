package main

// conn_auto_approval.go is the connection auto-approval (u03,
// docs/spec/phase9-ux.md): from the approval screen the human approves one
// request and lets commands on the same connection whose risk is at most that
// request's run without approval for 8 hours, 24 hours or 7 days.
//
// Rules:
//   - Scope is one connection, pinned to its user@host:port when granted
//     (TargetFP). Editing the connection's target ends the grant's effect; a
//     deleted connection never matches.
//   - Risk is at most MaxRisk, and High is never auto-approved.
//   - force_queue and the RequireApproval* switches (sudo, production,
//     write operations) still queue a command, as for the agent bypass.
//   - Every auto-approved run is a command_requests row with decided_by
//     "auto:<grant id>" (the audit record, also in the history). The grant
//     itself stays in conn_auto_approvals after it lapses or is revoked.
//   - The commands page lists the active grants and revokes them at once.

import (
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

// autoApprovalHours are the durations the approval screen offers.
var autoApprovalHours = []int{8, 24, 168}

func validAutoApprovalHours(h int) bool {
	return slices.Contains(autoApprovalHours, h)
}

// decidedByAutoPrefix marks a request run under a connection auto-approval.
const decidedByAutoPrefix = "auto:"

// ConnAutoApproval is one grant.
type ConnAutoApproval struct {
	ID           string `json:"id"`
	ConnectionID string `json:"connectionId"`
	ConnName     string `json:"connName"`
	TargetFP     string `json:"targetFp"`
	// MaxRisk is Low or Medium: the risk of the approved command.
	MaxRisk         string `json:"maxRisk"`
	Hours           int    `json:"hours"`
	GrantedAt       string `json:"grantedAt"`
	ExpiresAt       string `json:"expiresAt"`
	GrantedBy       string `json:"grantedBy"`
	SourceRequestID string `json:"sourceRequestId"`
	// RequestedBy is the agent of the approved request (for the list only;
	// the grant is not limited to that agent).
	RequestedBy string `json:"requestedBy"`
	RevokedAt   string `json:"revokedAt"`
	// Derived, never persisted.
	Active   bool `json:"active"`
	UseCount int  `json:"useCount"`
}

func (g ConnAutoApproval) activeAt(now time.Time) bool {
	if g.RevokedAt != "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, g.ExpiresAt)
	return err == nil && now.Before(t)
}

func (g ConnAutoApproval) covers(conn Connection, risk string, now time.Time) bool {
	return g.activeAt(now) && g.ConnectionID == conn.ID && g.TargetFP != "" &&
		g.TargetFP == targetFingerprint(conn) && risk != "High" &&
		riskRank[risk] <= riskRank[g.MaxRisk]
}

// autoApprovalRefusal says why a grant for conn at risk cannot be made (the
// request stays pending): High, or a RequireApproval* switch that would queue
// every command the grant covers.
func (a *App) autoApprovalRefusal(conn Connection, risk string) (ActionResult, bool) {
	if conn.connectionType() == "Serial" {
		return ActionResult{OK: false, Code: "serial_not_supported", Pending: true, Message: "シリアルの接続先には自動通過を設定できません"}, true
	}
	if adbUnboundTarget(conn) {
		// adb:auto follows whichever single device is plugged in: a grant
		// would carry over to another device (final audit).
		return ActionResult{OK: false, Code: "auto_unsupported", Pending: true, Message: "シリアルも無線 adb のアドレスも決めていない adb の接続先には自動通過を設定できません（つないだ端末が替わっても効いてしまうため）。接続先の編集で端末のシリアルを設定してください"}, true
	}
	if _, ok := riskRank[risk]; !ok || risk == "High" {
		return ActionResult{OK: false, Code: "auto_high", Pending: true, Message: "High のコマンドは自動通過にできません（毎回の承認が必要です）。通常の承認を使ってください"}, true
	}
	settings := a.GetMCPSettings()
	if settings.RequireApprovalWriteOp && risk != "Low" {
		return ActionResult{OK: false, Code: "auto_rule", Pending: true, Message: "設定の「書き込み系は承認必須」が有効なため、Medium の自動通過は効きません。通常の承認を使うか、Low のコマンドで設定してください"}, true
	}
	if settings.RequireApprovalProd && connIsProduction(conn) {
		return ActionResult{OK: false, Code: "auto_rule", Pending: true, Message: "設定の「本番タグは承認必須」が有効なため、この接続先では自動通過が効きません"}, true
	}
	return ActionResult{}, false
}

// adbUnboundTarget reports an adb connection with neither a serial nor a
// wireless address (fingerprint adb:auto).
func adbUnboundTarget(conn Connection) bool {
	return conn.isADB() && adbBoundSerial(conn) == ""
}

// connIsProduction reports the production tags RequireApprovalProd looks at.
func connIsProduction(conn Connection) bool {
	for _, tag := range conn.Tags {
		tag = strings.ToLower(strings.TrimSpace(tag))
		if tag == "prod" || tag == "production" || tag == "本番" {
			return true
		}
	}
	return false
}

// grantConnAutoApproval stores a grant made from the approved request.
func (a *App) grantConnAutoApproval(req CommandRequest, conn Connection, risk string, hours int) (ConnAutoApproval, error) {
	if !validAutoApprovalHours(hours) {
		return ConnAutoApproval{}, errors.New("invalid hours")
	}
	fp := targetFingerprint(conn)
	if fp == "" {
		return ConnAutoApproval{}, errors.New("接続先の実行先が空です")
	}
	if adbUnboundTarget(conn) {
		return ConnAutoApproval{}, errors.New("シリアルの無い adb の接続先には自動通過を設定できません")
	}
	now := a.clock()
	grant := ConnAutoApproval{
		ID:              fmt.Sprintf("AUTO-%d-%s", now.UnixMilli(), requestIDNonce()),
		ConnectionID:    conn.ID,
		ConnName:        conn.Name,
		TargetFP:        fp,
		MaxRisk:         risk,
		Hours:           hours,
		GrantedAt:       now.Format(time.RFC3339),
		ExpiresAt:       now.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339),
		GrantedBy:       decidedByGUI,
		SourceRequestID: req.ID,
		RequestedBy:     req.RequestedBy,
	}
	a.policyMu.Lock()
	defer a.policyMu.Unlock()
	if a.store != nil {
		if err := a.store.insertConnAutoApproval(grant); err != nil {
			return ConnAutoApproval{}, err
		}
	}
	a.mu.Lock()
	a.connAutoApprovals = append(a.connAutoApprovals, grant)
	a.mu.Unlock()
	log.Printf("auto-approval %s granted: %s (%s) risk<=%s until %s (from %s)", grant.ID, grant.ConnName, grant.TargetFP, grant.MaxRisk, grant.ExpiresAt, grant.SourceRequestID)
	return grant, nil
}

// connAutoApprovalFor returns the active grant that lets an agent command run
// without approval, if any. The same rules as the agent bypass apply on top
// (force_queue and the RequireApproval* switches).
func (a *App) connAutoApprovalFor(conn Connection, risk string, command string, forceQueue bool) (ConnAutoApproval, bool) {
	if forceQueue || risk == "High" || conn.connectionType() == "Serial" || adbUnboundTarget(conn) {
		return ConnAutoApproval{}, false
	}
	if adbTransferDirective(conn, command) {
		// adb install / push put files on the device: like put_file (u04)
		// they always wait for a human, whatever the grant covers.
		return ConnAutoApproval{}, false
	}
	settings := a.GetMCPSettings()
	if settings.RequireApprovalWriteOp && risk != "Low" {
		return ConnAutoApproval{}, false
	}
	if settings.RequireApprovalSudo && commandUsesSudoFor(conn, command) {
		return ConnAutoApproval{}, false
	}
	if settings.RequireApprovalProd && connIsProduction(conn) {
		return ConnAutoApproval{}, false
	}
	now := a.clock()
	a.mu.RLock()
	defer a.mu.RUnlock()
	var best ConnAutoApproval
	found := false
	for _, g := range a.connAutoApprovals {
		if g.covers(conn, risk, now) && (!found || g.ExpiresAt > best.ExpiresAt) {
			best, found = g, true
		}
	}
	return best, found
}

// ListConnAutoApprovals returns the active grants, newest first, with how
// many commands each has let through (among the requests in memory).
func (a *App) ListConnAutoApprovals() []ConnAutoApproval {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.connAutoApprovalsViewLocked()
}

func (a *App) connAutoApprovalsViewLocked() []ConnAutoApproval {
	now := a.clock()
	uses := map[string]int{}
	for _, req := range a.requests {
		if id, ok := strings.CutPrefix(req.DecidedBy, decidedByAutoPrefix); ok {
			uses[id]++
		}
	}
	out := []ConnAutoApproval{}
	for _, g := range a.connAutoApprovals {
		if !g.activeAt(now) {
			continue
		}
		g.Active = true
		g.UseCount = uses[g.ID]
		out = append(out, g)
	}
	slices.SortFunc(out, func(x, y ConnAutoApproval) int { return strings.Compare(y.GrantedAt+y.ID, x.GrantedAt+x.ID) })
	return out
}

// RevokeConnAutoApproval ends a grant now. The row stays (revoked_at set).
func (a *App) RevokeConnAutoApproval(id string) ActionResult {
	id = strings.TrimSpace(id)
	a.policyMu.Lock()
	defer a.policyMu.Unlock()
	return a.revokeConnAutoApprovalLocked(id)
}

// revokeConnAutoApprovalLocked: callers hold a.policyMu.
func (a *App) revokeConnAutoApprovalLocked(id string) ActionResult {
	now := a.clock()
	a.mu.RLock()
	index := slices.IndexFunc(a.connAutoApprovals, func(g ConnAutoApproval) bool { return g.ID == id })
	var grant ConnAutoApproval
	if index >= 0 {
		grant = a.connAutoApprovals[index]
	}
	a.mu.RUnlock()
	if index < 0 || !grant.activeAt(now) {
		return ActionResult{OK: false, Code: "not_found", Message: "有効な自動通過が見つかりません（期限切れか取り消し済みです）"}
	}
	revokedAt := now.Format(time.RFC3339)
	if a.store != nil {
		if err := a.store.revokeConnAutoApproval(id, revokedAt); err != nil {
			return ActionResult{OK: false, Code: "storage", Message: fmt.Sprintf("自動通過を取り消せません: %v", err)}
		}
	}
	a.mu.Lock()
	for i := range a.connAutoApprovals {
		if a.connAutoApprovals[i].ID == id {
			a.connAutoApprovals[i].RevokedAt = revokedAt
		}
	}
	a.mu.Unlock()
	log.Printf("auto-approval %s revoked", id)
	return ActionResult{OK: true, ID: id, Message: fmt.Sprintf("%s の自動通過を取り消しました", grant.ConnName)}
}

// RevokeAllConnAutoApprovals ends every active grant.
func (a *App) RevokeAllConnAutoApprovals() ActionResult {
	a.policyMu.Lock()
	defer a.policyMu.Unlock()
	a.mu.RLock()
	now := a.clock()
	var ids []string
	for _, g := range a.connAutoApprovals {
		if g.activeAt(now) {
			ids = append(ids, g.ID)
		}
	}
	a.mu.RUnlock()
	var failed []string
	for _, id := range ids {
		if r := a.revokeConnAutoApprovalLocked(id); !r.OK && r.Code != "not_found" {
			failed = append(failed, id)
		}
	}
	if len(failed) > 0 {
		return ActionResult{OK: false, Code: "storage", Message: "取り消せなかった自動通過があります: " + strings.Join(failed, ", ")}
	}
	return ActionResult{OK: true, Message: fmt.Sprintf("自動通過を %d 件取り消しました", len(ids))}
}

// pruneConnAutoApprovals drops lapsed grants from memory (the rows stay in
// SQLite as the record). Called by the expiry sweeper.
func (a *App) pruneConnAutoApprovals() {
	now := a.clock()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.connAutoApprovals = slices.DeleteFunc(a.connAutoApprovals, func(g ConnAutoApproval) bool { return !g.activeAt(now) })
}
