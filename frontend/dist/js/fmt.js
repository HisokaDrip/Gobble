// Formatting helpers. Sizes use binary units like Windows Explorer does.
export function bytes(n, digits = 1) {
  if (n == null || isNaN(n)) return '—';
  const neg = n < 0;
  n = Math.abs(n);
  const u = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  const s = i === 0 ? String(Math.round(n)) : n.toFixed(n >= 100 ? 0 : digits);
  return (neg ? '-' : '') + s + ' ' + u[i];
}

// Spoken form for screen readers: "70.2 gigabytes".
export function bytesSpoken(n) {
  const t = bytes(n);
  return t.replace(/ KB$/, ' kilobytes').replace(/ MB$/, ' megabytes').replace(/ GB$/, ' gigabytes').replace(/ TB$/, ' terabytes').replace(/ B$/, ' bytes');
}

export function duration(sec) {
  if (sec == null || sec < 0 || !isFinite(sec)) return '—';
  sec = Math.round(sec);
  if (sec < 60) return `${Math.max(sec, 1)} s`;
  const m = Math.floor(sec / 60), s = sec % 60;
  if (m < 60) return s && m < 10 ? `${m} min ${s} s` : `${m} min`;
  const h = Math.floor(m / 60);
  return `${h} h ${m % 60} min`;
}

export function durationSpoken(sec) {
  if (sec == null || sec < 0 || !isFinite(sec)) return '';
  sec = Math.round(sec);
  if (sec < 60) return 'less than a minute';
  const m = Math.round(sec / 60);
  if (m < 60) return `about ${m} minute${m === 1 ? '' : 's'}`;
  const h = Math.floor(m / 60), r = m % 60;
  return `about ${h} hour${h === 1 ? '' : 's'}${r ? ` ${r} minutes` : ''}`;
}

export function plural(n, one, many = one + 's') {
  return `${Number(n).toLocaleString()} ${n === 1 ? one : many}`;
}

export function esc(s) {
  return String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

export function pct(done, total) {
  if (!total) return 0;
  return Math.max(0, Math.min(100, (done / total) * 100));
}
