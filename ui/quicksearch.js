import { matchWithHighlights, renderHighlighted } from './pinyin.js';
import { isWebAddress, safeFavicon, siteAvatarSpec, siteHostInfo } from './components.js';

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

const FILE_SEARCH_DEBOUNCE_MS = 85;

const SENSITIVE_ENV_RE = /(?:^|_)(?:KEY|TOKEN|SECRET|PASSWORD|PASSWD|PWD|CREDENTIAL|AUTH|COOKIE|PRIVATE|ACCESS_KEY|API_KEY)(?:$|_)/i;

const COMPACT_WIDTH = 700;
const EXPLORER_FILTER_WIDTH = 520;
const QUICK_SWITCH_WIDTH = 620;
const DETAIL_WIDTH = 860;
const COMPACT_HEIGHT = 68;
const MAX_EXPANDED_HEIGHT = 560;
const INITIAL_RENDER_ROWS = 24;
const RENDER_CHUNK_ROWS = 24;
const MAX_RENDER_ROWS = 100;
const SHRINK_DEBOUNCE_MS = 260;

const $ = (id) => document.getElementById(id);
const card = $('launcher-card');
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
const footerKeys = $('footer-keys');
const resultSummary = $('result-summary');
const ctxMenu = $('ctx-menu');
const toastEl = $('toast');

const DEFAULT_PLACEHOLDER = '搜索应用、文件、配置、中间件、环境变量、收藏（a/l/c/m/e/f + 空格）';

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
  faviconEpoch: -1,
  faviconReqSeq: 0,
  appIconCache: new Map(), // appId -> safe data URL (bounded)
  appIconMissing: new Set(), // appIds whose shell icon extraction returned empty
  appIconPending: new Set(),
  appIconReqSeq: 0,
  appsEnabled: true,
  filesEnabled: true,
  everythingStatus: { available: false, installed: false, instance: '', label: '' },
  everythingBusy: false,
  everythingBusyLabel: '',
  fileResults: [],
  fileTotal: 0,
  fileHasMore: false,
  fileQuery: '',
  fileLimit: 0,
  fileLoading: false,
  fileLoadingMore: false,
  fileError: '',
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
  closeContextMenu(false);
  dragCandidate = null;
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
  input.value = '';
  input.placeholder = DEFAULT_PLACEHOLDER;
  clearBtn.hidden = true;
  prefixBadge.hidden = true;
  modeStrip.hidden = true;
  modeStrip.replaceChildren();
  filterStrip.hidden = false;
  dropdown.hidden = true;
  resultListInner.replaceChildren();
  renderDetail(null);
  toastEl.hidden = true;
}

function requestHide() {
  const gen = state.sessionGen;
  void call('quick.hide', { gen }).catch(() => {});
}

function applyAppearance(settings) {
  if (!settings || typeof settings !== 'object') return;
  const root = document.documentElement;
  const themes = [
    'system', 'light', 'dark', 'midnight', 'forest', 'violet', 'sand',
    'obsidian', 'nord', 'tokyo', 'rosepine', 'ember', 'ocean',
    'mint', 'sakura', 'slate', 'lavender',
  ];
  root.dataset.theme = themes.includes(settings.theme) ? settings.theme : 'dark';
  const transparency = Number.isFinite(settings.glassTransparency)
    ? Math.min(100, Math.max(0, settings.glassTransparency))
    : Number.isFinite(settings.glass) ? Math.min(100, Math.max(0, settings.glass)) : 36;
  const alpha = Math.max(0.36, Math.min(0.92, 0.88 - transparency * 0.005));
  root.style.setProperty('--glass-alpha', alpha.toFixed(2));
  const font = settings.font;
  root.style.fontFamily = font === 'mono'
    ? 'var(--mono)'
    : typeof font === 'string' && font !== 'system' && /^[\p{L}\p{N} ._-]{1,100}$/u.test(font)
      ? `"${font}", var(--sans)`
      : '';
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

function isFileItem(item) {
  return item?.category === 'file';
}

function hasDirectPrimaryAction(item) {
  return isWebItem(item) || isAppItem(item) || isFileItem(item);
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
    const box = h('div', { className: 'item-icon kind-app', 'aria-hidden': 'true' }, makeIconSVG('app'));
    const cached = state.appIconCache.get(item.id);
    if (cached) applyAppIconToIconBox(box, cached);
    return box;
  }
  if (isFileItem(item)) {
    const kind = item.data.isDir ? 'folder' : 'file';
    return h('div', { className: `item-icon kind-${kind}`, 'aria-hidden': 'true' }, makeIconSVG(kind));
  }
  return h('div', { className: `item-icon kind-${item.category}`, 'aria-hidden': 'true' }, makeIconSVG(item.category));
}

function applyAppIconToIconBox(box, dataURL) {
  const src = safeFavicon(dataURL);
  if (!src || !box) return;
  const img = h('img', {
    className: 'item-favicon',
    src,
    alt: '',
    decoding: 'async',
    onError: () => {
      box.classList.remove('has-icon');
      box.replaceChildren(makeIconSVG('app'));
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
  for (const item of items) {
    if (!isAppItem(item) || state.appIconCache.has(item.id) || state.appIconMissing.has(item.id) || state.appIconPending.has(item.id)) continue;
    state.appIconPending.add(item.id);
    ids.push(item.id);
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
          setBoundedMap(state.appIconCache, id, safe, 300);
          const itemKey = `app:${id}`;
          for (const row of resultListInner.querySelectorAll('.result-item')) {
            if (row.dataset.itemKey !== itemKey) continue;
            applyAppIconToIconBox(row.querySelector('.item-icon'), safe);
          }
          if (state.detailKey === itemKey) {
            const detailIcon = detailPaneInner.querySelector('.detail-title-with-icon .item-icon');
            if (detailIcon) applyAppIconToIconBox(detailIcon, safe);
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
    if (!state.faviconCache.has(cKey) && !missingByKey.has(item.key)) {
      missingByKey.set(item.key, cKey);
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
      for (const row of resultListInner.querySelectorAll('.result-item')) {
        if (row.dataset.itemKey !== key) continue;
        const iconBox = row.querySelector('.item-icon');
        const glowBox = row.querySelector('.result-item-glow');
        applyFaviconToIconBox(iconBox, safe, row.dataset.fallbackGlyph || '?', glowBox);
      }
      if (state.detailKey === key) {
        const detailIcon = detailPaneInner.querySelector('.detail-title-with-icon .item-icon');
        if (detailIcon) applyFaviconToIconBox(detailIcon, safe, detailIcon.dataset.fallbackGlyph || '?');
      }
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
        });
      })
      .catch(() => {});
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
  const idx = String(name || '').lastIndexOf('.');
  if (idx <= 0 || idx === name.length - 1) return '';
  const ext = name.slice(idx + 1).toUpperCase();
  return ext.length <= 8 ? ext : '';
}

function buildItems(snapshot) {
  const list = [];
  for (const app of snapshot.apps || []) {
    list.push({
      key: `app:${app.id}`,
      id: app.id,
      category: 'app',
      title: app.name,
      subtitle: app.targetPath || (app.kind === 'store' ? 'Windows 应用' : app.launch),
      extraFields: [app.keywords, app.targetPath, app.kind === 'store' ? '商店 应用 store' : '桌面 应用 app'].filter(Boolean),
      data: app,
    });
  }
  for (const fav of snapshot.favorites || []) {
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
    list.push({
      key: `middleware:${mw.id}`,
      id: mw.id,
      category: 'middleware',
      title: mw.name,
      subtitle: [mw.kind, mw.version, ports, mw.service || mw.executable].filter(Boolean).join(' · '),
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

function buildFileEntry(file, idx, text) {
  const sizeText = file.isDir ? '' : formatFileSize(file.size);
  const sub = [file.dir, sizeText].filter(Boolean).join(' · ');
  const key = `file:${file.path}`;
  const item = {
    key,
    id: file.path,
    category: 'file',
    title: file.name || file.path,
    subtitle: sub || file.path,
    extraFields: [file.path],
    data: file,
  };
  const titleHit = text ? matchWithHighlights(item.title, text) : { matched: false, score: 0, ranges: [] };
  const baseScore = Math.max(8, 36 - idx * 0.45);
  const exactBonus = titleHit.matched ? Math.min(24, titleHit.score * 0.25) : 0;
  return {
    item,
    score: baseScore + exactBonus + usageBoost(key),
    titleRanges: titleHit.matched ? titleHit.ranges : [],
    subRanges: [],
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
    wantFiles = Boolean(state.explorerRecursive && scopeDir && state.filesEnabled && state.everythingStatus?.available && text.length > 0);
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
    wantFiles = Boolean(state.filesEnabled && state.everythingStatus?.available && (text.length > 0 || scopeDir) && (activeCat === 'all' || activeCat === 'file'));
  }

  const cacheKey = `${scopeDir}|${text}`;
  if (!wantFiles) {
    if (state.fileResults.length || state.fileLoading || state.fileQuery || state.fileError) {
      state.fileSearchSeq++;
      state.fileResults = [];
      state.fileTotal = 0;
      state.fileHasMore = false;
      state.fileQuery = '';
      state.fileLimit = 0;
      state.fileLoading = false;
      state.fileLoadingMore = false;
      state.fileError = '';
    }
    return;
  }
  if (cacheKey === state.fileQuery && limit <= state.fileLimit && !state.fileError && !state.fileLoading) {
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
  state.fileSearchTimer = setTimeout(() => {
    state.fileSearchTimer = null;
    void call('quick.searchFiles', { query: text, offset: 0, limit, scopeDir })
      .then((res) => {
        if (seq !== state.fileSearchSeq) return;
        state.fileLoading = false;
        state.fileQuery = cacheKey;
        state.fileLimit = limit;
        if (res && res.available === false) {
          state.everythingStatus = { available: false, instance: res.instance || '', label: '未检测到 Everything 运行' };
          state.fileResults = [];
          state.fileTotal = 0;
          state.fileHasMore = false;
        } else {
          state.fileResults = Array.isArray(res?.items) ? res.items : [];
          state.fileTotal = typeof res?.total === 'number' ? res.total : state.fileResults.length;
          state.fileHasMore = Boolean(res?.hasMore) && state.fileResults.length < 300;
        }
        if (shouldShowDropdown()) render({ resetScroll: false, skipFileSchedule: true });
      })
      .catch((err) => {
        if (seq !== state.fileSearchSeq) return;
        state.fileLoading = false;
        state.fileError = err?.message || 'Everything 查询失败';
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

function looksLikeDirectURL(text) {
  const s = text.trim();
  if (!s || /\s/.test(s)) return null;
  if (/^https?:\/\/[^\s/$.?#].[^\s]*$/i.test(s)) return s;
  if (/^(localhost|127\.0\.0\.1|\[::1\])(?::\d+)?(?:[/?#].*)?$/i.test(s)) return `http://${s}`;
  if (/^(?:10|192\.168|172\.(?:1[6-9]|2\d|3[01]))(?:\.\d{1,3}){2,3}(?::\d+)?(?:[/?#].*)?$/.test(s)) return `http://${s}`;
  if (/^[a-z0-9-]+(?:\.[a-z0-9-]+)+(?::\d+)?(?:[/?#].*)?$/i.test(s) && /\.[a-z]{2,}(?::\d+)?(?:[/?#]|$)/i.test(s)) return `https://${s}`;
  return null;
}

function usageBoost(key) {
  const stat = state.usage[key];
  if (!stat || !stat.count) return 0;
  const countBonus = Math.min(28, Math.log2(stat.count + 1) * 9);
  const ageHours = Math.max(0, (Date.now() / 1000 - (stat.lastUsed || 0)) / 3600);
  const recencyBonus = ageHours < 24 ? 10 : ageHours < 168 ? 5 : 1;
  return countBonus + recencyBonus;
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
        label: isDir ? '跳转到当前文件对话框' : '在当前文件对话框中选中',
        sub: state.activeDialog.title || '打开/保存对话框',
        hint: 'Ctrl+G',
        run: () => call('quick.fileAction', { action: 'navigateDialog', path, targetHwnd: state.activeDialog.hwnd }),
        hideAfter: true,
      });
    }
    if (state.mode === 'explorer-filter' && isDir && state.explorerHwnd) {
      actions.push({
        id: 'navigateExplorer',
        label: '在当前资源管理器进入目录',
        sub: path,
        hint: 'Enter',
        run: () => call('quick.fileAction', { action: 'navigateExplorer', path, targetHwnd: state.explorerHwnd }),
        hideAfter: true,
      });
    }
    actions.push({
      id: 'open',
      label: isDir ? '打开文件夹' : '打开文件',
      sub: path,
      hint: 'Enter',
      run: () => call('quick.fileAction', { action: 'open', path }),
      hideAfter: true,
    });
    if (state.mode === 'explorer-filter' && state.explorerHwnd) {
      actions.push({
        id: 'selectInExplorer',
        label: '在资源管理器中选中此项',
        sub: item.title,
        hint: 'Ctrl+Enter',
        run: () => call('quick.fileAction', { action: 'selectInExplorer', path, targetHwnd: state.explorerHwnd }),
        hideAfter: true,
      });
    } else {
      actions.push({
        id: 'reveal',
        label: '在资源管理器中定位',
        sub: file.dir || path,
        run: () => call('quick.fileAction', { action: 'reveal', path }),
        hideAfter: true,
      });
    }
    if (isDir) {
      actions.push({
        id: 'searchInside',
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
      label: isDir ? '在终端打开此目录' : '在终端打开所在目录',
      sub: 'Windows Terminal / PowerShell',
      run: () => call('quick.fileAction', { action: 'openTerminal', path }),
      hideAfter: true,
    });
    for (const ed of state.editors || []) {
      if (isDir && !['vscode', 'cursor', 'antigravity', 'windsurf', 'trae'].includes(ed.id)) continue;
      actions.push({
        id: `editor:${ed.id}`,
        label: `用 ${ed.name} 打开`,
        sub: ed.path,
        run: () => call('quick.fileAction', { action: 'openEditor', path, editorId: ed.id }),
        hideAfter: true,
      });
    }
    if (!isDir) {
      actions.push({
        id: 'openWith',
        label: '打开方式…',
        sub: '选择其他本机应用打开',
        run: () => call('quick.fileAction', { action: 'openWith', path }),
        hideAfter: true,
      });
    }
    actions.push({
      id: 'copyFile',
      label: isDir ? '复制文件夹' : '复制文件（可直接粘贴发送）',
      sub: 'CF_HDROP 文件句柄 + 路径',
      hint: 'Ctrl+C',
      run: async () => {
        await call('quick.fileAction', { action: 'copyFile', path });
        showToast(`已复制「${item.title}」`);
      },
      hideAfter: false,
    });
    actions.push({
      id: 'copyPath',
      label: '复制完整路径',
      sub: path,
      run: async () => {
        await call('quick.fileAction', { action: 'copyPath', path });
        showToast('已复制完整路径');
      },
      hideAfter: false,
    });
    actions.push({
      id: 'copyName',
      label: '复制名称',
      sub: item.title,
      run: async () => {
        await call('quick.fileAction', { action: 'copyName', path });
        showToast('已复制名称');
      },
      hideAfter: false,
    });
    if (file.dir) {
      actions.push({
        id: 'copyDir',
        label: '复制所在目录路径',
        sub: file.dir,
        run: async () => {
          await call('quick.fileAction', { action: 'copyDir', path });
          showToast('已复制所在目录路径');
        },
        hideAfter: false,
      });
    }
    actions.push({
      id: 'contextMenu',
      label: '系统右键菜单',
      sub: '含压缩、Git 等全部资源管理器扩展',
      run: () => call('quick.fileAction', { action: 'contextMenu', path }),
      hideAfter: false, // backend hides quickWindow right before TrackPopupMenuEx
    });
    actions.push({
      id: 'properties',
      label: '属性',
      sub: '打开系统文件属性窗口',
      run: () => call('quick.fileAction', { action: 'properties', path }),
      hideAfter: true,
    });
    actions.push({
      id: 'recycle',
      label: '移至回收站',
      sub: '安全删除到系统回收站（可还原）',
      danger: true,
      confirm: true,
      run: async () => {
        await call('quick.fileAction', { action: 'recycle', path });
        state.fileResults = state.fileResults.filter((f) => f.path !== path);
        state.explorerItems = state.explorerItems.filter((f) => f.path !== path);
        showToast(`已移至回收站：${item.title}`);
        closeActionMenu(true);
      },
      hideAfter: false,
    });
    return actions;
  }

  if (item.category === 'app') {
    const app = item.data || {};
    const targetPath = app.targetPath || '';
    const isShellApp = String(app.launch || '').toLowerCase().startsWith('shell:');
    actions.push({
      id: 'launch',
      label: '启动应用',
      sub: item.title,
      hint: 'Enter',
      run: () => call('quick.launchApp', { id: item.id, asAdmin: false }),
      hideAfter: true,
    });
    if (!isShellApp) {
      actions.push({
        id: 'launchAdmin',
        label: '以管理员身份运行',
        sub: targetPath || app.launch,
        run: () => call('quick.launchApp', { id: item.id, asAdmin: true }),
        hideAfter: true,
      });
    }
    if (targetPath) {
      actions.push({
        id: 'revealApp',
        label: '打开应用所在位置',
        sub: targetPath,
        run: () => call('quick.fileAction', { action: 'reveal', path: targetPath }),
        hideAfter: true,
      });
      actions.push({
        id: 'copyAppPath',
        label: '复制程序路径',
        sub: targetPath,
        run: async () => {
          await call('quick.fileAction', { action: 'copyPath', path: targetPath });
          showToast('已复制程序路径');
        },
        hideAfter: false,
      });
      actions.push({
        id: 'appProperties',
        label: '属性',
        sub: '打开程序文件属性',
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
    showToast('再次按回车或点击确认移至回收站');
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
    input.placeholder = '搜索目录快速跳转…';
  } else if (state.mode === 'explorer-filter') {
    input.placeholder = state.explorerRecursive ? '在当前目录及子目录中搜索…' : '输入关键词或拼音筛选当前文件夹…';
  } else if (state.mode === 'quick-switch') {
    input.placeholder = '选择资源管理器窗口 / 常用目录，或输入拼音搜任意目录…';
  } else if (state.scopedFileDir) {
    input.placeholder = `在「${state.scopedFileDir}」中搜索文件…`;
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
  render({ resetScroll: true, skipFileSchedule: true });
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
    showToast(err?.message || '读取对话框上下文失败', true);
    render({ resetScroll: true, skipFileSchedule: true });
  }
}

function computeExplorerFilterMatches() {
  const text = state.query.trim();
  if (state.explorerRecursive && text) {
    const cacheKey = `${state.explorerDir}|${text}`;
    const items = state.fileQuery === cacheKey ? state.fileResults : [];
    return items.map((f, idx) => buildFileEntry(f, idx, text));
  }
  const entries = [];
  for (let i = 0; i < state.explorerItems.length; i++) {
    const f = state.explorerItems[i];
    if (!text) {
      const entry = buildFileEntry(f, i, '');
      entries.push({ ...entry, score: (f.isDir ? 40 : 20) - i * 0.01 });
      continue;
    }
    // Match filename ONCE before constructing row item objects so large
    // folders (2,000+ entries) stay single-pass and allocation-light.
    const hit = matchWithHighlights(f.name, text);
    if (!hit.matched) continue;
    const entry = buildFileEntry(f, i, '');
    entries.push({
      item: entry.item,
      score: hit.score + (f.isDir ? 8 : 0) + usageBoost(entry.item.key),
      titleRanges: hit.ranges,
      subRanges: [],
    });
  }
  if (text) {
    entries.sort((a, b) => b.score - a.score || a.item.title.localeCompare(b.item.title, 'zh-CN'));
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
      out.push({ item, score: baseBoost + usageBoost(item.key), titleRanges: [], subRanges: [] });
      return;
    }
    const tHit = matchWithHighlights(title, text);
    const pHit = matchWithHighlights(path, text);
    if (tHit.matched || pHit.matched) {
      seen.add(lowKey);
      out.push({
        item,
        score: baseBoost + (tHit.matched ? tHit.score + 30 : pHit.score) + usageBoost(item.key),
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
  if (!text && !prefix && !state.scopedFileDir) {
    return { prefix, text, activeCat, counts, entries: [] };
  }

  const scopeKey = `${state.scopedFileDir || ''}|${text}`;
  if (state.scopedFileDir) {
    const fileEntries = state.fileQuery === scopeKey ? state.fileResults.map((f, idx) => buildFileEntry(f, idx, text)) : [];
    counts.file = state.fileTotal > fileEntries.length ? state.fileTotal : fileEntries.length;
    counts.all = counts.file;
    return { prefix: null, text, activeCat: 'file', counts, entries: fileEntries };
  }

  const allMatched = [];
  for (const item of state.items) {
    if (!text) {
      const entry = { item, score: 10 + usageBoost(item.key), titleRanges: [], subRanges: [] };
      counts.all++;
      if (item.category in counts) counts[item.category]++;
      if (activeCat === 'all' || item.category === activeCat) allMatched.push(entry);
      continue;
    }
    const titleHit = matchWithHighlights(item.title, text);
    const subHit = item.category === 'env' && item.data.protected
      ? { matched: false, score: 0, ranges: [] }
      : matchWithHighlights(item.subtitle, text);
    let bestScore = 0;
    if (titleHit.matched) {
      bestScore = titleHit.score + (item.category === 'app' ? 45 : 40);
    } else if (subHit.matched) {
      bestScore = subHit.score + 10;
    } else {
      for (const f of item.extraFields) {
        const res = matchWithHighlights(f, text);
        if (res.matched) bestScore = Math.max(bestScore, res.score);
      }
      if (bestScore === 0 && text.includes(' ')) {
        const combined = [item.title, ...item.extraFields].join(' ');
        const cross = matchWithHighlights(combined, text);
        if (cross.matched) bestScore = Math.max(25, cross.score - 5);
      }
    }
    if (bestScore > 0) {
      counts.all++;
      if (item.category in counts) counts[item.category]++;
      if (activeCat === 'all' || item.category === activeCat) {
        allMatched.push({
          item,
          score: bestScore + usageBoost(item.key),
          titleRanges: titleHit.matched ? titleHit.ranges : [],
          subRanges: subHit.matched ? subHit.ranges : [],
        });
      }
    }
  }

  if (text && state.fileQuery === scopeKey && state.fileResults.length) {
    counts.file = state.fileTotal > state.fileResults.length ? state.fileTotal : state.fileResults.length;
    counts.all += state.fileResults.length;
    if (activeCat === 'file') {
      // Preserve Everything native / priority-ranked ordering in the dedicated file tab.
      const fileEntries = state.fileResults.map((f, idx) => buildFileEntry(f, idx, text));
      return { prefix, text, activeCat, counts, entries: fileEntries };
    }
    if (activeCat === 'all') {
      state.fileResults.forEach((f, idx) => {
        allMatched.push(buildFileEntry(f, idx, text));
      });
    }
  }

  allMatched.sort((a, b) => b.score - a.score || a.item.title.localeCompare(b.item.title, 'zh-CN'));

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

function makeIconSVG(category) {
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
    addPath('M8 2.3a5.7 5.7 0 1 0 0 11.4a5.7 5.7 0 1 0 0-11.4zM2.6 8h10.8');
  }
  return svg;
}

function makeBadges(item) {
  const nodes = [];
  const pill = (text, cls = '') => h('span', { className: cls ? `pill ${cls}` : 'pill' }, text);
  if (item.category === 'app') {
    nodes.push(pill(item.data.kind === 'store' ? '商店应用' : '应用', 'web'));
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
  if (item.category === 'app') return { text: item.data.targetPath || item.title, label: item.data.targetPath ? '路径' : '名称' };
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

function recordUse(key) {
  if (!key || key.startsWith('direct:')) return;
  const cur = state.usage[key] || { count: 0, lastUsed: 0 };
  state.usage[key] = { count: cur.count + 1, lastUsed: Math.floor(Date.now() / 1000) };
  void call('quick.recordUse', { key }).catch(() => {});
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
  }
}

window.addEventListener('pointermove', (e) => {
  if (!dragCandidate || !dragCandidate.active || dragCandidate.started) return;
  if ((e.buttons & 1) === 0) {
    dragCandidate = null;
    return;
  }
  const dx = e.clientX - dragCandidate.startX;
  const dy = e.clientY - dragCandidate.startY;
  if (Math.hypot(dx, dy) < 6) return;
  dragCandidate.started = true;
  state.suppressClickUntil = Date.now() + 450;
  const { item, path } = dragCandidate;
  dragCandidate = null;
  e.preventDefault();
  void startNativeFileDrag(item, path);
});

const clearDragCandidate = () => { dragCandidate = null; };
window.addEventListener('pointerup', clearDragCandidate);
window.addEventListener('pointercancel', clearDragCandidate);
window.addEventListener('blur', clearDragCandidate);

async function triggerPrimaryAction(item) {
  if (!item) return;
  if (state.mode === 'quick-switch' && isFileItem(item) && state.activeDialog?.hwnd) {
    recordUse(item.key);
    try {
      await call('quick.fileAction', { action: 'navigateDialog', path: item.data.path, targetHwnd: state.activeDialog.hwnd });
      requestHide();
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

function renderDetail(item) {
  if (!item) {
    detailPane.hidden = true;
    card.classList.remove('with-detail');
    detailPaneInner.replaceChildren();
    return;
  }
  detailPane.hidden = false;
  card.classList.add('with-detail');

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
  const head = h('div', { className: 'detail-head' },
    h('div', { className: 'detail-title-with-icon' },
      detailIcon,
      h('div', {},
        h('div', { className: 'detail-title' }, item.title),
        h('div', { className: 'detail-meta' }, makeBadges(item)),
      ),
    ),
    closeBtn,
  );

  const fields = [];
  const footers = [];
  const copyChip = (label, fn) => h('button', { type: 'button', className: 'copy-chip', onClick: (e) => fn(e.currentTarget) }, label);

  if (item.category === 'config') {
    const cfg = item.data;
    const revealed = state.revealedConfigs.get(cfg.id);

    fields.push(buildFieldCard('连接地址', h('div', { className: 'field-value' }, cfg.address || '未填写'), [
      copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(cfg.address, '地址', btn); }),
    ]));

    if (cfg.username) {
      fields.push(buildFieldCard('用户名', h('div', { className: 'field-value' }, cfg.username), [
        copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(cfg.username, '用户名', btn); }),
      ]));
    }

    if (cfg.hasSecret) {
      const pwKey = `${cfg.id}:pw`;
      const shown = state.revealedKeys.has(pwKey);
      const pwText = shown ? (revealed?.password || '（未设置密码）') : '••••••••••••';
      fields.push(buildFieldCard(
        '密码',
        h('div', { className: 'field-value' }, pwText),
        [
          copyChip(shown ? '隐藏' : '显示', () => { void revealConfigSecret(cfg.id, pwKey); }),
          copyChip('复制', (btn) => { recordUse(item.key); void copySecret(cfg.id, '', '密码', btn); }),
        ],
        h('span', { className: 'pill' }, 'DPAPI 加密'),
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
      fields.push(buildFieldCard(
        f.name,
        h('div', { className: 'field-value' }, valText),
        btns,
        f.secret ? h('span', { className: 'pill' }, '敏感') : null,
      ));
    }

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
        h('div', { className: 'field-value note-text' }, [mw.kind, mw.version, mw.mode === 'service' ? 'Windows 服务' : '本地进程'].filter(Boolean).join(' · ')),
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
    const parts = shown && env.value.includes(';') ? env.value.split(';').filter(Boolean) : null;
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
      parts ? `变量值（已按分号拆分为 ${parts.length} 项）` : '变量值',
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
    const app = item.data;
    fields.push(buildFieldCard(
      '类型',
      h('div', { className: 'field-value note-text' }, app.kind === 'store' ? 'Windows 商店 / 内置应用' : 'Windows 桌面应用'),
    ));
    if (app.targetPath) {
      fields.push(buildFieldCard('程序路径', h('div', { className: 'field-value' }, app.targetPath), [
        copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(app.targetPath, '路径', btn); }),
      ]));
    }
    if (app.sourcePath && app.sourcePath !== app.targetPath) {
      fields.push(buildFieldCard('快捷方式', h('div', { className: 'field-value' }, app.sourcePath), [
        copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(app.sourcePath, '快捷方式路径', btn); }),
      ]));
    }
    footers.push(h('button', { type: 'button', className: 'btn-action primary', onClick: () => { void launchAppEntry(item, false); } }, '启动应用'));
    if (app.kind !== 'store' && app.targetPath && !String(app.targetPath).toLowerCase().startsWith('shell:')) {
      footers.push(h('button', { type: 'button', className: 'btn-action', onClick: () => { void launchAppEntry(item, true); } }, '管理员运行'));
    }
    if (app.targetPath || app.sourcePath) {
      footers.push(h('button', { type: 'button', className: 'btn-action', onClick: () => { void revealLocalPath(app.targetPath || app.sourcePath); } }, '打开所在位置'));
    }
  }

  if (item.category === 'file') {
    const f = item.data;
    fields.push(buildFieldCard('完整路径', h('div', { className: 'field-value' }, f.path), [
      copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(f.path, '路径', btn); }),
    ]));
    if (f.dir) {
      fields.push(buildFieldCard('所在目录', h('div', { className: 'field-value' }, f.dir), [
        copyChip('复制', (btn) => { recordUse(item.key); void copyPlain(f.dir, '目录', btn); }),
      ]));
    }
    const metaParts = [];
    if (!f.isDir && f.size >= 0) metaParts.push(`大小：${formatFileSize(f.size)}`);
    const timeStr = formatFileTime(f.modifiedAt);
    if (timeStr) metaParts.push(`修改时间：${timeStr}`);
    if (metaParts.length) {
      fields.push(buildFieldCard('文件信息', h('div', { className: 'field-value note-text' }, metaParts.join(' · '))));
    }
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

  detailPaneInner.replaceChildren(
    head,
    h('div', { className: 'field-list' }, fields),
    h('div', { className: 'detail-footer-actions' }, footers),
  );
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
  const rows = resultListInner.querySelectorAll('.result-item');
  rows.forEach((row, idx) => {
    const selected = idx === state.selectedIndex;
    row.classList.toggle('selected', selected);
    row.setAttribute('aria-selected', String(selected));
    if (selected) row.scrollIntoView({ block: 'nearest' });
  });
  if (state.detailKey) {
    const curItem = state.visibleEntries[state.selectedIndex]?.item;
    if (curItem && curItem.category !== 'direct') {
      state.detailKey = curItem.key;
      renderDetail(curItem);
    } else {
      state.detailKey = null;
      renderDetail(null);
    }
    scheduleWindowResize();
  }
}

function estimateExpandedHeight(rowCount, withDetail) {
  const listH = rowCount === 0
    ? 128
    : Math.min(404, Math.max(96, rowCount * 58 + 16));
  const detailH = withDetail ? 360 : 0;
  const bodyH = Math.max(listH, detailH);
  return Math.min(MAX_EXPANDED_HEIGHT, Math.max(220, 158 + bodyH));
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
  const baseW = currentBaseWidth();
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
      const listH = Math.min(404, Math.max(96, resultListInner.offsetHeight));
      const detailH = withDetail ? Math.min(404, Math.max(260, detailPaneInner.offsetHeight)) : 0;
      const bodyH = Math.max(listH, detailH);
      // 66(search) + 46(filter/mode) + 42(footer) + 4(borders)
      targetH = Math.min(MAX_EXPANDED_HEIGHT, Math.max(210, 158 + bodyH));
      if (state.ctxMenuOpen && state.ctxMenuMinHeight > targetH) {
        targetH = Math.min(MAX_EXPANDED_HEIGHT, state.ctxMenuMinHeight);
      }
    }
    return { targetW, targetH, expanded };
  };

  const { targetW, targetH, expanded } = computeTarget();
  const isShrinkingWhileExpanded = expanded && state.lastH > COMPACT_HEIGHT && targetH < state.lastH && targetW === state.lastW;
  const delay = immediate ? 0 : (isShrinkingWhileExpanded ? SHRINK_DEBOUNCE_MS : 0);

  const commit = () => {
    const next = computeTarget();
    void applyWindowSize(next.targetW, next.targetH);
  };
  if (delay === 0) {
    commit();
  } else {
    state.resizeTimer = setTimeout(commit, delay);
  }
}

function buildResultRow(entry, idx) {
  const { item, titleRanges, subRanges } = entry;
  const selected = idx === state.selectedIndex;
  const web = isWebItem(item);
  const directAction = hasDirectPrimaryAction(item);
  const titleEl = h('span', { className: 'item-title' });
  titleEl.append(renderHighlighted(item.title, titleRanges));
  const subEl = h('div', { className: 'item-sub' });
  subEl.append(renderHighlighted(item.subtitle, subRanges));

  const peekBtn = state.mode === 'launcher' && directAction && item.category !== 'direct'
    ? h('button', {
        type: 'button',
        className: 'row-mini-btn',
        title: '展开详情与更多操作',
        onClick: (e) => {
          e.stopPropagation();
          state.selectedIndex = idx;
          state.detailKey = item.key;
          updateSelectedRowInPlace();
        },
      }, '详情')
    : null;

  const isSite = canLoadFavicon(item);
  const iconNode = makeItemIconNode(item);
  const glowNode = isSite ? h('div', { className: 'result-item-glow', 'aria-hidden': 'true' }) : null;
  let fallbackGlyph = '';
  if (isSite) {
    const { host } = siteHostInfo(itemWebURL(item));
    fallbackGlyph = siteAvatarSpec(item.title, host).glyph;
    const cached = state.faviconCache.get(faviconCacheKey(item));
    if (cached && glowNode) {
      glowNode.replaceChildren(h('img', { className: 'result-item-glow-img', src: cached, alt: '', decoding: 'async' }));
    }
  }

  const actionBtn = canOpenActionMenu(item)
    ? h('button', {
        type: 'button',
        className: 'row-mini-btn',
        title: '动作菜单（→）',
        onClick: (e) => {
          e.stopPropagation();
          state.selectedIndex = idx;
          openActionMenu(item);
        },
      }, '动作 →')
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
  const hintLabel = state.mode === 'quick-switch'
    ? '↵ 跳转'
    : state.mode === 'explorer-filter'
      ? (item.data?.isDir ? '↵ 进入' : '↵ 打开')
      : web ? '↵ 跳转 ↗' : isAppItem(item) ? '↵ 启动' : isFileItem(item) ? '↵ 打开' : '↵ 详情';
  const dragPath = draggableFilePath(item);
  const multiSelected = isFileItem(item) && state.multiSelectedKeys.has(item.key);

  const rowEl = h('div', {
    className: `${selected ? 'result-item selected' : 'result-item'}${multiSelected ? ' multi-selected' : ''}${dragPath ? ' is-draggable' : ''}`,
    role: 'option',
    'aria-selected': String(selected || multiSelected),
    onPointerDown: dragPath ? (e) => {
      if (e.button !== 0 || e.ctrlKey || e.shiftKey || e.target?.closest?.('button')) return;
      e.preventDefault();
      dragCandidate = { item, path: dragPath, startX: e.clientX, startY: e.clientY, active: true, started: false };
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
    glowNode,
    multiSelected ? h('span', { className: 'multi-check', 'aria-hidden': 'true' }, '✓') : null,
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
      actionBtn,
      peekBtn,
      h('span', { className: 'enter-hint' }, hintLabel),
    ),
  );
  if (isSite) {
    rowEl.dataset.itemKey = item.key;
    rowEl.dataset.fallbackGlyph = fallbackGlyph;
  } else if (isAppItem(item)) {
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
  for (let idx = state.renderedRows; idx < end; idx++) {
    const entry = state.visibleEntries[idx];
    frag.append(buildResultRow(entry, idx));
    if (canLoadFavicon(entry.item) && !state.faviconCache.has(faviconCacheKey(entry.item))) {
      newlyRenderedSiteItems.push(entry.item);
    } else if (isAppItem(entry.item) && !state.appIconCache.has(entry.item.id)) {
      newlyRenderedAppItems.push(entry.item);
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
}

resultList.addEventListener('scroll', () => {
  if (state.ctxMenuOpen) closeContextMenu(false);
  if (resultList.scrollTop + resultList.clientHeight >= resultList.scrollHeight - 180) {
    if (state.renderedRows < state.visibleEntries.length) {
      ensureRenderedUpTo(state.renderedRows + RENDER_CHUNK_ROWS);
    } else {
      loadMoreFiles();
    }
  }
});

function switchCategory(targetCatId) {
  const { prefix, text } = parseQueryInput(state.query);
  if (prefix) {
    if (text) {
      state.query = text;
      input.value = text;
      state.category = targetCatId;
    } else {
      const catDef = CATEGORIES.find((c) => c.id === targetCatId);
      if (catDef && catDef.prefix) {
        state.query = catDef.prefix;
        input.value = catDef.prefix;
        state.category = targetCatId;
      } else {
        // 切回「全部」且无词时，维持全部浏览（用空格保持展开或显示全部前 100 项）
        state.query = '';
        input.value = '';
        state.category = 'all';
      }
    }
  } else {
    state.category = targetCatId;
  }
  state.selectedIndex = 0;
  render();
  input.focus();
}

function buildEmptyStateNode(activeCat, text) {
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
    if (!state.filesEnabled) {
      return h('div', { className: 'empty-state' },
        h('strong', {}, '文件搜索已关闭'),
        '在设置中开启「通过 Everything 搜索文件」即可使用。',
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
        '支持 Everything 原生语法（如 *.pdf、ext:docx、folder:）。',
      );
    }
    if (state.fileLoading) {
      return h('div', { className: 'empty-state' }, h('strong', {}, '正在通过 Everything 搜索…'));
    }
    if (state.fileError) {
      return h('div', { className: 'empty-state' }, h('strong', {}, '文件搜索出错'), state.fileError);
    }
  }
  return h('div', { className: 'empty-state' },
    h('strong', {}, '没有匹配的结果'),
    '试试全拼、首字母、空格组合，或按 Tab 切换分类；输入完整网址也可直接打开。',
  );
}

function renderFooterKeys() {
  const keySpan = (keys, label) => h('span', {}, ...keys.map((k) => h('kbd', {}, k)), ` ${label}`);
  if (state.actionTarget) {
    footerKeys.replaceChildren(
      keySpan(['↑', '↓'], '选择'),
      keySpan(['Enter'], '执行'),
      keySpan(['←'], '返回'),
      keySpan(['Esc'], '关闭'),
    );
    return;
  }
  if (state.mode === 'explorer-filter') {
    footerKeys.replaceChildren(
      keySpan(['↑', '↓'], '选择'),
      keySpan(['Enter'], '打开/进入'),
      keySpan(['Ctrl+Enter'], '定位选中'),
      keySpan(['→'], '动作'),
      keySpan(['Esc'], '关闭'),
    );
    return;
  }
  if (state.mode === 'quick-switch') {
    footerKeys.replaceChildren(
      keySpan(['↑', '↓'], '选择'),
      keySpan(['Enter'], '跳转对话框'),
      keySpan(['→'], '动作'),
      keySpan(['Esc'], '关闭'),
    );
    return;
  }
  footerKeys.replaceChildren(
    keySpan(['↑', '↓'], '选择'),
    keySpan(['Enter'], '打开'),
    keySpan(['→'], '动作菜单'),
    keySpan(['Ctrl+C'], '复制'),
    keySpan(['Esc'], '收起'),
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
          h('span', { className: 'mode-strip-sub' }, '可直接拖拽任意选中行，或批量复制 / 移至回收站'),
        ),
        h('div', { className: 'mode-strip-actions' },
          h('button', {
            type: 'button',
            className: 'mode-pill-btn',
            onClick: () => { void copyFileHandle(batch[0]); },
          }, `复制 (${batch.length})`),
          h('button', {
            type: 'button',
            className: `mode-pill-btn${state.multiRecycleConfirm ? ' active' : ''}`,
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
                showToast(`已将 ${paths.length} 项移至回收站`);
                render({ resetScroll: false, skipFileSchedule: true });
              } catch (err) {
                showToast(err?.message || '批量移至回收站失败', true);
              }
            },
          }, state.multiRecycleConfirm ? `确认删除 ${batch.length} 项` : '移至回收站'),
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
        h('button', {
          type: 'button',
          className: `mode-pill-btn${!state.explorerRecursive ? ' active' : ''}`,
          onClick: () => {
            if (!state.explorerRecursive) return;
            state.explorerRecursive = false;
            state.selectedIndex = 0;
            updatePlaceholderForMode();
            render({ resetScroll: true });
            input.focus();
          },
        }, '仅当前目录'),
        h('button', {
          type: 'button',
          className: `mode-pill-btn${state.explorerRecursive ? ' active' : ''}`,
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
    const nodes = filtered.map(({ act, ranges }, idx) => {
      const selected = idx === state.actionSelectedIndex;
      const confirming = state.actionConfirmId === act.id;
      const titleNode = h('span', { className: 'action-row-title' });
      if (confirming) {
        titleNode.textContent = `确认：${act.label}？`;
      } else {
        titleNode.append(renderHighlighted(act.label, ranges));
      }
      return h('div', {
        className: `action-row${selected ? ' selected' : ''}${act.danger ? ' danger' : ''}`,
        role: 'option',
        'aria-selected': String(selected),
        onClick: () => {
          state.actionSelectedIndex = idx;
          void executeActionEntry(act);
        },
      },
        h('div', { className: 'action-row-main' },
          titleNode,
          act.sub ? h('span', { className: 'action-row-sub' }, act.sub) : null,
        ),
        act.hint ? h('span', { className: 'action-row-hint' }, act.hint) : null,
      );
    });
    resultListInner.replaceChildren(...nodes);
    if (resetScroll) resultList.scrollTop = 0;
    resultListInner.querySelector('.action-row.selected')?.scrollIntoView({ block: 'nearest' });
  }
  dropdown.hidden = false;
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
  renderFooterKeys();

  if (state.mode === 'launcher' && prefix && !state.scopedFileDir) {
    prefixBadge.textContent = prefix.label;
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
  if (showTabs) {
    const tabNodes = CATEGORIES.map((c) => h('button', {
      type: 'button',
      role: 'tab',
      className: activeCat === c.id ? 'tab-btn active' : 'tab-btn',
      'aria-selected': String(activeCat === c.id),
      onClick: () => switchCategory(c.id),
    }, c.label, h('span', { className: 'tab-count' }, String(counts[c.id] || 0))));
    categoryTabs.replaceChildren(...tabNodes);
  }

  const maxVisible = activeCat === 'file' ? 300 : MAX_RENDER_ROWS;
  state.maxVisibleRows = maxVisible;
  state.totalMatchedCount = entries.length;
  state.visibleEntries = entries.slice(0, maxVisible);
  if (state.selectedIndex >= state.visibleEntries.length) {
    state.selectedIndex = Math.max(0, state.visibleEntries.length - 1);
  }

  if (state.mode === 'explorer-filter') {
    resultSummary.textContent = state.explorerLoading || state.fileLoading
      ? '读取中…'
      : `${state.visibleEntries.length} 项`;
  } else if (state.mode === 'quick-switch') {
    resultSummary.textContent = state.quickSwitchLoading || state.fileLoading
      ? '检索中…'
      : `${state.visibleEntries.length} 个目标`;
  } else if (activeCat === 'file' && state.fileTotal > state.visibleEntries.length) {
    resultSummary.textContent = `显示前 ${state.visibleEntries.length} / Everything 共 ${state.fileTotal} 条`;
  } else if (entries.length > maxVisible) {
    resultSummary.textContent = `显示前 ${maxVisible} / 共 ${entries.length} 条`;
  } else {
    resultSummary.textContent = state.fileLoading && (activeCat === 'all' || activeCat === 'file')
      ? `找到 ${entries.length} 条（文件检索中…）`
      : `找到 ${entries.length} 条结果`;
  }

  if (!state.visibleEntries.length) {
    state.renderedRows = 0;
    resultList.scrollTop = 0;
    if (state.mode === 'explorer-filter' && state.explorerLoading) {
      resultListInner.replaceChildren(h('div', { className: 'empty-state' }, h('strong', {}, '正在读取当前目录…')));
    } else if (state.mode === 'quick-switch' && state.quickSwitchLoading) {
      resultListInner.replaceChildren(h('div', { className: 'empty-state' }, h('strong', {}, '正在读取已打开目录…')));
    } else {
      resultListInner.replaceChildren(buildEmptyStateNode(activeCat, text));
    }
    state.detailKey = null;
    renderDetail(null);
  } else {
    state.renderedRows = 0;
    resultListInner.replaceChildren();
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
        scheduleWindowResize(true);
      });
    });
    return;
  }

  dropdown.hidden = false;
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
          const nextSub = [fresh.kind, fresh.version, ports, fresh.service || fresh.executable].filter(Boolean).join(' · ');
          if (prev?.status !== fresh.status || prev?.detail !== fresh.detail || item.subtitle !== nextSub) {
            changed = true;
          }
          item.data = fresh;
          item.subtitle = nextSub;
          item.extraFields = [fresh.kind, fresh.version, fresh.service, fresh.executable, ...(fresh.ports || []).map(String)].filter(Boolean);
        }
      }
    }
    if (changed && state.mode === 'launcher' && !state.actionTarget && state.query.trim()) render({ resetScroll: false });
  } catch { /* 状态探测失败不打扰搜索使用 */ }
}

async function refreshSnapshot({ skipMiddlewareProbe = false } = {}) {
  const seq = ++state.snapshotSeq;
  try {
    const snap = await call('quick.snapshot');
    if (seq !== state.snapshotSeq) return;
    if (typeof snap.faviconEpoch === 'number' && snap.faviconEpoch !== state.faviconEpoch) {
      state.faviconEpoch = snap.faviconEpoch;
      state.faviconReqSeq++;
      state.faviconCache.clear();
    }
    state.items = buildItems(snap);
    // Prune stale icon cache entries so long-lived tray sessions never accumulate orphans.
    const activeAppIds = new Set(state.items.filter(isAppItem).map((it) => it.id));
    for (const id of state.appIconCache.keys()) {
      if (!activeAppIds.has(id)) state.appIconCache.delete(id);
    }
    state.appIconMissing.clear();
    const activeFavKeys = new Set(state.items.filter(canLoadFavicon).map(faviconCacheKey));
    for (const k of state.faviconCache.keys()) {
      if (!activeFavKeys.has(k)) state.faviconCache.delete(k);
    }
    state.editors = Array.isArray(snap.editors) ? snap.editors : [];
    if (!state.activeDialog && snap.activeDialog) {
      state.activeDialog = snap.activeDialog;
    }
    state.usage = snap.usage || Object.create(null);
    state.appsEnabled = snap.settings?.quickSearchAppsEnabled !== false;
    state.filesEnabled = snap.settings?.quickSearchFilesEnabled !== false;
    state.everythingStatus = snap.everythingStatus || { available: false, instance: '', label: '未检测到 Everything 运行' };
    applyAppearance(snap.settings);
    if (state.mode === 'launcher' && shouldShowDropdown()) render({ resetScroll: false });
    if (!skipMiddlewareProbe && state.mode === 'launcher') {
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
  state.query = value;
  state.selectedIndex = 0;
  state.detailKey = null;
  render();
};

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
        .then(() => requestHide())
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
    } else {
      requestHide();
    }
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
        .then(() => requestHide())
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
    state.query = detail.initialChar || '';
    input.value = state.query;
    state.lastW = EXPLORER_FILTER_WIDTH;
    updatePlaceholderForMode();
    scheduleInputFocus(true);
    void loadExplorerContext(state.explorerHwnd, state.explorerDir);
    if (!state.editors.length && !state.items.length) {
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
    if (!state.editors.length && !state.items.length) {
      void refreshSnapshot({ skipMiddlewareProbe: true });
    }
    return;
  }
  if (state.mode === 'quick-switch') {
    card.classList.remove('is-dialog-dock');
    dockChips.hidden = true;
    state.lastW = QUICK_SWITCH_WIDTH;
    state.lastH = 360;
    updatePlaceholderForMode();
    scheduleInputFocus(true);
    void loadQuickSwitchContext(Number(detail.activeDialog?.hwnd) || 0);
    if (!state.editors.length && !state.items.length) {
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
  void refreshSnapshot();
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
      entries.push({
        id: 'batchRecycle',
        label: `移至回收站（${batch.length} 项）`,
        danger: true,
        confirm: true,
        run: async () => {
          await call('quick.fileAction', { action: 'recycle', paths });
          const removed = new Set(paths);
          state.fileResults = state.fileResults.filter((f) => !removed.has(f.path));
          state.explorerItems = state.explorerItems.filter((f) => !removed.has(f.path));
          clearMultiSelection(false);
          showToast(`已将 ${paths.length} 项移至回收站`);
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
        label: '在当前资源管理器进入目录',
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
        label: '在资源管理器中选中此项',
        hint: 'Ctrl+Enter',
        run: () => call('quick.fileAction', { action: 'selectInExplorer', path, targetHwnd: state.explorerHwnd }),
        hideAfter: true,
      });
    } else {
      entries.push({
        id: 'reveal',
        label: '在资源管理器中定位',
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
    for (const ed of state.editors || []) {
      if (isDir && !['vscode', 'cursor', 'antigravity', 'windsurf', 'trae'].includes(ed.id)) continue;
      entries.push({
        id: `editor:${ed.id}`,
        label: `用 ${ed.name} 打开`,
        run: () => call('quick.fileAction', { action: 'openEditor', path, editorId: ed.id }),
        hideAfter: true,
      });
    }
    if (!isDir) {
      entries.push({
        id: 'openWith',
        label: '打开方式…',
        run: () => call('quick.fileAction', { action: 'openWith', path }),
        hideAfter: true,
      });
    }
    pushSep();
    entries.push({
      id: 'copyFile',
      label: isDir ? '复制文件夹' : '复制文件',
      hint: 'Ctrl+C',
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
    entries.push({
      id: 'copyName',
      label: '复制名称',
      run: async () => {
        await call('quick.fileAction', { action: 'copyName', path });
        showToast('已复制名称');
      },
      hideAfter: false,
    });
    if (file.dir) {
      entries.push({
        id: 'copyDir',
        label: '复制所在目录路径',
        run: async () => {
          await call('quick.fileAction', { action: 'copyDir', path });
          showToast('已复制所在目录路径');
        },
        hideAfter: false,
      });
    }
    pushSep();
    entries.push({
      id: 'contextMenu',
      label: '系统右键菜单…',
      run: () => call('quick.fileAction', { action: 'contextMenu', path }),
      hideAfter: false,
    });
    entries.push({
      id: 'properties',
      label: '属性',
      run: () => call('quick.fileAction', { action: 'properties', path }),
      hideAfter: true,
    });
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
      label: '移至回收站',
      danger: true,
      confirm: true,
      run: async () => {
        await call('quick.fileAction', { action: 'recycle', path });
        state.fileResults = state.fileResults.filter((f) => f.path !== path);
        state.explorerItems = state.explorerItems.filter((f) => f.path !== path);
        showToast(`已移至回收站：${item.title}`);
        render({ resetScroll: false, skipFileSchedule: true });
      },
      hideAfter: false,
    });
    return entries;
  }

  if (item.category === 'app') {
    const app = item.data || {};
    const targetPath = app.targetPath || '';
    const revealPath = targetPath || app.sourcePath || '';
    const isShellApp = String(app.launch || '').toLowerCase().startsWith('shell:');
    entries.push({
      id: 'launch',
      label: '启动应用',
      hint: 'Enter',
      primary: true,
      run: () => launchAppEntry(item, false),
      hideAfter: false, // launchAppEntry handles hide
    });
    if (!isShellApp && app.kind !== 'store') {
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
        label: '打开应用所在位置',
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
        label: '属性',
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
  if (targetItem) {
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

function openContextMenu(item, clientX, clientY) {
  const entries = buildContextMenuEntries(item);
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
  state.mode = 'quick-switch';
  state.autoSyncedDir = '';
  card.classList.remove('is-dialog-dock');
  dockChips.hidden = true;
  dockChips.replaceChildren();
  state.query = initialText;
  input.value = initialText;
  state.selectedIndex = 0;
  updatePlaceholderForMode();
  render({ resetScroll: true });
  scheduleWindowResize(true);
  input.focus();
  const len = input.value.length;
  input.setSelectionRange(len, len);
}

input.addEventListener('focus', () => {
  if (state.mode === 'dialog-dock') {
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
