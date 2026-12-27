import { describe, it, expect, vi, beforeEach } from 'vitest';
vi.mock('./dialog.js', () => ({ askConfirm: vi.fn() }));
import { askConfirm } from './dialog.js';
beforeEach(() => vi.mocked(askConfirm).mockReset());

const backend = vi.hoisted(() => ({
  calls: [],
  target: null,
  targetError: false,
  approve: null,
  confirmed: null,
  bypass: null,
}));

vi.mock('../wailsjs/go/main/App', () => ({
  GetApprovalTarget: async (id) => {
    backend.calls.push(['GetApprovalTarget', id]);
    if (backend.targetError) throw new Error('boom');
    return typeof backend.target === 'function' ? backend.target(id) : { ...(backend.target ?? {}), requestId: id };
  },
  ApproveCommand: async (id, command) => {
    backend.calls.push(['ApproveCommand', id, command]);
    return backend.approve ? backend.approve(id, command) : { ok: true, message: `${id} を承認し、実行しました` };
  },
  ApproveCommandConfirmed: async (id, command) => {
    backend.calls.push(['ApproveCommandConfirmed', id, command]);
    return backend.confirmed ? backend.confirmed(id, command) : { ok: true, message: 'confirmed' };
  },
  ApproveCommandAndBypassAgent: async (id, command) => {
    backend.calls.push(['ApproveCommandAndBypassAgent', id, command]);
    return backend.bypass ? backend.bypass(id, command) : { ok: true, message: 'bypassed' };
  },
  RejectCommand: async (id) => {
    backend.calls.push(['RejectCommand', id]);
    return { ok: true, message: `${id} を拒否しました` };
  },
  RevokeAgentApprovalBypass: async (name) => {
    backend.calls.push(['RevokeAgentApprovalBypass', name]);
    return { ok: true, message: 'revoked' };
  },
}));

import { MODEL_I18N, interpolate, mergeI18n } from './model.js';
import { BASE_I18N } from './i18n.js';
import { RESULT_I18N, resultMessage } from './result-message.js';
import {
  APPROVALS_I18N,
  LIST_COMMAND_MAX,
  APPROVAL_CODES,
  approvalBlock,
  approvalCommandToSend,
  approvalResultMessage,
  hasHiddenChars,
  plainDisplayChar,
  bypassAvailability,
  bypassConfirmText,
  commandsView,
  createApprovalsState,
  handleApprovalsClick,
  handleApprovalsInput,
  renderCommandsPage,
  expiryInfo,
  expiringRequests,
  expiryNoticeText,
  formatRemaining,
  newlyExpiring,
  exitedNonzero,
  requestBadge,
} from './approvals.js';

const I18N = mergeI18n(BASE_I18N, MODEL_I18N, APPROVALS_I18N);
const tFor = (lang) => (key, vars) => interpolate(I18N[lang][key] ?? key, vars);

const flush = async () => {
  for (let i = 0; i < 5; i += 1) await new Promise((resolve) => setTimeout(resolve, 0));
};

const conn = (id, name) => ({ id, name, type: 'SSH', host: '10.0.0.1', port: 22, user: 'u' });
const request = (id, extra = {}) => ({
  id, connectionId: 'c1', host: 'web-01', user: 'u', command: `echo ${id}`, executedCommand: '', reason: 'why',
  requestedBy: 'agent', requestedAt: '2026-10-27T10:00:00Z', risk: 'Low', status: 'pending', stdout: '', stderr: '',
  targetFp: 'u@10.0.0.1:22', ...extra,
});
const okTarget = (extra = {}) => ({
  found: true, resolvedBy: 'id', connId: 'c1', name: 'web-01', type: 'SSH',
  requestedHost: 'web-01', requestedFp: 'u@10.0.0.1:22', currentFp: 'u@10.0.0.1:22', fpChanged: false, executable: true,
  hostKey: { connId: 'c1', address: '10.0.0.1:22', known: true, keys: [{ type: 'ssh-ed25519', fingerprint: 'SHA256:abc' }] },
  message: '', ...extra,
});

let state;
let ctx;
let root;

function makeCtx(lang = 'ja') {
  state = {
    lang,
    active: 'commands',
    dataGen: 0,
    data: {
      connections: [conn('c1', 'web-01'), conn('c2', 'db-01')],
      requests: [],
      agentPolicies: [],
      agentTokens: [],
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
    renderPage: vi.fn(() => renderCommandsPage(root, ctx, ctx.view)),
    refresh: vi.fn(async () => true),
    bumpGen: vi.fn(() => ++state.dataGen),
    copyText: vi.fn(async () => {}),
    view: undefined,
  };
  return ctx;
}

async function render(view) {
  ctx.view = view;
  renderCommandsPage(root, ctx, view);
  await flush();
}

async function click(selector) {
  const element = root.querySelector(selector);
  const event = new MouseEvent('click', { bubbles: true });
  Object.defineProperty(event, 'target', { value: element });
  const handled = await handleApprovalsClick(event, ctx, ctx.view);
  await flush();
  return handled;
}

beforeEach(() => {
  document.body.innerHTML = '<div id="page-root"></div>';
  root = document.getElementById('page-root');
  backend.calls = [];
  backend.target = okTarget();
  backend.targetError = false;
  backend.approve = null;
  backend.confirmed = null;
  backend.bypass = null;
  makeCtx('ja');
  vi.restoreAllMocks();
});

describe('APPROVALS_I18N', () => {
  it('has the same keys in JA and EN, all under appr., and merges with BASE_I18N', () => {
    expect(Object.keys(APPROVALS_I18N.ja).sort()).toEqual(Object.keys(APPROVALS_I18N.en).sort());
    for (const key of Object.keys(APPROVALS_I18N.ja)) expect(key.startsWith('appr.')).toBe(true);
    expect(() => mergeI18n(BASE_I18N, MODEL_I18N, APPROVALS_I18N)).not.toThrow();
    for (const code of APPROVAL_CODES) {
      expect(APPROVALS_I18N.ja[`appr.code.${code}`]).toBeTruthy();
      expect(APPROVALS_I18N.en[`appr.code.${code}`]).toBeTruthy();
    }
  });
});

describe('pure helpers', () => {
  it('commandsView without a view shows everything and selects by id, else the first pending', () => {
    state.data.requests = [request('R2'), request('R1', { status: 'succeeded' })];
    expect(commandsView(state).queue.map((r) => r.id)).toEqual(['R2']);
    expect(commandsView(state).selectedRequest.id).toBe('R2');
    state.selectedRequestId = 'R1';
    expect(commandsView(state).selectedRequest.id).toBe('R1');
  });

  it('commandsView with a view uses only the view (never selects outside the filter)', () => {
    state.data.requests = [request('R1'), request('R3', { connectionId: 'c2' })];
    state.selectedRequestId = 'R3';
    const view = { filter: 'c1', queue: [state.data.requests[0]], history: [state.data.requests[0]], selectedRequest: state.data.requests[0], hiddenPending: 1, unknownIds: new Set() };
    const model = commandsView(state, view);
    expect(model.selectedRequest.id).toBe('R1');
    expect(model.filterName).toBe('web-01');
    expect(model.hiddenPending).toBe(1);
  });

  it('approvalBlock blocks a changed or serial target, not a missing one', () => {
    expect(approvalBlock(null).blocked).toBe(false);
    expect(approvalBlock(okTarget()).blocked).toBe(false);
    expect(approvalBlock(okTarget({ fpChanged: true }))).toEqual({ blocked: true, reasonKey: 'appr.blocked.changed' });
    expect(approvalBlock(okTarget({ executable: false, type: 'Serial' }))).toEqual({ blocked: true, reasonKey: 'appr.blocked.notExecutable' });
    expect(approvalBlock({ found: false }).blocked).toBe(false);
    // N21: an older request without a recorded target cannot be approved.
    expect(approvalBlock(okTarget({ targetUnknown: true, fpChanged: true }))).toEqual({ blocked: true, reasonKey: 'appr.blocked.unknown' });
  });

  it('bypassAvailability needs an agent name and the shared or the agent token', () => {
    expect(bypassAvailability(state, request('R', { requestedBy: '' })).reasonKey).toBe('appr.bypass.needsAgent');
    expect(bypassAvailability(state, request('R')).allowed).toBe(true);
    state.data.mcp.bypassAllowed = false;
    expect(bypassAvailability(state, request('R'))).toEqual({ allowed: false, reasonKey: 'cmd.bypassNeedsBearer' });
    state.data.agentTokens = [{ agentName: 'agent', bypass: true }];
    expect(bypassAvailability(state, request('R')).allowed).toBe(true);
  });

  it('approvalResultMessage localizes known codes and passes other messages through', () => {
    const tEn = tFor('en');
    expect(approvalResultMessage({ ok: false, code: 'expired', message: 'JA' }, tEn)).toBe(I18N.en['appr.code.expired']);
    expect(approvalResultMessage({ ok: false, code: 'target_changed', message: 'JA' }, tEn)).toContain('Reject it and have the agent ask again');
    expect(approvalResultMessage({ ok: true, message: 'done' }, tEn)).toBe('done');
    expect(approvalResultMessage({ ok: false, code: 'other', message: 'raw' }, tEn)).toBe('raw');
  });

  // Final audit #8: in English, success and non-approval codes go through
  // resultMessage instead of showing the backend's Japanese text.
  it('approvalResultMessage falls back to resultMessage for other results', () => {
    const tEn = tFor('en');
    const dict = { ...I18N.en, ...RESULT_I18N.en };
    const tr = (key, vars) => interpolate(dict[key] ?? key, vars);
    const fallback = (result) => resultMessage(result, { lang: 'en', t: tr, dict });
    const cases = [
      [{ ok: true, message: 'R1 を承認し、実行しました' }, RESULT_I18N.en['result.done']],
      [{ ok: true, message: 'R3 を拒否しました' }, RESULT_I18N.en['result.done']],
      [{ ok: false, code: 'exec_failed', message: 'R1 の実行に失敗しました: x' }, RESULT_I18N.en['result.code.exec_failed']],
      [{ ok: false, code: 'not_found', message: '拒否対象のリクエストが見つかりません' }, RESULT_I18N.en['result.code.not_found']],
      [{ ok: false, code: 'state_storage', message: 'R1 の状態を更新できません' }, RESULT_I18N.en['result.code.state_storage']],
    ];
    for (const [result, want] of cases) {
      const got = approvalResultMessage(result, tEn, fallback);
      expect(got).toBe(want);
      expect(got).not.toMatch(/[\u3040-\u30ff\u4e00-\u9fff]/);
    }
    expect(approvalResultMessage({ ok: true, message: 'R1 を承認し、実行しました、agent の承認省略を許可しました', bypass: 'granted' }, tEn, fallback))
      .toBe(`${RESULT_I18N.en['result.done']} / ${I18N.en['appr.bypassResult.granted']}`);
    // Japanese mode keeps the backend text (it already has the bypass note).
    const ja = (result) => resultMessage(result, { lang: 'ja', t: tr, dict });
    expect(approvalResultMessage({ ok: true, message: 'R1 を承認し、実行しました', bypass: 'granted' }, tFor('ja'), ja)).toBe('R1 を承認し、実行しました');
  });

  // Final audit #7: a textarea turns CR into LF; an unedited approval sends
  // the requested command.
  it('approvalCommandToSend keeps the requested command when the form is unedited', () => {
    const textarea = document.createElement('textarea');
    const requested = 'echo hi\rrm -rf ~';
    textarea.value = requested;
    expect(textarea.value).not.toBe(requested); // the normalization the fix guards against
    expect(approvalCommandToSend(requested, textarea.value)).toBe(requested);
    expect(approvalCommandToSend('a\r\nb', 'a\nb')).toBe('a\r\nb');
    expect(approvalCommandToSend('ls', 'ls -la')).toBe('ls -la');
    expect(approvalCommandToSend('ls', undefined)).toBe('ls');
  });

  // Final audit #9: combining marks in the CJK symbols block are badged.
  it('plainDisplayChar badges combining marks in U+3000-U+303F', () => {
    for (const cp of [0x302a, 0x302b, 0x302c, 0x302d, 0x302e, 0x302f, 0x303f, 0x3099, 0x309a]) {
      expect(plainDisplayChar(cp)).toBe(false);
    }
    for (const cp of [0x3001, 0x3002, 0x300c, 0x3029, 0x3030, 0x303e, 0x3042, 0x30a2, 0x65e5]) {
      expect(plainDisplayChar(cp)).toBe(true);
    }
    expect(hasHiddenChars('rm -rf /tmp/a\u302a')).toBe(true);
    expect(hasHiddenChars('ログ「エラー」を確認')).toBe(false);
  });

  it('bypassConfirmText states 8 hours, the Medium cap and the token requirement in both languages', () => {
    const req = request('R');
    const ja = bypassConfirmText(state, req, tFor('ja'));
    expect(ja).toContain('8時間');
    expect(ja).toContain('Medium');
    expect(ja).toContain('トークン');
    expect(ja).toContain('agent 専用のエージェントトークンはまだありません');
    const en = bypassConfirmText(state, req, tFor('en'));
    expect(en).toContain('8 hours');
    expect(en).toContain('up to Medium');
    expect(en).toContain('own agent token');
    state.data.agentTokens = [{ agentName: 'agent' }];
    expect(bypassConfirmText(state, req, tFor('en'))).not.toContain('has no agent token yet');
  });
});

describe('renderCommandsPage', () => {
  it('puts request strings in as text, never as markup', async () => {
    const evil = '<img src=x onerror="window.__pwned=1">';
    state.data.requests = [request('R1', { command: evil, reason: evil, requestedBy: evil, host: evil })];
    backend.target = okTarget({ name: evil, currentFp: evil, requestedFp: evil });
    await render();
    expect(root.querySelector('img')).toBeNull();
    expect(root.querySelector('#approval-command').value).toBe(evil);
    expect(root.querySelector('.reason-box').textContent).toBe(evil);
    expect(root.querySelector('#approval-target').textContent).toContain(evil);
  });

  it('draws only the head of a long command in the lists, the full text in the detail', async () => {
    const long = `cat <<'EOF'\n${'x'.repeat(50000)}\nEOF`;
    state.data.requests = [
      request('R1', { command: long }),
      request('R2', { command: long, status: 'succeeded' }),
    ];
    state.selectedRequestId = 'R2';
    await render();
    const queueCode = root.querySelector('.list-group-item code');
    const historyCode = root.querySelector('tbody code');
    for (const code of [queueCode, historyCode]) {
      expect(code.textContent.length).toBeLessThan(LIST_COMMAND_MAX + 20);
      expect(code.textContent.endsWith('…')).toBe(true);
    }
    expect(root.textContent).toContain('x'.repeat(50000));
  });

  it('shows the resolved target, both user@host:port values and the host key', async () => {
    state.data.requests = [request('R1')];
    await render();
    expect(backend.calls).toContainEqual(['GetApprovalTarget', 'R1']);
    const panel = root.querySelector('#approval-target');
    expect(panel.dataset.requestId).toBe('R1');
    expect(panel.textContent).toContain('web-01 (SSH)');
    expect(panel.textContent).toContain('接続先ID（要求時に記録）');
    expect(panel.querySelector('.approval-fp-requested').textContent).toBe('u@10.0.0.1:22');
    expect(panel.querySelector('.approval-fp-current').textContent).toBe('u@10.0.0.1:22');
    expect(panel.querySelector('.approval-hostkey').textContent).toContain('SHA256:abc');
    expect(root.querySelector('[data-action="approve-command"]').disabled).toBe(false);
  });

  it('shows the connection workDir and added PATH / variable names (u10), only when set', async () => {
    state.data.requests = [request('R1')];
    await render();
    expect(root.querySelector('.approval-workdir')).toBeNull();
    expect(root.querySelector('.approval-env')).toBeNull();
    backend.target = okTarget({ workDir: '/srv/app', pathPrepend: ['/opt/go/bin'], envNames: ['LANG'] });
    state.data.requests = [request('R2')];
    await render();
    expect(root.querySelector('.approval-workdir').textContent).toBe('/srv/app');
    expect(root.querySelector('.approval-env').textContent).toBe('PATH+=/opt/go/bin, LANG');
    expect(root.querySelector('#approval-target').textContent).toContain('作業フォルダ');
  });

  it('says the host key is not trusted yet when none is recorded', async () => {
    state.data.requests = [request('R1')];
    backend.target = okTarget({ resolvedBy: 'name', hostKey: { known: false, keys: [] } });
    await render();
    expect(root.querySelector('.approval-hostkey-unknown')).not.toBeNull();
    expect(root.querySelector('#approval-target').textContent).toContain('IDの無い古い要求');
  });

  it('an adb target shows the device fingerprint and no host key row (phase8-adb.md)', async () => {
    state.data.requests = [request('R1')];
    backend.target = okTarget({ type: 'ADB', requestedFp: 'adb:20123B4567', currentFp: 'adb:20123B4567', hostKey: { known: false, keys: [] } });
    await render();
    expect(root.querySelector('#approval-target').textContent).toContain('(ADB)');
    expect(root.querySelector('.approval-fp-current').textContent).toBe('adb:20123B4567');
    expect(root.querySelector('.approval-hostkey-unknown')).toBeNull();
    expect(root.querySelector('[data-action="approve-command"]').disabled).toBe(false);
  });

  it('disables approve for an older request without a recorded target (N21)', async () => {
    for (const lang of ['ja', 'en']) {
      makeCtx(lang);
      state.data.requests = [request('R1')];
      backend.target = okTarget({ targetUnknown: true, fpChanged: true, requestedFp: '' });
      await render();
      expect(root.querySelector('.approval-target-unknown').textContent).toBe(tFor(lang)('appr.target.unknown'));
      expect(root.querySelector('.approval-target-changed')).toBeNull();
      expect(root.querySelector('[data-action="approve-command"]').disabled).toBe(true);
      expect(root.querySelector('[data-action="approve-command"]').title).toBe(tFor(lang)('appr.blocked.unknown'));
      expect(root.querySelector('[data-action="reject-command"]').disabled).toBe(false);
    }
  });

  it('disables approve and bypass when the target changed, and tells the user to reject (REQ-011)', async () => {
    for (const lang of ['ja', 'en']) {
      makeCtx(lang);
      state.data.requests = [request('R1')];
      backend.target = okTarget({ fpChanged: true, currentFp: 'root@10.0.0.9:22' });
      await render();
      const alert = root.querySelector('.approval-target-changed');
      expect(alert.textContent).toContain('u@10.0.0.1:22 → root@10.0.0.9:22');
      expect(alert.textContent).toContain(tFor(lang)('appr.target.changedAction'));
      expect(root.querySelector('[data-action="approve-command"]').disabled).toBe(true);
      expect(root.querySelector('[data-action="approve-command"]').title).toBe(tFor(lang)('appr.blocked.changed'));
      expect(root.querySelector('[data-action="approve-bypass-agent"]').disabled).toBe(true);
      expect(root.querySelector('[data-action="reject-command"]').disabled).toBe(false);
    }
  });

  it('blocks a serial target and warns about a missing one without blocking it', async () => {
    state.data.requests = [request('R1')];
    backend.target = okTarget({ type: 'Serial', executable: false, currentFp: '' });
    await render();
    expect(root.querySelector('.approval-target-serial')).not.toBeNull();
    expect(root.querySelector('[data-action="approve-command"]').disabled).toBe(true);

    backend.target = { found: false, message: 'gone' };
    await render();
    expect(root.querySelector('.approval-target-missing')).not.toBeNull();
    expect(root.querySelector('[data-action="approve-command"]').disabled).toBe(false);
  });

  it('patches the target in place without redrawing an edited command', async () => {
    state.data.requests = [request('R1')];
    let release;
    backend.target = () => new Promise((resolve) => { release = () => resolve({ ...okTarget({ fpChanged: true, currentFp: 'x@y:22' }), requestId: 'R1' }); });
    ctx.view = undefined;
    renderCommandsPage(root, ctx);
    expect(root.querySelector('.approval-target-loading')).not.toBeNull();
    const textarea = root.querySelector('#approval-command');
    textarea.value = 'echo edited';
    handleApprovalsInput({ target: textarea }, ctx);
    expect(state.dirty.approval).toBe(true);
    release();
    await flush();
    expect(root.querySelector('#approval-command')).toBe(textarea);
    expect(textarea.value).toBe('echo edited');
    expect(root.querySelector('.approval-target-changed')).not.toBeNull();
    expect(ctx.renderPage).not.toHaveBeenCalled();
  });

  it('shows the hidden-pending notice, unknown-connection badges and filtered empty texts', async () => {
    const r4 = request('R4', { connectionId: 'gone', host: 'old' });
    state.data.requests = [r4];
    await render({ filter: '', queue: [r4], history: [r4], selectedRequest: r4, hiddenPending: 0, unknownIds: new Set(['R4']) });
    expect(root.querySelectorAll('.unknown-conn')).toHaveLength(2);
    expect(root.querySelector('.unknown-conn').textContent).toBe('不明な接続先');
    expect(root.querySelector('.approvals-hidden-pending')).toBeNull();

    await render({ filter: 'c2', queue: [], history: [], selectedRequest: null, hiddenPending: 1, unknownIds: new Set() });
    const notice = root.querySelector('.approvals-hidden-pending');
    expect(notice.textContent).toContain('1 件');
    expect(notice.querySelector('[data-action="srvfilter-show-all"]')).not.toBeNull();
    expect(root.textContent).toContain('db-01 の承認待ちはありません');
    expect(root.textContent).toContain('db-01 の履歴はありません');
    expect(root.querySelector('#approval-command')).toBeNull();
    // srvfilter-show-all belongs to main.js.
    expect(await click('[data-action="srvfilter-show-all"]')).toBe(false);
  });

  it('keeps the edited/executed command view for decided requests', async () => {
    const done = request('R1', { status: 'succeeded', executedCommand: 'echo changed', stdout: 'out' });
    state.data.requests = [done];
    state.selectedRequestId = 'R1';
    await render();
    expect(root.querySelector('#approval-command')).toBeNull();
    expect(root.querySelector('#approval-target')).toBeNull();
    expect(root.querySelector('.command-block').textContent).toBe('echo changed');
    expect(root.textContent).toContain('修正あり');
    expect(root.querySelector('[data-action="approve-command"]')).toBeNull();
  });

  it('shows the bypass state with its expiry and a revoke button', async () => {
    state.data.requests = [request('R1')];
    state.data.agentPolicies = [{ agentName: 'agent', approvalBypass: true, expiresAt: '2026-10-27T18:00:00Z', active: true, hasToken: true }];
    await render();
    expect(root.querySelector('.command-agent em').textContent).toContain('承認省略中');
    expect(await click('[data-action="revoke-bypass"]')).toBe(true);
    expect(backend.calls).toContainEqual(['RevokeAgentApprovalBypass', 'agent']);
  });
});

describe('approve / reject handlers', () => {
  it('approves the request the form was drawn for with the edited command', async () => {
    state.data.requests = [request('R1')];
    await render();
    root.querySelector('#approval-command').value = 'echo edited';
    expect(await click('[data-action="approve-command"]')).toBe(true);
    expect(backend.calls).toContainEqual(['ApproveCommand', 'R1', 'echo edited']);
    expect(ctx.bumpGen).toHaveBeenCalled();
    expect(ctx.refresh).toHaveBeenCalledWith({ silent: true });
    expect(state.selectedRequestId).toBe('R1');
    expect(state.dirty.approval).toBe(false);
  });

  it('refuses with cmd.staleSelection when the form belongs to another request (audit #22/#40)', async () => {
    state.data.requests = [request('R1'), request('R2')];
    state.selectedRequestId = 'R1';
    await render();
    // The selection moved without a redraw.
    state.selectedRequestId = 'R2';
    await click('[data-action="approve-command"]');
    expect(backend.calls.some(([name]) => name === 'ApproveCommand')).toBe(false);
    expect(ctx.toast).toHaveBeenCalledWith(I18N.ja['cmd.staleSelection']);
    expect(ctx.renderPage).toHaveBeenCalled();

    // The redraw drew R2's form; moving the selection again makes it stale.
    expect(root.querySelector('#approval-command').dataset.requestId).toBe('R2');
    state.selectedRequestId = 'R1';
    await click('[data-action="reject-command"]');
    expect(backend.calls.some(([name]) => name === 'RejectCommand')).toBe(false);
  });

  it('refuses when the request stopped being pending under the form', async () => {
    state.data.requests = [request('R1')];
    await render();
    state.data.requests = [request('R1', { status: 'rejected' })];
    await click('[data-action="approve-command"]');
    expect(backend.calls.some(([name]) => name === 'ApproveCommand')).toBe(false);
    expect(ctx.toast).toHaveBeenCalledWith(I18N.ja['cmd.staleSelection']);
  });

  it('never approves a request outside the server filter', async () => {
    const r1 = request('R1');
    const r3 = request('R3', { connectionId: 'c2' });
    state.data.requests = [r1, r3];
    const view = { filter: 'c1', queue: [r1], history: [r1], selectedRequest: r1, hiddenPending: 1, unknownIds: new Set() };
    await render(view);
    state.selectedRequestId = 'R3';
    await click('[data-action="approve-command"]');
    expect(backend.calls.filter(([name]) => name === 'ApproveCommand').map(([, id]) => id)).toEqual(['R1']);
  });

  it('re-checks the target before approving and stops on a changed target', async () => {
    state.data.requests = [request('R1')];
    await render();
    expect(root.querySelector('[data-action="approve-command"]').disabled).toBe(false);
    backend.target = okTarget({ fpChanged: true, currentFp: 'root@h:22' });
    await click('[data-action="approve-command"]');
    expect(backend.calls.some(([name]) => name === 'ApproveCommand')).toBe(false);
    expect(ctx.toast).toHaveBeenCalledWith(I18N.ja['appr.code.target_changed']);
    expect(root.querySelector('.approval-target-changed')).not.toBeNull();
    expect(root.querySelector('[data-action="approve-command"]').disabled).toBe(true);
  });

  it('shows target_changed from the backend and redraws the target', async () => {
    state.data.requests = [request('R1')];
    await render();
    // The connection is edited between the lookup and the approval.
    backend.approve = () => {
      backend.target = okTarget({ fpChanged: true, currentFp: 'root@h:22' });
      return { ok: false, code: 'target_changed', message: '要求後に実行先が変わったため承認できません' };
    };
    await click('[data-action="approve-command"]');
    expect(ctx.toast).toHaveBeenCalledWith(I18N.ja['appr.code.target_changed']);
    expect(root.querySelector('.approval-target-changed')).not.toBeNull();
    expect(root.querySelector('[data-action="approve-command"]').disabled).toBe(true);
    expect(ctx.refresh).toHaveBeenCalled();
  });

  // Final audit #7: approving an unedited request with a bare CR sends the
  // requested bytes, not the textarea's LF version.
  it('approves an unedited CR command as requested', async () => {
    state.data.requests = [request('R1', { command: 'echo hi\rrm -rf ~', risk: 'High' })];
    await render();
    const confirm = vi.mocked(askConfirm);
    await click('[data-action="approve-command"]');
    expect(confirm).not.toHaveBeenCalled();
    confirm.mockRestore();
    expect(backend.calls).toContainEqual(['ApproveCommand', 'R1', 'echo hi\rrm -rf ~']);
    expect(backend.calls).not.toContainEqual(['ApproveCommand', 'R1', 'echo hi\nrm -rf ~']);
  });

  it('asks again on risk_increased and approves with ApproveCommandConfirmed on OK', async () => {
    state.data.requests = [request('R1')];
    await render();
    backend.approve = () => ({ ok: false, code: 'risk_increased', message: '修正したコマンドのリスクが Low → High に上がりました' });
    const confirm = vi.mocked(askConfirm).mockResolvedValue(true);
    root.querySelector('#approval-command').value = 'rm -rf /tmp/x';
    await click('[data-action="approve-command"]');
    expect(confirm.mock.calls[0][0]).toContain('Low → High');
    expect(confirm.mock.calls[0][0]).toContain(I18N.ja['cmd.riskConfirm']);
    expect(backend.calls).toContainEqual(['ApproveCommandConfirmed', 'R1', 'rm -rf /tmp/x']);
  });

  it('keeps the edit when risk_increased is declined', async () => {
    makeCtx('en');
    state.data.requests = [request('R1')];
    await render();
    backend.approve = () => ({ ok: false, code: 'risk_increased', message: 'JA message' });
    const confirm = vi.mocked(askConfirm).mockResolvedValue(false);
    root.querySelector('#approval-command').value = 'rm -rf /tmp/x';
    await click('[data-action="approve-command"]');
    expect(confirm.mock.calls[0][0]).toContain(I18N.en['appr.code.risk_increased']);
    expect(confirm.mock.calls[0][0]).not.toContain('JA message');
    expect(backend.calls.some(([name]) => name === 'ApproveCommandConfirmed')).toBe(false);
    expect(state.dirty.approval).toBe(true);
    expect(root.querySelector('[data-action="approve-command"]').disabled).toBe(false);
    expect(ctx.toast).toHaveBeenCalledWith(I18N.en['appr.riskCanceled']);
  });

  it.each([
    ['not_pending'],
    ['expired'],
    ['shutting_down'],
  ])('shows the localized text for %s and refreshes', async (code) => {
    makeCtx('en');
    state.data.requests = [request('R1')];
    await render();
    backend.approve = () => ({ ok: false, code, message: '日本語' });
    await click('[data-action="approve-command"]');
    expect(ctx.toast).toHaveBeenCalledWith(I18N.en[`appr.code.${code}`]);
    expect(ctx.refresh).toHaveBeenCalledWith({ silent: true });
  });

  it('confirms the bypass grant (8h, Medium, token) before calling the backend', async () => {
    state.data.requests = [request('R1')];
    await render();
    const confirm = vi.mocked(askConfirm).mockResolvedValue(false);
    await click('[data-action="approve-bypass-agent"]');
    expect(confirm).toHaveBeenCalledTimes(1);
    expect(confirm.mock.calls[0][0]).toContain('8時間');
    expect(backend.calls.some(([name]) => name === 'ApproveCommandAndBypassAgent')).toBe(false);
    expect(root.querySelector('[data-action="approve-bypass-agent"]').disabled).toBe(false);

    confirm.mockReturnValue(true);
    await click('[data-action="approve-bypass-agent"]');
    expect(backend.calls).toContainEqual(['ApproveCommandAndBypassAgent', 'R1', 'echo R1']);
  });

  it('keeps the request pending and the edit on bearer_required', async () => {
    state.data.requests = [request('R1')];
    await render();
    vi.mocked(askConfirm).mockResolvedValue(true);
    backend.bypass = () => ({ ok: false, code: 'bearer_required', message: 'x' });
    await click('[data-action="approve-bypass-agent"]');
    expect(ctx.toast).toHaveBeenCalledWith(I18N.ja['appr.code.bearer_required']);
    expect(state.dirty.approval).toBe(true);
    expect(ctx.refresh).not.toHaveBeenCalled();
  });

  it('does not approve with bypass when the edit raised the risk', async () => {
    state.data.requests = [request('R1')];
    await render();
    vi.mocked(askConfirm).mockResolvedValue(true);
    backend.bypass = () => ({ ok: false, code: 'risk_increased', message: 'x' });
    await click('[data-action="approve-bypass-agent"]');
    expect(backend.calls.some(([name]) => name === 'ApproveCommandConfirmed')).toBe(false);
    expect(ctx.toast).toHaveBeenCalledWith(I18N.ja['appr.bypassRiskIncreased']);
  });

  it('disables bypass without any token and explains why', async () => {
    state.data.mcp.bypassAllowed = false;
    state.data.requests = [request('R1')];
    await render();
    const button = root.querySelector('[data-action="approve-bypass-agent"]');
    expect(button.disabled).toBe(true);
    expect(button.closest('.approve-bypass-wrap').title).toBe(I18N.ja['cmd.bypassNeedsBearer']);
  });

  it('still approves when the target lookup fails (the backend decides)', async () => {
    backend.targetError = true;
    state.data.requests = [request('R1')];
    await render();
    expect(root.querySelector('.approval-target-error')).not.toBeNull();
    await click('[data-action="approve-command"]');
    expect(backend.calls).toContainEqual(['ApproveCommand', 'R1', 'echo R1']);
  });

  it('rejects the pinned request and selects rows by id', async () => {
    state.data.requests = [request('R2'), request('R1', { status: 'succeeded' })];
    await render();
    await click('[data-action="reject-command"]');
    expect(backend.calls).toContainEqual(['RejectCommand', 'R2']);

    state.dirty.approval = true;
    expect(await click('tr[data-select-request="R1"] td')).toBe(true);
    expect(state.selectedRequestId).toBe('R1');
    expect(state.dirty.approval).toBe(false);
    expect(ctx.renderPage).toHaveBeenCalled();
  });

  it('copies the selected command through ctx.copyText and leaves delete to main.js', async () => {
    state.data.requests = [request('R1')];
    await render();
    expect(await click('[data-action="copy-command"]')).toBe(true);
    expect(ctx.copyText).toHaveBeenCalledWith('echo R1');
    expect(await click('.card-footer [data-action="delete-command-request"]')).toBe(false);
  });
});

describe('AI session lines (phase7 §3.7, §8.2)', () => {
  it('makes the command read-only and asks main.js for the context box', async () => {
    makeCtx('en');
    ctx.mountAILineContext = vi.fn((slot) => { slot.textContent = 'ctx-box'; });
    state.data.requests = [request('REQ-1', { sessionId: 'AIS-AAAAAAAAAAAAAAAAAAAAAAAAAA', sessionSeq: 2 })];
    await render();
    const textarea = root.querySelector('#approval-command');
    expect(textarea.hasAttribute('readonly')).toBe(true);
    expect(ctx.mountAILineContext).toHaveBeenCalledWith(expect.any(HTMLElement), 'REQ-1');
    expect(root.querySelector('.ai-line-context-slot').textContent).toBe('ctx-box');
  });

  it('leaves ordinary requests editable', async () => {
    makeCtx('en');
    ctx.mountAILineContext = vi.fn();
    state.data.requests = [request('REQ-2')];
    await render();
    expect(root.querySelector('#approval-command').hasAttribute('readonly')).toBe(false);
    expect(ctx.mountAILineContext).not.toHaveBeenCalled();
  });
});

describe('file transfers and redaction (u04)', () => {
  const putRequest = (extra = {}) => request('REQ-P', {
    command: 'put_file /etc/app.conf (12 bytes, overwrite, sha256 abc)', risk: 'High',
    transfer: { direction: 'put', path: '/etc/app.conf', size: 12, sha256: 'abc123', overwrite: true }, ...extra,
  });

  it('shows direction, file name, size, sha256 and overwrite for a put', async () => {
    state.data.requests = [putRequest()];
    await render();
    const panel = root.querySelector('.approval-transfer');
    expect(panel).not.toBeNull();
    expect(panel.dataset.direction).toBe('put');
    expect(panel.querySelector('.approval-transfer-direction').textContent).toBe(I18N.ja['appr.transfer.put']);
    expect(panel.querySelector('.approval-transfer-path').textContent).toBe('/etc/app.conf');
    expect(panel.querySelector('.approval-transfer-size').textContent).toBe('12 B');
    expect(panel.querySelector('.approval-transfer-sha256').textContent).toBe('abc123');
    expect(panel.querySelector('.approval-transfer-overwrite').textContent).toBe(I18N.ja['appr.transfer.overwriteYes']);
    expect(root.querySelector('#approval-command').hasAttribute('readonly')).toBe(true);
  });

  it('shows a pending get with its size limit, in English too', async () => {
    makeCtx('en');
    state.data.mcp.maxTransferKB = 2048;
    state.data.requests = [request('REQ-G', { command: 'get_file /var/log/app.log', transfer: { direction: 'get', path: '/var/log/app.log', size: 0 } })];
    await render();
    const panel = root.querySelector('.approval-transfer');
    expect(panel.querySelector('.approval-transfer-direction').textContent).toBe(I18N.en['appr.transfer.get']);
    expect(panel.querySelector('.approval-transfer-size').textContent).toBe('Known after reading (limit 2.0 MiB (2097152 B))');
    expect(panel.querySelector('.approval-transfer-overwrite')).toBeNull();
  });

  it('marks hidden characters in the file name', async () => {
    state.data.requests = [putRequest({ transfer: { direction: 'put', path: '/a‮b', size: 1 } })];
    await render();
    expect(root.querySelector('.approval-transfer-path .hidden-char').textContent).toBe('<U+202E>');
  });

  it('disables bypass for a transfer and approves it with the shown command', async () => {
    state.data.requests = [putRequest()];
    await render();
    const bypass = root.querySelector('[data-action="approve-bypass-agent"]');
    expect(bypass.disabled).toBe(true);
    expect(bypass.closest('.approve-bypass-wrap').title).toBe(I18N.ja['appr.transfer.noBypass']);
    await click('[data-action="approve-command"]');
    expect(backend.calls).toContainEqual(['ApproveCommand', 'REQ-P', 'put_file /etc/app.conf (12 bytes, overwrite, sha256 abc)']);
  });

  it('localizes transfer_no_bypass', () => {
    const t = tFor('ja');
    expect(approvalResultMessage({ ok: false, code: 'transfer_no_bypass', pending: true }, t)).toContain(I18N.ja['appr.code.transfer_no_bypass']);
  });

  it('lists redact patterns as text and leaves requests without them alone', async () => {
    state.data.requests = [request('R1', { redact: ['token=(\\S+)', '<b>x</b>'] })];
    await render();
    const items = [...root.querySelectorAll('.approval-redact li code')].map((n) => n.textContent);
    expect(items).toEqual(['token=(\\S+)', '<b>x</b>']);
    expect(root.querySelector('.approval-redact b')).toBeNull();
    state.data.requests = [request('R2')];
    state.selectedRequestId = 'R2';
    await render();
    expect(root.querySelector('.approval-redact')).toBeNull();
    expect(root.querySelector('.approval-transfer')).toBeNull();
  });
});

// u05: approval deadline highlight, notification and the resubmit link.
describe('approval deadline (u05)', () => {
  const NOW = Date.parse('2026-10-27T20:00:00Z');
  const at = (iso) => ({ requestedAt: '2026-10-27T10:00:00Z', expiresAt: iso });

  it('marks a pending request soon once a quarter of its time (max 6h) is left', () => {
    // 24h request: soon within 6h.
    const day = (from, to) => ({ requestedAt: from, expiresAt: to });
    expect(expiryInfo(request('a', day('2026-10-27T03:00:00Z', '2026-10-28T03:00:00Z')), NOW).soon).toBe(false);
    expect(expiryInfo(request('a', day('2026-10-27T00:00:00Z', '2026-10-28T00:00:00Z')), NOW).soon).toBe(true);
    // 7d request: still capped at 6h.
    const week = { requestedAt: '2026-10-27T10:00:00Z', expiresAt: '2026-10-28T03:00:00Z' };
    expect(expiryInfo(request('b', { ...week, requestedAt: '2026-10-21T03:00:00Z' }), NOW).soon).toBe(false);
    // 1h request: soon in its last 15 minutes.
    const hour = { requestedAt: '2026-10-27T19:10:00Z', expiresAt: '2026-10-27T20:10:00Z' };
    expect(expiryInfo(request('c', hour), NOW).soon).toBe(true);
    expect(expiryInfo(request('c', hour), NOW - 10 * 60000).soon).toBe(false);
    // Overdue, other states and missing deadlines.
    expect(expiryInfo(request('d', at('2026-10-27T19:00:00Z')), NOW)).toMatchObject({ soon: true, overdue: true });
    expect(expiryInfo(request('e', { ...at('2026-10-27T21:00:00Z'), status: 'expired' }), NOW)).toBeNull();
    expect(expiryInfo(request('f'), NOW)).toBeNull();
  });

  it('formats the time left', () => {
    const t = tFor('ja');
    expect(formatRemaining(90 * 60000, t)).toBe('1時間 30分');
    expect(formatRemaining(2 * 86400000 + 3 * 3600000, t)).toBe('2日 3時間');
    expect(formatRemaining(0, t)).toBe('0分');
    expect(formatRemaining(5 * 3600000, tFor('en'))).toBe('5h');
  });

  it('announces each request once when it gets close', () => {
    const notified = new Set();
    const soon = request('s', at('2026-10-27T21:00:00Z'));
    const later = request('l', at('2026-10-28T10:00:00Z'));
    expect(newlyExpiring([soon, later], notified, NOW).map((r) => r.id)).toEqual(['s']);
    expect(newlyExpiring([soon, later], notified, NOW)).toEqual([]);
    // Once it is no longer pending, it is forgotten.
    expect(newlyExpiring([{ ...soon, status: 'expired' }, later], notified, NOW)).toEqual([]);
    expect(notified.has('s')).toBe(false);
    expect(expiryNoticeText([soon], tFor('ja'), NOW)).toContain('s の承認期限が近づいています（あと 1時間・web-01）');
    expect(expiringRequests([soon, later], NOW).map((r) => r.id)).toEqual(['s']);
  });

  it('highlights a request close to its deadline in the queue and the detail', async () => {
    const realNow = Date.now();
    makeCtx('ja');
    const soonExp = new Date(realNow + 10 * 60000).toISOString();
    const farExp = new Date(realNow + 20 * 3600000).toISOString();
    const reqAt = new Date(realNow - 3600000).toISOString();
    state.data.requests = [
      request('soon', { requestedAt: reqAt, expiresAt: soonExp }),
      request('far', { requestedAt: reqAt, expiresAt: farExp }),
    ];
    state.selectedRequestId = 'soon';
    await render();
    expect(root.querySelector('.approvals-expiring').textContent).toContain('承認期限が近い要求が 1 件あります');
    const rows = [...root.querySelectorAll('[data-select-request].list-group-item')];
    expect(rows.find((r) => r.dataset.selectRequest === 'soon').classList.contains('approval-row-expiring')).toBe(true);
    expect(rows.find((r) => r.dataset.selectRequest === 'far').classList.contains('approval-row-expiring')).toBe(false);
    expect(rows.find((r) => r.dataset.selectRequest === 'far').querySelector('.approval-expiry').textContent).toContain('承認期限');
    expect(root.querySelector('.card-body .approval-expiry-soon').textContent).toContain('期限間近');
  });

  it('shows where a resubmitted request came from and what an expired one became', async () => {
    makeCtx('en');
    state.data.requests = [
      request('new', { resubmittedFrom: 'old', expiresAt: '2099-01-01T00:00:00Z' }),
      request('old', { status: 'expired' }),
      request('lone', { status: 'expired' }),
    ];
    state.selectedRequestId = 'old';
    await render();
    const link = root.querySelector('.approval-resubmitted-as [data-select-request]');
    expect(link.dataset.selectRequest).toBe('new');
    expect(link.textContent).toBe('Resubmitted as new');
    state.selectedRequestId = 'new';
    await render();
    expect(root.querySelector('.approval-resubmitted-from').textContent).toContain('Resubmitted from old');
    state.selectedRequestId = 'lone';
    await render();
    expect(root.querySelector('.approval-expired-hint').textContent).toContain('resubmit_request');
  });
});

// u06: a command that ran and exited non-zero is shown as completed with its
// exit code, not as failed. Gate failures stay red.
describe('requestBadge (u06)', () => {
  it('shows a non-zero exit as completed with the exit code', () => {
    const ja = tFor('ja');
    const en = tFor('en');
    const ran = request('R1', { status: 'failed', errorKind: 'exit_nonzero', exitCode: 1 });
    expect(exitedNonzero(ran)).toBe(true);
    expect(requestBadge(ran, ja)).toEqual({ label: '完了（終了コード 1）', cls: 'text-bg-secondary' });
    expect(requestBadge(ran, en).label).toBe('Completed (exit 1)');
    const auto = request('R2', { status: 'auto_failed', errorKind: 'exit_nonzero', exitCode: 2 });
    expect(requestBadge(auto, ja).label).toBe('自動実行済み（終了コード 2）');
    expect(requestBadge(auto, en).label).toBe('Auto-completed (exit 2)');
  });

  it('keeps gate failures and other states as before', () => {
    const t = tFor('ja');
    const gate = request('R3', { status: 'auto_failed', errorKind: 'connect' });
    expect(exitedNonzero(gate)).toBe(false);
    expect(requestBadge(gate, t)).toEqual({ label: '自動実行失敗', cls: 'text-bg-danger' });
    expect(requestBadge(request('R4', { status: 'failed', errorKind: 'timeout' }), t).cls).toBe('text-bg-danger');
    expect(requestBadge(request('R5', { status: 'rejected' }), t).label).toBe('拒否');
    expect(requestBadge(request('R6', { status: 'succeeded', exitCode: 0 }), t)).toEqual({ label: '完了', cls: 'text-bg-success' });
  });

  it('renders the badge in the history table', async () => {
    makeCtx('ja');
    state.data.requests = [request('R7', { status: 'failed', errorKind: 'exit_nonzero', exitCode: 3, decidedBy: 'gui' })];
    await render(undefined);
    const badges = [...root.querySelectorAll('.badge')].map((b) => b.textContent);
    expect(badges).toContain('完了（終了コード 3）');
    expect(badges).not.toContain('失敗');
  });
});

// u07: the agent's title (件名) and purpose (用途) on every approval view.
describe('title and purpose (u07)', () => {
  beforeEach(() => {
    makeCtx();
    backend.target = okTarget();
  });

  it('shows the title as the queue headline, with the id below', async () => {
    state.data.requests = [request('REQ-1', { title: 'P-252 DB バックアップ', purpose: '夜間バックアップの確認' }), request('REQ-2')];
    await render();
    const rows = [...root.querySelectorAll('[data-select-request]')].filter((row) => row.tagName === 'BUTTON');
    expect(rows[0].querySelector('.request-title').textContent).toBe('P-252 DB バックアップ');
    expect(rows[0].textContent).toContain('REQ-1');
    expect(rows[1].querySelector('.request-title')).toBeNull();
    expect(rows[1].querySelector('.fw-bold').textContent).toBe('REQ-2');
  });

  it('shows title and purpose on the approval screen', async () => {
    state.data.requests = [request('REQ-1', { title: '件名', purpose: '用途の\n説明' })];
    state.selectedRequestId = 'REQ-1';
    await render();
    expect(root.querySelector('.approval-title').textContent).toBe('件名');
    expect(root.querySelector('.approval-purpose').textContent).toContain('用途の');
    expect(root.querySelector('.approval-purpose h5').textContent).toBe('用途');
  });

  it('omits the blocks for an untitled request', async () => {
    state.data.requests = [request('REQ-1')];
    state.selectedRequestId = 'REQ-1';
    await render();
    expect(root.querySelector('.approval-title')).toBeNull();
    expect(root.querySelector('.approval-purpose')).toBeNull();
  });

  it('shows title and purpose in the history', async () => {
    state.data.requests = [request('REQ-9', { status: 'succeeded', title: '終わった件名', purpose: '終わった用途', reason: '' })];
    await render();
    const row = root.querySelector('tr[data-select-request="REQ-9"]');
    expect(row.querySelector('.request-title').textContent).toBe('終わった件名');
    expect(row.querySelector('.request-purpose').textContent).toBe('用途: 終わった用途');
  });

  it('marks hidden characters in the title', async () => {
    state.data.requests = [request('REQ-1', { title: 'ok‮evil' })];
    state.selectedRequestId = 'REQ-1';
    await render();
    expect(root.querySelector('.approval-hidden-field-warning')).not.toBeNull();
    expect(root.querySelector('.approval-title').textContent).toContain('<U+202E>');
  });
});
