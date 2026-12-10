// Shared UI pieces: the animated logo, icons, screen-reader announcements,
// sounds and a small accessible dialog.
import { esc } from './fmt.js';

let uid = 0;

// Inline (animatable) version of build/appicon.svg.
export function logo(cls = '') {
  const id = `g${++uid}`;
  return `<svg class="glogo ${cls}" viewBox="0 0 256 256" aria-hidden="true" focusable="false">
  <defs>
    <linearGradient id="${id}bg" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#2A1E4A"/><stop offset="1" stop-color="#0D0F1A"/></linearGradient>
    <linearGradient id="${id}box" x1="0" y1="0" x2=".9" y2="1"><stop offset="0" stop-color="#FFC04D"/><stop offset=".55" stop-color="#FF8A3D"/><stop offset="1" stop-color="#F2513A"/></linearGradient>
    <linearGradient id="${id}lid" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stop-color="#FFE08A"/><stop offset="1" stop-color="#FFB547"/></linearGradient>
    <linearGradient id="${id}cr" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#6CFFD2"/><stop offset="1" stop-color="#18C79A"/></linearGradient>
    <radialGradient id="${id}gl" cx=".72" cy=".28" r=".6"><stop offset="0" stop-color="#7C5CFF" stop-opacity=".55"/><stop offset="1" stop-color="#7C5CFF" stop-opacity="0"/></radialGradient>
    <mask id="${id}bite" maskUnits="userSpaceOnUse" x="0" y="0" width="256" height="256">
      <rect width="256" height="256" fill="#fff"/><circle cx="196" cy="70" r="27" fill="#000"/><circle cx="170" cy="60" r="17" fill="#000"/><circle cx="207" cy="98" r="17" fill="#000"/>
    </mask>
  </defs>
  <rect x="8" y="8" width="240" height="240" rx="58" fill="url(#${id}bg)"/>
  <rect x="8" y="8" width="240" height="240" rx="58" fill="url(#${id}gl)"/>
  <rect x="8.5" y="8.5" width="239" height="239" rx="57.5" fill="none" stroke="#fff" stroke-opacity=".08"/>
  <g class="box" mask="url(#${id}bite)">
    <rect x="50" y="62" width="156" height="150" rx="26" fill="url(#${id}box)"/>
    <rect x="50" y="62" width="156" height="34" rx="26" fill="url(#${id}lid)"/><rect x="50" y="80" width="156" height="16" fill="url(#${id}lid)"/>
    <g fill="#7A2E14" fill-opacity=".55">
      <rect x="118" y="100" width="10" height="7" rx="2"/><rect x="128" y="111" width="10" height="7" rx="2"/><rect x="118" y="122" width="10" height="7" rx="2"/>
      <rect x="128" y="133" width="10" height="7" rx="2"/><rect x="118" y="144" width="10" height="7" rx="2"/><rect x="128" y="155" width="10" height="7" rx="2"/>
      <rect x="118" y="166" width="10" height="7" rx="2"/><rect x="128" y="177" width="10" height="7" rx="2"/><rect x="118" y="188" width="10" height="7" rx="2"/>
    </g>
    <rect x="115" y="70" width="26" height="30" rx="8" fill="#7A2E14" fill-opacity=".85"/><rect x="122" y="77" width="12" height="16" rx="4" fill="#FFD27A"/>
  </g>
  <rect class="crumb c1" x="200" y="40" width="20" height="20" rx="5" fill="url(#${id}cr)" transform="rotate(18 210 50)"/>
  <rect class="crumb c2" x="223" y="74" width="13" height="13" rx="3.5" fill="url(#${id}cr)" opacity=".9"/>
  <rect class="crumb c3" x="178" y="24" width="10" height="10" rx="3" fill="url(#${id}cr)" opacity=".75"/>
</svg>`;
}

const P = {
  folder: '<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>',
  open: '<path d="M14 3h7v7"/><path d="M10 14 21 3"/><path d="M21 14v5a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5"/>',
  check: '<path d="M20 6 9 17l-5-5"/>',
  x: '<path d="M18 6 6 18M6 6l12 12"/>',
  alert: '<path d="M12 9v4"/><path d="M12 17h.01"/><path d="M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0z"/>',
  info: '<circle cx="12" cy="12" r="9"/><path d="M12 16v-4"/><path d="M12 8h.01"/>',
  lock: '<rect x="4" y="11" width="16" height="10" rx="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/>',
  pause: '<rect x="6" y="5" width="4" height="14" rx="1"/><rect x="14" y="5" width="4" height="14" rx="1"/>',
  play: '<path d="M7 4v16l13-8z"/>',
  stop: '<rect x="6" y="6" width="12" height="12" rx="2"/>',
  back: '<path d="M15 18l-6-6 6-6"/>',
  refresh: '<path d="M21 12a9 9 0 1 1-3-6.7L21 8"/><path d="M21 3v5h-5"/>',
  eye: '<path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12z"/><circle cx="12" cy="12" r="3"/>',
  resume: '<path d="M12 3a9 9 0 1 0 9 9"/><path d="M21 3v6h-6"/><path d="M10 9l5 3-5 3z"/>',
  bolt: '<path d="M13 2 3 14h9l-1 8 10-12h-9z"/>',
  file: '<path d="M14 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V9z"/><path d="M14 3v6h6"/>',
};

export function icon(name) {
  return `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">${P[name] || ''}</svg>`;
}

// --- screen reader announcements -------------------------------------------
let sayTimer;
export function say(msg, urgent = false) {
  const el = document.getElementById(urgent ? 'shout' : 'say');
  el.textContent = '';
  clearTimeout(sayTimer);
  // a fresh text node after a tick makes screen readers repeat identical text
  sayTimer = setTimeout(() => { el.textContent = msg; }, 60);
}

// --- views -------------------------------------------------------------------
export function show(html, focusSel = 'h1') {
  const view = document.getElementById('view');
  view.classList.remove('enter');
  view.innerHTML = `<div class="wrap">${html}</div>`;
  void view.offsetWidth;
  view.classList.add('enter');
  view.scrollTop = 0;
  const f = focusSel && view.querySelector(focusSel);
  if (f) {
    if (!f.hasAttribute('tabindex') && !/^(BUTTON|INPUT|A)$/.test(f.tagName)) f.setAttribute('tabindex', '-1');
    requestAnimationFrame(() => f.focus({ preventScroll: true }));
  }
  return view;
}

export const $ = (sel, root = document) => root.querySelector(sel);

// --- sounds --------------------------------------------------------------------
let audio;
let soundOn = localStorage.getItem('gobble.sound') !== 'off';
export function soundEnabled() { return soundOn; }
export function setSound(on) {
  soundOn = on;
  try { localStorage.setItem('gobble.sound', on ? 'on' : 'off'); } catch { /* ignore */ }
}

function tone(freq, start, dur, gain = 0.07, type = 'sine') {
  const o = audio.createOscillator(), g = audio.createGain();
  o.type = type;
  o.frequency.value = freq;
  g.gain.setValueAtTime(0, audio.currentTime + start);
  g.gain.linearRampToValueAtTime(gain, audio.currentTime + start + 0.02);
  g.gain.exponentialRampToValueAtTime(0.0001, audio.currentTime + start + dur);
  o.connect(g).connect(audio.destination);
  o.start(audio.currentTime + start);
  o.stop(audio.currentTime + start + dur + 0.05);
}

export function chime(kind) {
  if (!soundOn) return;
  try {
    audio ||= new (window.AudioContext || window.webkitAudioContext)();
    if (kind === 'done') { tone(523.25, 0, 0.35); tone(659.25, 0.12, 0.35); tone(783.99, 0.24, 0.6); }
    else if (kind === 'error') { tone(392, 0, 0.3, 0.06, 'triangle'); tone(311.13, 0.18, 0.5, 0.06, 'triangle'); }
    else if (kind === 'start') { tone(659.25, 0, 0.18, 0.04); tone(880, 0.08, 0.25, 0.04); }
  } catch { /* no audio */ }
}

// --- dialog --------------------------------------------------------------------
export function dialog({ title, body, actions }) {
  return new Promise((resolve) => {
    const root = document.getElementById('modal');
    const prev = document.activeElement;
    root.innerHTML = `<div class="scrim"><div class="dialog" role="dialog" aria-modal="true" aria-labelledby="dlg-t" aria-describedby="dlg-b">
      <h2 id="dlg-t">${esc(title)}</h2><p id="dlg-b">${body}</p>
      <div class="actions">${actions.map((a, i) => `<button class="btn ${a.cls || ''}" data-i="${i}" type="button">${esc(a.label)}</button>`).join('')}</div>
    </div></div>`;
    const dlg = root.querySelector('.dialog');
    const btns = [...dlg.querySelectorAll('button')];
    const close = (v) => {
      root.innerHTML = '';
      document.removeEventListener('keydown', onKey, true);
      if (prev && prev.focus) prev.focus();
      resolve(v);
    };
    const onKey = (e) => {
      if (e.key === 'Escape') { e.preventDefault(); close(null); }
      if (e.key === 'Tab') { // keep focus inside the dialog
        const i = btns.indexOf(document.activeElement);
        if (e.shiftKey && i <= 0) { e.preventDefault(); btns[btns.length - 1].focus(); }
        else if (!e.shiftKey && i === btns.length - 1) { e.preventDefault(); btns[0].focus(); }
      }
    };
    document.addEventListener('keydown', onKey, true);
    btns.forEach((b) => b.addEventListener('click', () => close(actions[+b.dataset.i].value)));
    btns[0].focus();
  });
}
