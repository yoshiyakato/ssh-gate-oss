// u03: risk reasons and the connection auto-approval on the approval screen
// (docs/spec/phase9-ux.md). The same module is used by the GUI (Wails) and
// the headless Web admin (headless-shim.js), so this covers both.
import { describe, it, expect, vi, beforeEach } from 'vitest';
vi.mock('./dialog.js', () => ({ askConfirm: vi.fn() }));
import { askConfirm } from './dialog.js';

const backend = vi.hoisted(() => ({ calls: [], auto: null }));

vi.mock('../wailsjs/go/main/App', () => ({
  GetApprovalTarget: async (id) => {
    backend.calls.push(['GetApprovalTarget', id]);
    return {
      requestId: id, found: true, resolvedBy: 'id', connId: 'c1', name: 'web-01', type: 'SSH',
      requestedFp: 'u@10.0.0.1:22', currentFp: 'u@10.0.0.1:22', fpChanged: false, executable: true, hostKey: { keys: [] },
    };
  },
  ApproveCommand: async (id, command) => {
    backend.calls.push(['ApproveCommand', id, command]);
    return { ok: true, message: 'approved' };
  },
  ApproveCommandConfirmed: async () => ({ ok: true }),
  ApproveCommandAndBypassAgent: async (id, command) => {
    backend.calls.push(['ApproveCommandAndBypassAgent', id, command]);
    return { ok: true, message: 'bypassed' };
  },
  RejectCommand: async () => ({ ok: true }),
  RevokeAgentApprovalBypass: async () => ({ ok: true }),
}));

import { MODEL_I18N, interpolate, mergeI18n } from './model.js';
import { BASE_I18N } from './i18n.js';
import {
  APPROVALS_I18N,
  AUTO_APPROVAL_HOURS,
  approvalResultMessage,
  autoApprovalAvailability,
  createApprovalsState,
  handleApprovalsClick,
  handleApprovalsInput,
  renderCommandsPage,
  setApprovalsAutoApi,
} from './approvals.js';

const I18N = mergeI18n(BASE_I18N, MODEL_I18N, APPROVALS_I18N);
const tFor = (lang) => (key, vars) => interpolate(I18N[lang][key] ?? key, vars);
const flush = async () => {
  for (let i = 0; i < 5; i += 1) await new Promise((resolve) => setTimeout(resolve, 0));
};

const request = (id, extra = {}) => ({
  id, connectionId: 'c1', host: 'web-01', user: 'u', command: `cat '/var/log/a b'`, executedCommand: '', reason: 'why',
  requestedBy: 'agent', requestedAt: '2026-12-27T10:00:00Z', risk: 'Low', status: 'pending', stdout: '', stderr: '',
  targetFp: 'u@10.0.0.1:22', riskReasons: ['cat は読み取り専用（許可一覧）', '単一引用符の引数は中身を文字どおりの値として判定'], ...extra,
});
const grant = (id, extra = {}) => ({
  id, connectionId: 'c1', connName: 'web-01', targetFp: 'u@10.0.0.1:22', maxRisk: 'Low', hours: 8,
  grantedAt: '2026-12-27T10:00:00Z', expiresAt: '2026-12-27T18:00:00Z', grantedBy: 'gui', sourceRequestId: 'R0',
  requestedBy: 'agent', revokedAt: '', active: true, useCount: 3, ...extra,
});

let state;
let ctx;
let root;
let autoApi;

function makeCtx(lang = 'ja') {
  state = {
    lang,
    active: 'commands',
    dataGen: 0,
    data: {
      connections: [{ id: 'c1', name: 'web-01' }],
      requests: [],
      agentPolicies: [],
      agentTokens: [],
      connAutoApprovals: [],
      mcp: { bypassAllowed: true },
      sessions: [],
    },
    selectedRequestId: '',
    dirty: { settings: false, approval: false },
    approvals: createApprovalsState(),
  };
  ctx = {
    state,
    t: tFor(lang),
    lang: () => lang,
    toast: vi.fn(),
    renderPage: vi.fn(() => renderCommandsPage(root, ctx)),
    refresh: vi.fn(async () => true),
    bumpGen: vi.fn(() => ++state.dataGen),
    resultMessage: (r) => r?.message ?? '',
  };
}

async function render() {
  renderCommandsPage(root, ctx);
  await flush();
}

async function click(selector) {
  const element = root.querySelector(selector);
  const event = new MouseEvent('click', { bubbles: true });
  Object.defineProperty(event, 'target', { value: element });
  const handled = await handleApprovalsClick(event, ctx);
  await flush();
  return handled;
}

beforeEach(() => {
  document.body.innerHTML = '<div id="page-root"></div>';
  root = document.getElementById('page-root');
  backend.calls = [];
  vi.mocked(askConfirm).mockReset();
  autoApi = {
    ApproveCommandWithAutoApproval: vi.fn(async () => ({ ok: true, message: 'ok', autoApproval: 'granted' })),
    RevokeConnAutoApproval: vi.fn(async () => ({ ok: true, message: 'revoked' })),
    RevokeAllConnAutoApprovals: vi.fn(async () => ({ ok: true, message: 'revoked all' })),
  };
  setApprovalsAutoApi(autoApi);
  makeCtx('ja');
});

describe('risk reasons', () => {
  it('shows every reason in the detail and the first one in the queue row', async () => {
    state.data.requests = [request('R1')];
    await render();
    const items = [...root.querySelectorAll('.approval-risk-reasons li')].map((li) => li.textContent);
    expect(items).toEqual(request('R1').riskReasons);
    expect(root.querySelector('.request-risk-reason').textContent).toBe('risk Low: cat は読み取り専用（許可一覧）');
  });

  it('marks hidden characters inside a reason', async () => {
    state.data.requests = [request('R1', { riskReasons: ['x‮y は読み取り専用'] })];
    await render();
    expect(root.querySelector('.approval-risk-reasons .hidden-char').textContent).toBe('<U+202E>');
  });

  it('draws no block without reasons (older backend)', async () => {
    state.data.requests = [request('R1', { riskReasons: undefined })];
    await render();
    expect(root.querySelector('.approval-risk-reasons')).toBeNull();
  });
});

describe('auto-approval choice', () => {
  it('offers 8 hours, 24 hours and 7 days for Low and Medium, nothing for High or AI session lines', async () => {
    expect(AUTO_APPROVAL_HOURS).toEqual([8, 24, 168]);
    state.data.requests = [request('R1')];
    await render();
    const select = root.querySelector('#approval-auto-hours');
    expect([...select.options].map((o) => o.value)).toEqual(['', '8', '24', '168']);
    expect(select.options[3].textContent).toBe('この接続先の Low 以下の命令を 7日間 自動で通す');
    expect(select.disabled).toBe(false);

    expect(autoApprovalAvailability({ risk: 'High' }).allowed).toBe(false);
    expect(autoApprovalAvailability({ risk: 'Medium' }).allowed).toBe(true);
    expect(autoApprovalAvailability({ risk: 'Low', sessionId: 'AIS-1' }).allowed).toBe(false);
    // A file transfer (u04) never grants a connection auto-approval.
    expect(autoApprovalAvailability({ risk: 'Medium', transfer: { direction: 'get', path: '/a' } })).toEqual({ allowed: false, reasonKey: 'appr.auto.transferDisabled' });
    state.data.requests = [request('R2', { risk: 'High' })];
    state.selectedRequestId = 'R2';
    await render();
    const high = root.querySelector('#approval-auto-hours');
    expect(high.disabled).toBe(true);
    expect([...high.options].map((o) => o.value)).toEqual(['']);
    expect(high.title).toBe(I18N.ja['appr.auto.highDisabled']);
  });

  it('approves with the chosen hours after a confirmation that names the scope', async () => {
    state.data.requests = [request('R1')];
    await render();
    root.querySelector('#approval-auto-hours').value = '24';
    vi.mocked(askConfirm).mockResolvedValue(true);
    await click('[data-action="approve-command"]');
    expect(autoApi.ApproveCommandWithAutoApproval).toHaveBeenCalledWith('R1', `cat '/var/log/a b'`, 24);
    expect(backend.calls.some(([name]) => name === 'ApproveCommand')).toBe(false);
    const text = vi.mocked(askConfirm).mock.calls[0][0];
    expect(text).toContain('24時間');
    expect(text).toContain('web-01（u@10.0.0.1:22）');
    expect(text).toContain('risk Low 以下');
    expect(text).toContain('High は常に毎回承認');
    // JA shows the backend message, which already says what was granted.
    expect(ctx.toast.mock.calls.at(-1)[0]).toBe('ok');
    expect(ctx.refresh).toHaveBeenCalled();
  });

  it('does nothing when the confirmation is declined', async () => {
    state.data.requests = [request('R1')];
    await render();
    root.querySelector('#approval-auto-hours').value = '8';
    vi.mocked(askConfirm).mockResolvedValue(false);
    await click('[data-action="approve-command"]');
    expect(autoApi.ApproveCommandWithAutoApproval).not.toHaveBeenCalled();
    expect(backend.calls.some(([name]) => name === 'ApproveCommand')).toBe(false);
  });

  it('approves normally with no choice, and the bypass button never sets one', async () => {
    state.data.requests = [request('R1')];
    await render();
    await click('[data-action="approve-command"]');
    expect(backend.calls).toContainEqual(['ApproveCommand', 'R1', `cat '/var/log/a b'`]);

    backend.calls = [];
    state.data.requests = [request('R2')];
    state.selectedRequestId = 'R2';
    await render();
    root.querySelector('#approval-auto-hours').value = '8';
    vi.mocked(askConfirm).mockResolvedValue(true);
    await click('[data-action="approve-bypass-agent"]');
    expect(backend.calls).toContainEqual(['ApproveCommandAndBypassAgent', 'R2', `cat '/var/log/a b'`]);
    expect(autoApi.ApproveCommandWithAutoApproval).not.toHaveBeenCalled();
  });

  it('keeps the edit and the pending request when the backend refuses (auto_rule, risk_increased)', async () => {
    state.data.requests = [request('R1', { risk: 'Medium', command: 'touch /x' })];
    await render();
    root.querySelector('#approval-auto-hours').value = '8';
    vi.mocked(askConfirm).mockResolvedValue(true);
    autoApi.ApproveCommandWithAutoApproval.mockResolvedValueOnce({ ok: false, code: 'auto_rule', pending: true, message: 'x' });
    await click('[data-action="approve-command"]');
    expect(state.dirty.approval).toBe(true);
    expect(ctx.toast.mock.calls.at(-1)[0]).toContain(I18N.ja['appr.code.auto_rule']);

    autoApi.ApproveCommandWithAutoApproval.mockResolvedValueOnce({ ok: false, code: 'risk_increased', pending: true, message: 'x' });
    await click('[data-action="approve-command"]');
    expect(ctx.toast.mock.calls.at(-1)[0]).toBe(I18N.ja['appr.autoRiskIncreased']);
  });

  it('a change of the choice marks the form dirty so polls do not redraw it', () => {
    state.data.requests = [request('R1')];
    renderCommandsPage(root, ctx);
    const select = root.querySelector('#approval-auto-hours');
    expect(handleApprovalsInput({ target: select }, ctx)).toBe(true);
    expect(state.dirty.approval).toBe(true);
  });
});

describe('active auto-approvals', () => {
  it('lists them with scope, expiry and use count, and shows the badge on that connection', async () => {
    state.data.connAutoApprovals = [grant('AUTO-1'), grant('AUTO-2', { active: false })];
    state.data.requests = [request('R1')];
    await render();
    const rows = root.querySelectorAll('[data-auto-approval-row]');
    expect(rows).toHaveLength(1);
    expect(rows[0].textContent).toContain('web-01');
    expect(rows[0].textContent).toContain('risk Low 以下');
    expect(rows[0].textContent).toContain('8時間');
    expect(rows[0].textContent).toContain('3');
    expect(root.querySelector('.approval-auto-active').textContent).toContain('Low 以下');
  });

  it('revokes one at once, or all after a confirmation', async () => {
    state.data.connAutoApprovals = [grant('AUTO-1')];
    await render();
    expect(await click('[data-action="revoke-auto-approval"]')).toBe(true);
    expect(autoApi.RevokeConnAutoApproval).toHaveBeenCalledWith('AUTO-1');
    expect(ctx.toast).toHaveBeenCalledWith('revoked');
    expect(ctx.refresh).toHaveBeenCalledWith({ silent: true });

    vi.mocked(askConfirm).mockResolvedValueOnce(false);
    await click('[data-action="revoke-all-auto-approvals"]');
    expect(autoApi.RevokeAllConnAutoApprovals).not.toHaveBeenCalled();
    vi.mocked(askConfirm).mockResolvedValueOnce(true);
    await click('[data-action="revoke-all-auto-approvals"]');
    expect(autoApi.RevokeAllConnAutoApprovals).toHaveBeenCalled();
  });

  it('hides the card when there are none', async () => {
    await render();
    expect(root.querySelector('.approvals-auto-list')).toBeNull();
  });

  it('reaches the backend through window.go.main.App when no api is injected (GUI and Web shim)', async () => {
    setApprovalsAutoApi(null);
    const revoke = vi.fn(async () => ({ ok: true, message: 'via window.go' }));
    window.go = { main: { App: { RevokeConnAutoApproval: revoke } } };
    try {
      state.data.connAutoApprovals = [grant('AUTO-9')];
      await render();
      await click('[data-action="revoke-auto-approval"]');
      expect(revoke).toHaveBeenCalledWith('AUTO-9');
    } finally {
      delete window.go;
    }
  });
});

describe('result message', () => {
  it('adds the auto-approval outcome in English too', () => {
    const t = tFor('en');
    const msg = approvalResultMessage({ ok: true, message: 'jp', autoApproval: 'granted' }, t, () => 'Approved');
    expect(msg).toBe(`Approved / ${I18N.en['appr.autoResult.granted']}`);
    expect(approvalResultMessage({ ok: false, code: 'auto_high', pending: true }, t)).toContain(I18N.en['appr.code.auto_high']);
  });
});
