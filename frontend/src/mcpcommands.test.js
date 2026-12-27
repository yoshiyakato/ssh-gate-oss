import { describe, it, expect } from 'vitest';
import { mergeI18n } from './model.js';
import {
  MCPCMD_I18N,
  MCP_SERVER_KEY,
  claudeMcpAddCommand,
  connectURL,
  mcpEndpoint,
  normalizeGraceMinutes,
  posixQuote,
  powershellQuote,
  tokenKinds,
  tokenPrintCommand,
  tokenPrintCommands,
} from './mcpcommands.js';

const LAN = { localURL: 'http://127.0.0.1:8797/mcp', lanURL: 'http://192.0.2.5:8797/mcp', lanReachable: true, bearerEnabled: true };

describe('MCPCMD_I18N', () => {
  it('has the same keys in both languages and merges', () => {
    expect(Object.keys(MCPCMD_I18N.ja).sort()).toEqual(Object.keys(MCPCMD_I18N.en).sort());
    expect(() => mergeI18n(MCPCMD_I18N)).not.toThrow();
    expect(Object.keys(MCPCMD_I18N.ja).every((key) => key.startsWith('mcpcmd.'))).toBe(true);
  });
});

describe('claudeMcpAddCommand', () => {
  it('uses the LAN URL (this machine\'s IP) when reachable', () => {
    expect(connectURL(LAN)).toBe('http://192.0.2.5:8797/mcp');
    expect(claudeMcpAddCommand(LAN, 'abc123', '<t>'))
      .toBe('claude mcp add --transport http ssh-gate http://192.0.2.5:8797/mcp --header "Authorization: Bearer abc123"');
  });

  it('falls back to the local URL and the placeholder', () => {
    const mcp = { ...LAN, lanReachable: false };
    expect(connectURL(mcp)).toBe('http://127.0.0.1:8797/mcp');
    expect(claudeMcpAddCommand(mcp, '', '<token>')).toContain('http://127.0.0.1:8797/mcp --header "Authorization: Bearer <token>"');
  });

  it('leaves the header out without Bearer', () => {
    expect(claudeMcpAddCommand({ port: 8787 }, '', '<t>')).toBe('claude mcp add --transport http ssh-gate http://127.0.0.1:8787/mcp');
    expect(MCP_SERVER_KEY).toBe('ssh-gate');
    expect(mcpEndpoint({})).toBe('http://127.0.0.1:8787/mcp');
  });
});

describe('quoting', () => {
  it('quotes for POSIX shells only when needed', () => {
    expect(posixQuote('/usr/local/bin/ssh-gate')).toBe('/usr/local/bin/ssh-gate');
    expect(posixQuote('/a b/c')).toBe("'/a b/c'");
    expect(posixQuote("it's")).toBe("'it'\\''s'");
    expect(posixQuote('$(rm -rf ~)')).toBe("'$(rm -rf ~)'");
    expect(posixQuote('')).toBe("''");
  });

  it('quotes for PowerShell', () => {
    expect(powershellQuote("C:\\Program Files\\ssh-gate\\ssh-gate.exe")).toBe("'C:\\Program Files\\ssh-gate\\ssh-gate.exe'");
    expect(powershellQuote("o'neil")).toBe("'o''neil'");
  });
});

describe('tokenPrintCommands', () => {
  const host = { hostOS: 'windows', cliPath: 'C:\\Tools\\ssh-gate.exe', dataDir: 'C:\\Users\\me\\AppData\\Roaming\\ssh-gate' };

  it('puts this machine first with its binary and data directory', () => {
    const rows = tokenPrintCommands(host, 'shared');
    expect(rows.map((r) => [r.os, r.current])).toEqual([['windows', true], ['darwin', false], ['linux', false]]);
    expect(rows[0].command).toBe("& 'C:\\Tools\\ssh-gate.exe' --data-dir 'C:\\Users\\me\\AppData\\Roaming\\ssh-gate' --print-mcp-token | Write-Output");
    expect(rows[1].command).toBe('/Applications/ssh-gate.app/Contents/MacOS/ssh-gate --print-mcp-token');
    expect(rows[2].command).toBe('ssh-gate --print-mcp-token');
  });

  it('builds the agent and admin variants', () => {
    expect(tokenPrintCommand('linux', { hostOS: 'linux', cliPath: '/usr/bin/ssh-gate', dataDir: '/var/lib/ssh-gate' }, 'agent', 'my agent'))
      .toBe("/usr/bin/ssh-gate --data-dir /var/lib/ssh-gate --issue-agent-token 'my agent'");
    expect(tokenPrintCommand('linux', {}, 'admin')).toBe('ssh-gate --print-admin-token');
  });

  it('keeps the usual order for an unknown OS', () => {
    expect(tokenPrintCommands({ hostOS: 'freebsd' }, 'shared').map((r) => r.os)).toEqual(['darwin', 'linux', 'windows']);
  });

  it('offers the admin token only in the headless build', () => {
    expect(tokenKinds({})).toEqual(['shared']);
    expect(tokenKinds({ headless: true })).toEqual(['shared', 'admin']);
  });
});

describe('normalizeGraceMinutes', () => {
  it('reads the form value', () => {
    expect(normalizeGraceMinutes('')).toBe(10);
    expect(normalizeGraceMinutes('0')).toBe(0);
    expect(normalizeGraceMinutes('15')).toBe(15);
    expect(normalizeGraceMinutes('-3')).toBe(10);
    expect(normalizeGraceMinutes('abc')).toBe(10);
    expect(normalizeGraceMinutes('99999')).toBe(1440);
  });
});
