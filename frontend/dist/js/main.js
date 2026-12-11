import { ready, api, on, setTitle } from './api.js';
import { bytes, bytesSpoken, duration, durationSpoken, plural, esc, pct } from './fmt.js';
import { logo, icon, say, show, $, chime, dialog, soundEnabled, setSound } from './ui.js';

const S = {
  path: '',
  info: null,
  outDir: '',
  password: '',
  gobble: true,
  verify: true,
  allowStreaming: false,
  deleteArchive: false,
  running: false,
  kind: '',
  lastTenth: -1,
  lastPhase: '',
  spark: [],
  startFree: 0,
};

const GOBBLE_STRATS = ['punch', 'truncate', 'volumes'];

// --- Home ----------------------------------------------------------------------
function home() {
  setTitle('Gobble');
  S.info = null;
  show(`
    <section class="home" aria-labelledby="home-h">
      <div>
        <div class="drop" id="drop" style="--wails-drop-target: drop">
          <div class="hero-logo">${logo()}</div>
          <h1 id="home-h">Extract big archives with <em>less free space</em></h1>
          <p class="sub">Gobble unpacks a .zip or .rar and deletes each part of the archive as soon as it's safely extracted. A 50 GB archive that unpacks to 70 GB needs about 20 GB free instead of 70.</p>
          <button class="btn primary lg" id="pick" type="button">${icon('folder')}Choose an archive<span class="shine"></span><kbd aria-hidden="true">Ctrl+O</kbd></button>
          <p class="hint" aria-hidden="true">or drag it here</p>
        </div>
        <ol class="how" aria-label="How it works">
          <li><b>Checks first</b>It tests the whole archive before deleting anything. If it's damaged, nothing is touched.</li>
          <li><b>Extracts and eats</b>Each file is written and verified, then its piece of the archive is freed.</li>
          <li><b>Picks up again</b>Interrupted? Open the zip again and it continues where it stopped.</li>
        </ol>
      </div>
    </section>`, '#home-h');
  $('#pick').addEventListener('click', pick);
}

async function pick() {
  if (S.running) return;
  const p = await api.PickArchive();
  if (p) analyze(p);
}

// --- Analyze -------------------------------------------------------------------
async function analyze(path, { keepOptions = false } = {}) {
  if (S.running) return;
  if (path !== S.path) {
    S.password = '';
    if (!keepOptions) S.outDir = '';
  }
  S.path = path;
  show(`<div class="card result" aria-busy="true"><div class="spinner" aria-hidden="true"></div><h1>Reading the archive…</h1><p class="sum">${esc(baseName(path))}</p></div>`);
  say('Reading the archive');
  const res = await api.Analyze(path, S.password, S.outDir);
  if (res.error) {
    S.info = null;
    if (res.error.kind === 'password') {
      // A rar with encrypted names: ask for the password first.
      return passwordFirst(res.error);
    }
    return errorView(res.error, { fromAnalyze: true });
  }
  S.info = res.info;
  S.outDir = res.info.outDir;
  if (!keepOptions) {
    S.gobble = GOBBLE_STRATS.includes(res.info.plan.strategy);
    S.verify = true;
    S.allowStreaming = false;
    S.deleteArchive = false;
  }
  if (res.info.needPassword) return passwordFirst();
  plan();
}

function passwordFirst(err) {
  show(`
    <div class="card">
      <div class="arc-head">
        <div class="ficon rar" aria-hidden="true">${icon('lock')}</div>
        <div><h1 id="pw-h">${esc(baseName(S.path))}</h1><p>This archive is locked. Enter its password to see what's inside.</p></div>
      </div>
      <form id="pwf" class="field" style="margin-top:18px">
        <label for="pw">Password</label>
        <div class="inrow">
          <input class="input" id="pw" type="password" autocomplete="off" spellcheck="false" ${err && S.password ? 'aria-invalid="true" aria-describedby="pw-err"' : ''}>
          <button class="btn primary" type="submit">Unlock</button>
        </div>
        ${err && S.password ? `<p id="pw-err" style="color:var(--bad);margin:8px 0 0">That password didn't work. Try again.</p>` : ''}
      </form>
      <div class="actions"><button class="btn ghost" id="back" type="button">${icon('back')}Choose another archive</button></div>
    </div>`, '#pw');
  if (err && S.password) say("That password didn't work", true);
  $('#pwf').addEventListener('submit', (e) => {
    e.preventDefault();
    S.password = $('#pw').value;
    if (S.password) analyze(S.path, { keepOptions: true });
  });
  $('#back').addEventListener('click', home);
}

// --- Plan ----------------------------------------------------------------------
function verdict(info) {
  const p = info.plan;
  const gob = S.gobble && GOBBLE_STRATS.includes(p.strategy);
  const need = gob ? p.gobbleNeed + p.margin : p.normalNeed + p.margin;
  const fits = gob ? p.fitsGobble : p.fitsNormal;
  const drive = driveName(info);
  if (info.resume) {
    const r = info.resume;
    return {
      cls: 'info', fits: true, icon: 'resume',
      text: `You stopped half-way through this archive. <b>${plural(r.doneFiles, 'file')} of ${r.files.toLocaleString()}</b> (${bytes(r.doneBytes)} of ${bytes(r.total)}) are already extracted. Gobble will continue with the rest.`,
    };
  }
  if (p.strategy === 'other-drive') {
    return fits
      ? { cls: 'ok', fits, icon: 'check', text: `You're extracting to another drive (${drive}), which has <b>${bytes(p.free)}</b> free. That's enough for the <b>${bytes(p.normalNeed)}</b> of files.` }
      : { cls: 'bad', fits, icon: 'x', text: `The destination drive (${drive}) has <b>${bytes(p.free)}</b> free but the files need <b>${bytes(p.normalNeed)}</b>. Free up <b>${bytes(need - p.free)}</b> or extract to the archive's own drive so Gobble can eat the archive.` };
  }
  if (!gob) {
    return fits
      ? { cls: p.fitsGobble || p.strategy === 'normal' ? 'info' : 'ok', fits, icon: 'info', text: `${drive} has <b>${bytes(p.free)}</b> free, enough to extract the <b>${bytes(p.normalNeed)}</b> normally while keeping the archive.` }
      : { cls: 'bad', fits, icon: 'x', text: `${drive} has <b>${bytes(p.free)}</b> free but a normal extraction needs <b>${bytes(p.normalNeed)}</b>.${GOBBLE_STRATS.includes(p.strategy) ? ' Turn on <b>Eat the archive</b> below.' : ''}` };
  }
  if (!fits) {
    return { cls: 'bad', fits, icon: 'x', text: `Not enough space, even with Gobble. It needs about <b>${bytes(need)}</b> free on ${drive}, which has <b>${bytes(p.free)}</b>. Free up <b>${bytes(need - p.free)}</b>, then press Check again.` };
  }
  if (p.fitsNormal) {
    return { cls: 'ok', fits, icon: 'check', text: `Plenty of room: ${drive} has <b>${bytes(p.free)}</b> free. Gobble will still free the <b>${bytes(info.archiveBytes)}</b> archive as it goes, so you end up with just the files.` };
  }
  return {
    cls: 'ok', fits, icon: 'check',
    text: `A normal extract needs <b>${bytes(p.normalNeed)}</b>, but ${drive} only has <b>${bytes(p.free)}</b> free. Gobble needs about <b>${bytes(need)}</b>, so <b>it fits</b>.`,
  };
}

function driveName(info) {
  const r = info.drive && info.drive.root ? info.drive.root.replace(/\\$/, '') : '';
  return r ? `drive ${r}` : 'the drive';
}

function plan({ focus = '#plan-h', quiet = false, outError = '' } = {}) {
  const info = S.info;
  const p = info.plan;
  setTitle(`${info.name} – Gobble`);
  const canGobble = GOBBLE_STRATS.includes(p.strategy);
  const gob = S.gobble && canGobble;
  const v = verdict(info);
  const needStream = gob && p.needsStreaming && !info.resume;
  const startOk = v.fits && (!needStream || S.allowStreaming) && (!info.encrypted || S.password || info.resume) && !info.unsupported?.length && !outError;
  const multi = info.volumes && info.volumes.length > 1;
  const badges = [];
  if (multi) badges.push(`<span class="badge">${info.volumes.length} parts</span>`);
  if (info.solid) badges.push('<span class="badge">Solid</span>');
  if (info.encrypted) badges.push(`<span class="badge warn">${icon('lock')}Password</span>`);
  (info.methods || []).filter((m) => !['Store', 'Deflate', 'RAR'].includes(m)).forEach((m) => badges.push(`<span class="badge">${esc(m)}</span>`));

  const scale = Math.max(p.free, p.normalNeed, p.gobbleNeed + p.margin, 1) * 1.04;
  const w = (n) => `${Math.max(0, Math.min(100, (n / scale) * 100)).toFixed(2)}%`;
  const overNormal = Math.max(0, p.normalNeed - p.free);
  const notes = [];
  if (p.note) notes.push(esc(p.note));
  (info.warnings || []).forEach((x) => notes.push(esc(x)));
  if (gob && info.kind === 'rar') notes.push("If the PC turns off part-way, a rar can't be resumed: the files already extracted stay, but the parts already eaten are gone. Keep the PC on and plugged in.");
  if (info.outState === 'files' && !info.resume) notes.push(`The folder you're extracting to already has things in it. Any file in it with the same name as one in the archive will be replaced.`);
  if (info.unsupported?.length) notes.push(`Gobble can't read this compression: ${esc(info.unsupported.join(', '))}. Use 7-Zip for this one.`);

  const startLabel = info.resume ? 'Continue extracting' : gob ? 'Gobble it' : 'Extract';
  show(`
    <div class="card">
      <div class="arc-head">
        <div class="ficon ${info.kind}" aria-hidden="true">${info.kind.toUpperCase()}</div>
        <div>
          <h1 id="plan-h">${esc(info.name)}</h1>
          <p>${plural(info.files, 'file')}${info.dirs ? `, ${plural(info.dirs, 'folder')}` : ''} · ${bytes(info.archiveBytes)} archive · ${bytes(info.total)} when extracted</p>
          ${badges.length ? `<div class="badges">${badges.join('')}</div>` : ''}
        </div>
        <button class="btn ghost sm" id="other" type="button">${icon('back')}Choose another</button>
      </div>
    </div>

    <section class="card" aria-labelledby="space-h">
      <h2 id="space-h">Space check</h2>
      <p class="lead sr-only">How much free space this needs.</p>
      <div class="verdict ${v.cls}" id="verdict">${icon(v.icon)}<div>${v.text}</div></div>
      <div class="bars" aria-hidden="true">
        <span class="lbl">Free on ${esc(driveName(info))}</span>
        <div class="track"><div class="fill free" data-w="${w(p.free)}"></div></div>
        <span class="val">${bytes(p.free)}</span>
        ${p.strategy === 'other-drive' ? '' : `
        <span class="lbl">Normal extractor</span>
        <div class="track"><div class="fill normal" data-w="${w(Math.min(p.normalNeed, p.free))}"></div>${overNormal > 0 ? `<div class="fill over" style="left:${w(p.free)}" data-w="${w(overNormal)}"></div>` : ''}<div class="limit" style="left:${w(p.free)}"></div></div>
        <span class="val">${bytes(p.normalNeed)}</span>`}
        ${canGobble ? `
        <span class="lbl">With Gobble</span>
        <div class="track"><div class="fill gobble" data-w="${w(p.gobbleNeed + p.margin)}"></div><div class="limit" style="left:${w(p.free)}"></div></div>
        <span class="val">${bytes(p.gobbleNeed + p.margin)}</span>` : ''}
      </div>
      ${!v.fits ? `<div class="actions"><button class="btn" id="recheck" type="button">${icon('refresh')}Check again</button></div>` : ''}
    </section>

    <section class="card" aria-labelledby="opt-h">
      <h2 id="opt-h" class="sr-only">Options</h2>
      <div class="field">
        <label for="out">Extract to</label>
        <div class="inrow">
          <input class="input" id="out" type="text" spellcheck="false" autocomplete="off" value="${esc(S.outDir)}" title="${esc(S.outDir)}" aria-describedby="out-help${outError ? ' out-err' : ''}" ${outError ? 'aria-invalid="true"' : ''} ${info.resume ? 'readonly' : ''}>
          <button class="btn" id="chg" type="button" ${info.resume ? 'disabled' : ''}>${icon('folder')}Change…</button>
        </div>
        ${outError ? `<p id="out-err" class="field-err">${esc(outError)}</p>` : ''}
        <p id="out-help" class="field-help">${info.resume ? 'A stopped extraction carries on in the folder it started in.' : 'Type a folder and press Enter, or press Change to choose one. If the folder you choose already has things in it, the files go into a new folder named after the archive inside it.'}</p>
      </div>
      ${info.encrypted && !info.resume ? `
      <div class="field">
        <label for="pw">Password</label>
        <div class="inrow">
          <input class="input" id="pw" type="password" autocomplete="off" spellcheck="false" value="${esc(S.password)}">
          <button class="btn" id="showpw" type="button" aria-pressed="false">${icon('eye')}<span>Show</span></button>
        </div>
      </div>` : ''}
      ${canGobble && !info.resume ? `
      <label class="opt"><input type="checkbox" id="o-gobble" ${gob ? 'checked' : ''}>
        <b>Eat the archive while extracting</b>
        <small>Each piece of the archive is permanently deleted (not sent to the Recycle Bin) once its files are safely written. When it's done, only the extracted files are left.</small></label>` : ''}
      ${!gob && !info.resume ? `
      <label class="opt"><input type="checkbox" id="o-del" ${S.deleteArchive ? 'checked' : ''}>
        <b>Delete the archive when finished</b>
        <small>Only after every file has been extracted and checked.</small></label>` : ''}
      <label class="opt"><input type="checkbox" id="o-verify" ${S.verify ? 'checked' : ''}>
        <b>Check the whole archive first (recommended)</b>
        <small>Reads everything once before deleting anything, so a damaged download or wrong password is caught while the archive is still complete. Takes a bit longer.</small></label>
      ${needStream ? `
      <label class="opt"><input type="checkbox" id="o-stream" ${S.allowStreaming ? 'checked' : ''}>
        <b>Allow freeing inside very large files</b>
        <small>${plural(p.streamFiles, 'file is', 'files are')} bigger than the free space. Gobble can free a file's compressed data while writing it, but if the PC turns off during one of those files, that file is lost.</small></label>` : ''}
      ${notes.length ? `<div class="note" role="note">${notes.join('<br>')}</div>` : ''}
    </section>

    <div class="actions">
      <button class="btn primary lg" id="start" type="button" ${startOk ? '' : 'disabled aria-disabled="true"'}>${icon(info.resume ? 'resume' : 'bolt')}${startLabel}${startOk ? '<span class="shine"></span>' : ''}</button>
      <span class="spacer"></span>
      <button class="btn ghost" id="cancel" type="button">Back</button>
    </div>`, focus);

  requestAnimationFrame(() => document.querySelectorAll('.track .fill').forEach((f) => { f.style.width = f.dataset.w; }));
  if (!quiet) say(`${info.name}. ${info.files} files, ${bytesSpoken(info.archiveBytes)} archive, ${bytesSpoken(info.total)} when extracted. ${$('#verdict').textContent}`);

  $('#other').addEventListener('click', pick);
  $('#cancel').addEventListener('click', home);
  $('#recheck')?.addEventListener('click', () => analyze(S.path, { keepOptions: true }));
  $('#chg').addEventListener('click', async () => {
    const r = await api.PickFolder(S.outDir, info.path);
    if (r.error) return outFail(r.error, 'chg');
    if (r.path) setOutDir(r.path, 'chg');
  });
  const out = $('#out');
  const typed = () => {
    const v = out.value.trim();
    if (!v || v === S.outDir) return;
    api.CheckFolder(v).then((r) => (r.error ? outFail(r.error, 'out', v) : setOutDir(r.path, 'out')));
  };
  out.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') { e.preventDefault(); typed(); }
    if (e.key === 'Escape' && out.value !== S.outDir) { e.preventDefault(); out.value = S.outDir; }
  });
  out.addEventListener('blur', typed);
  $('#pw')?.addEventListener('input', (e) => {
    S.password = e.target.value;
    const ok = verdict(S.info).fits && (!needStream || S.allowStreaming) && !!S.password && !outError;
    $('#start').disabled = !ok;
  });
  $('#showpw')?.addEventListener('click', (e) => {
    const b = e.currentTarget, pw = $('#pw');
    const showing = pw.type === 'text';
    pw.type = showing ? 'password' : 'text';
    b.setAttribute('aria-pressed', String(!showing));
    b.querySelector('span').textContent = showing ? 'Show' : 'Hide';
  });
  const rerender = (focusId) => { plan({ focus: `#${focusId}`, quiet: true }); say($('#verdict').textContent); };
  $('#o-gobble')?.addEventListener('change', (e) => { S.gobble = e.target.checked; rerender('o-gobble'); });
  $('#o-del')?.addEventListener('change', (e) => { S.deleteArchive = e.target.checked; });
  $('#o-verify').addEventListener('change', (e) => { S.verify = e.target.checked; });
  $('#o-stream')?.addEventListener('change', (e) => { S.allowStreaming = e.target.checked; rerender('o-stream'); });
  $('#start').addEventListener('click', start);
}

async function start() {
  const info = S.info;
  if (!info) return;
  const gob = S.gobble && GOBBLE_STRATS.includes(info.plan.strategy);
  if (gob && !info.resume && !sessionStorage.getItem('gobble.ok')) {
    const go = await dialog({
      title: 'Eat this archive?',
      body: `Gobble will permanently delete <b>${esc(info.name)}</b> piece by piece as it extracts. It is not sent to the Recycle Bin. Your extracted files are only kept once they're complete and checked.`,
      actions: [{ label: 'Gobble it', value: true, cls: 'primary' }, { label: 'Cancel', value: false, cls: 'ghost' }],
    });
    if (!go) return;
    sessionStorage.setItem('gobble.ok', '1');
  }
  const started = await api.Start({
    archive: info.path,
    outDir: S.outDir,
    password: S.password,
    verify: S.verify,
    gobble: gob || !!info.resume,
    deleteArchive: !gob && S.deleteArchive,
    allowStreaming: S.allowStreaming,
  });
  if (started && started.error) return errorView(started.error);
  S.running = true;
  S.kind = info.kind;
  S.runVerify = S.verify && !info.resume;
  S.lastTenth = -1;
  S.lastPhase = '';
  S.spark = [];
  chime('start');
  runView(gob || !!info.resume);
}

// The output folder changed: check the space again for that drive and stay on
// the same control, instead of starting the page over.
let outSeq = 0;
async function setOutDir(dir, focusId) {
  const seq = ++outSeq;
  const prev = S.outDir;
  $('#out')?.setAttribute('aria-busy', 'true');
  const res = await api.Analyze(S.path, S.password, dir);
  if (seq !== outSeq || S.running) return;
  if (res.error) {
    S.outDir = prev;
    return outFail(res.error.msg ? `That folder can't be used: ${res.error.msg}.` : "That folder can't be used.", focusId, dir);
  }
  S.info = res.info;
  S.outDir = res.info.outDir;
  rerenderPlan(focusId);
  const warn = res.info.outState === 'files' ? ' This folder already has things in it; files with the same names will be replaced.' : '';
  say(`Extracting to ${S.outDir}. ${$('#verdict').textContent}${warn}`);
}

function outFail(msg, focusId, typedValue) {
  rerenderPlan(focusId, msg);
  if (typedValue !== undefined) $('#out').value = typedValue;
  say(msg, true);
}

// Re-render the plan keeping focus where the person is now (the change event
// fires as focus leaves the box, so that may already be another control).
function rerenderPlan(fallbackId, outError = '') {
  const active = document.activeElement && document.activeElement.id;
  const id = active && active !== 'view' && document.getElementById(active) ? active : fallbackId;
  plan({ focus: `#${id}`, quiet: true, outError });
}

// --- Running -------------------------------------------------------------------
function runView(gob) {
  const info = S.info;
  show(`
    <div class="run" id="run">
      <div class="card">
        <div class="run-top">
          ${logo('busy')}
          <div>
            <p class="phase" id="phase">Starting</p>
            <h1 id="run-h">${esc(info.name)}</h1>
            <p class="current" id="cur" aria-live="off">&nbsp;</p>
          </div>
        </div>
        <div class="pbar" role="progressbar" id="pbar" aria-labelledby="phase" aria-valuemin="0" aria-valuemax="100" aria-valuenow="0" aria-valuetext="Starting"><div class="pfill" id="pfill"></div></div>
        <div class="bigpct" id="pct" aria-hidden="true">0%</div>
      </div>

      <section class="card" aria-labelledby="disk-h">
        <h2 id="disk-h">On ${esc(driveName(info))}</h2>
        <div class="disk" aria-hidden="true">
          <div class="disk-bar"><div class="seg-arc" id="seg-arc"></div><div class="seg-out" id="seg-out"></div><div class="seg-free" id="seg-free"></div></div>
          <div class="legend"><span class="l-arc">Archive left</span><span class="l-out">Extracted</span><span class="l-free">Free space</span></div>
        </div>
        <canvas class="spark" id="spark" aria-hidden="true"></canvas>
        <p class="spark-cap" aria-hidden="true"><span>Free space over time</span><span>dashed line: free space at the start</span></p>
        <dl class="stats">
          <div class="arc"><dt>Archive left</dt><dd id="s-arc">—</dd></div>
          <div class="out"><dt>Extracted</dt><dd id="s-out">—</dd></div>
          <div><dt>Free space</dt><dd id="s-free">—</dd></div>
          <div><dt>Speed</dt><dd id="s-speed">—</dd></div>
          <div><dt>Time left</dt><dd id="s-eta">—</dd></div>
          <div><dt>Files</dt><dd id="s-files">—</dd></div>
        </dl>
      </section>

      <div class="actions">
        <button class="btn" id="pause" type="button" aria-pressed="false">${icon('pause')}<span>Pause</span></button>
        <button class="btn danger" id="stop" type="button">${icon('stop')}Stop</button>
        <span class="spacer"></span>
        <button class="btn ghost" id="say-now" type="button">Read progress</button>
      </div>
      <p class="spoken" id="spoken" aria-hidden="true"></p>
    </div>`, '#run-h');
  say(S.runVerify
    ? `Started. Step 1 checks the whole archive, step 2 ${gob ? 'extracts and eats it' : 'extracts it'}. Each step goes to 100 percent.`
    : (gob ? 'Started extracting and eating the archive.' : 'Started extracting.'));
  $('#pause').addEventListener('click', togglePause);
  $('#stop').addEventListener('click', stop);
  $('#say-now').addEventListener('click', readProgress);
}

// Read progress: through the screen reader if one is running, otherwise out
// loud with the Windows voice. The text also shows under the buttons.
async function readProgress() {
  const text = S.lastSpoken || 'Starting';
  const line = $('#spoken');
  if (line) {
    line.textContent = text;
    clearTimeout(S.spokenTimer);
    S.spokenTimer = setTimeout(() => { const l = $('#spoken'); if (l) l.textContent = ''; }, 12000);
  }
  let reader = false;
  try { reader = await api.ScreenReader(); } catch { /* old host */ }
  if (reader) return say(text, true);
  let spoke = false;
  try { spoke = await api.Speak(text); } catch { /* no voice */ }
  if (!spoke && 'speechSynthesis' in window) {
    try {
      speechSynthesis.cancel();
      speechSynthesis.speak(new SpeechSynthesisUtterance(text));
      spoke = true;
    } catch { /* no voices */ }
  }
  if (!spoke) say(text, true);
}

let paused = false;
async function togglePause() {
  paused = !paused;
  if (paused) await api.Pause(); else await api.Resume();
  const b = $('#pause');
  if (b) {
    b.setAttribute('aria-pressed', String(paused));
    b.innerHTML = paused ? `${icon('play')}<span>Resume</span>` : `${icon('pause')}<span>Pause</span>`;
  }
  $('#run')?.classList.toggle('paused', paused);
  say(paused ? 'Paused' : 'Resumed');
}

async function stop() {
  const rar = S.kind === 'rar' && S.gobble;
  const go = await dialog({
    title: 'Stop extracting?',
    body: rar
      ? "Files extracted so far are kept. A rar can't be resumed though: the parts of the archive already eaten are gone."
      : 'Files extracted so far are kept. Open the same archive again later and Gobble continues where it stopped.',
    actions: [{ label: 'Stop', value: true, cls: 'danger' }, { label: 'Keep going', value: false, cls: 'ghost' }],
  });
  if (go) { await api.Cancel(); say('Stopping'); }
}

const PHASES = { prepare: 'Getting ready', verify: 'Checking the archive', extract: 'Extracting', finish: 'Finishing up' };

function onProgress(p) {
  if (!S.running || !$('#run')) return;
  const gob = S.gobble;
  let phase = PHASES[p.phase] || p.phase;
  if (p.phase === 'extract' && gob) phase = p.streaming ? 'Extracting a huge file' : 'Extracting and eating';
  // With the check on there are two passes, each going to 100%: say which.
  if (S.runVerify && p.phase === 'verify') phase = `Step 1 of 2: ${phase}`;
  if (S.runVerify && p.phase === 'extract') phase = `Step 2 of 2: ${phase}`;
  if (p.paused) phase = 'Paused';
  const percent = pct(p.done, p.total);
  const whole = Math.floor(percent);
  $('#phase').textContent = phase;
  $('#pct').textContent = `${whole}%`;
  $('#pfill').style.width = `${percent}%`;
  $('#cur').textContent = p.current || ' ';
  $('#cur').title = p.current || '';
  const eta = p.eta >= 0 ? durationSpoken(p.eta) : '';
  const valuetext = `${phase}, ${whole} percent, ${bytesSpoken(p.done)} of ${bytesSpoken(p.total)}${eta ? `, ${eta} left` : ''}`;
  const bar = $('#pbar');
  bar.setAttribute('aria-valuenow', String(whole));
  bar.setAttribute('aria-valuetext', valuetext);
  S.lastSpoken = `${valuetext}. Archive left ${bytesSpoken(p.archiveLeft)}. Free space ${bytesSpoken(p.free)}.`;

  $('#s-arc').textContent = bytes(p.archiveLeft);
  $('#s-out').textContent = bytes(p.written);
  $('#s-free').textContent = bytes(p.free);
  $('#s-speed').textContent = p.speed > 0 ? `${bytes(p.speed)}/s` : '—';
  $('#s-eta').textContent = p.eta >= 0 ? duration(p.eta) : '—';
  $('#s-files').textContent = `${p.files.toLocaleString()} / ${p.filesTotal.toLocaleString()}`;

  const total = Math.max(1, p.archiveLeft + p.written + p.free);
  $('#seg-arc').style.flexGrow = p.archiveLeft / total;
  $('#seg-out').style.flexGrow = p.written / total;
  $('#seg-free').style.flexGrow = Math.max(0, p.free) / total;

  S.spark.push(p.free);
  if (S.spark.length > 240) S.spark.shift();
  S.startFree = p.startFree;
  drawSpark();

  setTitle(`${whole}% – ${S.info ? S.info.name : 'Gobble'}`);
  // Speak phase changes and every 10%, not every update.
  if (p.phase !== S.lastPhase) {
    S.lastPhase = p.phase;
    S.lastTenth = -1;
    if (p.phase === 'extract') say(S.runVerify ? (gob ? 'Step 2 of 2. Archive checked. Now extracting and eating it.' : 'Step 2 of 2. Archive checked. Now extracting.') : (gob ? 'Now extracting and eating the archive.' : 'Now extracting.'));
    if (p.phase === 'verify') say('Step 1 of 2. Checking the archive. Nothing is deleted during this step.');
  }
  const tenth = Math.floor(percent / 10);
  if (tenth > S.lastTenth && tenth > 0 && tenth < 10 && !p.paused) {
    S.lastTenth = tenth;
    say(`${phase}: ${tenth * 10} percent${eta ? `, ${eta} left` : ''}.`);
  }
}

function drawSpark() {
  const c = $('#spark');
  if (!c) return;
  const dpr = window.devicePixelRatio || 1;
  const w = c.clientWidth, h = c.clientHeight;
  if (c.width !== w * dpr) { c.width = w * dpr; c.height = h * dpr; }
  const g = c.getContext('2d');
  g.setTransform(dpr, 0, 0, dpr, 0, 0);
  g.clearRect(0, 0, w, h);
  const data = S.spark;
  if (data.length < 2) return;
  const maxV = Math.max(S.startFree, ...data) * 1.12 || 1;
  const x = (i) => (i / (240 - 1)) * w;
  const y = (v) => h - 4 - (Math.max(0, v) / maxV) * (h - 10);
  // starting free space
  g.setLineDash([4, 4]);
  g.strokeStyle = 'rgba(255,255,255,.25)';
  g.beginPath(); g.moveTo(0, y(S.startFree)); g.lineTo(w, y(S.startFree)); g.stroke();
  g.setLineDash([]);
  const grad = g.createLinearGradient(0, 0, 0, h);
  grad.addColorStop(0, 'rgba(46,230,168,.35)');
  grad.addColorStop(1, 'rgba(46,230,168,0)');
  g.beginPath();
  data.forEach((v, i) => (i ? g.lineTo(x(i), y(v)) : g.moveTo(x(i), y(v))));
  g.lineTo(x(data.length - 1), h); g.lineTo(0, h); g.closePath();
  g.fillStyle = grad; g.fill();
  g.beginPath();
  data.forEach((v, i) => (i ? g.lineTo(x(i), y(v)) : g.moveTo(x(i), y(v))));
  g.strokeStyle = '#2ee6a8'; g.lineWidth = 2; g.stroke();
}

// --- Finished --------------------------------------------------------------------
function onDone(ev) {
  S.running = false;
  paused = false;
  if (ev.error) return errorView(ev.error, { result: ev.result });
  const r = ev.result;
  setTitle('Done – Gobble');
  chime('done');
  const eaten = r.archiveDeleted;
  const lists = [];
  if (r.lost?.length) lists.push(`<div class="list" role="region" aria-label="Files that couldn't be recovered"><b>${plural(r.lost.length, 'file')} couldn't be recovered</b> because a previous run was interrupted while freeing inside ${r.lost.length === 1 ? 'it' : 'them'}:<ul>${r.lost.slice(0, 50).map((x) => `<li>${esc(x)}</li>`).join('')}</ul></div>`);
  if (r.skipped?.length) lists.push(`<div class="list" role="region" aria-label="Skipped entries"><b>${plural(r.skipped.length, 'entry', 'entries')} skipped</b> (links, or names that would escape the folder):<ul>${r.skipped.slice(0, 50).map((x) => `<li>${esc(x)}</li>`).join('')}</ul></div>`);
  show(`
    <div class="card result">
      <svg class="mark" viewBox="0 0 92 92" aria-hidden="true"><circle cx="46" cy="46" r="40" fill="none" stroke="#2ee6a8" stroke-width="5"/><path d="M28 47l12 12 24-26" fill="none" stroke="#2ee6a8" stroke-width="6" stroke-linecap="round" stroke-linejoin="round"/></svg>
      <h1 id="done-h">Done</h1>
      <p class="sum">${plural(r.files, 'file')} (${bytes(r.bytes)}) extracted to <b>${esc(r.outDir)}</b>.${eaten ? ' The archive has been removed.' : ''}</p>
      <dl class="saved">
        <div class="win"><dt>${eaten ? 'Archive eaten' : 'Archive'}</dt><dd>${bytes(r.archiveBytes)}</dd></div>
        <div><dt>Most extra space used</dt><dd>${bytes(Math.max(0, r.peakUsed))}</dd></div>
        <div><dt>A normal extract needed</dt><dd>${bytes(r.normalNeed)}</dd></div>
      </dl>
      ${lists.join('')}
      <div class="actions center-actions">
        <button class="btn mint lg" id="openf" type="button">${icon('open')}Open folder</button>
        <button class="btn" id="again" type="button">Extract another</button>
      </div>
    </div>`, '#done-h');
  say(`Done. ${r.files} files extracted.${eaten ? ' The archive has been removed.' : ''}${r.lost?.length ? ` ${r.lost.length} files could not be recovered.` : ''}`, true);
  $('#openf').addEventListener('click', () => api.Reveal(r.outDir));
  $('#again').addEventListener('click', home);
}

const ERR_TITLES = {
  space: 'Not enough space',
  password: 'Password problem',
  damaged: 'The archive is damaged',
  cancelled: 'Stopped',
  'in-use': 'File in use',
  format: "Can't open this archive",
  io: 'Something went wrong',
};

function errorView(e, { fromAnalyze = false, result = null } = {}) {
  S.running = false;
  setTitle('Gobble');
  const soft = e.kind === 'cancelled';
  if (!soft) chime('error');
  let detail = '';
  if (e.archiveIntact && !fromAnalyze) detail = 'Nothing was deleted: the archive is exactly as it was.';
  else if (e.resumable) detail = 'The files extracted so far are kept. Open the same archive again to continue where it stopped.';
  else if (!fromAnalyze && e.kind !== 'format') detail = "The files extracted so far are kept, but the parts of the archive already eaten can't be recovered.";
  let msg = esc(e.msg || 'Unknown error');
  msg = msg.charAt(0).toUpperCase() + msg.slice(1);
  const canRetry = e.kind === 'password' || e.kind === 'space' || e.kind === 'in-use' || (e.kind === 'cancelled' && e.resumable) || (e.archiveIntact && e.kind !== 'damaged' && e.kind !== 'format');
  const retryLabel = e.kind === 'cancelled' ? 'Continue' : e.kind === 'password' ? 'Enter password again' : 'Try again';
  show(`
    <div class="card result">
      <div class="err-icon ${soft ? 'soft' : ''}" aria-hidden="true">${icon(soft ? 'pause' : e.kind === 'password' ? 'lock' : 'alert')}</div>
      <h1 id="err-h">${ERR_TITLES[e.kind] || ERR_TITLES.io}</h1>
      <p class="sum">${msg}${e.file ? ` <span class="muted">(${esc(e.file)})</span>` : ''}</p>
      ${detail ? `<p class="sum">${detail}</p>` : ''}
      ${result && result.files ? `<p class="sum">${plural(result.files, 'file')} finished before this.</p>` : ''}
      <div class="actions center-actions">
        ${canRetry ? `<button class="btn primary" id="retry" type="button">${icon('refresh')}${retryLabel}</button>` : ''}
        ${!fromAnalyze && result?.outDir ? `<button class="btn" id="openf" type="button">${icon('open')}Open folder</button>` : ''}
        <button class="btn ${canRetry ? 'ghost' : 'primary'}" id="home" type="button">Choose another archive</button>
      </div>
    </div>`, '#err-h');
  say(`${ERR_TITLES[e.kind] || 'Error'}. ${e.msg || ''}. ${detail}`, !soft);
  $('#retry')?.addEventListener('click', () => {
    if (e.kind === 'password') S.password = '';
    analyze(S.path, { keepOptions: true });
  });
  $('#openf')?.addEventListener('click', () => api.Reveal(result.outDir));
  $('#home').addEventListener('click', home);
}

function baseName(p) {
  return String(p).split(/[\\/]/).pop();
}

// --- Boot ----------------------------------------------------------------------
async function boot() {
  try { await ready(); } catch (e) { document.getElementById('view').textContent = String(e); return; }
  const hello = await api.Hello();
  $('#ver').textContent = `v${hello.version}`;
  const sb = $('#sound');
  const paintSound = () => {
    sb.setAttribute('aria-pressed', String(soundEnabled()));
    sb.querySelector('span').textContent = soundEnabled() ? 'Sounds on' : 'Sounds off';
  };
  paintSound();
  sb.addEventListener('click', () => { setSound(!soundEnabled()); paintSound(); if (soundEnabled()) chime('start'); });

  on('progress', onProgress);
  on('done', onDone);
  on('drop', (paths) => { if (!S.running && paths && paths.length) analyze(paths[0]); });
  on('open', (p) => { if (!S.running && p) analyze(p); });
  on('confirm-close', async () => {
    const rar = S.kind === 'rar' && S.gobble;
    const go = await dialog({
      title: 'Gobble is still extracting',
      body: rar ? "If you close now, this rar can't be resumed. Files extracted so far are kept." : 'If you close now, open the same archive again later to continue where it stopped.',
      actions: [{ label: 'Keep extracting', value: false, cls: 'primary' }, { label: 'Stop and close', value: true, cls: 'danger' }],
    });
    if (go) api.StopAndQuit();
  });
  document.addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'o') { e.preventDefault(); pick(); }
  });
  // HTML drag-over styling (the actual paths come from the "drop" event)
  document.addEventListener('dragover', (e) => { e.preventDefault(); $('#drop')?.classList.add('over'); });
  document.addEventListener('dragleave', () => $('#drop')?.classList.remove('over'));
  document.addEventListener('drop', (e) => { e.preventDefault(); $('#drop')?.classList.remove('over'); });
  window.addEventListener('resize', drawSpark);

  if (hello.running) {
    // The window was reloaded while a job is running: reattach to it.
    S.running = true;
    S.kind = hello.runKind;
    S.info = { name: hello.runName, kind: hello.runKind, drive: {} };
    runView(true);
  } else if (hello.open) analyze(hello.open);
  else home();
}

boot();
