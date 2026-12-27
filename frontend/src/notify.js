// Approval-wait notifications in the frontend (u07, docs/spec/phase9-ux.md).
//
// The backend emits `approval:pending` for every new pending request, in the
// GUI (Wails) and in the headless Web admin (/api/events). The frontend
// refreshes the queue at once, keeps the pending count in the document title
// (a browser tab shows it even in the background), and in the headless build
// shows a browser notification when the payload says browserNotify. The GUI
// build notifies through the OS from Go; WebViews do not show the Web
// Notification API reliably, so it is never used there.

export const NOTIFY_I18N = {
  ja: {
    'notify.title': '承認待ち: {headline}',
    'notify.body': '{host} / {agent} / risk {risk}',
    'notify.section': '承認待ちの通知',
    'notify.desktop': '承認待ちを通知する（GUI は OS の通知、headless はブラウザ通知）',
    'notify.webhookURL': 'Webhook URL（Teams 互換・任意。承認待ちごとに POST します）',
    'notify.webhookHint': 'Teams の Incoming Webhook などの URL。空なら送りません。件名・用途・接続先・エージェント・リスク・コマンド（秘密情報は伏せ字）を送ります',
    'notify.browserAllow': 'このブラウザで通知を許可',
    'notify.browserGranted': 'このブラウザでは通知が許可されています',
    'notify.browserDenied': 'このブラウザでは通知がブロックされています。ブラウザのサイト設定で許可してください',
    'notify.browserUnsupported': 'このブラウザは通知に対応していません（HTTPS か localhost で開くと使えることがあります）',
  },
  en: {
    'notify.title': 'Approval needed: {headline}',
    'notify.body': '{host} / {agent} / risk {risk}',
    'notify.section': 'Approval-wait notifications',
    'notify.desktop': 'Notify on new approval waits (OS notification in the GUI, browser notification in headless)',
    'notify.webhookURL': 'Webhook URL (Teams-compatible, optional; POSTed for every approval wait)',
    'notify.webhookHint': 'A Teams Incoming Webhook URL or similar. Empty sends nothing. Sends the title, purpose, connection, agent, risk and command (secrets masked)',
    'notify.browserAllow': 'Allow notifications in this browser',
    'notify.browserGranted': 'Notifications are allowed in this browser',
    'notify.browserDenied': 'Notifications are blocked in this browser. Allow them in the site settings',
    'notify.browserUnsupported': 'This browser cannot show notifications (they may work over HTTPS or on localhost)',
  },
};

// isHeadless: the frontend is served by the headless Web admin
// (webadmin/headless-shim.js defines window.__sshGateHeadless).
export function isHeadless(win = globalThis.window) {
  return Boolean(win && win.__sshGateHeadless);
}

// browserPermission is 'granted' | 'denied' | 'default' | 'unsupported'.
export function browserPermission(win = globalThis.window) {
  const N = win?.Notification;
  if (typeof N !== 'function') return 'unsupported';
  return N.permission ?? 'default';
}

// requestBrowserPermission asks once (must run from a click).
export async function requestBrowserPermission(win = globalThis.window) {
  const N = win?.Notification;
  if (typeof N !== 'function' || typeof N.requestPermission !== 'function') return 'unsupported';
  try {
    return (await N.requestPermission()) ?? N.permission ?? 'default';
  } catch {
    return N.permission ?? 'default';
  }
}

function headlineOf(payload) {
  return String(payload?.title || payload?.command || payload?.requestId || '');
}

// notificationContent is the title / body of the browser notification.
export function notificationContent(payload, t) {
  const purpose = String(payload?.purpose || '');
  const meta = t('notify.body', { host: payload?.host || '-', agent: payload?.agent || '-', risk: payload?.risk || '-' });
  return {
    title: t('notify.title', { headline: headlineOf(payload).slice(0, 80) }),
    body: purpose ? `${purpose.slice(0, 200)}\n${meta}` : meta,
  };
}

// showApprovalNotification shows one browser notification per request (the
// SSE replay after a reconnect, and several tabs, do not repeat it: seen per
// page, tag per browser). Returns true when a notification was shown.
export function showApprovalNotification(payload, { t, win = globalThis.window, seen, onOpen } = {}) {
  if (!payload?.browserNotify || !payload.requestId) return false;
  if (seen?.has(payload.requestId)) return false;
  if (browserPermission(win) !== 'granted') return false;
  seen?.add(payload.requestId);
  const { title, body } = notificationContent(payload, t);
  try {
    const n = new win.Notification(title, { body, tag: `ssh-gate-approval-${payload.requestId}` });
    n.onclick = () => {
      try { win.focus?.(); } catch { /* best-effort */ }
      onOpen?.(payload.requestId);
      n.close?.();
    };
    return true;
  } catch {
    return false;
  }
}

// pendingDocumentTitle prefixes the pending count: "(3) ssh-gate".
export function pendingDocumentTitle(base, pending) {
  const clean = String(base ?? '').replace(/^\(\d+\)\s+/, '');
  return pending > 0 ? `(${pending}) ${clean}` : clean;
}
