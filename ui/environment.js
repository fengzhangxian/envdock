import {
  actions, batchBar, button, check, checked, code, collection, comboField, empty, field, formGrid, h,
  iconButton, mutationId, pageSlice, pagination, panel, requiredText, search, setButtonIcon,
  sortBy, table, textMatches, textOf, valueOf,
} from './components.js';

const builtinTypes = ['web', 'MySQL', 'PostgreSQL', 'Redis', 'MongoDB', 'MQTT', 'Kafka', 'RabbitMQ',
  'Elasticsearch', 'Apollo', 'Jenkins', '钉钉', 'MinIO', 'SSH'];
const builtinEnvironments = ['本机', '开发', '测试', '预发', '生产'];
const suggestions = (values, presets) => [...new Set([...values.filter(Boolean), ...presets])];

const modeNames = { service: 'Windows 服务', executable: '本地可执行程序' };
const normalizeMode = (mode) => mode === 'process' ? 'executable' : mode;
const statusNames = { running: '运行中', stopped: '已停止', error: '检测失败', unknown: '未检测', unmanaged: '未由环境坞启动', paused: '已暂停', starting: '正在启动', stopping: '正在停止' };
const healthNames = { reachable: 'TCP 可达', unreachable: 'TCP 不可达', unavailable: '无可探测 TCP 监听', unknown: 'TCP 探测结果未知', notProbed: '未探测 TCP' };
const editButton = (item, run) => iconButton('edit', `编辑 ${item.name}`, () => run(item));
const typeVersion = ({ kind, version }) => [kind, version].filter(Boolean).join(' / ');
const environmentType = ({ environment, type }) => [environment, type].filter(Boolean).join(' / ');
const statusOrder = (status) => status === 'running' ? 0 : status === 'stopped' ? 1 : 2;

function tableSort(state, stateKey, refresh) {
  const current = state[stateKey];
  return { ...current, onChange: (key) => {
    const previous = state[stateKey];
    const direction = previous?.key === key && previous.direction === 'asc' ? 'desc' : 'asc';
    state[stateKey] = { key, direction };
    refresh();
  } };
}

function sortableCollection({ sort, ...options }) {
  const { title, columns, items, row, selection, commands } = options;
  if (!items.length) return collection(options);
  const bar = batchBar(selection, commands);
  return [bar.node, table({ title, columns, rows: items.map(row), selection, buttons: bar, sort })];
}

const statusAliases = { startPending: 'starting', stopPending: 'stopping', continuePending: 'starting', pausePending: 'stopping' };
function middlewareStatus({ status, health, ports, detail }) {
  const current = statusAliases[status] || status;
  const running = current === 'running';
  const state = !running || health === 'reachable' ? current : health === 'unreachable' ? 'error' : 'unknown';
  const label = statusNames[current] || current || '未检测';
  const probe = running ? healthNames[health] || healthNames.notProbed : '';
  return h('div', {}, h('span', { className: 'status', 'data-state': state }, probe ? `${label} · ${probe}` : label),
    ports?.length ? h('div', { className: 'muted mono' }, `端口 ${ports.join(', ')}`) : null,
    detail && h('div', { className: 'muted' }, detail));
}

function saveMiddleware(ctx, item, candidate = false) {
  const mode = field('mode', '运行方式', { choices: Object.entries(modeNames), value: normalizeMode(item?.mode) || 'service' });
  const service = field('service', 'Windows 服务名', { value: item?.service, full: true });
  const executable = field('executable', '可执行文件路径', { value: item?.executable, full: true });
  const workDir = field('workDir', '工作目录', { value: item?.workDir, full: true });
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
  const fields = formGrid(field('name', '实例名称', { value: item?.name, required: true, help: '用于列表显示的名称。' }),
    field('kind', '中间件类型', { value: item?.kind, required: true, placeholder: '例如 Redis' }),
    field('version', '版本', { value: item?.version, placeholder: '可选，例如 8.10' }), mode,
    service, executable, workDir, args);
  ctx.prompt({ title: item?.id && !candidate ? '编辑中间件' : '登记中间件', fields, size: 'form', onSubmit: async (form) => {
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
  const choices = items.map(({ id, name }) => ({ name, node: check('ids', name, selected.has(id), id) }));
  const list = h('div', { className: 'check-list' }, choices.map(({ node }) => node));
  const filter = h('input', { type: 'search', placeholder: '搜索中间件名称', 'aria-label': '搜索中间件名称',
    onInput: (event) => {
      const query = event.target.value;
      for (const choice of choices) choice.node.hidden = !textMatches(query, [choice.name]);
    },
    // 表单内的 Enter 会隐式提交；这里只用于过滤。
    onKeyDown: (event) => { if (event.key === 'Enter') event.preventDefault(); } });
  const fields = formGrid(field('name', '场景名称', { required: true, value: item?.name, full: true }),
    h('fieldset', { className: 'full' }, h('legend', {}, '场景包含的中间件'), filter, list));
  ctx.prompt({ title: item ? '编辑场景' : '新建场景', fields, size: 'form', onSubmit: async (form) => {
    const ids = form.getAll('ids');
    if (!ids.length) throw new Error('请至少选择一个已登记的中间件。');
    await ctx.task(() => ctx.call('scene.save', { ...mutationId(item), name: requiredText(form, 'name', '场景名称'), ids }),
      { reload: true, success: '场景已保存。' });
  } });
}

function runMiddleware(ctx, registered, action, payload, transition, onResult) {
  const run = async () => {
    transition?.(true);
    try {
      const result = await ctx.call(action, payload);
      onResult?.(result);
      return result;
    } finally {
      transition?.(false);
    }
  };
  // 控制同一批实例互不阻塞：多个启停可以同时在途，原位应用各自结果。
  void ctx.run(run, { reload: !onResult, resultItems: registered, concurrent: true });
}

function scenesPanel(ctx, items, result) {
  if (result.status === 'rejected') return panel('场景', empty('无法读取场景', result.reason?.message || '请重试。', button('重试', ctx.reload)));
  const byId = new Map(items.map((item) => [item.id, item.name]));
  const pending = controlPending(ctx);
  const scenePending = ctx.state.scenePending ||= new Map();
  const content = h('div', { className: 'list-stack' });
  const controlScene = (item, operation) => {
    if (scenePending.has(item.id)) return;
    if (item.ids.some((id) => pending.ops.has(id))) {
      ctx.notify('场景中部分实例正在启停，请等待当前操作完成。', 'warning');
      return;
    }
    void runMiddleware(ctx, items, 'scene.run', { id: item.id, operation }, (on) => {
      if (on) {
        scenePending.set(item.id, operation);
        for (const id of item.ids) pending.ops.set(id, operation);
      } else {
        scenePending.delete(item.id);
        for (const id of item.ids) if (pending.ops.get(id) === operation) pending.ops.delete(id);
      }
      update();
    });
  };
  const update = (index = 0) => {
    const sort = tableSort(ctx.state, 'sceneSort', () => update(0));
    const sorted = sortBy(result.value, sort.key, sort.direction, { name: (item) => item.name, members: (item) => item.ids.length });
    const page = pageSlice(sorted, index);
    ctx.state.scenePage = page.current;
    const rows = page.rows.map((item) => {
      const operation = scenePending.get(item.id);
      const label = item.name + (operation ? (operation === 'start' ? '（正在启动…）' : '（正在停止…）') : '');
      const start = iconButton('play', `启动 ${item.name}`, () => controlScene(item, 'start'));
      const stop = iconButton('stop', `停止 ${item.name}`, () => controlScene(item, 'stop'));
      start.disabled = stop.disabled = Boolean(operation);
      return { key: item.id, label,
        cells: [label, item.ids.map((id) => byId.get(id) || '未登记实例').join('、') || '未选择实例'],
        controls: [start, stop,
          editButton(item, () => saveScene(ctx, items, [], item)), iconButton('trash', `删除 ${item.name}`, () => ctx.remove({
            title: '删除场景', description: `删除「${item.name}」不会停止中间件。`, action: 'scene.delete', payload: { ids: [item.id] },
          }), 'danger')],
      };
    });
    content.replaceChildren(...[rows.length ? table({ title: '场景', sort, rows,
      columns: [{ label: '名称', key: 'name' }, { label: '中间件', key: 'members' }, '操作'] }) :
      empty('没有场景', '将常用的中间件组合成场景，即可一起启停。'),
      page.last && pagination(page, sorted.length, update)].filter(Boolean));
  };
  const add = button('新建场景', () => saveScene(ctx, items));
  add.disabled = !items.length;
  update(ctx.state.scenePage || 0);
  return panel('场景', content, add);
}

const kindNames = { mysql: 'MySQL', mariadb: 'MariaDB', redis: 'Redis', memurai: 'Memurai', kafka: 'Kafka', emqx: 'EMQX', elasticsearch: 'Elasticsearch', mongodb: 'MongoDB', postgresql: 'PostgreSQL', rabbitmq: 'RabbitMQ', zookeeper: 'ZooKeeper', nacos: 'Nacos', minio: 'MinIO', nginx: 'NGINX', apache: 'Apache' };
const kindName = (kind) => kindNames[String(kind || '').toLowerCase()] || kind;

function detectPanel(ctx, candidates, area, registered) {
  const { state } = ctx;
  const update = (index) => { state.candidatePage = index; detectPanel(ctx, candidates, area, registered); };
  const sort = tableSort(state, 'candidateSort', () => update(0));
  const sorted = sortBy(candidates, sort.key, sort.direction, {
    name: (item) => item.name, kind: (item) => kindName(item.kind), state: (item) => item.state,
    source: (item) => item.service || item.executable,
  });
  const page = pageSlice(sorted, state.candidatePage || 0);
  const rows = page.rows.map((item, index) => {
    const mode = normalizeMode(item.mode);
    const existing = registered.some((saved) => normalizeMode(saved.mode) === mode && (mode === 'service'
      ? saved.service && saved.service.toLowerCase() === item.service?.toLowerCase()
      : saved.executable && saved.executable.toLowerCase() === item.executable?.toLowerCase() && JSON.stringify(saved.args || []) === JSON.stringify(item.args || [])));
    const save = button(existing ? '已登记' : '登记', () => saveMiddleware(ctx, item, true), '', `登记 ${item.name}`);
    save.disabled = existing;
    const label = item.version && !String(item.name).includes(item.version) ? `${item.name} ${item.version}` : item.name;
    const entryName = item.entry ? String(item.entry).split(/[\/]/).pop() : '';
    const running = item.state === 'running';
    const stateLabel = item.mode === 'service'
      ? (running ? '服务运行中' : item.state === 'stopped' ? '服务已停止' : '服务状态未知')
      : (running ? '程序运行中' : item.state === 'stopped' ? '程序未运行' : '未确认');
    const state = h('span', { className: 'status', 'data-state': running ? 'running' : item.state === 'stopped' ? 'stopped' : 'unknown' }, stateLabel);
    // 包装服务与其程序入口合并为一条；Program Files 下的独立程序提示未注册服务。
    const source = h('div', {}, code(item.service || item.executable),
      item.mode === 'service' && entryName && h('div', { className: 'muted' }, `程序入口：${entryName}`),
      item.unregisteredService && h('div', {}, h('span', { className: 'tag', title: '程序位于 Program Files，但没有注册为 Windows 服务。' }, '未注册服务')));
    return { key: item.id ?? index, label: item.name, cells: [label, kindName(item.kind), state, source], controls: [save] };
  });
  area.replaceChildren(panel('检测结果', sorted.length ? h('div', { className: 'list-stack' },
    table({ title: '检测结果', sort, rows, columns: [
      { label: '实例', key: 'name' }, { label: '类型', key: 'kind' }, { label: '状态', key: 'state' }, { label: '来源', key: 'source' }, '操作',
    ] }),
    pagination(page, sorted.length, update)) :
    empty('未发现候选实例', '可以手动登记已知的 Windows 服务或本地进程。')));
}

function middlewareSummary(items, scenes) {
  const running = items.filter(({ status }) => status === 'running');
  const reachable = running.filter(({ health }) => health === 'reachable').length;
  const stopped = items.filter(({ status }) => status === 'stopped').length;
  const scenesLoaded = scenes.status === 'fulfilled';
  const metric = (label, value, detail) => h('div', { className: 'metric' },
    h('span', { className: 'metric-label' }, label),
    h('strong', { className: 'metric-value' }, value),
    detail && h('span', { className: 'metric-detail' }, detail));

  return h('section', { className: 'status-grid', 'aria-label': '中间件概览' },
    metric('已登记', items.length),
    metric('TCP 可达', reachable, `运行中 ${running.length} 个`),
    metric('已停止', stopped),
    metric('场景', scenesLoaded ? scenes.value.length : '不可用', scenesLoaded ? null : '读取失败'));
}

function listFilter(label, choices, value, change) {
  const select = h('select', { 'aria-label': label, onChange: (event) => change(event.target.value) },
    h('option', { value: '' }, '全部'), choices.map(([key, text]) => h('option', { value: key }, text)));
  select.value = value;
  return h('label', {}, label, select);
}

function controlPending(ctx) {
  // 同时可能有多个启停在进行，按实例记录各自的操作类型。
  return ctx.state.controlPending ||= { ops: new Map() };
}

function registeredPanel(ctx, items, detect, refreshSummary) {
  const { state } = ctx;
  const selection = ctx.select('registered', items);
  const pending = controlPending(ctx);
  const applyResults = (result) => {
    for (const row of result?.results || []) {
      const item = items.find((entry) => entry.id === row.id);
      if (!item) continue;
      item.status = row.running ? 'running' : (row.state || 'stopped');
      if (row.health) item.health = row.health;
      if (Array.isArray(row.ports)) item.ports = row.ports;
      item.detail = row.message || '';
    }
    refreshSummary?.();
  };
  // 页面在本操作期间被重新载入时，旧列表已脱离文档，改为整页刷新状态。
  const refresh = () => {
    if (content.isConnected) update(state.registeredPage || 0);
    else if (ctx.active()) void ctx.reload();
    else document.dispatchEvent(new Event('envdock:reload'));
  };
  const control = (requested, operation) => {
    const ids = requested.filter((id) => !pending.ops.has(id));
    if (!ids.length) {
      if (requested.length) ctx.notify('所选实例正在启停中，请等待当前操作完成。', 'warning');
      return;
    }
    return runMiddleware(ctx, items, 'middleware.control', { ids, operation }, (on) => {
      for (const id of ids) {
        if (on) pending.ops.set(id, operation);
        else pending.ops.delete(id);
      }
      refresh();
    }, (result) => {
      applyResults(result);
      refresh();
    });
  };
  const remove = (ids) => ctx.remove({ title: '移除登记', description: `移除所选 ${ids.length} 条登记，不会卸载中间件。`,
    action: 'middleware.delete', payload: { ids }, after: selection.clear });
  const content = h('div', { className: 'list-stack' });
  const update = (index = 0) => {
    const { registeredQuery = '', registeredStatus = '' } = state;
    const filtered = items.filter((item) => {
      const status = ['running', 'stopped'].includes(item.status) ? item.status : 'unknown';
      return (!registeredStatus || status === registeredStatus) &&
        textMatches(registeredQuery, [item.name, item.kind, item.service, item.executable, item.entry, item.workDir]);
    });
    selection.retain(filtered);
    const sort = tableSort(state, 'registeredSort', update);
    const sorted = sortBy(filtered, sort.key, sort.direction, {
      name: (item) => item.name, typeVersion, status: (item) => statusOrder(item.status),
    });
    const page = pageSlice(sorted, index);
    state.registeredPage = page.current;
    if (!items.length) {
      content.replaceChildren(empty('还没有登记中间件', '先检测本机，选择需要管理的实例；也可以手动登记。', button('检测本机', detect)));
      return;
    }
    content.replaceChildren(...sortableCollection({ title: '已登记实例', items: page.rows, sort,
      columns: [{ label: '实例', key: 'name' }, { label: '类型 / 版本', key: 'typeVersion' }, { label: '状态', key: 'status' }, '操作'],
      row: (item) => {
        const running = item.status === 'running';
        const entryName = item.entry ? String(item.entry).split(/[\\/]/).pop() : '';
        const transitioning = pending.ops.get(item.id) || '';
        const status = transitioning
          ? h('div', {}, h('span', { className: 'status', 'data-state': transitioning === 'start' ? 'starting' : 'stopping' },
            transitioning === 'start' ? '正在启动…' : '正在停止…'))
          : middlewareStatus(item);
        const action = iconButton(running ? 'stop' : 'play', `${running ? '停止' : '启动'} ${item.name}`,
          () => control([item.id], running ? 'stop' : 'start'));
        action.disabled = Boolean(transitioning);
        return { key: item.id, label: item.name,
          cells: [h('div', {}, item.name, h('div', { className: 'muted mono' }, item.service || item.executable),
            item.mode === 'service' && entryName && h('div', { className: 'muted' }, `程序入口：${entryName}`)),
            typeVersion(item), status],
          controls: [action, editButton(item, () => saveMiddleware(ctx, item))] };
      },
      selection, commands: [['启动', (ids) => control(ids, 'start')], ['停止', (ids) => control(ids, 'stop')],
        ['保存为场景', (ids) => saveScene(ctx, items, ids)], ['移除', remove, 'danger']],
      filtered: Boolean(registeredQuery.trim() || registeredStatus),
    }).filter(Boolean), ...(page.last ? [pagination(page, sorted.length, update)] : []));
  };
  const change = (key, value) => {
    state[key] = value;
    selection.clear();
    update();
  };
  const toolbar = h('div', { className: 'toolbar' },
    search('名称、类型、服务名或路径', state.registeredQuery || '', (value) => change('registeredQuery', value)),
    listFilter('状态', [['running', '运行中'], ['stopped', '已停止'], ['unknown', '未确认']], state.registeredStatus || '',
      (value) => change('registeredStatus', value)));
  update(state.registeredPage || 0);
  return panel('已登记实例', [toolbar, content]);
}

function middlewareLists(state, panels) {
  const buttons = {
    registered: button('已登记实例', () => show('registered')),
    detect: button('检测结果', () => show('detect')),
    scenes: button('场景', () => show('scenes')),
  };
  const group = h('div', { className: 'actions list-switch', role: 'group', 'aria-label': '中间件列表' }, buttons.registered, buttons.scenes);
  const body = h('div', { className: 'list-stack middleware-lists' }, group);
  let mounted;
  const show = (key) => {
    if (state.candidates && !buttons.detect.parentNode) group.insertBefore(buttons.detect, buttons.scenes);
    state.middlewareList = key;
    for (const [name, control] of Object.entries(buttons)) control.setAttribute('aria-pressed', String(name === key));
    if (mounted === panels[key]) return;
    const moveFocus = mounted?.contains(document.activeElement);
    mounted?.remove();
    mounted = panels[key];
    body.append(mounted);
    if (moveFocus) buttons[key].focus();
  };
  show(state.middlewareList || 'registered');
  return { body, show };
}

async function middlewareView(ctx) {
  const [instances, scenes] = await Promise.allSettled([ctx.list('middleware.list'), ctx.list('scene.list')]);
  if (instances.status === 'rejected') throw instances.reason;
  const items = instances.value;
  const detectArea = h('div', { className: 'list-stack candidate-area', 'aria-live': 'polite' });
  if (ctx.state.candidates) detectPanel(ctx, ctx.state.candidates, detectArea, items);
  const detect = async () => {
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
    lists.show('detect');
    if (warning) ctx.notify(`检测部分完成：${warning}`, 'warning');
  };
  let summary = middlewareSummary(items, scenes);
  const refreshSummary = () => {
    const next = middlewareSummary(items, scenes);
    summary.replaceWith(next);
    summary = next;
  };
  const lists = middlewareLists(ctx.state, { registered: registeredPanel(ctx, items, detect, refreshSummary), detect: detectArea, scenes: scenesPanel(ctx, items, scenes) });
  return { actions: [iconButton('refresh', '刷新状态', ctx.reload), button('检测本机', detect), button('登记中间件', () => saveMiddleware(ctx), 'primary')],
    sections: [summary, lists.body] };
}

function configFieldsEditor(item) {
  const rows = h('div', { className: 'kv-rows' });
  const add = (value = {}) => {
    const name = h('input', { value: value.name || '', placeholder: '字段名，如 appKey', 'aria-label': '自定义字段名', maxLength: 100, autocomplete: 'off' });
    const secret = h('input', { type: 'checkbox', checked: Boolean(value.secret) });
    const content = h('input', { type: secret.checked ? 'password' : 'text', value: value.value || '',
      placeholder: value.secret ? '留空保留原值' : '字段值', 'aria-label': '自定义字段值', maxLength: 16384, autocomplete: 'off' });
    secret.addEventListener('change', () => { content.type = secret.checked ? 'password' : 'text'; });
    const row = h('div', { className: 'kv-row' }, name, content,
      h('label', { className: 'check' }, secret, '敏感'),
      iconButton('trash', '删除字段', () => row.remove()));
    rows.append(row);
  };
  for (const value of item?.fields || []) add(value);
  const editor = h('div', { className: 'kv-editor full' },
    h('div', { className: 'kv-head' },
      h('div', { className: 'kv-title' }, h('span', {}, '自定义字段'),
        h('small', { className: 'muted' }, '用于端口、库名、AppKey 等；敏感值加密保存。')),
      button('添加字段', () => add())),
    h('small', { className: 'muted' }, '删除行、改名或取消敏感会删除已保存的值'), rows);
  const collect = () => [...rows.querySelectorAll('.kv-row')].map((row) => {
    const [name, content, secret] = row.querySelectorAll('input');
    return { name: name.value.trim(), value: content.value, secret: secret.checked };
  }).filter((value) => value.name || value.value);
  return { editor, collect };
}

function editConfig(ctx, item, items = []) {
  const custom = configFieldsEditor(item);
  const typeOptions = suggestions(items.map((entry) => entry.type), builtinTypes);
  const environmentOptions = suggestions(items.map((entry) => entry.environment), builtinEnvironments);
  const fields = formGrid(field('name', '名称', { required: true, full: true, value: item?.name }),
    comboField('type', '类型', { required: true, value: item?.type, options: typeOptions, help: '可从已有类型选择，也可直接输入新类型；web 表示网页。' }),
    comboField('environment', '环境', { required: true, value: item?.environment, options: environmentOptions, help: '可直接输入新环境。' }),
    field('address', '地址', { value: item?.address, required: true, full: true, placeholder: '例如 127.0.0.1:6379 或 https://example.com' }),
    field('username', '用户名', { value: item?.username, autocomplete: 'off' }),
    field('password', '秘密', { type: 'password', autocomplete: 'new-password', help: item?.hasSecret ? '已保存秘密。留空保留原值。' : '保存后不会在列表中显示。' }),
    item?.hasSecret && check('clearSecret', '清除已保存的密码'), check('aiBlocked', '禁止 AI 读取此配置', item?.aiBlocked),
    field('note', '备注', { multiline: true, full: true, value: item?.note }), custom.editor);
  ctx.prompt({ title: item ? '编辑环境配置' : '新建环境配置', fields, size: 'wide', onSubmit: async (form) => {
    const password = valueOf(form, 'password');
    const clear = checked(form, 'clearSecret');
    if (clear && password) throw new Error('请在替换秘密和清除秘密之间选择一种。');
    const customFields = custom.collect();
    const names = new Set();
    for (const entry of customFields) {
      if (!entry.name) throw new Error('自定义字段需要填写名称。');
      const key = entry.name.toLocaleLowerCase();
      if (names.has(key)) throw new Error(`自定义字段重复：${entry.name}`);
      names.add(key);
    }
    const payload = { ...mutationId(item), name: requiredText(form, 'name', '名称'), type: requiredText(form, 'type', '类型'),
      environment: requiredText(form, 'environment', '环境'), address: requiredText(form, 'address', '地址'), username: textOf(form, 'username'),
      aiBlocked: checked(form, 'aiBlocked'), note: valueOf(form, 'note'), fields: customFields, ...(clear || password ? { password } : {}) };
    await ctx.task(() => ctx.call('config.save', payload), { reload: true, success: '环境配置已保存。' });
  } });
}

async function viewConfigSecret(ctx, item) {
  const details = await ctx.run(() => ctx.call('config.get', { id: item.id }));
  if (!details || !ctx.active()) return;
  const secretFields = (details.fields || []).filter((field) => field.secret && field.value);
  ctx.prompt({ title: `查看秘密：${item.name}`, fields: h('div', {},
    h('p', { className: 'muted' }, '此内容仅在当前对话框中显示。'),
    h('p', {}, typeof details.password === 'string' && details.password ? h('code', { className: 'credential-value' }, details.password) : '没有保存密码。'),
    secretFields.map((field) => h('p', {}, h('strong', {}, `${field.name}：`), h('code', { className: 'credential-value' }, field.value)))) });
}

async function configView(ctx) {
  const items = await ctx.list('config.list');
  const selection = ctx.select('configs', items);
  const content = h('div', { className: 'list-stack' });
  const remove = (ids) => ctx.remove({ title: '删除环境配置', description: `删除所选 ${ids.length} 项配置及其保存的秘密。`,
    action: 'config.delete', payload: { ids }, after: selection.clear });
  const move = (ids) => ctx.prompt({ title: '批量更改环境', label: '应用',
    fields: comboField('environment', '目标环境', { required: true, options: suggestions(items.map((item) => item.environment), builtinEnvironments),
      help: `应用到已选的 ${ids.length} 项配置。` }),
    onSubmit: (form) => ctx.task(async () => {
      await ctx.call('config.batch', { ids, environment: requiredText(form, 'environment', '目标环境') });
      selection.clear();
    }, { reload: true, success: '所选配置的环境已更新。' }),
  });
  const { state } = ctx;
  const add = () => editConfig(ctx, null, items);
  const update = (index = 0) => {
    const { query = '', configEnvironment = '', configType = '' } = state;
    const filtered = items.filter((item) => (!configEnvironment || item.environment === configEnvironment) &&
      (!configType || item.type === configType) && textMatches(query,
        [item.name, item.type, item.environment, item.address, item.username, item.note,
          ...(item.fields || []).filter((entry) => !entry.secret).flatMap((entry) => [entry.name, entry.value])]));
    selection.retain(filtered);
    if (!filtered.length) {
      content.replaceChildren(items.length
        ? empty('没有匹配的项目', '更改搜索词或筛选条件后重试。', button('清除筛选', clearFilters))
        : empty('还没有环境配置', '添加连接地址、账号和秘密，在此处统一查找。', button('新建配置', add)));
      return;
    }
    const sort = tableSort(state, 'configSort', update);
    const sorted = sortBy(filtered, sort.key, sort.direction, {
      name: (item) => item.name, environmentType, address: (item) => item.address, access: (item) => Boolean(item.hasSecret),
    });
    const page = pageSlice(sorted, index);
    const duplicate = (item) => ctx.run(async () => {
      const copy = await ctx.call('config.duplicate', { id: item.id });
      if (!ctx.active()) return;
      items.unshift(copy);
      update();
      editConfig(ctx, copy, items);
    }, { success: '已创建副本，修改后保存。' });
    const contents = sortableCollection({ title: '配置列表', items: page.rows, sort,
      columns: [{ label: '名称', key: 'name' }, { label: '环境 / 类型', key: 'environmentType' },
        { label: '地址', key: 'address' }, { label: '访问', key: 'access' }, '操作'],
      row: (item) => ({ key: item.id, label: item.name, cells: [item.name, environmentType(item), code(item.address),
        [item.hasSecret ? '秘密已保存' : '无秘密', item.aiBlocked && 'AI 已限制', item.fields?.length ? `${item.fields.length} 个字段` : ''].filter(Boolean).join(' / ')],
      controls: [editButton(item, () => editConfig(ctx, item, items)), iconButton('copy', `复制 ${item.name} 为新配置`, () => duplicate(item)),
        item.hasSecret && iconButton('eye', `查看 ${item.name} 的秘密`, () => viewConfigSecret(ctx, item)),
        item.type === 'web' && iconButton('open', `打开 ${item.name}`, () => ctx.run(() => ctx.call('config.open', { id: item.id }))),
        iconButton('link', `复制 ${item.name} 的引用`, () => ctx.run(() => ctx.call('config.copy', { id: item.id }), { success: '无秘密引用已复制。' }))] }),
      selection, commands: [['更改环境', move], ['删除', remove, 'danger']],
    });
    content.replaceChildren(...contents.filter(Boolean), ...(page.last ? [pagination(page, sorted.length, update)] : []));
  };
  const change = (key, value) => {
    state[key] = value;
    selection.clear();
    update();
  };
  const filter = search('搜索', state.query || '', (value) => change('query', value));
  const configFilter = (label, property, key) => {
    const values = suggestions(items.map((item) => item[property]), []);
    if (state[key] && !values.includes(state[key])) {
      state[key] = '';
      selection.clear();
    }
    return listFilter(label, values.map((value) => [value, value]), state[key] || '', (value) => change(key, value));
  };
  const environment = configFilter('环境', 'environment', 'configEnvironment');
  const type = configFilter('类型', 'type', 'configType');
  const clearFilters = () => {
    const input = filter.querySelector('input');
    input.value = environment.querySelector('select').value = type.querySelector('select').value = '';
    state.configEnvironment = state.configType = '';
    change('query', '');
    input.focus();
  };
  update();
  return { actions: [button('新建配置', add, 'primary')], sections: [panel('配置列表', h('div', { className: 'list-stack' },
    h('div', { className: 'toolbar' }, filter, environment, type), content))] };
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

function envValueCell(value, showValues) {
  if (typeof value !== 'string') return h('span', { className: 'muted' }, '值不可用');
  if (value === '') return h('span', { className: 'muted' }, '空值');
  if (!showValues) return h('span', { className: 'muted' }, '已隐藏');
  const text = h('code', { className: 'credential-value' }, value);
  return value.trim() ? text : h('span', {}, h('small', {}, '仅空白字符'), text);
}

async function envView(ctx) {
  const { state } = ctx;
  const { scope } = state;
  const records = await ctx.list('env.list', { scope });
  // Windows registry records use the Go field names on the wire.
  const items = records.map((item) => ({ name: item.name ?? item.Name, value: item.value ?? item.Value }));
  const selection = ctx.select(scope, items.filter(({ name }) => textMatches(state.envQuery || '', [name])), 'name');
  const add = () => editEnv(ctx, scope);
  let showValues = false;
  let systemValuesConfirmed = false;
  const remove = (names) => ctx.remove({ title: '删除环境变量', description: `从${scope === 'system' ? '系统' : '当前用户'}环境删除 ${names.length} 个变量。`,
    action: 'env.delete', payload: { scope, names }, after: selection.clear });
  const selector = h('select', { 'aria-label': '作用范围', onChange: (event) => {
    selection.clear();
    state.scope = event.target.value;
    state.envPage = 0;
    void ctx.reload();
  } }, h('option', { value: 'user' }, '当前用户'), h('option', { value: 'system' }, '系统'));
  selector.value = scope;
  const content = h('div', { className: 'list-stack' });
  const update = () => {
    const { envQuery = '', envPage = 0 } = state;
    const filtered = items.filter(({ name, value }) => textMatches(envQuery, showValues ? [name, value] : [name]));
    const sort = tableSort(state, 'envSort', () => { state.envPage = 0; update(); });
    const sorted = sortBy(filtered, sort.key, sort.direction, { name: (item) => item.name, value: (item) => item.value });
    const page = pageSlice(sorted, envPage);
    state.envPage = page.current;
    if (!items.length) {
      content.replaceChildren(empty('此范围没有环境变量', '选择另一作用范围，或新增一个变量。', button('新增变量', add)));
      return;
    }
    content.replaceChildren(...sortableCollection({ title: '变量列表', items: page.rows, sort,
      columns: [{ label: '名称', key: 'name' }, { label: '值', key: 'value' }, '操作'],
      row: (item) => ({ key: item.name, label: item.name, cells: [h('code', {}, item.name), envValueCell(item.value, showValues)],
        controls: [editButton(item, () => editEnv(ctx, scope, item))] }),
      selection, commands: [['删除', remove, 'danger']], filtered: Boolean(envQuery.trim()),
    }).filter(Boolean), ...(page.last ? [pagination(page, filtered.length, (index) => { state.envPage = index; update(); })] : []));
  };
  const filter = search('搜索', state.envQuery || '', (value) => {
    state.envQuery = value;
    state.envPage = 0;
    selection.clear();
    update();
  });
  const label = '显示变量值';
  const setVisibility = (visible) => {
    showValues = visible;
    if (state.envQuery?.trim()) {
      state.envPage = 0;
      selection.clear();
    }
    syncVisibility();
    update();
  };
  const visibility = iconButton('eye', label, () => {
    if (scope === 'system' && !showValues && !systemValuesConfirmed) {
      ctx.prompt({ title: '显示系统变量值', fields: h('p', {}, '此操作会显示全部系统环境变量的值，其中可能包含敏感信息。'),
        label: '显示变量值', onSubmit: () => {
          if (!ctx.active()) return;
          systemValuesConfirmed = true;
          setVisibility(true);
        } });
      return;
    }
    setVisibility(!showValues);
  });
  const syncVisibility = () => {
    setButtonIcon(visibility, showValues ? 'eyeOff' : 'eye', label);
    visibility.setAttribute('aria-pressed', String(showValues));
    visibility.title = showValues ? '隐藏变量值' : label;
    filter.querySelector('input').placeholder = showValues ? '变量名或变量值' : '变量名';
  };
  syncVisibility();
  update();
  return { actions: [button('新增变量', add, 'primary')], sections: [panel('变量列表', h('div', { className: 'list-stack' },
    h('div', { className: 'toolbar env-toolbar' }, h('label', {}, '作用范围', selector), filter, actions(visibility)), content))] };
}

export const environmentPages = {
  middleware: { title: '中间件', description: '检测本机实例，登记后可批量启停并保存为场景。', list: true, render: middlewareView },
  config: { title: '环境配置', description: '按环境查找连接配置，单独保存秘密。', list: true, render: configView },
  env: { title: '环境变量', description: '查看和维护 Windows 的用户及系统环境变量。', list: true, render: envView },
};
