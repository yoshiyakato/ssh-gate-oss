// Approval queue, approval detail and command history (the 'commands' page),
// split out of main.js. Phase 3 adds the resolved execution target
// (GetApprovalTarget), the per-code handling of approval results and the
// approval-bypass confirmation; phase 4 adds the serverFilter view. u03 adds
// the risk reasons and the connection auto-approval (approve and let the same
// connection's commands up to this risk run for 8 hours / 24 hours / 7 days,
// listed and revocable on this page; docs/spec/phase9-ux.md).
//
// Contract with main.js (phase2-contract §2.1/§2.2):
// - Only model.js and dialog.js are imported; everything else comes through ctx.
// - state.selectedRequestId and state.dirty.approval keep their phase 2
//   meaning. state.approvals (createApprovalsState) is owned by this module.
// - `view` is deriveServerView(...)'s result (phase4-ui-integration §2.1):
//   { filter, queue, history, selectedRequest, hiddenPending, unknownIds }.
//   Without it the page shows every request, as in phase 2.
// - Request-derived strings are put in with textContent / value only; the
//   page is built with DOM nodes, never with innerHTML.
// - The audit #22/#40 rule is kept: approve / bypass / reject act only on the
//   request the on-screen form was drawn for, and refuse with
//   cmd.staleSelection otherwise.

import {
  ApproveCommand,
  ApproveCommandAndBypassAgent,
  ApproveCommandConfirmed,
  GetApprovalTarget,
  RejectCommand,
  RevokeAgentApprovalBypass,
} from '../wailsjs/go/main/App';

import { askConfirm } from './dialog.js';
import { requestStateLabelKey } from './model.js';

// The u03 methods (ApproveCommandWithAutoApproval, RevokeConnAutoApproval,
// RevokeAllConnAutoApprovals) are reached through window.go.main.App (the
// Wails bindings, or headless-shim.js on the Web) like aisessions.js does,
// so a build or test without regenerated bindings still loads this module.
let autoApi = null;

export function setApprovalsAutoApi(api) {
  autoApi = api;
}

function autoBackend() {
  return autoApi ?? globalThis.window?.go?.main?.App ?? {};
}

async function callAuto(name, ...args) {
  const fn = autoBackend()[name];
  if (typeof fn !== 'function') return { ok: false, message: `${name} is not available` };
  return fn(...args);
}

// AUTO_APPROVAL_HOURS are the choices of the approval screen (the backend
// accepts only these).
export const AUTO_APPROVAL_HOURS = Object.freeze([8, 24, 168]);

// Strings already in BASE_I18N (cmd.*, hist.*, common.*) are reused as they
// are; everything new is under `appr.`.
export const APPROVALS_I18N = {
  ja: {
    'appr.target.title': '実行先',
    'appr.target.loading': '実行先を確認しています…',
    'appr.target.error': '実行先を確認できませんでした。承認するとバックエンドが改めて確認します',
    'appr.target.name': '接続先',
    'appr.target.resolvedBy': '照合方法',
    'appr.target.resolvedBy.id': '接続先ID（要求時に記録）',
    'appr.target.resolvedBy.name': '接続先名（IDの無い古い要求）',
    'appr.target.requested': '要求時の実行先',
    'appr.target.current': '現在の実行先',
    'appr.target.workDir': '作業フォルダ',
    'appr.target.env': '追加の PATH・環境変数',
    'appr.target.noFp': '記録なし',
    'appr.target.hostKey': 'ホスト鍵の指紋',
    'appr.target.hostKeyUnknown': '未登録（GUIから初めて接続したときに記録されます）',
    'appr.target.notFound': '実行先が接続先一覧にありません（削除された可能性があります）。承認しても実行されず、失敗として記録されます',
    'appr.target.notExecutable': 'シリアルの接続先ではコマンドを実行できません。拒否してください',
    'appr.target.changed': '要求後に実行先が変わりました（{from} → {to}）。この要求は承認できません',
    'appr.target.changedAction': '拒否してエージェントに再依頼させてください',
    'appr.blocked.changed': '実行先が変わったため承認できません',
    'appr.blocked.unknown': '実行先が記録されていないため承認できません',
    'appr.target.unknown': '要求時の実行先が記録されていない古い要求です。承認できないので、拒否してエージェントに再度依頼させてください',
    'appr.code.target_unknown': '要求時の実行先が記録されていない古い要求のため承認できません。拒否してエージェントに再度依頼させてください',
    'appr.blocked.notExecutable': 'シリアルの接続先では実行できません',
    'appr.unknownConnection': '不明な接続先',
    'appr.hiddenPending': 'ほかの接続先に承認待ちが {n} 件あります',
    'appr.showAll': 'すべて表示',
    'appr.queueEmptyFiltered': '{name} の承認待ちはありません',
    'appr.historyEmptyFiltered': '{name} の履歴はありません',
    'appr.code.not_pending': 'この要求は既に処理されています。表示を更新しました',
    'appr.code.expired': '承認期限を過ぎたため、この要求は失効しました',
    'appr.code.risk_increased': '修正したコマンドのリスクが要求時より上がりました',
    'appr.code.bearer_required': '承認省略には、MCP設定で発行するBearerトークンかエージェント専用トークンが必要です。要求は承認待ちのままです',
    'appr.code.target_changed': '要求後に実行先が変わったため承認できませんでした。拒否してエージェントに再依頼させてください',
    'appr.code.shutting_down': '終了処理中のため承認できません',
    'appr.code.canceled': '切断されたため実行しませんでした',
    'appr.code.storage': '実行しましたが、結果をデータベースに保存できませんでした。表示中の結果は再起動後に残りません',
    'appr.code.serial_not_supported': 'シリアルの接続先では承認・実行できません。この要求は拒否してください',
    'appr.riskCanceled': '承認を取りやめました。修正したコマンドはそのまま残しています',
    'appr.bypassRiskIncreased': '修正でリスクが上がったため、承認省略つきでは承認できません。修正したコマンドは残しています。内容を確認して「承認して実行」を使ってください',
    'appr.bypass.needsAgent': 'エージェント名の無い要求には承認省略を使えません',
    'appr.bypass.confirm': '{agent} の承認省略を有効にして、このコマンドを承認・実行します。\n\n・有効期間: 8時間（過ぎると自動で無効になります）\n・対象: リスク Medium まで（High は承認キューに入ります。設定のエージェント欄でリスク上限を High にした場合を除く）\n・{agent} が専用のエージェントトークンで MCP を呼び出したときだけ効きます（名乗りや共有トークンでは効きません）\n・設定の承認必須ルール（sudo・本番・書き込み）に当たるコマンドは、引き続き承認が必要です\n・この画面の「承認省略を取り消す」でいつでも取り消せます',
    'appr.bypass.noTokenYet': '{agent} 専用のエージェントトークンはまだありません。MCP設定で発行するまで承認省略は効きません',
    'appr.bypass.ask': 'よろしいですか？',
    'appr.bypass.until': '{time} まで',
    'appr.bypass.inactive': '専用トークンが無いため無効',
    'appr.stillPending': '要求は承認待ちのままです。修正したコマンドは残しています',
    'appr.crNormalized': 'この要求のコマンドには改行コード CR（<U+000D>）が含まれています。編集欄では CR が改行（LF）に変わるため、承認すると別のコマンドとして実行されます（CR の後ろも別のコマンドとして実行されます）。このまま承認しますか？',
    'appr.bypassResult.granted': 'このエージェントの承認省略を許可しました',
    'appr.bypassResult.inactive': 'このエージェントの承認省略を許可しました（エージェント専用トークンを発行するまでは有効になりません）',
    'appr.bypassResult.failed': '承認省略を保存できませんでした',
    'appr.hidden.warning': 'このコマンドには、見えない文字・表示順を入れ替える文字・ASCII以外の記号が含まれています。画面の見た目と実際に実行される内容が違う可能性があります。該当する文字を <U+XXXX> で示しています',
    'appr.hidden.fieldWarning': '要求元・件名・用途・理由のいずれかに見えない文字などが含まれています（<U+XXXX> で表示）',
    'appr.hidden.preview': '実際の文字（見えない文字を表示）',
    'appr.riskReasons': 'リスクの理由',
    'appr.auto.label': '承認後の自動通過',
    'appr.auto.none': '自動通過なし（今回だけ承認）',
    'appr.auto.option': 'この接続先の {risk} 以下の命令を {duration} 自動で通す',
    'appr.auto.highDisabled': 'High のコマンドは自動通過にできません（毎回の承認が必要です）',
    'appr.auto.sessionDisabled': 'AI セッションの行には自動通過を設定できません',
    'appr.auto.transferDisabled': 'ファイル転送の要求には自動通過を設定できません',
    'appr.auto.h8': '8時間',
    'appr.auto.h24': '24時間',
    'appr.auto.h168': '7日間',
    'appr.auto.confirm': '承認して実行し、このあと {duration}、接続先 {conn}（{fp}）で risk {risk} 以下のコマンドを承認なしで自動で通します。\n\n・対象はこの接続先だけです（ユーザー@ホスト:ポートが変わると止まります）\n・High は常に毎回承認が必要です\n・どのエージェントからの要求にも効きます\n・設定の承認必須ルール（sudo・本番・書き込み）に当たるコマンドは、引き続き承認が必要です\n・自動で通したコマンドも履歴（監査記録）に「auto:」付きで残ります\n・この画面の「自動通過中」からいつでもすぐ取り消せます',
    'appr.auto.ask': 'よろしいですか？',
    'appr.auto.okLabel': '承認して自動通過を設定',
    'appr.autoResult.granted': 'この接続先の自動通過を設定しました',
    'appr.autoResult.failed': '自動通過を保存できませんでした（今回の承認・実行は行いました）',
    'appr.autoRiskIncreased': '修正でリスクが上がったため、自動通過つきでは承認できません。修正したコマンドは残しています。内容を確認して「承認して実行」を使ってください',
    'appr.code.auto_high': 'High のコマンドは自動通過にできません。通常の承認を使ってください',
    'appr.code.auto_rule': '設定の承認必須ルールにより、この自動通過は効きません（Medium は「書き込み系は承認必須」、本番タグは「本番は承認必須」）',
    'appr.code.auto_unsupported': 'AI セッションの行・ファイル転送・adb のインストールと送信の要求、シリアルを決めていない adb の接続先には自動通過を設定できません（adb はシリアルを設定してください）',
    'appr.autoList.title': '自動通過中',
    'appr.autoList.subtitle': '承認画面で設定した、接続先ごとの自動通過です。High は対象外です。取り消すとすぐに承認待ちに戻ります',
    'appr.autoList.conn': '接続先',
    'appr.autoList.scope': '範囲',
    'appr.autoList.scopeValue': 'risk {risk} 以下',
    'appr.autoList.until': '期限',
    'appr.autoList.uses': '自動で通した数',
    'appr.autoList.source': '元の要求',
    'appr.autoList.revoke': '取り消す',
    'appr.autoList.revokeAll': 'すべて取り消す',
    'appr.autoList.revokeAllConfirm': '自動通過をすべて取り消します。以後のコマンドはまた 1 件ずつ承認が必要になります。よろしいですか？',
    'appr.autoBadge': '自動通過中（{risk} 以下・{time} まで）',
    'appr.transfer.title': 'ファイル転送（SFTP）',
    'appr.transfer.direction': '方向',
    'appr.transfer.put': 'アップロード（エージェント → 接続先に書き込み）',
    'appr.transfer.get': 'ダウンロード（接続先から読み取り → エージェント）',
    'appr.transfer.path': 'ファイル名（接続先のパス）',
    'appr.transfer.size': 'サイズ',
    'appr.transfer.sizeUnknown': '読み取り後に確定（上限 {max}）',
    'appr.transfer.sizeLimit': '設定の上限',
    'appr.transfer.sha256': 'SHA-256',
    'appr.transfer.overwrite': '既存のファイル',
    'appr.transfer.overwriteYes': '上書きする',
    'appr.transfer.overwriteNo': '上書きしない（あれば失敗）',
    'appr.transfer.readonly': 'ファイル転送の要求は編集できません。内容が違うときは拒否してください',
    'appr.transfer.noBypass': 'ファイル転送には承認省略を使えません',
    'appr.code.transfer_no_bypass': 'ファイル転送の要求からは承認省略を許可できません。「承認して実行」を使ってください',
    'appr.redact.title': '出力の伏せ字（正規表現）',
    'appr.redact.hint': '一致した所は [REDACTED] に置き換えてから保存します（この画面にも伏せ字で表示されます）',
    'appr.expiry.until': '承認期限 {time}（あと {left}）',
    'appr.expiry.soon': '期限間近',
    'appr.expiry.over': '期限切れ',
    'appr.expiry.alert': '承認期限が近い要求が {n} 件あります',
    'appr.expiry.notify': '{id} の承認期限が近づいています（あと {left}・{host}）',
    'appr.expiry.notifyTitle': 'ssh-gete: 承認期限が近づいています',
    'appr.expiry.d': '{n}日',
    'appr.expiry.h': '{n}時間',
    'appr.expiry.m': '{n}分',
    'appr.resubmittedFrom': '出し直し元: {id}',
    'appr.resubmittedAs': '出し直し: {id}',
    'appr.expiredHint': '承認されないまま期限が切れました。エージェントは resubmit_request で同じ内容を出し直せます',
    'appr.title': '件名',
    'appr.purpose': '用途',
    'appr.purposeShort': '用途: ',
  },
  en: {
    'appr.target.title': 'Execution target',
    'appr.target.loading': 'Checking the execution target…',
    'appr.target.error': 'Could not check the execution target. The backend checks it again on approval',
    'appr.target.name': 'Connection',
    'appr.target.resolvedBy': 'Matched by',
    'appr.target.resolvedBy.id': 'Connection ID (recorded with the request)',
    'appr.target.resolvedBy.name': 'Connection name (older request without an ID)',
    'appr.target.requested': 'Target when requested',
    'appr.target.current': 'Target now',
    'appr.target.workDir': 'Working directory',
    'appr.target.env': 'Added PATH / variables',
    'appr.target.noFp': 'Not recorded',
    'appr.target.hostKey': 'Host key fingerprint',
    'appr.target.hostKeyUnknown': 'Not trusted yet (recorded the first time you connect from the GUI)',
    'appr.target.notFound': 'The target is not in the connection list (it may have been deleted). Approving will not run it; it is recorded as failed',
    'appr.target.notExecutable': 'Commands cannot run on a serial connection. Reject this request',
    'appr.target.changed': 'The target changed after the request ({from} → {to}). This request cannot be approved',
    'appr.target.changedAction': 'Reject it and have the agent ask again',
    'appr.blocked.changed': 'Cannot approve: the target changed',
    'appr.blocked.unknown': 'Cannot approve: the target was not recorded',
    'appr.target.unknown': 'This older request has no recorded target, so it cannot be approved. Reject it and have the agent ask again',
    'appr.code.target_unknown': 'Not approved: this older request has no recorded target. Reject it and have the agent ask again',
    'appr.blocked.notExecutable': 'Cannot run on a serial connection',
    'appr.unknownConnection': 'Unknown connection',
    'appr.hiddenPending': '{n} more awaiting approval on other connections',
    'appr.showAll': 'Show all',
    'appr.queueEmptyFiltered': 'Nothing awaiting approval on {name}',
    'appr.historyEmptyFiltered': 'No history for {name}',
    'appr.code.not_pending': 'This request was already handled. The view was refreshed',
    'appr.code.expired': 'This request expired before it was approved',
    'appr.code.risk_increased': 'The edited command has a higher risk than the request',
    'appr.code.bearer_required': 'Approval bypass needs a Bearer token or an agent token (issue one in MCP settings). The request is still pending',
    'appr.code.target_changed': 'Not approved: the target changed after the request. Reject it and have the agent ask again',
    'appr.code.shutting_down': 'Cannot approve while the app is shutting down',
    'appr.code.canceled': 'Not run: the connection was disconnected',
    'appr.code.storage': 'The command ran, but its result could not be saved to the database; the shown result will not survive a restart',
    'appr.code.serial_not_supported': 'Commands cannot be approved or run on a serial connection. Reject this request',
    'appr.riskCanceled': 'Approval canceled. Your edited command is kept',
    'appr.bypassRiskIncreased': 'The edit raised the risk, so it cannot be approved with bypass. Your edit is kept; review it and use “Approve & Execute”',
    'appr.bypass.needsAgent': 'Approval bypass needs a request with an agent name',
    'appr.bypass.confirm': 'Turn on approval bypass for {agent}, and approve and run this command.\n\n- Lasts 8 hours (then turns off by itself)\n- Covers risk up to Medium (High goes to the approval queue unless you raise the max risk to High in the Agents section)\n- Works only when {agent} calls MCP with its own agent token (not a declared name or the shared token)\n- Commands matched by the approval rules in settings (sudo, production, write) still need approval\n- You can revoke it any time with “Revoke approval bypass” on this screen',
    'appr.bypass.noTokenYet': '{agent} has no agent token yet. The bypass does nothing until you issue one in MCP settings',
    'appr.bypass.ask': 'Continue?',
    'appr.bypass.until': 'until {time}',
    'appr.bypass.inactive': 'inactive: no agent token',
    'appr.stillPending': 'The request is still pending; your edited command is kept',
    'appr.crNormalized': 'The requested command contains a carriage return (<U+000D>). The edit box turns it into a line feed, so the command you approve runs differently (the text after the CR runs as a separate command). Approve anyway?',
    'appr.bypassResult.granted': 'Approval bypass was turned on for this agent',
    'appr.bypassResult.inactive': 'Approval bypass was turned on for this agent (it does nothing until you issue an agent token)',
    'appr.bypassResult.failed': 'Approval bypass could not be saved',
    'appr.hidden.warning': 'This command contains invisible characters, characters that reorder the display, or symbols outside ASCII. What you see may not be what runs. Those characters are shown as <U+XXXX>',
    'appr.hidden.fieldWarning': 'The agent name, title, purpose or reason contains invisible or unusual characters (shown as <U+XXXX>)',
    'appr.hidden.preview': 'Actual characters (invisible ones shown)',
    'appr.riskReasons': 'Why this risk',
    'appr.auto.label': 'After approval',
    'appr.auto.none': 'No auto-approval (approve this one only)',
    'appr.auto.option': 'Auto-approve commands up to {risk} on this connection for {duration}',
    'appr.auto.highDisabled': 'High commands cannot be auto-approved (each needs approval)',
    'appr.auto.sessionDisabled': 'Auto-approval is not available for AI session lines',
    'appr.auto.transferDisabled': 'Auto-approval is not available for file transfers',
    'appr.auto.h8': '8 hours',
    'appr.auto.h24': '24 hours',
    'appr.auto.h168': '7 days',
    'appr.auto.confirm': 'Approve and run this command, then for {duration} run commands with risk up to {risk} on {conn} ({fp}) without asking.\n\n- Only this connection (stops if its user@host:port changes)\n- High always needs approval\n- Applies to requests from any agent\n- Commands matched by the approval rules in settings (sudo, production, write) still need approval\n- Auto-approved commands stay in the history (audit record) marked “auto:”\n- Revoke it any time under “Auto-approvals” on this page',
    'appr.auto.ask': 'Continue?',
    'appr.auto.okLabel': 'Approve and auto-approve',
    'appr.autoResult.granted': 'Auto-approval was set for this connection',
    'appr.autoResult.failed': 'The auto-approval could not be saved (this command was approved and run)',
    'appr.autoRiskIncreased': 'The edit raised the risk, so it cannot be approved with auto-approval. Your edit is kept; review it and use “Approve & Execute”',
    'appr.code.auto_high': 'High commands cannot be auto-approved. Approve it normally',
    'appr.code.auto_rule': 'An approval rule in settings would stop this auto-approval (write operations for Medium, production tags)',
    'appr.code.auto_unsupported': 'Auto-approval is not available for AI session lines, file transfers, adb install / push, or an adb connection without a serial (set the device serial)',
    'appr.autoList.title': 'Auto-approvals',
    'appr.autoList.subtitle': 'Per-connection auto-approvals set on the approval screen. High is never included. Revoking takes effect at once',
    'appr.autoList.conn': 'Connection',
    'appr.autoList.scope': 'Scope',
    'appr.autoList.scopeValue': 'risk up to {risk}',
    'appr.autoList.until': 'Until',
    'appr.autoList.uses': 'Auto-approved',
    'appr.autoList.source': 'Approved request',
    'appr.autoList.revoke': 'Revoke',
    'appr.autoList.revokeAll': 'Revoke all',
    'appr.autoList.revokeAllConfirm': 'Revoke every auto-approval? Commands will need approval one by one again.',
    'appr.autoBadge': 'Auto-approving (up to {risk}, until {time})',
    'appr.transfer.title': 'File transfer (SFTP)',
    'appr.transfer.direction': 'Direction',
    'appr.transfer.put': 'Upload (agent → write to the host)',
    'appr.transfer.get': 'Download (read from the host → agent)',
    'appr.transfer.path': 'File name (path on the host)',
    'appr.transfer.size': 'Size',
    'appr.transfer.sizeUnknown': 'Known after reading (limit {max})',
    'appr.transfer.sizeLimit': 'the configured limit',
    'appr.transfer.sha256': 'SHA-256',
    'appr.transfer.overwrite': 'Existing file',
    'appr.transfer.overwriteYes': 'Overwrite',
    'appr.transfer.overwriteNo': 'Do not overwrite (fails if it exists)',
    'appr.transfer.readonly': 'A file transfer cannot be edited. Reject it if it is not what you expect',
    'appr.transfer.noBypass': 'Approval bypass does not apply to file transfers',
    'appr.code.transfer_no_bypass': 'Approval bypass cannot be granted from a file transfer. Use “Approve & Execute”',
    'appr.redact.title': 'Output redaction (regular expressions)',
    'appr.redact.hint': 'Matches are replaced with [REDACTED] before the result is stored (this screen shows them redacted too)',
    'appr.expiry.until': 'Approve by {time} ({left} left)',
    'appr.expiry.soon': 'Expiring soon',
    'appr.expiry.over': 'Expired',
    'appr.expiry.alert': '{n} request(s) will expire soon',
    'appr.expiry.notify': '{id} expires soon ({left} left, {host})',
    'appr.expiry.notifyTitle': 'ssh-gete: approval deadline approaching',
    'appr.expiry.d': '{n}d',
    'appr.expiry.h': '{n}h',
    'appr.expiry.m': '{n}m',
    'appr.resubmittedFrom': 'Resubmitted from {id}',
    'appr.resubmittedAs': 'Resubmitted as {id}',
    'appr.expiredHint': 'Nobody approved this before the deadline. The agent can queue the same request again with resubmit_request',
    'appr.title': 'Title',
    'appr.purpose': 'Purpose',
    'appr.purposeShort': 'Purpose: ',
  },
};

// The ActionResult codes approve can return (approval.go).
export const APPROVAL_CODES = Object.freeze(['not_pending', 'expired', 'risk_increased', 'bearer_required', 'target_changed', 'target_unknown', 'shutting_down', 'serial_not_supported', 'canceled', 'storage', 'auto_high', 'auto_rule', 'auto_unsupported', 'transfer_no_bypass']);

export function createApprovalsState() {
  return {
    // Last GetApprovalTarget result that was applied ({ requestId, ... }).
    target: null,
    // Bumped per lookup; only the newest lookup is applied.
    seq: 0,
  };
}

function approvalsState(state) {
  if (!state.approvals) state.approvals = createApprovalsState();
  return state.approvals;
}

// ------------------------------------------------------------ pure helpers

function text(value) {
  return String(value ?? '').trim();
}

export function formatTimestamp(value) {
  if (!value) return '-';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return String(value);
  const pad = (n) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}

export function requestStatusLabel(status, t) {
  const key = requestStateLabelKey(status);
  const label = t(key);
  return label === key ? String(status ?? '') : label;
}

export function requestStatusClass(status) {
  if (status === 'pending') return 'text-bg-warning';
  if (status === 'running' || status === 'auto_running') return 'text-bg-info';
  if (status === 'succeeded' || status === 'auto_succeeded') return 'text-bg-success';
  if (status === 'failed' || status === 'auto_failed' || status === 'interrupted') return 'text-bg-danger';
  return 'text-bg-secondary';
}

// ------------------------------------------------- approval deadline (u05)

// EXPIRY_SOON_MAX_MS caps the "expiring soon" window: a request is soon once
// a quarter of its approval time (requestedAt -> expiresAt) is left, but at
// most 6 hours before the deadline (1 hour when the start is unknown).
export const EXPIRY_SOON_MAX_MS = 6 * 60 * 60 * 1000;
const EXPIRY_SOON_FALLBACK_MS = 60 * 60 * 1000;

function timeOf(value) {
  const ms = new Date(value ?? '').getTime();
  return Number.isNaN(ms) ? null : ms;
}

// expiryInfo describes a pending request's deadline, or null for any other
// request (or one without expiresAt).
export function expiryInfo(request, now = Date.now()) {
  if (request?.status !== 'pending') return null;
  const expires = timeOf(request.expiresAt);
  if (expires === null) return null;
  const start = timeOf(request.requestedAt);
  const window = start !== null && expires > start
    ? Math.min((expires - start) / 4, EXPIRY_SOON_MAX_MS)
    : EXPIRY_SOON_FALLBACK_MS;
  const remainingMs = expires - now;
  return { expiresAt: request.expiresAt, remainingMs, soon: remainingMs <= window, overdue: remainingMs <= 0 };
}

export function expiringRequests(requests, now = Date.now()) {
  return (requests ?? []).filter((request) => expiryInfo(request, now)?.soon);
}

// formatRemaining is a short "2日 3時間" / "5h 10m" duration (rounded up to
// the minute).
export function formatRemaining(ms, t) {
  const minutes = Math.max(0, Math.ceil(ms / 60000));
  const d = Math.floor(minutes / 1440);
  const h = Math.floor((minutes % 1440) / 60);
  const m = minutes % 60;
  const parts = [];
  if (d) parts.push(t('appr.expiry.d', { n: d }));
  if (h) parts.push(t('appr.expiry.h', { n: h }));
  if (!d && (m || !h)) parts.push(t('appr.expiry.m', { n: m }));
  return parts.join(' ');
}

// newlyExpiring returns the pending requests that entered the "soon" window
// since the last call and records them in notified (a Set of IDs), so each
// one is announced once. IDs no longer pending are dropped from the set.
export function newlyExpiring(requests, notified, now = Date.now()) {
  const pendingIds = new Set();
  const fresh = [];
  for (const request of requests ?? []) {
    if (request.status !== 'pending') continue;
    pendingIds.add(request.id);
    const info = expiryInfo(request, now);
    if (info?.soon && !info.overdue && !notified.has(request.id)) {
      notified.add(request.id);
      fresh.push(request);
    }
  }
  for (const id of [...notified]) {
    if (!pendingIds.has(id)) notified.delete(id);
  }
  return fresh;
}

// expiryNoticeText turns newlyExpiring's result into the toast text (also
// the desktop notification body).
export function expiryNoticeText(requests, t, now = Date.now()) {
  return requests.map((request) => t('appr.expiry.notify', {
    id: request.id,
    host: request.host || '-',
    left: formatRemaining(expiryInfo(request, now)?.remainingMs ?? 0, t),
  })).join(' / ');
}

// expiryLine is the deadline under a pending request (queue row, detail).
export function expiryLine(request, t, now = Date.now()) {
  const info = expiryInfo(request, now);
  if (!info) return null;
  return el('div', { class: `small approval-expiry${info.soon ? ' text-danger fw-bold approval-expiry-soon' : ' text-secondary'}` },
    icon(info.soon ? 'bi-alarm' : 'bi-clock', 'me-1'),
    info.overdue
      ? t('appr.expiry.over')
      : t('appr.expiry.until', { time: formatTimestamp(info.expiresAt), left: formatRemaining(info.remainingMs, t) }),
    info.soon && !info.overdue ? el('span', { class: 'badge text-bg-danger ms-2', text: t('appr.expiry.soon') }) : null);
}

// commandsView turns deriveServerView's result (or nothing) into what the page
// draws. Selection is by request ID, never by list index: polls prepend new
// entries. With a view, a request outside the filter is never selected, so a
// hidden request can never be approved.
export function commandsView(state, view) {
  const requests = state.data?.requests ?? [];
  if (view) {
    const filter = text(view.filter);
    return {
      filter,
      filterName: filter ? connectionName(state, filter) : '',
      queue: view.queue ?? [],
      history: view.history ?? [],
      selectedRequest: view.selectedRequest ?? null,
      hiddenPending: Math.max(0, Number(view.hiddenPending ?? 0)),
      unknownIds: view.unknownIds instanceof Set ? view.unknownIds : new Set(view.unknownIds ?? []),
    };
  }
  const queue = requests.filter((request) => request.status === 'pending');
  return {
    filter: '',
    filterName: '',
    queue,
    history: requests,
    selectedRequest: requests.find((request) => request.id === state.selectedRequestId) ?? queue[0] ?? null,
    hiddenPending: 0,
    unknownIds: new Set(),
  };
}

function connectionName(state, connId) {
  const conn = (state.data?.connections ?? []).find((c) => c.id === connId);
  if (conn?.name) return conn.name;
  const session = (state.data?.sessions ?? []).find((s) => s.connId === connId);
  return session?.connName || connId;
}

export function selectedCommandRequest(state, view) {
  return commandsView(state, view).selectedRequest;
}

export function agentPolicy(state, agentName) {
  const name = text(agentName);
  if (!name) return null;
  return (state.data?.agentPolicies ?? []).find((policy) => policy.agentName === name) ?? null;
}

export function agentBypassEnabled(state, agentName) {
  return Boolean(agentPolicy(state, agentName)?.approvalBypass);
}

export function agentHasToken(state, agentName) {
  const name = text(agentName);
  if (!name) return false;
  if ((state.data?.agentTokens ?? []).some((token) => token.agentName === name)) return true;
  return Boolean(agentPolicy(state, name)?.hasToken);
}

// bypassAvailability mirrors the backend precondition (approval.go): an agent
// name, and the shared Bearer token or the agent's own token. A file transfer
// (u04) never takes a bypass grant.
export function bypassAvailability(state, request) {
  if (request?.transfer) return { allowed: false, reasonKey: 'appr.transfer.noBypass' };
  if (!text(request?.requestedBy)) return { allowed: false, reasonKey: 'appr.bypass.needsAgent' };
  if (state.data?.mcp?.bypassAllowed || agentHasToken(state, request.requestedBy)) return { allowed: true, reasonKey: '' };
  return { allowed: false, reasonKey: 'cmd.bypassNeedsBearer' };
}

// approvalBlock says whether the target lookup forbids approving. fpChanged
// is refused by the backend too (REQ-011: target_changed); a serial target
// cannot run commands at all. A target that was not found stays approvable
// (phase4-ui-integration §3.3: the backend records it as failed).
export function approvalBlock(target) {
  if (!target) return { blocked: false, reasonKey: '' };
  // targetUnknown (N21): an older request without a recorded target; the
  // backend refuses it as target_unknown (fpChanged is also true).
  if (target.targetUnknown) return { blocked: true, reasonKey: 'appr.blocked.unknown' };
  if (target.fpChanged) return { blocked: true, reasonKey: 'appr.blocked.changed' };
  if (target.found && target.executable === false) return { blocked: true, reasonKey: 'appr.blocked.notExecutable' };
  return { blocked: false, reasonKey: '' };
}

export function resolvedByLabel(resolvedBy, t) {
  if (resolvedBy === 'id') return t('appr.target.resolvedBy.id');
  if (resolvedBy === 'name') return t('appr.target.resolvedBy.name');
  return String(resolvedBy || '-');
}

// approvalResultMessage is the toast for an approve / reject result: the
// localized text for a known failure code, otherwise the backend message.
// The localized text keeps what the backend message would have said: that
// the request is still pending, and what happened to the approval bypass
// (with the backend detail when it, or saving the result, failed).
// Any other result (success, exec_failed, not_found, state_storage, ...)
// goes through fallback, the E6 resultMessage (ctx.resultMessage), so English
// mode does not show the backend's Japanese text.
export function approvalResultMessage(result, t, fallback) {
  if (!(result && !result.ok && APPROVAL_CODES.includes(result.code))) {
    const message = String(result?.message ?? '');
    if (typeof fallback !== 'function') return message;
    const base = String(fallback(result) ?? '');
    if (base === message) return message;
    // Localized: the backend's bypass note was part of the replaced text.
    const notes = [];
    const bypass = result?.bypass;
    if (bypass === 'granted' || bypass === 'inactive' || bypass === 'failed') notes.push(t(`appr.bypassResult.${bypass}`));
    const auto = result?.autoApproval;
    if (auto === 'granted' || auto === 'failed') notes.push(t(`appr.autoResult.${auto}`));
    return [base, ...notes].join(' / ');
  }
  const parts = [t(`appr.code.${result.code}`)];
  if (result.pending && result.code !== 'bearer_required') parts.push(t('appr.stillPending'));
  if (result.bypass === 'granted' || result.bypass === 'inactive' || result.bypass === 'failed') {
    parts.push(t(`appr.bypassResult.${result.bypass}`));
  }
  if (result.autoApproval === 'granted' || result.autoApproval === 'failed') {
    parts.push(t(`appr.autoResult.${result.autoApproval}`));
  }
  const message = String(result.message ?? '').trim();
  if ((result.code === 'storage' || result.bypass === 'failed') && message) parts.push(`(${message})`);
  return parts.join(' / ');
}

// ------------------------------------------------- hidden-character marking

// plainDisplayChar is the one rule for what the approval screen draws as is:
// printable ASCII and Japanese text (kana, kanji, CJK punctuation, full- and
// half-width forms). Everything else (control, format and bidi characters,
// combining marks, fillers, other scripts) is drawn as a <U+XXXX> badge, so
// nothing can hide or reorder what the approver reads.
export function plainDisplayChar(cp, { newline = false } = {}) {
  if (cp >= 0x20 && cp <= 0x7e) return true;
  if (newline && cp === 0x0a) return true;
  // Combining marks (U+302A–U+302F, U+3099–U+309A, ...) are badged like the
  // backend's invisibleRune does; U+303F draws as a blank.
  if (cp === 0x303f || /\p{M}/u.test(String.fromCodePoint(cp))) return false;
  return (cp >= 0x3001 && cp <= 0x303e)
    || (cp >= 0x3041 && cp <= 0x3096)
    || (cp >= 0x309b && cp <= 0x30ff)
    || (cp >= 0x31f0 && cp <= 0x31ff)
    || (cp >= 0x3400 && cp <= 0x4dbf)
    || (cp >= 0x4e00 && cp <= 0x9fff)
    || (cp >= 0xf900 && cp <= 0xfaff)
    || (cp >= 0xff01 && cp <= 0xff5e)
    || (cp >= 0xff61 && cp <= 0xff9f);
}

export function codePointLabel(cp) {
  return `<U+${cp.toString(16).toUpperCase().padStart(4, '0')}>`;
}

export function hasHiddenChars(value, options) {
  for (const ch of String(value ?? '')) {
    if (!plainDisplayChar(ch.codePointAt(0), options)) return true;
  }
  return false;
}

// markedText returns DOM nodes for value: plain runs as text nodes, every
// other character as a badge carrying its code point (all via textContent).
export function markedText(value, options) {
  const nodes = [];
  let run = '';
  for (const ch of String(value ?? '')) {
    const cp = ch.codePointAt(0);
    if (plainDisplayChar(cp, options)) {
      run += ch;
      continue;
    }
    if (run) nodes.push(document.createTextNode(run));
    run = '';
    const badge = document.createElement('span');
    badge.className = 'badge text-bg-danger hidden-char';
    badge.textContent = codePointLabel(cp);
    nodes.push(badge);
  }
  if (run) nodes.push(document.createTextNode(run));
  return nodes;
}

// Lists draw only the head of a command: a table cell holding a 100 KB
// heredoc makes WebKit's table layout take seconds on every poll redraw.
// The detail panel still shows the full text.
export const LIST_COMMAND_MAX = 200;

export function markedPreview(value, max = LIST_COMMAND_MAX) {
  const chars = Array.from(String(value ?? ''));
  if (chars.length <= max) return markedText(chars.join(''));
  return [...markedText(chars.slice(0, max).join('')), document.createTextNode('…')];
}

// Isolates the text from the surrounding direction so any bidi character
// that is drawn raw (the editable textarea) cannot reorder its neighbours.
const LTR_STYLE = 'unicode-bidi: plaintext; direction: ltr';

export function riskConfirmText(result, t, lang) {
  // The backend message (JA) carries the "Low → High" detail.
  const head = lang === 'ja' && result?.message ? result.message : t('appr.code.risk_increased');
  return `${head}\n\n${t('cmd.riskConfirm')}`;
}

export function bypassConfirmText(state, request, t) {
  const agent = text(request?.requestedBy);
  const parts = [t('appr.bypass.confirm', { agent })];
  if (!agentHasToken(state, agent)) parts.push(t('appr.bypass.noTokenYet', { agent }));
  parts.push(t('appr.bypass.ask'));
  return parts.join('\n\n');
}

export function autoDurationLabel(hours, t) {
  return AUTO_APPROVAL_HOURS.includes(Number(hours)) ? t(`appr.auto.h${Number(hours)}`) : `${hours}h`;
}

// autoApprovalAvailability says whether the approval screen offers the
// connection auto-approval for request (the backend checks again).
export function autoApprovalAvailability(request) {
  if (request?.sessionId) return { allowed: false, reasonKey: 'appr.auto.sessionDisabled' };
  if (request?.transfer) return { allowed: false, reasonKey: 'appr.auto.transferDisabled' };
  if (request?.risk === 'High' || !['Low', 'Medium'].includes(request?.risk)) return { allowed: false, reasonKey: 'appr.auto.highDisabled' };
  return { allowed: true, reasonKey: '' };
}

// activeAutoApprovals is the list from GetInitialData, active ones only.
export function activeAutoApprovals(state) {
  return (state.data?.connAutoApprovals ?? []).filter((grant) => grant && grant.active !== false);
}

// autoApprovalForRequest is the active grant on the request's connection,
// if any (shown next to the risk so the approver knows).
export function autoApprovalForRequest(state, request) {
  const connId = text(request?.connectionId);
  if (!connId) return null;
  return activeAutoApprovals(state).find((grant) => grant.connectionId === connId) ?? null;
}

export function autoConfirmText(request, target, hours, t) {
  return [
    t('appr.auto.confirm', {
      duration: autoDurationLabel(hours, t),
      conn: target?.name || request?.host || '-',
      fp: target?.currentFp || request?.targetFp || '-',
      risk: request?.risk ?? '',
    }),
    t('appr.auto.ask'),
  ].join('\n\n');
}

// --------------------------------------------------------------- DOM helpers

function el(tag, attrs = {}, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(attrs ?? {})) {
    if (value === undefined || value === null || value === false) continue;
    if (key === 'class') node.className = value;
    else if (key === 'dataset') Object.assign(node.dataset, value);
    else if (key === 'text') node.textContent = String(value);
    else if (key === 'value') node.value = String(value);
    else if (key === 'disabled') node.disabled = true;
    else node.setAttribute(key, value === true ? '' : String(value));
  }
  appendChildren(node, children);
  return node;
}

function appendChildren(node, children) {
  for (const child of children.flat(Infinity)) {
    if (child === null || child === undefined || child === false || child === '') continue;
    node.append(child instanceof Node ? child : document.createTextNode(String(child)));
  }
}

function icon(name, extra = '') {
  return el('i', { class: `bi ${name}${extra ? ` ${extra}` : ''}`, 'aria-hidden': 'true' });
}

// exitedNonzero (u06): the command ran to the end and exited non-zero. That
// is the command's result, not a gate failure, so it is not shown as failed.
export function exitedNonzero(request) {
  return (request?.status === 'failed' || request?.status === 'auto_failed')
    && request?.errorKind === 'exit_nonzero';
}

// requestBadge is the status badge of a request: label and class.
export function requestBadge(request, t) {
  if (exitedNonzero(request)) {
    const key = request.status === 'auto_failed' ? 'state.req.auto_exited' : 'state.req.exited';
    return { label: t(key, { code: request.exitCode ?? '?' }), cls: 'text-bg-secondary' };
  }
  return { label: requestStatusLabel(request?.status, t), cls: requestStatusClass(request?.status) };
}

function statusBadge(request, t) {
  const badge = requestBadge(request, t);
  return el('span', { class: `badge ${badge.cls}`, text: badge.label });
}

function unknownBadge(t) {
  return el('span', { class: 'badge text-bg-secondary unknown-conn me-1', text: t('appr.unknownConnection') });
}

function emptyBlock(message) {
  return el('div', { class: 'p-4 text-center text-secondary', text: message });
}

// ------------------------------------------------------------------ render

// renderCommandsPage draws the commands page into root (#page-root).
export function renderCommandsPage(root, ctx, view) {
  if (!root) return;
  const { state, t } = ctx;
  const model = commandsView(state, view);
  const selected = model.selectedRequest;
  const now = typeof ctx.now === 'function' ? ctx.now() : Date.now();
  // Pin the request whose approval form is drawn: a poll that prepends a new
  // pending request must not move the fallback selection under an edit.
  if (selected?.status === 'pending') state.selectedRequestId = selected.id;
  const selectedId = selected?.id ?? '';

  const queueCard = el('div', { class: 'card card-outline card-warning h-100' },
    el('div', { class: 'card-header' },
      el('div', { class: 'd-flex align-items-center justify-content-between' },
        el('h3', { class: 'card-title fw-bold', text: t('cmd.queueTitle') }),
        el('span', { class: 'badge text-bg-warning approvals-queue-count', text: `${model.queue.length}${t('cmd.queueWaiting')}` }))),
    model.hiddenPending > 0 ? hiddenPendingNotice(model.hiddenPending, t) : null,
    expiringNotice(model.queue, t, now),
    el('div', { class: 'card-body p-0' },
      el('div', { class: 'list-group list-group-flush ssh-list' },
        model.queue.length
          ? model.queue.map((request) => requestRow(request, selectedId, { unknown: model.unknownIds.has(request.id), t, now }))
          : emptyBlock(model.filter ? t('appr.queueEmptyFiltered', { name: model.filterName }) : t('cmd.queueEmpty')))));

  const historyCard = el('div', { class: 'card' },
    el('div', { class: 'card-header' }, el('h3', { class: 'card-title fw-bold', text: t('cmd.historyTitle') })),
    el('div', { class: 'card-body p-0' },
      model.history.length
        ? historyTable(model.history, selectedId, model.unknownIds, t)
        : emptyBlock(model.filter ? t('appr.historyEmptyFiltered', { name: model.filterName }) : t('cmd.historyEmpty'))));

  const autoCard = autoListCard(state, t);
  const page = el('div', { class: 'row g-3' },
    autoCard ? el('div', { class: 'col-12' }, autoCard) : null,
    el('div', { class: 'col-12 col-xl-4' }, queueCard),
    el('div', { class: 'col-12 col-xl-8' }, selected ? commandDetail(selected, ctx) : emptyCommandDetail(t)),
    el('div', { class: 'col-12' }, historyCard));
  root.replaceChildren(page);

  if (selected?.status === 'pending') {
    // The cached lookup (if it is for this request) was drawn above; refresh
    // it in the background. The result patches the panel in place, so it
    // never redraws the page (or a textarea being edited).
    loadApprovalTarget(ctx, selected.id).catch(() => {});
  }
}

function expiringNotice(queue, t, now) {
  const count = expiringRequests(queue, now).length;
  if (!count) return null;
  return el('div', { class: 'alert alert-danger d-flex align-items-center gap-2 m-2 mb-0 py-2 approvals-expiring', role: 'alert' },
    icon('bi-alarm'),
    el('span', { text: t('appr.expiry.alert', { n: count }) }));
}

function hiddenPendingNotice(count, t) {
  return el('div', { class: 'alert alert-info d-flex align-items-center justify-content-between gap-2 m-2 mb-0 py-2 approvals-hidden-pending', role: 'status' },
    el('span', { text: t('appr.hiddenPending', { n: count }) }),
    el('button', { class: 'btn btn-sm btn-outline-primary', type: 'button', dataset: { action: 'srvfilter-show-all' }, text: t('appr.showAll') }));
}

export function requestRow(request, selectedId, { unknown = false, t, now = Date.now() }) {
  const soon = Boolean(expiryInfo(request, now)?.soon);
  return el('button', {
    class: `list-group-item list-group-item-action ${request.id === selectedId ? 'active' : ''}${soon ? ' approval-row-expiring' : ''}`.trim(),
    type: 'button',
    dataset: { selectRequest: request.id },
  },
  el('div', { class: 'd-flex align-items-start justify-content-between gap-2' },
    el('div', {},
      // The title (u07) is the headline when the agent gave one; the long
      // REQ- id stays below it.
      request.title
        ? [el('div', { class: 'fw-bold request-title' }, markedText(request.title)), el('div', { class: 'small text-secondary', text: request.id })]
        : el('div', { class: 'fw-bold', text: request.id }),
      el('small', {},
        unknown ? unknownBadge(t) : null,
        markedText(`${request.host || '-'} / ${request.requestedBy || t('cmd.unknownAgent')} / ${formatTimestamp(request.requestedAt)}`))),
    statusBadge(request, t)),
  el('code', { class: 'd-block mt-2 small text-truncate', dir: 'ltr', style: LTR_STYLE }, markedPreview(request.command)),
  request.status === 'pending' && request.riskReasons?.length
    ? el('small', { class: 'd-block text-truncate request-risk-reason' }, markedText(`risk ${request.risk ?? ''}: ${request.riskReasons[0]}`))
    : null,
  expiryLine(request, t, now));
}

export function historyTable(requests, selectedId, unknownIds, t) {
  const head = el('thead', {}, el('tr', {},
    el('th', { text: t('hist.time') }),
    el('th', { text: t('hist.agent') }),
    el('th', { text: t('hist.status') }),
    el('th', { text: t('hist.command') }),
    el('th', { text: t('hist.reason') }),
    el('th', { class: 'text-end', text: t('hist.action') })));
  const body = el('tbody', {}, requests.map((request) => el('tr', {
    class: request.id === selectedId ? 'table-active' : '',
    dataset: { selectRequest: request.id },
    style: 'cursor:pointer',
  },
  el('td', { class: 'text-nowrap', text: formatTimestamp(request.requestedAt) }),
  el('td', {},
    unknownIds?.has(request.id) ? unknownBadge(t) : null,
    markedText(request.host || '-'),
    el('br'),
    el('small', { class: 'text-secondary' }, markedText(request.requestedBy || t('cmd.unknownAgent')))),
  el('td', {}, statusBadge(request, t)),
  el('td', {},
    request.title ? el('div', { class: 'fw-bold small request-title' }, markedText(request.title)) : null,
    el('code', { dir: 'ltr', style: LTR_STYLE }, markedPreview(request.executedCommand || request.command))),
  el('td', {},
    request.purpose ? el('div', { class: 'small request-purpose' }, t('appr.purposeShort'), markedText(request.purpose, { newline: true })) : null,
    request.purpose && !request.reason ? null : markedText(request.reason || '-', { newline: true })),
  el('td', { class: 'text-end' },
    el('button', {
      class: 'btn btn-outline-danger btn-sm',
      type: 'button',
      dataset: { action: 'delete-command-request', commandRequestId: request.id },
      title: t('cmd.deleteHistory'),
      'aria-label': t('cmd.deleteHistory'),
    }, icon('bi-trash'))))));
  return el('div', { class: 'table-responsive' }, el('table', { class: 'table table-hover align-middle mb-0' }, head, body));
}

function metaLine(selected, t) {
  let tail = '';
  if (selected.decidedAt) tail += ` · ${t('cmd.decided')} ${formatTimestamp(selected.decidedAt)} (${selected.decidedBy ?? ''})`;
  if (selected.exitCode !== null && selected.exitCode !== undefined) tail += ` · ${t('cmd.exitCode')} ${selected.exitCode}`;
  const high = selected.risk === 'High';
  return el('div', { class: 'small text-secondary mb-3' },
    markedText(`${selected.host || '-'} · ${formatTimestamp(selected.requestedAt)} · `),
    el('span', { class: high ? 'text-danger fw-bold approval-risk-high' : '', text: `risk ${selected.risk ?? ''}` }),
    markedText(tail));
}

// riskReasonsBlock lists why the request got its risk (u03). The reasons
// quote command names, so they go in as text only.
export function riskReasonsBlock(selected, t) {
  const reasons = Array.isArray(selected?.riskReasons) ? selected.riskReasons : [];
  if (!reasons.length) return null;
  return el('div', { class: 'mb-3 approval-risk-reasons' },
    el('div', { class: 'small fw-bold', text: t('appr.riskReasons') }),
    el('ul', { class: 'small mb-0' }, reasons.map((reason) => el('li', {}, markedText(reason)))));
}

function autoBadge(state, selected, t) {
  const grant = autoApprovalForRequest(state, selected);
  if (!grant) return null;
  return el('div', { class: 'small text-info-emphasis mb-2 approval-auto-active', text: t('appr.autoBadge', { risk: grant.maxRisk, time: formatTimestamp(grant.expiresAt) }) });
}

// autoSelect is the "after approval" choice of the approval form.
function autoSelect(selected, t) {
  const availability = autoApprovalAvailability(selected);
  const options = [el('option', { value: '', text: t('appr.auto.none') })];
  if (availability.allowed) {
    for (const hours of AUTO_APPROVAL_HOURS) {
      options.push(el('option', { value: String(hours), text: t('appr.auto.option', { risk: selected.risk, duration: autoDurationLabel(hours, t) }) }));
    }
  }
  return el('select', {
    class: 'form-select form-select-sm w-auto approval-auto-hours',
    id: 'approval-auto-hours',
    'aria-label': t('appr.auto.label'),
    title: availability.allowed ? t('appr.auto.label') : t(availability.reasonKey),
    dataset: { requestId: selected.id },
    disabled: !availability.allowed,
  }, options);
}

// autoListCard is the list of active auto-approvals with revoke buttons.
export function autoListCard(state, t) {
  const grants = activeAutoApprovals(state);
  if (!grants.length) return null;
  const head = el('thead', {}, el('tr', {},
    el('th', { text: t('appr.autoList.conn') }),
    el('th', { text: t('appr.autoList.scope') }),
    el('th', { text: t('appr.autoList.until') }),
    el('th', { text: t('appr.autoList.uses') }),
    el('th', { text: t('appr.autoList.source') }),
    el('th', { class: 'text-end', text: '' })));
  const body = el('tbody', {}, grants.map((grant) => el('tr', { dataset: { autoApprovalRow: grant.id } },
    el('td', {}, markedText(grant.connName || '-'), el('br'), el('small', { class: 'text-secondary' }, markedText(grant.targetFp || ''))),
    el('td', { text: t('appr.autoList.scopeValue', { risk: grant.maxRisk }) }),
    el('td', { class: 'text-nowrap', text: `${formatTimestamp(grant.expiresAt)} (${autoDurationLabel(grant.hours, t)})` }),
    el('td', { text: String(grant.useCount ?? 0) }),
    el('td', {}, el('small', {}, markedText(`${grant.sourceRequestId || '-'} / ${grant.requestedBy || '-'}`))),
    el('td', { class: 'text-end' },
      el('button', {
        class: 'btn btn-outline-danger btn-sm',
        type: 'button',
        dataset: { action: 'revoke-auto-approval', autoApprovalId: grant.id },
        text: t('appr.autoList.revoke'),
      })))));
  return el('div', { class: 'card card-outline card-info approvals-auto-list' },
    el('div', { class: 'card-header' },
      el('div', { class: 'd-flex align-items-center justify-content-between gap-2' },
        el('div', {},
          el('h3', { class: 'card-title fw-bold mb-1', text: t('appr.autoList.title') }),
          el('div', { class: 'text-secondary small', text: t('appr.autoList.subtitle') })),
        el('button', { class: 'btn btn-outline-danger btn-sm', type: 'button', dataset: { action: 'revoke-all-auto-approvals' }, text: t('appr.autoList.revokeAll') }))),
    el('div', { class: 'card-body p-0' },
      el('div', { class: 'table-responsive' }, el('table', { class: 'table align-middle mb-0' }, head, body))));
}

function agentLine(selected, ctx) {
  const { state, t } = ctx;
  const policy = agentPolicy(state, selected.requestedBy);
  const bypassing = Boolean(policy?.approvalBypass);
  const notes = [];
  if (bypassing && policy.expiresAt) notes.push(t('appr.bypass.until', { time: formatTimestamp(policy.expiresAt) }));
  if (bypassing && policy.active === false && !agentHasToken(state, selected.requestedBy)) notes.push(t('appr.bypass.inactive'));
  return el('div', { class: 'command-agent mb-3' },
    el('span', { text: t('cmd.agent') }),
    ' ',
    el('strong', {}, markedText(selected.requestedBy || t('cmd.unknownAgent'))),
    bypassing ? [
      ' ',
      el('em', { text: notes.length ? `${t('cmd.bypassing')} (${notes.join(', ')})` : t('cmd.bypassing') }),
      ' ',
      el('button', {
        class: 'btn btn-link btn-sm p-0 ms-2',
        type: 'button',
        dataset: { action: 'revoke-bypass', agentName: selected.requestedBy },
        text: t('cmd.revokeBypass'),
      }),
    ] : null);
}

// aiLineContextSlot is the box with the AI session context of a line
// (phase7 §3.7); main.js fills it through ctx.mountAILineContext.
function aiLineContextSlot(selected, ctx) {
  const slot = el('div', { class: 'ai-line-context-slot', dataset: { requestId: selected.id } });
  ctx.mountAILineContext?.(slot, selected.id);
  return slot;
}

// formatBytes is a size for people: bytes below 1 KiB, else KiB / MiB with
// the exact byte count.
export function formatBytes(value) {
  const n = Number(value);
  if (!Number.isFinite(n) || n < 0) return '-';
  if (n < 1024) return `${n} B`;
  const unit = n < 1024 * 1024 ? ['KiB', 1024] : ['MiB', 1024 * 1024];
  return `${(n / unit[1]).toFixed(1)} ${unit[0]} (${n} B)`;
}

// transferPanel shows a put_file / get_file request (u04): direction, file
// name, size, SHA-256 and the overwrite flag. The path goes in as marked
// text, like the command.
export function transferPanel(selected, t, maxTransferKB) {
  const transfer = selected?.transfer;
  if (!transfer) return null;
  const put = transfer.direction === 'put';
  const row = (label, ...value) => [el('dt', { class: 'col-sm-4', text: label }), el('dd', { class: 'col-sm-8 mb-1' }, ...value)];
  const max = Number(transfer.maxBytes) > 0
    ? formatBytes(transfer.maxBytes)
    : (Number(maxTransferKB) > 0 ? formatBytes(Number(maxTransferKB) * 1024) : t('appr.transfer.sizeLimit'));
  const size = put || selected.status !== 'pending'
    ? formatBytes(transfer.size)
    : t('appr.transfer.sizeUnknown', { max });
  return el('div', { class: 'approval-transfer alert alert-info mb-3', dataset: { direction: transfer.direction } },
    el('h5', { class: 'fw-bold', text: t('appr.transfer.title') }),
    el('dl', { class: 'row small mb-0' },
      row(t('appr.transfer.direction'), el('strong', { class: 'approval-transfer-direction', text: t(put ? 'appr.transfer.put' : 'appr.transfer.get') })),
      row(t('appr.transfer.path'), el('code', { class: 'approval-transfer-path', dir: 'ltr', style: LTR_STYLE }, markedText(transfer.path ?? ''))),
      row(t('appr.transfer.size'), el('span', { class: 'approval-transfer-size', text: size })),
      transfer.sha256 ? row(t('appr.transfer.sha256'), el('code', { class: 'approval-transfer-sha256 text-break', text: transfer.sha256 })) : null,
      put ? row(t('appr.transfer.overwrite'), el('span', {
        class: `approval-transfer-overwrite${transfer.overwrite ? ' text-danger fw-bold' : ''}`,
        text: t(transfer.overwrite ? 'appr.transfer.overwriteYes' : 'appr.transfer.overwriteNo'),
      })) : null));
}

// redactPanel lists execute_command's redact patterns (u04).
export function redactPanel(selected, t) {
  const patterns = Array.isArray(selected?.redact) ? selected.redact : [];
  if (!patterns.length) return null;
  return el('div', { class: 'approval-redact mb-3' },
    el('h5', { class: 'fw-bold', text: t('appr.redact.title') }),
    el('ul', { class: 'small mb-1' }, patterns.map((p) => el('li', {}, el('code', { dir: 'ltr', style: LTR_STYLE }, markedText(p))))),
    el('div', { class: 'form-text', text: t('appr.redact.hint') }));
}

// resubmitLinks shows where a resubmitted request came from, and for an
// expired one, the request it was resubmitted as (u05).
export function resubmitLinks(selected, state, t) {
  const lines = [];
  if (selected.resubmittedFrom) {
    lines.push(el('div', { class: 'small text-secondary approval-resubmitted-from' },
      icon('bi-arrow-repeat', 'me-1'), t('appr.resubmittedFrom', { id: selected.resubmittedFrom })));
  }
  const next = (state.data?.requests ?? []).filter((request) => request.resubmittedFrom === selected.id);
  for (const request of next) {
    lines.push(el('div', { class: 'small approval-resubmitted-as' },
      icon('bi-arrow-return-right', 'me-1'),
      el('button', { class: 'btn btn-link btn-sm p-0 align-baseline', type: 'button', dataset: { selectRequest: request.id }, text: t('appr.resubmittedAs', { id: request.id }) })));
  }
  if (selected.status === 'expired' && !next.length) {
    lines.push(el('div', { class: 'small text-secondary approval-expired-hint', text: t('appr.expiredHint') }));
  }
  return lines.length ? el('div', { class: 'mb-3' }, lines) : null;
}

function terminalPanel(title, content, error = false) {
  return el('div', { class: 'col-12 col-lg-6' },
    el('div', { class: `terminal-panel${error ? ' terminal-error' : ''}` },
      el('div', { class: 'terminal-title', text: title }),
      el('pre', { text: content })));
}

export function commandDetail(selected, ctx) {
  const { state, t } = ctx;
  const pending = selected.status === 'pending';
  const executed = selected.executedCommand || '';
  const edited = executed && executed !== selected.command;
  const hiddenCommand = hasHiddenChars(selected.command) || hasHiddenChars(executed);

  const commandBlock = pending
    ? [
      el('textarea', {
        class: 'form-control font-monospace',
        id: 'approval-command',
        dataset: { requestId: selected.id },
        // A line of an AI session cannot be edited (phase7 §3.6, §8.2), nor
        // can a file transfer (u04).
        readonly: selected.sessionId || selected.transfer ? true : undefined,
        rows: 3,
        spellcheck: 'false',
        autocapitalize: 'none',
        autocorrect: 'off',
        dir: 'ltr',
        style: LTR_STYLE,
        value: selected.command ?? '',
      }),
      el('div', { class: 'form-text', text: selected.transfer ? t('appr.transfer.readonly') : (selected.sessionId ? t('approval.aiReadonly') : t('cmd.editHint')) }),
      hiddenCommand ? el('div', { class: 'mt-2 approval-hidden-preview' },
        el('div', { class: 'small fw-bold', text: t('appr.hidden.preview') }),
        el('pre', { class: 'command-block mb-0' }, el('code', { dir: 'ltr', style: LTR_STYLE }, markedText(selected.command ?? '')))) : null,
    ]
    : [
      el('pre', { class: 'command-block' }, el('code', { dir: 'ltr', style: LTR_STYLE }, markedText(executed || selected.command || ''))),
      edited ? el('div', { class: 'small text-warning-emphasis mt-1' }, `${t('cmd.edited')}: `, el('code', { dir: 'ltr', style: LTR_STYLE }, markedText(selected.command ?? ''))) : null,
    ];
  const hiddenFields = hasHiddenChars(selected.requestedBy) || hasHiddenChars(selected.reason, { newline: true })
    || hasHiddenChars(selected.title) || hasHiddenChars(selected.purpose, { newline: true });
  const warnings = [
    hiddenCommand ? el('div', { class: 'alert alert-danger py-2 approval-hidden-warning', role: 'alert', text: t('appr.hidden.warning') }) : null,
    hiddenFields ? el('div', { class: 'alert alert-warning py-2 approval-hidden-field-warning', role: 'alert', text: t('appr.hidden.fieldWarning') }) : null,
  ];

  const body = el('div', { class: 'card-body' },
    warnings,
    selected.title ? el('h4', { class: 'fw-bold mb-2 approval-title' }, markedText(selected.title)) : null,
    agentLine(selected, ctx),
    metaLine(selected, t),
    pending ? autoBadge(state, selected, t) : null,
    riskReasonsBlock(selected, t),
    transferPanel(selected, t, state.data?.mcp?.maxTransferKB),
    expiryLine(selected, t, typeof ctx.now === 'function' ? ctx.now() : Date.now()),
    resubmitLinks(selected, state, t),
    pending ? targetPanel(selected.id, cachedTarget(state, selected.id), t) : null,
    selected.sessionId ? aiLineContextSlot(selected, ctx) : null,
    redactPanel(selected, t),
    el('div', { class: 'mb-3' },
      el('div', { class: 'd-flex justify-content-between align-items-center mb-2' },
        el('h5', { class: 'fw-bold mb-0', text: t('cmd.plannedCommand') }),
        el('button', { class: 'btn btn-outline-secondary btn-sm', type: 'button', dataset: { action: 'copy-command' }, text: t('common.copy') })),
      commandBlock),
    selected.purpose ? el('div', { class: 'mb-3 approval-purpose' },
      el('h5', { class: 'fw-bold', text: t('appr.purpose') }),
      el('div', { class: 'reason-box' }, markedText(selected.purpose, { newline: true }))) : null,
    el('div', { class: 'mb-3' },
      el('h5', { class: 'fw-bold', text: t('cmd.reason') }),
      el('div', { class: 'reason-box', dir: 'ltr', style: LTR_STYLE }, markedText(selected.reason || t('cmd.reasonEmpty'), { newline: true }))),
    el('div', { class: 'row g-3' },
      terminalPanel('stdout', selected.stdout || (pending ? t('cmd.stdoutPlaceholder') : t('cmd.stdoutEmpty'))),
      terminalPanel('stderr', selected.stderr || t('cmd.stderrPlaceholder'), true)));

  const footer = el('div', { class: 'card-footer d-flex gap-2' },
    el('button', {
      class: 'btn btn-outline-danger',
      type: 'button',
      dataset: { action: 'delete-command-request', commandRequestId: selected.id },
    }, icon('bi-trash', 'me-1'), t('cmd.deleteHistory')));
  if (pending) {
    footer.append(
      el('button', { class: 'btn btn-danger', type: 'button', dataset: { action: 'reject-command' }, text: t('cmd.reject') }),
      el('span', { class: 'approve-bypass-wrap' },
        el('button', { class: 'btn btn-outline-primary', type: 'button', dataset: { action: 'approve-bypass-agent' }, text: t('cmd.approveBypass') })),
      el('span', { class: 'ms-auto d-flex align-items-center' }, autoSelect(selected, t)),
      el('button', { class: 'btn btn-primary', type: 'button', dataset: { action: 'approve-command' }, text: t('cmd.approve') }));
  }

  const card = el('div', { class: `card card-outline ${pending ? 'card-warning' : 'card-secondary'} h-100` },
    el('div', { class: 'card-header' },
      el('div', { class: 'd-flex align-items-start justify-content-between gap-3' },
        el('div', {},
          el('h3', { class: 'card-title fw-bold mb-1', text: pending ? t('cmd.approveTitle') : t('cmd.detailTitle') }),
          el('div', { class: 'text-secondary small', text: pending ? t('cmd.approveSubtitle') : t('cmd.detailSubtitle') })),
        statusBadge(selected, t))),
    body,
    footer);
  if (pending) applyApproveButtons(card, state, selected, cachedTarget(state, selected.id), t);
  return card;
}

export function emptyCommandDetail(t) {
  return el('div', { class: 'card h-100' },
    el('div', { class: 'card-body empty-state' },
      icon('bi-terminal', 'fs-1 text-secondary'),
      el('h4', { text: t('cmd.emptyTitle') }),
      el('p', { text: t('cmd.emptyDesc') })));
}

function cachedTarget(state, requestId) {
  const target = approvalsState(state).target;
  return target && target.requestId === requestId ? target : null;
}

// targetPanel is the phase 3 "where will this run" block. `target` is null
// while the first lookup for this request is in flight.
export function targetPanel(requestId, target, t) {
  const panel = el('div', { class: 'approval-target mb-3', id: 'approval-target', dataset: { requestId } });
  fillTargetPanel(panel, target, t);
  return panel;
}

// envRows shows the connection's workDir / PATH / variable names (u10) the
// command runs with; the approver sees them next to the target.
function envRows(target, row, t) {
  const rows = [];
  if (target.workDir) rows.push(...row(t('appr.target.workDir'), el('code', { class: 'approval-workdir', text: target.workDir })));
  const env = [...(target.pathPrepend ?? []).map((p) => `PATH+=${p}`), ...(target.envNames ?? [])];
  if (env.length) rows.push(...row(t('appr.target.env'), el('code', { class: 'approval-env', text: env.join(', ') })));
  return rows;
}

function fillTargetPanel(panel, target, t) {
  const children = [el('h5', { class: 'fw-bold', text: t('appr.target.title') })];
  if (!target) {
    children.push(el('div', { class: 'small text-secondary approval-target-loading', text: t('appr.target.loading') }));
  } else if (target.lookupError) {
    children.push(el('div', { class: 'alert alert-warning py-2 mb-0 approval-target-error', role: 'alert', text: t('appr.target.error') }));
  } else if (!target.found) {
    children.push(el('div', { class: 'alert alert-warning py-2 mb-0 approval-target-missing', role: 'alert', text: t('appr.target.notFound') }));
  } else {
    if (target.targetUnknown) {
      children.push(el('div', { class: 'alert alert-danger py-2 approval-target-unknown', role: 'alert', text: t('appr.target.unknown') }));
    } else if (target.fpChanged) {
      children.push(el('div', { class: 'alert alert-danger py-2 approval-target-changed', role: 'alert' },
        el('div', { class: 'fw-bold', text: t('appr.target.changed', { from: target.requestedFp || '-', to: target.currentFp || '-' }) }),
        el('div', { text: t('appr.target.changedAction') })));
    } else if (target.executable === false) {
      children.push(el('div', { class: 'alert alert-warning py-2 approval-target-serial', role: 'alert', text: t('appr.target.notExecutable') }));
    }
    const row = (label, ...value) => [el('dt', { class: 'col-sm-4', text: label }), el('dd', { class: 'col-sm-8 mb-1' }, ...value)];
    const fp = (value, cls) => (value ? el('code', { class: cls, text: value }) : el('span', { class: `text-secondary ${cls}`, text: t('appr.target.noFp') }));
    const keys = target.hostKey?.keys ?? [];
    // Serial and adb targets have no SSH host key (phase8-adb.md §9).
    const hostKey = target.executable === false || target.type === 'ADB'
      ? null
      : row(t('appr.target.hostKey'), keys.length
        ? keys.map((key) => el('div', { class: 'approval-hostkey' }, el('span', { class: 'text-secondary me-1', text: key.type ?? '' }), el('code', { text: key.fingerprint ?? '' })))
        : el('span', { class: 'text-secondary approval-hostkey-unknown', text: t('appr.target.hostKeyUnknown') }));
    children.push(el('dl', { class: 'row small mb-0' },
      row(t('appr.target.name'), `${target.name || '-'}${target.type ? ` (${target.type})` : ''}`),
      row(t('appr.target.resolvedBy'), resolvedByLabel(target.resolvedBy, t)),
      row(t('appr.target.requested'), fp(target.requestedFp, 'approval-fp-requested')),
      row(t('appr.target.current'), fp(target.currentFp, `approval-fp-current${target.fpChanged ? ' text-danger fw-bold' : ''}`)),
      ...envRows(target, row, t),
      hostKey));
  }
  panel.replaceChildren(...children);
}

// applyApproveButtons sets the approve / bypass buttons inside scope from the
// target lookup and the bypass precondition.
function applyApproveButtons(scope, state, request, target, t) {
  const block = approvalBlock(target);
  const approve = scope.querySelector('[data-action="approve-command"]');
  if (approve) {
    approve.disabled = block.blocked;
    if (block.blocked) approve.title = t(block.reasonKey);
    else approve.removeAttribute('title');
  }
  const bypass = scope.querySelector('[data-action="approve-bypass-agent"]');
  if (bypass) {
    const availability = bypassAvailability(state, request);
    const reasonKey = block.blocked ? block.reasonKey : availability.reasonKey;
    bypass.disabled = block.blocked || !availability.allowed;
    // A disabled button gets no hover events; the title goes on the wrapper.
    const wrap = bypass.closest('.approve-bypass-wrap') ?? bypass;
    if (reasonKey) wrap.title = t(reasonKey);
    else wrap.removeAttribute('title');
  }
}

// loadApprovalTarget asks the backend where the request would run now. The
// newest lookup is stored and patched into the on-screen panel; the result is
// returned either way (the approve handler uses its own fresh lookup).
export async function loadApprovalTarget(ctx, requestId) {
  const { state } = ctx;
  const own = approvalsState(state);
  const seq = ++own.seq;
  let target;
  try {
    target = { ...(await GetApprovalTarget(requestId)), requestId };
  } catch {
    target = { requestId, found: false, lookupError: true };
  }
  if (seq !== own.seq) return target;
  own.target = target;
  patchTargetPanel(ctx, target);
  return target;
}

function patchTargetPanel(ctx, target) {
  const { state, t } = ctx;
  const panel = document.getElementById('approval-target');
  if (!panel || panel.dataset.requestId !== target.requestId) return;
  fillTargetPanel(panel, target, t);
  const request = (state.data?.requests ?? []).find((r) => r.id === target.requestId);
  const card = panel.closest('.card') ?? document;
  if (request) applyApproveButtons(card, state, request, target, t);
}

// ---------------------------------------------------------------- handlers

// approvalFormTarget is the pending request the on-screen approval form
// belongs to, or null when the form is gone, was drawn for another request
// than the selection, or the request is no longer pending (audit #22/#40).
export function approvalFormTarget(state, view) {
  const formId = document.querySelector('#approval-command')?.dataset.requestId ?? '';
  const selected = selectedCommandRequest(state, view);
  if (!formId || !selected || selected.id !== formId || selected.status !== 'pending') return null;
  return selected;
}

function refuseStaleApproval(ctx) {
  ctx.state.dirty.approval = false;
  ctx.toast(ctx.t('cmd.staleSelection'));
  ctx.renderPage();
}

// Leaves the edited command in place: the user can fix it and retry.
function keepEdit(ctx, button) {
  ctx.state.dirty.approval = true;
  if (button) button.disabled = false;
}

async function finishApproval(ctx, request, result) {
  const { state, t } = ctx;
  if (result?.code === 'target_changed' || result?.code === 'target_unknown') await loadApprovalTarget(ctx, request.id);
  // Keep the request selected so its stdout/stderr (or new state) shows.
  state.selectedRequestId = request.id ?? '';
  ctx.toast(approvalResultMessage(result, t, ctx.resultMessage));
  await ctx.refresh({ silent: true });
}

// approvalCommandToSend is the command an approval sends. A textarea's value
// turns CR and CRLF into LF, so a form whose text still equals the requested
// command (as the textarea shows it) sends the requested command itself:
// "echo hi\rrm -rf ~" must not become two commands (final audit #7). An
// edit is sent as typed.
export function approvalCommandToSend(original, textareaValue) {
  const requested = String(original ?? '');
  if (textareaValue == null) return requested;
  const value = String(textareaValue);
  if (value === requested.replace(/\r\n?/g, '\n')) return requested;
  return value;
}

// approvalAutoHours is the auto-approval chosen in the on-screen form for
// requestId (0 = none).
export function approvalAutoHours(requestId) {
  const select = document.querySelector('#approval-auto-hours');
  if (!select || select.disabled || (select.dataset.requestId ?? '') !== requestId) return 0;
  const hours = Number(select.value || 0);
  return AUTO_APPROVAL_HOURS.includes(hours) ? hours : 0;
}

async function approve(ctx, view, button, { bypass }) {
  const { state, t } = ctx;
  const selected = selectedCommandRequest(state, view);
  if (!selected) return;
  if (approvalFormTarget(state, view) !== selected) {
    refuseStaleApproval(ctx);
    return;
  }
  const id = selected.id ?? '';
  // The bypass button never sets an auto-approval.
  const autoHours = bypass ? 0 : approvalAutoHours(id);
  const command = approvalCommandToSend(selected.command, document.querySelector('#approval-command')?.value);
  if (command !== String(selected.command ?? '') && /\r/.test(String(selected.command ?? ''))
    && !(await askConfirm(t('appr.crNormalized'), { lang: ctx.lang?.() }))) {
    return;
  }
  if (button) button.disabled = true;

  // Look the target up again right before approving; the backend refuses a
  // changed target anyway (target_changed), this just says so up front.
  const target = await loadApprovalTarget(ctx, id);
  // A poll may have redrawn the page meanwhile; the form must still be this
  // request's.
  if (approvalFormTarget(state, view)?.id !== id) {
    refuseStaleApproval(ctx);
    return;
  }
  const block = approvalBlock(target);
  if (block.blocked) {
    const toastKey = {
      'appr.blocked.changed': 'appr.code.target_changed',
      'appr.blocked.unknown': 'appr.code.target_unknown',
    }[block.reasonKey] ?? 'appr.target.notExecutable';
    ctx.toast(t(toastKey));
    return;
  }
  if (bypass) {
    const availability = bypassAvailability(state, selected);
    if (!availability.allowed) {
      ctx.toast(t(availability.reasonKey));
      if (button) button.disabled = false;
      return;
    }
    if (!(await askConfirm(bypassConfirmText(state, selected, t), { title: t('cmd.approveBypass'), okLabel: t('cmd.approveBypass'), lang: ctx.lang?.() }))) {
      if (button) button.disabled = false;
      return;
    }
  }
  if (autoHours && !(await askConfirm(autoConfirmText(selected, target, autoHours, t), { title: t('appr.auto.label'), okLabel: t('appr.auto.okLabel'), lang: ctx.lang?.() }))) {
    if (button) button.disabled = false;
    return;
  }

  state.dirty.approval = false;
  ctx.bumpGen();
  let result;
  if (bypass) result = await ApproveCommandAndBypassAgent(id, command);
  else if (autoHours) result = await callAuto('ApproveCommandWithAutoApproval', id, command, autoHours);
  else result = await ApproveCommand(id, command);
  if (!result?.ok && result?.code === 'risk_increased') {
    if (bypass || autoHours) {
      // There is no "confirmed + bypass / auto-approval" path: approve
      // normally instead.
      keepEdit(ctx, button);
      ctx.toast(t(bypass ? 'appr.bypassRiskIncreased' : 'appr.autoRiskIncreased'));
      return;
    }
    if (!(await askConfirm(riskConfirmText(result, t, ctx.lang?.()), { lang: ctx.lang?.() }))) {
      keepEdit(ctx, button);
      ctx.toast(t('appr.riskCanceled'));
      return;
    }
    ctx.bumpGen();
    result = await ApproveCommandConfirmed(id, command);
  }
  if (!result?.ok && (result?.code === 'bearer_required' || result?.pending)) {
    // Nothing changed on the backend (bearer_required, or a disconnect or
    // shutdown before the request left pending): keep the edited command
    // rather than redrawing the agent's original over it.
    keepEdit(ctx, button);
    ctx.toast(approvalResultMessage(result, t, ctx.resultMessage));
    return;
  }
  await finishApproval(ctx, selected, result);
}

async function reject(ctx, view) {
  const { state, t } = ctx;
  const selected = selectedCommandRequest(state, view);
  if (!selected) return;
  if (approvalFormTarget(state, view) !== selected) {
    refuseStaleApproval(ctx);
    return;
  }
  state.dirty.approval = false;
  ctx.bumpGen();
  const result = await RejectCommand(selected.id ?? '');
  ctx.toast(approvalResultMessage(result, t, ctx.resultMessage));
  await ctx.refresh({ silent: true });
}

async function copyCommand(ctx, view) {
  const value = String(selectedCommandRequest(ctx.state, view)?.command ?? '');
  if (!value) return;
  if (ctx.copyText) {
    await ctx.copyText(value);
    return;
  }
  try {
    await navigator.clipboard.writeText(value);
    ctx.toast(ctx.t('common.copied'));
  } catch {
    // Clipboard unavailable; ctx.copyText has the textarea fallback.
  }
}

// handleApprovalsClick handles the commands page's own actions. It returns
// true when it handled the event. delete-command-request (the modal) and
// srvfilter-show-all stay with main.js.
export async function handleApprovalsClick(event, ctx, view) {
  const actionElement = event.target.closest?.('[data-action]');
  const action = actionElement?.dataset.action;
  if (action === 'approve-command') {
    await approve(ctx, view, actionElement, { bypass: false });
    return true;
  }
  if (action === 'approve-bypass-agent') {
    await approve(ctx, view, actionElement, { bypass: true });
    return true;
  }
  if (action === 'reject-command') {
    await reject(ctx, view);
    return true;
  }
  if (action === 'revoke-bypass') {
    ctx.bumpGen();
    const result = await RevokeAgentApprovalBypass(actionElement.dataset.agentName ?? '');
    ctx.toast(ctx.resultMessage ? ctx.resultMessage(result) : (result?.message ?? ''));
    await ctx.refresh({ silent: true });
    return true;
  }
  if (action === 'revoke-auto-approval') {
    ctx.bumpGen();
    const result = await callAuto('RevokeConnAutoApproval', actionElement.dataset.autoApprovalId ?? '');
    ctx.toast(ctx.resultMessage ? ctx.resultMessage(result) : (result?.message ?? ''));
    await ctx.refresh({ silent: true });
    return true;
  }
  if (action === 'revoke-all-auto-approvals') {
    if (!(await askConfirm(ctx.t('appr.autoList.revokeAllConfirm'), { lang: ctx.lang?.() }))) return true;
    ctx.bumpGen();
    const result = await callAuto('RevokeAllConnAutoApprovals');
    ctx.toast(ctx.resultMessage ? ctx.resultMessage(result) : (result?.message ?? ''));
    await ctx.refresh({ silent: true });
    return true;
  }
  if (action === 'copy-command') {
    await copyCommand(ctx, view);
    return true;
  }
  if (action) return false;

  const row = event.target.closest?.('[data-select-request]');
  if (row) {
    ctx.state.selectedRequestId = row.dataset.selectRequest;
    ctx.state.dirty.approval = false;
    ctx.renderPage();
    return true;
  }
  return false;
}

export function handleApprovalsInput(event, ctx) {
  // The auto-approval choice is part of the form too: a poll must not redraw
  // it away (u03).
  if (event.target?.id !== 'approval-command' && event.target?.id !== 'approval-auto-hours') return false;
  ctx.state.dirty.approval = true;
  return true;
}
