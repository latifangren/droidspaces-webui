// Client-side mirrors of the server validators in
// internal/runner/convert.go (ValidateCpusetCPUs / ValidatePortForwards),
// so bad input is caught before submit instead of after a full round trip.
// The server stays authoritative; keep the rules in sync.

const cpusetRegex = /^\d+(-\d+)?(,\d+(-\d+)?)*$/;

/** Returns an error message, or null when the cpuset list is valid. */
export function validateCpusetCpus(value: string): string | null {
  const s = value.trim();
  if (s === '') return null;
  if (!cpusetRegex.test(s)) {
    return `Invalid CPU pinning "${s}": use CPU numbers and ranges such as 0-3,6 (no spaces).`;
  }
  for (const part of s.split(',')) {
    const dash = part.indexOf('-');
    if (dash !== -1) {
      const lo = Number(part.slice(0, dash));
      const hi = Number(part.slice(dash + 1));
      if (!Number.isSafeInteger(lo) || !Number.isSafeInteger(hi) || lo > hi) {
        return `Invalid CPU pinning "${s}": range ${part} starts after it ends.`;
      }
    }
  }
  return null;
}

const portForwardRegex = /^(\d+(-\d+)?)(:(\d+(-\d+)?))?(\/(tcp|udp|tcp6|udp6))?$/;

function portSpan(side: string): number {
  const dash = side.indexOf('-');
  if (dash === -1) return 1;
  return Number(side.slice(dash + 1)) - Number(side.slice(0, dash)) + 1;
}

/** Returns an error message, or null when every port forward is valid. */
export function validatePortForwards(ports: string[]): string | null {
  for (const raw of ports) {
    const p = raw.trim();
    if (p === '') continue;
    const m = portForwardRegex.exec(p);
    if (!m) {
      return `Invalid port forward "${p}": use HOST[:CONTAINER][/tcp|udp|tcp6|udp6].`;
    }
    for (const side of [m[1], m[4]]) {
      if (!side) continue;
      const dash = side.indexOf('-');
      const lo = Number(dash === -1 ? side : side.slice(0, dash));
      if (lo < 1 || lo > 65535) {
        return `Invalid port forward "${p}": port out of range.`;
      }
      if (dash !== -1) {
        const hi = Number(side.slice(dash + 1));
        if (hi < lo || hi > 65535) {
          return `Invalid port forward "${p}": bad port range.`;
        }
      }
    }
    if (m[4] && portSpan(m[1]) !== portSpan(m[4])) {
      return `Invalid port forward "${p}": host and container ranges differ in size.`;
    }
  }
  return null;
}
