import {
  actions, button, check, checked, code, collection, empty, field, formGrid, h,
  mutationId, pageSlice, pagination, panel, requiredText, search, table, textMatches,
  textOf, valueOf,
} from './components.js';

const modeNames = { service: 'Windows 服务', executable: '本地可执行程序' };
const normalizeMode = (mode) => mode === 'process' ? 'executable' : mode;
const statusNames = { running: '运行中', stopped: '已停止', error: '检测失败', unknown: '未检测', unmanaged: '未由环境坞启动', paused: '已暂停', starting: '正在启动', stopping: '正在停止' };
const healthNames = { reachable: 'TCP 可达', unreachable: 'TCP 不可达', unavailable: '无可探测 TCP 监听', unknown: 'TCP 探测结果未知', notProbed: '未探测 TCP' };
const editButton = (item, run) => button('编辑', () => run(item), '', `编辑 ${item.name}`);

function middlewareStatus({ status, health, ports, detail }) {
  const running = status === 'running';
  const state = !running || health === 'reachable' ? status : health === 'unreachable' ? 'error' : 'unknown';
  const label = statusNames[status] || status || '未检测';
  const probe = running ? healthNames[health] || healthNames.notProbed : '';
  return h('div', {}, h('span', { className: 'status', 'data-state': state }, probe ? `${label} · ${probe}` : label),
    ports?.length ? h('div', { className: 'muted mono' }, `端口 ${ports.join(', ')}`) : null,
    detail && h('div', { className: 'muted' }, detail));
}

function saveMiddleware(ctx, item, candidate = false) {
  const mode = field('mode', '运行方式', { choices: Object.entries(modeNames), value: normalizeMode(item?.mode) || 'service' });
  const service = field('service', 'Windows 服务名', { value: item?.service });
  const executable = field('executable', '可执行文件路径', { value: item?.executable });
  const workDir = field('workDir', '工作目录', { value: item?.workDir });
  const args = field('args', '启动参数', { value: item?.args?.join('\n'), multiline: true, full: true, help: '每行一个参数，不经过命令行分词。' });
  const syncMode = () => {
    const isService = mode.querySelector('select').value === 'service';
    service.hidden = !isService;
    service.querySelector('input').required = isService;
    executable.hidden = workDir.hidden = args.hidden = isService;
    executable.querySelector('input').required = !isService;
  };
  mode.addEventListener('change', syncMode);
  syncMode();
  const fields = formGrid(field('name', '实例名称', { value: item?.name, required: true }),
    field('kind', '中间件类型', { value: item?.kind, required: true, placeholder: '例如 Redis' }),
    field('version', '版本', { value: item?.version }), mode, service, executable, workDir, args);
  ctx.prompt({ title: item?.id && !candidate ? '编辑中间件' : '登记中间件', fields, onSubmit: async (form) => {
    const isService = valueOf(form, 'mode') === 'service';
    const payload = {
      ...(!candidate && mutationId(item)), name: requiredText(form, 'name', '实例名称'), kind: requiredText(form, 'kind', '中间件类型'),
      version: textOf(form, 'version'), mode: isService ? 'service' : 'executable',
      service: isService ? requiredText(form, 'service', '服务名') : '',
      executable: isService ? '' : requiredText(form, 'executable', '可执行文件路径'),
      workDir: isService ? '' : textOf(form, 'workDir'),
      args: isService ? [] : valueOf(form, 'args').split(/\r?\n/).filter((arg) => arg.length),
    };
    await ctx.task(() => ctx.call('middleware.save', payload), { reload: true, success: '中间件已保存。' });
  } });
}

function saveScene(ctx, items, initialIds = [], item) {
  const selected = new Set(item?.ids || initialIds);
  const fields = formGrid(field('name', '场景名称', { required: true, value: item?.name, full: true }),
    h('fieldset', { className: 'full' }, h('legend', {}, '场景包含的中间件'),
      h('div', { className: 'check-list' }, items.map(({ id, name }) => check('ids', name, selected.has(id), id)))));
  ctx.prompt({ title: item ? '编辑场景' : '新建场景', fields, onSubmit: async (form) => {
    const ids = form.getAll('ids');
    if (!ids.length) throw new Error('请至少选择一个已登记的中间件。');
    await ctx.task(() => ctx.call('scene.save', { ...mutationId(item), name: requiredText(form, 'name', '场景名称'), ids }),
      { reload: true, success: '场景已保存。' });
  } });
}

function runMiddleware(ctx, registered, action, payload, stop) {
  const run = () => ctx.call(action, payload);
  const options = { reload: true, resultItems: registered };
  if (stop) {
    ctx.prompt({ title: '停止实例', fields: h('p', {}, '停止所选中间件可能中断依赖它们的本地应用。'),
      label: '停止', danger: true, onSubmit: () => ctx.task(run, options) });
  } else void ctx.run(run, options);
}

function scenesPanel(ctx, items, result) {
  if (result.status === 'rejected') return panel('场景', empty('无法读取场景', result.reason?.message || '请重试。', button('重试', ctx.reload)));
  const byId = new Map(items.map((item) => [item.id, item.name]));
  const rows = result.value.map((item) => ({ key: item.id, label: item.name,
    cells: [item.name, item.ids.map((id) => byId.get(id) || '未登记实例').join('、') || '未选择实例'],
    controls: [button('启动', () => runMiddleware(ctx, items, 'scene.run', { id: item.id, operation: 'start' }), '', `启动 ${item.name}`),
      button('停止', () => runMiddleware(ctx, items, 'scene.run', { id: item.id, operation: 'stop' }, true), '', `停止 ${item.name}`),
      editButton(item, () => saveScene(ctx, items, [], item)), button('删除', () => ctx.remove({
        title: '删除场景', description: `删除「${item.name}」不会停止中间件。`, action: 'scene.delete', payload: { ids: [item.id] },
      }), 'danger', `删除 ${item.name}`)],
  }));
  const add = button('新建场景', () => saveScene(ctx, items));
  add.disabled = !items.length;
  return panel('场景', rows.length ? table({ title: '场景', columns: ['名称', '中间件', '操作'], rows }) :
    empty('没有场景', '将常用的中间件组合成场景，即可一起启停。'), add);
}

function detectPanel(ctx, candidates, area, registered) {
  const page = pageSlice(candidates, ctx.state.candidatePage || 0);
  const rows = page.rows.map((item, index) => {
    const mode = normalizeMode(item.mode);
    const existing = registered.some((saved) => normalizeMode(saved.mode) === mode && (mode === 'service'
      ? saved.service && saved.service.toLowerCase() === item.service?.toLowerCase()
      : saved.executable && saved.executable.toLowerCase() === item.executable?.toLowerCase() && JSON.stringify(saved.args || []) === JSON.stringify(item.args || [])));
    const save = button(existing ? '已登记' : '登记', () => saveMiddleware(ctx, item, true), '', `登记 ${item.name}`);
    save.disabled = existing;
    return { key: item.id ?? index, label: item.name, cells: [item.name, item.kind, code(item.service || item.executable)], controls: [save] };
  });
  area.replaceChildren(panel('检测结果', candidates.length ? h('div', {},
    table({ title: '检测结果', columns: ['实例', '类型', '来源', '操作'], rows }),
    pagination(page, candidates.length, (index) => { ctx.state.candidatePage = index; detectPanel(ctx, candidates, area, registered); })) :
    empty('未发现候选实例', '可以手动登记已知的 Windows 服务或本地进程。')));
  area.hidden = false;
}

async function middlewareView(ctx) {
  const [instances, scenes] = await Promise.allSettled([ctx.list('middleware.list'), ctx.list('scene.list')]);
  if (instances.status === 'rejected') throw instances.reason;
  const items = instances.value;
  const detectArea = h('div', { className: 'candidate-area', hidden: true, 'aria-live': 'polite' });
  if (ctx.state.candidates) detectPanel(ctx, ctx.state.candidates, detectArea, items);
  const detect = button('检测本机', async () => {
    const result = await ctx.run(async () => {
      const response = await ctx.call('middleware.detect');
      if (!Array.isArray(response.items)) throw new Error('本地接口未返回有效检测结果。');
      return response;
    });
    if (!result || !ctx.active()) return;
    const { items: found, warning } = result;
    ctx.state.candidatePage = 0;
    ctx.state.candidates = found;
    detectPanel(ctx, found, detectArea, items);
    if (warning) ctx.notify(`检测部分完成：${warning}`, true);
  });
  const selection = ctx.select('registered', items);
  const control = (ids, operation) => runMiddleware(ctx, items, 'middleware.control', { ids, operation }, operation === 'stop');
  const remove = (ids) => ctx.remove({ title: '移除登记', description: `移除所选 ${ids.length} 条登记，不会卸载中间件。`,
    action: 'middleware.delete', payload: { ids }, after: selection.clear });
  const content = h('div');
  const update = (index = 0) => {
    const page = pageSlice(items, index);
    content.replaceChildren(...collection({ title: '已登记实例', columns: ['实例', '类型 / 版本', '状态', '操作'], items: page.rows,
      row: (item) => ({ key: item.id, label: item.name,
        cells: [h('div', {}, item.name, h('div', { className: 'muted mono' }, item.service || item.executable)),
          [item.kind, item.version].filter(Boolean).join(' / '), middlewareStatus(item)],
        controls: [editButton(item, () => saveMiddleware(ctx, item))] }),
      selection: items.length ? selection : null, commands: [['启动', (ids) => control(ids, 'start')], ['停止', (ids) => control(ids, 'stop')],
        ['保存为场景', (ids) => saveScene(ctx, items, ids)], ['移除', remove, 'danger']],
      emptyTitle: '还没有登记中间件', emptyBody: '先检测本机，选择需要管理的实例；也可以手动登记。',
    }).filter(Boolean), ...(page.last ? [pagination(page, items.length, update)] : []));
  };
  update();
  return { actions: [button('刷新状态', ctx.reload), detect, button('登记中间件', () => saveMiddleware(ctx), 'primary')],
    sections: [panel('已登记实例', content), detectArea, scenesPanel(ctx, items, scenes)] };
}

function editConfig(ctx, item) {
  const fields = formGrid(field('name', '名称', { required: true, value: item?.name }),
    field('type', '类型', { required: true, value: item?.type, help: '网页类型填写 web，可直接打开。' }),
    field('environment', '环境', { value: item?.environment, required: true }), field('address', '地址', { value: item?.address, required: true }),
    field('username', '用户名', { value: item?.username, autocomplete: 'off' }),
    field('password', '秘密', { type: 'password', autocomplete: 'new-password', help: item?.hasSecret ? '已保存秘密。留空保留原值。' : '保存后不会在列表中显示。' }),
    item?.hasSecret && check('clearSecret', '清除已保存的秘密'), check('aiBlocked', '禁止 AI 读取此配置', item?.aiBlocked),
    field('note', '备注', { multiline: true, full: true, value: item?.note }));
  ctx.prompt({ title: item ? '编辑环境配置' : '新建环境配置', fields, onSubmit: async (form) => {
    const password = valueOf(form, 'password');
    const clear = checked(form, 'clearSecret');
    if (clear && password) throw new Error('请在替换秘密和清除秘密之间选择一种。');
    const payload = { ...mutationId(item), name: requiredText(form, 'name', '名称'), type: requiredText(form, 'type', '类型'),
      environment: requiredText(form, 'environment', '环境'), address: requiredText(form, 'address', '地址'), username: textOf(form, 'username'),
      aiBlocked: checked(form, 'aiBlocked'), note: valueOf(form, 'note'), ...(clear || password ? { password } : {}) };
    await ctx.task(() => ctx.call('config.save', payload), { reload: true, success: '环境配置已保存。' });
  } });
}

async function viewConfigSecret(ctx, item) {
  const details = await ctx.run(() => ctx.call('config.get', { id: item.id }));
  if (!details || !ctx.active()) return;
  ctx.prompt({ title: `查看秘密：${item.name}`, fields: h('div', {},
    h('p', { className: 'muted' }, '此内容仅在当前对话框中显示。'),
    h('p', {}, typeof details.password === 'string' && details.password ? h('code', { className: 'credential-value' }, details.password) : '没有保存秘密。')) });
}

async function configView(ctx) {
  const items = await ctx.list('config.list');
  const selection = ctx.select('configs', items);
  const content = h('div');
  const remove = (ids) => ctx.remove({ title: '删除环境配置', description: `删除所选 ${ids.length} 项配置及其保存的秘密。`,
    action: 'config.delete', payload: { ids }, after: selection.clear });
  const move = (ids) => ctx.prompt({ title: '批量更改环境', label: '应用',
    fields: field('environment', '目标环境', { required: true, help: `应用到已选的 ${ids.length} 项配置。` }),
    onSubmit: (form) => ctx.task(() => ctx.call('config.batch', { ids, environment: requiredText(form, 'environment', '目标环境') }),
      { reload: true, success: '所选配置的环境已更新。' }),
  });
  const update = (index = 0) => {
    const query = ctx.state.query || '';
    const filtered = items.filter((item) => textMatches(query, [item.name, item.type, item.environment, item.address, item.username, item.note]));
    const page = pageSlice(filtered, index);
    const contents = collection({ title: '配置列表', columns: ['名称', '环境 / 类型', '地址', '访问', '操作'], items: page.rows,
      row: (item) => ({ key: item.id, label: item.name, cells: [item.name, [item.environment, item.type].filter(Boolean).join(' / '), code(item.address),
        [item.hasSecret ? '秘密已保存' : '无秘密', item.aiBlocked && 'AI 已限制'].filter(Boolean).join(' / ')],
      controls: [editButton(item, () => editConfig(ctx, item)), item.hasSecret && button('查看秘密', () => viewConfigSecret(ctx, item), '', `查看 ${item.name} 的秘密`),
        item.type === 'web' && button('打开', () => ctx.run(() => ctx.call('config.open', { id: item.id })), '', `打开 ${item.name}`),
        button('复制引用', () => ctx.run(() => ctx.call('config.copy', { id: item.id }), { success: '无秘密引用已复制。' }), '', `复制 ${item.name} 的引用`)] }),
      selection: items.length ? selection : null, commands: [['更改环境', move], ['删除', remove, 'danger']],
      filtered: Boolean(query.trim()), emptyTitle: '还没有环境配置', emptyBody: '添加连接地址、账号和秘密，在此处统一查找。',
    });
    content.replaceChildren(...contents.filter(Boolean), ...(page.last ? [pagination(page, filtered.length, update)] : []));
  };
  update();
  return { actions: [button('新建配置', () => editConfig(ctx), 'primary')], sections: [panel('配置列表', h('div', {},
    h('div', { className: 'toolbar' }, search('搜索', ctx.state.query || '', (value) => { ctx.state.query = value; update(); })), content))] };
}

function editEnv(ctx, scope, item) {
  const fields = formGrid(field('name', '变量名', { required: true, readOnly: Boolean(item), value: item?.name, full: true }),
    field('value', '变量值', { value: item?.value, multiline: true, full: true, autocomplete: 'off' }));
  ctx.prompt({ title: item ? '编辑环境变量' : '新增环境变量', fields, onSubmit: async (form) => {
    const name = requiredText(form, 'name', '变量名');
    if (name.includes('=')) throw new Error('变量名不能包含等号。');
    await ctx.task(() => ctx.call('env.save', { scope, name, value: valueOf(form, 'value') }),
      { reload: true, success: '环境变量已保存；已运行的应用可能需要重启。' });
  } });
}

async function envView(ctx) {
  const { scope } = ctx.state;
  const items = await ctx.list('env.list', { scope });
  const selection = ctx.select(scope, items, 'name');
  const remove = (names) => ctx.remove({ title: '删除环境变量', description: `从${scope === 'system' ? '系统' : '当前用户'}环境删除 ${names.length} 个变量。`,
    action: 'env.delete', payload: { scope, names }, after: selection.clear });
  const selector = h('select', { 'aria-label': '作用范围', onChange: (event) => { ctx.state.scope = event.target.value; void ctx.reload(); } },
    h('option', { value: 'user' }, '当前用户'), h('option', { value: 'system' }, '系统'));
  selector.value = scope;
  const content = h('div');
  const update = (index = 0) => {
    const page = pageSlice(items, index);
    const showValues = ctx.state.showValues;
    content.replaceChildren(...collection({ title: '变量列表', columns: ['名称', '值', '操作'], items: page.rows,
      row: (item) => ({ key: item.name, label: item.name, cells: [code(item.name), showValues ? h('code', {}, item.value === '' ? '空值' : item.value) : '已隐藏'],
        controls: [editButton(item, () => editEnv(ctx, scope, item))] }),
      selection: items.length ? selection : null, commands: [['删除', remove, 'danger']],
      emptyTitle: '此范围没有环境变量', emptyBody: '选择另一作用范围，或新增一个变量。',
    }).filter(Boolean), ...(page.last ? [pagination(page, items.length, update)] : []));
  };
  update();
  const visibility = button(ctx.state.showValues ? '隐藏变量值' : '显示变量值', () => {
    ctx.state.showValues = !ctx.state.showValues;
    const label = ctx.state.showValues ? '隐藏变量值' : '显示变量值';
    visibility.textContent = label;
    visibility.setAttribute('aria-label', label);
    update();
  });
  return { actions: [button('新增变量', () => editEnv(ctx, scope), 'primary')], sections: [panel('变量列表', h('div', {},
    h('div', { className: 'toolbar' }, h('label', {}, '作用范围', selector), actions(visibility)), content))] };
}

export const environmentPages = {
  middleware: { title: '中间件', description: '检测本机实例，登记后可批量启停并保存为场景。', render: middlewareView },
  config: { title: '环境配置', description: '按环境查找连接配置，单独保存秘密。', render: configView },
  env: { title: '环境变量', description: '查看和维护 Windows 的用户及系统环境变量。', render: envView },
};
