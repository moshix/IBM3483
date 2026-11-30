// Run terminal.js against a minimal fake DOM to surface runtime errors.
const fs = require('fs');
// fillStyles: every fill colour the page used for text (fillText), so a
// test can see which colour the screen was drawn in
const fillStyles = [];
// selRects: every rectangle filled in the copy-selection colour
const selRects = [];
// printed: what a print frame wrote and whether print() was called
const printed = { html: '', calls: 0 };
// atlasRGB: the colour of the first lit dot of every glyph atlas drawn
// (putImageData), so a test can see which colours the glyphs use
const atlasRGB = [];
// lineRects: every 1-pixel-high rectangle (underscore and link underlines,
// the status-row separator), so a test can see what was underlined
const lineRects = [];
// opened: every window.open call (a click on a web link)
const opened = [];
const firstDot = (img) => {
  for (let p = 0; p < img.data.length; p += 4) {
    if (img.data[p + 3]) return [img.data[p], img.data[p + 1], img.data[p + 2]].join(',');
  }
  return null;
};
// clicked: the download attribute of every created link that was clicked
const clicked = [];
const el = () => ({ value: '', options: [], style: {},
  classList: { set: new Set(), contains(c) { return this.set.has(c); }, add(c) { this.set.add(c); },
    remove(c) { this.set.delete(c); } },
  click() { clicked.push(this.download); },
  contentWindow: { document: { open() {}, write(h) { printed.html += h; }, close() {} },
    focus() {}, print() { printed.calls++; } },
  remove() {},
  // listeners are kept so a test can fire 'change' as a user would
  listeners: {}, addEventListener(t, f) { (this.listeners[t] = this.listeners[t] || []).push(f); },
  fire(t) { (this.listeners[t] || []).forEach((f) => f({})); },
  appendChild() {}, querySelectorAll: () => [], getBoundingClientRect: () => ({ left: 0, top: 0, width: 60, height: 30 }),
  getContext: () => ({ fillRect(x, y, w, h) {
    if (this.fillStyle === 'rgba(119,255,153,0.35)') selRects.push([x, y, w, h]);
    if (h === 1) lineRects.push([x, y, w, h]);
  }, drawImage() {},
  fillText() { fillStyles.push(this.fillStyle); },
  createImageData: (w, h) => ({ data: new Uint8ClampedArray(w * h * 4) }), putImageData(img) {
    const c = firstDot(img);
    if (c) atlasRGB.push(c);
  } }),
  set innerHTML(v) {}, focus() {}, clientWidth: 1000, clientHeight: 700, offsetHeight: 30, width: 300, height: 150 });
const els = {};
// the checked radio button of each group (the file transfer dialog)
const radios = { 'ft-dir': 'receive', 'ft-hosttype': 'tso', 'ft-mode': 'ascii' };
// blobs: every Blob a download link was made for
const blobs = [];
const realCreate = URL.createObjectURL;
URL.createObjectURL = (b) => { blobs.push(b); return realCreate(b); };
global.document = { getElementById: (id) => (els[id] = els[id] || el()), createElement: () => el(),
  addEventListener() {}, querySelectorAll: () => [],
  // input[name="x"]:checked: the radio button chosen in radios
  querySelector: (q) => {
    const m = /name="([^"]+)"\]:checked/.exec(q);
    return m && m[1] in radios ? { value: radios[m[1]] } : null;
  },
  body: { appendChild() {}, removeChild() {} }, activeElement: null, hasFocus: () => true };
// window listeners are kept (mouseup ends a click); open is recorded
const winListeners = {};
global.window = { addEventListener(t, f) { (winListeners[t] = winListeners[t] || []).push(f); },
  open(u, target, features) { opened.push([u, target, features]); },
  innerHeight: 800, isSecureContext: true };
// APP_OPENS_LINKS=1: the page as the desktop app serves it (links are
// opened by the app, web.Config.OpenURL)
if (process.env.APP_OPENS_LINKS) {
  global.window.WEBIBM3483_DEFAULTS = { model: '2', host: '', port: 3270, appOpensLinks: true };
}
global.navigator = { platform: 'MacIntel', userAgent: 'test' };
// argv[3] (optional): JSON object preloaded into localStorage
const store = process.argv[3] ? JSON.parse(process.argv[3]) : {};
global.localStorage = { getItem: (k) => (k in store ? store[k] : null), setItem(k, v) { store[k] = v; } };
global.location = { protocol: 'http:', host: 'x' };
let lastWS = null;
global.WebSocket = function () { this.readyState = 0; lastWS = this; };
global.WebSocket.OPEN = 1;
global.setInterval = () => 0;
// timers are recorded, not run (the connect-after-POST delay)
const pendingTimers = [];
global.setTimeout = (f) => { pendingTimers.push(f); return 0; };
try {
  new Function(fs.readFileSync(process.argv[2], 'utf8'))();
  console.log('ran OK');
  // the values the page restored, for the Go test
  const v = (id) => (els[id] ? els[id].value : undefined);
  console.log('VALUES ' + JSON.stringify({ host: v('host-input'), port: v('port-input'),
    model: (els['model-label'] || {}).textContent, color: v('color-select'), codepage: v('codepage-select'),
    muteClick: els['mute-click'] ? els['mute-click'].checked : undefined,
    clickStyle: v('click-style') }));
  // canvas CSS size and zoom label as loaded, then after zoom in / out
  const zoomState = () => JSON.stringify({ w: els.screen.style.width, h: els.screen.style.height,
    label: els['btn-zoom-reset'].textContent });
  console.log('ZOOM load ' + zoomState());
  els['btn-zoom-in'].onclick(); console.log('ZOOM in ' + zoomState());
  for (let i = 0; i < 30; i++) els['btn-zoom-out'].onclick();
  console.log('ZOOM min ' + zoomState());
  els['btn-zoom-reset'].onclick(); console.log('ZOOM reset ' + zoomState());
  console.log('ZOOM saved ' + JSON.parse(store['webibm3483-settings']).zoom);
  // Settings take effect on 'change', with the dialog still open (Close
  // is never pressed here): colour redraws the screen, sound and mute
  // are saved and read live
  els['color-select'].value = 'amber'; els['color-select'].fire('change');
  els['sound-select'].value = 'off'; els['sound-select'].fire('change');
  els['mute-click'].checked = true; els['mute-click'].fire('change');
  const st = JSON.parse(store['webibm3483-settings']);
  console.log('LIVE ' + JSON.stringify({ fill: fillStyles[fillStyles.length - 1],
    color: st.color, sound: st.sound, muteClick: st.muteClick }));
  // the settings are also written to the ibm3483_settings cookie
  console.log('COOKIE ' + String(document.cookie || '').split(';')[0]);
  // Copy selection: a 6x3 screen (row 2 is the status row) with text
  // (3270 buffer code A-D = A0-A3), blanks (0x10 and 0x00) and two blank
  // non-display (password) cells (flag 2). Dragging over rows 0-1 must
  // mark only the text and password cells.
  const ext = (r, c) => (r === 1 && (c === 1 || c === 2) ? 0x02 : 0);
  const codes = [0xA0, 0xA1, 0x10, 0x10, 0x10, 0xA2,
    0x10, 0x10, 0x10, 0x00, 0xA3, 0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x10];
  const cells = [];
  codes.forEach((code, n) => cells.push(code, 0x38, ext(Math.floor(n / 6), n % 6)));
  const b64s = (a) => Buffer.from(a).toString('base64');
  const msg = (m) => lastWS.onmessage({ data: JSON.stringify(m) });
  msg({ type: 'font', font: b64s(new Uint8Array(0x8000)) });
  msg({ type: 'screen', rows: 3, cols: 6, cellw: 10, cellh: 10, cells: b64s(cells),
    currow: 0, curcol: 0, curon: false, post: 0xAA, lines: [] });
  els.screen.listeners.mousedown[0]({ button: 0, clientX: 1, clientY: 1 });
  selRects.length = 0;
  els.screen.listeners.mousemove[0]({ clientX: 59, clientY: 19 });
  console.log('SEL ' + JSON.stringify(selRects));
  // Connect while the terminal is off: power on first, connect only
  // after POST has passed (and the logo has shown)
  const sent = [];
  lastWS.readyState = 1;
  lastWS.send = (t) => sent.push(JSON.parse(t).type);
  msg({ type: 'status', text: 'Powered off' });
  els['btn-connect'].onclick();
  const before = sent.slice();
  msg({ type: 'status', text: 'IBM 3483 powered on' });
  msg({ type: 'screen', rows: 3, cols: 6, cellw: 10, cellh: 10, cells: b64s(cells),
    currow: 0, curcol: 0, curon: false, post: 0xAA, lines: [] });
  console.log('CONNECT ' + JSON.stringify({ before: before, timers: pendingTimers.length }));
  // local screen print: PRINT opens the browser's (system) print dialog
  // with the screen text, without the status row
  msg({ type: 'status', text: 'IBM 3483 powered on' });
  msg({ type: 'screen', rows: 3, cols: 6, cellw: 10, cellh: 10, cells: b64s(cells),
    currow: 0, curcol: 0, curon: false, post: 0xAA, lines: ['AB   C', ' xx D ', 'STATUS'] });
  els['print-link'].onclick({ preventDefault() {} });
  console.log('PRINT ' + JSON.stringify({ calls: printed.calls,
    text: printed.html.includes('AB   C\n xx D'), status: printed.html.includes('STATUS') }));
  // the Print function is mappable (Settings > Keyboard Mapping); its
  // default key Ctrl+P prints the same way
  const ev = { code: 'KeyP', key: 'p', ctrlKey: true, shiftKey: false, altKey: false,
    metaKey: false, preventDefault() {} };
  els.screen.listeners.keydown[0](ev);
  console.log('PRINTKEY ' + printed.calls);
  // macOS: Cmd-Q (unmapped) is left to the app menu (not prevented, not
  // sent); a plain q is the terminal's (prevented and sent)
  const keyEv = (code, key, meta) => {
    const e = { code: code, key: key, ctrlKey: false, shiftKey: false, altKey: false,
      metaKey: meta, prevented: false, preventDefault() { this.prevented = true; } };
    sent.length = 0;
    els.screen.listeners.keydown[0](e);
    return { prevented: e.prevented, sent: sent.slice() };
  };
  console.log('CMDKEY ' + JSON.stringify({ cmdQ: keyEv('KeyQ', 'q', true), q: keyEv('KeyQ', 'q', false) }));
  // Phosphor (Settings) only while a 3472 runs; a change is saved at once
  const shown = () => els['phosphor-item'].style.display + '/' + els['color-item'].style.display;
  els['btn-power'].onclick(); // the 3483 from above: switch it off
  const off = shown();
  els['terminal-select'].value = '3472';
  els['btn-power'].onclick();
  const on3472 = shown();
  // the 3472's colour monitor (the page's default, as in index.html)
  // draws in the server's palette as the 3483 does; glyph 0 gets one dot
  // so each atlas shows its colour
  const font = new Uint8Array(0x8000);
  font[0] = 0x80;
  const pal = [];
  for (let i = 0; i < 16; i++) pal.push([10 * i, 200, 255 - i]);
  pal[2] = [219, 24, 24];    // red and white pass displayCorrection unchanged
  pal[7] = [255, 231, 255];
  els['phosphor-select'].value = 'colour';
  els['phosphor-select'].fire('change');
  msg({ type: 'font', font: b64s(font) });
  atlasRGB.length = 0;
  msg({ type: 'screen', rows: 3, cols: 6, cellw: 12, cellh: 10, cells: b64s(cells),
    currow: 0, curcol: 0, curon: false, post: 0xAA, lines: [], palette: pal });
  // white also in the 3472 panels' normal-intensity variant (PANEL_DIM)
  // and intensified variant (PANEL_LIFT)
  const colour = atlasRGB.includes('219,24,24') && atlasRGB.includes('255,231,255') &&
    atlasRGB.includes('153,139,153') && atlasRGB.includes('255,245,255');
  // a phosphor instead, at once: white normal and high only
  atlasRGB.length = 0;
  els['phosphor-select'].value = 'white';
  els['phosphor-select'].fire('change');
  const mono = [...new Set(atlasRGB)].sort().join(' ');
  console.log('PHOSPHOR ' + JSON.stringify({ off: off, on: on3472, colour: colour, mono: mono,
    saved: JSON.parse(store['webibm3483-settings']).phosphor }));
  // Links: a 40x4 screen (row 3 is the status row) whose text holds web
  // URLs, a bbs:// link and look-alikes that are not links. Every link
  // cell is underlined, nothing else is.
  winListeners.mouseup.forEach((f) => f({ clientX: 59, clientY: 19 })); // end the drag above
  const lcols = 40, lrows = 4;
  const lcells = [];
  for (let n = 0; n < lcols * lrows; n++) lcells.push(0x10, 0x38, 0);
  const llines = ['see www.ibm.com, or https://x.org/a_(b).',
    'go bbs://topicDecRsts553 xbbs://topic1',
    'http://x u@evil.com www. bbs://topic0',
    'https://status.example.com'].map((t) => t.padEnd(lcols));
  lineRects.length = 0;
  msg({ type: 'screen', rows: lrows, cols: lcols, cellw: 10, cellh: 10, cells: b64s(lcells),
    currow: 0, curcol: 0, curon: false, post: 0xAA, lines: llines });
  // underlined cells as row:first-last runs (underlines sit 2 pixels
  // above a cell's bottom: y = row * 10 + 8)
  const runs = [];
  let prev = null;
  lineRects.filter((q) => q[1] % 10 === 8).forEach((q) => {
    const r = (q[1] - 8) / 10, c = q[0] / 10;
    if (prev && prev.r === r && prev.c1 === c - 1) prev.c1 = c;
    else runs.push(prev = { r: r, c0: c, c1: c });
  });
  console.log('LINKS ' + runs.map((u) => u.r + ':' + u.c0 + '-' + u.c1).join(' '));
  // a click on a cell, through the canvas's dead zone of unlit glass
  // (0.4 of 9.6 x 7.2 inches) on the fake 60x30 bounding box
  const at = (r, c) => {
    const dx = 0.4 / 9.6, dy = 0.4 / 7.2;
    return { button: 0, clientX: 60 * (dx + (c + 0.5) / lcols * (1 - 2 * dx)),
      clientY: 30 * (dy + (r + 0.5) / lrows * (1 - 2 * dy)) };
  };
  const click = (r, c) => {
    els.screen.listeners.mousedown[0](at(r, c));
    winListeners.mouseup.forEach((f) => f(at(r, c)));
  };
  const sentMsgs = [];
  lastWS.send = (t) => sentMsgs.push(JSON.parse(t));
  msg({ type: 'status', text: 'Connected to bbs:3270' });
  document.activeElement = els.screen; // the screen has the focus already
  // hovering over a link shows the hand and the link as the tooltip
  els.screen.listeners.mousemove[0](at(0, 6));
  const hover = els.screen.style.cursor + ' ' + els.screen.title;
  els.screen.listeners.mousemove[0](at(0, 1));
  const away = JSON.stringify(els.screen.style.cursor + els.screen.title);
  click(0, 6);   // www.ibm.com: opens https://www.ibm.com/
  click(0, 30);  // https://x.org/a_(b): opens it, the '.' after it is not part
  const webSent = sentMsgs.length;
  console.log('LINKWEB ' + JSON.stringify({ opened: opened, sent: sentMsgs }));
  click(1, 12);  // inside bbs://topicDecRsts553: cursor to its start, PF22
  const bbs = sentMsgs.slice();
  sentMsgs.length = 0;
  click(2, 2);   // not a link: the cursor goes there, nothing opens
  console.log('LINKCLICK ' + JSON.stringify({ hover: hover, away: away, opened: opened,
    webSent: webSent, bbs: bbs, plain: sentMsgs }));
  // the click that only focuses the window follows no link
  document.activeElement = null;
  opened.length = 0;
  click(0, 6);
  console.log('LINKFOCUS ' + opened.length);
  // IND$FILE file transfer: TRANSFER shows while connected and opens the
  // dialog; Start sends ft_start; a download (begin, chunks, end) is
  // saved under the derived name; an upload answers "want" with the file
  const ftSent = [];
  lastWS.send = (t) => ftSent.push(JSON.parse(t));
  msg({ type: 'status', text: 'Connected to x:23' });
  const linkShown = els['transfer-link'].style.display;
  els['transfer-link'].onclick({ preventDefault() {} });
  const dialogOpen = els['ft-overlay'].classList.contains('visible');
  const byId = document.getElementById;
  byId('ft-hostfile').value = 'MY.DATA';
  byId('ft-crlf').checked = true;
  byId('ft-remap').checked = true;
  els['ft-btn-start'].onclick();
  const ftmsg = (f) => msg({ type: 'ft', ft: f });
  ftmsg({ kind: 'begin', fileName: 'MY.DATA.txt' });
  ftmsg({ kind: 'chunk', data: b64s(Buffer.from('HELLO ')) });
  ftmsg({ kind: 'chunk', data: b64s(Buffer.from('WORLD\n')) });
  ftmsg({ kind: 'end', success: true });
  ftmsg({ kind: 'complete', success: true, message: 'Transfer complete. 12 bytes' });
  const afterDownload = { open: els['ft-overlay'].classList.contains('visible'),
    status: els['status-text'].textContent };
  // upload
  radios['ft-dir'] = 'send';
  byId('ft-localfile').files = [new Blob(['abc'])];
  els['transfer-link'].onclick({ preventDefault() {} });
  els['ft-btn-start'].onclick();
  ftmsg({ kind: 'want', bytes: 1048576 });

  // the saves and the upload read are asynchronous
  setImmediate(async () => {
    const saved = blobs.length ? await blobs[0].text() : null;
    // Cancel (after the upload's slice went out): first at the host, then
    // (again) at once; closing the dialog during a transfer gives up at
    // once too
    byId('ft-btn-cancel').onclick();
    byId('ft-btn-cancel').onclick();
    byId('ft-close').onclick();
    const cancelForce = ftSent.filter((m) => m.type === 'ft_cancel').map((m) => m.force);
    console.log('FT ' + JSON.stringify({ link: linkShown, open: dialogOpen,
      start: ftSent[0], clicked: clicked, saved: saved, after: afterDownload,
      upload: ftSent.slice(1).filter((m) => m.type !== 'ft_cancel'), cancel: cancelForce }));
  });
} catch (e) { console.log('RUNTIME ERROR:', e.message); process.exit(1); }
