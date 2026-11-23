import {
  actions, batchBar, button, check, checked, code, comboField, empty, field, formGrid, h, mutationId,
  iconButton, pageSlice, pagination, panel, requiredText, safeThumbnail, search, sortBy, table, textMatches, textOf, tokens, valueOf,
} from './components.js';

function listSort(state, refresh) {
  return { ...state.sort, onChange(key) {
    const direction = state.sort?.key === key && state.sort.direction === 'asc' ? 'desc' : 'asc';
    state.sort = { key, direction };
    refresh();
  } };
}

function editFavorite(ctx, { groups, tags }, item) {
  const fields = formGrid(field('name', '名称', { required: true, value: item?.name }),
    comboField('group', '分组', { value: item?.group, options: groups }),
    field('url', '网页地址', { type: 'url', required: true, full: true, value: item?.url, placeholder: 'https://example.com' }),
    comboField('tags', '标签', { full: true, value: item?.tags?.join(', '), options: tags, help: '用逗号分隔多个标签。' }),
    field('description', '说明', { full: true, multiline: true, value: item?.description }));
  ctx.prompt({ title: item ? '编辑收藏' : '新增收藏', fields, size: 'form', onSubmit: async (form) => {
    const url = new URL(requiredText(form, 'url', '网页地址'));
    if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) throw new Error('请输入不含凭据的 HTTP 或 HTTPS 网页地址。');
    const payload = { ...mutationId(item), url: url.href, name: requiredText(form, 'name', '名称'),
      group: textOf(form, 'group'), tags: tokens(valueOf(form, 'tags')), description: valueOf(form, 'description') };
    await ctx.task(() => ctx.call('favorite.save', payload), { reload: true, success: '收藏已保存。' });
  } });
}

function favoriteRow(ctx, item, capturePreview, edit) {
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
  controls: [iconButton('open', `打开 ${item.name}`, () => ctx.run(() => ctx.call('favorite.open', { id: item.id }))),
    iconButton('image', `截取 ${item.name}`, capture), iconButton('edit', `编辑 ${item.name}`, () => edit(item))] };
}

async function favoriteView(ctx) {
  const items = await ctx.list('favorite.list');
  const previews = new Map();
  const unique = (values) => [...new Set(values.filter(Boolean))].sort((left, right) => left.localeCompare(right, 'zh-CN'));
  const groups = unique(items.map((item) => item.group));
  const tags = unique(items.flatMap((item) => item.tags || []));
  const edit = (item) => editFavorite(ctx, { groups, tags }, item);
  const add = () => edit();
  const selection = ctx.select('favorites', items);
  const content = h('div', { className: 'list-stack' });
  const remove = (ids) => ctx.remove({ title: '删除收藏', description: `删除所选 ${ids.length} 条收藏及其截图。`,
    action: 'favorite.delete', payload: { ids }, after: selection.clear });
  const clearFilters = () => {
    Object.assign(ctx.state, { query: '', group: '', tag: '' });
    selection.clear();
    for (const control of toolbar.querySelectorAll('input, select')) control.value = '';
    update();
    searchControl.querySelector('input').focus();
  };
  const columns = [{ label: '名称 / 地址', key: 'name' }, { label: '分组', key: 'group' },
    { label: '标签', key: 'tags' }, { label: '截图', key: 'thumbnail' }, { label: '操作' }];
  const accessors = {
    name: (item) => item.name,
    group: (item) => item.group,
    tags: (item) => item.tags?.join(', '),
    thumbnail: (item) => Number(Boolean(safeThumbnail(previews.get(item.id) || item.thumbnail))),
  };
  const update = (index = 0) => {
    const { query = '', group, tag } = ctx.state;
    const filtered = items.filter((item) => (!group || item.group === group) && (!tag || item.tags?.includes(tag)) &&
      textMatches(query, [item.name, item.url, item.group, item.description, ...(item.tags || [])]));
    selection.retain(filtered);
    const sort = listSort(ctx.state, update);
    const sorted = sortBy(filtered, sort.key, sort.direction, accessors);
    const page = pageSlice(sorted, index);
    const bar = items.length ? batchBar(selection, [['删除', remove, 'danger']]) : null;
    const list = page.rows.length ? table({ title: '收藏列表', columns, sort,
      rows: page.rows.map((item) => favoriteRow(ctx, item, previews, edit)), selection, buttons: bar }) :
      items.length ? empty('没有匹配的项目', '清除搜索词或筛选条件以查看全部收藏。', button('清除筛选', clearFilters)) :
        empty('没有收藏', '添加常用网页，按分组或标签整理；截图只在你主动请求时生成。', button('新增收藏', add, 'primary'));
    content.replaceChildren(...[bar?.node, list, page.last && pagination(page, sorted.length, update)].filter(Boolean));
  };
  const filter = (key, label, options) => {
    if (ctx.state[key] && !options.includes(ctx.state[key])) ctx.state[key] = '';
    const select = h('select', { onChange: (event) => { ctx.state[key] = event.target.value; selection.clear(); update(); } },
      h('option', { value: '' }, '全部'), options.map((name) => h('option', { value: name }, name)));
    select.value = ctx.state[key] || '';
    return h('label', {}, label, select);
  };
  const searchControl = search('搜索', ctx.state.query || '', (value) => { ctx.state.query = value; selection.clear(); update(); });
  const toolbar = h('div', { className: 'toolbar' }, searchControl,
    actions(filter('group', '分组', groups), filter('tag', '标签', tags)));
  update();
  const clear = () => ctx.prompt({ title: '清空截图缓存', label: '清空', danger: true,
    fields: h('p', {}, '删除所有已生成的网页截图，不移除收藏。'),
    onSubmit: () => ctx.task(() => ctx.call('favorite.clearCache'), { reload: true, success: '截图缓存已清空。' }) });
  return { actions: [button('清空截图缓存', clear), button('新增收藏', add, 'primary')], sections: [panel('收藏列表', h('div', { className: 'list-stack' }, toolbar, content))] };
}

async function mcpView(ctx) {
  const items = await ctx.list('mcp.list');
  const body = h('div', { className: 'list-stack' });
  const columns = [{ label: '客户端', key: 'name' }, { label: '说明', key: 'description' }, { label: '操作' }];
  const accessors = { name: (item) => item.name, description: (item) => item.description };
  const update = (index = 0) => {
    const sort = listSort(ctx.state, update);
    const sorted = sortBy(items, sort.key, sort.direction, accessors);
    const page = pageSlice(sorted, index);
    body.replaceChildren(table({ title: '客户端配置', columns, sort, rows: page.rows.map((item) => ({
      key: item.id, label: item.name, cells: [item.name, item.description || '未填写'], controls: [iconButton('copy', `复制 ${item.name} 的配置`,
        () => ctx.run(() => ctx.call('mcp.copy', { id: item.id }), { success: 'MCP 配置已复制。' }))],
    })) }), ...(page.last ? [pagination(page, sorted.length, update)] : []));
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
  // 记录被保留策略清理后，较深的页码会变成空页；直接回到第一页。
  if (offset > 0 && !items.length) {
    ctx.state.auditOffset = 0;
    return auditView(ctx);
  }
  const content = h('div', { className: 'list-stack' });
  const columns = [{ label: '时间', key: 'time' }, { label: '操作', key: 'action' }, { label: '对象', key: 'target' },
    { label: '结果', key: 'result' }, { label: '详情', key: 'details' }];
  const accessors = {
    time: (item) => Date.parse(item.time) || 0,
    action: (item) => item.action,
    target: (item) => item.target,
    result: (item) => item.result,
    details: (item) => formatDetails(item.details),
  };
  const go = (next) => { ctx.state.auditOffset = next; void ctx.reload(); };
  const update = () => {
    const query = ctx.state.query || '';
    const filtered = items.filter(({ action, target, result, details }) => textMatches(query, [action, target, result, formatDetails(details)]));
    const sort = listSort(ctx.state, () => {
      if (offset === 0) update();
      else go(0);
    });
    const sorted = sortBy(filtered, sort.key, sort.direction, accessors);
    content.replaceChildren(sorted.length ? table({ title: '操作记录', columns, sort,
      rows: sorted.map((item) => ({ key: item.id, label: item.action, cells: [auditTime(item.time), item.action, item.target, item.result, formatDetails(item.details) || '无'] })),
    }) : empty(query.trim() ? '此页没有匹配的记录' : '没有审计记录', query.trim() ? '清除搜索词，或浏览其他页。' : '操作日志会在产生记录后显示在这里。'));
  };
  update();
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
  const exportAll = button('导出全部日志', () => ctx.run(() => ctx.call('audit.export'), { success: '审计日志已导出。' }));
  exportAll.title = '导出全部保留的日志，不受当前页或筛选条件限制。';
  return { actions: [exportAll, clear],
    sections: [panel('操作记录', h('div', { className: 'list-stack' }, h('div', { className: 'toolbar' }, search('筛选此页', ctx.state.query || '', (value) => { ctx.state.query = value; update(); })),
      content, h('footer', { className: 'panel-footer' }, h('small', {}, `第 ${offset / AUDIT_LIMIT + 1} 页，每页最多 ${AUDIT_LIMIT} 条`), actions(previous, next))))] };
}

function formatImportSummary(result) {
  const added = Number(result?.added || 0);
  const updated = Number(result?.updated || 0);
  const skipped = Number(result?.skipped || 0);
  const parts = [];
  if (added > 0) parts.push(`新增 ${added} 条`);
  if (updated > 0) parts.push(`覆盖 ${updated} 条`);
  if (skipped > 0) parts.push(`跳过 ${skipped} 条`);
  if (!parts.length) return '备份已导入（备份中无记录）。';
  return `备份已导入：${parts.join('，')}。`;
}

function backupView(ctx) {
  const open = (operation) => {
    const exporting = operation === 'export';
    const label = exporting ? '导出备份' : '导入备份';
    ctx.prompt({ title: label, label, fields: formGrid(
      field('password', exporting ? '备份密码' : '解锁密码', {
        type: 'password', required: true, minLength: 8, maxLength: 4096, autocomplete: 'new-password', full: true,
        help: exporting ? '至少 8 个字符，用于加密保护备份。' : '使用导出备份时设置的密码。',
      }),
      exporting && field('confirmPassword', '确认密码', {
        type: 'password', required: true, minLength: 8, maxLength: 4096, autocomplete: 'new-password', full: true,
        help: '请再次输入相同密码，避免输错导致后续无法解锁。',
      }),
      !exporting && field('mode', '遇到重复记录时', {
        type: 'select', value: 'skip', full: true,
        options: [
          ['skip', '跳过已存在（推荐：保留本机已有项，仅导入新记录）'],
          ['overwrite', '覆盖已存在（用备份替换本机同 ID 记录）'],
          ['strict', '遇冲突中止（任一 ID 重复则整批不写入）'],
        ],
        help: '按记录 ID 判定重复（界面设置固定为同一 ID）。',
      }),
      !exporting && h('p', { className: 'muted full' }, h('strong', {}, '只导入来源可信的备份。'),
        '导入前会校验完整备份文件；如发生校验或写入错误，整批事务会回滚。'),
    ),
    onSubmit: (form) => ctx.task(async () => {
      const password = valueOf(form, 'password');
      if (exporting && password !== valueOf(form, 'confirmPassword')) {
        throw new Error('两次输入的备份密码不一致。');
      }
      const payload = exporting ? { password } : { password, mode: valueOf(form, 'mode') || 'skip' };
      const result = await ctx.call(`backup.${operation}`, payload);
      if (!exporting && !result.cancelled) {
        const settings = await ctx.call('settings.get').catch(() => null);
        if (settings) applyAppearance(settings);
      }
      return result;
    }, { success: exporting ? '备份已导出。' : formatImportSummary }) });
  };
  return { sections: [panel('迁移与恢复', h('div', { className: 'section-body' },
    h('p', { className: 'muted' }, '使用密码保护本地备份。文件由系统对话框选择并写入，不会上传。'),
    h('div', { className: 'actions backup-actions' }, button('导出备份', () => open('export'), 'primary'), button('导入备份', () => open('import')))))] };
}

const fonts = [['system', '系统默认'], ['mono', '等宽'], ['Segoe UI', 'Segoe UI'], ['Microsoft YaHei UI', '微软雅黑 UI'], ['Cascadia Mono', 'Cascadia Mono']];
const themes = [['system', '跟随系统'], ['light', '浅色'], ['dark', '深色'], ['midnight', '午夜蓝'],
  ['forest', '松林绿'], ['violet', '暮紫'], ['sand', '暖砂']];
const themeId = (value) => themes.some(([id]) => id === value) ? value : 'system';
const glassLevel = (value) => Number.isFinite(value) ? Math.min(100, Math.max(0, value)) : 0;

function applyPalette({ theme, glass, glassTransparency = glass }) {
  const root = document.documentElement;
  const transparency = glassLevel(glassTransparency);
  const blur = glassLevel(glass);
  root.dataset.theme = themeId(theme);
  root.dataset.glass = transparency > 0 ? 'on' : 'off';
  root.style.setProperty('--glass-mix', `${transparency}%`);
  root.style.setProperty('--glass-filter', blur ? `blur(${blur * .24}px)` : 'none');
}

export function applyAppearance(settings) {
  applyPalette(settings);
  const root = document.documentElement;
  const font = settings.font;
  root.style.fontFamily = font === 'mono' ? 'var(--mono)' : typeof font === 'string' && font !== 'system' && /^[\p{L}\p{N} ._-]{1,100}$/u.test(font) ? `"${font}", var(--sans)` : '';
  root.style.fontSize = Number.isFinite(settings.fontSize) ? `${Math.min(28, Math.max(11, settings.fontSize))}px` : '';
  if (Number.isFinite(settings.lineHeight)) root.style.setProperty('--leading', Math.min(2.2, Math.max(1.1, settings.lineHeight)));
  else root.style.removeProperty('--leading');
}

function glassSlider(name, label, value) {
  const intensity = glassLevel(value);
  const id = `${name}-slider`;
  const output = h('output', { className: 'glass-value', for: id }, `${intensity}%`);
  const slider = h('input', { type: 'range', name, id, min: 0, max: 100, step: 1, value: intensity,
    'aria-valuetext': `${intensity}%`, onInput: ({ target }) => {
      output.value = `${target.value}%`;
      target.setAttribute('aria-valuetext', output.value);
    } });
  return h('div', { className: 'glass-setting' }, h('label', { htmlFor: id }, label),
    h('div', { className: 'glass-slider' }, slider, output));
}

function paletteFields(settings) {
  const selected = themeId(settings.theme);
  const themeOptions = h('fieldset', { className: 'theme-options full' }, h('legend', {}, '主题'), themes.map(([id, label]) =>
    h('label', { className: 'theme-option' }, h('input', { type: 'radio', name: 'theme', value: id, checked: id === selected }),
      h('span', { className: 'theme-swatch', 'data-theme': id, 'aria-hidden': 'true' }), label)));
  return [themeOptions, h('fieldset', { className: 'glass-options' }, h('legend', {}, '侧栏毛玻璃'),
    glassSlider('glassTransparency', '透明度', settings.glassTransparency ?? settings.glass),
    glassSlider('glass', '模糊强度', settings.glass))];
}

function settingsFields(settings) {
  const numbers = (key, label, min, max, step = 1, help) => field(key, label, {
    type: 'number', required: true, min, max, step, value: settings[key], help,
  });
  const fontChoices = fonts.some(([key]) => key === settings.font) || !settings.font ? fonts : [...fonts, [settings.font, settings.font]];
  const group = (title, ...fields) => panel(title, h('div', { className: 'section-body setting-grid' }, fields));
  return [group('外观', ...paletteFields(settings), field('font', '字体', { choices: fontChoices, value: settings.font || 'system' }),
    numbers('fontSize', '字号（px）', 11, 28), numbers('lineHeight', '行高', 1.1, 2.2, 'any')),
  group('启动与托盘', h('div', { className: 'autostart-setting' }, check('autostart', '开机启动', settings.autostart), h('small', {}, '登录 Windows 后自动打开 EnvDock。')), check('minimizeToTray', '最小化到托盘', settings.minimizeToTray),
    check('closeToTray', '关闭窗口时保留在托盘', settings.closeToTray), field('hotkey', '全局快捷键', { value: settings.hotkey, help: '留空时不注册快捷键。', sizeHint: 'medium' })),
  group('审计保留', numbers('auditRetentionDays', '保留天数', 1, 3650), numbers('auditMaxEntries', '最多保留条数', 10, 500000))];
}

async function settingsView(ctx) {
  let settings = await ctx.call('settings.get');
  if (ctx.active()) applyAppearance(settings);
  const form = h('form', { autocomplete: 'off' }, settingsFields(settings),
    h('div', { className: 'actions settings-footer' }, h('button', { type: 'submit', className: 'primary' }, '保存设置')));
  const paletteInputs = ['theme', 'glass', 'glassTransparency'];
  const preview = () => {
    const inputs = form.elements;
    applyPalette({ theme: inputs.namedItem('theme').value, glass: inputs.namedItem('glass').valueAsNumber,
      glassTransparency: inputs.namedItem('glassTransparency').valueAsNumber });
  };
  form.addEventListener('input', ({ target }) => {
    if (paletteInputs.includes(target.name)) preview();
  });
  form.addEventListener('submit', (event) => {
    event.preventDefault();
    const data = new FormData(form);
    const patch = Object.fromEntries([...paletteInputs, 'font', 'hotkey', 'fontSize', 'lineHeight', 'auditRetentionDays', 'auditMaxEntries',
      'autostart', 'minimizeToTray', 'closeToTray'].map((key) => {
      const input = form.elements.namedItem(key);
      if (input.type === 'checkbox') return [key, checked(data, key)];
      const value = 'valueAsNumber' in input && (input.type === 'number' || input.type === 'range') ? input.valueAsNumber : valueOf(data, key);
      return [key, value];
    }));
    void ctx.run(async () => {
      settings = await ctx.call('settings.save', { patch });
      applyAppearance(settings);
      return settings;
    }, { reload: true, success: '设置已保存。' });
  });
  return { sections: [form], restoreAppearance: () => applyPalette(settings) };
}

export const workspacePages = {
  favorite: { list: true, title: '收藏', description: '按分组和标签整理常用网页，按需截取预览。', render: favoriteView },
  mcp: { list: true, title: 'MCP', description: '复制连接配置，仅用于受信任的本机客户端。', render: mcpView },
  audit: { list: true, title: '审计日志', description: '查看、筛选和导出 MCP 调用记录；保留期限在设置中调整。', render: auditView },
  backup: { title: '备份', description: '导出受密码保护的备份，或从备份文件恢复。', render: backupView },
  settings: { title: '设置', description: '调整外观、Windows 托盘行为和审计保留规则。', render: settingsView },
};
