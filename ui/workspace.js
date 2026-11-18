import {
  actions, button, check, checked, code, collection, empty, field, formGrid, h, mutationId,
  pageSlice, pagination, panel, requiredText, safeThumbnail, search, table, textMatches, textOf, tokens, valueOf,
} from './components.js';

function editFavorite(ctx, item) {
  const fields = formGrid(field('name', '名称', { required: true, value: item?.name }), field('group', '分组', { value: item?.group }),
    field('url', '网页地址', { type: 'url', required: true, full: true, value: item?.url, placeholder: 'https://example.com' }),
    field('tags', '标签', { full: true, value: item?.tags?.join(', '), help: '用逗号分隔多个标签。' }),
    field('description', '说明', { full: true, multiline: true, value: item?.description }));
  ctx.prompt({ title: item ? '编辑收藏' : '新增收藏', fields, onSubmit: async (form) => {
    const url = new URL(requiredText(form, 'url', '网页地址'));
    if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) throw new Error('请输入不含凭据的 HTTP 或 HTTPS 网页地址。');
    const payload = { ...mutationId(item), url: url.href, name: requiredText(form, 'name', '名称'),
      group: textOf(form, 'group'), tags: tokens(valueOf(form, 'tags')), description: valueOf(form, 'description') };
    await ctx.task(() => ctx.call('favorite.save', payload), { reload: true, success: '收藏已保存。' });
  } });
}

function favoriteRow(ctx, item, capturePreview) {
  const preview = (src) => src ? h('img', { className: 'thumbnail', src, alt: `${item.name}网页截图`, loading: 'lazy', decoding: 'async', width: 88, height: 50 }) : '无截图';
  const thumb = h('div', {}, preview(safeThumbnail(capturePreview.get(item.id) || item.thumbnail)));
  const capture = () => ctx.prompt({ title: '截取网页', label: '截图', fields: h('p', {}, '应用会访问此收藏的网页生成预览。'),
    onSubmit: async () => {
      await ctx.task(async () => {
        const { thumbnail } = await ctx.call('favorite.capture', { id: item.id });
        const src = safeThumbnail(thumbnail);
        if (!src) throw new Error('宿主未返回可显示的网页截图。');
        capturePreview.set(item.id, src);
        thumb.replaceChildren(preview(src));
      }, { success: '截图已更新。' });
    } });
  return { key: item.id, label: item.name, cells: [h('div', {}, item.name, h('div', { className: 'muted' }, code(item.url)), item.description && h('small', {}, item.description)),
    item.group || '未分组', h('div', { className: 'tags' }, (item.tags || []).map((tag) => h('small', { className: 'tag' }, tag))), thumb],
  controls: [button('打开', () => ctx.run(() => ctx.call('favorite.open', { id: item.id })), '', `打开 ${item.name}`),
    button('截图', capture, '', `截取 ${item.name}`), button('编辑', () => editFavorite(ctx, item), '', `编辑 ${item.name}`)] };
}

async function favoriteView(ctx) {
  const items = await ctx.list('favorite.list');
  const previews = new Map();
  const unique = (values) => [...new Set(values.filter(Boolean))].sort((left, right) => left.localeCompare(right, 'zh-CN'));
  const groups = unique(items.map((item) => item.group));
  const tags = unique(items.flatMap((item) => item.tags || []));
  const selection = ctx.select('favorites', items);
  const content = h('div');
  const remove = (ids) => ctx.remove({ title: '删除收藏', description: `删除所选 ${ids.length} 条收藏及其截图。`,
    action: 'favorite.delete', payload: { ids }, after: selection.clear });
  const update = (index = 0) => {
    const { query = '', group, tag } = ctx.state;
    const filtered = items.filter((item) => (!group || item.group === group) && (!tag || item.tags?.includes(tag)) &&
      textMatches(query, [item.name, item.url, item.group, item.description, ...(item.tags || [])]));
    const page = pageSlice(filtered, index);
    content.replaceChildren(...collection({ title: '收藏列表', columns: ['名称 / 地址', '分组', '标签', '截图', '操作'], items: page.rows,
      row: (item) => favoriteRow(ctx, item, previews), selection: items.length ? selection : null, commands: [['删除', remove, 'danger']],
      emptyTitle: '没有收藏', emptyBody: '添加常用网页，按分组或标签整理；截图只在你主动请求时生成。',
      filtered: Boolean(query.trim() || group || tag),
    }).filter(Boolean), ...(page.last ? [pagination(page, filtered.length, update)] : []));
  };
  const filter = (key, label, options) => {
    if (ctx.state[key] && !options.includes(ctx.state[key])) ctx.state[key] = '';
    const select = h('select', { onChange: (event) => { ctx.state[key] = event.target.value; update(); } },
      h('option', { value: '' }, '全部'), options.map((name) => h('option', { value: name }, name)));
    select.value = ctx.state[key] || '';
    return h('label', {}, label, select);
  };
  const toolbar = h('div', { className: 'toolbar' }, search('搜索', ctx.state.query || '', (value) => { ctx.state.query = value; update(); }),
    actions(filter('group', '分组', groups), filter('tag', '标签', tags)));
  update();
  const clear = () => ctx.prompt({ title: '清空截图缓存', label: '清空', danger: true,
    fields: h('p', {}, '删除所有已生成的网页截图，不移除收藏。'),
    onSubmit: () => ctx.task(() => ctx.call('favorite.clearCache'), { reload: true, success: '截图缓存已清空。' }) });
  return { actions: [button('清空截图缓存', clear), button('新增收藏', () => editFavorite(ctx), 'primary')], sections: [panel('收藏列表', h('div', {}, toolbar, content))] };
}

async function mcpView(ctx) {
  const items = await ctx.list('mcp.list');
  const body = h('div');
  const update = (index = 0) => {
    const page = pageSlice(items, index);
    body.replaceChildren(table({ title: '客户端配置', columns: ['客户端', '说明', '操作'], rows: page.rows.map((item) => ({
      key: item.id, label: item.name, cells: [item.name, item.description || '未填写'], controls: [button('复制配置',
        () => ctx.run(() => ctx.call('mcp.copy', { id: item.id }), { success: 'MCP 配置已复制。' }), '', `复制 ${item.name} 的配置`)],
    })) }), ...(page.last ? [pagination(page, items.length, update)] : []));
  };
  if (items.length) update();
  return { sections: [panel('客户端配置', items.length ? body : empty('没有可用的 MCP 配置', '本地应用提供配置后，可复制到受信任的本机客户端。'))] };
}

const AUDIT_LIMIT = 50;
const formatDetails = (details) => typeof details === 'string' ? details : details &&
  Object.entries(details).map(([key, value]) => `${key}：${value}`).join('；');
const auditTime = (value) => {
  if (!value) return '未知';
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? String(value) : new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'medium' }).format(date);
};

async function auditView(ctx) {
  const offset = ctx.state.auditOffset;
  const { items, hasMore } = await ctx.call('audit.list', { limit: AUDIT_LIMIT, offset });
  if (!Array.isArray(items)) throw new Error('本地接口未返回有效审计记录。');
  const content = h('div');
  const update = () => {
    const query = ctx.state.query || '';
    const filtered = items.filter(({ action, target, result, details }) => textMatches(query, [action, target, result, formatDetails(details)]));
    content.replaceChildren(filtered.length ? table({ title: '操作记录', columns: ['时间', '操作', '对象', '结果', '详情'],
      rows: filtered.map((item) => ({ key: item.id, label: item.action, cells: [auditTime(item.time), item.action, item.target, item.result, formatDetails(item.details) || '无'] })),
    }) : empty(query.trim() ? '此页没有匹配的记录' : '没有审计记录', query.trim() ? '清除搜索词，或浏览其他页。' : '操作日志会在产生记录后显示在这里。'));
  };
  update();
  const go = (next) => { ctx.state.auditOffset = next; void ctx.reload(); };
  const previous = button('上一页', () => go(Math.max(0, offset - AUDIT_LIMIT)));
  previous.disabled = offset === 0;
  const next = button('下一页', () => go(offset + AUDIT_LIMIT));
  next.disabled = !hasMore;
  const clear = button('清空日志', () => ctx.prompt({ title: '清空审计日志', label: '清空', danger: true,
    fields: h('p', {}, '将删除所有审计记录，不只是当前页。'), onSubmit: () => ctx.task(async () => {
      await ctx.call('audit.clear');
      ctx.state.auditOffset = 0;
    }, { reload: true, success: '审计日志已清空。' }),
  }), 'danger');
  clear.disabled = !items.length && offset === 0;
  return { actions: [button('导出日志', () => ctx.run(() => ctx.call('audit.export'), { success: '审计日志已导出。' })), clear],
    sections: [panel('操作记录', h('div', {}, h('div', { className: 'toolbar' }, search('筛选此页', ctx.state.query || '', (value) => { ctx.state.query = value; update(); })),
      content, h('footer', { className: 'panel-footer' }, h('small', {}, `第 ${offset / AUDIT_LIMIT + 1} 页，每页最多 ${AUDIT_LIMIT} 条`), actions(previous, next))))] };
}

function backupView(ctx) {
  const open = (operation) => {
    const exporting = operation === 'export';
    const label = exporting ? '导出备份' : '导入备份';
    ctx.prompt({ title: label, label, fields: formGrid(field('password', exporting ? '备份密码' : '解锁密码', {
      type: 'password', required: true, minLength: 8, maxLength: 4096, autocomplete: 'new-password', full: true,
      help: exporting ? '至少 8 个字符，用于保护备份。' : '使用导出备份时设置的密码。',
    }), !exporting && h('p', { className: 'muted full' }, h('strong', {}, '只导入来源可信的备份。'),
      '导入仅添加新记录，不覆盖已有记录。若任一记录的 ID 已存在，整批导入将中止，不写入任何记录。')),
    onSubmit: (form) => ctx.task(async () => {
      const result = await ctx.call(`backup.${operation}`, { password: valueOf(form, 'password') });
      if (!exporting && !result.cancelled) {
        const settings = await ctx.call('settings.get').catch(() => null);
        if (settings) applyAppearance(settings);
      }
      return result;
    }, { success: exporting ? '备份已导出。' : '备份已导入。' }) });
  };
  return { sections: [panel('迁移与恢复', h('div', { className: 'section-body' },
    h('p', { className: 'muted' }, '使用密码保护本地备份。文件由系统对话框选择并写入，不会上传。'),
    h('div', { className: 'actions backup-actions' }, button('导出备份', () => open('export'), 'primary'), button('导入备份', () => open('import')))))] };
}

const fonts = [['system', '系统默认'], ['mono', '等宽'], ['Segoe UI', 'Segoe UI'], ['Microsoft YaHei UI', '微软雅黑 UI'], ['Cascadia Mono', 'Cascadia Mono']];
export function applyAppearance(settings) {
  const root = document.documentElement;
  root.dataset.theme = ['light', 'dark'].includes(settings.theme) ? settings.theme : 'system';
  const glass = settings.glass;
  root.dataset.glass = Number.isFinite(glass) && glass > 0 ? 'on' : 'off';
  root.style.setProperty('--glass-mix', `${Number.isFinite(glass) ? Math.min(48, Math.max(0, glass) * .48) : 0}%`);
  const font = settings.font;
  root.style.fontFamily = font === 'mono' ? 'var(--mono)' : typeof font === 'string' && font !== 'system' && /^[\p{L}\p{N} ._-]{1,100}$/u.test(font) ? `"${font}", var(--sans)` : '';
  root.style.fontSize = Number.isFinite(settings.fontSize) ? `${Math.min(28, Math.max(11, settings.fontSize))}px` : '';
  if (Number.isFinite(settings.lineHeight)) root.style.setProperty('--leading', Math.min(2.2, Math.max(1.1, settings.lineHeight)));
  else root.style.removeProperty('--leading');
}

function settingsFields(settings) {
  const numbers = (key, label, min, max, step = 1) => field(key, label, {
    type: 'number', required: true, min, max, step, value: settings[key],
  });
  const fontChoices = fonts.some(([key]) => key === settings.font) || !settings.font ? fonts : [...fonts, [settings.font, settings.font]];
  const group = (title, ...fields) => panel(title, h('div', { className: 'section-body setting-grid' }, fields));
  return [group('外观', field('theme', '主题', { choices: [['system', '跟随系统'], ['light', '浅色'], ['dark', '深色']], value: settings.theme }),
    numbers('glass', '导航毛玻璃（0 至 100）', 0, 100), field('font', '字体', { choices: fontChoices, value: settings.font || 'system' }),
    numbers('fontSize', '字号（px）', 11, 28), numbers('lineHeight', '行高', 1.1, 2.2, 'any')),
  group('启动与托盘', check('autostart', '登录时启动', settings.autostart), check('minimizeToTray', '最小化到托盘', settings.minimizeToTray),
    check('closeToTray', '关闭窗口时保留在托盘', settings.closeToTray), field('hotkey', '全局快捷键', { value: settings.hotkey, help: '留空时不注册快捷键。' })),
  group('审计保留', numbers('auditRetentionDays', '保留天数', 1, 3650), numbers('auditMaxEntries', '最多保留条数', 10, 500000))];
}

async function settingsView(ctx) {
  const settings = await ctx.call('settings.get');
  if (ctx.active()) applyAppearance(settings);
  const form = h('form', { autocomplete: 'off' }, settingsFields(settings),
    h('div', { className: 'actions settings-footer' }, h('button', { type: 'submit', className: 'primary' }, '保存设置')));
  form.addEventListener('submit', (event) => {
    event.preventDefault();
    const data = new FormData(form);
    const patch = Object.fromEntries(['theme', 'font', 'hotkey', 'glass', 'fontSize', 'lineHeight', 'auditRetentionDays', 'auditMaxEntries',
      'autostart', 'minimizeToTray', 'closeToTray'].map((key) => {
      const raw = valueOf(data, key);
      return [key, ['autostart', 'minimizeToTray', 'closeToTray'].includes(key) ? checked(data, key) : typeof settings[key] === 'number' ? Number(raw) : raw];
    }));
    void ctx.run(async () => {
      const updated = await ctx.call('settings.save', { patch });
      applyAppearance(updated);
      return updated;
    }, { reload: true, success: '设置已保存。' });
  });
  return { sections: [form] };
}

export const workspacePages = {
  favorite: { title: '收藏', description: '按分组和标签整理常用网页，按需截取预览。', render: favoriteView },
  mcp: { title: 'MCP', description: '复制连接配置，仅用于受信任的本机客户端。', render: mcpView },
  audit: { title: '审计日志', description: '查看、筛选和导出 MCP 调用记录；保留期限在设置中调整。', render: auditView },
  backup: { title: '备份', description: '导出受密码保护的备份，或从备份文件恢复。', render: backupView },
  settings: { title: '设置', description: '调整外观、Windows 托盘行为和审计保留规则。', render: settingsView },
};
