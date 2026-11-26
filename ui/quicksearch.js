import { matchWithHighlights, renderHighlighted } from './pinyin.js';
import { isWebAddress, safeFavicon, siteAvatarSpec, siteHostInfo } from './components.js';

const CATEGORIES = [
  { id: 'all', label: '全部', prefix: '' },
  { id: 'config', label: '配置', prefix: 'c ' },
  { id: 'middleware', label: '中间件', prefix: 'm ' },
  { id: 'env', label: '环境变量', prefix: 'e ' },
  { id: 'favorite', label: '收藏', prefix: 'f ' },
];

const PREFIX_MAP = {
  c: { category: 'config', label: '配置' },
  m: { category: 'middleware', label: '中间件' },
  e: { category: 'env', label: '环境变量' },
  f: { category: 'favorite', label: '收藏' },
  w: { category: 'favorite', label: '收藏' },
};

const SENSITIVE_ENV_RE = /(?:^|_)(?:KEY|TOKEN|SECRET|PASSWORD|PASSWD|PWD|CREDENTIAL|AUTH|COOKIE|PRIVATE|ACCESS_KEY|API_KEY)(?:$|_)/i;

const COMPACT_WIDTH = 700;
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
const clearBtn = $('clear-btn');
const openMainBtn = $('open-main-btn');
const dropdown = $('dropdown');
const categoryTabs = $('category-tabs');
const resultList = $('result-list');
const resultListInner = $('result-list-inner');
const detailPane = $('detail-pane');
const detailPaneInner = $('detail-pane-inner');
const resultSummary = $('result-summary');
const toastEl = $('toast');

const state = {
  items: [],
  usage: Object.create(null),
  query: '',
  category: 'all',
  selectedIndex: 0,
  detailKey: null,
  visibleEntries: [],
  renderedRows: 0,
  totalMatchedCount: 0,
  revealedConfigs: new Map(), // configId -> full config with secret fields
  revealedKeys: new Set(),
  busyMiddleware: new Set(),
  faviconCache: new Map(), // `${itemKey}|${url}` -> safe data URL
  faviconEpoch: -1,
  faviconReqSeq: 0,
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
  clearTimeout(state.resizeTimer);
  state.resizeTimer = null;
  clearTimeout(state.toastTimer);
  state.toastTimer = null;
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
  clearBtn.hidden = true;
  prefixBadge.hidden = true;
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

function makeItemIconNode(item) {
  if (canLoadFavicon(item)) {
    const { host } = siteHostInfo(itemWebURL(item));
    const { glyph, tone } = siteAvatarSpec(item.title, host);
    const box = h('div', { className: `item-icon site-avatar tone-${tone}`, 'aria-hidden': 'true' }, glyph);
    const cached = state.faviconCache.get(faviconCacheKey(item));
    if (cached) applyFaviconToIconBox(box, cached, glyph);
    return box;
  }
  return h('div', { className: `item-icon kind-${item.category}`, 'aria-hidden': 'true' }, makeIconSVG(item.category));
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
      state.faviconCache.set(cKey, safe);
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

function buildItems(snapshot) {
  const list = [];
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
  const match = raw.match(/^([cmefw])\s+(.*)$/i);
  if (match) {
    const info = PREFIX_MAP[match[1].toLowerCase()];
    return { prefix: info, text: match[2].trim() };
  }
  return { prefix: null, text: raw.trim() };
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

// 单次扫描同时计算全部分类命中计数与当前激活分类的排序结果，避免重复扫描
function computeMatches() {
  const { prefix, text } = parseQueryInput(state.query);
  const activeCat = prefix ? prefix.category : state.category;
  const counts = { all: 0, config: 0, middleware: 0, env: 0, favorite: 0 };
  if (!text && !prefix) {
    return { prefix, text, activeCat, counts, entries: [] };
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
      bestScore = titleHit.score + 40;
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
  if (item.category === 'favorite') {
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

async function triggerPrimaryAction(item) {
  if (!item) return;
  if (isWebItem(item)) {
    await openWebEntry(item);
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
  // 首次由单行展开期间，不让中间状态把窗口缩回 68px；改为按当前详情宽度更新展开目标高度。
  if (dropdown.hidden && state.query.trim()) {
    const withDetail = !detailPane.hidden;
    const targetW = withDetail ? DETAIL_WIDTH : COMPACT_WIDTH;
    const targetH = estimateExpandedHeight(state.visibleEntries.length, withDetail);
    void applyWindowSize(targetW, targetH);
    return;
  }

  const computeTarget = () => {
    const expanded = !dropdown.hidden;
    const withDetail = !detailPane.hidden;
    const targetW = withDetail ? DETAIL_WIDTH : COMPACT_WIDTH;
    let targetH = COMPACT_HEIGHT;
    if (expanded) {
      // 使用不随外层 flex/grid 拉伸的内层容器测量真实内容高度，保证列表变短时窗口平滑回缩
      const listH = Math.min(404, Math.max(96, resultListInner.offsetHeight));
      const detailH = withDetail ? Math.min(404, Math.max(260, detailPaneInner.offsetHeight)) : 0;
      const bodyH = Math.max(listH, detailH);
      // 66(search) + 46(filter) + 42(footer) + 4(borders)
      targetH = Math.min(MAX_EXPANDED_HEIGHT, Math.max(210, 158 + bodyH));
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
  const titleEl = h('span', { className: 'item-title' });
  titleEl.append(renderHighlighted(item.title, titleRanges));
  const subEl = h('div', { className: 'item-sub' });
  subEl.append(renderHighlighted(item.subtitle, subRanges));

  const peekBtn = web && item.category !== 'direct'
    ? h('button', {
        type: 'button',
        className: 'row-mini-btn',
        title: '展开详情与复制',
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

  const rowEl = h('div', {
    className: selected ? 'result-item selected' : 'result-item',
    role: 'option',
    'aria-selected': String(selected),
    onClick: () => {
      state.selectedIndex = idx;
      updateSelectedRowInPlace();
      void triggerPrimaryAction(item);
    },
  },
    glowNode,
    iconNode,
    h('div', { className: 'item-main' },
      h('div', { className: 'item-title-row' }, titleEl, ...makeBadges(item)),
      subEl,
    ),
    h('div', { className: 'item-right' },
      peekBtn,
      h('span', { className: 'enter-hint' }, web ? '↵ 跳转 ↗' : '↵ 详情'),
    ),
  );
  if (isSite) {
    rowEl.dataset.itemKey = item.key;
    rowEl.dataset.fallbackGlyph = fallbackGlyph;
  }
  return rowEl;
}

function ensureRenderedUpTo(targetCount) {
  const total = state.visibleEntries.length;
  const end = Math.min(total, Math.max(state.renderedRows, targetCount));
  if (end <= state.renderedRows) return;
  const frag = document.createDocumentFragment();
  const newlyRenderedSiteItems = [];
  for (let idx = state.renderedRows; idx < end; idx++) {
    const entry = state.visibleEntries[idx];
    frag.append(buildResultRow(entry, idx));
    if (canLoadFavicon(entry.item) && !state.faviconCache.has(faviconCacheKey(entry.item))) {
      newlyRenderedSiteItems.push(entry.item);
    }
  }
  state.renderedRows = end;
  if (state.renderedRows === total && state.totalMatchedCount > MAX_RENDER_ROWS) {
    frag.append(h('div', { className: 'list-truncation-tip' }, `仅显示前 ${MAX_RENDER_ROWS} 条结果，继续输入关键词可进一步精确筛选`));
  }
  resultListInner.append(frag);
  if (newlyRenderedSiteItems.length) {
    requestQuickFavicons(newlyRenderedSiteItems);
  }
}

resultList.addEventListener('scroll', () => {
  if (state.renderedRows >= state.visibleEntries.length) return;
  if (resultList.scrollTop + resultList.clientHeight >= resultList.scrollHeight - 180) {
    ensureRenderedUpTo(state.renderedRows + RENDER_CHUNK_ROWS);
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

function render({ resetScroll = true } = {}) {
  const { prefix, activeCat, counts, entries } = computeMatches();
  const hasInput = state.query.trim().length > 0;
  clearBtn.hidden = !hasInput;

  if (prefix) {
    prefixBadge.textContent = prefix.label;
    prefixBadge.hidden = false;
  } else {
    prefixBadge.hidden = true;
  }

  if (!hasInput) {
    state.expandSeq++;
    dropdown.hidden = true;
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
  const tabNodes = CATEGORIES.map((c) => h('button', {
    type: 'button',
    role: 'tab',
    className: activeCat === c.id ? 'tab-btn active' : 'tab-btn',
    'aria-selected': String(activeCat === c.id),
    onClick: () => switchCategory(c.id),
  }, c.label, h('span', { className: 'tab-count' }, String(counts[c.id] || 0))));
  categoryTabs.replaceChildren(...tabNodes);

  state.totalMatchedCount = entries.length;
  state.visibleEntries = entries.slice(0, MAX_RENDER_ROWS);
  if (state.selectedIndex >= state.visibleEntries.length) {
    state.selectedIndex = Math.max(0, state.visibleEntries.length - 1);
  }

  resultSummary.textContent = entries.length > MAX_RENDER_ROWS
    ? `显示前 ${MAX_RENDER_ROWS} / 共 ${entries.length} 条`
    : `找到 ${entries.length} 条结果`;

  if (!state.visibleEntries.length) {
    state.renderedRows = 0;
    resultList.scrollTop = 0;
    resultListInner.replaceChildren(h('div', { className: 'empty-state' },
      h('strong', {}, '没有匹配的结果'),
      '试试全拼、首字母、空格组合，或按 Tab 切换分类；输入完整网址也可直接打开。',
    ));
    state.detailKey = null;
    renderDetail(null);
  } else {
    state.renderedRows = 0;
    resultListInner.replaceChildren();
    ensureRenderedUpTo(Math.max(INITIAL_RENDER_ROWS, prevRendered, state.selectedIndex + 8));

    if (state.detailKey) {
      const found = state.visibleEntries.find((r) => r.item.key === state.detailKey)?.item || state.visibleEntries[state.selectedIndex]?.item || null;
      state.detailKey = found && found.category !== 'direct' ? found.key : null;
      renderDetail(state.detailKey ? found : null);
    } else {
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
    const targetW = !detailPane.hidden ? DETAIL_WIDTH : COMPACT_WIDTH;
    const targetH = estimateExpandedHeight(state.visibleEntries.length, !detailPane.hidden);
    clearTimeout(state.resizeTimer);
    void applyWindowSize(targetW, targetH).then(() => {
      if (seq !== state.expandSeq || !state.query.trim()) return;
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
    if (changed && state.query.trim()) render({ resetScroll: false });
  } catch { /* 状态探测失败不打扰搜索使用 */ }
}

async function refreshSnapshot() {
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
    state.usage = snap.usage || Object.create(null);
    applyAppearance(snap.settings);
    if (state.query.trim()) render({ resetScroll: false });
    void refreshMiddlewareStatus(seq);
  } catch (err) {
    if (seq === state.snapshotSeq) showToast(err?.message || '读取本地数据失败', true);
  }
}

input.addEventListener('input', (e) => {
  state.query = e.target.value;
  state.selectedIndex = 0;
  state.detailKey = null;
  render();
});

clearBtn.addEventListener('click', () => {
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

  if (e.key === 'Escape') {
    e.preventDefault();
    if (state.detailKey) {
      state.detailKey = null;
      renderDetail(null);
      scheduleWindowResize(true);
      input.focus();
    } else {
      requestHide();
    }
    return;
  }

  if (!state.query.trim()) return;

  if (e.key === 'ArrowDown') {
    e.preventDefault();
    if (!state.visibleEntries.length) return;
    state.selectedIndex = (state.selectedIndex + 1) % state.visibleEntries.length;
    ensureRenderedUpTo(state.selectedIndex + 8);
    updateSelectedRowInPlace();
    return;
  }

  if (e.key === 'ArrowUp') {
    e.preventDefault();
    if (!state.visibleEntries.length) return;
    state.selectedIndex = (state.selectedIndex - 1 + state.visibleEntries.length) % state.visibleEntries.length;
    ensureRenderedUpTo(state.selectedIndex + 8);
    updateSelectedRowInPlace();
    return;
  }

  if (e.key === 'Tab') {
    e.preventDefault();
    const { prefix } = parseQueryInput(state.query);
    const activeCat = prefix ? prefix.category : state.category;
    const cur = CATEGORIES.findIndex((c) => c.id === activeCat);
    const next = CATEGORIES[(cur + (e.shiftKey ? -1 : 1) + CATEGORIES.length) % CATEGORIES.length];
    switchCategory(next.id);
    return;
  }

  if (e.key === 'Enter') {
    // 若焦点当前落在某个操作按钮上，交由按钮原生点击触发，不劫持为列表主动作
    if (e.target instanceof HTMLButtonElement) return;
    e.preventDefault();
    const cur = state.visibleEntries[state.selectedIndex]?.item;
    if (!cur) return;
    if (e.altKey && cur.category !== 'direct') {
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
      recordUse(cur.key);
      const { text: copyVal, label } = primaryCopyPayload(cur);
      void copyPlain(copyVal, `「${cur.title}」${label}`);
    }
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
  setTimeout(() => input.focus(), 10);
  void refreshSnapshot();
});

window.addEventListener('envdock:quick-hide', (event) => {
  const gen = event.detail?.gen;
  if (typeof gen === 'number' && gen > 0 && gen < state.sessionGen) {
    return;
  }
  resetQuickUI();
});

window.addEventListener('envdock:settings-changed', () => {
  void call('settings.get').then(applyAppearance).catch(() => {});
});

if (typeof window.envdockCall === 'function') {
  void refreshSnapshot();
}
