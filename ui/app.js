import { button, empty, h, makeDialog, setPlatform } from './components.js';
import { environmentPages } from './environment.js';
import { workspacePages, applyAppearance } from './workspace.js';

const pages = { ...environmentPages, ...workspacePages };
const byId = (id) => document.getElementById(id);
const view = byId('view');
const title = byId('page-title');
const pageActions = byId('page-actions');
const feedback = byId('feedback');
const connection = byId('host-status');
const topbarPageName = byId('topbar-page-name');
const topbarStatusPill = byId('topbar-status-pill');
const topbarStatusText = byId('topbar-status-text');
const topbarRefresh = byId('topbar-refresh');
const topbarMcpPill = byId('topbar-mcp-pill');
const engineLivePill = byId('engine-live-pill');
const footerStatusText = byId('footer-status-text');
const footerUpdatedAt = byId('footer-updated-at');
const drawerBackdrop = byId('detail-drawer-backdrop');
const drawerEl = byId('detail-drawer');
const prompt = makeDialog();
const stateByPage = Object.create(null);
let current;
let globalBusy = false;
let appearanceVisited = false;
let feedbackTimer = null;
let drawerCloseCallback = null;

function formatClockTime() {
  const now = new Date();
  return [now.getHours(), now.getMinutes(), now.getSeconds()].map((n) => String(n).padStart(2, '0')).join(':');
}

function touchFooterTime() {
  if (footerUpdatedAt) footerUpdatedAt.textContent = `更新 ${formatClockTime()}`;
}

function closeDrawer() {
  if (!drawerEl || !drawerBackdrop) return;
  drawerBackdrop.hidden = true;
  drawerEl.classList.remove('open');
  drawerEl.setAttribute('aria-hidden', 'true');
  const cb = drawerCloseCallback;
  drawerCloseCallback = null;
  cb?.();
}

function openDrawer(nodes, { onClose } = {}) {
  if (!drawerEl || !drawerBackdrop) return;
  drawerCloseCallback = onClose || null;
  drawerEl.replaceChildren(...(Array.isArray(nodes) ? nodes : [nodes]).filter(Boolean));
  drawerBackdrop.hidden = false;
  drawerEl.setAttribute('aria-hidden', 'false');
  requestAnimationFrame(() => drawerEl.classList.add('open'));
}

drawerBackdrop?.addEventListener('click', closeDrawer);
window.addEventListener('keydown', (event) => {
  if (event.key === 'Escape' && drawerEl?.classList.contains('open') && !byId('dialog')?.open) {
    event.preventDefault();
    closeDrawer();
  }
});

function setConnection(state) {
  if (connection.dataset.state === state) return;
  connection.dataset.state = state;
  connection.textContent = { waiting: '正在连接本地应用', connected: '本地应用已连接', offline: '本地应用未连接' }[state];
  if (engineLivePill) {
    engineLivePill.dataset.state = state;
    engineLivePill.textContent = { waiting: '连接中', connected: '运行中', offline: '未连接' }[state];
  }
  if (topbarStatusPill && topbarStatusText) {
    topbarStatusPill.dataset.state = state;
    topbarStatusText.textContent = { waiting: '正在连接', connected: '本地就绪', offline: '连接断开' }[state];
  }
  if (footerStatusText) {
    footerStatusText.textContent = {
      waiting: '正在连接本地桌面服务…',
      connected: '本地服务已连接 · MCP 命名管道就绪 · Windows DPAPI 加密保护',
      offline: '未检测到 EnvDock 本地桌面服务',
    }[state];
  }
}

async function call(action, payload = {}) {
  if (typeof window.envdockCall !== 'function') {
    setConnection('offline');
    throw new Error('未检测到 EnvDock 本地接口，请在桌面应用中打开此页面。');
  }
  const result = await window.envdockCall(action, payload);
  if (!result || typeof result !== 'object' || Array.isArray(result)) {
    throw new Error('本地接口返回了无效响应，请检查应用版本。');
  }
  setConnection('connected');
  return result;
}

function notify(message = '', severity = false) {
  const state = severity === 'warning' ? 'warning' : severity ? 'error' : 'success';
  // 并发操作中，后到的成功提示不应盖掉仍在等待用户注意的失败详情；
  // 用户发起下一次操作时的空通知会清除它。
  if (message && state === 'success' && feedback.dataset.state === 'error' && !feedback.hidden) return;
  clearTimeout(feedbackTimer);
  feedbackTimer = null;
  if (!message) {
    feedback.hidden = true;
    feedback.replaceChildren();
    return;
  }
  feedback.dataset.state = state;
  feedback.setAttribute('role', state === 'error' ? 'alert' : 'status');
  const close = h('button', {
    type: 'button',
    className: 'toast-close-btn',
    'aria-label': '关闭提示',
    onClick: () => notify(),
  }, '✕');
  feedback.replaceChildren(h('span', { className: 'toast-text' }, message), close);
  feedback.hidden = false;
  if (state === 'success') {
    feedbackTimer = setTimeout(() => {
      feedback.hidden = true;
      feedbackTimer = null;
    }, 3200);
  }
}

function selection(sets, name, items, key = 'id') {
  const valid = new Set(items.map((item) => String(item[key])));
  const values = new Set([...(sets[name] ?? [])].filter((id) => valid.has(id)));
  sets[name] = values;
  return {
    keys: () => [...values],
    has: (id) => values.has(id),
    set: (id, checked) => { if (checked) values.add(id); else values.delete(id); },
    clear: () => values.clear(),
    // 过滤条件或状态变化后，把选中项限制在当前可见集合内，避免批量删除
    // 作用于用户已经看不到、无法核对的行。
    retain: (visible, visibleKey = 'id') => {
      const allowed = new Set(visible.map((item) => String(item[visibleKey])));
      for (const id of [...values]) if (!allowed.has(id)) values.delete(id);
    },
  };
}

function getState(page) {
  stateByPage[page] ??= { scope: 'user', auditOffset: 0, sets: Object.create(null) };
  return stateByPage[page];
}

function announceResult(results, items, message) {
  if (!Array.isArray(results)) throw new Error('本地接口未返回批量结果，请刷新后检查实际状态。');
  const failures = results.filter(({ ok, notReady, running }) => !ok && !(notReady && running));
  const pending = results.filter(({ ok, notReady, running }) => !ok && notReady && running);
  if (!failures.length && !pending.length) return [message || `已完成 ${results.length} 项。`, false];
  const names = new Map(items.map(({ id, name }) => [id, name]));
  const detail = [...pending, ...failures].slice(0, 8).map(({ id, message }) => `${names.get(id) || id}：${message || '未完成'}`).join('；');
  const counts = [`已完成 ${results.length - failures.length - pending.length} 项`];
  if (pending.length) counts.push(`已启动但未确认就绪 ${pending.length} 项`);
  if (failures.length) counts.push(`未完成 ${failures.length} 项`);
  return [`${counts.join('，')}。${detail}`, true];
}

function actionFocus(fallback) {
  if (document.activeElement !== document.body) return;
  const name = fallback?.getAttribute('aria-label');
  const replacement = name && [...document.querySelectorAll('main button[aria-label]')].find((item) => item.getAttribute('aria-label') === name && !item.disabled);
  (replacement || title).focus();
}

function makeContext(session) {
  const state = getState(session.page);
  const active = () => current === session;
  return {
    state, call, prompt, notify, active, openDrawer, closeDrawer,
    async list(action, payload) {
      const { items } = await call(action, payload);
      if (!Array.isArray(items)) throw new Error('本地接口未返回有效列表。');
      return items;
    },
    select: (name, items, key) => selection(state.sets, name, items, key),
    reload: async () => {
      if (!active()) return;
      const invoker = document.activeElement;
      await load(session.page);
      if (current?.page === session.page) actionFocus(invoker);
    },
    async task(run, options = {}) {
      const { reload = false, success, resultItems, concurrent = false } = options;
      if (!concurrent && globalBusy) throw new Error('正在处理另一项操作，请稍后重试。');
      if (!concurrent) globalBusy = true;
      const invoker = document.activeElement;
      const isButton = !concurrent && invoker?.tagName === 'BUTTON' && !invoker.disabled;
      if (isButton) invoker.disabled = true;
      if (active()) notify();
      try {
        const result = await run();
        const successText = typeof success === 'function' ? success(result) : success;
        const notice = resultItems ? announceResult(result?.results, resultItems, successText) : [successText, false];
        if (reload && !result?.cancelled) {
          if (active()) await load(session.page, { keepFeedback: true });
          else if (current?.page === session.page) document.dispatchEvent(new Event('envdock:reload'));
        }
        if (current?.page === session.page && !result?.cancelled && notice[0]) notify(...notice);
        return result;
      } finally {
        if (!concurrent) globalBusy = false;
        if (isButton && invoker.isConnected) invoker.disabled = false;
        if (current?.page === session.page) actionFocus(invoker);
      }
    },
    async run(job, options) {
      try { return await this.task(job, options); }
      catch (error) { if (current?.page === session.page) notify(error?.message || '操作未完成。', true); return null; }
    },
    remove({ title, description, action, payload, after }) {
      prompt({
        title,
        subtitle: '请核对删除对象，操作执行后不可撤销。',
        fields: h('p', {}, description),
        danger: true,
        size: 'confirm',
        label: '确认删除',
        onSubmit: async () => {
          await this.task(async () => { await call(action, payload); after?.(); }, { reload: true, success: '已删除。' });
        },
      });
    },
  };
}

async function load(page, { focus = false, keepFeedback = false } = {}) {
  closeDrawer();
  current?.restoreAppearance?.();
  const session = { page };
  current = session;
  const definition = pages[page];
  byId('main').dataset.layout = definition.list ? 'list' : 'default';
  document.body.classList.toggle('is-list-layout', Boolean(definition.list));
  const ctx = makeContext(session);
  title.textContent = definition.title;
  if (topbarPageName) topbarPageName.textContent = definition.title;
  byId('page-description').textContent = definition.description;
  for (const item of byId('nav').querySelectorAll('button')) {
    if (item.dataset.page === page) item.setAttribute('aria-current', 'page');
    else item.removeAttribute('aria-current');
  }
  if (focus) { window.scrollTo(0, 0); title.focus(); }
  if (!keepFeedback) notify();
  if (page === 'settings') appearanceVisited = true;
  pageActions.replaceChildren();
  view.setAttribute('aria-busy', 'true');
  view.replaceChildren(h('div', { className: 'panel skeleton', role: 'status' }, `正在读取${definition.title}…`));
  try {
    const result = await definition.render(ctx);
    if (!ctx.active()) return;
    session.restoreAppearance = result.restoreAppearance;
    pageActions.replaceChildren(...(result.actions || []));
    view.replaceChildren(...result.sections);
    touchFooterTime();
  } catch (error) {
    if (!ctx.active()) return;
    view.replaceChildren(h('div', { className: 'panel', role: 'alert' },
      empty('暂时无法读取', error?.message || '本地应用未能完成请求。', button('重试', () => load(page)))));
  } finally {
    if (ctx.active()) view.setAttribute('aria-busy', 'false');
  }
}

document.addEventListener('envdock:reload', () => {
  // 完成通知可能来自已被切走又切回的页面：重载当前页，避免表单停在使用
  // 旧值的新页面上，再次保存时把上一次修改回滚。
  if (current?.page && pages[current.page]) void load(current.page, { keepFeedback: true });
});

window.addEventListener('envdock:navigate', (event) => {
  const { page, query = '', scope = '' } = event.detail || {};
  if (!page || !pages[page]) return;
  const st = getState(page);
  if (page === 'middleware') {
    st.middlewareList = 'registered';
    st.registeredQuery = query;
    st.registeredStatus = '';
    st.registeredPage = 0;
  } else if (page === 'env') {
    if (scope === 'user' || scope === 'system') st.scope = scope;
    st.envQuery = query;
    st.envPage = 0;
  } else if (page === 'config') {
    st.query = query;
    st.configEnvironment = '';
    st.configType = '';
    st.configPage = 0;
  } else if (page === 'favorite') {
    st.query = query;
    st.group = '';
    st.tag = '';
    st.favoritePage = 0;
  } else {
    st.query = query;
  }
  void load(page, { focus: true });
});

function syncUpdateBadge(info) {
  if (!info || typeof info !== 'object') return;
  const verEl = byId('brand-version');
  if (verEl && info.currentVersion) verEl.textContent = `EnvDock ${info.currentVersion}`;
  const dot = byId('nav-update-dot');
  const aboutBtn = dot?.closest('button');
  const hasUpdate = Boolean(info.hasUpdate);
  if (dot) dot.hidden = !hasUpdate;
  if (aboutBtn) {
    aboutBtn.title = hasUpdate && info.latestVersion ? `发现新版本 v${info.latestVersion}` : '';
  }
}

window.addEventListener('envdock:update-available', (event) => {
  const version = event.detail?.version || '';
  syncUpdateBadge({ hasUpdate: true, latestVersion: version });
});

window.addEventListener('envdock:update-state', (event) => {
  if (event.detail?.platform) setPlatform(event.detail.platform);
  syncUpdateBadge(event.detail);
});

window.addEventListener('envdock:favorites-synced', (event) => {
  const added = Number(event.detail?.added) || 0;
  if (added <= 0) return;
  if (current?.page === 'favorite' && !byId('dialog')?.open && !globalBusy) {
    void load('favorite', { keepFeedback: true }).then(() => {
      notify(`自动同步新增 ${added} 条收藏。`);
    });
  }
});

byId('nav').addEventListener('click', (event) => {
  const page = event.target.closest('button')?.dataset.page;
  if (pages[page] && current?.page !== page) void load(page, { focus: true });
});

topbarMcpPill?.addEventListener('click', () => {
  if (current?.page !== 'mcp') void load('mcp', { focus: true });
});

topbarRefresh?.addEventListener('click', () => {
  if (!current?.page) return;
  topbarRefresh.classList.remove('is-spinning');
  void topbarRefresh.offsetWidth;
  topbarRefresh.classList.add('is-spinning');
  setTimeout(() => topbarRefresh.classList.remove('is-spinning'), 560);
  void load(current.page);
});

void load('middleware');
if (typeof window.envdockCall === 'function') {
  // Settings are independent of the first view; a failure is shown on the Settings page.
  void (async () => {
    try {
      const [settings, updateState] = await Promise.all([
        call('settings.get').catch(() => null),
        call('update.status').catch(() => null),
      ]);
      if (settings && !appearanceVisited) applyAppearance(settings);
      if (updateState?.platform) setPlatform(updateState.platform);
      if (updateState) syncUpdateBadge(updateState);
    } catch { /* Keep the initial appearance until settings are available. */ }
  })();
}
