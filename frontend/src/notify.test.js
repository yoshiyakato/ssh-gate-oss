import { describe, it, expect, vi } from 'vitest';
import { interpolate, mergeI18n } from './model.js';
import {
  NOTIFY_I18N, browserPermission, isHeadless, notificationContent, pendingDocumentTitle,
  requestBrowserPermission, showApprovalNotification,
} from './notify.js';

const I18N = mergeI18n(NOTIFY_I18N);
const t = (key, vars) => interpolate(I18N.ja[key] ?? key, vars);

function fakeWindow(permission = 'granted') {
  const shown = [];
  function Notification(title, options) {
    this.title = title;
    this.options = options;
    this.close = vi.fn();
    shown.push(this);
  }
  Notification.permission = permission;
  Notification.requestPermission = vi.fn(async () => { Notification.permission = 'granted'; return 'granted'; });
  return { Notification, focus: vi.fn(), shown };
}

const payload = (extra = {}) => ({
  requestId: 'REQ-1', title: 'P-252 DB', purpose: '夜間バックアップ確認', host: 'db-01', agent: 'claude', risk: 'Medium',
  command: 'pg_dump app', browserNotify: true, ...extra,
});

describe('approval notifications (u07)', () => {
  it('shows one browser notification per request, with title and purpose', () => {
    const win = fakeWindow();
    const seen = new Set();
    const onOpen = vi.fn();
    expect(showApprovalNotification(payload(), { t, win, seen, onOpen })).toBe(true);
    expect(showApprovalNotification(payload(), { t, win, seen, onOpen })).toBe(false); // SSE replay
    expect(win.shown).toHaveLength(1);
    const n = win.shown[0];
    expect(n.title).toBe('承認待ち: P-252 DB');
    expect(n.options.body).toBe('夜間バックアップ確認\ndb-01 / claude / risk Medium');
    expect(n.options.tag).toBe('ssh-gete-approval-REQ-1');
    n.onclick();
    expect(win.focus).toHaveBeenCalled();
    expect(onOpen).toHaveBeenCalledWith('REQ-1');
  });

  it('stays quiet in the GUI, without permission, or without an id', () => {
    const seen = new Set();
    expect(showApprovalNotification(payload({ browserNotify: false }), { t, win: fakeWindow(), seen })).toBe(false);
    expect(showApprovalNotification(payload(), { t, win: fakeWindow('default'), seen })).toBe(false);
    expect(showApprovalNotification(payload(), { t, win: fakeWindow('denied'), seen })).toBe(false);
    expect(showApprovalNotification(payload(), { t, win: {}, seen })).toBe(false);
    expect(showApprovalNotification(payload({ requestId: '' }), { t, win: fakeWindow(), seen })).toBe(false);
    expect(seen.size).toBe(0); // a later grant can still announce them
  });

  it('falls back to the command when there is no title', () => {
    const { title, body } = notificationContent(payload({ title: '', purpose: '' }), t);
    expect(title).toBe('承認待ち: pg_dump app');
    expect(body).toBe('db-01 / claude / risk Medium');
  });

  it('reports and requests the browser permission', async () => {
    expect(browserPermission({})).toBe('unsupported');
    expect(await requestBrowserPermission({})).toBe('unsupported');
    const win = fakeWindow('default');
    expect(browserPermission(win)).toBe('default');
    expect(await requestBrowserPermission(win)).toBe('granted');
    expect(browserPermission(win)).toBe('granted');
  });

  it('detects the headless Web admin', () => {
    expect(isHeadless({ __sshGeteHeadless: {} })).toBe(true);
    expect(isHeadless({})).toBe(false);
  });

  it('puts the pending count in the document title', () => {
    expect(pendingDocumentTitle('ssh-gete', 3)).toBe('(3) ssh-gete');
    expect(pendingDocumentTitle('(3) ssh-gete', 1)).toBe('(1) ssh-gete');
    expect(pendingDocumentTitle('(3) ssh-gete', 0)).toBe('ssh-gete');
  });

  it('has the same keys in ja and en', () => {
    expect(Object.keys(NOTIFY_I18N.en).sort()).toEqual(Object.keys(NOTIFY_I18N.ja).sort());
  });
});
