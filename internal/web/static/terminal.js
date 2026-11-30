// webibm3483 browser side (adapted from ../ibm3486): draws the emulated
// IBM 3483's screen with the terminal's own font (decoded from its
// display memory) and colours (its palette registers), and passes
// physical key presses to the emulated keyboard. All terminal logic runs
// in the emulated firmware on the server.
'use strict';

const GLYPH_W = 16;    // font RAM glyphs are up to 16 dots wide
const FONT_ROWS = 32;  // font RAM holds up to 32 pixel rows per glyph
const FONT_RIGHT = 0x2000; // right glyph halves start 8K after the left
const FONT2 = 0x4000;  // font 2 (attribute bit 7) follows font 1
let cellW = 9;         // dots per cell, from the server (the 3483 font is 9 wide)
let cellH = 19;        // scan lines per character row, from the timing registers
// Monochrome phosphor colours (Settings > Display, as in ../ibm3486):
// normal and high intensity.
// High intensity was raised on request (+15%, then +10%; channels capped
// at 255).
// - Amber high keeps the hue of normal amber: (G-B)/(R-B) = 2/3, as in
//   E0 96 00. Raising green alone had made it yellow.
// - White high is at full brightness, so normal white was lowered by
//   1/1.2 instead (C8C8BC -> A7A79D). The highlight now stands out 20%
//   more.
const PHOSPHORS = {
  green: { normal: [0x2a, 0xc8, 0x55], high: [0x97, 0xff, 0xc2] },
  // DEC amber, as on the VT200 series (VT220): the saturated orange-amber
  // of the P3-type amber phosphor, high intensity #FFB000 (the usual
  // approximation; no official DEC RGB value exists), normal a dimmer
  // shade of the same hue
  // High amber was raised on request (3472 bright fields stood out too
  // little): red is already full, so green and blue rise together with
  // the hue kept, (G-B)/(R-B) = 2/3, as a brighter, hotter glow; about
  // 35% more luminance than normal amber instead of 26% with FFB000.
  amber: { normal: [0xd0, 0x8a, 0x00], high: [0xff, 0xbe, 0x3c] },
  white: { normal: [0xa7, 0xa7, 0x9d], high: [0xff, 0xff, 0xff] },
  // the blue of the IBM 3279 colour display (an approximation: a bright,
  // slightly violet blue that still reads well on black)
  blue: { normal: [0x50, 0x8c, 0xff], high: [0xa0, 0xc8, 0xff] },
};
// Text colour "colour" draws with the terminal's own palette (3279
// colours, as the firmware programs them); the phosphor choices draw a
// monochrome display, bright for white/red/yellow/pink, normal otherwise.
const COLORS = {       // the colours in use, normal and high intensity
  normal: PHOSPHORS.green.normal,
  high: PHOSPHORS.green.high,
  black: [0, 0, 0],
};

// User settings kept by the browser across restarts: last host and port,
// terminal model, codepage, colour, sound and zoom (the key mapping has
// its own entry). They live in cookies named ibm3483_settings and
// ibm3483_keymap (kept 10 years), with a copy in localStorage as a
// fallback; server-side defaults apply only to what was never set.
const SETTINGS_STORE = 'webibm3483-settings';
const SETTINGS_COOKIE = 'ibm3483_settings';
const KEYMAP_COOKIE = 'ibm3483_keymap';
const COOKIE_MAX_AGE = 10 * 365 * 24 * 3600;

// readStore returns the saved JSON text of a setting group: the cookie,
// else the localStorage copy (settings saved before the cookies).
function readStore(cookie, store) {
  for (const part of (document.cookie || '').split(';')) {
    const eq = part.indexOf('=');
    if (eq > 0 && part.slice(0, eq).trim() === cookie) {
      try { return decodeURIComponent(part.slice(eq + 1)); } catch (e) { break; }
    }
  }
  try { return localStorage.getItem(store); } catch (e) { return null; }
}

// writeStore saves a setting group as a cookie and in localStorage.
function writeStore(cookie, store, text) {
  try {
    document.cookie = cookie + '=' + encodeURIComponent(text) +
      '; Max-Age=' + COOKIE_MAX_AGE + '; Path=/; SameSite=Strict';
  } catch (e) { /* cookies disabled */ }
  try { localStorage.setItem(store, text); } catch (e) { /* private mode */ }
}

let settings = {};
try {
  settings = JSON.parse(readStore(SETTINGS_COOKIE, SETTINGS_STORE) || '{}') || {};
} catch (e) { settings = {}; /* bad JSON */ }
function saveSetting(name, value) {
  settings[name] = value;
  writeStore(SETTINGS_COOKIE, SETTINGS_STORE, JSON.stringify(settings));
}

const defaults = window.WEBIBM3483_DEFAULTS || { model: '2', host: '', port: 3270 };
// canvas is the CRT face shown in the page, at the display's own pixels;
// the terminal's raster is drawn dot for dot into frame (ctx) and then
// scaled into the face by present().
const canvas = document.getElementById('screen');
const tubeCtx = canvas.getContext('2d');
const frame = document.createElement('canvas');
const ctx = frame.getContext('2d');
const statusText = document.getElementById('status-text');
const statusLED = document.getElementById('status-led');

const hostInput = document.getElementById('host-input');
const portInput = document.getElementById('port-input');
hostInput.value = settings.host !== undefined ? settings.host : defaults.host;
portInput.value = settings.port !== undefined ? settings.port : String(defaults.port);
if (defaults.locked) {
  // the server connects only to its own host: show it, not editable
  hostInput.value = defaults.host;
  portInput.value = String(defaults.port);
  hostInput.disabled = portInput.disabled = true;
  hostInput.title = portInput.title = 'This server is locked to this host';
}
hostInput.addEventListener('change', () => saveSetting('host', hostInput.value.trim()));
portInput.addEventListener('change', () => saveSetting('port', portInput.value.trim()));

// The 3270 model (screen size) the terminal announces to the host is set
// in the terminal's own Setup, as on a real IBM 3483; the toolbar only
// shows it (from the server's screen messages): 2 = 24x80, 3 = 32x80,
// 4 = 43x80, 5 = 27x132.
const MODEL_SIZES = { 2: '24\u00d780', 3: '32\u00d780', 4: '43\u00d780', 5: '27\u00d7132' };
const modelLabel = document.getElementById('model-label');

// The terminal to switch on (IBM 3483 or IBM 3472), kept in the settings.
// Choosing another one while the terminal is on switches to it (a new
// power-on of that terminal).
const terminalSelect = document.getElementById('terminal-select');
if (settings.terminal && [...terminalSelect.options].some((o) => o.value === settings.terminal)) {
  terminalSelect.value = settings.terminal;
}
terminalSelect.addEventListener('change', () => {
  saveSetting('terminal', terminalSelect.value);
  if (poweredOn) powerOn();
});
function showModel(model) {
  if (MODEL_SIZES[model]) modelLabel.textContent = model + ' (' + MODEL_SIZES[model] + ')';
}

// atlases[font][variant*8 + color] is a canvas with all 256 glyphs side by side
let atlases = null;
let ws = null;

function b64(s) {
  const bin = atob(s);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

// buildAtlas renders one font of the font RAM in one colour (dots
// stretched on a monochrome model, see below): glyph c
// occupies x = c*16 .. c*16+15. Pixel row r of glyph c is the left byte at
// base+c*32+r and the right byte at base+0x2000+c*32+r, bit 7 leftmost.
function buildAtlas(font, base, rgb) {
  const a = document.createElement('canvas');
  a.width = 256 * GLYPH_W;
  a.height = FONT_ROWS;
  const g = a.getContext('2d');
  const img = g.createImageData(a.width, a.height);
  for (let c = 0; c < 256; c++) {
    for (let r = 0; r < FONT_ROWS; r++) {
      let bits = (font[base + c * 32 + r] << 8) | font[base + FONT_RIGHT + c * 32 + r];
      // Dot stretching on the 3472 (its 12-dot font, any monitor): each lit dot also
      // lights the dot to its right, as the terminal's CRT showed its
      // one-dot strokes (the video smeared every dot into the next and
      // the phosphor glowed). Without it the 12-dot glyphs' thin strokes
      // vary in width when the screen is scaled and read as fuzzy. A dot
      // pushed past the cell's edge is never drawn (cells are cellW wide).
      if (hasMonitorChoice()) bits |= bits >> 1;
      for (let x = 0; x < GLYPH_W; x++) {
        if (bits & (0x8000 >> x)) {
          const p = (r * a.width + c * GLYPH_W + x) * 4;
          img.data[p] = rgb[0];
          img.data[p + 1] = rgb[1];
          img.data[p + 2] = rgb[2];
          img.data[p + 3] = 255;
        }
      }
    }
  }
  g.putImageData(img, 0, 0);
  return a;
}

let lastFont = null; // the font RAM, kept to rebuild atlases on colour change

// palette: the terminal's 16 colours [r, g, b] from the server; index
// 0 black, 1 red, 2 green, 3 yellow, 4 blue, 5 pink, 6 turquoise, 7 white
let palette = [[0, 0, 0], [252, 24, 24], [24, 216, 24], [252, 228, 24],
  [112, 192, 220], [252, 180, 224], [84, 252, 216], [252, 252, 228]];
let lastPaletteKey = '';

// displayCorrection adjusts some of the terminal's colours for a modern
// screen, on request (the palette registers stay as the firmware sets
// them, so the Setup palette editor still works):
//   - blue is lifted (the ROM's 38 18 FC is too dark on an LCD);
//   - turquoise loses most of its red (B4 E0 FC reads as near-white);
//   - green is a darker, vivid green (the ROM's C0 DC 70 is the pale
//     yellow-green of a 3279), scaled by the palette's own green level;
//   - yellow is a warmer, proper yellow (the ROM's FC D8 54 looks
//     greenish), scaled by the palette's own red level.
function displayCorrection(ci, rgb) {
  if (ci === 1) return rgb.map((v) => Math.round(v + (255 - v) * 0.35));
  if (ci === 5) return [Math.round(rgb[0] * 0.3), rgb[1], rgb[2]];
  if (ci === 4) {
    const k = rgb[1] / 0xDF;
    return [Math.round(0x28 * k), Math.round(0xC0 * k), Math.round(0x3C * k)];
  }
  if (ci === 6) {
    const k = rgb[0] / 0xFF;
    return [Math.round(0xFF * k), Math.round(0xD2 * k), Math.round(0x14 * k)];
  }
  return rgb;
}

// MONITOR_TERMINALS are the models sold with a choice of monitor: the
// IBM 3472 came with a colour monitor (its ROM keeps the same character +
// EAB cells as the 3483, and the server sends the 3279 colours) or a
// green, white or amber monochrome one. Settings > Monitor picks one
// while a 3472 runs; colour is the default.
const MONITOR_TERMINALS = ['3472'];
let runningTerminal = ''; // the model switched on ('' = powered off)
function hasMonitorChoice() { return MONITOR_TERMINALS.includes(runningTerminal); }
// isMono: a monochrome monitor is chosen for the running terminal
function isMono() { return hasMonitorChoice() && !!PHOSPHORS[phosphorSelect.value]; }

// colourOf returns the RGB of palette index ci in the chosen text colour.
// The control unit gives intensified fields red, pink, yellow or white
// (palette indexes 2, 3, 6, 7, the 3279 colour order) and normal fields
// blue, green or turquoise: a monochrome screen shows them bright and
// normal.
function colourOf(ci) {
  if (isMono()) {
    if (ci === 0) return COLORS.black;
    const p = PHOSPHORS[phosphorSelect.value] || PHOSPHORS.green;
    return [2, 3, 6, 7].includes(ci) ? p.high : p.normal;
  }
  // a 3472 with its colour monitor draws exactly as the 3483 in colour
  if (hasMonitorChoice() || colorSelect.value === 'colour') return displayCorrection(ci, palette[ci] || palette[7]);
  if (ci === 0) return COLORS.black;
  return [2, 3, 6, 7].includes(ci) ? COLORS.high : COLORS.normal;
}

// PANEL_DIM is how bright a normal-intensity field is next to an
// intensified one on the 3472's own panels in colour (the monitor's
// intensity: Setup shows the chosen option only by intensifying its
// field) [G: chosen to make the choice stand out].
const PANEL_DIM = 0.6;
// PANEL_LIFT brings an intensified panel field that far towards white
// (raised on request: the palette's white, FF E7 FF, did not stand out
// enough as the chosen Setup option); white becomes FF F5 FF.
const PANEL_LIFT = 0.6;

// variantColour is the RGB of colour ci in a brightness variant v:
//   0 - as the colour says (host screens, the 3483);
//   1 - a 3472 panel cell in a normal-intensity field;
//   2 - a 3472 panel cell in an intensified field.
// A phosphor shows 1 and 2 as its normal and high shade; in colour,
// 2 is the colour lifted by PANEL_LIFT and 1 the colour at PANEL_DIM.
function variantColour(ci, v) {
  if (v === 0) return colourOf(ci);
  if (ci === 0) return COLORS.black;
  if (isMono()) {
    const p = PHOSPHORS[phosphorSelect.value] || PHOSPHORS.green;
    return v === 2 ? p.high : p.normal;
  }
  const rgb = colourOf(ci);
  if (v === 2) return rgb.map((x) => Math.round(x + (255 - x) * PANEL_LIFT));
  return rgb.map((x) => Math.round(x * PANEL_DIM));
}

// cellVariant is the brightness variant of a cell from its flags: bit 3
// intensified, bit 2 normal-intensity panel field (set only on the
// 3472's own panels).
function cellVariant(flags) { return flags & 8 ? 2 : flags & 4 ? 1 : 0; }

// buildAtlases renders both fonts in the eight colours a cell can have,
// each in the three brightness variants (atlas v*8 + ci).
function buildAtlases(font) {
  lastFont = font;
  atlases = [0, FONT2].map((base) => {
    const set = [];
    for (let v = 0; v < 3; v++) {
      for (let ci = 0; ci < 8; ci++) set.push(buildAtlas(font, base, variantColour(ci, v)));
    }
    return set;
  });
}

function rgbCSS(c) { return 'rgb(' + c[0] + ',' + c[1] + ',' + c[2] + ')'; }

// Cells are 3 bytes: character (glyph index), attribute, flags. The
// attribute's bit 0 selects the second font (graphics, logo blocks) and
// bits 3-5 the colour (PROVISIONAL: the 3483's attribute layout is not
// fully known yet). Flags: bit 0 field attribute position, bit 1
// non-display; both are drawn blank. Bits 2-3: brightness on the 3472's
// own panels (cellVariant).
function cellColour(attr) { return (attr >> 3) & 7; }

// Fill colour of the copy-selection highlight.
const SEL_FILL = 'rgba(119,255,153,0.35)';

// selCellHasText tells whether the cell at byte offset i is part of the
// text a selection highlights: a printable character (0x00, 0x10 and
// 0x40 are blanks), or any non-display cell, whose
// content is hidden but still part of an input field.
function selCellHasText(cells, i, statusRow) {
  if (cells[i + 2] & 2) return true; // non-display: still part of a field
  if (cells[i + 2] & 1) return false;
  return cells[i] !== 0x00 && cells[i] !== 0x10 && cells[i] !== 0x40;
}

// ── Clickable links ───────────────────────────────────────────────────
// Web addresses shown on the screen (http://, https:// and bare www.)
// are underlined and open in a new tab of the default browser on a click
// (the desktop window passes window.open to the system browser, see
// cmd/appwebibm3483/window_*). 3270BBS bbs:// links are underlined the
// same way, but a click on one does what a user does by hand on the BBS:
// cursor onto the link, then PF22 (followBBSLink). The grammar is ported
// from ../tsu web3270 (terminal.js url-detect) so both clients link the
// same text.
//
// Detection runs on screenLines, the displayed text per row from the
// server: field attributes and non-display (password) cells are blanks
// there, so a hidden URL is never linked and no link runs through an
// attribute. One row at a time: a URL wrapped past the row's end is
// linked only up to it, as joining rows would be a guess. The status row
// (operator information area) is never scanned.

// urlCharOK reports whether ch may appear in a URL after the scheme
// (RFC 3986 unreserved, reserved and '%').
function urlCharOK(ch) {
  if (ch === undefined || ch.length !== 1) return false;
  const c = ch.charCodeAt(0);
  if ((c >= 48 && c <= 57) || (c >= 65 && c <= 90) || (c >= 97 && c <= 122)) return true;
  return "-._~:/?#[]@!$&'()*+,;=%".indexOf(ch) >= 0;
}

// urlPrefixBlocks reports whether the character before s makes the
// candidate part of something else ("xhttp://", "bbs:/http://",
// "a.www.") rather than a URL. A ':' after a letter is allowed, so a
// label written without a blank ("url:https://...") still links.
function urlPrefixBlocks(text, s) {
  if (s === 0) return false;
  const ch = text[s - 1];
  const c = ch.charCodeAt(0);
  if ((c >= 48 && c <= 57) || (c >= 65 && c <= 90) || (c >= 97 && c <= 122)) return true;
  if (ch === ':') {
    const p = s >= 2 ? text.charCodeAt(s - 2) : 0;
    return !((p >= 65 && p <= 90) || (p >= 97 && p <= 122));
  }
  return '+-._/@%'.indexOf(ch) >= 0;
}

// urlTrimEnd drops trailing characters that read as punctuation around
// the URL rather than part of it. A closing ) or ] stays only when it
// balances an opener inside the URL (https://en.wikipedia.org/wiki/A_(b)).
function urlTrimEnd(text, bodyStart, end) {
  for (;;) {
    if (end <= bodyStart) return end;
    const last = text[end - 1];
    if (".,;:!?'*".indexOf(last) >= 0) { end--; continue; }
    if (last === ')' || last === ']') {
      const open = last === ')' ? '(' : '[';
      let depth = 0;
      for (let k = bodyStart; k < end; k++) {
        if (text[k] === open) depth++;
        else if (text[k] === last) depth--;
      }
      if (depth < 0) { end--; continue; }
    }
    return end;
  }
}

// urlHostOK validates the authority (host and optional :port). User info
// ("user@host") is refused: it is the classic way to disguise where a
// link goes.
function urlHostOK(auth) {
  if (auth.length === 0 || auth.indexOf('@') >= 0) return false;
  let host, port = null;
  if (auth[0] === '[') {
    // an IPv6 literal: hex digits and colons (a dotted IPv4 tail allowed)
    const close = auth.indexOf(']');
    if (close < 3) return false;
    host = auth.slice(1, close);
    const after = auth.slice(close + 1);
    if (after !== '') {
      if (after[0] !== ':') return false;
      port = after.slice(1);
    }
    if (host.indexOf(':') < 0) return false;
    for (const ch of host) {
      if ('0123456789abcdefABCDEF:.'.indexOf(ch) < 0) return false;
    }
  } else {
    const colon = auth.indexOf(':');
    host = colon >= 0 ? auth.slice(0, colon) : auth;
    if (colon >= 0) port = auth.slice(colon + 1);
    if (host.indexOf('[') >= 0 || host.indexOf(']') >= 0) return false;
    if (!urlIPv4OK(host) && !urlDomainOK(host)) return false;
  }
  if (port !== null) {
    if (port.length < 1 || port.length > 5) return false;
    for (const ch of port) if (ch < '0' || ch > '9') return false;
    const n = parseInt(port, 10);
    if (n < 1 || n > 65535) return false;
  }
  return true;
}

// urlIPv4OK accepts exactly four decimal octets 0-255.
function urlIPv4OK(host) {
  const parts = host.split('.');
  if (parts.length !== 4) return false;
  for (const p of parts) {
    if (p.length < 1 || p.length > 3) return false;
    for (const ch of p) if (ch < '0' || ch > '9') return false;
    if (parseInt(p, 10) > 255) return false;
  }
  return true;
}

// urlDomainOK accepts a dotted name of at least two labels whose last
// label (the TLD) is alphabetic or punycode ("xn--"), and "localhost" (a
// BBS on the user's own machine shows http://localhost:<port>/ URLs).
function urlDomainOK(host) {
  if (host.length > 253) return false;
  if (host.toLowerCase() === 'localhost') return true;
  const labels = host.toLowerCase().split('.');
  if (labels.length < 2) return false;
  for (const l of labels) {
    if (l.length < 1 || l.length > 63) return false;
    if (l[0] === '-' || l[l.length - 1] === '-') return false;
    for (const ch of l) {
      if (!((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch === '-')) return false;
    }
  }
  const tld = labels[labels.length - 1];
  if (tld.startsWith('xn--')) return tld.length > 4;
  if (tld.length < 2) return false;
  for (const ch of tld) if (ch < 'a' || ch > 'z') return false;
  return true;
}

// urlToHref turns a validated candidate into the href to open, or null.
// URL() parsing is the final gate: nothing but http: or https: comes out.
function urlToHref(s) {
  let u;
  try { u = new URL(s); } catch (err) { return null; }
  if (u.protocol !== 'http:' && u.protocol !== 'https:') return null;
  if (u.username !== '' || u.password !== '') return null;
  return u.href;
}

// findWebURLs returns every web URL in one row of text as {start, end,
// href}: text.slice(start, end) is the URL as shown (end exclusive), href
// what to open. A bare www. address opens as https://.
function findWebURLs(text) {
  const out = [];
  const lower = text.toLowerCase();
  let i = 0;
  while (i < text.length) {
    // the next candidate: whichever of http(s):// or www. comes first
    const h = lower.indexOf('http', i), w = lower.indexOf('www.', i);
    if (h < 0 && w < 0) break;
    const s = h < 0 ? w : w < 0 ? h : Math.min(h, w);
    let schemeLen = 0;   // characters before the host
    let prefix = '';     // scheme added to a bare www. address
    if (lower.startsWith('https://', s)) schemeLen = 8;
    else if (lower.startsWith('http://', s)) schemeLen = 7;
    else if (lower.startsWith('www.', s)) prefix = 'https://';
    if ((schemeLen === 0 && !prefix) || urlPrefixBlocks(text, s)) {
      i = s + 4;
      continue;
    }
    const bodyStart = s + schemeLen;
    let e = bodyStart;
    while (e < text.length && urlCharOK(text[e])) e++;
    e = urlTrimEnd(text, bodyStart, e);
    // the authority runs to the first '/', '?' or '#'
    let authEnd = bodyStart;
    while (authEnd < e && '/?#'.indexOf(text[authEnd]) < 0) authEnd++;
    const href = urlHostOK(text.slice(bodyStart, authEnd)) ?
      urlToHref(prefix + text.slice(s, e)) : null;
    if (href) {
      out.push({ start: s, end: e, href: href });
      i = e;
    } else {
      i = Math.max(bodyStart, s + 4);
    }
  }
  return out;
}

// 3270BBS links look like bbs://<type><Slug><id>, e.g.
// bbs://topicDecRstsEThAnniversar553: "bbs://" in any case on a token
// boundary, a known type prefix (longest match), a slug of at most
// BBS_SLUG_MAX letters, an id > 0 of digits and no letter right after
// them. This mirrors the BBS's own parser (bbslink.go), so what is
// underlined here is what the BBS follows on PF22.
const BBS_LINK_PREFIXES = ['topic', 'post', 'item', 'user', 'conf', 'group', 'subject',
  'article', 'chat', 'paste', 'poll'];
const BBS_SLUG_MAX = 20;

function bbsLetter(ch) {
  return ch !== undefined && ((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z'));
}
function bbsDigit(ch) { return ch !== undefined && ch >= '0' && ch <= '9'; }

// bbsLinkOK validates the part after "bbs://": letters (type prefix and
// slug), then the digits of the id, which must be > 0 and fit an int64
// (digit strings of equal length compare like the numbers they spell).
function bbsLinkOK(letters, digits) {
  let k = 0;
  while (k < digits.length && digits[k] === '0') k++;
  const sig = digits.slice(k);
  if (sig.length === 0) return false;
  if (sig.length > 19 || (sig.length === 19 && sig > '9223372036854775807')) return false;
  const head = letters.toLowerCase();
  let matchLen = 0;
  for (const p of BBS_LINK_PREFIXES) {
    if (p.length <= head.length && p.length > matchLen && head.startsWith(p)) matchLen = p.length;
  }
  return matchLen > 0 && head.length - matchLen <= BBS_SLUG_MAX;
}

// findBBSLinks returns every bbs:// link in one row of text, like
// findWebURLs; href is the link as shown, never opened as a URL.
function findBBSLinks(text) {
  const out = [];
  const lower = text.toLowerCase();
  let i = 0;
  while (i < text.length) {
    const s = lower.indexOf('bbs://', i);
    if (s < 0) break;
    if (s > 0 && (bbsLetter(text[s - 1]) || bbsDigit(text[s - 1]))) { // "xbbs://"
      i = s + 6;
      continue;
    }
    let j = s + 6;
    while (j < text.length && bbsLetter(text[j])) j++;
    let e = j;
    while (e < text.length && bbsDigit(text[e])) e++;
    if (!bbsLetter(text[e]) && bbsLinkOK(text.slice(s + 6, j), text.slice(j, e))) {
      out.push({ start: s, end: e, href: text.slice(s, e) });
    }
    i = e > s + 6 ? e : s + 6; // nothing inside a candidate starts a second link
  }
  return out;
}

function isBBSLink(href) {
  return typeof href === 'string' && href.slice(0, 6).toLowerCase() === 'bbs://';
}

// computeScreenLinks maps every cell (r * cols + c) to the href of the
// link it is part of, or null, from the text rows. Each row is made
// exactly cols characters, one per cell: a character that is not a
// single UTF-16 unit becomes a NUL, which no link runs through, so string
// indexes stay cell columns. Web URLs win over a bbs:// inside them
// ("...?u=bbs://topic1" is part of the URL).
function computeScreenLinks(lines, rows, cols) {
  const links = new Array(rows * cols).fill(null);
  for (let r = 0; r < rows - 1 && r < lines.length; r++) {
    const chars = Array.from(lines[r] || '').slice(0, cols)
      .map((ch) => (ch.length === 1 ? ch : '\u0000'));
    const line = chars.join('');
    const base = r * cols;
    for (const m of findWebURLs(line)) {
      for (let k = m.start; k < m.end; k++) links[base + k] = m.href;
    }
    for (const m of findBBSLinks(line)) {
      let free = true;
      for (let k = m.start; k < m.end; k++) if (links[base + k] !== null) free = false;
      if (!free) continue;
      for (let k = m.start; k < m.end; k++) links[base + k] = m.href;
    }
  }
  return links;
}

// screenLinks returns computeScreenLinks for the screen shown now,
// computed again only when the server sent new text or a new size (the
// screen is redrawn twice a second for blinking).
let linkCache = { lines: null, rows: 0, cols: 0, links: [] };
function screenLinks(rows, cols) {
  const c = linkCache;
  if (c.lines !== screenLines || c.rows !== rows || c.cols !== cols) {
    linkCache = { lines: screenLines, rows: rows, cols: cols,
      links: computeScreenLinks(screenLines, rows, cols) };
  }
  return linkCache.links;
}

// linkAt is the href of the link under a screen cell, or null.
function linkAt(cell) {
  if (!cell || !lastScreen) return null;
  return screenLinks(lastScreen.rows, lastScreen.cols)[cell.r * lastScreen.cols + cell.c] || null;
}

// openWebLink opens href, re-validated so nothing but http(s) leaves the
// page. In the desktop app (defaults.appOpensLinks) the app opens it in
// the system's default browser, outside this page: a window.open from
// the page left the emulated terminal ignoring keys afterwards (seen in
// WebKit and in Chrome, and gone with the open made outside the page).
// In a plain browser it opens in a new tab; noopener keeps the new page
// from reaching back into this one.
function openWebLink(href) {
  const safe = urlToHref(href);
  if (!safe) return;
  if (defaults.appOpensLinks) send({ type: 'open', url: safe });
  else window.open(safe, '_blank', 'noopener,noreferrer');
}

// followBBSLink puts the 3270 cursor on the link's first character and
// presses PF22, as a BBS user does by hand. The first character is found
// by walking left over cells of the same link on the row (two links are
// never adjacent: a link ends before a non-link character). The cursor
// message is applied by the server at once, before the PF22 key reaches
// the control unit, so the AID goes out with the cursor on the link.
function followBBSLink(cell, href) {
  if (!hostConnected || !lastScreen) return;
  const links = screenLinks(lastScreen.rows, lastScreen.cols);
  const base = cell.r * lastScreen.cols;
  let c = cell.c;
  while (c > 0 && links[base + c - 1] === href) c--;
  send({ type: 'cursor', row: cell.r, col: c });
  sendKey('fn:PF22', true);
  sendKey('fn:PF22', false);
}

// activateLink dispatches a click on a link: bbs:// links are followed on
// the host, everything else opens as a web page.
function activateLink(href, cell) {
  if (isBBSLink(href)) followBBSLink(cell, href);
  else openWebLink(href);
}

let lastScreen = null;
let blinkOn = true;
let cursor = { row: 0, col: 0, on: false };

function drawScreen(rows, cols, cells) {
  lastScreen = { rows: rows, cols: cols, cells: cells };
  setCanvasSize(cols, rows);
  ctx.fillStyle = '#000';
  ctx.fillRect(0, 0, frame.width, frame.height);
  if (!atlases) { present(); return; }
  const links = screenLinks(rows, cols);
  for (let r = 0; r < rows; r++) {
    for (let c = 0; c < cols; c++) {
      const i = (r * cols + c) * 3;
      const code = cells[i];
      const attr = cells[i + 1];
      const x = c * cellW;
      const y = r * cellH;
      if (cells[i + 2] & 3) continue; // field attribute or non-display
      // highlighting, attribute bits 7-6 (as the control unit writes the
      // EAB): 01 blink, 10 reverse, 11 underscore
      const hl = attr >> 6;
      const ci = cellColour(attr);
      const v = cellVariant(cells[i + 2]);
      if (hl === 2) {
        ctx.fillStyle = rgbCSS(variantColour(ci, v));
        ctx.fillRect(x, y, cellW, cellH);
      }
      if (!(hl === 1 && !blinkOn)) {
        const atlas = atlases[attr & 1][hl === 2 ? 0 : v * 8 + ci];
        ctx.drawImage(atlas, code * GLYPH_W, 0, cellW, cellH, x, y, cellW, cellH);
      }
      // underscore attribute, or a link (web URL or bbs://): the same
      // underline, in the cell's colour
      if (hl === 3 || links[r * cols + c]) {
        ctx.fillStyle = rgbCSS(variantColour(ci, v));
        ctx.fillRect(x, y + cellH - 2, cellW, 1);
      }
    }
  }
  // a line separates the operator information area (last row) from the
  // screen, as on a real 3270 display, in blue like the status line
  ctx.fillStyle = rgbCSS(colourOf(1));
  ctx.fillRect(0, (rows - 1) * cellH, cols * cellW, 1);
  // mouse selection (copy): translucent highlight over the cells of the
  // rectangle that hold text. Blank cells stay unmarked, so empty screen
  // areas do not light up. Non-display cells (password fields) are marked
  // even when blank: they are fields the user may be selecting.
  if (sel) {
    const b = selBounds();
    ctx.fillStyle = SEL_FILL;
    for (let r = b.r0; r <= b.r1; r++) {
      // join neighbouring text cells into one rectangle per run: a single
      // fill per run avoids faint seams between translucent cells
      let runStart = -1;
      for (let c = b.c0; c <= b.c1 + 1; c++) {
        const on = c <= b.c1 && selCellHasText(cells, (r * cols + c) * 3, r === rows - 1);
        if (on && runStart < 0) runStart = c;
        if (!on && runStart >= 0) {
          ctx.fillRect(runStart * cellW, r * cellH, (c - runStart) * cellW, cellH);
          runStart = -1;
        }
      }
    }
  }
  // cursor, as the terminal's Setup defines it (the firmware sets the
  // video registers): a reverse block over the cell, or an underline on
  // its scan lines; blinking only when Setup asks for it
  if (cursor.on && (blinkOn || !cursor.blink) && cursor.row < rows && cursor.col < cols) {
    const cx = cursor.col * cellW, cy = cursor.row * cellH;
    if (cursor.block) {
      ctx.globalCompositeOperation = 'difference'; // reverse the cell
      ctx.fillStyle = rgbCSS(colourOf(7));
      ctx.fillRect(cx, cy, cellW, cellH);
      ctx.globalCompositeOperation = 'source-over';
    } else {
      let top = cursor.top, bot = cursor.bot;
      if (!(bot >= top && bot < cellH)) { top = cellH - 2; bot = cellH - 1; }
      ctx.fillStyle = rgbCSS(colourOf(7));
      ctx.fillRect(cx, cy + top, cellW, bot - top + 1);
    }
  }
  present();
}

// Blink phase for blinking attributes and the cursor.
setInterval(() => {
  blinkOn = !blinkOn;
  if (lastScreen) drawScreen(lastScreen.rows, lastScreen.cols, lastScreen.cells);
}, 500);

// fitCanvas shows the terminal on a 12" 4:3 CRT: the face is the largest
// 4:3 box that fits below the toolbar, growing and shrinking with the
// window, and whatever raster the terminal puts out (80 or 132 columns,
// 24/27/43 rows) is stretched over the face minus a dead zone of unlit
// glass all round, as on the real tube. Dots become non-square, as they
// were on the CRT.
const SCREEN_ASPECT = 4 / 3;
const TUBE_W = 9.6, TUBE_H = 7.2; // inches, a 12" diagonal 4:3 face
const DEAD_ZONE = 0.4;            // inches of unlit glass on each side
const DEAD_X = DEAD_ZONE / TUBE_W, DEAD_Y = DEAD_ZONE / TUBE_H;
const wrap = document.getElementById('screen-wrap');
function fitCanvas() {
  const pad = 16;
  // measure the space left between toolbar and status bar, not the
  // canvas itself (which would grow the area it is measured in)
  const toolbarH = document.getElementById('toolbar').offsetHeight;
  const statusH = document.getElementById('statusbar').offsetHeight;
  const w = Math.max(0, wrap.clientWidth - pad);
  const h = Math.max(0, Math.min(wrap.clientHeight, window.innerHeight - toolbarH - statusH) - pad);
  // the zoom scales the whole 4:3 box, so the aspect ratio (and with it
  // the shape of the characters) stays the same at every zoom level
  const boxW = Math.min(w, h * SCREEN_ASPECT) * zoom;
  const cssW = Math.floor(boxW), cssH = Math.floor(boxW / SCREEN_ASPECT);
  canvas.style.width = cssW + 'px';
  canvas.style.height = cssH + 'px';
  // the face is drawn at the display's own pixels, so the browser never
  // rescales it (a CSS stretch of the raster made strokes uneven)
  const dpr = window.devicePixelRatio || 1;
  const bw = Math.max(1, Math.round(cssW * dpr)), bh = Math.max(1, Math.round(cssH * dpr));
  if (canvas.width !== bw || canvas.height !== bh) {
    canvas.width = bw;
    canvas.height = bh;
  }
  present();
}

// present draws the raster (frame) into the face's active area with
// "sharp bilinear" scaling: first enlarged by whole dots (every dot the
// same size, no blur), then smoothly reduced to the exact size. Only the
// edges of the dots are blended, so every stroke of a glyph comes out
// the same width; plain nearest-neighbour stretching by a fraction makes
// some dots one pixel wider than others, and plain smoothing blurs.
const big = document.createElement('canvas');
const bigCtx = big.getContext('2d');
function present() {
  const W = canvas.width, H = canvas.height;
  tubeCtx.fillStyle = '#000';
  tubeCtx.fillRect(0, 0, W, H);
  if (!frame.width || !frame.height) return;
  const x0 = Math.round(W * DEAD_X), y0 = Math.round(H * DEAD_Y);
  const aw = W - 2 * x0, ah = H - 2 * y0;
  if (aw <= 0 || ah <= 0) return;
  const kx = Math.max(1, Math.ceil(aw / frame.width));
  const ky = Math.max(1, Math.ceil(ah / frame.height));
  if (big.width !== frame.width * kx || big.height !== frame.height * ky) {
    big.width = frame.width * kx;
    big.height = frame.height * ky;
  }
  bigCtx.imageSmoothingEnabled = false;
  bigCtx.drawImage(frame, 0, 0, big.width, big.height);
  tubeCtx.imageSmoothingEnabled = true;
  tubeCtx.imageSmoothingQuality = 'high';
  tubeCtx.drawImage(big, x0, y0, aw, ah);
}
// a move to a display with another pixel density (no resize event)
function watchPixelRatio() {
  if (!window.matchMedia) return;
  const mq = window.matchMedia('(resolution: ' + (window.devicePixelRatio || 1) + 'dppx)');
  if (!mq || !mq.addEventListener) return;
  mq.addEventListener('change', () => { fitCanvas(); watchPixelRatio(); }, { once: true });
}
watchPixelRatio();
window.addEventListener('resize', fitCanvas);

// Zoom: a factor on the window-filling size (100%). Below 100% the screen
// sits smaller in the middle of the window; above it #screen-wrap scrolls.
// Kept in steps of 10% between 50% and 200%, remembered across visits.
const ZOOM_MIN = 0.5, ZOOM_MAX = 2, ZOOM_STEP = 0.1;
const zoomResetBtn = document.getElementById('btn-zoom-reset');
let zoom = 1;
function setZoom(z) {
  // round to whole steps so repeated +/- never drift (0.1 is inexact)
  z = Math.round(z / ZOOM_STEP) * ZOOM_STEP;
  zoom = Math.min(ZOOM_MAX, Math.max(ZOOM_MIN, z));
  zoomResetBtn.textContent = Math.round(zoom * 100) + '%';
  fitCanvas();
}
document.getElementById('btn-zoom-in').onclick = () => { setZoom(zoom + ZOOM_STEP); saveSetting('zoom', zoom); canvas.focus(); };
document.getElementById('btn-zoom-out').onclick = () => { setZoom(zoom - ZOOM_STEP); saveSetting('zoom', zoom); canvas.focus(); };
zoomResetBtn.onclick = () => { setZoom(1); saveSetting('zoom', zoom); canvas.focus(); };
setZoom(typeof settings.zoom === 'number' ? settings.zoom : 1);

function setCanvasSize(cols, rows) {
  if (frame.width !== cols * cellW || frame.height !== rows * cellH) {
    frame.width = cols * cellW;
    frame.height = rows * cellH;
  }
}

// Before power-on show a blank 80x25 screen (24 rows + status row) at the
// terminal's real proportions, with a hint.
function drawPoweredOff() {
  setCanvasSize(80, 25);
  ctx.fillStyle = '#000';
  ctx.fillRect(0, 0, frame.width, frame.height);
  // the hint is a dim version of the chosen text colour (close to the
  // old fixed #1a6b2a for IBM green), so a colour change in Settings
  // shows even while the terminal is off
  ctx.fillStyle = rgbCSS(COLORS.normal.map((v) => Math.round(v * 0.55)));
  ctx.font = '28px monospace';
  ctx.textAlign = 'center';
  ctx.fillText(poweredOn ? '' : 'Powered off', frame.width / 2, frame.height / 2);
  present();
}

function open() {
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
  ws = new WebSocket(proto + '//' + location.host + '/ws');
  ws.onmessage = (ev) => {
    const m = JSON.parse(ev.data);
    if (m.type === 'font') buildAtlases(b64(m.font));
    else if (m.type === 'screen') {
      if (m.cellh) cellH = m.cellh;
      if (m.cellw) cellW = m.cellw;
      if (m.palette && m.palette.length === 16) {
        const key = m.palette.join(',');
        if (key !== lastPaletteKey) {
          lastPaletteKey = key;
          palette = m.palette;
          if (lastFont) buildAtlases(lastFont);
        }
      }
      if (m.model) showModel(m.model);
      cursor = { row: m.currow, col: m.curcol, on: m.curon, block: !!m.curblock,
        blink: !!m.curblink, top: m.curtop || 0, bot: m.curbot || 0 };
      if (m.lines) screenLines = m.lines;
      drawScreen(m.rows, m.cols, b64(m.cells));
      const post = m.post || 0;
      if (post === 0xAA) postPassed();
      statusLED.textContent = post === 0xAA ? '' :
        'POST ' + post.toString(16).toUpperCase().padStart(2, '0');
    } else if (m.type === 'sound') {
      playSound(m);
    } else if (m.type === 'ft' && m.ft) {
      handleFT(m.ft);
    } else if (m.type === 'traffic') {
      // bytes to / from the host, shown as nnnnKB TX / NNNNNKB RX
      const kb = (n) => Math.floor(n / 1024) + 'KB';
      document.getElementById('status-traffic').textContent =
        kb(m.tx) + ' TX / ' + kb(m.rx) + ' RX';
    } else if (m.type === 'status') {
      statusText.textContent = m.text;
      if (m.text.endsWith('powered on')) setPowered(true);
      if (m.text.endsWith('not emulated yet')) setPowered(false);
      if (m.text.startsWith('Connecting to')) {
        document.getElementById('status-traffic').textContent = '0KB TX / 0KB RX';
      }
      if (m.text.startsWith('Connected to')) setHostConnected(true);
      if (m.text.startsWith('Disconnected') || m.text.startsWith('Host session ended') ||
          m.text.startsWith('Cannot connect') || m.text === 'Powered off') {
        setHostConnected(false);
      }
    }
  };
  // The terminal starts powered off; the user switches it on.
  ws.onclose = () => { statusText.textContent = 'Disconnected from server'; };
}

function send(m) {
  if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(m));
}

// Power switch. The terminal starts powered off; the button switches it
// on and off. The state follows the server's status messages.
const powerBtn = document.getElementById('btn-power');
let poweredOn = false;

function setPowered(on) {
  poweredOn = on;
  if (!on) connectAfterPOST = false;
  if (!on) toneOff();
  // SETUP (status bar) is only offered while the terminal is on
  document.getElementById('setup-link').style.display = on ? '' : 'none';
  document.getElementById('print-link').style.display = on ? '' : 'none';
  powerBtn.innerHTML = on ? '&#x23FB; Power off' : '&#x23FB; Power on';
  powerBtn.className = on ? 'power-on' : 'power-off';
  if (!on) {
    setRunningTerminal('');
    lastScreen = null; // stop blink redraws of the old screen
    drawPoweredOff();
  }
}

function powerOn() {
  setRunningTerminal(terminalSelect.value);
  send({ type: 'power', terminal: terminalSelect.value, codepage: codepageSelect.value });
  canvas.focus();
}

powerBtn.onclick = () => {
  if (poweredOn) {
    send({ type: 'poweroff' });
    setPowered(false);
  } else {
    powerOn();
  }
};

// Connect / Disconnect: the button follows the host session state, which
// the server reports in status messages.
const connectBtn = document.getElementById('btn-connect');
let hostConnected = false;
function setHostConnected(on) {
  hostConnected = on;
  connectBtn.textContent = on ? 'Disconnect' : 'Connect';
  connectBtn.className = on ? 'disconnect' : ''; // red while connected, as in web5250
  // file transfer is offered while a host session is up
  document.getElementById('transfer-link').style.display = on ? '' : 'none';
  if (!on && typeof ftHostGone === 'function') ftHostGone();
}
connectBtn.onclick = () => {
  if (hostConnected) {
    send({ type: 'disconnect' });
    return;
  }
  // remember the last host used, even if typed without leaving the field
  // (not the host a locked server imposes)
  if (!defaults.locked) {
    saveSetting('host', hostInput.value.trim());
    saveSetting('port', portInput.value.trim());
  }
  if (!poweredOn) {
    // a terminal that is off goes through a normal power-on first: POST,
    // then the IBM logo; the connection follows once POST has passed
    connectAfterPOST = true;
    statusText.textContent = 'Powering on; connecting after the self-test';
    powerOn();
    return;
  }
  sendConnect();
};

// connectAfterPOST: Connect was pressed while the terminal was off; it
// connects when the terminal reports POST passed (code AA), after the
// logo has been shown for a moment.
let connectAfterPOST = false;
const LOGO_SHOW_MS = 1500;

function sendConnect() {
  send({
    type: 'connect',
    host: hostInput.value,
    port: portInput.value,
    codepage: codepageSelect.value,
  });
}

function postPassed() {
  if (!connectAfterPOST) return;
  connectAfterPOST = false;
  setTimeout(() => { if (poweredOn) sendConnect(); }, LOGO_SHOW_MS);
}

// ── Copy and paste ──────────────────────────────────────────────────
//
// Drag with the mouse over the screen to select a rectangle; Cmd+C
// (macOS) or Ctrl+C copies its text. Cmd/Ctrl+V types the clipboard text
// through the emulated keyboard (the terminal and the 3270 control unit
// apply their usual field rules); a plain click clears the selection.

const IS_MAC = /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent || '');
let sel = null;          // {a: {r, c}, b: {r, c}} in screen cells
let selecting = false;
let screenLines = [];    // displayed text per row, from the server

function selBounds() {
  return {
    r0: Math.min(sel.a.r, sel.b.r), r1: Math.max(sel.a.r, sel.b.r),
    c0: Math.min(sel.a.c, sel.b.c), c1: Math.max(sel.a.c, sel.b.c),
  };
}

// cellAt maps a mouse position to a screen cell, through the face's
// on-screen size and the dead zone around the raster (a click in the
// dead zone counts as the nearest cell).
function cellAt(ev) {
  if (!lastScreen) return null;
  const rect = canvas.getBoundingClientRect();
  const u = ((ev.clientX - rect.left) / rect.width - DEAD_X) / (1 - 2 * DEAD_X);
  const v = ((ev.clientY - rect.top) / rect.height - DEAD_Y) / (1 - 2 * DEAD_Y);
  const c = Math.floor(u * lastScreen.cols);
  const r = Math.floor(v * lastScreen.rows);
  return {
    r: Math.max(0, Math.min(lastScreen.rows - 1, r)),
    c: Math.max(0, Math.min(lastScreen.cols - 1, c)),
  };
}

function redraw() {
  if (lastScreen) drawScreen(lastScreen.rows, lastScreen.cols, lastScreen.cells);
}

// downAt is where the mouse button went down, to tell a click (moves the
// cursor) from a drag (selects for copying): a hand that drifts a few
// pixels over a cell edge still clicks.
let downAt = null;
const CLICK_SLOP_PX = 5;

// The click that brings the window (or the screen) into focus only
// focuses: it must not move the cursor, or the cursor would land wherever
// the mouse happened to be (typing then fails with 0005). focusClick is
// set when the window loses the focus and cleared shortly after it comes
// back, so a window focused from the keyboard (Cmd+Tab) does not swallow
// a later, deliberate click.
let focusClick = !document.hasFocus();
let focusTimer = null;
window.addEventListener('blur', () => {
  clearTimeout(focusTimer); // a pending clear belongs to the old focus
  focusClick = true;
});
window.addEventListener('focus', () => {
  clearTimeout(focusTimer);
  focusTimer = setTimeout(() => { focusClick = false; }, 300);
});
let clickFocuses = false; // the current mousedown was a focus click

canvas.addEventListener('mousedown', (ev) => {
  if (ev.button !== 0) return;
  clickFocuses = focusClick || document.activeElement !== canvas;
  focusClick = false;
  const cell = cellAt(ev);
  if (!cell) return;
  downAt = { x: ev.clientX, y: ev.clientY };
  sel = { a: cell, b: cell };
  selecting = true;
  canvas.focus();
  redraw();
});
canvas.addEventListener('mousemove', (ev) => {
  if (!selecting) {
    // hovering: a hand over a link, with the link as the tooltip
    const href = linkAt(cellAt(ev));
    canvas.style.cursor = href ? 'pointer' : '';
    const title = !href ? '' : isBBSLink(href) ? href + ' (click = PF22)' : href;
    if (canvas.title !== title) canvas.title = title;
    return;
  }
  const cell = cellAt(ev);
  if (cell) {
    sel.b = cell;
    redraw();
  }
});
window.addEventListener('mouseup', (ev) => {
  if (!selecting) return;
  selecting = false;
  const still = downAt && Math.hypot(ev.clientX - downAt.x, ev.clientY - downAt.y) < CLICK_SLOP_PX;
  if (sel && (still || (sel.a.r === sel.b.r && sel.a.c === sel.b.c))) {
    // a click (no drag) on a link follows it (activateLink); elsewhere it
    // moves the cursor there, except on the status row. The click that
    // only focused the screen does neither.
    const href = clickFocuses ? null : linkAt(sel.a);
    if (href) {
      activateLink(href, sel.a);
    } else if (hostConnected && lastScreen && sel.a.r < lastScreen.rows - 1 && !clickFocuses) {
      send({ type: 'cursor', row: sel.a.r, col: sel.a.c });
    }
    sel = null;
  }
  redraw();
});

function selectionText() {
  const b = selBounds();
  const out = [];
  for (let r = b.r0; r <= b.r1; r++) {
    const line = screenLines[r] || '';
    out.push(line.slice(b.c0, b.c1 + 1).replace(/\s+$/, ''));
  }
  return out.join('\n');
}

function copySelection() {
  const text = selectionText();
  if (navigator.clipboard && window.isSecureContext) {
    navigator.clipboard.writeText(text).catch(() => copyFallback(text));
  } else {
    copyFallback(text);
  }
  statusText.textContent = 'Copied ' + text.length + ' characters';
}

// copyFallback copies through a temporary text area, for pages served
// over plain HTTP where the clipboard API is not available.
function copyFallback(text) {
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  document.body.appendChild(ta);
  ta.select();
  try { document.execCommand('copy'); } catch (e) { /* nothing more to try */ }
  document.body.removeChild(ta);
  canvas.focus();
}

// The terminal types at most this many characters of one paste (the
// server drops the rest, emu.MaxPasteChars); cutting here also keeps the
// message well under the server's WebSocket message limit.
const MAX_PASTE = 8192;

function pasteText(text) {
  if (!text || !poweredOn) return;
  const chars = Array.from(text);
  let note = '';
  if (chars.length > MAX_PASTE) {
    text = chars.slice(0, MAX_PASTE).join('');
    note = ' (cut from ' + chars.length + ')';
  }
  send({ type: 'paste', text: text });
  statusText.textContent = 'Pasting ' + Array.from(text).length + ' characters' + note;
}

// Paste without asking for clipboard permission: reading the clipboard
// through navigator.clipboard makes Chrome/Brave show a "Share
// clipboard?" prompt. Instead, Cmd/Ctrl+V moves the focus to an invisible
// text box; the browser pastes into it as for any text field (no
// prompt), the paste event hands over the text, and the focus returns to
// the screen.
const pasteSink = document.createElement('textarea');
pasteSink.style.position = 'fixed';
pasteSink.style.left = '-10000px';
pasteSink.style.top = '0';
pasteSink.style.opacity = '0';
pasteSink.tabIndex = -1;
document.body.appendChild(pasteSink);

function armPaste() {
  pasteSink.value = '';
  pasteSink.focus();
}

pasteSink.addEventListener('paste', (ev) => {
  ev.preventDefault();
  // the focus moves back to the screen below, so the document handler
  // would see the screen focused and paste the text a second time
  ev.stopPropagation();
  pasteText(ev.clipboardData ? ev.clipboardData.getData('text/plain') : '');
  canvas.focus();
});
// back to the screen also when nothing was pasted (empty clipboard)
pasteSink.addEventListener('keyup', () => canvas.focus());

// a browser that delivers the paste event to the focused screen itself
document.addEventListener('paste', (ev) => {
  if (document.activeElement !== canvas) return; // e.g. the host field
  ev.preventDefault();
  pasteText(ev.clipboardData ? ev.clipboardData.getData('text/plain') : '');
});

// ── Keyboard mapping (ported from web5250) ─────────────────────────
//
// A PC key combination can be mapped to a function of the terminal's IBM
// 122-key keyboard (Reset, PF13, Field Exit, ...); pressing it presses
// that terminal key. Every other key types as the key in the same
// position. Ctrl, Alt and Meta are only shortcut modifiers here: on the
// 122-key keyboard the key in the PC's left-Ctrl position is Reset.

// Default mapping of PC keys to 3270 functions (as in x3270 and most
// 3270 emulators).
const DEFAULT_KEYMAP = {
  'Enter': 'Enter',
  'F1': 'PF1', 'F2': 'PF2', 'F3': 'PF3', 'F4': 'PF4', 'F5': 'PF5',
  'F6': 'PF6', 'F7': 'PF7', 'F8': 'PF8', 'F9': 'PF9', 'F10': 'PF10',
  'F11': 'PF11', 'F12': 'PF12',
  'Shift+F1': 'PF13', 'Shift+F2': 'PF14', 'Shift+F3': 'PF15',
  'Shift+F4': 'PF16', 'Shift+F5': 'PF17', 'Shift+F6': 'PF18',
  'Shift+F7': 'PF19', 'Shift+F8': 'PF20', 'Shift+F9': 'PF21',
  'Shift+F10': 'PF22', 'Shift+F11': 'PF23', 'Shift+F12': 'PF24',
  'PageUp': 'PF7',
  'PageDown': 'PF8',
  'Escape': 'Reset',
  'Pause': 'Attn',
  'Shift+Escape': 'Clear',
  'Ctrl+1': 'PA1', 'Ctrl+2': 'PA2', 'Ctrl+3': 'PA3',
  'Ctrl+p': 'Print',
  'Ctrl+s': 'SysReq',
  'Ctrl+d': 'Dup',
  'Ctrl+f': 'FieldMark',
  'Ctrl+e': 'EraseEOF',
  'End': 'EraseEOF',
  'RightAlt': 'Enter',
  'Home': 'Home',
  'Insert': 'Insert',
  'Delete': 'Delete',
  'Shift+Tab': 'BackTab',
  'Ctrl+Backspace': 'ErInp',
  'Ctrl+Enter': 'NewLine',
};

// Every 3270 function that can be mapped to a PC key.
const ALL_FUNCTIONS = [
  'Enter', 'NewLine', 'Print',
  'PF1', 'PF2', 'PF3', 'PF4', 'PF5', 'PF6', 'PF7', 'PF8', 'PF9', 'PF10', 'PF11', 'PF12',
  'PF13', 'PF14', 'PF15', 'PF16', 'PF17', 'PF18', 'PF19', 'PF20', 'PF21', 'PF22', 'PF23', 'PF24',
  'PA1', 'PA2', 'PA3', 'Clear', 'SysReq', 'Attn',
  'Reset', 'EraseEOF', 'ErInp', 'Dup', 'FieldMark',
  'Home', 'Insert', 'Delete', 'BackTab', 'Setup',
];

// Functions whose key on the terminal keyboard is not confirmed yet.
const NOT_YET_KNOWN = new Set([]);

const FUNCTION_DESCRIPTIONS = {
  'Enter': 'Enter - send the screen to the host',
  'NewLine': 'New Line - first input field on the next line',
  'Print': 'Print - local copy of the screen (the computer\'s print dialog)',
  'PA1': 'Program Attention 1', 'PA2': 'Program Attention 2',
  'PA3': 'Program Attention 3',
  'Clear': 'Clear the screen (and tell the host)',
  'SysReq': 'System Request',
  'Attn': 'Attention',
  'Reset': 'Reset - unlock the keyboard after an input error',
  'EraseEOF': 'Erase to end of field',
  'ErInp': 'Erase Input - clear all input fields',
  'Dup': 'Duplicate field',
  'FieldMark': 'Field Mark',
  'Home': 'Home - first input field on the screen',
  'Insert': 'Toggle Insert mode',
  'Delete': 'Delete character',
  'BackTab': 'Back Tab - previous input field',
  'Setup': 'Setup - the terminal setup menu (also: click SETUP below the screen)',
};

const KEYMAP_STORE = 'webibm3483-keymap';
let keymap = {};

function loadKeymap() {
  try {
    const saved = readStore(KEYMAP_COOKIE, KEYMAP_STORE);
    keymap = saved ? JSON.parse(saved) : Object.assign({}, DEFAULT_KEYMAP);
  } catch (e) {
    keymap = Object.assign({}, DEFAULT_KEYMAP);
  }
}

function saveKeymap() {
  writeStore(KEYMAP_COOKIE, KEYMAP_STORE, JSON.stringify(keymap));
}

// getKeyId names a key combination like web5250 does ("Ctrl+Shift+F3").
function getKeyId(e) {
  if (e.code === 'AltRight') return 'RightAlt';
  if (e.code === 'MetaRight') return 'RightMeta';
  if (['Control', 'Shift', 'Alt', 'Meta'].includes(e.key)) return null;
  const parts = [];
  if (e.ctrlKey) parts.push('Ctrl');
  if (e.shiftKey) parts.push('Shift');
  if (e.altKey) parts.push('Alt');
  if (e.metaKey) parts.push('Meta');
  let keyName = e.key;
  if (/^F([1-9]|1[0-9]|2[0-4])$/.test(e.code)) keyName = e.code;
  parts.push(keyName);
  return parts.join('+');
}

// Physical Shift keys that are currently down on the terminal keyboard;
// a mapped function is sent without them (Shift+F1 is PF13, not
// Shift+PF1), and they are pressed again afterwards.
const heldShift = new Set();
// Function currently held down for each PC key (e.code), for the release.
const activeFn = {};

function sendKey(code, down) { send({ type: 'key', code: code, down: down }); }

function onKey(ev, down) {
  if (ev.code === 'F5' && ev.ctrlKey) return; // keep a browser reload key
  // Copy and paste use the platform's usual shortcut: Cmd on macOS,
  // Ctrl on Linux and Windows.
  const mod = IS_MAC ? ev.metaKey : ev.ctrlKey;
  const k = (ev.key || '').toLowerCase();
  if (mod && k === 'c' && sel) {
    ev.preventDefault();
    if (down) copySelection();
    return;
  }
  if (mod && k === 'v') {
    // no preventDefault: the browser's own paste goes to the paste box
    if (down) armPaste();
    return;
  }
  // macOS app and system shortcuts (Cmd-Q, Cmd-W, Cmd-H, Cmd-M, ...) are
  // left to the app unless mapped to a terminal function: WKWebView hands
  // Cmd keys to the page first, and a preventDefault here kept them from
  // the app menu (Cmd-Q did nothing). Cmd never types on the terminal.
  if (IS_MAC && ev.metaKey && !keymap[getKeyId(ev)]) return;
  ev.preventDefault();
  if (down) {
    const fn = keymap[getKeyId(ev)];
    if (fn === 'Print') {
      printScreen(); // local copy: the computer's print dialog
      return;
    }
    if (fn) {
      for (const s of heldShift) sendKey(s, false);
      activeFn[ev.code] = fn;
      // Auto-repeat arrives as repeated make codes, as from a typematic
      // keyboard
      sendKey('fn:' + fn, true);
      return;
    }
  } else if (activeFn[ev.code]) {
    sendKey('fn:' + activeFn[ev.code], false);
    delete activeFn[ev.code];
    for (const s of heldShift) sendKey(s, true);
    return;
  }
  // Alt (+ Shift) + F1-F12 that are not mapped go to the terminal as
  // Alt + PF1-PF12: the terminals' local panels use them (the 3472's
  // Test and Setup panels)
  const pf = /^F([1-9]|1[0-2])$/.exec(ev.code);
  if (pf && ev.altKey && !ev.ctrlKey && !ev.metaKey) {
    const fn = (ev.shiftKey ? 'AltShiftPF' : 'AltPF') + pf[1];
    if (down) {
      for (const s of heldShift) sendKey(s, false);
      activeFn[ev.code] = fn;
      sendKey('fn:' + fn, true);
    }
    return;
  }
  if (ev.ctrlKey || ev.altKey || ev.metaKey) return; // unmapped shortcut
  if (ev.code === 'CapsLock' && IS_MAC) {
    // macOS reports Caps Lock as keydown when it turns on and keyup when
    // it turns off; the terminal toggles on each press, so every event
    // is one press and release of the key
    sendKey('CapsLock', true);
    setTimeout(() => sendKey('CapsLock', false), 50);
    return;
  }
  if (ev.code === 'ShiftLeft' || ev.code === 'ShiftRight') {
    if (down) heldShift.add(ev.code); else heldShift.delete(ev.code);
  }
  if (down) heldKeys.add(ev.code); else heldKeys.delete(ev.code);
  sendKey(ev.code, down);
}

// Keys still down when the screen loses the focus (switching windows)
// never get their keyup: release them, or a non-repeating key (Enter,
// Field Exit, Reset) would stay "held" and ignore every later press.
const heldKeys = new Set();
function releaseAll() {
  for (const code of Object.keys(activeFn)) {
    sendKey('fn:' + activeFn[code], false);
    delete activeFn[code];
  }
  for (const code of heldKeys) sendKey(code, false);
  heldKeys.clear();
  heldShift.clear();
}
canvas.addEventListener('blur', releaseAll);
window.addEventListener('blur', releaseAll);
canvas.addEventListener('keydown', (ev) => { if (!listeningFor) onKey(ev, true); });
canvas.addEventListener('keyup', (ev) => { if (!listeningFor) onKey(ev, false); });

// Keys pressed while the focus is elsewhere on the page (a toolbar or
// status-bar button after a click, the page itself) also belong to the
// terminal: otherwise Tab would move the browser's focus instead of
// moving to the next input field. Text fields (host, port, settings) and
// the open Settings dialog keep their keys.
function typingInForm(el) {
  if (!el) return false;
  const tag = el.tagName;
  return tag === 'INPUT' || tag === 'SELECT' || tag === 'TEXTAREA' || el.isContentEditable;
}
for (const [type, down] of [['keydown', true], ['keyup', false]]) {
  document.addEventListener(type, (ev) => {
    if (ev.target === canvas || listeningFor || overlay.classList.contains('visible')) return;
    if (ftDialogOpen()) return; // the transfer dialog keeps its keys
    if (typingInForm(ev.target)) return;
    if (!poweredOn) return;
    canvas.focus();
    onKey(ev, down);
  });
}
canvas.addEventListener('click', () => canvas.focus());

// ── Settings dialog ────────────────────────────────────────────────

let listeningFor = null; // function whose key is being captured
const overlay = document.getElementById('modal-overlay');

function keyFor(fn) {
  for (const [k, v] of Object.entries(keymap)) if (v === fn) return k;
  return '(unassigned)';
}

function openSettings() {
  const list = document.getElementById('keymap-list');
  list.innerHTML = '';
  for (const fn of ALL_FUNCTIONS) {
    const row = document.createElement('div');
    row.className = 'keymap-row';
    const label = document.createElement('span');
    label.className = 'keymap-fn';
    const nameEl = document.createElement('span');
    nameEl.textContent = fn;
    label.appendChild(nameEl);
    let desc = FUNCTION_DESCRIPTIONS[fn] || '';
    if (NOT_YET_KNOWN.has(fn)) desc += ' (terminal key not identified yet)';
    if (desc) {
      const d = document.createElement('span');
      d.className = 'keymap-fn-desc';
      d.textContent = desc;
      label.appendChild(d);
    }
    const keyBtn = document.createElement('span');
    keyBtn.className = 'keymap-key';
    keyBtn.textContent = keyFor(fn);
    keyBtn.dataset.fn = fn;
    const cancelBtn = document.createElement('button');
    cancelBtn.className = 'keymap-cancel';
    cancelBtn.textContent = 'Cancel';
    cancelBtn.style.display = 'none';
    cancelBtn.onclick = (evt) => {
      evt.stopPropagation();
      keyBtn.className = 'keymap-key';
      keyBtn.textContent = keyFor(fn);
      cancelBtn.style.display = 'none';
      listeningFor = null;
    };
    keyBtn.onclick = () => {
      list.querySelectorAll('.listening').forEach((p) => {
        p.className = 'keymap-key';
        p.textContent = keyFor(p.dataset.fn);
      });
      list.querySelectorAll('.keymap-cancel').forEach((b) => { b.style.display = 'none'; });
      listeningFor = fn;
      keyBtn.className = 'keymap-key listening';
      keyBtn.textContent = 'Press a key...';
      cancelBtn.style.display = 'inline-block';
    };
    row.appendChild(label);
    row.appendChild(cancelBtn);
    row.appendChild(keyBtn);
    list.appendChild(row);
  }
  overlay.className = 'visible';
}

function closeSettings() {
  overlay.className = '';
  listeningFor = null;
  canvas.focus();
}

document.getElementById('btn-settings').onclick = openSettings;
document.getElementById('btn-settings-close').onclick = closeSettings;
document.getElementById('btn-settings-done').onclick = closeSettings;
document.getElementById('btn-keymap-reset').onclick = () => {
  keymap = Object.assign({}, DEFAULT_KEYMAP);
  saveKeymap();
  openSettings();
};

// While the dialog is open: capture a key for the selected function, or
// close the dialog with Escape when nothing is being captured.
document.addEventListener('keydown', (e) => {
  if (!overlay.classList.contains('visible')) return;
  if (e.key === 'Escape' && !listeningFor) {
    e.preventDefault();
    closeSettings();
    return;
  }
  if (!listeningFor) return;
  e.preventDefault();
  e.stopPropagation();
  const keyId = getKeyId(e);
  if (!keyId) return;
  for (const [k, v] of Object.entries(keymap)) if (v === listeningFor) delete keymap[k];
  keymap[keyId] = listeningFor;
  saveKeymap();
  const btn = document.querySelector('[data-fn="' + listeningFor + '"]');
  if (btn) {
    btn.className = 'keymap-key';
    btn.textContent = keyId;
  }
  document.querySelectorAll('.keymap-cancel').forEach((b) => { b.style.display = 'none'; });
  listeningFor = null;
}, true);

loadKeymap();

// SETUP in the status bar presses the terminal's Setup key, so users do
// not need to know the key combination; the firmware then opens Setup.
document.getElementById('setup-link').onclick = (ev) => {
  ev.preventDefault();
  if (!poweredOn) return; // hidden while off; ignore a stray click
  // Hold the key about as long as a finger would: the firmware does not
  // take a press and release that arrive at the same instant as the
  // Setup key (its own test holds the key ~130 ms).
  sendKey('fn:Setup', true);
  setTimeout(() => sendKey('fn:Setup', false), 150);
  canvas.focus();
};

// Host codepage (EBCDIC <-> characters), kept in the browser like web5250.
const codepageSelect = document.getElementById('codepage-select');
if (settings.codepage) codepageSelect.value = settings.codepage;
codepageSelect.addEventListener('change', () => saveSetting('codepage', codepageSelect.value));

// Text colour (Settings > Display): the terminal's colours, or a mono
// phosphor: IBM green, DEC amber, white or 3279 blue.
const colorSelect = document.getElementById('color-select');
function applyColor(name) {
  const p = PHOSPHORS[name] || PHOSPHORS.green;
  // "colour" keeps green for the powered-off hint
  COLORS.normal = p.normal;
  COLORS.high = p.high;
  if (lastFont) buildAtlases(lastFont);
  if (lastScreen) drawScreen(lastScreen.rows, lastScreen.cols, lastScreen.cells);
  else if (!poweredOn) drawPoweredOff();
}
if (settings.color && (PHOSPHORS[settings.color] || settings.color === 'colour')) {
  colorSelect.value = settings.color;
}
applyColor(colorSelect.value);
colorSelect.addEventListener('change', () => {
  saveSetting('color', colorSelect.value);
  applyColor(colorSelect.value);
});

// Monitor (Settings, shown while a 3472 runs): colour (default) or a
// green, white or amber phosphor, taking effect at once (glyph atlases
// rebuilt, screen redrawn).
const phosphorSelect = document.getElementById('phosphor-select');
if (settings.phosphor && (PHOSPHORS[settings.phosphor] || settings.phosphor === 'colour')) {
  phosphorSelect.value = settings.phosphor;
}
phosphorSelect.addEventListener('change', () => {
  saveSetting('phosphor', phosphorSelect.value);
  redrawColours();
});

// redrawColours rebuilds the coloured glyphs and redraws the screen.
function redrawColours() {
  if (lastFont) buildAtlases(lastFont);
  if (lastScreen) drawScreen(lastScreen.rows, lastScreen.cols, lastScreen.cells);
}

// setRunningTerminal records the model switched on and shows the colour
// setting that fits it: Monitor for a model sold with a choice of
// monitor, Text colour otherwise.
function setRunningTerminal(t) {
  runningTerminal = t;
  document.getElementById('phosphor-item').style.display = hasMonitorChoice() ? '' : 'none';
  document.getElementById('color-item').style.display = hasMonitorChoice() ? 'none' : '';
  redrawColours();
}

// ── Sound ───────────────────────────────────────────────────────────
//
// The terminal's speaker, as the firmware drives it (server "sound"
// messages): a tone switched on and off (the alarm: ~0.8 s for the host,
// ~0.2 s for local errors, a short beep at power-on) and a click per key.
// Volume 0-31 comes from the terminal's own Setup choices. The pitch is
// not known from the hardware; 1 kHz is a guess. Browsers allow audio
// only after a user gesture, so the AudioContext starts on the first key
// press or click.
let audio = null;
let tone = null;          // {osc, gain} while a tone sounds
let lastClicks = 0;
const soundSelect = document.getElementById('sound-select');
if (settings.sound === 'off' || settings.sound === 'on') soundSelect.value = settings.sound;
soundSelect.addEventListener('change', () => {
  saveSetting('sound', soundSelect.value);
  if (soundSelect.value === 'off') toneOff();
});
function soundOn() { return soundSelect.value !== 'off'; }
// "Mute keyboard click" silences only the clicks; the alarm still sounds
const muteClick = document.getElementById('mute-click');
muteClick.checked = settings.muteClick === true;
muteClick.addEventListener('change', () => saveSetting('muteClick', muteClick.checked));

function audioReady() {
  if (!audio) {
    const AC = window.AudioContext || window.webkitAudioContext;
    if (!AC) return null;
    audio = new AC();
  }
  if (audio.state === 'suspended') audio.resume();
  return audio;
}
for (const ev of ['keydown', 'mousedown']) {
  window.addEventListener(ev, () => {
    if (!soundOn()) return;
    audioReady();
    if (clickStyle.value === 'realistic') loadRecordedClicks();
  }, true);
}

function gainFor(volume) { return Math.max(0, Math.min(31, volume)) / 31 * 0.25; }

function toneOn(volume) {
  const a = audioReady();
  if (!a || tone) return;
  const osc = a.createOscillator();
  const gain = a.createGain();
  osc.type = 'square';
  osc.frequency.value = 1000;
  gain.gain.value = gainFor(volume) * 0.5; // square waves sound loud
  osc.connect(gain).connect(a.destination);
  osc.start();
  tone = { osc: osc, gain: gain };
}

function toneOff() {
  if (!tone) return;
  // a 5 ms fade avoids a pop at the end of the tone
  const t = audio.currentTime;
  tone.gain.gain.setTargetAtTime(0, t, 0.005);
  tone.osc.stop(t + 0.03);
  tone = null;
}

// Realistic key click (Settings > Keyboard click): four keystrokes of a
// real IBM 3477 with its 122-key keyboard, cut from a video
// (leela.pocnet.net/~poc/3477.mov, 0:34.99, 0:35.56, 0:36.15, 0:44.42).
// Each is the buckling-spring clack alone. A narrow 3,520 Hz tone heard
// on only a third of the presses in the video (not part of the key
// press), and the room's steady tones at 2.5 and 5.6 kHz, were notched
// out. Also high-passed at 80 Hz, low-passed at 6 kHz, gated, faded,
// peak -3 dBFS. Each key plays one of them at random, as real
// keystrokes never sound alike.
const clickStyle = document.getElementById('click-style');
if (settings.clickStyle === 'synthetic' || settings.clickStyle === 'realistic') {
  clickStyle.value = settings.clickStyle;
}
clickStyle.addEventListener('change', () => {
  saveSetting('clickStyle', clickStyle.value);
  if (clickStyle.value === 'realistic') loadRecordedClicks();
});
let recordedClicks = null; // AudioBuffers, once loaded and decoded
let recordedLoading = false;
function loadRecordedClicks() {
  const a = audioReady();
  if (!a || recordedClicks || recordedLoading) return;
  recordedLoading = true;
  const files = [1, 2, 3, 4].map((i) => '/static/sounds/key-click-' + i + '.wav');
  Promise.all(files.map((f) => fetch(f)
    .then((r) => r.arrayBuffer())
    .then((b) => new Promise((ok, bad) => a.decodeAudioData(b, ok, bad)))))
    .then((bufs) => { recordedClicks = bufs; })
    .catch(() => { recordedLoading = false; }); // try again next time
}

function recordedClick(volume) {
  const a = audioReady();
  if (!a) return false;
  if (!recordedClicks) { loadRecordedClicks(); return false; }
  const src = a.createBufferSource();
  src.buffer = recordedClicks[Math.floor(Math.random() * recordedClicks.length)];
  const gain = a.createGain();
  // the recordings peak at -3 dBFS; 1.25 is half the first level (2.5),
  // lowered on request
  gain.gain.value = gainFor(volume) * 1.25;
  src.connect(gain).connect(a.destination);
  src.start();
  return true;
}

// click plays one key click: the recorded one when chosen (and loaded),
// else the synthetic one. A short 3 kHz square-wave burst (CLICK_HZ:
// ~6 kHz first, halved on request) excites a "hollow" body: two resonant
// band-pass filters (an octave below the click, and at the click pitch)
// that ring for a few milliseconds, and a low-pass that removes the
// harsh square-wave overtones. The burst alone sounded thin and bright.
const CLICK_HZ = 3000;      // pitch of the exciting burst
const CLICK_BODY_HZ = 1500; // main resonance (the "hollow" body)
const CLICK_BODY_Q = 9;     // higher Q = longer, more hollow ring
const CLICK_LOWPASS_HZ = 3500;
function click(volume) {
  if (clickStyle.value === 'realistic' && recordedClick(volume)) return;
  const a = audioReady();
  if (!a) return;
  // 15 ms buffer: 4 ms of burst, then silence for the resonances to ring
  const n = Math.floor(a.sampleRate * 0.015);
  const burst = Math.floor(a.sampleRate * 0.004);
  const buf = a.createBuffer(1, n, a.sampleRate);
  const d = buf.getChannelData(0);
  const period = a.sampleRate / CLICK_HZ; // samples per square-wave period
  for (let i = 0; i < burst; i++) {
    d[i] = ((i % period) < period / 2 ? 1 : -1) * Math.exp(-i / (burst / 4));
  }
  const src = a.createBufferSource();
  src.buffer = buf;
  const body = a.createBiquadFilter();  // the hollow resonance
  body.type = 'bandpass';
  body.frequency.value = CLICK_BODY_HZ;
  body.Q.value = CLICK_BODY_Q;
  const top = a.createBiquadFilter();   // a little of the click pitch
  top.type = 'bandpass';
  top.frequency.value = CLICK_HZ;
  top.Q.value = 5;
  const topGain = a.createGain();
  topGain.gain.value = 0.35;
  const lp = a.createBiquadFilter();
  lp.type = 'lowpass';
  lp.frequency.value = CLICK_LOWPASS_HZ;
  const out = a.createGain();
  // band-pass filters lose level; make up for it
  out.gain.value = gainFor(volume) * 3;
  src.connect(body).connect(lp);
  src.connect(top).connect(topGain).connect(lp);
  lp.connect(out).connect(a.destination);
  src.start();
}

function playSound(m) {
  const clicks = m.clicks || 0;
  // a new terminal (power cycle) counts from 0 again
  const newClicks = clicks >= lastClicks ? clicks - lastClicks : clicks;
  lastClicks = clicks;
  if (!soundOn()) { toneOff(); return; }
  if (!muteClick.checked) {
    for (let i = 0; i < Math.min(newClicks, 3); i++) click(m.volume || 0);
  }
  if (m.tone) toneOn(m.volume || 0); else toneOff();
}

// Toolbar buttons must not keep the keyboard focus: Space or Enter typed
// for the terminal would press them again (e.g. Disconnect).
for (const b of document.querySelectorAll('#toolbar button')) {
  b.addEventListener('click', () => canvas.focus());
}

// Version label at the top right of the screen
const versionLabel = document.getElementById('version-label');
if (versionLabel && defaults.version) versionLabel.textContent = defaults.version;

drawPoweredOff();
open();


// ── Local screen print ──────────────────────────────────────────────
//
// The 3270 Print function (a local copy of the screen; Ctrl+P or the
// PRINT button) prints through the computer's own print dialog (on
// macOS the system one): the screen's text as the server sends it for
// copying (non-display fields are blank), without the status line, in a
// fixed-width font, black on white.
function printScreen() {
  if (!poweredOn || !screenLines.length) return;
  const lines = screenLines.slice(0, -1); // without the OIA row
  while (lines.length && !lines[lines.length - 1].trim()) lines.pop();
  const esc = (t) => t.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
  const cols = Math.max(80, ...lines.map((l) => l.length));
  const frame = document.createElement('iframe');
  frame.style.position = 'fixed';
  frame.style.width = '0';
  frame.style.height = '0';
  frame.style.border = '0';
  document.body.appendChild(frame);
  const doc = frame.contentWindow.document;
  doc.open();
  doc.write('<!DOCTYPE html><html><head><meta charset="UTF-8"><title>IBM 3483 screen</title>' +
    '<style>@page { size: ' + (cols > 80 ? 'landscape' : 'portrait') + '; margin: 15mm; }' +
    'body { margin: 0; } pre { font: 10pt "IBM Plex Mono", "Courier New", monospace;' +
    ' color: #000; white-space: pre; }</style></head><body><pre>' +
    esc(lines.join('\n')) + '</pre></body></html>');
  doc.close();
  frame.contentWindow.focus();
  frame.contentWindow.print();
  // the dialog blocks until closed; remove the frame afterwards
  setTimeout(() => frame.remove(), 1000);
  canvas.focus();
}

document.getElementById('print-link').onclick = (ev) => {
  ev.preventDefault();
  printScreen();
};


// ── IND$FILE file transfer ──────────────────────────────────────────
//
// Ported from ../tsu's web3270. TRANSFER (status bar) opens the dialog;
// Start sends ft_start and the server types the IND$FILE command into
// the host screen's input field, so the host must be waiting for a
// command (TSO READY, ISPF option 6, CMS Ready). The file is streamed
// both ways: an upload is read slice by slice in answer to the server's
// "want" messages, a download arrives as begin, chunks, end.

const ftOverlay = document.getElementById('ft-overlay');
let ftInProgress = false;

function ftDialogOpen() {
  const o = document.getElementById('ft-overlay');
  return !!o && o.classList.contains('visible');
}

function ftEl(id) { return document.getElementById(id); }
function ftChecked(name) { return document.querySelector('input[name="' + name + '"]:checked').value; }
function ftError(text) { ftEl('ft-error').textContent = text || ''; }

// Save as: the File System Access API (Browse, Chromium only) writes the
// download straight into a file the user picked; elsewhere the typed name
// is used for an ordinary download (in the desktop app a save panel asks
// where). The handle is captured under the Browse click because
// showSaveFilePicker needs a user gesture, and the data arrives later.
let ftSaveHandle = null;
let ftSaveName = '';

// defaultSaveName mirrors downloadFileName() in ft.go, so the save dialog
// opens on the name the plain download would use.
function defaultSaveName() {
  const host = ftEl('ft-hostfile').value.trim();
  let name = host.replace(/[\/\\:*?"<>| ]/g, '_').replace(/[\x00-\x1f\x7f]/g, '')
    .replace(/^[._]+|[._]+$/g, '');
  if (!name) return 'download.bin';
  if (name.length > 100) name = name.slice(0, 100);
  if (ftChecked('ft-mode') === 'ascii') name += '.txt';
  return name;
}

async function pickSaveLocation() {
  const nameField = ftEl('ft-savename');
  try {
    const handle = await window.showSaveFilePicker({
      suggestedName: nameField.value.trim() || defaultSaveName(),
    });
    // the name first: a programmatic change fires no "input" event, so
    // the handle set next survives
    nameField.value = handle.name;
    ftSaveHandle = handle;
  } catch (e) {
    // AbortError: the dialog was dismissed; leave the field alone
  }
}

function openTransfer() {
  if (!hostConnected) return;
  ftError('');
  ftOverlay.classList.add('visible');
  updateFTVisibility();
  ftEl('ft-hostfile').focus();
}

function closeTransfer() {
  if (ftInProgress) cancelTransfer(true); // closing gives up at once
  hideFTProgress();
  ftOverlay.classList.remove('visible');
  canvas.focus();
}

function updateFTVisibility() {
  const isSend = ftChecked('ft-dir') === 'send';
  const hostType = ftChecked('ft-hosttype');
  ftEl('ft-localfile-row').style.display = isSend ? 'flex' : 'none';
  ftEl('ft-savename-row').style.display = isSend ? 'none' : 'flex';
  ftEl('ft-tso-opts').style.display = (isSend && hostType === 'tso') ? 'block' : 'none';
  ftEl('ft-vm-opts').style.display = (isSend && hostType === 'vm') ? 'block' : 'none';
}

for (const el of document.querySelectorAll('input[name="ft-dir"], input[name="ft-hosttype"]')) {
  el.addEventListener('change', updateFTVisibility);
}
if (!window.showSaveFilePicker) ftEl('ft-savename-browse').style.display = 'none';
ftEl('ft-savename-browse').onclick = pickSaveLocation;
// a hand-edited name no longer is the file the picker opened
ftEl('ft-savename').addEventListener('input', () => { ftSaveHandle = null; });
document.getElementById('transfer-link').onclick = (ev) => { ev.preventDefault(); openTransfer(); };
ftEl('ft-close').onclick = closeTransfer;
ftEl('ft-btn-cancel').onclick = () => cancelTransfer(ftCancelling);
ftEl('ft-btn-start').onclick = startTransfer;
document.addEventListener('keydown', (e) => {
  if (ftDialogOpen() && e.key === 'Escape' && !ftInProgress) closeTransfer();
});

function startTransfer() {
  ftError('');
  if (!hostConnected) { ftError('Not connected to a host.'); return; }
  const hostFile = ftEl('ft-hostfile').value.trim();
  if (!hostFile) { ftError('Enter the host file name.'); return; }
  const dir = ftChecked('ft-dir');
  const hostType = ftChecked('ft-hosttype');
  const msg = {
    type: 'ft_start',
    direction: dir,
    hostFile: hostFile,
    hostType: hostType,
    ascii: ftChecked('ft-mode') === 'ascii',
    cr: ftEl('ft-crlf').checked,
    remap: ftEl('ft-remap').checked,
    append: ftEl('ft-append').checked,
    bufferSize: parseInt(ftEl('ft-bufsize').value, 10) || 4096,
  };
  if (dir === 'send') {
    if (hostType === 'tso') {
      msg.recfm = ftEl('ft-recfm').value;
      msg.lrecl = parseInt(ftEl('ft-lrecl').value, 10) || 0;
      msg.blksize = parseInt(ftEl('ft-blksize').value, 10) || 0;
      msg.units = ftEl('ft-units').value;
      msg.primarySpace = parseInt(ftEl('ft-primary').value, 10) || 0;
      msg.secondarySpace = parseInt(ftEl('ft-secondary').value, 10) || 0;
      msg.avblock = parseInt(ftEl('ft-avblock').value, 10) || 0;
    } else if (hostType === 'vm') {
      msg.recfm = ftEl('ft-vm-recfm').value;
      msg.lrecl = parseInt(ftEl('ft-vm-lrecl').value, 10) || 0;
    }
    const files = ftEl('ft-localfile').files;
    if (!files || files.length === 0) { ftError('Choose the local file to send.'); return; }
    // not read here: streamed slice by slice in answer to "want"
    ftUpload = { file: files[0], offset: 0, done: false };
  }
  ftSaveName = dir === 'receive' ? ftEl('ft-savename').value.trim() : '';
  send(msg);
  showFTProgress();
}

// ── Upload streaming ──
let ftUpload = null; // { file, offset, done } while an upload runs

// The server refuses a message over 128 KB (maxClientMessage) and base64
// adds a third, so 64 KB of file per message leaves a wide margin.
const FT_UPLOAD_CHUNK = 64 * 1024;

// bytesToBase64 encodes in blocks: String.fromCharCode.apply takes one
// argument per byte and fails (RangeError) on large arrays.
function bytesToBase64(bytes) {
  const BLOCK = 0x8000;
  let bin = '';
  for (let i = 0; i < bytes.length; i += BLOCK) {
    bin += String.fromCharCode.apply(null, bytes.subarray(i, i + BLOCK));
  }
  return btoa(bin);
}

// handleFTUploadWant answers the server's request for more of the file.
// One request is outstanding at a time, so this is the flow control too:
// the page never runs further ahead than the host consumes. A request
// for more than one message's worth gets one message; the server asks
// again when that arrived.
async function handleFTUploadWant(msg) {
  const up = ftUpload;
  if (!up || up.done) return;
  const want = Math.min(msg.bytes || FT_UPLOAD_CHUNK, FT_UPLOAD_CHUNK);
  const end = Math.min(up.offset + want, up.file.size);
  let slice;
  try {
    slice = await up.file.slice(up.offset, end).arrayBuffer();
  } catch (e) {
    // the file moved or its permission lapsed since it was chosen
    ftError('Cannot read the local file: ' + e.message);
    cancelTransfer();
    return;
  }
  if (ftUpload !== up) return; // cancelled while reading
  up.offset = end;
  up.done = end >= up.file.size;
  send({ type: 'ft_upload_chunk', chunkData: bytesToBase64(new Uint8Array(slice)), chunkEOF: up.done });
}

// cancelTransfer: the first Cancel lets the host leave IND$FILE cleanly
// (the server answers its next request with an abort); force, or a
// second Cancel while the host does not answer, ends the transfer at once.
let ftCancelling = false;
function cancelTransfer(force) {
  ftUpload = null; // the next "want" is not answered
  send({ type: 'ft_cancel', force: !!force });
  if (!force) {
    ftCancelling = true;
    ftEl('ft-progress-text').textContent =
      'Cancelling at the host\u2026 (Cancel again to stop waiting)';
  }
}

function showFTProgress() {
  ftInProgress = true;
  ftCancelling = false;
  ftEl('ft-form').style.display = 'none';
  ftEl('ft-progress').style.display = 'block';
  ftEl('ft-btn-start').style.display = 'none';
  ftEl('ft-btn-cancel').style.display = '';
  ftEl('ft-progress-text').textContent = 'Transferring…';
  ftEl('ft-progress-bytes').textContent = '0 bytes';
  ftEl('ft-progress-fill').className = 'busy';
}

function hideFTProgress() {
  ftInProgress = false;
  ftCancelling = false;
  ftEl('ft-form').style.display = 'block';
  ftEl('ft-progress').style.display = 'none';
  ftEl('ft-btn-start').style.display = '';
  ftEl('ft-btn-cancel').style.display = 'none';
  ftEl('ft-progress-fill').className = '';
}

function formatBytes(n) {
  if (n < 1024) return n + ' bytes';
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
  return (n / (1024 * 1024)).toFixed(1) + ' MB';
}

function handleFT(f) {
  switch (f.kind) {
    case 'progress':
      ftEl('ft-progress-bytes').textContent =
        formatBytes(f.bytes || 0) + (f.direction === 'send' ? ' sent' : ' received');
      break;
    case 'complete': handleFTComplete(f); break;
    case 'want': handleFTUploadWant(f); break;
    case 'begin': handleFTDataBegin(f); break;
    case 'chunk': handleFTDataChunk(f); break;
    case 'end': handleFTDataEnd(f); break;
  }
}

// handleFTComplete shows the verdict in the status bar (the server keeps
// it within 79 columns) and, for a failure, in the dialog.
function handleFTComplete(f) {
  hideFTProgress();
  ftUpload = null;
  statusText.textContent = f.message || (f.success ? 'Transfer complete' : 'Transfer failed');
  if (f.success) {
    ftOverlay.classList.remove('visible');
    canvas.focus();
  } else {
    ftError(f.message || 'Transfer failed');
  }
}

// ftHostGone: the host session ended; a running transfer is over (the
// server reports its failure too, this only resets the dialog).
function ftHostGone() {
  if (ftInProgress) hideFTProgress();
  ftUpload = null;
}

// ── Download streaming ──
// Two destinations, both fed in order:
//   - a File System Access writable (picked with Browse): chunks go to
//     disk as they arrive, so the file never sits in memory;
//   - otherwise the chunks collect into a Blob that is downloaded at the
//     end (an ordinary download cannot start before all bytes are there).
let ftRecv = null;                   // the download in flight, or null
let ftRecvChain = Promise.resolve(); // serialises the async writes

// ftStep appends work to the chain, so chunks cannot overtake each other;
// the catch keeps one failed write from wedging later transfers.
function ftStep(fn) {
  ftRecvChain = ftRecvChain.then(fn).catch((e) => {
    console.error('file transfer save failed:', e);
    if (ftRecv) ftRecv.failed = true;
    ftError('Saving the file failed: ' + e.message);
  });
}

function handleFTDataBegin(f) {
  // a picked handle names exactly one file: spend it on this transfer
  const handle = ftSaveHandle;
  ftSaveHandle = null;
  const rec = { name: ftSaveName || f.fileName || 'download', writable: null, parts: [], failed: false };
  ftRecv = rec;
  ftStep(async () => {
    if (!handle) return;
    // createWritable stages the bytes: the file is only replaced at close()
    rec.writable = await handle.createWritable();
    rec.name = handle.name;
  });
}

function handleFTDataChunk(f) {
  const rec = ftRecv;
  if (!rec || rec.failed) return;
  const bytes = b64(f.data);
  ftStep(async () => {
    if (rec.failed) return;
    if (rec.writable) await rec.writable.write(bytes);
    else rec.parts.push(bytes);
  });
}

function handleFTDataEnd(f) {
  const rec = ftRecv;
  ftRecv = null;
  if (!rec) return;
  ftStep(async () => {
    const keep = f.success && !rec.failed;
    if (rec.writable) {
      // a failed transfer leaves the chosen file as it was
      if (keep) await rec.writable.close(); else await rec.writable.abort();
      return;
    }
    if (!keep) return;
    const blob = new Blob(rec.parts, { type: 'application/octet-stream' });
    rec.parts = [];
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = rec.name;
    document.body.appendChild(a);
    a.click();
    a.remove();
    // revoked later: the desktop app's window decides about a download
    // asynchronously and would find the URL gone
    setTimeout(() => URL.revokeObjectURL(url), 60000);
  });
}
