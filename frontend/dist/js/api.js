// Thin wrapper around the Go methods Wails exposes on window.go.core.App,
// plus its event bus.
export async function ready() {
  const t0 = performance.now();
  while (!(window.go && window.go.core && window.go.core.App && window.runtime)) {
    if (performance.now() - t0 > 10000) throw new Error('Backend did not start');
    await new Promise((r) => setTimeout(r, 25));
  }
}

export const api = new Proxy({}, {
  get: (_, name) => (...args) => window.go.core.App[name](...args),
});

export function on(event, cb) {
  const off = window.runtime.EventsOn(event, cb);
  return typeof off === 'function' ? off : () => window.runtime.EventsOff(event);
}

export function setTitle(t) {
  try { window.runtime.WindowSetTitle && window.runtime.WindowSetTitle(t); } catch { /* dev server */ }
  document.title = t;
}
