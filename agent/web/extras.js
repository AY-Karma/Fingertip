// Files between the phone and the PC, and what only Android can do. Loaded after
// app.js, so that none of it holds up the connection.
'use strict';

// ---------- files ----------
const fileSheet = $('fileSheet'), SHARE_MAX = 150e6; // bytes: a shared file is in the phone's memory whole
const sizeText = (n) => (n < 1e3 ? n + (n === 1 ? ' byte' : ' bytes') : n < 1e6 ? Math.round(n / 1e3) + ' KB' : n < 1e9 ? (n / 1e6).toFixed(n < 1e7 ? 1 : 0) + ' MB' : (n / 1e9).toFixed(1) + ' GB');
// The end of a name tells files apart as well as its start.
const shortName = (n) => { const c = Array.from(n); return c.length > 48 ? c.slice(0, 30).join('') + '…' + c.slice(-16).join('') : n; };
// iPhones have no downloads inside Home Screen apps; there the share sheet saves files.
const byShare = 'standalone' in navigator && !!navigator.canShare;

function openFiles() {
  if (!$('keys').hidden) showKeys(false);
  if (kbdOpen) kbd.blur();
  openSheet(fileSheet, fileSheet.firstElementChild);
  listFiles();
}
function filesCopied() {
  if (!fileSheet.hidden) return listFiles();
  flash('Copied on your PC. To save it here: Keys, then Files', 3000);
}

function fileRow(list, name, meta) {
  const li = document.createElement('li'), text = document.createElement('div'), b = document.createElement('b'), small = document.createElement('small');
  const btn = document.createElement('button'), bar = document.createElement('i');
  b.textContent = shortName(name); b.title = name; b.dir = 'auto'; small.textContent = meta;
  text.append(b, small); li.append(text, btn, bar); list.append(li);
  return {
    li,
    say(t) { small.textContent = t; },
    done(part) { bar.style.transform = `scaleX(${part})`; },
    button(t, act, main) { btn.hidden = !t; btn.textContent = t; btn.onclick = act; btn.classList.toggle('primary', !!main); btn.setAttribute('aria-label', t + ' ' + name); },
  };
}

// transfer is a request with progress, which fetch can't give for uploads.
function transfer(method, url, body, type, progress) {
  const x = new XMLHttpRequest();
  const end = new Promise((res, rej) => {
    x.open(method, url);
    x.responseType = type;
    x.setRequestHeader('X-Pair-Key', pairKey);
    (body ? x.upload : x).onprogress = (e) => progress(e.loaded, e.total);
    x.onload = async () => {
      if (x.status === 200) return res(x.response);
      const why = x.status === 401 ? 'Pair this phone again first' : (type === 'blob' ? await x.response.text() : x.response).trim() || 'the PC couldn\'t do it';
      rej(new Error(why[0].toUpperCase() + why.slice(1)));
    };
    x.onerror = () => rej(new Error('Stopped. Keep Fingertip open until it is done.'));
    x.onabort = () => rej(new Error('Cancelled'));
    x.send(body);
  });
  return { end, stop: () => x.abort() };
}

// One after the other, in the order they were picked.
let sending = Promise.resolve();
function sendFile(file) {
  const row = fileRow($('fileUp'), file.name, 'Waiting · ' + sizeText(file.size));
  let stop = null, off = false;
  const again = (why) => { row.say(why); row.done(0); row.button('Retry', () => { row.li.remove(); sendFile(file); }); };
  row.button('Cancel', () => { off = true; if (stop) stop(); else again('Cancelled'); });
  sending = sending.then(async () => {
    if (off) return;
    const t = transfer('POST', '/files?name=' + encodeURIComponent(file.name), file, 'text', (n, all) => {
      row.say(n < all ? `${Math.floor((100 * n) / all)}% of ${sizeText(file.size)}` : 'Finishing…'); row.done(all ? n / all : 0);
    });
    stop = t.stop;
    try {
      const { name } = JSON.parse(await t.end);
      row.say('In Downloads' + (name === file.name ? '' : ' as ' + shortName(name))); row.done(0); row.button('');
    } catch (err) { again(err.message); }
  });
}
$('fileSend').onclick = () => $('filePick').click();
$('filePick').onchange = (e) => { for (const f of e.target.files) sendFile(f); e.target.value = ''; };

let listing = 0;
const kept = new Map(); // rows on their way or ready to save, by file: a new list leaves them alone
async function listFiles() {
  const mine = ++listing, note = $('fileNote'), list = $('fileList');
  if (!list.children.length) note.textContent = 'Looking…';
  let files;
  try {
    const r = await fetch('/files', { cache: 'no-store', headers: { 'X-Pair-Key': pairKey } });
    if (!r.ok) throw new Error(r.status === 401 ? 'Pair this phone again first.' : 'Your PC couldn\'t list its files.');
    files = await r.json();
  } catch (err) { if (mine === listing) { list.replaceChildren(...[...kept.values()].map((row) => row.li)); note.textContent = err.message && !(err instanceof TypeError) ? err.message : NO_PC; } return; }
  if (mine !== listing) return;
  const old = new Map(kept);
  for (const f of files) old.delete(f.id);
  list.replaceChildren(...[...old.values()].map((row) => row.li)); // no longer on offer
  note.textContent = files.some((f) => f.copied) ? 'What you copied on the PC comes first.'
    : files.length ? 'Your newest downloads. For another file, copy it on the PC and refresh.' : 'Nothing yet. Copy a file on the PC, then refresh.';
  for (const f of files) {
    if (kept.has(f.id)) { list.append(kept.get(f.id).li); continue; }
    const meta = (f.copied ? 'Copied · ' : 'Downloads · ') + sizeText(f.size), row = fileRow(list, f.name, meta);
    row.button('Get', () => getFile(f, row, meta));
  }
}
async function getFile(f, row, meta) {
  const url = '/files/' + f.id;
  if (navigator.standalone && f.size > SHARE_MAX) return row.say('Too big for the Home Screen app. Open Fingertip in Safari to get it');
  if (!byShare || f.size > SHARE_MAX) { // the browser's own downloads, which also go on in the background
    const a = document.createElement('a');
    a.href = url; a.download = f.name; a.click();
    row.say('Downloading. See your browser\'s downloads'); return;
  }
  const t = transfer('GET', url, null, 'blob', (n) => { row.say(`${Math.floor((100 * n) / (f.size || 1))}% of ${sizeText(f.size)}`); row.done(n / (f.size || 1)); });
  kept.set(f.id, row);
  row.button('Cancel', t.stop);
  try {
    const blob = await t.end, file = new File([blob], f.name, { type: blob.type });
    row.done(0);
    if (!navigator.canShare({ files: [file] })) throw new Error('This phone can\'t save this kind of file');
    row.say('Ready'); // the share sheet only opens right at a touch
    row.button('Save', () => navigator.share({ files: [file] }).then(() => { row.say('Saved or shared'); kept.delete(f.id); }, () => {}), true);
  } catch (err) {
    kept.delete(f.id); row.done(0); row.say(err.message || meta);
    row.button('Get', () => getFile(f, row, meta));
  }
}
$('fileAgain').onclick = listFiles;
$('fileClose').onclick = () => closeSheet(fileSheet);
fileSheet.addEventListener('click', (e) => { if (e.target === fileSheet) closeSheet(fileSheet); });
$('btnFiles').onclick = () => { closeSheet(sheet); openFiles(); };

// ---------- Android ----------
if (android) {
  // Back, which is a swipe from the edge as well, closes what is open. With nothing
  // open it takes a second one to leave: a stray swipe on the trackpad would end
  // the connection. Chrome only counts history made by a touch.
  // So a touch adds one entry, up to three: for two panels and for asking once.
  let guards = (history.state && history.state.stay) || 0, leaving = false; // more than 0: reloaded
  document.addEventListener('touchend', () => { if (guards < 3 && !leaving) history.pushState({ stay: ++guards }, ''); }, true);
  addEventListener('popstate', () => {
    guards = (history.state && history.state.stay) || 0;
    if (leaving) { leaving = false; return; }
    if (closeOpenSheet()) return;
    if (!$('volume').hidden) return showVolume(false);
    if (!$('keys').hidden) return showKeys(false);
    flash('Go back once more to leave Fingertip', 2000);
    if (guards) { leaving = true; history.go(-guards); }
  });

  // Without the bars of Android the picture is larger, and its edge swipes ask twice.
  const goFull = () => {
    if (cfg.full && !document.fullscreenElement) document.documentElement.requestFullscreen({ navigationUI: 'hide' }).catch(() => {});
  };
  // A tap opens one thing only: on a button that is what the button opens.
  document.addEventListener('touchend', (e) => { if (!e.target.closest?.('button, input, label, a')) goFull(); }, true);
  $('full').onchange = (e) => {
    cfg.full = e.target.checked; store.set('full', cfg.full);
    if (cfg.full) goFull(); else if (document.fullscreenElement) document.exitFullscreen();
  };
}
// Chrome and Edge offer to install the page as an app. One tap beats a menu.
let installer = null;
addEventListener('beforeinstallprompt', (e) => { e.preventDefault(); installer = e; $('installRow').hidden = false; });
addEventListener('appinstalled', () => { installer = null; $('installRow').hidden = true; });
$('btnInstall').onclick = async () => {
  if (!installer) return;
  installer.prompt(); await installer.userChoice; installer = null; $('installRow').hidden = true;
};
