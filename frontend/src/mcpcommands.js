// mcpcommands.js — u01 (docs/spec/phase9-ux.md): the command lines the
// settings page offers to copy, in the GUI and in the Web admin (headless)
// alike, since both render this same frontend.
//
//   - claudeMcpAddCommand: `claude mcp add --transport http ssh-gete <URL>
//     --header "Authorization: Bearer <token>"`, ready to paste.
//   - tokenPrintCommands: how to show a token on the machine ssh-gete runs
//     on (macOS / Linux / Windows), using the backend's cliPath / dataDir /
//     hostOS hints (MCPSettings, token_ux.go).
//
// Pure functions only (no DOM, no Wails), so both main.js (HTML strings) and
// agents.js (DOM) use them and the tests need no mocks.

// The mcpServers key written to ~/.claude.json and the name given to
// `claude mcp add`.
export const MCP_SERVER_KEY = 'ssh-gete';

export const MCPCMD_I18N = {
  ja: {
    'mcpcmd.cardTitle': 'エージェントをつなぐ',
    'mcpcmd.addTitle': 'Claude Code に登録するコマンド',
    'mcpcmd.addHelp': 'そのまま端末に貼って実行します。既に登録済みなら先に claude mcp remove ssh-gete を実行してください。登録後は Claude Code で /mcp から再接続します。',
    'mcpcmd.addLocalOnly': 'この URL はこの端末からだけ届きます。別の端末から使うには待受アドレスを 0.0.0.0 にし、Bearer を有効にしてください。',
    'mcpcmd.addPlaceholderNote': '{placeholder} は、下の「トークンを端末に表示」のコマンドで出した値に置き換えてください。',
    'mcpcmd.printTitle': 'トークンをこの端末の端末（ターミナル）に表示',
    'mcpcmd.printHelp': 'ssh-gete が動いている端末で実行します。起動したままで使えます。',
    'mcpcmd.kind.shared': '共有 Bearer トークン（管理者用・全エージェント共通）',
    'mcpcmd.kind.admin': 'Web 管理画面の管理トークン',
    'mcpcmd.kind.agent': 'エージェントトークン（実行すると作り直します。前のトークンは猶予の間だけ使えます）',
    'mcpcmd.os.darwin': 'macOS',
    'mcpcmd.os.linux': 'Linux',
    'mcpcmd.os.windows': 'Windows (PowerShell)',
    'mcpcmd.thisHost': 'この端末',
    'mcpcmd.copy': 'コマンドをコピー',
    'mcpcmd.copied': 'コマンドをコピーしました',
    'mcpcmd.agentPlaceholder': '<エージェント名>',
    'mcpcmd.grace': '作り直し後の旧トークン猶予（分・0 で無効）',
    'mcpcmd.graceUntil': '前の共有トークンは {time} まで使えます（猶予中）。それまでにエージェントの設定を差し替えてください。',
    'mcpcmd.graceLeak': '共有トークンを発行し直しても、前のトークンは猶予の間まだ使えます。漏れたトークンをすぐに止めるには、先に猶予を 0 にして保存してから発行し直してください（エージェントトークンは「失効」ですぐ止まります）。',
  },
  en: {
    'mcpcmd.cardTitle': 'Connect an agent',
    'mcpcmd.addTitle': 'Command to register with Claude Code',
    'mcpcmd.addHelp': 'Paste it into a terminal and run it. If ssh-gete is already registered, run claude mcp remove ssh-gete first. Then reconnect from /mcp in Claude Code.',
    'mcpcmd.addLocalOnly': 'This URL works only from this machine. To use it from another one, listen on 0.0.0.0 and enable Bearer.',
    'mcpcmd.addPlaceholderNote': 'Replace {placeholder} with the value printed by the "Show the token" command below.',
    'mcpcmd.printTitle': 'Show a token in a terminal on this machine',
    'mcpcmd.printHelp': 'Run it on the machine where ssh-gete runs. It works while ssh-gete is running.',
    'mcpcmd.kind.shared': 'Shared Bearer token (admin, shared by all agents)',
    'mcpcmd.kind.admin': 'Web admin token',
    'mcpcmd.kind.agent': 'Agent token (running it re-issues the token; the previous one works only during the grace period)',
    'mcpcmd.os.darwin': 'macOS',
    'mcpcmd.os.linux': 'Linux',
    'mcpcmd.os.windows': 'Windows (PowerShell)',
    'mcpcmd.thisHost': 'this machine',
    'mcpcmd.copy': 'Copy command',
    'mcpcmd.copied': 'Command copied',
    'mcpcmd.agentPlaceholder': '<agent name>',
    'mcpcmd.grace': 'Grace for the replaced token (minutes, 0 = off)',
    'mcpcmd.graceUntil': 'The previous shared token works until {time} (grace period). Update your agents before then.',
    'mcpcmd.graceLeak': 'Re-issuing the shared token leaves the previous one usable during the grace period. To cut off a leaked token at once, set the grace to 0 and save before re-issuing (agent tokens stop at once with Revoke).',
  },
};

export function mcpEndpoint(mcp) {
  const settings = mcp ?? {};
  return settings.localURL || `http://127.0.0.1:${settings.port || 8787}${settings.mcpPath || '/mcp'}`;
}

// connectURL is the URL an agent should use: the LAN one (this machine's
// IP) when the listener is reachable from the LAN, else the local one.
export function connectURL(mcp) {
  const settings = mcp ?? {};
  return settings.lanReachable && settings.lanURL ? settings.lanURL : mcpEndpoint(settings);
}

// claudeMcpAddCommand is the one-line registration. With Bearer on (or a
// token given) the Authorization header is added; without a token the
// placeholder keeps the shape.
export function claudeMcpAddCommand(mcp, token, placeholder) {
  const settings = mcp ?? {};
  const parts = ['claude mcp add --transport http', MCP_SERVER_KEY, connectURL(settings)];
  if (settings.bearerEnabled || token) {
    parts.push(`--header "Authorization: Bearer ${token || placeholder}"`);
  }
  return parts.join(' ');
}

const POSIX_SAFE = /^[A-Za-z0-9_./:=@%+-]+$/;

export function posixQuote(value) {
  const s = String(value ?? '');
  if (s && POSIX_SAFE.test(s)) return s;
  return `'${s.replaceAll("'", "'\\''")}'`;
}

export function powershellQuote(value) {
  return `'${String(value ?? '').replaceAll("'", "''")}'`;
}

// Where ssh-gete usually is when this page cannot know (other OSes).
const DEFAULT_EXE = {
  darwin: '/Applications/ssh-gete.app/Contents/MacOS/ssh-gete',
  linux: 'ssh-gete',
  windows: 'ssh-gete.exe',
};

const OS_ORDER = ['darwin', 'linux', 'windows'];

function tokenFlag(kind, agentName) {
  if (kind === 'agent') return ['--issue-agent-token', agentName];
  if (kind === 'admin') return ['--print-admin-token'];
  return ['--print-mcp-token'];
}

// tokenPrintCommand is the command for one OS. On the host OS it uses the
// running binary and its data directory; elsewhere the usual install path.
export function tokenPrintCommand(os, mcp, kind, agentName = '') {
  const settings = mcp ?? {};
  const host = settings.hostOS === os;
  const exe = host && settings.cliPath ? settings.cliPath : DEFAULT_EXE[os] ?? 'ssh-gete';
  const args = [];
  if (host && settings.dataDir) args.push('--data-dir', settings.dataDir);
  args.push(...tokenFlag(kind, agentName));
  if (os === 'windows') {
    // A pipe makes PowerShell wait for the GUI binary and show its output.
    const quoted = args.map((a) => (a.startsWith('--') ? a : powershellQuote(a)));
    return `& ${powershellQuote(exe)} ${quoted.join(' ')} | Write-Output`;
  }
  return [posixQuote(exe), ...args.map(posixQuote)].join(' ');
}

// tokenPrintCommands lists macOS / Linux / Windows, this machine's OS first.
export function tokenPrintCommands(mcp, kind, agentName = '') {
  const hostOS = mcp?.hostOS ?? '';
  const order = OS_ORDER.includes(hostOS) ? [hostOS, ...OS_ORDER.filter((os) => os !== hostOS)] : OS_ORDER;
  return order.map((os) => ({ os, current: os === hostOS, command: tokenPrintCommand(os, mcp, kind, agentName) }));
}

// tokenKinds is which tokens the page offers to show: the admin token only
// for the headless (Web admin) build, where it exists.
export function tokenKinds(mcp) {
  return mcp?.headless ? ['shared', 'admin'] : ['shared'];
}

// normalizeGraceMinutes reads the form value: empty means the default.
export function normalizeGraceMinutes(value, fallback = 10) {
  const text = String(value ?? '').trim();
  if (text === '') return fallback;
  const n = Math.floor(Number(text));
  if (!Number.isFinite(n) || n < 0) return fallback;
  return Math.min(n, 1440);
}
