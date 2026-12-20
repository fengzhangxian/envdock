import { compileQuery, matchPrepared, matchWithHighlights, prepareTextForms, renderHighlighted } from './pinyin.js';
import { isMacPlatform, isWebAddress, safeFavicon, setPlatform, siteAvatarSpec, siteHostInfo } from './components.js';
import { renderMarkdownDOM } from './markdown.js';

const zhCollator = new Intl.Collator('zh-CN', { numeric: true });

const CATEGORIES = [
  { id: 'all', label: '全部', prefix: '' },
  { id: 'app', label: '应用', prefix: 'a ' },
  { id: 'file', label: '文件', prefix: 'l ' },
  { id: 'config', label: '配置', prefix: 'c ' },
  { id: 'middleware', label: '中间件', prefix: 'm ' },
  { id: 'env', label: '环境变量', prefix: 'e ' },
  { id: 'favorite', label: '收藏', prefix: 'f ' },
];

const PREFIX_MAP = {
  a: { category: 'app', label: '应用' },
  l: { category: 'file', label: '文件' },
  c: { category: 'config', label: '配置' },
  m: { category: 'middleware', label: '中间件' },
  e: { category: 'env', label: '环境变量' },
  f: { category: 'favorite', label: '收藏' },
  w: { category: 'favorite', label: '收藏' },
};

const FILE_SEARCH_DEBOUNCE_MS = 35;

const SENSITIVE_ENV_RE = /(?:^|_)(?:KEY|TOKEN|SECRET|PASSWORD|PASSWD|PWD|CREDENTIAL|AUTH|COOKIE|PRIVATE|ACCESS_KEY|API_KEY)(?:$|_)/i;

const COMPACT_WIDTH = 700;
const EXPLORER_FILTER_WIDTH = 540;
const QUICK_SWITCH_WIDTH = 620;
const DETAIL_WIDTH = 960;
const COMPACT_HEIGHT = 68;
const MAX_EXPANDED_HEIGHT = 620;
const INITIAL_RENDER_ROWS = 24;
const RENDER_CHUNK_ROWS = 24;
const MAX_RENDER_ROWS = 100;
const SHRINK_DEBOUNCE_MS = 260;

const $ = (id) => document.getElementById(id);
const card = $('launcher-card');
const searchBar = $('search-bar');
const prefixBadge = $('prefix-badge');
const input = $('search-input');
const dockChips = $('dock-chips');
const clearBtn = $('clear-btn');
const openMainBtn = $('open-main-btn');
const dropdown = $('dropdown');
const modeStrip = $('mode-strip');
const filterStrip = $('filter-strip');
const categoryTabs = $('category-tabs');
const resultList = $('result-list');
const resultListInner = $('result-list-inner');
const detailPane = $('detail-pane');
const detailPaneInner = $('detail-pane-inner');
const footerBar = document.querySelector('.footer-bar');
const footerKeys = $('footer-keys');
const resultSummary = $('result-summary');
const ctxMenu = $('ctx-menu');
const mermaidModal = $('mermaid-modal');
const toastEl = $('toast');

const DEFAULT_PLACEHOLDER = '搜索应用、文件、配置或服务…';
const CATEGORY_PLACEHOLDERS = {
  app: '搜索本机应用…',
  file: '搜索本机文件（支持拼音与 *.pdf 等语法）…',
  config: '搜索环境配置…',
  middleware: '搜索中间件与场景…',
  env: '搜索环境变量…',
  favorite: '搜索书签与网站收藏…',
};

const state = {
  mode: 'launcher', // 'launcher' | 'explorer-filter' | 'quick-switch' | 'dialog-dock'
  items: [],
  editors: [],
  activeDialog: null,
  autoSyncedDir: '',
  multiSelectedKeys: new Set(),
  multiAnchorIndex: -1,
  multiRecycleConfirm: false,
  focusTimer: null,
  explorerHwnd: 0,
  explorerDir: '',
  explorerDirName: '',
  explorerItems: [],
  explorerRecursive: false,
  explorerLoading: false,
  explorerSeq: 0,
  quickSwitchFolders: [],
  quickSwitchPriorityDirs: [],
  quickSwitchLoading: false,
  quickSwitchSeq: 0,
  scopedFileDir: '',
  actionTarget: null,
  actionSavedQuery: '',
  actionQuery: '',
  actionSelectedIndex: 0,
  actionEntries: [],
  actionConfirmId: '',
  ctxMenuOpen: false,
  ctxMenuItem: null,
  ctxMenuEntries: [],
  ctxMenuSelectedIndex: -1,
  ctxMenuConfirmId: '',
  ctxMenuAnchorX: 0,
  ctxMenuAnchorY: 0,
  ctxMenuMinHeight: 0,
  usage: Object.create(null),
  query: '',
  category: 'all',
  selectedIndex: 0,
  detailKey: null,
  visibleEntries: [],
  renderedRows: 0,
  totalMatchedCount: 0,
  maxVisibleRows: MAX_RENDER_ROWS,
  revealedConfigs: new Map(), // configId -> full config with secret fields
  revealedKeys: new Set(),
  busyMiddleware: new Set(),
  faviconCache: new Map(), // `${itemKey}|${url}` -> safe data URL
  faviconPending: new Set(),
  faviconEpoch: -1,
  faviconReqSeq: 0,
  faviconMissing: new Set(),
  snapshotEpoch: 0,
  detailRenderTimer: null,
  nonFileMatchCacheKey: '',
  nonFileMatchCacheVal: null,
  usageVersion: 0,
  lastAppearanceKey: '',
  lastMwProbeAt: 0,
  rowNodeMap: new Map(), // itemKey -> rowEl for O(1) icon hydration
  selectedRowEl: null,
  activePeekBtnEl: null,
  appIconCache: new Map(), // appId -> safe data URL (bounded)
  appIconMissing: new Set(), // appIds whose shell icon extraction returned empty
  appIconPending: new Set(),
  appIconReqSeq: 0,
  fileIconCache: new Map(), // lowerPath -> safe data URL (bounded) for exe/lnk/ico
  fileIconMissing: new Set(),
  fileIconPending: new Set(),
  fileIconReqSeq: 0,
  platform: isMacPlatform() ? 'darwin' : 'windows',
  appsEnabled: true,
  filesEnabled: true,
  everythingStatus: { available: false, installed: false, instance: '', label: '' },
  everythingBusy: false,
  everythingBusyLabel: '',
  fileResults: [],
  recentFiles: [],
  showRecentOnEmpty: false,
  filePreviewCache: new Map(),
  filePreviewSeq: 0,
  mermaidModalOpen: false,
  fileTotal: 0,
  fileHasMore: false,
  fileQuery: '',
  fileLimit: 0,
  fileLoading: false,
  fileLoadingMore: false,
  fileError: '',
  fileIndexing: false,
  fileSearchSeq: 0,
  fileSearchTimer: null,
  draggingFile: false,
  suppressClickUntil: 0,
  snapshotSeq: 0,
  expandSeq: 0,
  sessionGen: 0,
  resizeSeq: 0,
  resizePromise: null,
  pendingResize: null,
  lastW: COMPACT_WIDTH,
  lastH: COMPACT_HEIGHT,
  maxExpandedHeight: MAX_EXPANDED_HEIGHT,
  resizeTimer: null,
  toastTimer: null,
};

function h(tag, props = {}, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (k.startsWith('on')) el.addEventListener(k.slice(2).toLowerCase(), v);
    else if (v != null && k in el && !k.startsWith('aria')) el[k] = v;
    else if (v != null) el.setAttribute(k, v);
  }
  el.append(...children.flat().filter((c) => c != null && c !== false));
  return el;
}

async function call(action, payload = {}) {
  if (typeof window.envdockCall !== 'function') {
    throw new Error('未连接到 EnvDock 本地服务');
  }
  return window.envdockCall(action, payload);
}

function showToast(message, isError = false) {
  toastEl.textContent = message;
  toastEl.className = isError ? 'toast error' : 'toast';
  toastEl.hidden = false;
  clearTimeout(state.toastTimer);
  state.toastTimer = setTimeout(() => { toastEl.hidden = true; }, 2100);
}

function flashCopied(btn) {
  if (!btn || !btn.isConnected) return;
  const original = btn.dataset.origLabel || btn.textContent;
  btn.dataset.origLabel = original;
  btn.textContent = '✓ 已复制';
  btn.classList.add('copied');
  clearTimeout(btn._copyTimer);
  btn._copyTimer = setTimeout(() => {
    if (!btn.isConnected) return;
    btn.textContent = btn.dataset.origLabel || original;
    btn.classList.remove('copied');
  }, 1400);
}

function clearSecretsInMemory() {
  state.revealedConfigs.clear();
  state.revealedKeys.clear();
}

function resetQuickUI() {
  closeMermaidModal(false);
  closeContextMenu(false);
  clearDragCandidate();
  state.showRecentOnEmpty = false;
  state.filePreviewSeq++;
  if (state.filePreviewCache.size > 20) state.filePreviewCache.clear();
  clearTimeout(state.focusTimer);
  state.focusTimer = null;
  if (state.focusRaf) {
    cancelAnimationFrame(state.focusRaf);
    state.focusRaf = 0;
  }
  clearTimeout(state.resizeTimer);
  state.resizeTimer = null;
  clearTimeout(state.toastTimer);
  state.toastTimer = null;
  clearTimeout(state.fileSearchTimer);
  state.fileSearchTimer = null;
  state.multiSelectedKeys.clear();
  state.multiAnchorIndex = -1;
  state.multiRecycleConfirm = false;
  state.autoSyncedDir = '';
  card.classList.remove('is-dialog-dock');
  dockChips.hidden = true;
  dockChips.replaceChildren();
  state.fileSearchSeq++;
  state.fileResults = [];
  state.fileTotal = 0;
  state.fileHasMore = false;
  state.fileQuery = '';
  state.fileLimit = 0;
  state.fileLoading = false;
  state.fileLoadingMore = false;
  state.fileError = '';
  state.fileIndexing = false;
  state.mode = 'launcher';
  state.activeDialog = null;
  state.explorerHwnd = 0;
  state.explorerDir = '';
  state.explorerDirName = '';
  state.explorerItems = [];
  state.explorerRecursive = false;
  state.explorerLoading = false;
  state.explorerSeq++;
  state.quickSwitchFolders = [];
  state.quickSwitchPriorityDirs = [];
  state.quickSwitchLoading = false;
  state.quickSwitchSeq++;
  state.scopedFileDir = '';
  state.actionTarget = null;
  state.actionSavedQuery = '';
  state.actionQuery = '';
  state.actionSelectedIndex = 0;
  state.actionEntries = [];
  state.actionConfirmId = '';
  state.query = '';
  state.category = 'all';
  state.selectedIndex = 0;
  state.detailKey = null;
  state.visibleEntries = [];
  state.renderedRows = 0;
  state.totalMatchedCount = 0;
  state.expandSeq++;
  state.pendingResize = null;
  clearSecretsInMemory();
  state.lastW = COMPACT_WIDTH;
  state.lastH = COMPACT_HEIGHT;
  state.maxExpandedHeight = MAX_EXPANDED_HEIGHT;
  input.value = '';
  input.placeholder = DEFAULT_PLACEHOLDER;
  clearBtn.hidden = true;
  prefixBadge.hidden = true;
  modeStrip.hidden = true;
  modeStrip.replaceChildren();
  filterStrip.hidden = false;
  dropdown.hidden = true;
  resultListInner.replaceChildren();
  state.rowNodeMap.clear();
  state.selectedRowEl = null;
  state.activePeekBtnEl = null;
  renderDetail(null);
  toastEl.hidden = true;
}

function requestHide() {
  const gen = state.sessionGen;
  void call('quick.hide', { gen }).catch(() => {});
}

function applyAppearance(settings) {
  if (!settings || typeof settings !== 'object') return;
  const sig = `${settings.theme || ''}|${settings.glass ?? ''}|${settings.glassTransparency ?? settings.glass ?? ''}|${settings.font || ''}|${settings.fontSize ?? ''}|${settings.lineHeight ?? ''}`;
  if (sig === state.lastAppearanceKey) return;
  state.lastAppearanceKey = sig;
  const root = document.documentElement;
  const themes = [
    'system', 'light', 'dark', 'midnight', 'forest', 'violet', 'sand',
    'obsidian', 'nord', 'tokyo', 'rosepine', 'ember', 'ocean',
    'mint', 'sakura', 'slate', 'lavender',
  ];
  const resolvedTheme = themes.includes(settings.theme) ? settings.theme : 'dark';
  root.dataset.theme = resolvedTheme;
  const lightThemes = new Set(['light', 'sand', 'mint', 'sakura', 'slate', 'lavender']);
  const isLight = lightThemes.has(resolvedTheme)
    || (resolvedTheme === 'system' && window.matchMedia?.('(prefers-color-scheme: light)')?.matches);
  const transparency = Number.isFinite(settings.glassTransparency)
    ? Math.min(100, Math.max(0, settings.glassTransparency))
    : Number.isFinite(settings.glass) ? Math.min(100, Math.max(0, settings.glass)) : 36;
  const blur = Number.isFinite(settings.glass)
    ? Math.min(100, Math.max(0, settings.glass))
    : transparency;
  const alpha = isLight
    ? Math.max(0.58, Math.min(0.97, 0.96 - transparency * 0.0038))
    : Math.max(0.26, Math.min(0.92, 0.88 - transparency * 0.0062));
  root.style.setProperty('--glass-alpha', alpha.toFixed(2));
  root.style.setProperty(
    '--glass-filter',
    blur > 0 ? `blur(${(blur * 0.24).toFixed(1)}px) saturate(${(1 + blur * 0.0024).toFixed(2)})` : 'none',
  );
  const font = settings.font;
  if (font === 'mono' || font === 'JetBrains Mono' || font === 'EnvDock Mono') {
    root.style.fontFamily = 'var(--mono)';
  } else if (font === 'Consolas' || font === 'Cascadia Mono') {
    root.style.fontFamily = `"${font}", var(--mono)`;
  } else if (typeof font === 'string' && font !== 'system' && /^[\p{L}\p{N} ._-]{1,100}$/u.test(font)) {
    root.style.fontFamily = `"${font}", var(--sans)`;
  } else {
    root.style.fontFamily = '';
  }
  root.style.fontSize = Number.isFinite(settings.fontSize) ? `${Math.min(24, Math.max(12, settings.fontSize))}px` : '';
  if (Number.isFinite(settings.lineHeight)) {
    root.style.setProperty('--leading', Math.min(2.0, Math.max(1.2, settings.lineHeight)));
  }
}

function isWebItem(item) {
  if (item.category === 'direct' || item.category === 'favorite') return true;
  if (item.category === 'config') {
    return String(item.data.type || '').toLowerCase() === 'web' || isWebAddress(item.data.address);
  }
  return false;
}

function itemWebURL(item) {
  if (item.category === 'favorite') return item.data.url || '';
  if (item.category === 'config' && isWebItem(item)) return item.data.address || '';
  return '';
}

function canLoadFavicon(item) {
  return (item.category === 'favorite' || (item.category === 'config' && isWebItem(item))) && isWebAddress(itemWebURL(item));
}

function faviconCacheKey(item) {
  return `${item.key}|${itemWebURL(item)}`;
}

function isAppItem(item) {
  return item?.category === 'app';
}

function isSystemApp(app) {
  return app?.kind === 'system';
}

function canRunAppAsAdmin(app) {
  if (!app || app.kind === 'store') return false;
  const target = String(app.targetPath || '').trim().toLowerCase();
  const launch = String(app.launch || '').trim().toLowerCase();
  const check = target || launch;
  if (!check) return false;
  if (check.startsWith('shell:') || check.startsWith('ms-settings:') || check.startsWith('x-apple.')) return false;
  if (check.endsWith('.cpl')) return false;
  if (!target && launch.endsWith('.lnk')) return false;
  return true;
}

function isReadableSystemURI(launch) {
  const s = String(launch || '').trim();
  const low = s.toLowerCase();
  if (!s) return false;
  if (low.startsWith('ms-settings:') || low.startsWith('x-apple.systempreferences:')) return true;
  if (low.startsWith('shell:') && !low.includes('::{') && !low.startsWith('shell:appsfolder\\')) return true;
  return false;
}

function isFileItem(item) {
  return item?.category === 'file';
}

function hasDirectPrimaryAction(item) {
  return isWebItem(item) || isAppItem(item) || isFileItem(item);
}

const FILE_ICON_EXT_MAP = {
  exe: 'exe', msi: 'exe', msix: 'exe', appx: 'exe', com: 'exe', scr: 'exe', apk: 'exe', dmg: 'exe', deb: 'exe', rpm: 'exe',
  lnk: 'shortcut', 'appref-ms': 'shortcut',
  url: 'link', webloc: 'link', desktop: 'link',
  md: 'markdown', mdx: 'markdown', markdown: 'markdown', mmd: 'markdown', mermaid: 'markdown', rst: 'markdown', adoc: 'markdown',
  doc: 'word', docx: 'word', odt: 'word', rtf: 'word', wps: 'word',
  xls: 'sheet', xlsx: 'sheet', xlsm: 'sheet', csv: 'sheet', tsv: 'sheet', ods: 'sheet', et: 'sheet',
  ppt: 'slide', pptx: 'slide', key: 'slide', odp: 'slide', dps: 'slide',
  pdf: 'pdf',
  sql: 'database', db: 'database', sqlite: 'database', sqlite3: 'database', mdb: 'database', accdb: 'database', dump: 'database',
  go: 'code', js: 'code', mjs: 'code', cjs: 'code', ts: 'code', tsx: 'code', jsx: 'code',
  py: 'code', java: 'code', kt: 'code', kts: 'code', c: 'code', cpp: 'code', cc: 'code', h: 'code', hpp: 'code',
  cs: 'code', rs: 'code', rb: 'code', php: 'code', swift: 'code', scala: 'code', lua: 'code',
  vue: 'code', svelte: 'code', html: 'code', htm: 'code', css: 'code', scss: 'code', less: 'code', dart: 'code', zig: 'code',
  json: 'config', jsonc: 'config', yaml: 'config', yml: 'config', toml: 'config', xml: 'config',
  ini: 'config', conf: 'config', cfg: 'config', env: 'config', properties: 'config', plist: 'config', gradle: 'config', lock: 'config',
  ps1: 'script', bat: 'script', cmd: 'script', sh: 'script', bash: 'script', zsh: 'script', fish: 'script', vbs: 'script', reg: 'script',
  png: 'image', jpg: 'image', jpeg: 'image', gif: 'image', webp: 'image', bmp: 'image', svg: 'image',
  ico: 'image', tif: 'image', tiff: 'image', psd: 'image', ai: 'image', heic: 'image', avif: 'image', raw: 'image',
  mp4: 'video', mkv: 'video', avi: 'video', mov: 'video', webm: 'video', flv: 'video', wmv: 'video', m4v: 'video', mpeg: 'video', mpg: 'video',
  mp3: 'audio', wav: 'audio', flac: 'audio', aac: 'audio', ogg: 'audio', m4a: 'audio', wma: 'audio', opus: 'audio', mid: 'audio',
  zip: 'archive', rar: 'archive', '7z': 'archive', tar: 'archive', gz: 'archive', bz2: 'archive', xz: 'archive', tgz: 'archive', iso: 'archive', cab: 'archive', jar: 'archive', war: 'archive',
  txt: 'text', log: 'text', out: 'text', diff: 'text', patch: 'text', srt: 'text', vtt: 'text',
};

const NATIVE_FILE_ICON_EXTS = new Set(['exe', 'lnk', 'ico', 'scr', 'appref-ms']);

function isEmailLikeName(name) {
  const s = String(name || '').trim();
  const base = s.split(/[\\/]/).pop() || s;
  return /^[^\s@\\/]+@[^\s@\\/]+\.[a-z]{2,}$/i.test(base);
}

function fileLowerExt(name) {
  const s = String(name || '');
  if (isEmailLikeName(s)) return '';
  const dot = s.lastIndexOf('.');
  if (dot <= 0 || dot >= s.length - 1) return '';
  return s.slice(dot + 1).toLowerCase();
}

function classifyFileIcon(file) {
  if (!file) return 'file';
  if (file.isDir) return 'folder';
  if (isEmailLikeName(file.name || file.path)) return 'text';
  const ext = fileLowerExt(file.name || file.path);
  if (ext && FILE_ICON_EXT_MAP[ext]) return FILE_ICON_EXT_MAP[ext];
  const base = String(file.name || '').toLowerCase();
  if (base === 'dockerfile' || base === 'makefile' || base === 'cmakelists.txt' || base.startsWith('.env')) return 'config';
  if (base === 'readme' || base === 'changelog') return 'markdown';
  if (base === 'license' || base === 'notice') return 'text';
  return 'file';
}

function canLoadNativeFileIcon(item) {
  if (!isFileItem(item) || item.data?.isDir || !item.data?.path) return false;
  return NATIVE_FILE_ICON_EXTS.has(fileLowerExt(item.data.name || item.data.path));
}

function makeItemIconNode(item) {
  if (canLoadFavicon(item)) {
    const { host } = siteHostInfo(itemWebURL(item));
    const { glyph, tone } = siteAvatarSpec(item.title, host);
    const box = h('div', { className: `item-icon site-avatar tone-${tone}`, 'aria-hidden': 'true' }, glyph);
    const cached = state.faviconCache.get(faviconCacheKey(item));
    if (cached) applyFaviconToIconBox(box, cached, glyph);
    return box;
  }
  if (isAppItem(item)) {
    const fallbackKind = isSystemApp(item.data) ? 'system' : 'app';
    const box = h('div', { className: 'item-icon kind-app', 'aria-hidden': 'true' }, makeIconSVG(fallbackKind));
    const cached = state.appIconCache.get(item.id);
    if (cached) applyAppIconToIconBox(box, cached, fallbackKind);
    return box;
  }
  if (isFileItem(item)) {
    const fileKind = classifyFileIcon(item.data);
    const box = h('div', { className: `item-icon file-tile file-kind-${fileKind}`, 'aria-hidden': 'true' }, makeFileIconSVG(fileKind));
    if (canLoadNativeFileIcon(item)) {
      const cached = state.fileIconCache.get(String(item.data.path).toLowerCase());
      if (cached) applyFileIconToIconBox(box, cached, fileKind);
    }
    return box;
  }
  return h('div', { className: `item-icon kind-${item.category}`, 'aria-hidden': 'true' }, makeIconSVG(item.category));
}

function applyFileIconToIconBox(box, dataURL, fallbackKind = 'file') {
  const src = safeFavicon(dataURL);
  if (!src || !box) return;
  const img = h('img', {
    className: 'item-favicon',
    src,
    alt: '',
    draggable: false,
    decoding: 'async',
    onError: () => {
      box.classList.remove('has-icon');
      box.replaceChildren(makeFileIconSVG(fallbackKind));
    },
  });
  box.classList.add('has-icon');
  box.replaceChildren(img);
}

function requestQuickFileIcons(items) {
  const paths = [];
  const kindByLowerPath = new Map();
  for (const item of items) {
    if (!canLoadNativeFileIcon(item)) continue;
    const rawPath = String(item.data.path);
    const key = rawPath.toLowerCase();
    if (state.fileIconCache.has(key) || state.fileIconMissing.has(key) || state.fileIconPending.has(key)) continue;
    state.fileIconPending.add(key);
    paths.push(rawPath);
    kindByLowerPath.set(key, classifyFileIcon(item.data));
  }
  if (!paths.length) return;
  const reqEpoch = state.fileIconReqSeq;
  for (let i = 0; i < paths.length; i += 32) {
    const batch = paths.slice(i, i + 32);
    void call('quick.fileIcons', { paths: batch })
      .then((res) => {
        for (const p of batch) state.fileIconPending.delete(p.toLowerCase());
        if (reqEpoch !== state.fileIconReqSeq) return;
        const iconsObj = res?.icons || {};
        for (const p of batch) {
          const low = p.toLowerCase();
          const safe = safeFavicon(iconsObj[p]);
          if (!safe) {
            if (state.fileIconMissing.size < 512) state.fileIconMissing.add(low);
            continue;
          }
          setBoundedMap(state.fileIconCache, low, safe, 300);
          const itemKey = `file:${p}`;
          const fallbackKind = kindByLowerPath.get(low) || 'file';
          const row = state.rowNodeMap.get(itemKey);
          if (row && row.isConnected) {
            applyFileIconToIconBox(row.querySelector('.item-icon'), safe, fallbackKind);
          }
          if (state.detailKey === itemKey) {
            const detailIcon = detailPaneInner.querySelector('.detail-title-with-icon .item-icon');
            if (detailIcon) applyFileIconToIconBox(detailIcon, safe, fallbackKind);
          }
        }
      })
      .catch(() => {
        for (const p of batch) state.fileIconPending.delete(p.toLowerCase());
      });
  }
}

function applyAppIconToIconBox(box, dataURL, fallbackKind = 'app') {
  const src = safeFavicon(dataURL);
  if (!src || !box) return;
  const img = h('img', {
    className: 'item-favicon',
    src,
    alt: '',
    draggable: false,
    decoding: 'async',
    onError: () => {
      box.classList.remove('has-icon');
      box.replaceChildren(makeIconSVG(fallbackKind));
    },
  });
  box.classList.add('has-icon');
  box.replaceChildren(img);
}

function setBoundedMap(map, key, value, maxSize = 300) {
  if (!map.has(key) && map.size >= maxSize) {
    const oldest = map.keys().next().value;
    if (oldest !== undefined) map.delete(oldest);
  }
  map.set(key, value);
}

function requestQuickAppIcons(items) {
  const ids = [];
  const fallbackKindById = new Map();
  for (const item of items) {
    if (!isAppItem(item) || state.appIconCache.has(item.id) || state.appIconMissing.has(item.id) || state.appIconPending.has(item.id)) continue;
    state.appIconPending.add(item.id);
    ids.push(item.id);
    fallbackKindById.set(item.id, isSystemApp(item.data) ? 'system' : 'app');
  }
  if (!ids.length) return;
  const reqEpoch = state.appIconReqSeq;
  for (let i = 0; i < ids.length; i += 64) {
    const batch = ids.slice(i, i + 64);
    void call('quick.appIcons', { ids: batch })
      .then((res) => {
        for (const id of batch) state.appIconPending.delete(id);
        if (reqEpoch !== state.appIconReqSeq) return;
        const iconsObj = res?.icons || {};
        for (const id of batch) {
          const safe = safeFavicon(iconsObj[id]);
          if (!safe) {
            if (state.appIconMissing.size < 512) state.appIconMissing.add(id);
            continue;
          }
          setBoundedMap(state.appIconCache, id, safe, 512);
          const fallbackKind = fallbackKindById.get(id) || 'app';
          const itemKey = `app:${id}`;
          const row = state.rowNodeMap.get(itemKey);
          if (row && row.isConnected) {
            applyAppIconToIconBox(row.querySelector('.item-icon'), safe, fallbackKind);
          }
          if (state.detailKey === itemKey) {
            const detailIcon = detailPaneInner.querySelector('.detail-title-with-icon .item-icon');
            if (detailIcon) applyAppIconToIconBox(detailIcon, safe, fallbackKind);
          }
        }
      })
      .catch(() => {
        for (const id of batch) state.appIconPending.delete(id);
      });
  }
}

function applyFaviconToIconBox(box, dataURL, fallbackGlyph, glowBox = null) {
  const src = safeFavicon(dataURL);
  if (!src || !box) return;
  const img = h('img', {
    className: 'item-favicon',
    src,
    alt: '',
    draggable: false,
    decoding: 'async',
    onError: () => {
      box.classList.remove('has-icon');
      box.replaceChildren(fallbackGlyph);
      glowBox?.replaceChildren();
    },
  });
  box.classList.add('has-icon');
  box.replaceChildren(img);
  if (glowBox) {
    glowBox.replaceChildren(h('img', { className: 'result-item-glow-img', src, alt: '', decoding: 'async' }));
  }
}

function requestQuickFavicons(items) {
  const missingByKey = new Map();
  for (const item of items) {
    const cKey = faviconCacheKey(item);
    if (!state.faviconCache.has(cKey) && !state.faviconPending.has(cKey) && !state.faviconMissing.has(cKey) && !missingByKey.has(item.key)) {
      missingByKey.set(item.key, cKey);
      state.faviconPending.add(cKey);
    }
  }
  const uniqueKeys = [...missingByKey.keys()];
  if (!uniqueKeys.length) return;
  const reqEpoch = state.faviconReqSeq;
  const applyIcons = (iconsObj) => {
    if (!iconsObj || typeof iconsObj !== 'object') return;
    for (const [key, raw] of Object.entries(iconsObj)) {
      const safe = safeFavicon(raw);
      const cKey = missingByKey.get(key);
      if (!safe || !cKey) continue;
      setBoundedMap(state.faviconCache, cKey, safe, 300);
      state.faviconMissing.delete(cKey);
      const row = state.rowNodeMap.get(key);
      if (row && row.isConnected) {
        const iconBox = row.querySelector('.item-icon');
        applyFaviconToIconBox(iconBox, safe, row.dataset.fallbackGlyph || '?');
      }
      if (state.detailKey === key) {
        const detailIcon = detailPaneInner.querySelector('.detail-title-with-icon .item-icon');
        if (detailIcon) applyFaviconToIconBox(detailIcon, safe, detailIcon.dataset.fallbackGlyph || '?');
      }
    }
  };
  const releaseBatch = (batch) => {
    for (const k of batch) {
      const cKey = missingByKey.get(k);
      if (cKey) state.faviconPending.delete(cKey);
    }
  };
  // 与后端 maxFaviconBatchIDs = 64 对齐，避免向上翻到末尾展开 100 行时超过单批上限被截断。
  for (let i = 0; i < uniqueKeys.length; i += 64) {
    const batch = uniqueKeys.slice(i, i + 64);
    void call('quick.favicons', { keys: batch, fetchRemote: false })
      .then((res) => {
        if (reqEpoch !== state.faviconReqSeq) return;
        applyIcons(res?.icons);
        const stillMissing = batch.filter((k) => !state.faviconCache.has(missingByKey.get(k)));
        if (!stillMissing.length) return;
        return call('quick.favicons', { keys: stillMissing, fetchRemote: true }).then((remoteRes) => {
          if (reqEpoch !== state.faviconReqSeq) return;
          applyIcons(remoteRes?.icons);
          for (const k of stillMissing) {
            const cKey = missingByKey.get(k);
            if (cKey && !state.faviconCache.has(cKey)) {
              if (state.faviconMissing.size >= 512) state.faviconMissing.clear();
              state.faviconMissing.add(cKey);
            }
          }
        });
      })
      .catch(() => {})
      .finally(() => releaseBatch(batch));
  }
}

function isProtectedEnv(scope, name) {
  return scope === 'system' || SENSITIVE_ENV_RE.test(String(name || ''));
}

function formatFileSize(bytes) {
  if (typeof bytes !== 'number' || !Number.isFinite(bytes) || bytes < 0) return '';
  if (bytes < 1024) return `${bytes} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let val = bytes / 1024;
  let u = 0;
  while (val >= 1024 && u < units.length - 1) {
    val /= 1024;
    u++;
  }
  return `${val >= 100 ? val.toFixed(0) : val >= 10 ? val.toFixed(1) : val.toFixed(2)} ${units[u]}`;
}

function formatFileTime(unixSec) {
  if (!unixSec || !Number.isFinite(unixSec)) return '';
  try {
    const d = new Date(unixSec * 1000);
    const pad = (n) => String(n).padStart(2, '0');
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  } catch {
    return '';
  }
}

function fileExtensionLabel(name) {
  if (isEmailLikeName(name)) return '';
  const idx = String(name || '').lastIndexOf('.');
  if (idx <= 0 || idx === name.length - 1) return '';
  const ext = name.slice(idx + 1).toUpperCase();
  return ext.length <= 8 ? ext : '';
}

function canonicalURLKey(raw) {
  const s = String(raw || '').trim();
  if (!s) return '';
  try {
    const u = new URL(s);
    const path = u.pathname.replace(/\/+$/, '');
    return `${u.protocol}//${u.host.toLowerCase()}${path}${u.search}`;
  } catch {
    return s.toLowerCase().replace(/\/+$/, '');
  }
}

function buildItems(snapshot) {
  const list = [];
  for (const app of snapshot.apps || []) {
    const isSystem = app.kind === 'system';
    const isStore = app.kind === 'store';
    const cleanLaunch = String(app.launch || '').toLowerCase().startsWith('shell:') ? 'Windows 应用' : app.launch;
    const fallbackSub = isSystem
      ? (state.platform === 'darwin' ? 'macOS 系统组件' : 'Windows 系统组件')
      : (isStore ? 'Windows 应用' : cleanLaunch);
    const kindKeywords = isSystem
      ? '系统 组件 工具 system'
      : (isStore ? '商店 应用 store' : '桌面 应用 app');
    const subtitle = app.description || app.targetPath || fallbackSub;
    const extraFields = [
      app.keywords,
      app.targetPath && app.targetPath !== subtitle ? app.targetPath : '',
      kindKeywords,
    ].filter(Boolean);
    list.push({
      key: `app:${app.id}`,
      id: app.id,
      category: 'app',
      title: app.name,
      subtitle,
      extraFields,
      data: app,
    });
  }
  const seenFavorites = new Set();
  for (const fav of snapshot.favorites || []) {
    const favSig = `${String(fav.name || '').trim().toLowerCase()}|${canonicalURLKey(fav.url)}`;
    if (seenFavorites.has(favSig)) continue;
    seenFavorites.add(favSig);
    const { display } = siteHostInfo(fav.url);
    list.push({
      key: `favorite:${fav.id}`,
      id: fav.id,
      category: 'favorite',
      title: fav.name || fav.url,
      subtitle: [fav.group, display].filter(Boolean).join(' · '),
      extraFields: [fav.url, fav.group, fav.description, ...(fav.tags || [])].filter(Boolean),
      data: fav,
    });
  }
  for (const cfg of snapshot.configs || []) {
    const nonSecretFields = (cfg.fields || [])
      .filter((f) => !f.secret)
      .flatMap((f) => [f.name, f.value]);
    const addrDisplay = (String(cfg.type || '').toLowerCase() === 'web' || isWebAddress(cfg.address))
      ? siteHostInfo(cfg.address).display
      : cfg.address;
    list.push({
      key: `config:${cfg.id}`,
      id: cfg.id,
      category: 'config',
      title: cfg.name,
      subtitle: [addrDisplay, cfg.username].filter(Boolean).join(' · '),
      extraFields: [cfg.type, cfg.environment, cfg.address, cfg.username, cfg.note, ...nonSecretFields].filter(Boolean),
      data: cfg,
    });
  }
  for (const mw of snapshot.middlewares || []) {
    const ports = Array.isArray(mw.ports) && mw.ports.length ? mw.ports.map((p) => `:${p}`).join(', ') : '';
    const srcLabel = mw.service || mw.executable;
    const distinctSrc = srcLabel && String(srcLabel).toLowerCase() !== String(mw.kind || '').toLowerCase() ? srcLabel : '';
    list.push({
      key: `middleware:${mw.id}`,
      id: mw.id,
      category: 'middleware',
      title: mw.name,
      subtitle: [mw.kind, mw.version, ports, distinctSrc].filter(Boolean).join(' · '),
      extraFields: [mw.kind, mw.version, mw.service, mw.executable, ...(mw.ports || []).map(String)].filter(Boolean),
      data: mw,
    });
  }
  const mwNames = new Map((snapshot.middlewares || []).map((m) => [m.id, m.name]));
  for (const sc of snapshot.scenes || []) {
    const members = (sc.ids || []).map((id) => mwNames.get(id) || id);
    list.push({
      key: `scene:${sc.id}`,
      id: sc.id,
      category: 'middleware',
      isScene: true,
      title: sc.name,
      subtitle: `场景 · ${members.length} 个实例${members.length ? `（${members.slice(0, 3).join('、')}${members.length > 3 ? '…' : ''}）` : ''}`,
      extraFields: ['场景', 'scene', ...members],
      data: { ...sc, members },
    });
  }
  const pushEnv = (scope, records) => {
    for (const env of records || []) {
      const name = env.name ?? env.Name;
      const value = env.value ?? env.Value ?? '';
      const protectedVal = isProtectedEnv(scope, name);
      list.push({
        key: `env:${scope}:${name}`,
        id: name,
        category: 'env',
        title: name,
        // 系统级与含敏感特征名的环境变量不在列表直接曝光明文，也不以原值参与搜索
        subtitle: protectedVal ? '（已保护，回车展开按需查看或复制）' : (value || '（空值）'),
        extraFields: protectedVal
          ? [scope === 'system' ? '系统' : '用户', scope]
          : [scope === 'system' ? '系统' : '用户', scope, value],
        data: { scope, name, value, protected: protectedVal },
      });
    }
  };
  pushEnv('user', snapshot.envUser);
  pushEnv('system', snapshot.envSystem);
  // Only precompute lightweight title forms eagerly; subtitle and extraFields
  // forms are lazily initialized on demand in computeMatches() to keep popup open instant.
  for (let i = 0; i < list.length; i++) {
    list[i]._titleForms = prepareTextForms(list[i].title);
  }
  return list;
}

function parseQueryInput(raw) {
  const match = raw.match(/^([alcmefw])\s+(.*)$/i);
  if (match) {
    const info = PREFIX_MAP[match[1].toLowerCase()];
    return { prefix: info, text: match[2].trim() };
  }
  return { prefix: null, text: raw.trim() };
}

function normalizeUsageKey(key) {
  const s = String(key || '').trim();
  if (!s) return '';
  if (s.startsWith('file:')) {
    let p = s.slice(5).trim().replace(/\//g, '\\');
    while (p.length > 3 && p.endsWith('\\')) p = p.slice(0, -1);
    return `file:${p.toLowerCase()}`;
  }
  return s;
}

function currentUsageQuery() {
  if (state.mode === 'explorer-filter' || state.mode === 'quick-switch') {
    return String(state.query || '').trim().toLowerCase().slice(0, 48);
  }
  const raw = state.actionTarget ? state.actionSavedQuery : state.query;
  const { text } = parseQueryInput(String(raw || ''));
  return String(text || '').trim().toLowerCase().slice(0, 48);
}

function sortFileEntriesByUsage(entries, text) {
  if (entries.length <= 1) return entries;
  if (text) {
    return entries.slice().sort((a, b) => {
      if (a.score !== b.score) return b.score - a.score;
      return a._origIdx - b._origIdx;
    });
  }
  let anyUsed = false;
  for (let i = 0; i < entries.length; i++) {
    if (entries[i]._used) {
      anyUsed = true;
      break;
    }
  }
  if (!anyUsed) return entries;
  return entries.slice().sort((a, b) => {
    if (a._used !== b._used) return a._used ? -1 : 1;
    if (a._used && b._used && a.score !== b.score) return b.score - a.score;
    return a._origIdx - b._origIdx;
  });
}

function formatCompactPath(dirPath, maxChars = 48) {
  const s = String(dirPath || '').trim();
  if (!s || s.length <= maxChars) return s;
  const sep = s.includes('\\') ? '\\' : '/';
  const parts = s.split(/[\\/]+/).filter(Boolean);
  if (parts.length <= 3) return s;
  const head = parts[0].endsWith(':') ? `${parts[0]}${sep}${parts[1]}` : parts[0];
  const tail = [];
  let tailLen = 0;
  for (let i = parts.length - 1; i >= 2; i--) {
    const seg = parts[i];
    const nextLen = tailLen + seg.length + 1;
    if (tail.length > 0 && head.length + 5 + nextLen > maxChars) break;
    tail.unshift(seg);
    tailLen = nextLen;
  }
  if (!tail.length) return s;
  const compact = `${head}${sep}…${sep}${tail.join(sep)}`;
  return compact.length < s.length ? compact : s;
}

function buildFileEntry(file, idx, text) {
  const sizeText = file.isDir ? '' : formatFileSize(file.size);
  const compactDir = formatCompactPath(file.dir, 46);
  const sub = [compactDir, sizeText].filter(Boolean).join(' · ');
  const key = `file:${file.path}`;
  const item = {
    key,
    id: file.path,
    category: 'file',
    title: file.name || file.path,
    subtitle: sub || file.path,
    fullSubtitle: file.path,
    extraFields: [file.path],
    data: file,
  };
  const titleHit = text ? matchWithHighlights(item.title, text) : { matched: false, score: 0, ranges: [] };
  const baseScore = Math.max(12, 48 - idx * 0.55);
  const exactBonus = titleHit.matched ? Math.min(36, titleHit.score * 0.36) : 0;
  const boost = usageBoost(key, text);
  return {
    item,
    score: baseScore + exactBonus + boost,
    titleRanges: titleHit.matched ? titleHit.ranges : [],
    subRanges: [],
    _used: boost > 0,
    _origIdx: idx,
  };
}

function scheduleFileSearch() {
  clearTimeout(state.fileSearchTimer);
  state.fileSearchTimer = null;
  if (state.actionTarget) return;

  let text = '';
  let scopeDir = '';
  let limit = 25;
  let wantFiles = false;

  if (state.mode === 'explorer-filter') {
    text = state.query.trim();
    scopeDir = state.explorerRecursive ? state.explorerDir : '';
    limit = 60;
    wantFiles = Boolean(state.explorerRecursive && scopeDir && state.filesEnabled && text.length > 0);
  } else if (state.mode === 'quick-switch') {
    text = state.query.trim();
    limit = 50;
    wantFiles = Boolean(state.filesEnabled && state.everythingStatus?.available && text.length > 0);
  } else {
    const parsed = parseQueryInput(state.query);
    text = parsed.text;
    const activeCat = state.scopedFileDir ? 'file' : (parsed.prefix ? parsed.prefix.category : state.category);
    scopeDir = state.scopedFileDir || '';
    limit = activeCat === 'file' ? 60 : 25;
    wantFiles = Boolean(state.filesEnabled && (state.everythingStatus?.available || scopeDir) && (text.length > 0 || scopeDir) && (activeCat === 'all' || activeCat === 'file'));
  }

  const cacheKey = `${scopeDir}|${text}`;
  if (!wantFiles) {
    if (state.fileResults.length || state.fileLoading || state.fileQuery || state.fileError || state.fileIndexing) {
      state.fileSearchSeq++;
      state.fileResults = [];
      state.fileTotal = 0;
      state.fileHasMore = false;
      state.fileQuery = '';
      state.fileLimit = 0;
      state.fileLoading = false;
      state.fileLoadingMore = false;
      state.fileError = '';
      state.fileIndexing = false;
    }
    return;
  }
  if (cacheKey === state.fileQuery && limit <= state.fileLimit && !state.fileError && !state.fileIndexing && !state.fileLoading) {
    return;
  }
  const seq = ++state.fileSearchSeq;
  if (cacheKey !== state.fileQuery) {
    state.fileResults = [];
    state.fileTotal = 0;
    state.fileHasMore = false;
  }
  state.fileLoading = true;
  state.fileLoadingMore = false;
  state.fileError = '';
  state.fileIndexing = false;
  state.fileSearchTimer = setTimeout(() => {
    state.fileSearchTimer = null;
    void call('quick.searchFiles', { query: text, offset: 0, limit, scopeDir })
      .then((res) => {
        if (seq !== state.fileSearchSeq) return;
        state.fileLoading = false;
        state.fileQuery = cacheKey;
        state.fileLimit = limit;
        if (res && res.available === false) {
          const isMac = state.platform === 'darwin';
          state.everythingStatus = { available: false, instance: res.instance || '', label: isMac ? '未检测到 macOS Spotlight (mdfind)' : '未检测到 Everything 运行' };
          state.fileResults = [];
          state.fileTotal = 0;
          state.fileHasMore = false;
          state.fileIndexing = false;
        } else if (res && res.indexing) {
          state.fileIndexing = true;
          state.fileResults = [];
          state.fileTotal = 0;
          state.fileHasMore = false;
        } else {
          state.fileIndexing = false;
          state.fileResults = Array.isArray(res?.items) ? res.items : [];
          state.fileTotal = typeof res?.total === 'number' ? res.total : state.fileResults.length;
          state.fileHasMore = Boolean(res?.hasMore) && state.fileResults.length < 300;
        }
        if (shouldShowDropdown()) render({ resetScroll: false, skipFileSchedule: true });
      })
      .catch((err) => {
        if (seq !== state.fileSearchSeq) return;
        state.fileLoading = false;
        state.fileIndexing = false;
        state.fileError = err?.message || (state.platform === 'darwin' ? 'Spotlight 查询失败' : 'Everything 查询失败');
        state.fileResults = [];
        state.fileTotal = 0;
        state.fileHasMore = false;
        if (shouldShowDropdown()) render({ resetScroll: false, skipFileSchedule: true });
      });
  }, FILE_SEARCH_DEBOUNCE_MS);
}

function loadMoreFiles() {
  if (state.actionTarget) return;
  let text = '';
  let scopeDir = '';
  if (state.mode === 'explorer-filter') {
    if (!state.explorerRecursive) return;
    text = state.query.trim();
    scopeDir = state.explorerDir;
  } else if (state.mode === 'quick-switch') {
    text = state.query.trim();
  } else {
    const parsed = parseQueryInput(state.query);
    text = parsed.text;
    const activeCat = state.scopedFileDir ? 'file' : (parsed.prefix ? parsed.prefix.category : state.category);
    if (activeCat !== 'file') return;
    scopeDir = state.scopedFileDir || '';
  }
  const cacheKey = `${scopeDir}|${text}`;
  if ((!text && !scopeDir) || cacheKey !== state.fileQuery) return;
  if (!state.fileHasMore || state.fileLoading || state.fileLoadingMore || state.fileResults.length >= 300) return;
  const seq = state.fileSearchSeq;
  const offset = state.fileResults.length;
  state.fileLoadingMore = true;
  void call('quick.searchFiles', { query: text, offset, limit: 60, scopeDir })
    .then((res) => {
      if (seq !== state.fileSearchSeq) return;
      state.fileLoadingMore = false;
      const more = Array.isArray(res?.items) ? res.items : [];
      if (more.length) {
        const seen = new Set(state.fileResults.map((f) => f.path));
        for (const f of more) {
          if (!seen.has(f.path)) {
            seen.add(f.path);
            state.fileResults.push(f);
          }
        }
        state.fileLimit = Math.max(state.fileLimit, state.fileResults.length);
      }
      state.fileTotal = typeof res?.total === 'number' ? res.total : state.fileResults.length;
      state.fileHasMore = Boolean(res?.hasMore) && more.length > 0 && state.fileResults.length < 300;
      render({ resetScroll: false, skipFileSchedule: true });
    })
    .catch(() => {
      if (seq === state.fileSearchSeq) state.fileLoadingMore = false;
    });
}

const COMMON_LOCAL_FILE_EXTS = new Set([
  'exe', 'dll', 'msi', 'bat', 'cmd', 'ps1', 'lnk', 'scr', 'sys', 'drv', 'ocx', 'cpl',
  'ini', 'cfg', 'conf', 'log', 'txt', 'md', 'mdx', 'rst', 'rtf', 'pdf', 'csv', 'tsv',
  'doc', 'docx', 'xls', 'xlsx', 'ppt', 'pptx', 'wps', 'epub',
  'zip', 'rar', '7z', 'tar', 'gz', 'bz2', 'xz', 'iso', 'dmg', 'apk', 'ipa', 'deb', 'rpm',
  'png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp', 'svg', 'ico', 'icns', 'psd', 'tif', 'tiff',
  'mp3', 'wav', 'flac', 'aac', 'ogg', 'm4a', 'mp4', 'mkv', 'avi', 'mov', 'wmv', 'webm',
  'go', 'js', 'mjs', 'cjs', 'ts', 'tsx', 'jsx', 'py', 'java', 'kt', 'class', 'jar', 'war',
  'c', 'cpp', 'cc', 'h', 'hpp', 'cs', 'rs', 'rb', 'php', 'lua', 'swift', 'scala', 'vue',
  'css', 'scss', 'less', 'html', 'htm', 'xml', 'json', 'jsonc', 'yaml', 'yml', 'toml', 'sql',
  'sh', 'bash', 'zsh', 'vbs', 'reg', 'tmp', 'dmp', 'bak', 'old', 'db', 'sqlite', 'lock', 'env',
]);

function looksLikeDirectURL(text) {
  const s = text.trim();
  if (!s || /\s/.test(s)) return null;
  if (/^https?:\/\/[^\s/$.?#].[^\s]*$/i.test(s)) return s;
  if (/^(localhost|127\.0\.0\.1|\[::1\])(?::\d+)?(?:[/?#].*)?$/i.test(s)) return `http://${s}`;
  if (/^(?:10|192\.168|172\.(?:1[6-9]|2\d|3[01]))(?:\.\d{1,3}){2,3}(?::\d+)?(?:[/?#].*)?$/.test(s)) return `http://${s}`;
  if (/^[a-z0-9-]+(?:\.[a-z0-9-]+)+(?::\d+)?(?:[/?#].*)?$/i.test(s) && /\.[a-z]{2,}(?::\d+)?(?:[/?#]|$)/i.test(s)) {
    // Do not misclassify local filenames like "geek.exe", "config.json", or "main.go" as web URLs.
    if (!/[/?#:]/.test(s)) {
      const dot = s.lastIndexOf('.');
      const ext = dot >= 0 ? s.slice(dot + 1).toLowerCase() : '';
      if (COMMON_LOCAL_FILE_EXTS.has(ext)) return null;
    }
    return `https://${s}`;
  }
  return null;
}

function usageBoost(key, activeQuery = '') {
  const normKey = normalizeUsageKey(key);
  const stat = state.usage[normKey] || state.usage[key];
  if (!stat || !stat.count) return 0;
  const countBonus = Math.min(75, Math.log2(stat.count + 1) * 18 + Math.min(20, stat.count * 2.5));
  const ageHours = Math.max(0, (Date.now() / 1000 - (stat.lastUsed || 0)) / 3600);
  const recencyBonus = ageHours < 2 ? 18 : ageHours < 24 ? 14 : ageHours < 168 ? 9 : ageHours < 720 ? 4 : 1;
  let queryBonus = 0;
  const q = String(activeQuery || '').trim().toLowerCase();
  if (q && stat.queries && typeof stat.queries === 'object') {
    const exactCnt = Number(stat.queries[q]) || 0;
    if (exactCnt > 0) {
      queryBonus = Math.min(90, 40 + Math.log2(exactCnt + 1) * 22);
    } else {
      let bestPref = 0;
      for (const [lq, cnt] of Object.entries(stat.queries)) {
        const c = Number(cnt) || 0;
        if (!c || !lq) continue;
        if (lq.startsWith(q) || q.startsWith(lq)) {
          if (c > bestPref) bestPref = c;
        }
      }
      if (bestPref > 0) {
        queryBonus = Math.min(50, 20 + Math.log2(bestPref + 1) * 14);
      }
    }
  }
  return countBonus + recencyBonus + queryBonus;
}

function currentBaseWidth() {
  if (state.mode === 'explorer-filter') return EXPLORER_FILTER_WIDTH;
  if (state.mode === 'quick-switch') return QUICK_SWITCH_WIDTH;
  return COMPACT_WIDTH;
}

function shouldShowDropdown() {
  if (state.mode === 'dialog-dock') return false;
  if (state.actionTarget) return true;
  if (state.mode === 'explorer-filter' || state.mode === 'quick-switch') return true;
  if (state.mode === 'launcher' && state.category !== 'all') return true;
  if (state.mode === 'launcher' && state.showRecentOnEmpty && !state.query.trim()) return true;
  return state.query.trim().length > 0 || Boolean(state.scopedFileDir);
}

function canOpenActionMenu(item) {
  return Boolean(item && (item.category === 'file' || item.category === 'app'));
}

function buildActionsForItem(item) {
  if (!item) return [];
  const actions = [];
  if (item.category === 'file') {
    const file = item.data || {};
    const path = file.path || item.id;
    const isDir = Boolean(file.isDir);
    if (state.activeDialog?.hwnd) {
      actions.push({
        id: 'navigateDialog',
        icon: 'dialog',
        label: isDir ? '跳转到当前文件对话框' : '在当前文件对话框中选中',
        sub: state.activeDialog.title || '打开/保存对话框',
        hint: 'Ctrl+G',
        run: () => call('quick.fileAction', { action: 'navigateDialog', path, targetHwnd: state.activeDialog.hwnd }),
        hideAfter: false,
      });
    }
    const isMac = state.platform === 'darwin';
    const fileMgr = isMac ? '访达' : '资源管理器';
    const trashName = isMac ? '废纸篓' : '回收站';
    if (state.mode === 'explorer-filter' && isDir && state.explorerHwnd) {
      actions.push({
        id: 'navigateExplorer',
        icon: 'folder',
        label: `在当前${fileMgr}进入目录`,
        sub: path,
        hint: 'Enter',
        run: () => call('quick.fileAction', { action: 'navigateExplorer', path, targetHwnd: state.explorerHwnd }),
        hideAfter: true,
      });
    }
    actions.push({
      id: 'open',
      icon: isDir ? 'folder' : 'open',
      label: isDir ? '打开文件夹' : '打开文件',
      sub: path,
      hint: 'Enter',
      run: () => call('quick.fileAction', { action: 'open', path }),
      hideAfter: true,
    });
    if (state.mode === 'explorer-filter' && state.explorerHwnd) {
      actions.push({
        id: 'selectInExplorer',
        icon: 'locate',
        label: `在${fileMgr}中选中此项`,
        sub: item.title,
        hint: isMac ? '⌘+Enter' : 'Ctrl+Enter',
        run: () => call('quick.fileAction', { action: 'selectInExplorer', path, targetHwnd: state.explorerHwnd }),
        hideAfter: true,
      });
    } else {
      actions.push({
        id: 'reveal',
        icon: 'locate',
        label: isMac ? '在访达中显示' : '在资源管理器中定位',
        sub: file.dir || path,
        run: () => call('quick.fileAction', { action: 'reveal', path }),
        hideAfter: true,
      });
    }
    if (isDir) {
      actions.push({
        id: 'searchInside',
        icon: 'search',
        label: '在此目录内搜索文件',
        sub: path,
        run: async () => {
          closeActionMenu(false);
          state.mode = 'launcher';
          state.scopedFileDir = path;
          state.category = 'file';
          state.query = '';
          input.value = '';
          state.selectedIndex = 0;
          updatePlaceholderForMode();
          render();
          input.focus();
        },
        hideAfter: false,
      });
    }
    actions.push({
      id: 'openTerminal',
      icon: 'terminal',
      label: isDir ? '在终端打开此目录' : '在终端打开所在目录',
      sub: isMac ? '终端 / iTerm / Ghostty' : 'Windows Terminal / PowerShell',
      run: () => call('quick.fileAction', { action: 'openTerminal', path }),
      hideAfter: true,
    });
    for (const ed of state.editors || []) {
      if (isDir && !['vscode', 'cursor', 'antigravity', 'windsurf', 'trae', 'zed'].includes(ed.id)) continue;
      const isCJK = /[\u4e00-\u9fff]/.test(ed.name || '');
      actions.push({
        id: `editor:${ed.id}`,
        icon: 'editor',
        label: isCJK ? `用${ed.name}打开` : `用 ${ed.name} 打开`,
        sub: ed.path,
        run: () => call('quick.fileAction', { action: 'openEditor', path, editorId: ed.id }),
        hideAfter: true,
      });
    }
    if (!isDir && !isMac) {
      actions.push({
        id: 'openWith',
        icon: 'openWith',
        label: '打开方式…',
        sub: '选择其他本机应用打开',
        run: () => call('quick.fileAction', { action: 'openWith', path }),
        hideAfter: true,
      });
    }
    actions.push({
      id: 'copyFile',
      icon: 'copy',
      label: isDir ? '复制文件夹' : '复制文件',
      sub: '可直接粘贴到聊天窗口或文件夹',
      hint: isMac ? '⌘+C' : 'Ctrl+C',
      group: 'copy',
      run: async () => {
        await call('quick.fileAction', { action: 'copyFile', path });
        showToast(`已复制「${item.title}」`);
      },
      hideAfter: false,
    });
    actions.push({
      id: 'copyPath',
      icon: 'path',
      label: '复制完整路径',
      sub: path,
      group: 'copy',
      run: async () => {
        await call('quick.fileAction', { action: 'copyPath', path });
        showToast('已复制完整路径');
      },
      hideAfter: false,
    });
    actions.push({
      id: 'copyName',
      icon: 'name',
      label: '复制名称',
      sub: item.title,
      group: 'copy',
      run: async () => {
        await call('quick.fileAction', { action: 'copyName', path });
        showToast('已复制名称');
      },
      hideAfter: false,
    });
    if (file.dir) {
      actions.push({
        id: 'copyDir',
        icon: 'folder',
        label: '复制所在目录路径',
        sub: file.dir,
        group: 'copy',
        run: async () => {
          await call('quick.fileAction', { action: 'copyDir', path });
          showToast('已复制所在目录路径');
        },
        hideAfter: false,
      });
    }
    if (!isMac) {
      actions.push({
        id: 'contextMenu',
        icon: 'menu',
        label: '系统右键菜单',
        sub: '含压缩、Git 等全部资源管理器扩展',
        group: 'system',
        run: () => call('quick.fileAction', { action: 'contextMenu', path }),
        hideAfter: false, // backend hides quickWindow right before TrackPopupMenuEx
      });
    }
    actions.push({
      id: 'properties',
      icon: 'info',
      label: isMac ? '显示简介' : '属性',
      sub: isMac ? '打开访达简介窗口' : '打开系统文件属性窗口',
      group: 'system',
      run: () => call('quick.fileAction', { action: 'properties', path }),
      hideAfter: true,
    });
    actions.push({
      id: 'recycle',
      icon: 'trash',
      label: `移至${trashName}`,
      sub: `安全删除到系统${trashName}（可还原）`,
      group: 'system',
      danger: true,
      confirm: true,
      run: async () => {
        await call('quick.fileAction', { action: 'recycle', path });
        state.fileResults = state.fileResults.filter((f) => f.path !== path);
        state.explorerItems = state.explorerItems.filter((f) => f.path !== path);
        showToast(`已移至${trashName}：${item.title}`);
        closeActionMenu(true);
      },
      hideAfter: false,
    });
    return actions;
  }

  if (item.category === 'app') {
    const isMac = state.platform === 'darwin';
    const app = item.data || {};
    const targetPath = app.targetPath || '';
    const openLabel = isSystemApp(app) ? '打开系统组件' : '启动应用';
    actions.push({
      id: 'launch',
      icon: 'launch',
      label: openLabel,
      sub: item.title,
      hint: 'Enter',
      run: () => call('quick.launchApp', { id: item.id, asAdmin: false }),
      hideAfter: true,
    });
    if (!isMac && canRunAppAsAdmin(app)) {
      actions.push({
        id: 'launchAdmin',
        icon: 'shield',
        label: '以管理员身份运行',
        sub: targetPath || app.launch,
        run: () => call('quick.launchApp', { id: item.id, asAdmin: true }),
        hideAfter: true,
      });
    }
    if (targetPath) {
      actions.push({
        id: 'revealApp',
        icon: 'locate',
        label: isMac ? '在访达中显示应用' : '打开应用所在位置',
        sub: targetPath,
        run: () => call('quick.fileAction', { action: 'reveal', path: targetPath }),
        hideAfter: true,
      });
      actions.push({
        id: 'copyAppPath',
        icon: 'path',
        label: '复制程序路径',
        sub: targetPath,
        group: 'copy',
        run: async () => {
          await call('quick.fileAction', { action: 'copyPath', path: targetPath });
          showToast('已复制程序路径');
        },
        hideAfter: false,
      });
      actions.push({
        id: 'appProperties',
        icon: 'info',
        label: isMac ? '显示简介' : '属性',
        sub: isMac ? '打开应用简介窗口' : '打开程序文件属性',
        group: 'system',
        run: () => call('quick.fileAction', { action: 'properties', path: targetPath }),
        hideAfter: true,
      });
    }
  }
  return actions;
}

function openActionMenu(item) {
  if (!canOpenActionMenu(item)) return;
  closeContextMenu(false);
  state.actionTarget = item;
  state.actionSavedQuery = state.query;
  state.actionQuery = '';
  state.actionSelectedIndex = 0;
  state.actionConfirmId = '';
  state.detailKey = null;
  renderDetail(null);
  input.value = '';
  input.placeholder = '输入筛选动作（支持拼音，Enter 执行，← 返回）';
  render({ resetScroll: true, skipFileSchedule: true });
  input.focus();
}

function closeActionMenu(restoreInput = true) {
  if (!state.actionTarget) return;
  state.actionTarget = null;
  state.actionQuery = '';
  state.actionSelectedIndex = 0;
  state.actionEntries = [];
  state.actionConfirmId = '';
  if (restoreInput) {
    state.query = state.actionSavedQuery;
    input.value = state.query;
  }
  updatePlaceholderForMode();
  render({ resetScroll: false, skipFileSchedule: true });
  input.focus();
}

async function executeActionEntry(act) {
  if (!act) return;
  if (act.confirm && state.actionConfirmId !== act.id) {
    state.actionConfirmId = act.id;
    render({ resetScroll: false, skipFileSchedule: true });
    showToast(state.platform === 'darwin' ? '再次按回车或点击确认移至废纸篓' : '再次按回车或点击确认移至回收站');
    return;
  }
  state.actionConfirmId = '';
  const target = state.actionTarget;
  try {
    if (target?.key) recordUse(target.key);
    await act.run();
    if (act.hideAfter) {
      requestHide();
    }
  } catch (err) {
    showToast(err?.message || '执行动作失败', true);
  }
}

function updatePlaceholderForMode() {
  if (state.actionTarget) {
    input.placeholder = '输入筛选动作（支持拼音，Enter 执行，← 返回）';
  } else if (state.mode === 'dialog-dock') {
    input.placeholder = '搜索目录或文件快速跳转…';
  } else if (state.mode === 'explorer-filter') {
    input.placeholder = state.explorerRecursive ? '在当前目录及子目录中搜索…' : '输入关键词或拼音筛选当前文件夹…';
  } else if (state.mode === 'quick-switch') {
    input.placeholder = '选择常用目录，或输入关键词/拼音搜任意目录与文件…';
  } else if (state.scopedFileDir) {
    input.placeholder = `在「${state.scopedFileDir}」中搜索文件…`;
  } else if (state.mode === 'launcher' && state.category !== 'all' && CATEGORY_PLACEHOLDERS[state.category]) {
    input.placeholder = CATEGORY_PLACEHOLDERS[state.category];
  } else {
    input.placeholder = DEFAULT_PLACEHOLDER;
  }
}

async function loadExplorerContext(hwnd, dir) {
  const seq = ++state.explorerSeq;
  state.explorerLoading = true;
  render({ resetScroll: true, skipFileSchedule: true });
  try {
    const res = await call('quick.explorerContext', { hwnd, dir });
    if (seq !== state.explorerSeq) return;
    state.explorerLoading = false;
    state.explorerDir = res?.dir || dir || '';
    state.explorerDirName = res?.dirName || state.explorerDir;
    state.explorerItems = Array.isArray(res?.items) ? res.items : [];
    render({ resetScroll: true });
  } catch (err) {
    if (seq !== state.explorerSeq) return;
    state.explorerLoading = false;
    state.explorerItems = [];
    showToast(err?.message || '读取当前目录失败', true);
    render({ resetScroll: true, skipFileSchedule: true });
  }
}

async function loadQuickSwitchContext(dialogHwnd) {
  const seq = ++state.quickSwitchSeq;
  state.quickSwitchLoading = true;
  if (state.mode !== 'dialog-dock') {
    render({ resetScroll: true, skipFileSchedule: true });
  }
  try {
    const res = await call('quick.quickSwitchContext', { dialogHwnd });
    if (seq !== state.quickSwitchSeq) return;
    state.quickSwitchLoading = false;
    if (res?.dialog) state.activeDialog = res.dialog;
    state.quickSwitchFolders = Array.isArray(res?.explorerFolders) ? res.explorerFolders : [];
    state.quickSwitchPriorityDirs = Array.isArray(res?.priorityDirs) ? res.priorityDirs : [];
    if (state.mode === 'dialog-dock') {
      renderDockChips();
      return;
    }
    render({ resetScroll: true });
  } catch (err) {
    if (seq !== state.quickSwitchSeq) return;
    state.quickSwitchLoading = false;
    if (state.mode === 'dialog-dock') return;
    showToast(err?.message || '读取对话框上下文失败', true);
    render({ resetScroll: true, skipFileSchedule: true });
  }
}

function formatRelativeSubdir(fullDir, baseDir) {
  const f = String(fullDir || '').replace(/[\\/]+$/, '');
  const b = String(baseDir || '').replace(/[\\/]+$/, '');
  if (!f || !b) return formatCompactPath(fullDir, 46);
  const fl = f.toLowerCase();
  const bl = b.toLowerCase();
  if (fl === bl) return '当前目录';
  if (fl.startsWith(bl + '\\') || fl.startsWith(bl + '/')) {
    return `.\\${f.slice(b.length + 1)}`;
  }
  return formatCompactPath(fullDir, 46);
}

function computeExplorerFilterMatches() {
  const text = state.query.trim();
  const entries = [];
  const seenPaths = new Set();

  // 1. Always match immediate children of the current folder first (0ms latency).
  const compiledExplorerQuery = text ? compileQuery(text) : null;
  for (let i = 0; i < state.explorerItems.length; i++) {
    const f = state.explorerItems[i];
    if (!text) {
      const entry = buildFileEntry(f, i, '');
      entry.item.subtitle = f.isDir ? '当前目录 · 文件夹' : [formatFileSize(f.size), '当前目录'].filter(Boolean).join(' · ');
      seenPaths.add(String(f.path || '').toLowerCase());
      entries.push({ ...entry, score: (f.isDir ? 40 : 20) + usageBoost(entry.item.key, '') - i * 0.01 });
      continue;
    }
    // Match filename ONCE using cached prepared forms before constructing row item objects.
    const forms = f._nameForms || (f._nameForms = prepareTextForms(f.name));
    const hit = matchPrepared(forms, compiledExplorerQuery);
    if (!hit.matched) continue;
    const entry = buildFileEntry(f, i, '');
    entry.item.subtitle = f.isDir ? '当前目录 · 文件夹' : [formatFileSize(f.size), '当前目录'].filter(Boolean).join(' · ');
    seenPaths.add(String(f.path || '').toLowerCase());
    entries.push({
      item: entry.item,
      score: 120 + hit.score + (f.isDir ? 10 : 0) + usageBoost(entry.item.key, text),
      titleRanges: hit.ranges,
      subRanges: [],
    });
  }

  // 2. When recursive mode is active (default Listary-style), seamlessly append
  //    nested files & folders under the current path from Everything below direct hits.
  if (state.explorerRecursive && text) {
    const cacheKey = `${state.explorerDir}|${text}`;
    const items = state.fileQuery === cacheKey ? state.fileResults : [];
    for (let idx = 0; idx < items.length; idx++) {
      const f = items[idx];
      const low = String(f.path || '').toLowerCase();
      if (!low || seenPaths.has(low)) continue;
      seenPaths.add(low);
      const entry = buildFileEntry(f, idx, text);
      const rel = formatRelativeSubdir(f.dir, state.explorerDir);
      const sizeText = f.isDir ? '文件夹' : formatFileSize(f.size);
      entry.item.subtitle = [rel, sizeText].filter(Boolean).join(' · ');
      entries.push({
        ...entry,
        score: entry.score + (f.isDir ? 8 : 0),
      });
    }
  }

  if (text) {
    entries.sort((a, b) => b.score - a.score || zhCollator.compare(a.item.title, b.item.title));
  }
  return entries;
}

function computeQuickSwitchMatches() {
  const text = state.query.trim();
  const seen = new Set();
  const out = [];

  const pushFolderCandidate = (path, title, tag, baseBoost) => {
    const lowKey = path.toLowerCase();
    if (seen.has(lowKey)) return;
    const item = {
      key: `file:${path}`,
      id: path,
      category: 'file',
      title,
      subtitle: path,
      extraFields: [path],
      quickSwitchTag: tag,
      data: { name: title, dir: path, path, isDir: true, size: -1 },
    };
    if (!text) {
      seen.add(lowKey);
      out.push({ item, score: baseBoost + usageBoost(item.key, ''), titleRanges: [], subRanges: [] });
      return;
    }
    const tHit = matchWithHighlights(title, text);
    const pHit = matchWithHighlights(path, text);
    if (tHit.matched || pHit.matched) {
      seen.add(lowKey);
      out.push({
        item,
        score: baseBoost + (tHit.matched ? tHit.score + 30 : pHit.score) + usageBoost(item.key, text),
        titleRanges: tHit.matched ? tHit.ranges : [],
        subRanges: pHit.matched ? pHit.ranges : [],
      });
    }
  };

  state.quickSwitchFolders.forEach((f, idx) => {
    pushFolderCandidate(f.path, f.name || f.path, f.activeTab ? '当前资源管理器' : '资源管理器标签', 120 - idx * 3);
  });
  state.quickSwitchPriorityDirs.forEach((dir, idx) => {
    const parts = dir.replace(/[\\/]+$/, '').split(/[\\/]/);
    const title = parts[parts.length - 1] || dir;
    pushFolderCandidate(dir, title, '优先目录', 80 - idx * 2);
  });

  if (text && state.fileQuery === `|${text}` && state.fileResults.length) {
    state.fileResults.forEach((f, idx) => {
      const lowKey = f.path.toLowerCase();
      if (seen.has(lowKey)) return;
      seen.add(lowKey);
      const entry = buildFileEntry(f, idx, text);
      out.push({
        ...entry,
        score: entry.score + (f.isDir ? 18 : 0),
      });
    });
  }

  out.sort((a, b) => b.score - a.score);
  return out;
}

// 单次扫描同时计算全部分类命中计数与当前激活分类的排序结果，避免重复扫描
function computeMatches() {
  if (state.mode === 'explorer-filter') {
    return { prefix: null, text: state.query.trim(), activeCat: 'file', counts: {}, entries: computeExplorerFilterMatches() };
  }
  if (state.mode === 'quick-switch') {
    return { prefix: null, text: state.query.trim(), activeCat: 'file', counts: {}, entries: computeQuickSwitchMatches() };
  }

  const { prefix, text } = parseQueryInput(state.query);
  const activeCat = state.scopedFileDir ? 'file' : (prefix ? prefix.category : state.category);
  const counts = { all: 0, app: 0, file: 0, config: 0, middleware: 0, env: 0, favorite: 0 };
  if (!text && !prefix && activeCat === 'all' && !state.scopedFileDir) {
    if (!state.showRecentOnEmpty) {
      return { prefix, text, activeCat, counts, entries: [] };
    }
    const usedAll = [];
    const seenKeys = new Set();
    for (const item of state.items) {
      const boost = usageBoost(item.key, '');
      if (boost <= 0) continue;
      const nk = normalizeUsageKey(item.key);
      if (seenKeys.has(nk)) continue;
      seenKeys.add(nk);
      usedAll.push({ item, score: 40 + boost, titleRanges: [], subRanges: [] });
    }
    for (let i = 0; i < state.recentFiles.length; i++) {
      const f = state.recentFiles[i];
      const entry = buildFileEntry(f, i, '');
      const nk = normalizeUsageKey(entry.item.key);
      if (seenKeys.has(nk)) continue;
      seenKeys.add(nk);
      usedAll.push(entry);
    }
    usedAll.sort((a, b) => b.score - a.score || a.item.title.localeCompare(b.item.title, 'zh-CN'));
    if (usedAll.length > 0) {
      const cappedAll = usedAll.slice(0, 20);
      for (const entry of cappedAll) {
        counts.all++;
        if (entry.item.category in counts) counts[entry.item.category]++;
      }
      const filtered = activeCat === 'all'
        ? cappedAll
        : cappedAll.filter((entry) => entry.item.category === activeCat);
      return { prefix, text, activeCat, counts, entries: filtered };
    }
    // Cold start fallback: no usage history anywhere yet, show top items from snapshot.
    const fallbackAll = state.items.slice(0, 12).map((item) => ({ item, score: 10, titleRanges: [], subRanges: [] }));
    for (const entry of fallbackAll) {
      counts.all++;
      if (entry.item.category in counts) counts[entry.item.category]++;
    }
    const filteredFallback = activeCat === 'all'
      ? fallbackAll
      : fallbackAll.filter((entry) => entry.item.category === activeCat);
    return { prefix, text, activeCat, counts, entries: filteredFallback };
  }

  const scopeKey = `${state.scopedFileDir || ''}|${text}`;
  if (state.scopedFileDir) {
    const fileEntries = state.fileQuery === scopeKey
      ? sortFileEntriesByUsage(state.fileResults.map((f, idx) => buildFileEntry(f, idx, text)), text)
      : [];
    counts.file = state.fileTotal > fileEntries.length ? state.fileTotal : fileEntries.length;
    counts.all = counts.file;
    return { prefix: null, text, activeCat: 'file', counts, entries: fileEntries };
  }

  // Reuse cached non-file match scoring when async quick.searchFiles returns for the same query.
  const nonFileKey = `${state.snapshotEpoch}|${state.usageVersion}|${activeCat}|${text}`;
  let allMatched;
  if (state.nonFileMatchCacheKey === nonFileKey && state.nonFileMatchCacheVal) {
    const cached = state.nonFileMatchCacheVal;
    Object.assign(counts, cached.counts);
    allMatched = cached.entries.slice();
  } else {
    allMatched = [];
    const compiledText = text ? compileQuery(text) : null;
    const spaceTokens = text && text.includes(' ')
      ? text.split(/\s+/).filter(Boolean).map((tok) => compileQuery(tok))
      : null;
    for (let i = 0; i < state.items.length; i++) {
      const item = state.items[i];
      if (!text) {
        counts.all++;
        if (item.category in counts) counts[item.category]++;
        if (activeCat === 'all' || item.category === activeCat) {
          allMatched.push({ item, score: 10 + usageBoost(item.key, ''), titleRanges: [], subRanges: [] });
        }
        continue;
      }
      const titleForms = item._titleForms || (item._titleForms = prepareTextForms(item.title));
      const titleHit = matchPrepared(titleForms, compiledText);
      let subHit = null;
      let bestScore = 0;
      if (titleHit.matched) {
        bestScore = titleHit.score + (item.category === 'app' ? 45 : 40);
      } else {
        const subForms = (item.category === 'env' && item.data.protected)
          ? null
          : (item._subForms || (item._subForms = prepareTextForms(item.subtitle)));
        if (subForms) {
          subHit = matchPrepared(subForms, compiledText);
        }
        if (subHit && subHit.matched) {
          bestScore = subHit.score + 10;
        } else {
          const extraForms = item._extraForms || (item.extraFields?.length ? (item._extraForms = item.extraFields.map(prepareTextForms)) : null);
          if (extraForms) {
            for (let j = 0; j < extraForms.length; j++) {
              const res = matchPrepared(extraForms[j], compiledText);
              if (res.matched && res.score > bestScore) bestScore = res.score;
            }
          }
          // Multi-word cross-field match without allocating/re-tokenizing a huge combined string.
          if (bestScore === 0 && spaceTokens && spaceTokens.length > 1 && extraForms) {
            let allTokMatched = true;
            let tokScoreSum = 0;
            for (let t = 0; t < spaceTokens.length; t++) {
              const ct = spaceTokens[t];
              let hitScore = 0;
              const th = matchPrepared(titleForms, ct);
              if (th.matched) hitScore = th.score;
              else {
                for (let j = 0; j < extraForms.length; j++) {
                  const eh = matchPrepared(extraForms[j], ct);
                  if (eh.matched && eh.score > hitScore) hitScore = eh.score;
                }
              }
              if (hitScore === 0) {
                allTokMatched = false;
                break;
              }
              tokScoreSum += hitScore;
            }
            if (allTokMatched) {
              bestScore = Math.max(25, Math.round(tokScoreSum / spaceTokens.length) - 5);
            }
          }
        }
      }
      if (bestScore > 0) {
        counts.all++;
        if (item.category in counts) counts[item.category]++;
        if (activeCat === 'all' || item.category === activeCat) {
          allMatched.push({
            item,
            score: bestScore + usageBoost(item.key, text),
            titleRanges: titleHit.matched ? titleHit.ranges : [],
            subRanges: subHit && subHit.matched ? subHit.ranges : [],
          });
        }
      }
    }
    state.nonFileMatchCacheKey = nonFileKey;
    state.nonFileMatchCacheVal = { counts: { ...counts }, entries: allMatched.slice() };
  }

  if (text && state.fileQuery === scopeKey && state.fileResults.length) {
    counts.file = state.fileTotal > state.fileResults.length ? state.fileTotal : state.fileResults.length;
    counts.all += counts.file;
    if (activeCat === 'file') {
      // Float frequently-clicked files to the top while keeping unused Everything results in backend order.
      const fileEntries = sortFileEntriesByUsage(state.fileResults.map((f, idx) => buildFileEntry(f, idx, text)), text);
      return { prefix, text, activeCat, counts, entries: fileEntries };
    }
    if (activeCat === 'all') {
      state.fileResults.forEach((f, idx) => {
        allMatched.push(buildFileEntry(f, idx, text));
      });
    }
  }

  allMatched.sort((a, b) => b.score - a.score || zhCollator.compare(a.item.title, b.item.title));

  if (text) {
    const directURL = looksLikeDirectURL(text);
    if (directURL) {
      const exactExists = allMatched.some(
        (m) => isWebItem(m.item) && (m.item.data.url || m.item.data.address)?.toLowerCase() === directURL.toLowerCase(),
      );
      if (!exactExists) {
        counts.all++;
        counts.favorite++;
        if (activeCat === 'all' || activeCat === 'favorite') {
          allMatched.push({
            item: {
              key: `direct:${directURL}`,
              id: directURL,
              category: 'direct',
              title: `打开网址：${directURL}`,
              subtitle: '使用系统默认浏览器直接访问',
              data: { url: directURL },
            },
            score: 1,
            titleRanges: [],
            subRanges: [],
          });
        }
      }
    }
  }

  return { prefix, text, activeCat, counts, entries: allMatched };
}

const fileIconSVGCache = new Map();
function makeFileIconSVG(kind) {
  const cached = fileIconSVGCache.get(kind);
  if (cached) return cached.cloneNode(true);
  const svg = buildFileIconSVG(kind);
  fileIconSVGCache.set(kind, svg);
  return svg.cloneNode(true);
}

function buildFileIconSVG(kind) {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('width', '18');
  svg.setAttribute('height', '18');
  svg.setAttribute('viewBox', '0 0 18 18');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('aria-hidden', 'true');
  const addFill = (d, opacity = '0.18') => {
    const p = document.createElementNS(ns, 'path');
    p.setAttribute('d', d);
    p.setAttribute('fill', 'currentColor');
    p.setAttribute('fill-opacity', opacity);
    svg.append(p);
  };
  const addStroke = (d, width = '1.45') => {
    const p = document.createElementNS(ns, 'path');
    p.setAttribute('d', d);
    p.setAttribute('stroke', 'currentColor');
    p.setAttribute('stroke-width', width);
    p.setAttribute('stroke-linecap', 'round');
    p.setAttribute('stroke-linejoin', 'round');
    svg.append(p);
  };
  const addCircle = (cx, cy, r, fill = false) => {
    const c = document.createElementNS(ns, 'circle');
    c.setAttribute('cx', String(cx));
    c.setAttribute('cy', String(cy));
    c.setAttribute('r', String(r));
    if (fill) {
      c.setAttribute('fill', 'currentColor');
    } else {
      c.setAttribute('stroke', 'currentColor');
      c.setAttribute('stroke-width', '1.45');
    }
    svg.append(c);
  };

  const docShell = 'M4.2 2.4h6.1l3.5 3.5v9.2a1.2 1.2 0 0 1-1.2 1.2H4.2A1.2 1.2 0 0 1 3 15.1V3.6a1.2 1.2 0 0 1 1.2-1.2z';
  const docFold = 'M10.3 2.4V5.9h3.5';

  switch (kind) {
    case 'folder':
      addFill('M2.3 5a1.2 1.2 0 0 1 1.2-1.2h3.4l1.5 1.6h6.1a1.2 1.2 0 0 1 1.2 1.2v6.9a1.2 1.2 0 0 1-1.2 1.2H3.5a1.2 1.2 0 0 1-1.2-1.2V5z', '0.22');
      addStroke('M2.3 5a1.2 1.2 0 0 1 1.2-1.2h3.4l1.5 1.6h6.1a1.2 1.2 0 0 1 1.2 1.2v6.9a1.2 1.2 0 0 1-1.2 1.2H3.5a1.2 1.2 0 0 1-1.2-1.2V5z');
      break;
    case 'exe':
      addFill('M2.6 3.5a1.3 1.3 0 0 1 1.3-1.3h10.2a1.3 1.3 0 0 1 1.3 1.3v11a1.3 1.3 0 0 1-1.3 1.3H3.9a1.3 1.3 0 0 1-1.3-1.3v-11z', '0.16');
      addStroke('M2.6 3.5a1.3 1.3 0 0 1 1.3-1.3h10.2a1.3 1.3 0 0 1 1.3 1.3v11a1.3 1.3 0 0 1-1.3 1.3H3.9a1.3 1.3 0 0 1-1.3-1.3v-11zM2.6 6.2h12.8M7.3 9.2l3.8 2.1-3.8 2.1V9.2z');
      break;
    case 'shortcut':
      addFill('M3 4.2a1.2 1.2 0 0 1 1.2-1.2h9.6A1.2 1.2 0 0 1 15 4.2v9.6a1.2 1.2 0 0 1-1.2 1.2H4.2A1.2 1.2 0 0 1 3 13.8V4.2z', '0.16');
      addStroke('M3 4.2a1.2 1.2 0 0 1 1.2-1.2h9.6A1.2 1.2 0 0 1 15 4.2v9.6a1.2 1.2 0 0 1-1.2 1.2H4.2A1.2 1.2 0 0 1 3 13.8V4.2z');
      addStroke('M6.3 11.7c.4-2.5 2-3.9 4.9-3.9h.7M9.9 5.9l2 1.9-2 1.9');
      break;
    case 'link':
      addFill('M9 2.6a6.4 6.4 0 1 0 0 12.8a6.4 6.4 0 1 0 0-12.8z', '0.16');
      addStroke('M9 2.6a6.4 6.4 0 1 0 0 12.8a6.4 6.4 0 1 0 0-12.8zM2.8 9h12.4M9 2.6c1.9 1.7 2.8 3.9 2.8 6.4S10.9 13.7 9 15.4C7.1 13.7 6.2 11.5 6.2 9S7.1 4.3 9 2.6z');
      break;
    case 'markdown':
      addFill(docShell, '0.16');
      addStroke(`${docShell} ${docFold}`);
      addStroke('M5.4 13.1V9.2l2.1 2.2 2.1-2.2v3.9M11.7 9.2v3.8M10.5 11.8l1.2 1.2 1.2-1.2', '1.35');
      break;
    case 'word':
      addFill(docShell, '0.16');
      addStroke(`${docShell} ${docFold}`);
      addStroke('M5.6 8.6h6.8M5.6 11.1h6.8M5.6 13.5h4.5');
      break;
    case 'sheet':
      addFill('M2.8 3.6a1.2 1.2 0 0 1 1.2-1.2h10a1.2 1.2 0 0 1 1.2 1.2v10.8a1.2 1.2 0 0 1-1.2 1.2H4a1.2 1.2 0 0 1-1.2-1.2V3.6z', '0.16');
      addStroke('M2.8 3.6a1.2 1.2 0 0 1 1.2-1.2h10a1.2 1.2 0 0 1 1.2 1.2v10.8a1.2 1.2 0 0 1-1.2 1.2H4a1.2 1.2 0 0 1-1.2-1.2V3.6zM2.8 7h12.4M2.8 11.2h12.4M7.4 7v8.6');
      break;
    case 'slide':
      addFill('M2.5 3.6a1.2 1.2 0 0 1 1.2-1.2h10.6a1.2 1.2 0 0 1 1.2 1.2v7.6a1.2 1.2 0 0 1-1.2 1.2H3.7a1.2 1.2 0 0 1-1.2-1.2V3.6z', '0.16');
      addStroke('M2.5 3.6a1.2 1.2 0 0 1 1.2-1.2h10.6a1.2 1.2 0 0 1 1.2 1.2v7.6a1.2 1.2 0 0 1-1.2 1.2H3.7a1.2 1.2 0 0 1-1.2-1.2V3.6zM9 12.4v3M6.2 15.4h5.6M6 8.8l2-2 1.6 1.4 2.4-2.6');
      break;
    case 'pdf':
      addFill(docShell, '0.18');
      addStroke(`${docShell} ${docFold}`);
      addStroke('M5.5 11.4c1.3-2.9 2.7-4.4 3.4-4.4s.5 1.8-.3 3.2c1.2-.2 2.9-.1 3.7.4.5.3.2 1.1-.6 1.1-1.2 0-3.4-1.2-4.6-2.8-1 1.8-2.2 3.4-2.8 3.4-.5 0-.4-.8 1.2-.9z', '1.25');
      break;
    case 'database':
      addFill('M3.4 4.8C3.4 3.5 5.9 2.6 9 2.6s5.6.9 5.6 2.2v8.4c0 1.3-2.5 2.2-5.6 2.2s-5.6-.9-5.6-2.2V4.8z', '0.18');
      addStroke('M14.6 4.8c0 1.2-2.5 2.1-5.6 2.1S3.4 6 3.4 4.8 5.9 2.7 9 2.7s5.6.9 5.6 2.1z');
      addStroke('M3.4 4.8v8.4c0 1.2 2.5 2.1 5.6 2.1s5.6-.9 5.6-2.1V4.8M3.4 9c0 1.2 2.5 2.1 5.6 2.1s5.6-.9 5.6-2.1');
      break;
    case 'code':
      addFill('M2.6 3.8a1.2 1.2 0 0 1 1.2-1.2h10.4a1.2 1.2 0 0 1 1.2 1.2v10.4a1.2 1.2 0 0 1-1.2 1.2H3.8a1.2 1.2 0 0 1-1.2-1.2V3.8z', '0.14');
      addStroke('M6.4 6.2L3.6 9l2.8 2.8M11.6 6.2L14.4 9l-2.8 2.8M10 5.4L8 12.6');
      break;
    case 'config':
      addFill('M3 3.6a1.2 1.2 0 0 1 1.2-1.2h9.6A1.2 1.2 0 0 1 15 3.6v10.8a1.2 1.2 0 0 1-1.2 1.2H4.2A1.2 1.2 0 0 1 3 14.4V3.6z', '0.14');
      addStroke('M6.8 5c-1 0-1.4.5-1.4 1.4v1.3c0 .7-.4 1.3-1 1.3.6 0 1 .6 1 1.3v1.3c0 .9.4 1.4 1.4 1.4M11.2 5c1 0 1.4.5 1.4 1.4v1.3c0 .7.4 1.3 1 1.3-.6 0-1 .6-1 1.3v1.3c0 .9-.4 1.4-1.4 1.4');
      break;
    case 'script':
      addFill('M2.5 3.8a1.3 1.3 0 0 1 1.3-1.3h10.4a1.3 1.3 0 0 1 1.3 1.3v10.4a1.3 1.3 0 0 1-1.3 1.3H3.8a1.3 1.3 0 0 1-1.3-1.3V3.8z', '0.16');
      addStroke('M2.5 3.8a1.3 1.3 0 0 1 1.3-1.3h10.4a1.3 1.3 0 0 1 1.3 1.3v10.4a1.3 1.3 0 0 1-1.3 1.3H3.8a1.3 1.3 0 0 1-1.3-1.3V3.8zM5.6 6.8L8.4 9l-2.8 2.2M9.4 11.4h3.2');
      break;
    case 'image':
      addFill('M2.6 3.8a1.3 1.3 0 0 1 1.3-1.3h10.2a1.3 1.3 0 0 1 1.3 1.3v10.4a1.3 1.3 0 0 1-1.3 1.3H3.9a1.3 1.3 0 0 1-1.3-1.3V3.8z', '0.16');
      addStroke('M2.6 3.8a1.3 1.3 0 0 1 1.3-1.3h10.2a1.3 1.3 0 0 1 1.3 1.3v10.4a1.3 1.3 0 0 1-1.3 1.3H3.9a1.3 1.3 0 0 1-1.3-1.3V3.8z');
      addCircle(6.4, 6.5, 1.15, true);
      addStroke('M3.2 13.7l3.7-3.8 2.5 2.4 2.2-2.2 3.2 3.6');
      break;
    case 'video':
      addFill('M2.5 4a1.3 1.3 0 0 1 1.3-1.3h10.4A1.3 1.3 0 0 1 15.5 4v10a1.3 1.3 0 0 1-1.3 1.3H3.8A1.3 1.3 0 0 1 2.5 14V4z', '0.16');
      addStroke('M2.5 4a1.3 1.3 0 0 1 1.3-1.3h10.4A1.3 1.3 0 0 1 15.5 4v10a1.3 1.3 0 0 1-1.3 1.3H3.8A1.3 1.3 0 0 1 2.5 14V4z');
      addFill('M7.5 6.4l4.6 2.6-4.6 2.6V6.4z', '0.32');
      addStroke('M7.5 6.4l4.6 2.6-4.6 2.6V6.4z');
      break;
    case 'audio':
      addFill('M6.8 11.4a2 2 0 1 0 0 4a2 2 0 1 0 0-4zM13.2 10a2 2 0 1 0 0 4a2 2 0 1 0 0-4z', '0.28');
      addStroke('M8.5 13.1V4.6l6.2-1.5v8.6M8.5 7.4l6.2-1.5');
      addCircle(6.7, 13.2, 1.8);
      addCircle(12.9, 11.8, 1.8);
      break;
    case 'archive':
      addFill('M2.8 4.2a1.2 1.2 0 0 1 1.2-1.2h10a1.2 1.2 0 0 1 1.2 1.2v9.6a1.2 1.2 0 0 1-1.2 1.2H4a1.2 1.2 0 0 1-1.2-1.2V4.2z', '0.18');
      addStroke('M2.8 4.2a1.2 1.2 0 0 1 1.2-1.2h10a1.2 1.2 0 0 1 1.2 1.2v9.6a1.2 1.2 0 0 1-1.2 1.2H4a1.2 1.2 0 0 1-1.2-1.2V4.2zM2.8 6.8h12.4M7.4 10h3.2');
      break;
    case 'text':
      addFill(docShell, '0.14');
      addStroke(`${docShell} ${docFold}`);
      addStroke('M5.6 8.7h6.8M5.6 11.3h6.8M5.6 13.8h4.2');
      break;
    default:
      addFill(docShell, '0.14');
      addStroke(`${docShell} ${docFold}`);
      break;
  }
  return svg;
}

const catIconSVGCache = new Map();
function makeIconSVG(category) {
  const cached = catIconSVGCache.get(category);
  if (cached) return cached.cloneNode(true);
  const svg = buildCatIconSVG(category);
  catIconSVGCache.set(category, svg);
  return svg.cloneNode(true);
}

function buildCatIconSVG(category) {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('width', '16');
  svg.setAttribute('height', '16');
  svg.setAttribute('viewBox', '0 0 16 16');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('aria-hidden', 'true');
  const addPath = (d) => {
    const p = document.createElementNS(ns, 'path');
    p.setAttribute('d', d);
    p.setAttribute('stroke', 'currentColor');
    p.setAttribute('stroke-width', '1.35');
    p.setAttribute('stroke-linecap', 'round');
    p.setAttribute('stroke-linejoin', 'round');
    svg.append(p);
  };
  if (category === 'favorite') {
    addPath('M8 2.2l1.8 3.6 4 .6-2.9 2.8.7 4L8 11.3 4.4 13.2l.7-4-2.9-2.8 4-.6L8 2.2z');
  } else if (category === 'app') {
    addPath('M2.8 3.2h4.2v4.2H2.8zM9 3.2h4.2v4.2H9zM2.8 9.2h4.2v4.2H2.8zM9 9.2h4.2v4.2H9z');
  } else if (category === 'system') {
    addPath('M8 5.4a2.6 2.6 0 1 0 0 5.2 2.6 2.6 0 0 0 0-5.2z');
    addPath('M8 2.1v1.4M8 12.5v1.4M2.1 8h1.4M12.5 8h1.4M3.8 3.8l1 1M11.2 11.2l1 1M12.2 3.8l-1 1M4.8 11.2l-1 1');
  } else if (category === 'folder') {
    addPath('M2.2 4.2a1 1 0 0 1 1-1h3l1.4 1.5h5.2a1 1 0 0 1 1 1v6.2a1 1 0 0 1-1 1H3.2a1 1 0 0 1-1-1V4.2z');
  } else if (category === 'file') {
    addPath('M4 2.2h5.2l2.8 2.8v8.8a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V3.2a1 1 0 0 1 1-1zM9.2 2.2V5H12');
  } else if (category === 'middleware') {
    addPath('M2.5 3.5h11v3.6h-11zM2.5 9h11v3.6h-11z');
  } else if (category === 'env') {
    addPath('M4 5l3 3-3 3M8.5 11h3.5');
  } else if (category === 'direct') {
    addPath('M4 12L12 4M6 4h6v6');
  } else {
    addPath('M2.5 4.8h11M2.5 8h11M2.5 11.2h11');
    const addDot = (cx, cy) => {
      const c = document.createElementNS(ns, 'circle');
      c.setAttribute('cx', String(cx));
      c.setAttribute('cy', String(cy));
      c.setAttribute('r', '1.45');
      c.setAttribute('fill', 'currentColor');
      svg.append(c);
    };
    addDot(5.4, 4.8);
    addDot(10.6, 8);
    addDot(6.8, 11.2);
  }
  return svg;
}

function makeBadges(item) {
  const nodes = [];
  const pill = (text, cls = '') => h('span', { className: cls ? `pill ${cls}` : 'pill' }, text);
  if (item.category === 'app') {
    if (item.data.kind === 'system') nodes.push(pill('系统组件', 'system'));
    else nodes.push(pill(item.data.kind === 'store' ? '商店应用' : '应用', 'web'));
  } else if (item.category === 'file') {
    if (item.data.isDir) nodes.push(pill('文件夹'));
    else {
      const ext = fileExtensionLabel(item.data.name);
      nodes.push(pill(ext || '文件'));
    }
  } else if (item.category === 'favorite') {
    nodes.push(pill('Web 收藏', 'web'));
  } else if (item.category === 'direct') {
    nodes.push(pill('直达网址', 'web'));
  } else if (item.category === 'config') {
    if (item.data.environment) nodes.push(pill(item.data.environment));
    if (isWebItem(item)) nodes.push(pill('Web 跳转', 'web'));
    else if (item.data.type) nodes.push(pill(String(item.data.type).toUpperCase()));
  } else if (item.category === 'middleware') {
    if (item.isScene) {
      nodes.push(pill('场景'));
    } else if (item.data.status === 'running') {
      nodes.push(pill('● 运行中', 'running'));
    } else if (item.data.status === 'stopped') {
      nodes.push(pill('○ 已停止'));
    } else {
      nodes.push(pill('状态检测中…'));
    }
  } else if (item.category === 'env') {
    nodes.push(pill(item.data.scope === 'system' ? '系统级' : '用户级', item.data.scope === 'system' ? 'system' : ''));
  }
  return nodes;
}

function primaryCopyPayload(item) {
  if (item.category === 'app') {
    if (item.data.targetPath) return { text: item.data.targetPath, label: '路径' };
    if (isReadableSystemURI(item.data.launch)) return { text: item.data.launch, label: '入口' };
    return { text: item.title, label: '名称' };
  }
  if (item.category === 'file') return { text: item.data.path, label: '路径' };
  if (item.category === 'favorite' || item.category === 'direct') return { text: item.data.url, label: '网址' };
  if (item.category === 'config') return { text: item.data.address, label: '地址' };
  if (item.category === 'env') return { text: item.data.value, label: '变量值' };
  if (item.category === 'middleware') {
    const ports = Array.isArray(item.data.ports) && item.data.ports.length ? item.data.ports.join(', ') : '';
    return { text: ports || item.data.service || item.data.executable || item.title, label: ports ? '端口' : '名称' };
  }
  return { text: item.title, label: '内容' };
}

function recordUse(key, explicitQuery) {
  if (!key || key.startsWith('direct:')) return;
  const normKey = normalizeUsageKey(key);
  if (!normKey) return;
  const q = String(explicitQuery !== undefined ? explicitQuery : currentUsageQuery()).trim().toLowerCase().slice(0, 48);
  const cur = state.usage[normKey] || { count: 0, lastUsed: 0, queries: Object.create(null) };
  const nextQueries = Object.assign(Object.create(null), cur.queries || {});
  if (q) {
    nextQueries[q] = (Number(nextQueries[q]) || 0) + 1;
  }
  state.usage[normKey] = {
    count: (Number(cur.count) || 0) + 1,
    lastUsed: Math.floor(Date.now() / 1000),
    queries: nextQueries,
  };
  state.usageVersion++;
  state.nonFileMatchCacheKey = '';
  void call('quick.recordUse', { key, query: q }).catch(() => {});
}

async function copyPlain(text, label, btn) {
  try {
    await call('quick.copy', { text: String(text ?? '') });
    flashCopied(btn);
    showToast(`已复制${label}`);
  } catch (err) {
    showToast(err?.message || '复制失败', true);
  }
}

async function copySecret(configId, fieldName, label, btn) {
  try {
    await call('quick.copy', { kind: 'configSecret', id: configId, field: fieldName || '' });
    flashCopied(btn);
    showToast(`已复制${label}`);
  } catch (err) {
    showToast(err?.message || '读取秘密失败', true);
  }
}

async function revealConfigSecret(configId, secretKey) {
  if (state.revealedKeys.has(secretKey)) {
    state.revealedKeys.delete(secretKey);
    renderDetailOnly();
    return;
  }
  try {
    if (!state.revealedConfigs.has(configId)) {
      const full = await call('config.get', { id: configId });
      state.revealedConfigs.set(configId, full);
    }
    state.revealedKeys.add(secretKey);
    renderDetailOnly();
  } catch (err) {
    showToast(err?.message || '无法读取秘密内容', true);
  }
}

async function openWebEntry(item) {
  recordUse(item.key);
  try {
    if (item.category === 'favorite') {
      await call('favorite.open', { id: item.id });
    } else if (item.category === 'config') {
      if (String(item.data.type || '').toLowerCase() === 'web') await call('config.open', { id: item.id });
      else await call('quick.openURL', { url: item.data.address });
    } else if (item.category === 'direct') {
      await call('quick.openURL', { url: item.data.url });
    }
    requestHide();
  } catch (err) {
    showToast(err?.message || '打开网页失败', true);
  }
}

function openMainFor(item) {
  recordUse(item.key);
  const pageMap = { favorite: 'favorite', config: 'config', middleware: 'middleware', env: 'env' };
  const page = pageMap[item.category] || '';
  const query = item.isScene ? '' : (item.category === 'env' ? item.data.name : item.title);
  const scope = item.category === 'env' ? item.data.scope : '';
  resetQuickUI();
  void call('quick.openMain', { page, query, scope }).catch(() => {});
}

async function launchAppEntry(item, asAdmin = false) {
  recordUse(item.key);
  try {
    await call('quick.launchApp', { id: item.id, asAdmin });
    requestHide();
  } catch (err) {
    showToast(err?.message || '启动应用失败', true);
  }
}

async function openFileEntry(item) {
  recordUse(item.key);
  try {
    await call('quick.openPath', { path: item.data.path });
    requestHide();
  } catch (err) {
    showToast(err?.message || '打开路径失败', true);
  }
}

async function revealLocalPath(path) {
  try {
    await call('quick.revealPath', { path });
    requestHide();
  } catch (err) {
    showToast(err?.message || '打开所在位置失败', true);
  }
}

function clearMultiSelection(rerender = false) {
  if (!state.multiSelectedKeys.size && !state.multiRecycleConfirm) return;
  state.multiSelectedKeys.clear();
  state.multiAnchorIndex = -1;
  state.multiRecycleConfirm = false;
  if (rerender) render({ resetScroll: false, skipFileSchedule: true });
}

function getBatchSelectedFileItems(fallbackItem = null) {
  if (state.multiSelectedKeys.size > 0) {
    const items = [];
    for (const entry of state.visibleEntries) {
      if (isFileItem(entry.item) && state.multiSelectedKeys.has(entry.item.key)) {
        items.push(entry.item);
      }
    }
    if (items.length > 0 && (!fallbackItem || state.multiSelectedKeys.has(fallbackItem.key))) {
      return items;
    }
  }
  return fallbackItem && isFileItem(fallbackItem) ? [fallbackItem] : [];
}

async function copyFileHandle(item, btn) {
  const batch = getBatchSelectedFileItems(item);
  const paths = batch.map((it) => it.data?.path).filter(Boolean);
  if (!paths.length) return;
  try {
    for (const it of batch.slice(0, 10)) recordUse(it.key);
    await call('quick.copyFile', paths.length > 1 ? { paths } : { path: paths[0] });
    flashCopied(btn);
    if (paths.length > 1) {
      showToast(`已复制 ${paths.length} 个文件（可直接粘贴文件或路径）`);
    } else {
      showToast(`已复制文件「${batch[0].title}」（可直接粘贴文件或路径）`);
    }
  } catch (err) {
    showToast(err?.message || '复制文件失败', true);
  }
}

function draggableFilePath(item) {
  if (!item) return '';
  if (item.category === 'file' && item.data?.path) return item.data.path;
  return '';
}

let dragCandidate = null;

function releaseDragPointerCapture(cand) {
  if (!cand || cand.pointerId == null) return;
  try {
    if (document.documentElement.hasPointerCapture?.(cand.pointerId)) {
      document.documentElement.releasePointerCapture(cand.pointerId);
    }
  } catch {}
}

async function startNativeFileDrag(item, path) {
  if (!path || state.draggingFile) return;
  const batch = getBatchSelectedFileItems(item);
  const paths = batch.length > 1 ? batch.map((it) => it.data?.path).filter(Boolean) : [path];
  if (!paths.length) return;
  state.draggingFile = true;
  try {
    const res = await call('quick.startFileDrag', paths.length > 1 ? { paths } : { path: paths[0] });
    if (res?.dropped) {
      for (const it of batch.slice(0, 10)) recordUse(it.key);
    }
  } catch (err) {
    showToast(err?.message || '拖出文件失败', true);
  } finally {
    state.draggingFile = false;
    state.suppressClickUntil = Date.now() + 350;
  }
}

window.addEventListener('pointermove', (e) => {
  if (!dragCandidate || !dragCandidate.active || dragCandidate.started) return;
  if (dragCandidate.pointerId != null && e.pointerId !== dragCandidate.pointerId) return;
  if ((e.buttons & 1) === 0) {
    clearDragCandidate();
    return;
  }
  const dx = e.clientX - dragCandidate.startX;
  const dy = e.clientY - dragCandidate.startY;
  if (Math.hypot(dx, dy) < 4) return;
  dragCandidate.started = true;
  state.suppressClickUntil = Date.now() + 600;
  const cand = dragCandidate;
  dragCandidate = null;
  releaseDragPointerCapture(cand);
  e.preventDefault();
  void startNativeFileDrag(cand.item, cand.path);
});

function clearDragCandidate() {
  if (dragCandidate) {
    releaseDragPointerCapture(dragCandidate);
    dragCandidate = null;
  }
}
window.addEventListener('pointerup', clearDragCandidate);
window.addEventListener('pointercancel', clearDragCandidate);
window.addEventListener('blur', clearDragCandidate);

async function triggerPrimaryAction(item) {
  if (!item) return;
  if (state.mode === 'quick-switch' && isFileItem(item) && state.activeDialog?.hwnd) {
    recordUse(item.key);
    try {
      await call('quick.fileAction', { action: 'navigateDialog', path: item.data.path, targetHwnd: state.activeDialog.hwnd });
    } catch (err) {
      showToast(err?.message || '切换对话框目录失败', true);
    }
    return;
  }
  if (state.mode === 'explorer-filter' && isFileItem(item)) {
    recordUse(item.key);
    try {
      if (item.data.isDir && state.explorerHwnd) {
        await call('quick.fileAction', { action: 'navigateExplorer', path: item.data.path, targetHwnd: state.explorerHwnd });
      } else {
        await call('quick.fileAction', { action: 'open', path: item.data.path });
      }
      requestHide();
    } catch (err) {
      showToast(err?.message || '打开失败', true);
    }
    return;
  }
  if (isWebItem(item)) {
    await openWebEntry(item);
    return;
  }
  if (isAppItem(item)) {
    await launchAppEntry(item, false);
    return;
  }
  if (isFileItem(item)) {
    await openFileEntry(item);
    return;
  }
  recordUse(item.key);
  state.detailKey = item.key;
  renderDetailOnly();
  scheduleWindowResize();
}

function summarizeControlResults(results, actionLabel, targetName) {
  if (!Array.isArray(results) || !results.length) {
    return { message: `已完成${actionLabel}「${targetName}」`, error: false };
  }
  const failed = results.filter((r) => !r.ok && !(r.notReady && r.running));
  const pending = results.filter((r) => !r.ok && r.notReady && r.running);
  if (!failed.length && !pending.length) {
    return { message: `已完成${actionLabel}「${targetName}」`, error: false };
  }
  if (failed.length) {
    const reason = failed.map((r) => r.message || '操作未完成').join('；');
    return { message: `${actionLabel}「${targetName}」失败：${reason}`, error: true };
  }
  const detail = pending.map((r) => r.message || '端口尚未就绪').join('；');
  return { message: `「${targetName}」已启动但未确认就绪：${detail}`, error: true };
}

async function controlMiddleware(item, operation) {
  if (state.busyMiddleware.has(item.key)) return;
  state.busyMiddleware.add(item.key);
  renderDetailOnly();
  const label = operation === 'start' ? '启动' : operation === 'stop' ? '停止' : '重启';
  try {
    recordUse(item.key);
    if (operation === 'restart' && !item.isScene) {
      const stopRes = await call('middleware.control', { ids: [item.id], operation: 'stop' });
      const stopSummary = summarizeControlResults(stopRes?.results, '停止', item.title);
      if (stopSummary.error) {
        showToast(stopSummary.message, true);
        await refreshMiddlewareStatus();
        return;
      }
      const startRes = await call('middleware.control', { ids: [item.id], operation: 'start' });
      const startSummary = summarizeControlResults(startRes?.results, '重启', item.title);
      showToast(startSummary.message, startSummary.error);
      await refreshMiddlewareStatus();
      return;
    }
    const action = item.isScene ? 'scene.run' : 'middleware.control';
    const payload = item.isScene ? { id: item.id, operation } : { ids: [item.id], operation };
    const res = await call(action, payload);
    const summary = summarizeControlResults(res?.results, label, item.title);
    showToast(summary.message, summary.error);
    await refreshMiddlewareStatus();
  } catch (err) {
    showToast(err?.message || `${label}未完成`, true);
  } finally {
    state.busyMiddleware.delete(item.key);
    render({ resetScroll: false });
  }
}

function buildFieldCard(label, valueNode, actionButtons = [], extraBadge = null) {
  return h('div', { className: 'field-card' },
    h('div', { className: 'field-label-row' },
      h('span', { className: 'field-label' }, label, extraBadge),
      actionButtons.length ? h('span', { className: 'field-actions' }, actionButtons) : null,
    ),
    valueNode,
  );
}

function makeCopyChip(label, fn) {
  return h('button', { type: 'button', className: 'copy-chip', onClick: (e) => fn(e.currentTarget) }, label);
}

const PREVIEWABLE_FILE_EXTS = new Set([
  'png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp', 'ico', 'svg',
  'md', 'mdx', 'markdown', 'mmd', 'mermaid', 'rst', 'adoc',
  'txt', 'log', 'out', 'diff', 'patch', 'srt', 'vtt',
  'sql', 'json', 'jsonc', 'yaml', 'yml', 'toml', 'xml',
  'ini', 'conf', 'cfg', 'env', 'properties', 'gradle', 'url',
  'csv', 'tsv', 'gitignore', 'editorconfig',
  'go', 'js', 'mjs', 'cjs', 'ts', 'tsx', 'jsx',
  'py', 'java', 'kt', 'kts', 'c', 'cpp', 'cc', 'h', 'hpp',
  'cs', 'rs', 'rb', 'php', 'swift', 'scala', 'lua',
  'vue', 'svelte', 'html', 'htm', 'css', 'scss', 'less',
  'sh', 'bash', 'zsh', 'ps1', 'bat', 'cmd', 'vbs', 'reg',
]);

function canPreviewFile(file) {
  if (!file || file.isDir) return false;
  const ext = fileLowerExt(file.name || file.path);
  if (ext && PREVIEWABLE_FILE_EXTS.has(ext)) return true;
  const base = String(file.name || '').toLowerCase();
  return base === 'readme' || base === 'changelog' || base === 'license' || base === 'notice'
    || base === 'makefile' || base === 'dockerfile' || base.startsWith('.env');
}

function safePreviewImageURL(raw) {
  const s = String(raw || '').trim();
  if (/^data:image\/(?:png|jpeg|gif|webp|bmp|x-icon|svg\+xml);base64,[A-Za-z0-9+/=\s]+$/.test(s)) {
    return s;
  }
  return '';
}

function isLightThemeActive() {
  const t = document.documentElement.dataset.theme || 'dark';
  if (['light', 'sand', 'mint', 'sakura', 'slate', 'lavender'].includes(t)) return true;
  if (t === 'system') return window.matchMedia?.('(prefers-color-scheme: light)')?.matches === true;
  return false;
}

let mermaidLoadPromise = null;
let mermaidThemeApplied = '';
let mermaidRenderSeq = 0;

function ensureMermaidLoaded() {
  if (window.mermaid && typeof window.mermaid.render === 'function') {
    return Promise.resolve(window.mermaid);
  }
  if (mermaidLoadPromise) return mermaidLoadPromise;
  mermaidLoadPromise = new Promise((resolve, reject) => {
    const script = document.createElement('script');
    script.src = './vendor/mermaid.min.js';
    script.async = true;
    script.onload = () => {
      if (window.mermaid && typeof window.mermaid.render === 'function') {
        resolve(window.mermaid);
      } else {
        mermaidLoadPromise = null;
        reject(new Error('Mermaid 引擎初始化失败'));
      }
    };
    script.onerror = () => {
      mermaidLoadPromise = null;
      reject(new Error('Mermaid 离线脚本加载失败'));
    };
    document.head.append(script);
  });
  return mermaidLoadPromise;
}

function parseSafeSVGNode(svgMarkup) {
  const parser = new DOMParser();
  const doc = parser.parseFromString(String(svgMarkup || ''), 'image/svg+xml');
  if (doc.querySelector('parsererror')) return null;
  const svg = doc.documentElement;
  if (!svg || svg.nodeName.toLowerCase() !== 'svg') return null;
  // Defensive sanitization on top of Mermaid's strict mode.
  for (const bad of svg.querySelectorAll('script, iframe, object, embed')) {
    bad.remove();
  }
  for (const el of svg.querySelectorAll('*')) {
    for (const attr of [...el.attributes]) {
      const name = attr.name.toLowerCase();
      const val = String(attr.value || '').trim().toLowerCase();
      if (name.startsWith('on') || val.startsWith('javascript:')) {
        el.removeAttribute(attr.name);
      }
    }
  }
  return document.importNode(svg, true);
}

function openPreviewModal(title, bodyNode, extraBodyClass = '') {
  if (!mermaidModal || !bodyNode) return;
  const closeBtn = h('button', {
    type: 'button',
    className: 'btn-action',
    onClick: () => closeMermaidModal(true),
  }, '关闭 (Esc)');
  mermaidModal.replaceChildren(
    h('div', { className: 'mermaid-modal-head' },
      h('span', { className: 'mermaid-modal-title', title }, title),
      closeBtn,
    ),
    h('div', { className: `mermaid-modal-body${extraBodyClass ? ` ${extraBodyClass}` : ''}` }, bodyNode),
  );
  mermaidModal.hidden = false;
  state.mermaidModalOpen = true;
  if (state.lastH < MAX_EXPANDED_HEIGHT || state.lastW < DETAIL_WIDTH) {
    void applyWindowSize(Math.max(state.lastW, DETAIL_WIDTH), MAX_EXPANDED_HEIGHT);
  }
}

function openMermaidModal(title, svgNode) {
  if (!svgNode) return;
  const cloned = svgNode.cloneNode(true);
  openPreviewModal(`Mermaid 图预览 · ${title}`, cloned);
}

function closeMermaidModal(refocusInput = false) {
  if (!mermaidModal) return;
  if (!state.mermaidModalOpen && mermaidModal.hidden) return;
  state.mermaidModalOpen = false;
  mermaidModal.hidden = true;
  mermaidModal.replaceChildren();
  if (!dropdown.hidden) scheduleWindowResize(true);
  if (refocusInput) input.focus();
}

function buildKVRow(label, valueNode, actionButtons = [], extraTag = null) {
  return h('div', { className: 'kv-row' },
    h('div', { className: 'kv-row-head' },
      h('span', { className: 'kv-row-label' }, label, extraTag),
      actionButtons.length ? h('span', { className: 'field-actions' }, actionButtons) : null,
    ),
    valueNode,
  );
}

function buildKVCard(rows) {
  return h('div', { className: 'kv-card' }, rows.filter(Boolean));
}

function readThemePaletteForMermaid() {
  const cs = getComputedStyle(document.documentElement);
  const pick = (v, fb) => (cs.getPropertyValue(v) || '').trim() || fb;
  const light = isLightThemeActive();
  const themeName = document.documentElement.dataset.theme || 'dark';
  const accent = pick('--accent', light ? '#1562a6' : '#82c6ff');
  const text = pick('--text', light ? '#152536' : '#f0f6fd');
  const muted = pick('--muted', light ? '#4b6178' : '#b0c4da');
  const ready = pick('--ready', light ? '#0b7a75' : '#72e8df');
  const barRGB = pick('--bar-rgb', light ? '250, 252, 255' : '18, 26, 38');
  const [r, g, b] = barRGB.split(',').map((n) => Math.max(0, Math.min(255, Number(n.trim()) || 0)));
  const hex = (x) => Math.round(Math.max(0, Math.min(255, x))).toString(16).padStart(2, '0');
  const mix = (tr, tg, tb, t) => `#${hex(r + (tr - r) * t)}${hex(g + (tg - g) * t)}${hex(b + (tb - b) * t)}`;
  const bg = `#${hex(r)}${hex(g)}${hex(b)}`;
  const nodeFill = light ? mix(255, 255, 255, 0.55) : mix(255, 255, 255, 0.09);
  const secFill = light ? mix(0, 0, 0, 0.03) : mix(255, 255, 255, 0.055);
  const clusterFill = light ? mix(0, 0, 0, 0.025) : mix(255, 255, 255, 0.04);
  const edgeBg = light ? mix(255, 255, 255, 0.88) : mix(255, 255, 255, 0.06);
  return {
    themeKey: `${themeName}|${light ? 'L' : 'D'}`,
    themeVariables: {
      fontFamily: '"Segoe UI Variable Text", "Microsoft YaHei UI", sans-serif',
      fontSize: '13px',
      background: bg,
      primaryColor: nodeFill,
      primaryTextColor: text,
      primaryBorderColor: accent,
      secondaryColor: secFill,
      secondaryTextColor: text,
      secondaryBorderColor: ready,
      tertiaryColor: clusterFill,
      tertiaryTextColor: text,
      tertiaryBorderColor: muted,
      lineColor: muted,
      textColor: text,
      mainBkg: nodeFill,
      nodeBorder: accent,
      clusterBkg: clusterFill,
      clusterBorder: muted,
      edgeLabelBackground: edgeBg,
      actorBkg: nodeFill,
      actorBorder: accent,
      actorTextColor: text,
      actorLineColor: muted,
      signalColor: muted,
      signalTextColor: text,
      labelBoxBkgColor: edgeBg,
      labelBoxBorderColor: accent,
      labelTextColor: text,
      noteBkgColor: secFill,
      noteBorderColor: accent,
      noteTextColor: text,
      sequenceNumberColor: bg,
    },
  };
}

async function ensureMermaidReady() {
  const mermaid = await ensureMermaidLoaded();
  const { themeKey, themeVariables } = readThemePaletteForMermaid();
  if (mermaidThemeApplied !== themeKey) {
    mermaid.initialize({
      startOnLoad: false,
      securityLevel: 'strict',
      theme: 'base',
      themeVariables,
      fontFamily: '"Segoe UI Variable Text", "Microsoft YaHei UI", sans-serif',
      flowchart: { useMaxWidth: true, htmlLabels: false, padding: 16, wrappingWidth: 280, nodeSpacing: 34, rankSpacing: 42 },
      sequence: { useMaxWidth: true, bottomMarginAdj: 12, messageMargin: 32 },
    });
    mermaidThemeApplied = themeKey;
  }
  return mermaid;
}

async function renderSingleMermaidInto(holder, code, title, previewSeq) {
  if (!holder) return;
  if (!code) {
    holder.replaceChildren(h('div', { className: 'detail-preview-note' }, '（空 Mermaid 图）'));
    return;
  }
  try {
    const mermaid = await ensureMermaidReady();
    if (previewSeq !== state.filePreviewSeq || !holder.isConnected) return;
    const renderId = `envdock-mmd-${++mermaidRenderSeq}`;
    const res = await mermaid.render(renderId, code);
    if (previewSeq !== state.filePreviewSeq || !holder.isConnected) return;
    const svgNode = parseSafeSVGNode(res?.svg);
    if (!svgNode) throw new Error('无效 SVG');
    const stage = h('div', {
      className: 'mermaid-stage',
      title: '点击放大查看 Mermaid 图',
      onClick: (e) => {
        e.stopPropagation();
        openMermaidModal(title, svgNode);
      },
    }, svgNode);
    holder.replaceChildren(stage);
    scheduleWindowResize();
  } catch {
    if (previewSeq === state.filePreviewSeq && holder.isConnected) {
      holder.replaceChildren(
        h('pre', { className: 'detail-preview-code' }, code),
        h('div', { className: 'detail-preview-note' }, 'Mermaid 语法暂无法渲染，已展示源码'),
      );
    }
  }
}

async function renderMermaidDiagrams(container, blocks, fileName, previewSeq) {
  if (!container) return;
  const list = h('div', { className: 'mermaid-preview-list' });
  container.replaceChildren(list);
  for (let i = 0; i < blocks.length; i++) {
    const holder = h('div', { className: 'md-mermaid-slot' }, h('div', { className: 'detail-preview-note' }, '正在渲染 Mermaid 图…'));
    list.append(holder);
    const label = blocks.length > 1 ? `${fileName} (#${i + 1})` : fileName;
    await renderSingleMermaidInto(holder, blocks[i], label, previewSeq);
    if (previewSeq !== state.filePreviewSeq || !container.isConnected) return;
  }
}

function buildRenderedMarkdownNode(mdText, fileName, previewSeq) {
  let mermaidIndex = 0;
  const pendingMermaids = [];
  const docNode = renderMarkdownDOM(mdText, {
    onMermaidBlock: (code, holder) => {
      const idx = ++mermaidIndex;
      const title = idx > 1 ? `${fileName} (#${idx})` : fileName;
      pendingMermaids.push({ holder, code, title });
    },
    onOpenURL: (url) => {
      void call('quick.openURL', { url }).then(() => requestHide()).catch((err) => showToast(err?.message || '打开链接失败', true));
    },
  });
  const startMermaids = () => {
    if (!pendingMermaids.length) return;
    void (async () => {
      for (const task of pendingMermaids) {
        if (previewSeq !== state.filePreviewSeq) return;
        await renderSingleMermaidInto(task.holder, task.code, task.title, previewSeq);
      }
    })();
  };
  return { docNode, startMermaids };
}

function populatePreviewCard(slot, res, fileName, previewSeq) {
  if (!slot || !slot.isConnected) return;
  if (!res || res.kind === 'none') {
    slot.hidden = true;
    slot.replaceChildren();
    return;
  }
  slot.hidden = false;
  if (res.kind === 'tooLarge') {
    slot.replaceChildren(buildFieldCard('内容预览', h('div', { className: 'field-value note-text' }, res.message || '文件较大，请直接打开查看')));
    scheduleWindowResize();
    return;
  }
  if (res.kind === 'image') {
    const src = safePreviewImageURL(res.dataURL);
    if (!src) {
      slot.hidden = true;
      return;
    }
    const metaTag = h('span', { className: 'meta-tag' }, res.size ? formatFileSize(res.size) : '');
    const img = h('img', {
      className: 'detail-preview-img',
      src,
      alt: fileName,
      decoding: 'async',
      onLoad: (e) => {
        const el = e.currentTarget;
        if (el.naturalWidth && el.naturalHeight) {
          const parts = [`${el.naturalWidth} × ${el.naturalHeight}`];
          if (res.size) parts.push(formatFileSize(res.size));
          metaTag.textContent = parts.join(' · ');
        }
      },
      onError: () => { slot.hidden = true; },
    });
    const openZoom = () => openPreviewModal(`图片预览 · ${fileName}`, h('img', { className: 'preview-modal-img', src, alt: fileName }));
    const box = h('div', {
      className: 'detail-preview-img-box is-zoomable',
      title: '点击放大查看图片',
      onClick: openZoom,
    }, img);
    const zoomBtn = makeCopyChip('放大', openZoom);
    slot.replaceChildren(buildFieldCard('图片预览', box, [zoomBtn], metaTag));
    scheduleWindowResize();
    return;
  }

  if (res.kind === 'markdown') {
    const mdText = String(res.text || '');
    const bodyHolder = h('div', { className: 'md-preview-scroll' });
    const renderRendered = () => {
      const { docNode, startMermaids } = buildRenderedMarkdownNode(mdText, fileName, previewSeq);
      const nodes = [docNode];
      if (res.truncated) {
        nodes.push(h('div', { className: 'detail-preview-note' }, '文档较长，已展示前段渲染预览'));
      }
      bodyHolder.replaceChildren(...nodes);
      startMermaids();
    };
    let showingSource = false;
    const toggleBtn = makeCopyChip('源码', () => {
      showingSource = !showingSource;
      toggleBtn.textContent = showingSource ? '渲染' : '源码';
      if (showingSource) {
        const nodes = [h('pre', { className: 'detail-preview-code md-source-pre' }, mdText || '（空文件）')];
        if (res.truncated) {
          nodes.push(h('div', { className: 'detail-preview-note' }, '文档较长，仅展示前段内容'));
        }
        bodyHolder.replaceChildren(...nodes);
      } else {
        renderRendered();
      }
    });
    const expandBtn = makeCopyChip('放大', () => {
      const { docNode: modalDoc, startMermaids } = buildRenderedMarkdownNode(mdText, fileName, previewSeq);
      openPreviewModal(`Markdown 预览 · ${fileName}`, modalDoc, 'is-doc');
      startMermaids();
    });
    slot.replaceChildren(buildFieldCard('Markdown 预览', bodyHolder, [expandBtn, toggleBtn]));
    renderRendered();
    scheduleWindowResize();
    return;
  }

  const blocks = Array.isArray(res.mermaidBlocks) ? res.mermaidBlocks.filter(Boolean) : [];
  if (res.kind === 'mermaid' && blocks.length > 0) {
    const mmdHolder = h('div', { className: 'detail-preview-note' }, '正在渲染 Mermaid 图…');
    let showingSource = false;
    const toggleBtn = makeCopyChip('源码', () => {
      showingSource = !showingSource;
      toggleBtn.textContent = showingSource ? '图表' : '源码';
      if (showingSource) {
        mmdHolder.replaceChildren(h('pre', { className: 'detail-preview-code' }, blocks.join('\n\n---\n\n')));
      } else {
        mmdHolder.replaceChildren(h('div', { className: 'detail-preview-note' }, '正在渲染 Mermaid 图…'));
        void renderMermaidDiagrams(mmdHolder, blocks, fileName, previewSeq);
      }
    });
    const zoomBtn = makeCopyChip('放大', () => {
      const svg = mmdHolder.querySelector('.mermaid-stage svg');
      if (svg) openMermaidModal(fileName, svg);
    });
    slot.replaceChildren(buildFieldCard('Mermaid 预览', mmdHolder, [zoomBtn, toggleBtn]));
    void renderMermaidDiagrams(mmdHolder, blocks, fileName, previewSeq);
    scheduleWindowResize();
    return;
  }

  if (res.kind === 'text') {
    const copyBtn = makeCopyChip('复制', (btn) => { void copyPlain(res.text || '', '预览内容', btn); });
    const body = h('div', { className: 'detail-preview-wrap' },
      h('pre', { className: 'detail-preview-code' }, res.text || '（空文件）'),
      res.truncated ? h('div', { className: 'detail-preview-note' }, `仅展示前 ${res.lines || 36} 行预览`) : null,
    );
    slot.replaceChildren(buildFieldCard('内容预览', body, res.text ? [copyBtn] : []));
    scheduleWindowResize();
    return;
  }

  slot.hidden = true;
  slot.replaceChildren();
}

function renderDetail(item) {
  if (!item) {
    detailPane.hidden = true;
    detailPane.dataset.renderedKey = '';
    detailPane.scrollTop = 0;
    card.classList.remove('with-detail');
    detailPaneInner.replaceChildren();
    return;
  }
  const switchingItem = detailPane.dataset.renderedKey !== item.key;
  detailPane.dataset.renderedKey = item.key;
  detailPane.hidden = false;
  card.classList.add('with-detail');
  if (switchingItem) {
    detailPane.scrollTop = 0;
  }

  const closeBtn = h('button', {
    type: 'button',
    className: 'detail-close',
    title: '收起详情 (Esc)',
    'aria-label': '收起详情',
    onClick: () => {
      state.detailKey = null;
      renderDetail(null);
      scheduleWindowResize(true);
      input.focus();
    },
  }, '✕');

  const detailIcon = makeItemIconNode(item);
  if (canLoadFavicon(item)) {
    const { host } = siteHostInfo(itemWebURL(item));
    detailIcon.dataset.fallbackGlyph = siteAvatarSpec(item.title, host).glyph;
  }
  const prevScrollEl = detailPaneInner.querySelector('.detail-scroll-body');
  const prevScrollTop = switchingItem ? 0 : (prevScrollEl ? prevScrollEl.scrollTop : 0);

  const head = h('div', { className: 'detail-head' },
    h('div', { className: 'detail-title-with-icon' },
      detailIcon,
      h('div', { className: 'detail-head-text' },
        h('div', { className: 'detail-title', title: item.title }, item.title),
        h('div', { className: 'detail-meta' }, makeBadges(item)),
      ),
    ),
    closeBtn,
  );

  const fields = [];
  const footers = [];
  const copyChip = makeCopyChip;

  if (item.category === 'config') {
    const cfg = item.data;
    const revealed = state.revealedConfigs.get(cfg.id);
    const kvRows = [];

    kvRows.push(buildKVRow('连接地址', h('div', { className: 'field-value' }, cfg.address || '未填写'), [
      copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(cfg.address, '地址', btn); }),
    ]));

    if (cfg.username) {
      kvRows.push(buildKVRow('用户名', h('div', { className: 'field-value' }, cfg.username), [
        copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(cfg.username, '用户名', btn); }),
      ]));
    }

    if (cfg.hasSecret) {
      const pwKey = `${cfg.id}:pw`;
      const shown = state.revealedKeys.has(pwKey);
      const pwText = shown ? (revealed?.password || '（未设置密码）') : '••••••••••••';
      kvRows.push(buildKVRow(
        '密码',
        h('div', { className: 'field-value' }, pwText),
        [
          copyChip(shown ? '隐藏' : '显示', () => { void revealConfigSecret(cfg.id, pwKey); }),
          copyChip('复制', (btn) => { recordUse(item.key); void copySecret(cfg.id, '', '密码', btn); }),
        ],
        h('span', { className: 'meta-tag warn' }, 'DPAPI 加密'),
      ));
    }

    for (const f of cfg.fields || []) {
      const fKey = `${cfg.id}:f:${f.name}`;
      const shown = !f.secret || state.revealedKeys.has(fKey);
      const revealedField = revealed?.fields?.find((rf) => rf.name === f.name);
      const valText = f.secret ? (shown ? (revealedField?.value || '（空）') : '••••••••••••') : (f.value || '（空）');
      const btns = [];
      if (f.secret) {
        btns.push(copyChip(shown ? '隐藏' : '显示', () => { void revealConfigSecret(cfg.id, fKey); }));
        btns.push(copyChip('复制', (btn) => { recordUse(item.key); void copySecret(cfg.id, f.name, f.name, btn); }));
      } else {
        btns.push(copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(f.value, f.name, btn); }));
      }
      kvRows.push(buildKVRow(
        f.name,
        h('div', { className: 'field-value' }, valText),
        btns,
        f.secret ? h('span', { className: 'meta-tag warn' }, '敏感') : null,
      ));
    }

    fields.push(buildKVCard(kvRows));

    if (cfg.note) {
      fields.push(buildFieldCard('备注', h('div', { className: 'field-value note-text' }, cfg.note)));
    }

    if (isWebItem(item)) {
      footers.push(h('button', { type: 'button', className: 'btn-action primary', onClick: () => { void openWebEntry(item); } }, '打开网页 ↗'));
    }
    footers.push(h('button', {
      type: 'button',
      className: 'btn-action',
      onClick: async (e) => {
        const btn = e.currentTarget;
        try {
          recordUse(item.key);
          await call('config.copy', { id: cfg.id });
          flashCopied(btn);
          showToast('已复制无秘密 AI 引用');
        } catch (err) {
          showToast(err?.message || '复制引用失败', true);
        }
      },
    }, '复制 AI 引用'));
    footers.push(h('button', { type: 'button', className: 'btn-action', onClick: () => openMainFor(item) }, '主窗口查看'));
  }

  if (item.category === 'middleware') {
    const busy = state.busyMiddleware.has(item.key);
    if (item.isScene) {
      const members = item.data.members || [];
      fields.push(buildFieldCard(
        `包含实例（${members.length} 个）`,
        h('div', { className: 'path-lines' }, members.length ? members.map((m) => h('div', { className: 'path-line' }, m)) : h('div', { className: 'path-line' }, '暂无实例')),
      ));
      footers.push(h('button', { type: 'button', className: 'btn-action ready', disabled: busy, onClick: () => { void controlMiddleware(item, 'start'); } }, busy ? '执行中…' : '启动场景'));
      footers.push(h('button', { type: 'button', className: 'btn-action danger', disabled: busy, onClick: () => { void controlMiddleware(item, 'stop'); } }, '停止场景'));
      footers.push(h('button', { type: 'button', className: 'btn-action', onClick: () => openMainFor(item) }, '主窗口管理'));
    } else {
      const mw = item.data;
      const running = mw.status === 'running';
      fields.push(buildFieldCard(
        '类型与版本',
        h('div', { className: 'field-value note-text' }, [mw.kind, mw.version, mw.mode === 'service' ? (state.platform === 'darwin' ? 'Homebrew 服务' : 'Windows 服务') : '本地进程'].filter(Boolean).join(' · ')),
      ));
      if (Array.isArray(mw.ports) && mw.ports.length) {
        const portText = mw.ports.map((p) => `127.0.0.1:${p}`).join('   ');
        fields.push(buildFieldCard('监听端口', h('div', { className: 'field-value' }, portText), [
          copyChip('复制', (btn) => { void copyPlain(mw.ports.join(', '), '端口', btn); }),
        ]));
      }
      const sourceText = mw.service || mw.executable;
      if (sourceText) {
        fields.push(buildFieldCard(mw.mode === 'service' ? '服务名' : '程序路径', h('div', { className: 'field-value' }, sourceText), [
          copyChip('复制', (btn) => { void copyPlain(sourceText, '路径', btn); }),
        ]));
      }
      if (mw.detail) {
        fields.push(buildFieldCard('状态说明', h('div', { className: 'field-value note-text' }, mw.detail)));
      }
      if (running) {
        footers.push(h('button', { type: 'button', className: 'btn-action danger', disabled: busy, onClick: () => { void controlMiddleware(item, 'stop'); } }, busy ? '处理中…' : '停止'));
        footers.push(h('button', { type: 'button', className: 'btn-action', disabled: busy, onClick: () => { void controlMiddleware(item, 'restart'); } }, busy ? '处理中…' : '重启'));
      } else {
        footers.push(h('button', { type: 'button', className: 'btn-action ready', disabled: busy, onClick: () => { void controlMiddleware(item, 'start'); } }, busy ? '启动中…' : '启动'));
      }
      footers.push(h('button', { type: 'button', className: 'btn-action', onClick: () => openMainFor(item) }, '主窗口定位'));
    }
  }

  if (item.category === 'env') {
    const env = item.data;
    const envKey = `env:${env.scope}:${env.name}`;
    const shown = !env.protected || state.revealedKeys.has(envKey);
    const sep = state.platform === 'darwin' ? ':' : ';';
    const parts = shown && env.value.includes(sep) ? env.value.split(sep).filter(Boolean) : null;
    fields.push(buildFieldCard('变量名', h('div', { className: 'field-value' }, env.name), [
      copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(env.name, '变量名', btn); }),
    ]));
    const valActions = [];
    if (env.protected) {
      valActions.push(copyChip(shown ? '隐藏' : '显示', () => {
        if (state.revealedKeys.has(envKey)) state.revealedKeys.delete(envKey);
        else state.revealedKeys.add(envKey);
        renderDetailOnly();
      }));
    }
    valActions.push(copyChip('复制值', (btn) => { recordUse(item.key); void copyPlain(env.value, '变量值', btn); }));
    fields.push(buildFieldCard(
      parts ? `变量值（已按${sep === ':' ? '冒号' : '分号'}拆分为 ${parts.length} 项）` : '变量值',
      !shown
        ? h('div', { className: 'field-value' }, '••••••••••••')
        : parts
          ? h('div', { className: 'path-lines' }, parts.map((p) => h('div', { className: 'path-line' }, p)))
          : h('div', { className: 'field-value' }, env.value || '（空值）'),
      valActions,
      env.protected ? h('span', { className: 'pill' }, '已保护') : null,
    ));
    footers.push(h('button', { type: 'button', className: 'btn-action primary', onClick: (e) => { recordUse(item.key); void copyPlain(env.value, '变量值', e.currentTarget); } }, '复制值'));
    footers.push(h('button', { type: 'button', className: 'btn-action', onClick: (e) => { recordUse(item.key); void copyPlain(`${env.name}=${env.value}`, 'KEY=VALUE', e.currentTarget); } }, '复制 KEY=VALUE'));
    footers.push(h('button', { type: 'button', className: 'btn-action', onClick: () => openMainFor(item) }, '主窗口编辑'));
  }

  if (item.category === 'app') {
    const isMac = state.platform === 'darwin';
    const app = item.data;
    const typeLabel = isMac
      ? (isSystemApp(app) ? 'macOS 系统组件 / 设置' : 'macOS 应用程序')
      : (isSystemApp(app) ? 'Windows 系统组件 / 设置' : (app.kind === 'store' ? 'Windows 商店 / 内置应用' : 'Windows 桌面应用'));
    fields.push(buildFieldCard(
      '类型',
      h('div', { className: 'field-value note-text' }, typeLabel),
    ));
    if (app.description) {
      fields.push(buildFieldCard('说明', h('div', { className: 'field-value note-text' }, app.description)));
    }
    if (app.targetPath) {
      fields.push(buildFieldCard('程序路径', h('div', { className: 'field-value' }, app.targetPath), [
        copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(app.targetPath, '路径', btn); }),
      ]));
    } else if (isReadableSystemURI(app.launch)) {
      fields.push(buildFieldCard('系统入口', h('div', { className: 'field-value' }, app.launch), [
        copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(app.launch, '入口', btn); }),
      ]));
    }
    if (app.args) {
      fields.push(buildFieldCard('启动参数', h('div', { className: 'field-value' }, app.args), [
        copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(app.args, '参数', btn); }),
      ]));
    }
    if (app.sourcePath && app.sourcePath !== app.targetPath) {
      fields.push(buildFieldCard('快捷方式', h('div', { className: 'field-value' }, app.sourcePath), [
        copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(app.sourcePath, '快捷方式路径', btn); }),
      ]));
    }
    footers.push(h('button', { type: 'button', className: 'btn-action primary', onClick: () => { void launchAppEntry(item, false); } }, isSystemApp(app) ? '打开' : '启动应用'));
    if (!isMac && canRunAppAsAdmin(app)) {
      footers.push(h('button', { type: 'button', className: 'btn-action', onClick: () => { void launchAppEntry(item, true); } }, '管理员运行'));
    }
    if (app.targetPath || app.sourcePath) {
      footers.push(h('button', { type: 'button', className: 'btn-action', onClick: () => { void revealLocalPath(app.targetPath || app.sourcePath); } }, isMac ? '在访达中显示' : '打开所在位置'));
    }
  }

  if (item.category === 'file') {
    const f = item.data;
    if (canPreviewFile(f)) {
      const previewSlot = h('div', { className: 'detail-preview-slot' });
      const seq = ++state.filePreviewSeq;
      const cacheKey = `${String(f.path).toLowerCase()}|${f.modifiedAt || 0}|${f.size || 0}`;
      const cached = state.filePreviewCache.get(cacheKey);
      if (cached) {
        populatePreviewCard(previewSlot, cached, f.name || f.path, seq);
      } else {
        previewSlot.replaceChildren(buildFieldCard('内容预览', h('div', { className: 'field-value note-text' }, '加载预览中…')));
        void call('quick.filePreview', { path: f.path })
          .then((res) => {
            setBoundedMap(state.filePreviewCache, cacheKey, res || { kind: 'none' }, 20);
            if (seq !== state.filePreviewSeq) return;
            populatePreviewCard(previewSlot, res, f.name || f.path, seq);
          })
          .catch(() => {
            if (seq === state.filePreviewSeq) {
              previewSlot.hidden = true;
              previewSlot.replaceChildren();
            }
          });
      }
      fields.push(previewSlot);
    }
    const fileMetaRows = [
      buildKVRow('完整路径', h('div', { className: 'field-value' }, f.path), [
        copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(f.path, '路径', btn); }),
      ]),
    ];
    if (f.dir) {
      fileMetaRows.push(buildKVRow('所在目录', h('div', { className: 'field-value' }, f.dir), [
        copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(f.dir, '目录', btn); }),
      ]));
    }
    const metaParts = [];
    if (!f.isDir && f.size >= 0) metaParts.push(`大小 ${formatFileSize(f.size)}`);
    const timeStr = formatFileTime(f.modifiedAt);
    if (timeStr) metaParts.push(`修改于 ${timeStr}`);
    if (metaParts.length) {
      fileMetaRows.push(buildKVRow('文件信息', h('div', { className: 'field-value note-text' }, metaParts.join(' · '))));
    }
    fields.push(buildKVCard(fileMetaRows));
    footers.push(h('button', { type: 'button', className: 'btn-action primary', onClick: () => { void openFileEntry(item); } }, f.isDir ? '打开文件夹' : '打开文件'));
    footers.push(h('button', { type: 'button', className: 'btn-action', onClick: (e) => { void copyFileHandle(item, e.currentTarget); } }, '复制文件'));
    footers.push(h('button', { type: 'button', className: 'btn-action', onClick: () => { void revealLocalPath(f.path); } }, '打开所在位置'));
    footers.push(h('button', { type: 'button', className: 'btn-action', onClick: (e) => { recordUse(item.key); void copyPlain(f.path, '路径', e.currentTarget); } }, '复制路径'));
  }

  if (item.category === 'favorite') {
    const fav = item.data;
    fields.push(buildFieldCard('网页地址', h('div', { className: 'field-value' }, fav.url), [
      copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(fav.url, '链接', btn); }),
    ]));
    if (fav.group || (fav.tags && fav.tags.length) || fav.description) {
      const descBox = h('div', {},
        fav.description ? h('div', { className: 'field-value note-text' }, fav.description) : null,
        (fav.group || (fav.tags && fav.tags.length))
          ? h('div', { className: 'detail-meta' },
              fav.group ? h('span', { className: 'pill' }, `分组：${fav.group}`) : null,
              ...(fav.tags || []).map((t) => h('span', { className: 'pill' }, `#${t}`)),
            )
          : null,
      );
      fields.push(buildFieldCard('分组、标签与说明', descBox));
    }
    footers.push(h('button', { type: 'button', className: 'btn-action primary', onClick: () => { void openWebEntry(item); } }, '打开网页 ↗'));
    footers.push(h('button', { type: 'button', className: 'btn-action', onClick: (e) => { recordUse(item.key); void copyPlain(fav.url, '链接', e.currentTarget); } }, '复制链接'));
    footers.push(h('button', { type: 'button', className: 'btn-action', onClick: () => openMainFor(item) }, '主窗口编辑'));
  }

  const scrollBody = h('div', { className: 'detail-scroll-body' },
    h('div', { className: 'field-list' }, fields),
  );
  detailPaneInner.replaceChildren(
    head,
    scrollBody,
    h('div', { className: 'detail-footer-actions' }, footers),
  );
  scrollBody.scrollTop = prevScrollTop;
}

function renderDetailOnly() {
  if (!state.detailKey) {
    renderDetail(null);
    return;
  }
  const found = state.visibleEntries.find((r) => r.item.key === state.detailKey)?.item
    || state.items.find((i) => i.key === state.detailKey)
    || null;
  if (!found || found.category === 'direct') {
    state.detailKey = null;
    renderDetail(null);
    return;
  }
  renderDetail(found);
}

function updateSelectedRowInPlace() {
  const curItem = state.visibleEntries[state.selectedIndex]?.item;
  if (state.detailKey) {
    clearTimeout(state.detailRenderTimer);
    state.detailRenderTimer = null;
    if (curItem && curItem.category !== 'direct') {
      state.detailKey = curItem.key;
      const isUncachedFile = curItem.category === 'file' && !curItem.data?.isDir && !state.filePreviewCache.has(curItem.data?.path);
      if (isUncachedFile) {
        // Debounce heavy uncached file-preview IPC & Markdown rendering while holding Arrow keys.
        const targetKey = curItem.key;
        state.detailRenderTimer = setTimeout(() => {
          state.detailRenderTimer = null;
          if (state.detailKey === targetKey) {
            renderDetail(curItem);
            scheduleWindowResize();
          }
        }, 65);
      } else {
        renderDetail(curItem);
        scheduleWindowResize();
      }
    } else {
      state.detailKey = null;
      renderDetail(null);
      scheduleWindowResize();
    }
  }
  const prevRow = state.selectedRowEl;
  const nextRow = resultListInner.children[state.selectedIndex] || null;
  if (prevRow && prevRow !== nextRow) {
    prevRow.classList.remove('selected');
    prevRow.setAttribute('aria-selected', String(prevRow.classList.contains('multi-selected')));
  }
  if (state.activePeekBtnEl) {
    state.activePeekBtnEl.classList.remove('active');
    state.activePeekBtnEl = null;
  }
  if (nextRow && nextRow.classList.contains('result-item')) {
    nextRow.classList.add('selected');
    nextRow.setAttribute('aria-selected', 'true');
    state.selectedRowEl = nextRow;
    if (state.detailKey && curItem && state.detailKey === curItem.key) {
      const peek = nextRow.querySelector('.row-icon-btn[aria-label="展开详情与预览"]');
      if (peek) {
        peek.classList.add('active');
        state.activePeekBtnEl = peek;
      }
    }
    nextRow.scrollIntoView({ block: 'nearest' });
  } else {
    state.selectedRowEl = null;
  }
  if (!state.actionTarget && state.mode === 'launcher') {
    renderFooterKeys(state.visibleEntries.length > 0, true, curItem);
  }
}

function measureChromeHeight() {
  const searchH = searchBar?.offsetHeight || 66;
  const modeH = modeStrip && !modeStrip.hidden ? (modeStrip.offsetHeight || 38) : 0;
  const filterH = filterStrip && !filterStrip.hidden ? (filterStrip.offsetHeight || 46) : 0;
  const footerH = footerBar?.offsetHeight || 42;
  return searchH + modeH + filterH + footerH + 4;
}

function currentMaxExpandedHeight() {
  return Math.max(220, Math.min(MAX_EXPANDED_HEIGHT, Number(state.maxExpandedHeight) || MAX_EXPANDED_HEIGHT));
}

function estimateExpandedHeight(rowCount, withDetail) {
  const capH = currentMaxExpandedHeight();
  const chromeH = measureChromeHeight();
  const maxBodyH = Math.max(120, capH - chromeH);
  const listH = rowCount === 0
    ? 128
    : Math.min(maxBodyH, Math.max(96, rowCount * 62 + 20));
  const detailH = withDetail ? Math.min(maxBodyH, 420) : 0;
  const bodyH = Math.max(listH, detailH);
  return Math.min(capH, Math.max(210, chromeH + bodyH));
}

function flushPendingResize() {
  if (state.resizePromise || !state.pendingResize) {
    return state.resizePromise || Promise.resolve();
  }
  const { w, h, gen } = state.pendingResize;
  state.pendingResize = null;
  const seq = ++state.resizeSeq;
  state.lastW = w;
  state.lastH = h;
  const p = call('quick.resize', { width: w, height: h, seq, gen })
    .then((res) => {
      if (res && res.applied === false && !state.pendingResize && state.resizeSeq === seq) {
        state.lastW = 0;
        state.lastH = 0;
      }
    })
    .catch(() => {
      if (!state.pendingResize && state.resizeSeq === seq) {
        state.lastW = 0;
        state.lastH = 0;
      }
    })
    .finally(() => {
      if (state.resizePromise === p) {
        state.resizePromise = null;
      }
      if (state.pendingResize) {
        void flushPendingResize();
      }
    });
  state.resizePromise = p;
  return p;
}

function applyWindowSize(targetW, targetH) {
  const effectiveW = state.pendingResize ? state.pendingResize.w : state.lastW;
  const effectiveH = state.pendingResize ? state.pendingResize.h : state.lastH;
  if (targetW === effectiveW && Math.abs(targetH - effectiveH) <= 4) {
    return state.resizePromise || Promise.resolve();
  }
  state.pendingResize = { w: targetW, h: targetH, gen: state.sessionGen };
  return flushPendingResize();
}

function scheduleWindowResize(immediate = false) {
  clearTimeout(state.resizeTimer);
  if (state.mode === 'dialog-dock') return;
  const baseW = currentBaseWidth();
  const capH = currentMaxExpandedHeight();
  // 首次由单行展开期间，不让中间状态把窗口缩回 68px；改为按当前详情宽度更新展开目标高度。
  if (dropdown.hidden && shouldShowDropdown()) {
    const withDetail = !detailPane.hidden;
    const targetW = withDetail ? DETAIL_WIDTH : baseW;
    const count = state.actionTarget ? state.actionEntries.length : state.visibleEntries.length;
    const targetH = estimateExpandedHeight(count, withDetail);
    void applyWindowSize(targetW, targetH);
    return;
  }

  const computeTarget = () => {
    const expanded = !dropdown.hidden;
    const withDetail = !detailPane.hidden;
    const targetW = withDetail ? DETAIL_WIDTH : baseW;
    let targetH = COMPACT_HEIGHT;
    if (expanded) {
      // 使用不随外层 flex/grid 拉伸的内层容器测量真实内容高度，保证列表变短时窗口平滑回缩
      const chromeH = measureChromeHeight();
      const maxBodyH = Math.max(120, capH - chromeH);
      const listH = Math.min(maxBodyH, Math.max(96, resultListInner.offsetHeight));
      const detailScroll = detailPaneInner.querySelector('.detail-scroll-body');
      const detailHead = detailPaneInner.querySelector('.detail-head');
      const detailFoot = detailPaneInner.querySelector('.detail-footer-actions');
      const detailNaturalH = withDetail
        ? (detailHead?.offsetHeight || 68) + (detailScroll?.scrollHeight || 220) + (detailFoot?.offsetHeight || 54)
        : 0;
      const detailH = withDetail ? Math.min(maxBodyH, Math.max(320, detailNaturalH)) : 0;
      const bodyH = Math.max(listH, detailH);
      targetH = Math.min(capH, Math.max(210, chromeH + bodyH));
      if (state.ctxMenuOpen && state.ctxMenuMinHeight > targetH) {
        targetH = Math.min(capH, state.ctxMenuMinHeight);
      }
    }
    return { targetW, targetH, expanded };
  };

  const { targetW, targetH, expanded } = computeTarget();
  const isShrinkingWhileExpanded = expanded && state.lastH > COMPACT_HEIGHT && targetH < state.lastH && targetW === state.lastW;
  const delay = immediate ? 0 : (isShrinkingWhileExpanded ? SHRINK_DEBOUNCE_MS : 0);

  if (delay === 0) {
    // Reuse already-measured targetW/targetH directly (avoids a second forced synchronous layout).
    void applyWindowSize(targetW, targetH);
  } else {
    state.resizeTimer = setTimeout(() => {
      const next = computeTarget();
      void applyWindowSize(next.targetW, next.targetH);
    }, delay);
  }
}

const compactBtnSVGCache = new Map();
function makeCompactBtnSVG(kind) {
  const cached = compactBtnSVGCache.get(kind);
  if (cached) return cached.cloneNode(true);
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('width', '14');
  svg.setAttribute('height', '14');
  svg.setAttribute('viewBox', '0 0 16 16');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('aria-hidden', 'true');
  const p = document.createElementNS(ns, 'path');
  p.setAttribute('stroke', 'currentColor');
  p.setAttribute('stroke-width', '1.5');
  p.setAttribute('stroke-linecap', 'round');
  p.setAttribute('stroke-linejoin', 'round');
  if (kind === 'detail') {
    p.setAttribute('d', 'M2.4 3.5a1.1 1.1 0 0 1 1.1-1.1h9a1.1 1.1 0 0 1 1.1 1.1v9a1.1 1.1 0 0 1-1.1 1.1h-9a1.1 1.1 0 0 1-1.1-1.1v-9zM9.6 2.4v11.2');
  } else {
    p.setAttribute('d', 'M6 3.5L10.5 8 6 12.5');
  }
  svg.append(p);
  compactBtnSVGCache.set(kind, svg);
  return svg.cloneNode(true);
}

function buildResultRow(entry, idx) {
  const { item, titleRanges, subRanges } = entry;
  const selected = idx === state.selectedIndex;
  const directAction = hasDirectPrimaryAction(item);
  const titleEl = h('span', { className: 'item-title', title: item.title });
  titleEl.append(renderHighlighted(item.title, titleRanges));
  const subEl = h('div', { className: 'item-sub', title: item.fullSubtitle || item.subtitle });
  subEl.append(renderHighlighted(item.subtitle, subRanges));

  const detailOpenForRow = Boolean(state.detailKey && state.detailKey === item.key);
  const peekBtn = state.mode === 'launcher' && item.category !== 'direct'
    ? h('button', {
        type: 'button',
        className: `row-icon-btn${detailOpenForRow ? ' active' : ''}`,
        title: '展开详情与预览（Alt+Enter）',
        'aria-label': '展开详情与预览',
        onClick: (e) => {
          e.stopPropagation();
          state.selectedIndex = idx;
          const nextKey = state.detailKey === item.key ? null : item.key;
          state.detailKey = nextKey;
          updateSelectedRowInPlace();
          if (!nextKey) {
            renderDetail(null);
            scheduleWindowResize(true);
          }
        },
      }, makeCompactBtnSVG('detail'))
    : null;

  const isSite = canLoadFavicon(item);
  const iconNode = makeItemIconNode(item);
  let fallbackGlyph = '';
  if (isSite) {
    const { host } = siteHostInfo(itemWebURL(item));
    fallbackGlyph = siteAvatarSpec(item.title, host).glyph;
  }

  const actionBtn = canOpenActionMenu(item)
    ? h('button', {
        type: 'button',
        className: 'row-icon-btn',
        title: '动作菜单（→ 或 Ctrl+K）',
        'aria-label': '动作菜单',
        onClick: (e) => {
          e.stopPropagation();
          state.selectedIndex = idx;
          openActionMenu(item);
        },
      }, makeCompactBtnSVG('action'))
    : null;
  const selectExplorerBtn = state.mode === 'explorer-filter' && isFileItem(item)
    ? h('button', {
        type: 'button',
        className: 'row-mini-btn',
        title: '在资源管理器中选中（Ctrl+Enter）',
        onClick: (e) => {
          e.stopPropagation();
          recordUse(item.key);
          void call('quick.fileAction', { action: 'selectInExplorer', path: item.data.path, targetHwnd: state.explorerHwnd })
            .then(() => requestHide())
            .catch((err) => showToast(err?.message || '选中失败', true));
        },
      }, '定位')
    : null;
  const dragPath = draggableFilePath(item);
  const multiModeActive = state.multiSelectedKeys.size > 0;
  const multiSelected = isFileItem(item) && state.multiSelectedKeys.has(item.key);
  const multiCheckNode = multiModeActive && isFileItem(item)
    ? h('span', { className: `multi-check${multiSelected ? '' : ' unchecked'}`, 'aria-hidden': 'true' }, multiSelected ? '✓' : '')
    : null;

  const rowEl = h('div', {
    className: `${selected ? 'result-item selected' : 'result-item'}${multiSelected ? ' multi-selected' : ''}${dragPath ? ' is-draggable' : ''}`,
    role: 'option',
    'aria-selected': String(selected || multiSelected),
    onPointerDown: dragPath ? (e) => {
      if (e.button !== 0 || e.ctrlKey || e.shiftKey || e.target?.closest?.('button')) return;
      e.preventDefault();
      clearDragCandidate();
      dragCandidate = {
        item,
        path: dragPath,
        startX: e.clientX,
        startY: e.clientY,
        pointerId: e.pointerId,
        active: true,
        started: false,
      };
      try {
        document.documentElement.setPointerCapture(e.pointerId);
      } catch {}
    } : null,
    onDragStart: dragPath ? (e) => { e.preventDefault(); } : null,
    onClick: (e) => {
      if (Date.now() < state.suppressClickUntil) return;
      closeContextMenu(false);
      if (isFileItem(item) && (e.ctrlKey || e.metaKey || e.shiftKey)) {
        e.preventDefault();
        state.multiRecycleConfirm = false;
        if (e.shiftKey && state.multiAnchorIndex >= 0) {
          const lo = Math.min(state.multiAnchorIndex, idx);
          const hi = Math.max(state.multiAnchorIndex, idx);
          if (!e.ctrlKey && !e.metaKey) state.multiSelectedKeys.clear();
          for (let i = lo; i <= hi && i < state.visibleEntries.length; i++) {
            const it = state.visibleEntries[i]?.item;
            if (isFileItem(it)) state.multiSelectedKeys.add(it.key);
          }
        } else {
          if (state.multiSelectedKeys.has(item.key)) {
            state.multiSelectedKeys.delete(item.key);
          } else {
            state.multiSelectedKeys.add(item.key);
          }
          state.multiAnchorIndex = idx;
        }
        state.selectedIndex = idx;
        render({ resetScroll: false, skipFileSchedule: true });
        return;
      }
      if (state.multiSelectedKeys.size) clearMultiSelection(false);
      state.selectedIndex = idx;
      updateSelectedRowInPlace();
      void triggerPrimaryAction(item);
    },
    onContextMenu: (e) => {
      e.preventDefault();
      e.stopPropagation();
      state.selectedIndex = idx;
      updateSelectedRowInPlace();
      openContextMenu(item, e.clientX, e.clientY);
    },
  },
    multiCheckNode,
    iconNode,
    h('div', { className: 'item-main' },
      h('div', { className: 'item-title-row' },
        titleEl,
        item.quickSwitchTag ? h('span', { className: 'pill web' }, item.quickSwitchTag) : null,
        ...makeBadges(item),
      ),
      subEl,
    ),
    h('div', { className: 'item-right' },
      selectExplorerBtn,
      peekBtn,
      actionBtn,
    ),
  );
  if (isSite) {
    rowEl.dataset.itemKey = item.key;
    rowEl.dataset.fallbackGlyph = fallbackGlyph;
  } else if (isAppItem(item) || isFileItem(item)) {
    rowEl.dataset.itemKey = item.key;
  }
  return rowEl;
}

function ensureRenderedUpTo(targetCount) {
  const total = state.visibleEntries.length;
  const end = Math.min(total, Math.max(state.renderedRows, targetCount));
  if (end <= state.renderedRows) return;
  const frag = document.createDocumentFragment();
  const newlyRenderedSiteItems = [];
  const newlyRenderedAppItems = [];
  const newlyRenderedFileIconItems = [];
  for (let idx = state.renderedRows; idx < end; idx++) {
    const entry = state.visibleEntries[idx];
    const rowEl = buildResultRow(entry, idx);
    frag.append(rowEl);
    if (entry.item?.key) {
      state.rowNodeMap.set(entry.item.key, rowEl);
    }
    if (idx === state.selectedIndex) {
      state.selectedRowEl = rowEl;
      if (state.detailKey && state.detailKey === entry.item?.key) {
        state.activePeekBtnEl = rowEl.querySelector('.row-icon-btn[aria-label="展开详情与预览"]');
      }
    }
    if (canLoadFavicon(entry.item) && !state.faviconCache.has(faviconCacheKey(entry.item))) {
      newlyRenderedSiteItems.push(entry.item);
    } else if (isAppItem(entry.item) && !state.appIconCache.has(entry.item.id)) {
      newlyRenderedAppItems.push(entry.item);
    } else if (canLoadNativeFileIcon(entry.item) && !state.fileIconCache.has(String(entry.item.data.path).toLowerCase())) {
      newlyRenderedFileIconItems.push(entry.item);
    }
  }
  state.renderedRows = end;
  if (state.renderedRows === total && state.totalMatchedCount > state.maxVisibleRows) {
    frag.append(h('div', { className: 'list-truncation-tip' }, `仅显示前 ${state.maxVisibleRows} 条结果，继续输入关键词可进一步精确筛选`));
  }
  resultListInner.append(frag);
  if (newlyRenderedSiteItems.length) {
    requestQuickFavicons(newlyRenderedSiteItems);
  }
  if (newlyRenderedAppItems.length) {
    requestQuickAppIcons(newlyRenderedAppItems);
  }
  if (newlyRenderedFileIconItems.length) {
    requestQuickFileIcons(newlyRenderedFileIconItems);
  }
}

function syncListScrollFade() {
  const hasMore = resultList.scrollHeight - resultList.scrollTop - resultList.clientHeight > 6;
  resultList.classList.toggle('has-more-below', hasMore);
}

let listScrollFadeRAF = 0;
resultList.addEventListener('scroll', () => {
  if (!listScrollFadeRAF) {
    listScrollFadeRAF = requestAnimationFrame(() => {
      listScrollFadeRAF = 0;
      syncListScrollFade();
      if (resultList.scrollTop + resultList.clientHeight >= resultList.scrollHeight - 180) {
        if (state.renderedRows < state.visibleEntries.length) {
          ensureRenderedUpTo(state.renderedRows + RENDER_CHUNK_ROWS);
        } else {
          loadMoreFiles();
        }
      }
    });
  }
  if (state.ctxMenuOpen) closeContextMenu(false);
}, { passive: true });

function switchCategory(targetCatId) {
  const { prefix, text } = parseQueryInput(state.query);
  if (prefix) {
    state.query = text;
    input.value = text;
  }
  state.category = targetCatId;
  state.selectedIndex = 0;
  updatePlaceholderForMode();
  render();
  input.focus();
}

const actionIconSVGCache = new Map();
function makeActionIconSVG(kind) {
  const key = kind || 'open';
  const cached = actionIconSVGCache.get(key);
  if (cached) return cached.cloneNode(true);
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('width', '14');
  svg.setAttribute('height', '14');
  svg.setAttribute('viewBox', '0 0 16 16');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('aria-hidden', 'true');
  const paths = {
    open: ['M9 2.5h4.5V7', 'M7 9l6.5-6.5', 'M12.5 9.5v3a1 1 0 0 1-1 1h-8a1 1 0 0 1-1-1v-8a1 1 0 0 1 1-1h3'],
    folder: ['M2 4.2a1 1 0 0 1 1-1h3.1l1.4 1.4H13a1 1 0 0 1 1 1v6.2a1 1 0 0 1-1 1H3a1 1 0 0 1-1-1V4.2z'],
    locate: ['M8 2v2', 'M8 12v2', 'M2 8h2', 'M12 8h2', 'M8 5a3 3 0 1 0 0 6a3 3 0 1 0 0-6z'],
    search: ['M7.2 2.5a4.7 4.7 0 1 0 0 9.4a4.7 4.7 0 1 0 0-9.4z', 'M10.7 10.7l3 3'],
    terminal: ['M2.5 3.5a1 1 0 0 1 1-1h9a1 1 0 0 1 1 1v9a1 1 0 0 1-1 1h-9a1 1 0 0 1-1-1v-9z', 'M5 6.2L7.2 8 5 9.8', 'M8.5 10h2.5'],
    editor: ['M5.5 4.8L2.5 8l3 3.2', 'M10.5 4.8l3 3.2-3 3.2', 'M9 3.8l-2 8.4'],
    openWith: ['M3 3h4v4H3z', 'M9 3h4v4H9z', 'M3 9h4v4H3z', 'M9.5 11h3.5', 'M11.25 9.25v3.5'],
    copy: ['M5.5 5.5h7.5v8H5.5z', 'M3.5 10.5H3a.8.8 0 0 1-.8-.8V3.3a.8.8 0 0 1 .8-.8h6.4a.8.8 0 0 1 .8.8v.7'],
    path: ['M6.5 9.5l3-3', 'M8.2 4.2l1.4-1.4a2.2 2.2 0 0 1 3.1 3.1l-1.4 1.4', 'M7.8 11.8l-1.4 1.4a2.2 2.2 0 0 1-3.1-3.1l1.4-1.4'],
    name: ['M3 4.2h10', 'M8 4.2v8.3', 'M5.8 12.5h4.4'],
    menu: ['M3 4.5h10', 'M3 8h10', 'M3 11.5h6.5'],
    info: ['M8 2.2a5.8 5.8 0 1 0 0 11.6a5.8 5.8 0 1 0 0-11.6z', 'M8 7.2v3.6', 'M8 5.1h.01'],
    trash: ['M3 4.5h10', 'M6 4.5V3.2h4v1.3', 'M12 4.5l-.7 8.3a1 1 0 0 1-1 .9H5.7a1 1 0 0 1-1-.9L4 4.5'],
    launch: ['M4.5 3.2l8.2 4.8-8.2 4.8V3.2z'],
    shield: ['M8 2.2l5 2v3.6c0 3.1-2.1 5.3-5 6.2-2.9-.9-5-3.1-5-6.2V4.2l5-2z'],
    dialog: ['M2.5 4.2a1 1 0 0 1 1-1h9a1 1 0 0 1 1 1v7.6a1 1 0 0 1-1 1h-9a1 1 0 0 1-1-1V4.2z', 'M5.5 8h5', 'M8.5 6l2 2-2 2'],
  };
  for (const d of (paths[key] || paths.open)) {
    const p = document.createElementNS(ns, 'path');
    p.setAttribute('d', d);
    p.setAttribute('stroke', 'currentColor');
    p.setAttribute('stroke-width', '1.4');
    p.setAttribute('stroke-linecap', 'round');
    p.setAttribute('stroke-linejoin', 'round');
    svg.append(p);
  }
  actionIconSVGCache.set(key, svg);
  return svg.cloneNode(true);
}

function buildEmptyStateNode(activeCat, text, counts = null) {
  const emptyIcon = () => h('div', { className: 'empty-state-icon', 'aria-hidden': 'true' }, makeActionIconSVG('search'));
  if (state.mode === 'launcher' && state.showRecentOnEmpty && !text) {
    return h('div', { className: 'empty-state' },
      h('strong', {}, activeCat === 'all' ? '暂无最近常用记录' : '该分类暂无最近常用记录'),
      '直接输入关键词搜索，或按 Tab 切换其他分类。',
    );
  }
  if (activeCat === 'app' && !state.appsEnabled) {
    return h('div', { className: 'empty-state' },
      h('strong', {}, '应用搜索已关闭'),
      '在设置中开启「搜索本机应用」即可搜索并启动已安装软件。',
      h('div', { className: 'empty-actions' },
        h('button', {
          type: 'button',
          className: 'btn-action',
          onClick: () => {
            resetQuickUI();
            void call('quick.openMain', { page: 'settings', query: '', scope: '' }).catch(() => {});
          },
        }, '前往设置'),
      ),
    );
  }
  if (activeCat === 'file') {
    const isMac = state.platform === 'darwin';
    const engineName = isMac ? 'Spotlight' : 'Everything';
    if (!state.filesEnabled) {
      return h('div', { className: 'empty-state' },
        h('strong', {}, '文件搜索已关闭'),
        `在设置中开启「通过 ${engineName} 搜索本机文件」即可使用。`,
        h('div', { className: 'empty-actions' },
          h('button', {
            type: 'button',
            className: 'btn-action',
            onClick: () => {
              resetQuickUI();
              void call('quick.openMain', { page: 'settings', query: '', scope: '' }).catch(() => {});
            },
          }, '前往设置'),
        ),
      );
    }
    if (!state.everythingStatus?.available) {
      if (isMac) {
        return h('div', { className: 'empty-state' },
          h('strong', {}, state.everythingStatus?.label || '未检测到 macOS Spotlight (mdfind)'),
          '请在「系统设置 → 聚焦」中确认聚焦索引已启用，再点击重新检测。',
          h('div', { className: 'empty-actions' },
            h('button', {
              type: 'button',
              className: 'btn-action primary',
              onClick: async () => {
                try {
                  const st = await call('quick.everythingStatus');
                  state.everythingStatus = st || { available: false, installed: true, label: '未检测到 macOS Spotlight (mdfind)' };
                  showToast(state.everythingStatus.label || '已重新检测 Spotlight', !state.everythingStatus.available);
                  render({ resetScroll: false });
                } catch (err) {
                  showToast(err?.message || '检测失败', true);
                }
              },
            }, '重新检测'),
          ),
        );
      }
      const installed = Boolean(state.everythingStatus?.installed);
      const busy = state.everythingBusy;
      const primaryLabel = busy
        ? (state.everythingBusyLabel || '处理中…')
        : (installed ? '一键启动 Everything' : '一键安装 Everything');
      const runPrimary = async () => {
        if (state.everythingBusy) return;
        state.everythingBusy = true;
        state.everythingBusyLabel = installed ? '正在后台启动 Everything…' : '正在下载并安装 Everything…';
        render({ resetScroll: false, skipFileSchedule: true });
        try {
          const st = await call(installed ? 'quick.startEverything' : 'quick.installEverything');
          state.everythingStatus = st || { available: false, installed, label: installed ? '已安装 Everything（未运行）' : '未安装 Everything' };
          showToast(state.everythingStatus.available ? state.everythingStatus.label : '已完成操作，请稍候点击重新检测', !state.everythingStatus.available);
        } catch (err) {
          showToast(err?.message || (installed ? '启动 Everything 失败' : '安装 Everything 失败'), true);
        } finally {
          state.everythingBusy = false;
          state.everythingBusyLabel = '';
          render({ resetScroll: false });
        }
      };
      return h('div', { className: 'empty-state' },
        h('strong', {}, state.everythingStatus?.label || (installed ? '已安装 Everything（未运行）' : '未安装 Everything')),
        installed
          ? '后台静默启动 Everything 后即可在此秒搜并拖拽本机文件，不会弹出 Everything 窗口。'
          : '点击下方按钮将自动从官方源校验并静默安装 Everything（含后台索引服务），完成后即刻可用。',
        h('div', { className: 'empty-actions' },
          h('button', {
            type: 'button',
            className: 'btn-action primary',
            disabled: busy,
            onClick: () => { void runPrimary(); },
          }, primaryLabel),
          h('button', {
            type: 'button',
            className: 'btn-action',
            disabled: busy,
            onClick: async () => {
              try {
                const st = await call('quick.everythingStatus');
                state.everythingStatus = st || { available: false, installed: false, label: '未安装 Everything' };
                showToast(state.everythingStatus.available ? state.everythingStatus.label : (state.everythingStatus.label || '仍未检测到 Everything 运行'), !state.everythingStatus.available);
                render({ resetScroll: false });
              } catch (err) {
                showToast(err?.message || '检测失败', true);
              }
            },
          }, '重新检测'),
          !installed ? h('button', {
            type: 'button',
            className: 'btn-action',
            disabled: busy,
            onClick: () => {
              void call('quick.openURL', { url: 'https://www.voidtools.com/zh-cn/' }).then(() => requestHide()).catch((err) => showToast(err?.message || '打开官网失败', true));
            },
          }, '官网下载 ↗') : null,
        ),
      );
    }
    if (!text) {
      return h('div', { className: 'empty-state' },
        h('strong', {}, '输入关键词搜索本机文件'),
        isMac ? '基于 macOS 内置 Spotlight 索引，支持中文拼音与多词组合搜索。' : '支持 Everything 原生语法（如 *.pdf、ext:docx、folder:）。',
      );
    }
    if (state.fileLoading) {
      return h('div', { className: 'empty-state' }, h('strong', {}, `正在通过 ${engineName} 搜索…`));
    }
    if (state.fileIndexing) {
      return h('div', { className: 'empty-state' },
        h('strong', {}, 'Everything 正在扫描磁盘构建索引…'),
        '首次加入网络盘或大容量磁盘通常需要 1–3 分钟，完成后即可快速搜索。',
        h('div', { className: 'empty-actions' },
          h('button', {
            type: 'button',
            className: 'btn-action primary',
            onClick: () => {
              state.fileQuery = '';
              state.fileIndexing = false;
              scheduleFileSearch();
              render({ resetScroll: false, skipFileSchedule: true });
            },
          }, '立即重试'),
        ),
      );
    }
    if (state.fileError) {
      return h('div', { className: 'empty-state' }, h('strong', {}, '文件搜索出错'), state.fileError);
    }
  }
  if (activeCat === 'all' && state.fileIndexing) {
    return h('div', { className: 'empty-state' },
      h('strong', {}, 'Everything 正在扫描磁盘构建索引…'),
      '首次加入网络盘或大容量磁盘通常需要 1–3 分钟，完成后即可快速搜索。',
      h('div', { className: 'empty-actions' },
        h('button', {
          type: 'button',
          className: 'btn-action primary',
          onClick: () => {
            state.fileQuery = '';
            state.fileIndexing = false;
            scheduleFileSearch();
            render({ resetScroll: false, skipFileSchedule: true });
          },
        }, '立即重试'),
      ),
    );
  }
  if (activeCat === 'all' && state.fileError) {
    return h('div', { className: 'empty-state' }, h('strong', {}, '文件搜索出错'), state.fileError);
  }
  const hasOtherTabResults = Boolean(counts && counts.all > 0);
  const scopedCatLabel = CATEGORIES.find((c) => c.id === activeCat)?.label || '';
  const emptyHint = hasOtherTabResults
    ? '当前分类下无结果，可按 Tab 切换其他分类，或调整关键词。'
    : (activeCat !== 'all' && scopedCatLabel
      ? `按 Backspace 退出「${scopedCatLabel}」范围搜索全部，或尝试其他关键词。`
      : '试试更换关键词、拼音首字母，或输入完整网址直接访问。');
  const unindexedDrives = state.platform !== 'darwin' && state.filesEnabled && Array.isArray(state.everythingStatus?.unindexedDrives)
    ? state.everythingStatus.unindexedDrives
    : [];
  const showUnindexedHint = unindexedDrives.length > 0 && (activeCat === 'file' || activeCat === 'all') && !state.scopedFileDir;
  const unindexedNote = showUnindexedHint
    ? h('div', { className: 'empty-actions' },
      h('span', { className: 'empty-subhint' }, `未纳入索引的磁盘：${unindexedDrives.slice(0, 3).join('、')}${unindexedDrives.length > 3 ? ' 等' : ''}`),
      h('button', {
        type: 'button',
        className: 'btn-action',
        onClick: () => {
          void call('quick.openMain', { page: 'settings' }).then(() => requestHide()).catch((err) => showToast(err?.message || '打开设置失败', true));
        },
      }, '配置磁盘索引'),
    )
    : null;
  return h('div', { className: 'empty-state' },
    emptyIcon(),
    h('strong', {}, '没有匹配的结果'),
    emptyHint,
    unindexedNote,
  );
}

function renderFooterKeys(hasResults = true, hasOtherTabs = true, selectedItem = null) {
  const keySpan = (keys, label) => h('span', {}, ...keys.map((k) => h('kbd', {}, k)), ` ${label}`);
  if (state.actionTarget) {
    footerKeys.replaceChildren(
      keySpan(['↑', '↓'], '选择'),
      keySpan(['Enter'], '执行'),
      h('span', {}, h('kbd', {}, '←'), ' / ', h('kbd', {}, 'Esc'), ' 返回'),
    );
    return;
  }
  if (!hasResults) {
    const items = [];
    if (state.mode === 'launcher' && hasOtherTabs && !state.scopedFileDir) {
      items.push(keySpan(['Tab'], '切换分类'));
    }
    items.push(keySpan(['Esc'], '收起'));
    footerKeys.replaceChildren(...items);
    return;
  }
  if (state.mode === 'explorer-filter') {
    footerKeys.replaceChildren(
      keySpan(['Enter'], '打开'),
      keySpan(['Ctrl+Enter'], '定位'),
      keySpan(['Tab'], state.explorerRecursive ? '仅当前目录' : '含子目录'),
      keySpan(['→'], '动作'),
      keySpan(['Esc'], '收起'),
    );
    return;
  }
  if (state.mode === 'quick-switch') {
    footerKeys.replaceChildren(
      keySpan(['↑', '↓'], '选择'),
      keySpan(['Enter'], '跳转对话框'),
      keySpan(['→'], '动作'),
      keySpan(['Esc'], '收起'),
    );
    return;
  }
  const activeItem = selectedItem || state.visibleEntries[state.selectedIndex]?.item || null;
  const thirdHint = canOpenActionMenu(activeItem)
    ? keySpan(['→'], '动作菜单')
    : (activeItem && activeItem.category !== 'direct' ? keySpan(['Alt+Enter'], '详情') : null);
  footerKeys.replaceChildren(
    ...[
      keySpan(['↑', '↓'], '选择'),
      keySpan(['Enter'], '打开'),
      thirdHint,
      keySpan([state.platform === 'darwin' ? '⌘+C' : 'Ctrl+C'], '复制'),
      keySpan(['Esc'], '收起'),
    ].filter(Boolean),
  );
}

function renderModeStrip() {
  if (state.actionTarget) {
    modeStrip.hidden = false;
    modeStrip.replaceChildren(
      h('div', { className: 'mode-strip-left' },
        h('span', { className: 'pill web' }, '动作菜单'),
        h('span', { className: 'mode-strip-title' }, state.actionTarget.title),
      ),
      h('div', { className: 'mode-strip-actions' },
        h('button', { type: 'button', className: 'mode-pill-btn', onClick: () => closeActionMenu(true) }, '← 返回列表'),
      ),
    );
    return;
  }
  if (state.multiSelectedKeys.size > 1) {
    const batch = getBatchSelectedFileItems();
    if (batch.length > 1) {
      const paths = batch.map((it) => it.data?.path).filter(Boolean);
      modeStrip.hidden = false;
      modeStrip.replaceChildren(
        h('div', { className: 'mode-strip-left' },
          h('span', { className: 'pill web' }, `已选 ${batch.length} 项`),
          h('span', { className: 'mode-strip-sub' }, '支持拖拽'),
        ),
        h('div', { className: 'mode-strip-actions' },
          h('button', {
            type: 'button',
            className: 'mode-pill-btn',
            onClick: () => { void copyFileHandle(batch[0]); },
          }, `复制 (${batch.length})`),
          h('button', {
            type: 'button',
            className: `mode-pill-btn danger${state.multiRecycleConfirm ? ' active' : ''}`,
            onClick: async () => {
              if (!state.multiRecycleConfirm) {
                state.multiRecycleConfirm = true;
                renderModeStrip();
                return;
              }
              state.multiRecycleConfirm = false;
              try {
                await call('quick.fileAction', { action: 'recycle', paths });
                const removed = new Set(paths);
                state.fileResults = state.fileResults.filter((f) => !removed.has(f.path));
                state.explorerItems = state.explorerItems.filter((f) => !removed.has(f.path));
                clearMultiSelection(false);
                const trashName = state.platform === 'darwin' ? '废纸篓' : '回收站';
                showToast(`已将 ${paths.length} 项移至${trashName}`);
                render({ resetScroll: false, skipFileSchedule: true });
              } catch (err) {
                showToast(err?.message || `批量移至${state.platform === 'darwin' ? '废纸篓' : '回收站'}失败`, true);
              }
            },
          }, state.multiRecycleConfirm ? `确认删除 ${batch.length} 项` : (state.platform === 'darwin' ? '移至废纸篓' : '移至回收站')),
          h('button', {
            type: 'button',
            className: 'mode-pill-btn',
            onClick: () => { clearMultiSelection(true); input.focus(); },
          }, '取消'),
        ),
      );
      return;
    }
  }
  if (state.mode === 'explorer-filter') {
    modeStrip.hidden = false;
    modeStrip.replaceChildren(
      h('div', { className: 'mode-strip-left' },
        h('span', { className: 'pill web' }, '目录筛选'),
        h('span', { className: 'mode-strip-title', title: state.explorerDir }, state.explorerDirName || state.explorerDir || '当前目录'),
      ),
      h('div', { className: 'mode-strip-actions' },
        h('div', { className: 'mode-seg-group' },
          h('button', {
            type: 'button',
            className: `mode-seg-btn${!state.explorerRecursive ? ' active' : ''}`,
            onClick: () => {
              if (!state.explorerRecursive) return;
              state.explorerRecursive = false;
              state.selectedIndex = 0;
              updatePlaceholderForMode();
              render({ resetScroll: true });
              input.focus();
            },
          }, '当前目录'),
          h('button', {
            type: 'button',
            className: `mode-seg-btn${state.explorerRecursive ? ' active' : ''}`,
            onClick: () => {
              if (state.explorerRecursive) return;
              state.explorerRecursive = true;
              state.selectedIndex = 0;
              updatePlaceholderForMode();
              render({ resetScroll: true });
              input.focus();
            },
          }, '含子目录'),
        ),
      ),
    );
    return;
  }
  if (state.mode === 'quick-switch') {
    modeStrip.hidden = false;
    modeStrip.replaceChildren(
      h('div', { className: 'mode-strip-left' },
        h('span', { className: 'pill web' }, '对话框快速跳转'),
        h('span', { className: 'mode-strip-title' }, state.activeDialog?.title || '打开 / 保存文件'),
      ),
      h('div', { className: 'mode-strip-actions' },
        h('span', { className: 'mode-strip-sub' }, 'Ctrl+Shift+G 直跳最近目录'),
      ),
    );
    return;
  }
  if (state.scopedFileDir) {
    modeStrip.hidden = false;
    modeStrip.replaceChildren(
      h('div', { className: 'mode-strip-left' },
        h('span', { className: 'pill web' }, '目录内搜索'),
        h('span', { className: 'mode-strip-sub', title: state.scopedFileDir }, state.scopedFileDir),
      ),
      h('div', { className: 'mode-strip-actions' },
        h('button', {
          type: 'button',
          className: 'mode-pill-btn',
          onClick: () => {
            state.scopedFileDir = '';
            updatePlaceholderForMode();
            render({ resetScroll: true });
            input.focus();
          },
        }, '退出范围'),
      ),
    );
    return;
  }
  if (state.activeDialog?.hwnd) {
    modeStrip.hidden = false;
    modeStrip.replaceChildren(
      h('div', { className: 'mode-strip-left' },
        h('span', { className: 'pill web' }, '已关联文件对话框'),
        h('span', { className: 'mode-strip-title' }, state.activeDialog.title || '打开 / 保存'),
      ),
      h('div', { className: 'mode-strip-actions' },
        h('button', {
          type: 'button',
          className: 'mode-pill-btn active',
          onClick: () => {
            state.mode = 'quick-switch';
            state.detailKey = null;
            renderDetail(null);
            state.query = '';
            input.value = '';
            updatePlaceholderForMode();
            input.focus();
            void loadQuickSwitchContext(state.activeDialog.hwnd);
          },
        }, '快速切换目录'),
      ),
    );
    return;
  }
  modeStrip.hidden = true;
  modeStrip.replaceChildren();
}

function renderActionMenu({ resetScroll = true } = {}) {
  const all = buildActionsForItem(state.actionTarget);
  const q = state.actionQuery.trim();
  const filtered = [];
  for (const act of all) {
    if (!q) {
      filtered.push({ act, ranges: [] });
      continue;
    }
    const hit = matchWithHighlights(act.label, q);
    const subHit = matchWithHighlights(act.sub || '', q);
    if (hit.matched || subHit.matched) {
      filtered.push({ act, ranges: hit.matched ? hit.ranges : [] });
    }
  }
  state.actionEntries = filtered;
  if (state.actionSelectedIndex >= filtered.length) {
    state.actionSelectedIndex = Math.max(0, filtered.length - 1);
  }
  clearBtn.hidden = !q;
  prefixBadge.hidden = true;
  filterStrip.hidden = true;
  renderModeStrip();
  renderFooterKeys();
  resultSummary.textContent = `${filtered.length} 个可用动作`;

  if (!filtered.length) {
    resultListInner.replaceChildren(h('div', { className: 'empty-state' }, h('strong', {}, '没有匹配的动作')));
  } else {
    const nodes = [];
    let lastGroup = '';
    filtered.forEach(({ act, ranges }, idx) => {
      const grp = act.group || 'open';
      if (idx > 0 && grp !== lastGroup && !q) {
        nodes.push(h('div', { className: 'action-group-sep', role: 'separator' }));
      }
      lastGroup = grp;
      const selected = idx === state.actionSelectedIndex;
      const confirming = state.actionConfirmId === act.id;
      const titleNode = h('span', { className: 'action-row-title' });
      if (confirming) {
        titleNode.textContent = `确认：${act.label}？`;
      } else {
        titleNode.append(renderHighlighted(act.label, ranges));
      }
      nodes.push(h('div', {
        className: `action-row${selected ? ' selected' : ''}${act.danger ? ' danger' : ''}`,
        role: 'option',
        'aria-selected': String(selected),
        onClick: () => {
          state.actionSelectedIndex = idx;
          void executeActionEntry(act);
        },
      },
        h('div', { className: 'action-row-main' },
          h('span', { className: 'action-row-icon', 'aria-hidden': 'true' }, makeActionIconSVG(act.icon)),
          titleNode,
          act.sub ? h('span', { className: 'action-row-sub' }, act.sub) : null,
        ),
        act.hint ? h('kbd', { className: 'action-row-hint' }, act.hint) : null,
      ));
    });
    resultListInner.replaceChildren(...nodes);
    if (resetScroll) resultList.scrollTop = 0;
    resultListInner.querySelector('.action-row.selected')?.scrollIntoView({ block: 'nearest' });
  }
  dropdown.hidden = false;
  requestAnimationFrame(syncListScrollFade);
  scheduleWindowResize(true);
}

function render({ resetScroll = true, skipFileSchedule = false } = {}) {
  if (state.actionTarget) {
    renderActionMenu({ resetScroll });
    return;
  }
  if (!skipFileSchedule) {
    scheduleFileSearch();
  }
  const { prefix, text, activeCat, counts, entries } = computeMatches();
  const hasInput = state.query.trim().length > 0;
  clearBtn.hidden = !hasInput;

  const activeCatDef = CATEGORIES.find((c) => c.id === activeCat);
  if (state.mode === 'launcher' && !state.scopedFileDir && activeCat !== 'all' && activeCatDef) {
    const badgeLabel = prefix ? prefix.label : activeCatDef.label;
    prefixBadge.textContent = badgeLabel;
    prefixBadge.setAttribute('aria-label', `退出${badgeLabel}筛选`);
    prefixBadge.hidden = false;
  } else {
    prefixBadge.hidden = true;
  }

  if (!shouldShowDropdown()) {
    state.expandSeq++;
    dropdown.hidden = true;
    modeStrip.hidden = true;
    state.visibleEntries = [];
    state.renderedRows = 0;
    state.totalMatchedCount = 0;
    state.detailKey = null;
    resultListInner.replaceChildren();
    renderDetail(null);
    scheduleWindowResize(true);
    return;
  }

  const wasCompact = dropdown.hidden;
  const prevScrollTop = resetScroll ? 0 : resultList.scrollTop;
  const prevRendered = resetScroll ? 0 : state.renderedRows;

  renderModeStrip();
  const showTabs = state.mode === 'launcher' && !state.scopedFileDir;
  filterStrip.hidden = !showTabs;
  const tabTipEl = filterStrip.querySelector('.tab-tip');
  if (tabTipEl) tabTipEl.hidden = (counts.all || 0) === 0;
  if (showTabs) {
    const tabNodes = CATEGORIES.map((c) => {
      const cnt = counts[c.id] || 0;
      const isAct = activeCat === c.id;
      return h('button', {
        type: 'button',
        role: 'tab',
        className: `tab-btn${isAct ? ' active' : ''}${!isAct && cnt === 0 ? ' is-empty' : ''}`,
        'aria-selected': String(isAct),
        onClick: () => switchCategory(c.id),
      }, c.label, h('span', { className: 'tab-count' }, String(cnt)));
    });
    categoryTabs.replaceChildren(...tabNodes);
  }

  const maxVisible = activeCat === 'file' ? 300 : MAX_RENDER_ROWS;
  state.maxVisibleRows = maxVisible;
  state.totalMatchedCount = entries.length;
  state.visibleEntries = entries.slice(0, maxVisible);
  if (state.selectedIndex >= state.visibleEntries.length) {
    state.selectedIndex = Math.max(0, state.visibleEntries.length - 1);
  }
  renderFooterKeys(state.visibleEntries.length > 0, (counts.all || 0) > 0, state.visibleEntries[state.selectedIndex]?.item || null);

  if (state.mode === 'explorer-filter') {
    resultSummary.textContent = state.explorerLoading || state.fileLoading
      ? '读取中…'
      : `${state.visibleEntries.length} 项`;
  } else if (state.mode === 'quick-switch') {
    resultSummary.textContent = state.quickSwitchLoading || state.fileLoading
      ? '检索中…'
      : `${state.visibleEntries.length} 个目标`;
  } else if (state.mode === 'launcher' && state.showRecentOnEmpty && !text) {
    resultSummary.textContent = `最近常用 · 共 ${state.visibleEntries.length} 条`;
  } else if (activeCat === 'file' && state.fileTotal > state.visibleEntries.length) {
    resultSummary.textContent = `显示前 ${state.visibleEntries.length} / ${state.platform === 'darwin' ? 'Spotlight' : 'Everything'} 共 ${state.fileTotal} 条`;
  } else if (entries.length > maxVisible) {
    resultSummary.textContent = `显示前 ${maxVisible} / 共 ${entries.length} 条`;
  } else {
    if (state.fileLoading && (activeCat === 'all' || activeCat === 'file')) {
      resultSummary.textContent = `找到 ${entries.length} 条（文件检索中…）`;
    } else if (state.fileIndexing && (activeCat === 'all' || activeCat === 'file')) {
      resultSummary.textContent = `找到 ${entries.length} 条（Everything 正在构建索引…）`;
    } else if (state.fileError && activeCat === 'all') {
      resultSummary.textContent = `找到 ${entries.length} 条（文件搜索失败：${state.fileError}）`;
    } else {
      resultSummary.textContent = `找到 ${entries.length} 条结果`;
    }
  }

  if (!state.visibleEntries.length) {
    state.renderedRows = 0;
    resultList.scrollTop = 0;
    if (state.mode === 'explorer-filter' && state.explorerLoading) {
      resultListInner.replaceChildren(h('div', { className: 'empty-state' }, h('strong', {}, '正在读取当前目录…')));
    } else if (state.mode === 'quick-switch' && state.quickSwitchLoading) {
      resultListInner.replaceChildren(h('div', { className: 'empty-state' }, h('strong', {}, '正在读取已打开目录…')));
    } else {
      resultListInner.replaceChildren(buildEmptyStateNode(activeCat, text, counts));
    }
    state.detailKey = null;
    renderDetail(null);
  } else {
    state.renderedRows = 0;
    resultListInner.replaceChildren();
    state.rowNodeMap.clear();
    state.selectedRowEl = null;
    state.activePeekBtnEl = null;
    ensureRenderedUpTo(Math.max(INITIAL_RENDER_ROWS, prevRendered, state.selectedIndex + 8));

    if (state.detailKey && state.mode === 'launcher') {
      const found = state.visibleEntries.find((r) => r.item.key === state.detailKey)?.item || state.visibleEntries[state.selectedIndex]?.item || null;
      state.detailKey = found && found.category !== 'direct' ? found.key : null;
      renderDetail(state.detailKey ? found : null);
    } else {
      state.detailKey = null;
      renderDetail(null);
    }

    if (resetScroll) {
      resultList.scrollTop = 0;
      const activeEl = resultListInner.querySelector('.result-item.selected');
      activeEl?.scrollIntoView({ block: 'nearest' });
    } else {
      resultList.scrollTop = prevScrollTop;
    }
  }

  if (wasCompact) {
    // 从单行紧凑态首次展开时：先同步把窗口拉到目标高度，再露出下拉区，避免 68px 窗口把分类栏拦腰截断并露底
    const seq = ++state.expandSeq;
    const targetW = !detailPane.hidden ? DETAIL_WIDTH : currentBaseWidth();
    const targetH = estimateExpandedHeight(state.visibleEntries.length, !detailPane.hidden);
    clearTimeout(state.resizeTimer);
    void applyWindowSize(targetW, targetH).then(() => {
      if (seq !== state.expandSeq || !shouldShowDropdown()) return;
      dropdown.hidden = false;
      requestAnimationFrame(() => {
        if (seq !== state.expandSeq || dropdown.hidden) return;
        resultListInner.querySelector('.result-item.selected')?.scrollIntoView({ block: 'nearest' });
        scheduleWindowResize(true);
      });
    });
    return;
  }

  dropdown.hidden = false;
  requestAnimationFrame(syncListScrollFade);
  scheduleWindowResize();
}

async function refreshMiddlewareStatus(expectedSeq) {
  try {
    const res = await call('quick.middlewareStatus');
    if (expectedSeq !== undefined && expectedSeq !== state.snapshotSeq) return;
    const rows = Array.isArray(res?.items) ? res.items : [];
    const byId = new Map(rows.map((r) => [r.id, r]));
    let changed = false;
    for (const item of state.items) {
      if (item.category === 'middleware' && !item.isScene) {
        const fresh = byId.get(item.id);
        if (fresh) {
          const prev = item.data;
          const ports = Array.isArray(fresh.ports) && fresh.ports.length ? fresh.ports.map((p) => `:${p}`).join(', ') : '';
          const srcLabel = fresh.service || fresh.executable;
          const distinctSrc = srcLabel && String(srcLabel).toLowerCase() !== String(fresh.kind || '').toLowerCase() ? srcLabel : '';
          const nextSub = [fresh.kind, fresh.version, ports, distinctSrc].filter(Boolean).join(' · ');
          if (prev?.status !== fresh.status || prev?.detail !== fresh.detail || item.subtitle !== nextSub) {
            changed = true;
          }
          item.data = fresh;
          item.subtitle = nextSub;
          item.extraFields = [fresh.kind, fresh.version, fresh.service, fresh.executable, ...(fresh.ports || []).map(String)].filter(Boolean);
          item._subForms = null;
          item._extraForms = null;
        }
      }
    }
    if (changed) {
      state.nonFileMatchCacheKey = '';
      if (state.mode === 'launcher' && !state.actionTarget && state.query.trim()) render({ resetScroll: false });
    }
  } catch { /* 状态探测失败不打扰搜索使用 */ }
}

async function refreshSnapshot({ skipMiddlewareProbe = false, force = false } = {}) {
  const seq = ++state.snapshotSeq;
  try {
    const reqPayload = (!force && state.items.length > 0 && state.snapshotEpoch > 0)
      ? { sinceEpoch: state.snapshotEpoch }
      : {};
    const snap = await call('quick.snapshot', reqPayload);
    if (seq !== state.snapshotSeq) return;
    if (snap && snap.unchanged === true) {
      if (typeof snap.snapshotEpoch === 'number') state.snapshotEpoch = snap.snapshotEpoch;
      if (!state.activeDialog && snap.activeDialog) state.activeDialog = snap.activeDialog;
      if (!skipMiddlewareProbe && state.mode === 'launcher' && Date.now() - state.lastMwProbeAt > 15000) {
        state.lastMwProbeAt = Date.now();
        void refreshMiddlewareStatus(seq);
      }
      return;
    }
    if (typeof snap.snapshotEpoch === 'number' && snap.snapshotEpoch > 0) {
      state.snapshotEpoch = snap.snapshotEpoch;
    }
    if (typeof snap.faviconEpoch === 'number' && snap.faviconEpoch !== state.faviconEpoch) {
      state.faviconEpoch = snap.faviconEpoch;
      state.faviconReqSeq++;
      state.faviconCache.clear();
      state.faviconPending.clear();
      state.faviconMissing.clear();
    }
    state.nonFileMatchCacheKey = '';
    state.items = buildItems(snap);
    // Prune stale icon cache entries so long-lived tray sessions never accumulate orphans.
    const activeAppIds = new Set(state.items.filter(isAppItem).map((it) => it.id));
    for (const id of state.appIconCache.keys()) {
      if (!activeAppIds.has(id)) state.appIconCache.delete(id);
    }
    if (force) state.appIconMissing.clear();
    const activeFavKeys = new Set(state.items.filter(canLoadFavicon).map(faviconCacheKey));
    for (const k of state.faviconCache.keys()) {
      if (!activeFavKeys.has(k)) state.faviconCache.delete(k);
    }
    state.editors = Array.isArray(snap.editors) ? snap.editors : [];
    state.recentFiles = Array.isArray(snap.recentFiles) ? snap.recentFiles : [];
    if (!state.activeDialog && snap.activeDialog) {
      state.activeDialog = snap.activeDialog;
    }
    const nextUsage = Object.create(null);
    if (snap.usage && typeof snap.usage === 'object') {
      for (const [k, v] of Object.entries(snap.usage)) {
        const nk = normalizeUsageKey(k);
        if (nk && v && typeof v === 'object') nextUsage[nk] = v;
      }
    }
    state.usage = nextUsage;
    if (snap.platform) {
      state.platform = snap.platform;
      setPlatform(snap.platform);
    }
    state.appsEnabled = snap.settings?.quickSearchAppsEnabled !== false;
    state.filesEnabled = snap.settings?.quickSearchFilesEnabled !== false;
    state.everythingStatus = snap.everythingStatus || {
      available: false,
      instance: '',
      label: state.platform === 'darwin' ? '未检测到 macOS Spotlight (mdfind)' : '未检测到 Everything 运行',
    };
    applyAppearance(snap.settings);
    if (state.mode === 'launcher' && shouldShowDropdown()) render({ resetScroll: false });
    if (!skipMiddlewareProbe && state.mode === 'launcher') {
      state.lastMwProbeAt = Date.now();
      void refreshMiddlewareStatus(seq);
    }
  } catch (err) {
    if (seq === state.snapshotSeq) showToast(err?.message || '读取本地数据失败', true);
  }
}

const handleInputCommit = (value) => {
  if (state.mode === 'dialog-dock' && value.trim()) {
    expandDialogDockToQuickSwitch(value);
    return;
  }
  if (state.actionTarget) {
    state.actionQuery = value;
    state.actionSelectedIndex = 0;
    state.actionConfirmId = '';
    render({ resetScroll: true, skipFileSchedule: true });
    return;
  }
  clearMultiSelection(false);
  if (state.mode === 'launcher' && !state.scopedFileDir) {
    const parsed = parseQueryInput(value);
    if (parsed.prefix) {
      state.category = parsed.prefix.category;
      state.query = parsed.text;
      input.value = parsed.text;
      state.showRecentOnEmpty = false;
      state.selectedIndex = 0;
      state.detailKey = null;
      updatePlaceholderForMode();
      render();
      return;
    }
  }
  state.query = value;
  if (value.trim()) state.showRecentOnEmpty = false;
  state.selectedIndex = 0;
  state.detailKey = null;
  render();
};

prefixBadge.addEventListener('click', () => {
  if (state.mode !== 'launcher' || state.actionTarget) return;
  state.category = 'all';
  state.selectedIndex = 0;
  updatePlaceholderForMode();
  render();
  input.focus();
});

input.addEventListener('input', (e) => {
  if (e.isComposing) return;
  handleInputCommit(e.target.value);
});

input.addEventListener('compositionend', (e) => {
  handleInputCommit(e.target.value);
});

clearBtn.addEventListener('click', () => {
  if (state.actionTarget) {
    state.actionQuery = '';
    state.actionSelectedIndex = 0;
    state.actionConfirmId = '';
    input.value = '';
    render({ resetScroll: true, skipFileSchedule: true });
    input.focus();
    return;
  }
  state.query = '';
  state.selectedIndex = 0;
  state.detailKey = null;
  input.value = '';
  render();
  input.focus();
});

openMainBtn.addEventListener('click', () => {
  resetQuickUI();
  void call('quick.openMain', { page: '', query: '', scope: '' }).catch(() => {});
});

window.addEventListener('keydown', (e) => {
  // 中文 IME 组合输入期间绝不拦截 Escape / 上下键 / Enter / Tab
  if (e.isComposing || e.keyCode === 229) return;

  if (state.ctxMenuOpen) {
    if (e.key === 'Escape') {
      e.preventDefault();
      closeContextMenu(true);
      return;
    }
    const selectable = state.ctxMenuEntries
      .map((entry, i) => ({ entry, i }))
      .filter(({ entry }) => !entry.sep && !entry.disabled);
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      if (!selectable.length) return;
      const curPos = selectable.findIndex((x) => x.i === state.ctxMenuSelectedIndex);
      const nextPos = curPos < 0
        ? (e.key === 'ArrowDown' ? 0 : selectable.length - 1)
        : (curPos + (e.key === 'ArrowDown' ? 1 : -1) + selectable.length) % selectable.length;
      state.ctxMenuSelectedIndex = selectable[nextPos].i;
      state.ctxMenuConfirmId = '';
      renderContextMenuItems();
      return;
    }
    if (e.key === 'Enter') {
      e.preventDefault();
      const chosen = state.ctxMenuEntries[state.ctxMenuSelectedIndex];
      if (chosen && !chosen.sep && !chosen.disabled) {
        void executeContextMenuEntry(chosen);
      }
      return;
    }
    // Any other typing dismisses the floating context menu and resumes search.
    if (e.key.length === 1 || e.key === 'Backspace') {
      closeContextMenu(false);
    }
  }

  if (state.actionTarget) {
    if (e.key === 'Escape' || (e.key === 'ArrowLeft' && input.selectionStart === 0 && input.selectionEnd === 0 && !state.actionQuery)) {
      e.preventDefault();
      closeActionMenu(true);
      return;
    }
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      if (!state.actionEntries.length) return;
      state.actionSelectedIndex = (state.actionSelectedIndex + 1) % state.actionEntries.length;
      state.actionConfirmId = '';
      render({ resetScroll: false, skipFileSchedule: true });
      return;
    }
    if (e.key === 'ArrowUp') {
      e.preventDefault();
      if (!state.actionEntries.length) return;
      state.actionSelectedIndex = (state.actionSelectedIndex - 1 + state.actionEntries.length) % state.actionEntries.length;
      state.actionConfirmId = '';
      render({ resetScroll: false, skipFileSchedule: true });
      return;
    }
    if (e.key === 'Tab') {
      e.preventDefault();
      if (!state.actionEntries.length) return;
      state.actionSelectedIndex = (state.actionSelectedIndex + (e.shiftKey ? -1 : 1) + state.actionEntries.length) % state.actionEntries.length;
      state.actionConfirmId = '';
      render({ resetScroll: false, skipFileSchedule: true });
      return;
    }
    if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'g' && state.activeDialog?.hwnd && isFileItem(state.actionTarget)) {
      e.preventDefault();
      const targetPath = state.actionTarget.data?.path || state.actionTarget.id;
      recordUse(state.actionTarget.key);
      void call('quick.fileAction', { action: 'navigateDialog', path: targetPath, targetHwnd: state.activeDialog.hwnd })
        .catch((err) => showToast(err?.message || '对话框跳转失败', true));
      return;
    }
    if (e.key === 'Enter') {
      if (e.target instanceof HTMLButtonElement) return;
      e.preventDefault();
      const chosen = state.actionEntries[state.actionSelectedIndex]?.act;
      if (chosen) void executeActionEntry(chosen);
      return;
    }
    return;
  }

  if (e.key === 'Escape') {
    e.preventDefault();
    if (state.mermaidModalOpen) {
      closeMermaidModal(true);
      return;
    }
    if (state.multiSelectedKeys.size > 0) {
      clearMultiSelection(true);
      input.focus();
      return;
    }
    if (state.detailKey) {
      state.detailKey = null;
      renderDetail(null);
      scheduleWindowResize(true);
      input.focus();
    } else if (state.scopedFileDir) {
      state.scopedFileDir = '';
      updatePlaceholderForMode();
      render({ resetScroll: true });
      input.focus();
    } else if (state.category !== 'all' && !state.query.trim()) {
      state.category = 'all';
      updatePlaceholderForMode();
      render({ resetScroll: true, skipFileSchedule: true });
      input.focus();
    } else if (state.showRecentOnEmpty && !state.query.trim()) {
      state.showRecentOnEmpty = false;
      state.category = 'all';
      render({ resetScroll: true, skipFileSchedule: true });
      input.focus();
    } else if (state.mode === 'quick-switch' && state.activeDialog?.hwnd) {
      const gen = state.sessionGen;
      void call('quick.collapseDialogDock', { gen }).catch(() => requestHide());
    } else {
      requestHide();
    }
    return;
  }

  if (state.mermaidModalOpen) {
    return;
  }

  if (e.key === 'Backspace' && state.mode === 'launcher' && !input.value && input.selectionStart === 0 && input.selectionEnd === 0) {
    if (state.scopedFileDir) {
      e.preventDefault();
      state.scopedFileDir = '';
      updatePlaceholderForMode();
      render({ resetScroll: true });
      return;
    }
    if (state.category !== 'all') {
      e.preventDefault();
      state.category = 'all';
      updatePlaceholderForMode();
      render({ resetScroll: true, skipFileSchedule: true });
      return;
    }
  }

  // Empty-input ArrowDown expands recent/frequently-used items cleanly.
  if (e.key === 'ArrowDown' && state.mode === 'launcher' && !state.query.trim() && !state.scopedFileDir && !state.showRecentOnEmpty) {
    e.preventDefault();
    state.showRecentOnEmpty = true;
    state.selectedIndex = 0;
    render({ resetScroll: true, skipFileSchedule: true });
    return;
  }

  if (!shouldShowDropdown()) return;

  if (e.key === 'ArrowRight') {
    const atEnd = input.selectionStart === input.value.length && input.selectionEnd === input.value.length;
    const cur = state.visibleEntries[state.selectedIndex]?.item;
    if (atEnd && canOpenActionMenu(cur)) {
      e.preventDefault();
      openActionMenu(cur);
      return;
    }
  }

  if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'g' && state.activeDialog?.hwnd) {
    const cur = state.visibleEntries[state.selectedIndex]?.item;
    if (isFileItem(cur)) {
      e.preventDefault();
      recordUse(cur.key);
      void call('quick.fileAction', { action: 'navigateDialog', path: cur.data.path, targetHwnd: state.activeDialog.hwnd })
        .catch((err) => showToast(err?.message || '对话框跳转失败', true));
      return;
    }
  }

  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
    const cur = state.visibleEntries[state.selectedIndex]?.item;
    if (canOpenActionMenu(cur)) {
      e.preventDefault();
      openActionMenu(cur);
      return;
    }
  }

  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault();
    if (!state.visibleEntries.length) return;
    const prevIdx = state.selectedIndex;
    const delta = e.key === 'ArrowDown' ? 1 : -1;
    state.selectedIndex = (state.selectedIndex + delta + state.visibleEntries.length) % state.visibleEntries.length;
    if (e.shiftKey) {
      const prevItem = state.visibleEntries[prevIdx]?.item;
      const nextItem = state.visibleEntries[state.selectedIndex]?.item;
      if (isFileItem(prevItem) && !state.multiSelectedKeys.size) {
        state.multiSelectedKeys.add(prevItem.key);
        state.multiAnchorIndex = prevIdx;
      }
      if (isFileItem(nextItem)) {
        state.multiSelectedKeys.add(nextItem.key);
      }
      state.multiRecycleConfirm = false;
      ensureRenderedUpTo(state.selectedIndex + 8);
      render({ resetScroll: false, skipFileSchedule: true });
      return;
    }
    ensureRenderedUpTo(state.selectedIndex + 8);
    updateSelectedRowInPlace();
    return;
  }

  if (e.key === 'Tab') {
    e.preventDefault();
    if (state.mode === 'explorer-filter') {
      state.explorerRecursive = !state.explorerRecursive;
      state.selectedIndex = 0;
      updatePlaceholderForMode();
      render({ resetScroll: true });
      return;
    }
    if (state.mode === 'launcher' && !state.scopedFileDir) {
      const { prefix } = parseQueryInput(state.query);
      const activeCat = prefix ? prefix.category : state.category;
      const cur = CATEGORIES.findIndex((c) => c.id === activeCat);
      const next = CATEGORIES[(cur + (e.shiftKey ? -1 : 1) + CATEGORIES.length) % CATEGORIES.length];
      switchCategory(next.id);
    }
    return;
  }

  if (e.key === 'Enter') {
    // 若焦点当前落在某个操作按钮上，交由按钮原生点击触发，不劫持为列表主动作
    if (e.target instanceof HTMLButtonElement) return;
    e.preventDefault();
    const cur = state.visibleEntries[state.selectedIndex]?.item;
    if (!cur) return;
    if (state.mode === 'explorer-filter' && e.ctrlKey && isFileItem(cur)) {
      recordUse(cur.key);
      void call('quick.fileAction', { action: 'selectInExplorer', path: cur.data.path, targetHwnd: state.explorerHwnd })
        .then(() => requestHide())
        .catch((err) => showToast(err?.message || '选中失败', true));
      return;
    }
    if (e.altKey && state.mode === 'launcher' && cur.category !== 'direct') {
      state.detailKey = state.detailKey === cur.key ? null : cur.key;
      renderDetail(state.detailKey ? cur : null);
      scheduleWindowResize(true);
      return;
    }
    void triggerPrimaryAction(cur);
    return;
  }

  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'c' && !window.getSelection()?.toString()) {
    const cur = state.visibleEntries[state.selectedIndex]?.item;
    if (cur) {
      e.preventDefault();
      if (isFileItem(cur)) {
        void copyFileHandle(cur);
      } else {
        recordUse(cur.key);
        const { text: copyVal, label } = primaryCopyPayload(cur);
        void copyPlain(copyVal, `「${cur.title}」${label}`);
      }
    }
  }
});

function focusSearchInput(moveCaretToEnd = false) {
  if (state.mode === 'dialog-dock' || state.actionTarget) return;
  try { window.focus(); } catch {}
  const wasFocused = document.activeElement === input;
  if (!wasFocused) {
    input.focus({ preventScroll: true });
  }
  if (moveCaretToEnd || !wasFocused) {
    const len = input.value.length;
    try { input.setSelectionRange(len, len); } catch {}
  }
}

function scheduleInputFocus(moveCaretToEnd = false) {
  focusSearchInput(moveCaretToEnd);
  if (state.focusRaf) cancelAnimationFrame(state.focusRaf);
  state.focusRaf = requestAnimationFrame(() => {
    state.focusRaf = 0;
    focusSearchInput(false);
  });
  clearTimeout(state.focusTimer);
  state.focusTimer = setTimeout(() => {
    state.focusTimer = null;
    focusSearchInput(false);
  }, 55);
}

window.addEventListener('focus', () => {
  if (state.mode === 'dialog-dock' || state.actionTarget) return;
  if (document.activeElement !== input) {
    focusSearchInput(false);
  }
});

window.addEventListener('envdock:quick-open', (event) => {
  const detail = event.detail || {};
  if (typeof detail.gen === 'number' && detail.gen > 0) {
    state.sessionGen = detail.gen;
  }
  if (typeof detail.cornerRadius === 'number' && detail.cornerRadius >= 0) {
    document.documentElement.style.setProperty('--card-radius', `${detail.cornerRadius}px`);
  }
  resetQuickUI();
  state.mode = detail.mode || 'launcher';
  if (detail.activeDialog) {
    state.activeDialog = detail.activeDialog;
  }
  if (state.mode === 'explorer-filter') {
    state.explorerHwnd = Number(detail.explorerHwnd) || 0;
    state.explorerDir = detail.dir || '';
    state.explorerDirName = (state.explorerDir.replace(/[\\/]+$/, '').split(/[\\/]/).pop()) || state.explorerDir;
    state.explorerRecursive = true;
    state.query = detail.initialChar || '';
    input.value = state.query;
    if (typeof detail.maxHeight === 'number' && detail.maxHeight >= 220) {
      state.maxExpandedHeight = detail.maxHeight;
    }
    state.lastW = EXPLORER_FILTER_WIDTH;
    updatePlaceholderForMode();
    scheduleInputFocus(true);
    void loadExplorerContext(state.explorerHwnd, state.explorerDir);
    if (!state.everythingStatus?.available || (!state.editors.length && !state.items.length)) {
      void refreshSnapshot({ skipMiddlewareProbe: true });
    }
    return;
  }
  if (state.mode === 'dialog-dock') {
    state.autoSyncedDir = detail.autoSyncedDir || '';
    card.classList.add('is-dialog-dock');
    dropdown.hidden = true;
    state.lastW = window.innerWidth || 520;
    state.lastH = 46;
    try { input.blur(); } catch {}
    updatePlaceholderForMode();
    renderDockChips();
    if (state.autoSyncedDir) {
      clearTimeout(state.focusTimer);
      state.focusTimer = setTimeout(() => {
        state.focusTimer = null;
        if (state.mode === 'dialog-dock') {
          state.autoSyncedDir = '';
          renderDockChips();
        }
      }, 2600);
    }
    void loadQuickSwitchContext(Number(detail.activeDialog?.hwnd) || 0);
    if (!state.everythingStatus?.available || (!state.editors.length && !state.items.length)) {
      void refreshSnapshot({ skipMiddlewareProbe: true });
    }
    return;
  }
  if (state.mode === 'quick-switch') {
    card.classList.remove('is-dialog-dock');
    dockChips.hidden = true;
    if (typeof detail.maxHeight === 'number' && detail.maxHeight >= 220) {
      state.maxExpandedHeight = detail.maxHeight;
    }
    state.lastW = QUICK_SWITCH_WIDTH;
    state.lastH = Math.min(360, currentMaxExpandedHeight());
    updatePlaceholderForMode();
    scheduleInputFocus(true);
    void loadQuickSwitchContext(Number(detail.activeDialog?.hwnd) || 0);
    if (!state.everythingStatus?.available || (!state.editors.length && !state.items.length)) {
      void refreshSnapshot({ skipMiddlewareProbe: true });
    }
    return;
  }
  updatePlaceholderForMode();
  scheduleInputFocus(true);
  void refreshSnapshot();
});

window.addEventListener('envdock:quick-append-char', (event) => {
  const ch = String(event.detail?.char || '');
  if (!ch || state.mode !== 'explorer-filter' || state.actionTarget) return;
  state.query += ch;
  input.value = state.query;
  state.selectedIndex = 0;
  input.focus();
  const len = input.value.length;
  input.setSelectionRange(len, len);
  render();
});

window.addEventListener('envdock:quick-hide', (event) => {
  const gen = event.detail?.gen;
  if (typeof gen === 'number' && gen > 0 && gen < state.sessionGen) {
    return;
  }
  resetQuickUI();
});

window.addEventListener('envdock:settings-changed', () => {
  void refreshSnapshot({ force: true });
});

if (typeof window.envdockCall === 'function') {
  void refreshSnapshot();
}

// --- 内容自适应右键菜单（按文件 / 文件夹 / 应用 / 配置 / 中间件 / 环境变量 / 收藏自动调整） ---

function buildContextMenuEntries(item) {
  if (!item) return [];
  const entries = [];
  const pushSep = () => {
    if (entries.length && !entries[entries.length - 1].sep) {
      entries.push({ sep: true });
    }
  };
  const showDetailItem = () => {
    if (state.mode !== 'launcher' || item.category === 'direct') return;
    entries.push({
      id: 'showDetail',
      label: '查看详情',
      run: () => {
        recordUse(item.key);
        state.detailKey = item.key;
        renderDetailOnly();
        scheduleWindowResize(true);
      },
      hideAfter: false,
    });
  };

  if (item.category === 'file') {
    const batch = getBatchSelectedFileItems(item);
    if (batch.length > 1) {
      const paths = batch.map((it) => it.data?.path).filter(Boolean);
      const anyDir = batch.some((it) => it.data?.isDir);
      entries.push({
        id: 'batchOpen',
        label: `打开选中的 ${batch.length} 个项目`,
        primary: true,
        run: () => call('quick.fileAction', { action: 'open', paths }),
        hideAfter: true,
      });
      for (const ed of state.editors || []) {
        if (anyDir && !['vscode', 'cursor', 'antigravity', 'windsurf', 'trae'].includes(ed.id)) continue;
        entries.push({
          id: `batchEditor:${ed.id}`,
          label: `用 ${ed.name} 打开这 ${batch.length} 项`,
          run: () => call('quick.fileAction', { action: 'openEditor', paths, editorId: ed.id }),
          hideAfter: true,
        });
      }
      pushSep();
      entries.push({
        id: 'batchCopyFiles',
        label: `复制这 ${batch.length} 个文件`,
        hint: 'Ctrl+C',
        run: async () => {
          await call('quick.fileAction', { action: 'copyFile', paths });
          showToast(`已复制 ${paths.length} 个文件`);
        },
        hideAfter: false,
      });
      entries.push({
        id: 'batchCopyPaths',
        label: `复制全部 ${batch.length} 条路径`,
        run: async () => {
          await call('quick.fileAction', { action: 'copyPath', paths });
          showToast(`已复制 ${paths.length} 条完整路径`);
        },
        hideAfter: false,
      });
      entries.push({
        id: 'batchCopyNames',
        label: `复制全部 ${batch.length} 个名称`,
        run: async () => {
          await call('quick.fileAction', { action: 'copyName', paths });
          showToast(`已复制 ${paths.length} 个名称`);
        },
        hideAfter: false,
      });
      pushSep();
      const trashName = state.platform === 'darwin' ? '废纸篓' : '回收站';
      entries.push({
        id: 'batchRecycle',
        label: `移至${trashName}（${batch.length} 项）`,
        danger: true,
        confirm: true,
        run: async () => {
          await call('quick.fileAction', { action: 'recycle', paths });
          const removed = new Set(paths);
          state.fileResults = state.fileResults.filter((f) => !removed.has(f.path));
          state.explorerItems = state.explorerItems.filter((f) => !removed.has(f.path));
          clearMultiSelection(false);
          showToast(`已将 ${paths.length} 项移至${trashName}`);
          render({ resetScroll: false, skipFileSchedule: true });
        },
        hideAfter: false,
      });
      entries.push({
        id: 'batchClear',
        label: '取消多选',
        hint: 'Esc',
        run: () => clearMultiSelection(true),
        hideAfter: false,
      });
      return entries;
    }
    const isMac = state.platform === 'darwin';
    const fileMgr = isMac ? '访达' : '资源管理器';
    const trashName = isMac ? '废纸篓' : '回收站';
    const file = item.data || {};
    const path = file.path || item.id;
    const isDir = Boolean(file.isDir);

    if (state.activeDialog?.hwnd) {
      entries.push({
        id: 'navigateDialog',
        label: isDir ? '跳转到当前文件对话框' : '在当前文件对话框中选中',
        hint: 'Ctrl+G',
        primary: state.mode === 'quick-switch',
        run: () => call('quick.fileAction', { action: 'navigateDialog', path, targetHwnd: state.activeDialog.hwnd }),
        hideAfter: true,
      });
    }
    if (state.mode === 'explorer-filter' && isDir && state.explorerHwnd) {
      entries.push({
        id: 'navigateExplorer',
        label: `在当前${fileMgr}进入目录`,
        hint: 'Enter',
        primary: true,
        run: () => call('quick.fileAction', { action: 'navigateExplorer', path, targetHwnd: state.explorerHwnd }),
        hideAfter: true,
      });
    }
    entries.push({
      id: 'open',
      label: isDir ? '打开文件夹' : '打开文件',
      hint: state.mode === 'quick-switch' || (state.mode === 'explorer-filter' && isDir) ? '' : 'Enter',
      primary: state.mode !== 'quick-switch' && !(state.mode === 'explorer-filter' && isDir),
      run: () => call('quick.fileAction', { action: 'open', path }),
      hideAfter: true,
    });
    if (isDir) {
      entries.push({
        id: 'searchInside',
        label: '在此目录内搜索文件',
        run: () => {
          state.mode = 'launcher';
          state.scopedFileDir = path;
          state.category = 'file';
          state.query = '';
          input.value = '';
          state.selectedIndex = 0;
          updatePlaceholderForMode();
          render({ resetScroll: true });
          input.focus();
        },
        hideAfter: false,
      });
    }
    if (state.mode === 'explorer-filter' && state.explorerHwnd) {
      entries.push({
        id: 'selectInExplorer',
        label: `在${fileMgr}中选中此项`,
        hint: isMac ? '⌘+Enter' : 'Ctrl+Enter',
        run: () => call('quick.fileAction', { action: 'selectInExplorer', path, targetHwnd: state.explorerHwnd }),
        hideAfter: true,
      });
    } else {
      entries.push({
        id: 'reveal',
        label: isMac ? '在访达中显示' : '在资源管理器中定位',
        run: () => call('quick.fileAction', { action: 'reveal', path }),
        hideAfter: true,
      });
    }
    entries.push({
      id: 'openTerminal',
      label: isDir ? '在终端打开此目录' : '在终端打开所在目录',
      run: () => call('quick.fileAction', { action: 'openTerminal', path }),
      hideAfter: true,
    });
    for (const ed of (state.editors || []).slice(0, 2)) {
      if (isDir && !['vscode', 'cursor', 'antigravity', 'windsurf', 'trae', 'zed'].includes(ed.id)) continue;
      entries.push({
        id: `editor:${ed.id}`,
        label: `用 ${ed.name} 打开`,
        run: () => call('quick.fileAction', { action: 'openEditor', path, editorId: ed.id }),
        hideAfter: true,
      });
    }
    pushSep();
    entries.push({
      id: 'copyFile',
      label: isDir ? '复制文件夹' : '复制文件',
      hint: isMac ? '⌘+C' : 'Ctrl+C',
      run: async () => {
        await call('quick.fileAction', { action: 'copyFile', path });
        showToast(`已复制「${item.title}」`);
      },
      hideAfter: false,
    });
    entries.push({
      id: 'copyPath',
      label: '复制完整路径',
      run: async () => {
        await call('quick.fileAction', { action: 'copyPath', path });
        showToast('已复制完整路径');
      },
      hideAfter: false,
    });
    pushSep();
    if (!isMac) {
      entries.push({
        id: 'contextMenu',
        label: '系统右键菜单…',
        run: () => call('quick.fileAction', { action: 'contextMenu', path }),
        hideAfter: false,
      });
    }
    entries.push({
      id: 'moreActions',
      label: '更多动作…',
      hint: '→',
      run: () => {
        openActionMenu(item);
      },
      hideAfter: false,
    });
    pushSep();
    entries.push({
      id: 'recycle',
      label: `移至${trashName}`,
      danger: true,
      confirm: true,
      run: async () => {
        await call('quick.fileAction', { action: 'recycle', path });
        state.fileResults = state.fileResults.filter((f) => f.path !== path);
        state.explorerItems = state.explorerItems.filter((f) => f.path !== path);
        showToast(`已移至${trashName}：${item.title}`);
        render({ resetScroll: false, skipFileSchedule: true });
      },
      hideAfter: false,
    });
    return entries;
  }

  if (item.category === 'app') {
    const isMac = state.platform === 'darwin';
    const app = item.data || {};
    const targetPath = app.targetPath || '';
    const revealPath = targetPath || app.sourcePath || '';
    entries.push({
      id: 'launch',
      label: isSystemApp(app) ? '打开' : '启动应用',
      hint: 'Enter',
      primary: true,
      run: () => launchAppEntry(item, false),
      hideAfter: false, // launchAppEntry handles hide
    });
    if (!isMac && canRunAppAsAdmin(app)) {
      entries.push({
        id: 'launchAdmin',
        label: '以管理员身份运行',
        run: () => launchAppEntry(item, true),
        hideAfter: false,
      });
    }
    if (revealPath || targetPath) {
      pushSep();
    }
    if (revealPath) {
      entries.push({
        id: 'revealApp',
        label: isMac ? '在访达中显示应用' : '打开应用所在位置',
        run: () => call('quick.fileAction', { action: 'reveal', path: revealPath }),
        hideAfter: true,
      });
    }
    if (targetPath) {
      entries.push({
        id: 'copyAppPath',
        label: '复制程序路径',
        run: async () => {
          await call('quick.fileAction', { action: 'copyPath', path: targetPath });
          showToast('已复制程序路径');
        },
        hideAfter: false,
      });
      entries.push({
        id: 'appProperties',
        label: isMac ? '显示简介' : '属性',
        run: () => call('quick.fileAction', { action: 'properties', path: targetPath }),
        hideAfter: true,
      });
    }
    pushSep();
    showDetailItem();
    return entries;
  }

  if (item.category === 'favorite' || item.category === 'direct') {
    const urlStr = item.category === 'favorite' ? (item.data?.url || '') : (item.data?.url || item.subtitle || '');
    entries.push({
      id: 'openWeb',
      label: '打开网页 ↗',
      hint: 'Enter',
      primary: true,
      run: () => openWebEntry(item),
      hideAfter: false,
    });
    if (urlStr) {
      entries.push({
        id: 'copyUrl',
        label: '复制链接',
        hint: 'Ctrl+C',
        run: () => {
          recordUse(item.key);
          return copyPlain(urlStr, '链接');
        },
        hideAfter: false,
      });
    }
    if (item.category === 'favorite') {
      pushSep();
      showDetailItem();
      entries.push({
        id: 'openMainFav',
        label: '在主窗口编辑',
        run: () => openMainFor(item),
        hideAfter: false,
      });
    }
    return entries;
  }

  if (item.category === 'config') {
    const cfg = item.data || {};
    if (isWebItem(item)) {
      entries.push({
        id: 'openCfgWeb',
        label: '打开网页 ↗',
        hint: 'Enter',
        primary: true,
        run: () => openWebEntry(item),
        hideAfter: false,
      });
    }
    showDetailItem();
    pushSep();
    if (cfg.address) {
      entries.push({
        id: 'copyCfgAddr',
        label: '复制连接地址',
        hint: isWebItem(item) ? '' : 'Ctrl+C',
        run: () => {
          recordUse(item.key);
          return copyPlain(cfg.address, '连接地址');
        },
        hideAfter: false,
      });
    }
    if (cfg.username) {
      entries.push({
        id: 'copyCfgUser',
        label: '复制用户名',
        run: () => {
          recordUse(item.key);
          return copyPlain(cfg.username, '用户名');
        },
        hideAfter: false,
      });
    }
    if (cfg.hasSecret) {
      entries.push({
        id: 'copyCfgSecret',
        label: '复制密码',
        run: () => {
          recordUse(item.key);
          return copySecret(cfg.id, '', '密码');
        },
        hideAfter: false,
      });
    }
    entries.push({
      id: 'copyCfgRef',
      label: '复制 AI 引用',
      run: async () => {
        recordUse(item.key);
        await call('config.copy', { id: cfg.id });
        showToast('已复制无秘密 AI 引用');
      },
      hideAfter: false,
    });
    pushSep();
    entries.push({
      id: 'openMainCfg',
      label: '在主窗口查看',
      run: () => openMainFor(item),
      hideAfter: false,
    });
    return entries;
  }

  if (item.category === 'middleware') {
    const busy = state.busyMiddleware.has(item.key);
    if (item.isScene) {
      entries.push({
        id: 'sceneStart',
        label: busy ? '执行中…' : '启动场景',
        primary: true,
        disabled: busy,
        run: () => controlMiddleware(item, 'start'),
        hideAfter: false,
      });
      entries.push({
        id: 'sceneStop',
        label: '停止场景',
        danger: true,
        disabled: busy,
        run: () => controlMiddleware(item, 'stop'),
        hideAfter: false,
      });
      pushSep();
      showDetailItem();
      entries.push({
        id: 'openMainScene',
        label: '在主窗口管理',
        run: () => openMainFor(item),
        hideAfter: false,
      });
      return entries;
    }
    const mw = item.data || {};
    const running = mw.status === 'running';
    if (running) {
      entries.push({
        id: 'mwRestart',
        label: busy ? '处理中…' : '重启中间件',
        primary: true,
        disabled: busy,
        run: () => controlMiddleware(item, 'restart'),
        hideAfter: false,
      });
      entries.push({
        id: 'mwStop',
        label: '停止中间件',
        danger: true,
        disabled: busy,
        run: () => controlMiddleware(item, 'stop'),
        hideAfter: false,
      });
    } else {
      entries.push({
        id: 'mwStart',
        label: busy ? '启动中…' : '启动中间件',
        primary: true,
        disabled: busy,
        run: () => controlMiddleware(item, 'start'),
        hideAfter: false,
      });
    }
    pushSep();
    if (Array.isArray(mw.ports) && mw.ports.length) {
      entries.push({
        id: 'copyMwPorts',
        label: '复制监听端口',
        run: () => copyPlain(mw.ports.join(', '), '端口'),
        hideAfter: false,
      });
    }
    const srcText = mw.service || mw.executable;
    if (srcText) {
      entries.push({
        id: 'copyMwSource',
        label: mw.mode === 'service' ? '复制服务名' : '复制程序路径',
        run: () => copyPlain(srcText, mw.mode === 'service' ? '服务名' : '程序路径'),
        hideAfter: false,
      });
    }
    showDetailItem();
    entries.push({
      id: 'openMainMw',
      label: '在主窗口定位',
      run: () => openMainFor(item),
      hideAfter: false,
    });
    return entries;
  }

  if (item.category === 'env') {
    const env = item.data || {};
    entries.push({
      id: 'copyEnvVal',
      label: '复制变量值',
      hint: 'Ctrl+C',
      primary: true,
      run: () => {
        recordUse(item.key);
        return copyPlain(env.value || '', '变量值');
      },
      hideAfter: false,
    });
    entries.push({
      id: 'copyEnvName',
      label: '复制变量名',
      run: () => {
        recordUse(item.key);
        return copyPlain(env.name || '', '变量名');
      },
      hideAfter: false,
    });
    entries.push({
      id: 'copyEnvPair',
      label: '复制 KEY=VALUE',
      run: () => {
        recordUse(item.key);
        return copyPlain(`${env.name || ''}=${env.value || ''}`, 'KEY=VALUE');
      },
      hideAfter: false,
    });
    pushSep();
    showDetailItem();
    entries.push({
      id: 'openMainEnv',
      label: '在主窗口编辑',
      run: () => openMainFor(item),
      hideAfter: false,
    });
    return entries;
  }

  return entries;
}

function positionContextMenu(x, y) {
  if (!state.ctxMenuOpen || ctxMenu.hidden) return;
  const pad = 8;
  const vw = window.innerWidth;
  const vh = window.innerHeight;
  const mw = ctxMenu.offsetWidth || 220;
  const mh = Math.min(ctxMenu.scrollHeight || 200, vh - pad * 2);
  let left = x;
  let top = y;
  if (left + mw > vw - pad) {
    left = Math.max(pad, x - mw);
  }
  if (top + mh > vh - pad) {
    top = Math.max(pad, y - mh);
  }
  left = Math.max(pad, Math.min(left, vw - mw - pad));
  top = Math.max(pad, Math.min(top, vh - mh - pad));
  ctxMenu.style.left = `${Math.round(left)}px`;
  ctxMenu.style.top = `${Math.round(top)}px`;
}

function renderContextMenuItems() {
  const item = state.ctxMenuItem;
  if (!item) return;
  const batch = isFileItem(item) ? getBatchSelectedFileItems(item) : [];
  const headerText = batch.length > 1 ? `批量操作 · 已选 ${batch.length} 项` : item.title;
  const nodes = [
    h('div', { className: 'ctx-menu-header', title: headerText }, headerText),
  ];
  state.ctxMenuEntries.forEach((entry, idx) => {
    if (entry.sep) {
      nodes.push(h('div', { className: 'ctx-menu-sep', role: 'separator' }));
      return;
    }
    const confirming = entry.confirm && state.ctxMenuConfirmId === entry.id;
    const cls = [
      'ctx-menu-item',
      entry.primary ? 'primary' : '',
      entry.danger ? 'danger' : '',
      confirming ? 'confirming' : '',
      idx === state.ctxMenuSelectedIndex ? 'active' : '',
    ].filter(Boolean).join(' ');
    nodes.push(h('button', {
      type: 'button',
      className: cls,
      role: 'menuitem',
      disabled: Boolean(entry.disabled),
      onMouseEnter: (e) => {
        if (entry.disabled) return;
        state.ctxMenuSelectedIndex = idx;
        ctxMenu.querySelectorAll('.ctx-menu-item.active').forEach((el) => el.classList.remove('active'));
        e.currentTarget.classList.add('active');
      },
      onClick: (e) => {
        e.stopPropagation();
        void executeContextMenuEntry(entry);
      },
    },
      h('span', { className: 'ctx-menu-label' }, confirming ? `再次点击确认${entry.label}` : entry.label),
      entry.hint && !confirming ? h('span', { className: 'ctx-menu-hint' }, entry.hint) : null,
    ));
  });
  ctxMenu.replaceChildren(...nodes);
  const activeBtn = ctxMenu.querySelector('.ctx-menu-item.active');
  if (activeBtn) activeBtn.scrollIntoView({ block: 'nearest' });
}

async function executeContextMenuEntry(entry) {
  if (!entry || entry.sep || entry.disabled) return;
  if (entry.confirm && state.ctxMenuConfirmId !== entry.id) {
    state.ctxMenuConfirmId = entry.id;
    renderContextMenuItems();
    return;
  }
  const targetItem = state.ctxMenuItem;
  closeContextMenu(false);
  if (targetItem && !entry.skipRecordUse && !entry.danger) {
    recordUse(targetItem.key);
  }
  try {
    await entry.run();
    if (entry.hideAfter) {
      requestHide();
    }
  } catch (err) {
    showToast(err?.message || '操作失败', true);
  }
}

function appendUsageAndExcludeMenuEntries(entries, item) {
  if (!item || item.category === 'direct') return;
  const normKey = normalizeUsageKey(item.key);
  const stat = state.usage[normKey] || state.usage[item.key];
  const hasUsage = Boolean(stat && stat.count > 0);
  const isFile = item.category === 'file';
  const file = isFile ? (item.data || {}) : null;
  const excludeDir = isFile ? String(file.isDir ? (file.path || '') : (file.dir || '')).trim() : '';
  const canExclude = Boolean(excludeDir && excludeDir.length > 3 && !excludeDir.startsWith('\\\\'));
  if (!hasUsage && !canExclude) return;

  if (entries.length && !entries[entries.length - 1].sep) {
    entries.push({ sep: true });
  }
  if (hasUsage) {
    entries.push({
      id: 'resetUsage',
      label: `重置常用权重（已用 ${stat.count} 次）`,
      skipRecordUse: true,
      run: async () => {
        await call('quick.resetUse', { key: item.key });
        delete state.usage[normKey];
        delete state.usage[item.key];
        if (isFile) {
          state.recentFiles = state.recentFiles.filter((f) => normalizeUsageKey(`file:${f.path}`) !== normKey);
        }
        showToast(`已重置「${item.title}」的常用权重`);
        render({ resetScroll: false, skipFileSchedule: true });
      },
      hideAfter: false,
    });
  }
  if (canExclude) {
    const dirBase = excludeDir.replace(/[\\/]+$/, '').split(/[\\/]/).pop() || excludeDir;
    entries.push({
      id: 'excludeDir',
      label: file.isDir ? '排除此目录（不再搜索）' : '排除所在目录（不再搜索）',
      skipRecordUse: true,
      run: async () => {
        await call('quick.excludeDir', { dir: excludeDir });
        const pref = `${excludeDir.replace(/[\\/]+$/, '').toLowerCase()}\\`;
        const lowDir = excludeDir.replace(/[\\/]+$/, '').toLowerCase();
        const notExcluded = (f) => {
          const p = String(f.path || '').replace(/[\\/]+$/, '').toLowerCase();
          return p !== lowDir && !p.startsWith(pref);
        };
        state.fileResults = state.fileResults.filter(notExcluded);
        state.recentFiles = state.recentFiles.filter(notExcluded);
        showToast(`已将「${dirBase}」加入排除目录`);
        render({ resetScroll: false, skipFileSchedule: true });
      },
      hideAfter: false,
    });
  }
}

function openContextMenu(item, clientX, clientY) {
  const entries = buildContextMenuEntries(item);
  const batch = isFileItem(item) ? getBatchSelectedFileItems(item) : [];
  if (batch.length <= 1) {
    appendUsageAndExcludeMenuEntries(entries, item);
  }
  while (entries.length && entries[entries.length - 1].sep) {
    entries.pop();
  }
  if (!entries.length) {
    closeContextMenu(false);
    return;
  }
  state.ctxMenuOpen = true;
  state.ctxMenuItem = item;
  state.ctxMenuEntries = entries;
  state.ctxMenuSelectedIndex = entries.findIndex((e) => !e.sep && !e.disabled);
  state.ctxMenuConfirmId = '';
  state.ctxMenuAnchorX = clientX;
  state.ctxMenuAnchorY = clientY;
  renderContextMenuItems();
  ctxMenu.hidden = false;

  const naturalH = ctxMenu.scrollHeight;
  if (naturalH + 24 > window.innerHeight && window.innerHeight < MAX_EXPANDED_HEIGHT) {
    state.ctxMenuMinHeight = Math.min(MAX_EXPANDED_HEIGHT, Math.ceil(naturalH + 28));
    scheduleWindowResize(true);
    setTimeout(() => positionContextMenu(state.ctxMenuAnchorX, state.ctxMenuAnchorY), 35);
  } else {
    state.ctxMenuMinHeight = 0;
  }
  positionContextMenu(clientX, clientY);
}

function closeContextMenu(refocusInput = false) {
  if (!state.ctxMenuOpen && ctxMenu.hidden) return;
  const hadExtraHeight = state.ctxMenuMinHeight > 0;
  state.ctxMenuOpen = false;
  state.ctxMenuItem = null;
  state.ctxMenuEntries = [];
  state.ctxMenuSelectedIndex = -1;
  state.ctxMenuConfirmId = '';
  state.ctxMenuMinHeight = 0;
  ctxMenu.hidden = true;
  ctxMenu.replaceChildren();
  if (hadExtraHeight && !dropdown.hidden) {
    scheduleWindowResize(true);
  }
  if (refocusInput) {
    input.focus();
  }
}

document.addEventListener('contextmenu', (e) => {
  // 允许在顶部搜索框内使用系统右键（复制/粘贴），其余区域禁止弹出 WebView2 浏览器菜单
  if (e.target === input) return;
  e.preventDefault();
  if (state.ctxMenuOpen && !ctxMenu.contains(e.target)) {
    closeContextMenu(false);
  }
});

document.addEventListener('pointerdown', (e) => {
  if (!state.ctxMenuOpen || ctxMenu.contains(e.target)) return;
  if (e.button === 2 && e.target?.closest?.('.result-item')) return;
  closeContextMenu(false);
}, true);

window.addEventListener('blur', () => {
  if (state.ctxMenuOpen) closeContextMenu(false);
});

window.addEventListener('resize', () => {
  if (state.ctxMenuOpen) {
    positionContextMenu(state.ctxMenuAnchorX, state.ctxMenuAnchorY);
  }
});

// --- 文件对话框底部自动贴靠栏（不抢焦点、点击即跳、聚焦即展开搜索） ---

function expandDialogDockToQuickSwitch(initialText = '') {
  if (state.mode !== 'dialog-dock') return;
  const gen = state.sessionGen;
  state.mode = 'quick-switch';
  state.autoSyncedDir = '';
  card.classList.remove('is-dialog-dock');
  dockChips.hidden = true;
  dockChips.replaceChildren();
  state.query = initialText;
  if (input.value !== initialText) {
    input.value = initialText;
  }
  state.selectedIndex = 0;
  updatePlaceholderForMode();
  const estCount = Math.max(state.quickSwitchFolders.length + state.quickSwitchPriorityDirs.length, 2);
  const estH = Math.min(380, estimateExpandedHeight(estCount, false));
  state.expandSeq++;
  state.lastW = QUICK_SWITCH_WIDTH;
  state.lastH = estH;
  void call('quick.expandDialogDock', { width: QUICK_SWITCH_WIDTH, height: estH, gen })
    .then((res) => {
      if (state.sessionGen !== gen || state.mode !== 'quick-switch') return;
      if (typeof res?.maxHeight === 'number' && res.maxHeight >= 220) {
        state.maxExpandedHeight = res.maxHeight;
      }
      state.lastW = QUICK_SWITCH_WIDTH;
      state.lastH = Math.min(estH, currentMaxExpandedHeight());
      dropdown.hidden = false;
      render({ resetScroll: false });
      requestAnimationFrame(() => {
        if (state.sessionGen !== gen || state.mode !== 'quick-switch') return;
        scheduleWindowResize(true);
      });
    })
    .catch(() => {
      if (state.sessionGen !== gen || state.mode !== 'quick-switch') return;
      dropdown.hidden = false;
      render({ resetScroll: false });
    });
  if (document.activeElement !== input) {
    input.focus();
  }
  const len = input.value.length;
  try { input.setSelectionRange(len, len); } catch {}
}

input.addEventListener('focus', () => {
  if (state.mode === 'dialog-dock') {
    expandDialogDockToQuickSwitch(input.value || '');
  }
});

$('search-bar')?.addEventListener('pointerdown', (e) => {
  if (state.mode === 'dialog-dock' && e.button === 0 && e.target !== input) {
    e.preventDefault();
    expandDialogDockToQuickSwitch(input.value || '');
  }
});

$('search-bar')?.addEventListener('click', (e) => {
  if (state.mode === 'dialog-dock' && e.target !== input) {
    expandDialogDockToQuickSwitch(input.value || '');
  }
});

function renderDockChips() {
  if (state.mode !== 'dialog-dock') {
    dockChips.hidden = true;
    dockChips.replaceChildren();
    return;
  }
  const nodes = [];
  if (state.autoSyncedDir) {
    const base = state.autoSyncedDir.replace(/[\\/]+$/, '').split(/[\\/]/).pop() || state.autoSyncedDir;
    nodes.push(h('span', { className: 'dock-sync-badge', title: `已自动同步：${state.autoSyncedDir}` }, `已同步 · ${base}`));
  }
  nodes.push(h('span', { className: 'dock-shortcut-hint' }, h('kbd', {}, 'Ctrl+G')));
  dockChips.hidden = false;
  dockChips.replaceChildren(...nodes);
}
