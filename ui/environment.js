import {
  actions, batchBar, button, cardBatchBar, check, checked, collection, comboField, empty, entityVisualSpec, field, filterStatus, formGrid, formSection, h,
  iconButton, iconGlyph, isMacPlatform, isWebAddress, loadTwoPhaseFavicons, mutationId, pageSlice, pagination, panel, passwordField, requiredText, safeFavicon, search,
  secretFieldCard, segmentedField, setButtonIcon, sharedFaviconCache, siteAvatarSpec, siteHostInfo, sortBy, table, textMatches, textOf, toggleRow, valueOf,
} from './components.js';

const CARD_PAGE_SIZE = 48;

const builtinTypes = ['web', 'MySQL', 'PostgreSQL', 'Redis', 'MongoDB', 'MQTT', 'Kafka', 'RabbitMQ',
  'Elasticsearch', 'Apollo', 'Jenkins', '钉钉', 'MinIO', 'SSH'];
const builtinEnvironments = ['本机', '开发', '测试', '预发', '生产'];
const suggestions = (values, presets) => [...new Set([...values.filter(Boolean), ...presets])];

const modeNamesForPlatform = () => ({ service: isMacPlatform() ? 'Homebrew 服务' : 'Windows 服务', executable: '本地可执行程序' });
const serviceModeLabel = () => (isMacPlatform() ? 'Homebrew 服务' : 'Windows 服务');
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

function saveMiddleware(ctx, item, candidate = false) {
  const isMac = isMacPlatform();
  const mode = segmentedField('mode', '运行方式', { value: normalizeMode(item?.mode) || 'service', choices: Object.entries(modeNamesForPlatform()) });
  const service = field('service', isMac ? 'Homebrew 服务名' : 'Windows 服务名', { value: item?.service, full: true, mono: true, placeholder: isMac ? '例如 mysql 或 redis' : '例如 MySQL80 或 Redis' });
  const executable = field('executable', '可执行文件路径', { value: item?.executable, full: true, mono: true, placeholder: isMac ? '例如 /opt/homebrew/bin/redis-server' : '例如 D:\\Tools\\redis\\redis-server.exe' });
  const workDir = field('workDir', '工作目录', { value: item?.workDir, full: true, mono: true, placeholder: '可选，默认使用程序所在目录' });
  const args = field('args', '启动参数', { value: item?.args?.join('\n'), multiline: true, compact: true, mono: true, full: true, help: '每行一个参数，不经过命令行分词。' });
  const syncMode = () => {
    const isService = mode.getValue() === 'service';
    service.hidden = !isService;
    service.querySelector('input').required = isService;
    executable.hidden = workDir.hidden = args.hidden = isService;
    executable.querySelector('input').required = !isService;
  };
  mode.addEventListener('change', syncMode);
  syncMode();
  const fields = h('div', { className: 'dialog-sections' },
    formSection({ title: '基础信息', subtitle: '用于卡片识别与快速检索', icon: 'server', tone: 'blue' }, formGrid(
      field('name', '实例名称', { value: item?.name, required: true, full: true, placeholder: '例如 本地 Redis 7' }),
      field('kind', '中间件类型', { value: item?.kind, required: true, placeholder: '例如 Redis' }),
      field('version', '版本', { value: item?.version, placeholder: '可选，例如 8.10' }),
    )),
    formSection({ title: '运行配置', subtitle: `支持托管 ${serviceModeLabel()}或独立本地进程`, icon: 'terminal', tone: 'violet' }, formGrid(mode, service, executable, workDir, args)),
  );
  ctx.prompt({
    title: item?.id && !candidate ? '编辑中间件' : '登记中间件',
    subtitle: '登记后可在工作台和快捷搜索中一键启停并探测监听端口。',
    fields,
    size: 'form',
    onSubmit: async (form) => {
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
    },
  });
}

function saveScene(ctx, items, initialIds = [], item) {
  const selected = new Set(item?.ids || initialIds);
  const countBadge = h('span', { className: 'import-card-badge is-accent' });
  const choices = items.map(({ id, name }) => {
    const node = check('ids', name, selected.has(id), id);
    const input = node.querySelector('input');
    return { name, node, input };
  });
  const syncCount = () => {
    const count = choices.filter((choice) => choice.input.checked).length;
    countBadge.textContent = `已选 ${count} 项`;
  };
  for (const choice of choices) choice.input.addEventListener('change', syncCount);
  syncCount();
  const list = h('div', { className: 'scene-check-grid' }, choices.map(({ node }) => node));
  const filter = h('input', { type: 'search', placeholder: '搜索中间件名称', 'aria-label': '搜索中间件名称',
    onInput: (event) => {
      const query = event.target.value;
      for (const choice of choices) choice.node.hidden = !textMatches(query, [choice.name]);
    },
    // 表单内的 Enter 会隐式提交；这里只用于过滤。
    onKeyDown: (event) => { if (event.key === 'Enter') event.preventDefault(); } });
  const fields = h('div', { className: 'dialog-sections' },
    formSection({ title: '场景信息', subtitle: '用于工作台卡片展示与快捷搜索', icon: 'layers', tone: 'blue' },
      field('name', '场景名称', { required: true, value: item?.name, full: true, placeholder: '例如 本地研发基础栈' }),
    ),
    formSection({ title: '包含的中间件', subtitle: '勾选需要一起启动或停止的实例', icon: 'server', tone: 'violet', badge: countBadge },
      filter,
      list,
    ),
  );
  ctx.prompt({
    title: item ? '编辑场景' : '新建场景',
    subtitle: '把常用中间件组合成场景，支持一键批量启动或停止。',
    fields,
    size: 'form',
    onSubmit: async (form) => {
      const ids = form.getAll('ids');
      if (!ids.length) throw new Error('请至少选择一个已登记的中间件。');
      await ctx.task(() => ctx.call('scene.save', { ...mutationId(item), name: requiredText(form, 'name', '场景名称'), ids }),
        { reload: true, success: '场景已保存。' });
    },
  });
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
  const byId = new Map(items.map((item) => [item.id, item]));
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
      update(ctx.state.scenePage || 0);
    });
  };
  const update = (index = 0) => {
    const page = pageSlice(result.value, index, CARD_PAGE_SIZE);
    ctx.state.scenePage = page.current;
    const cards = page.rows.map((item) => {
      const operation = scenePending.get(item.id);
      const { glyph, tone } = siteAvatarSpec(item.name, item.name);
      const start = iconButton('play', `启动 ${item.name}`, () => controlScene(item, 'start'));
      const stop = iconButton('stop', `停止 ${item.name}`, () => controlScene(item, 'stop'));
      start.disabled = stop.disabled = Boolean(operation);
      const memberItems = item.ids.map((id) => byId.get(id));
      const members = memberItems.map((inst) => inst?.name || '未登记实例');
      const runningCount = memberItems.filter((inst) => inst?.status === 'running').length;
      const allRunning = members.length > 0 && runningCount === members.length;
      const statusText = operation
        ? (operation === 'start' ? '正在启动…' : '正在停止…')
        : (members.length ? `运行中 ${runningCount} / ${members.length}` : '未选择实例');
      const statusState = operation
        ? (operation === 'start' ? 'starting' : 'stopping')
        : (runningCount > 0 ? 'running' : 'stopped');
      return h('article', { className: allRunning ? 'favorite-card is-running is-static' : 'favorite-card is-static', 'data-accent': allRunning ? 'emerald' : 'purple', role: 'group', 'aria-label': item.name },
        h('div', { className: 'favorite-card-body' },
          h('div', { className: 'favorite-card-head' },
            h('div', { className: 'favorite-card-avatar is-vector', 'aria-hidden': 'true' }, iconGlyph('zap', 16)),
            h('div', { className: 'favorite-card-titles' },
              h('h3', { className: 'favorite-card-title', title: item.name }, item.name),
              h('div', { className: 'entity-card-status' },
                h('span', { className: 'status', 'data-state': statusState }, statusText)),
            ),
          ),
          h('div', { className: 'entity-scene-members' },
            members.length
              ? members.map((name, idx) => h('small', {
                  className: memberItems[idx]?.status === 'running' ? 'tag entity-card-badge-ready' : 'tag',
                }, name))
              : h('small', { className: 'muted' }, '未选择实例'),
          ),
          h('div', { className: 'favorite-card-foot' },
            h('div', { className: 'favorite-card-meta' }, h('span', { className: 'favorite-card-group' }, '组合场景')),
            h('div', { className: 'favorite-card-actions' }, start, stop,
              editButton(item, () => saveScene(ctx, items, [], item)),
              iconButton('trash', `删除 ${item.name}`, () => ctx.remove({
                title: '删除场景', description: `删除「${item.name}」不会停止中间件。`, action: 'scene.delete', payload: { ids: [item.id] },
              }), 'danger')),
          ),
        ),
      );
    });
    content.replaceChildren(...[
      cards.length
        ? h('div', { className: 'favorite-grid-scroll', tabindex: '0', role: 'region', 'aria-label': '场景卡片列表' },
            h('div', { className: 'favorite-grid' }, cards))
        : empty('没有场景', '将常用的中间件组合成场景，即可一起启停。'),
      page.last && pagination(page, result.value.length, update),
    ].filter(Boolean));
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
  const registeredServices = new Set();
  const registeredExecs = new Set();
  for (const saved of registered) {
    const m = normalizeMode(saved.mode);
    if (m === 'service' && saved.service) registeredServices.add(saved.service.toLowerCase());
    else if (m !== 'service' && saved.executable) registeredExecs.add(`${saved.executable.toLowerCase()}|${JSON.stringify(saved.args || [])}`);
  }
  const page = pageSlice(candidates, state.candidatePage || 0, CARD_PAGE_SIZE);
  const cards = page.rows.map((item) => {
    const mode = normalizeMode(item.mode);
    const existing = mode === 'service'
      ? Boolean(item.service && registeredServices.has(item.service.toLowerCase()))
      : Boolean(item.executable && registeredExecs.has(`${item.executable.toLowerCase()}|${JSON.stringify(item.args || [])}`));
    const actionControl = existing
      ? h('span', { className: 'badge-registered' }, '✓ 已登记')
      : button('登记', () => saveMiddleware(ctx, item, true), 'primary', `登记 ${item.name}`);
    const label = item.version && !String(item.name).includes(item.version) ? `${item.name} ${item.version}` : item.name;
    const entryName = item.entry ? String(item.entry).split(/[\\/]/).pop() : '';
    const running = item.state === 'running';
    const stateLabel = item.mode === 'service'
      ? (running ? '服务运行中' : item.state === 'stopped' ? '服务已停止' : '服务状态未知')
      : (running ? '程序运行中' : item.state === 'stopped' ? '程序未运行' : '未确认');
    const kindLabel = kindName(item.kind);
    const visual = entityVisualSpec(kindLabel || item.kind, item.name);
    const sourceText = item.service || item.executable || '';
    return h('article', { className: running ? 'favorite-card is-running is-static' : 'favorite-card is-static', 'data-accent': running ? 'emerald' : visual.accent, role: 'group', 'aria-label': item.name },
      h('div', { className: 'favorite-card-body' },
        h('div', { className: 'favorite-card-head' },
          h('div', { className: 'favorite-card-avatar is-vector', 'aria-hidden': 'true' }, iconGlyph(visual.icon, 16)),
          h('div', { className: 'favorite-card-titles' },
            h('h3', { className: 'favorite-card-title', title: label }, label),
            h('div', { className: 'favorite-card-url mono', title: sourceText }, sourceText || '未提供路径'),
          ),
        ),
        h('div', { className: 'entity-card-status' },
          h('span', { className: 'status', 'data-state': running ? 'running' : item.state === 'stopped' ? 'stopped' : 'unknown' }, stateLabel),
          item.mode === 'service' && entryName && h('small', { className: 'muted' }, `入口：${entryName}`),
        ),
        h('div', { className: 'favorite-card-foot' },
          h('div', { className: 'favorite-card-meta' },
            kindLabel && h('span', { className: 'favorite-card-group' }, kindLabel),
            item.unregisteredService && h('small', { className: 'tag', title: '程序位于 Program Files，但没有注册为 Windows 服务。' }, '未注册服务'),
          ),
          h('div', { className: 'favorite-card-actions' }, actionControl),
        ),
      ),
    );
  });
  area.replaceChildren(panel('', cards.length ? h('div', { className: 'list-stack' },
    h('div', { className: 'favorite-grid-scroll', tabindex: '0', role: 'region', 'aria-label': '检测结果卡片列表' },
      h('div', { className: 'favorite-grid' }, cards)),
    pagination(page, candidates.length, update)) :
    empty('未发现候选实例', `可以手动登记已知的 ${serviceModeLabel()}或本地进程。`), null, { ariaLabel: '检测结果' }));
}

function middlewareSummary(items, scenes) {
  const running = items.filter(({ status }) => status === 'running');
  const reachable = running.filter(({ health }) => health === 'reachable').length;
  const stopped = items.filter(({ status }) => status === 'stopped').length;
  const scenesLoaded = scenes.status === 'fulfilled';
  const metric = (label, value, detail, tone = 'accent') => h('div', { className: `metric metric-tone-${tone}` },
    h('span', { className: 'metric-label' }, label),
    h('strong', { className: 'metric-value' }, value),
    h('span', { className: 'metric-detail' }, detail || '\u00A0'));

  return h('section', { className: 'status-grid', 'aria-label': '中间件概览' },
    metric('已登记', items.length, '受管实例总数', 'accent'),
    metric('TCP 可达', reachable, `运行中 ${running.length} 个`, reachable > 0 ? 'ready' : 'muted'),
    metric('已停止', stopped, stopped > 0 ? '可一键启动' : '全部已启动', 'muted'),
    metric('场景', scenesLoaded ? scenes.value.length : '不可用', scenesLoaded ? '组合批量启停' : '读取失败', 'violet'));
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
  const mwSortChoices = [
    ['', '默认顺序'],
    ['status:asc', '运行中优先'],
    ['name:asc', '名称 A→Z'],
    ['typeVersion:asc', '按类型'],
  ];
  const update = (index = 0) => {
    const { registeredQuery = '', registeredStatus = '', registeredSortKey = '' } = state;
    const activeFilter = Boolean(registeredQuery.trim() || registeredStatus || registeredSortKey);
    const filtered = items.filter((item) => {
      const status = ['running', 'stopped'].includes(item.status) ? item.status : 'unknown';
      return (!registeredStatus || status === registeredStatus) &&
        textMatches(registeredQuery, [item.name, item.kind, item.service, item.executable, item.entry, item.workDir]);
    });
    mwFilterStatus.update(filtered.length, items.length, activeFilter);
    selection.retain(filtered);
    const [sortKey, sortDir] = registeredSortKey ? registeredSortKey.split(':') : ['', ''];
    const sorted = sortKey ? sortBy(filtered, sortKey, sortDir || 'asc', {
      name: (item) => item.name, typeVersion, status: (item) => statusOrder(item.status),
    }) : filtered;
    const page = pageSlice(sorted, index, CARD_PAGE_SIZE);
    state.registeredPage = page.current;
    if (!items.length) {
      content.replaceChildren(empty('还没有登记中间件', '先检测本机，选择需要管理的实例；也可以手动登记。', button('检测本机', detect)));
      return;
    }
    let bar = null;
    let bodyNode;
    if (page.rows.length) {
      const visibleIds = page.rows.map((item) => String(item.id));
      let cardEntries = [];
      bar = cardBatchBar({
        selection,
        visibleIds,
        commands: [['启动', (ids) => control(ids, 'start')], ['停止', (ids) => control(ids, 'stop')],
          ['保存为场景', (ids) => saveScene(ctx, items, ids)], ['移除', remove, 'danger']],
        selectAllLabel: '全选当前页',
        onToggleAll: (checkedState) => {
          for (const entry of cardEntries) {
            selection.set(entry.id, checkedState);
            entry.checkbox.checked = checkedState;
            entry.card.classList.toggle('is-selected', checkedState);
          }
        },
      });

      cardEntries = page.rows.map((item) => {
        const id = String(item.id);
        const running = item.status === 'running';
        const entryName = item.entry ? String(item.entry).split(/[\\/]/).pop() : '';
        const transitioning = pending.ops.get(item.id) || '';
        const currentStatus = statusAliases[item.status] || item.status;
        const statusState = transitioning
          ? (transitioning === 'start' ? 'starting' : 'stopping')
          : (!running || item.health === 'reachable' ? currentStatus : item.health === 'unreachable' ? 'error' : 'unknown');
        const statusLabel = transitioning
          ? (transitioning === 'start' ? '正在启动…' : '正在停止…')
          : (() => {
              const base = statusNames[currentStatus] || currentStatus || '未检测';
              return running ? `${base} · ${healthNames[item.health] || healthNames.notProbed}` : base;
            })();
        const kindText = kindName(item.kind);
        const visual = entityVisualSpec(kindText || item.kind, item.name);
        const sourceText = item.service || item.executable || '';

        const checkbox = h('input', {
          type: 'checkbox',
          className: 'favorite-card-checkbox',
          checked: selection.has(id),
          'aria-label': `选择 ${item.name}`,
          onClick: (event) => { event.stopPropagation(); },
          onChange: (event) => {
            selection.set(id, event.target.checked);
            card.classList.toggle('is-selected', event.target.checked);
            bar.update();
          },
        });
        const stopAnd = (fn) => (event) => { event.stopPropagation(); return fn(event); };
        const actionBtn = iconButton(running ? 'stop' : 'play', `${running ? '停止' : '启动'} ${item.name}`,
          stopAnd(() => control([item.id], running ? 'stop' : 'start')));
        actionBtn.disabled = Boolean(transitioning);
        const editBtn = iconButton('edit', `编辑 ${item.name}`, stopAnd(() => saveMiddleware(ctx, item)));

        const classes = ['favorite-card', 'mw-card'];
        if (running) classes.push('is-running');
        else classes.push('is-stopped');
        if (selection.has(id)) classes.push('is-selected');

        const card = h('article', {
          className: classes.join(' '),
          'data-accent': running ? 'emerald' : 'muted',
          tabindex: '0',
          role: 'group',
          'aria-label': item.name,
          onClick: (event) => {
            if (event.target.closest('button, input, label, a')) return;
            saveMiddleware(ctx, item);
          },
          onKeydown: (event) => {
            if (event.target !== card) return;
            if (event.key === 'Enter' || event.key === ' ') {
              event.preventDefault();
              saveMiddleware(ctx, item);
            }
          },
        },
          checkbox,
          h('div', { className: 'favorite-card-body' },
            h('div', { className: 'favorite-card-head' },
              h('div', { className: 'favorite-card-avatar is-vector', 'aria-hidden': 'true' }, iconGlyph(visual.icon, 16)),
              h('div', { className: 'favorite-card-titles' },
                h('h3', { className: 'favorite-card-title', title: item.name }, item.name),
                h('div', { className: 'favorite-card-url mono', title: sourceText }, sourceText || '未配置路径'),
              ),
            ),
            h('div', { className: 'entity-card-status' },
              h('span', { className: 'status', 'data-state': statusState }, statusLabel),
              item.ports?.length ? h('div', { className: 'entity-card-ports' },
                item.ports.map((port) => h('button', {
                  type: 'button',
                  className: 'entity-port-pill mono',
                  title: `点击复制端口 ${port}`,
                  onClick: stopAnd(() => ctx.run(() => ctx.call('quick.copy', { kind: 'plain', text: String(port) }), { success: `已复制端口 ${port}。` })),
                }, `:${port}`))) : null,
            ),
            (item.detail || (item.mode === 'service' && entryName)) && h('p', { className: 'favorite-card-desc', title: item.detail || entryName },
              [item.mode === 'service' && entryName ? `程序入口：${entryName}` : '', item.detail].filter(Boolean).join(' · ')),
            h('div', { className: 'favorite-card-foot' },
              h('div', { className: 'favorite-card-meta' },
                h('span', { className: 'favorite-card-group' }, typeVersion(item) || '未分类'),
                h('small', { className: 'tag tag-subtle' }, normalizeMode(item.mode) === 'service' ? '服务' : '进程'),
              ),
              h('div', { className: 'favorite-card-actions' }, actionBtn, editBtn),
            ),
          ),
        );
        return { id, card, checkbox };
      });
      bar.update();

      bodyNode = h('div', { className: 'favorite-grid-scroll', tabindex: '0', role: 'region', 'aria-label': '已登记实例卡片列表' },
        h('div', { className: 'favorite-grid' }, cardEntries.map((entry) => entry.card)));
    } else {
      bodyNode = empty('没有匹配的项目', '更改搜索词或筛选条件后重试。');
    }

    const runningNow = items.filter((it) => it.status === 'running').length;
    const footerNode = page.last
      ? pagination(page, sorted.length, update)
      : h('footer', { className: 'stage-inline-footer' },
          h('span', {}, `共 ${items.length} 个已登记实例 · 运行中 ${runningNow} · 已停止 ${items.length - runningNow}`),
          h('span', { className: 'mono' }, `当前显示 ${sorted.length} 项`),
        );
    content.replaceChildren(...[bar?.node, bodyNode, footerNode].filter(Boolean));
  };
  const change = (key, value) => {
    state[key] = value;
    selection.clear();
    update();
  };
  const sortSelect = h('select', {
    'aria-label': '排序',
    onChange: (event) => { state.registeredSortKey = event.target.value; update(); },
  }, mwSortChoices.map(([val, label]) => h('option', { value: val }, label)));
  sortSelect.value = state.registeredSortKey || '';
  const searchCtrl = search('名称、类型、服务名或路径', state.registeredQuery || '', (value) => change('registeredQuery', value));
  const statusFilter = listFilter('状态', [['running', '运行中'], ['stopped', '已停止'], ['unknown', '未确认']], state.registeredStatus || '',
    (value) => change('registeredStatus', value));
  const clearRegisteredFilters = () => {
    state.registeredQuery = state.registeredStatus = state.registeredSortKey = '';
    state.registeredPage = 0;
    searchCtrl.querySelector('input').value = '';
    statusFilter.querySelector('select').value = '';
    sortSelect.value = '';
    selection.clear();
    update(0);
    searchCtrl.querySelector('input').focus();
  };
  const mwFilterStatus = filterStatus(clearRegisteredFilters);
  const filterControls = [
    h('span', { className: 'ribbon-divider', 'aria-hidden': 'true' }),
    searchCtrl,
    actions(
      statusFilter,
      h('label', {}, '排序', sortSelect),
      mwFilterStatus.node,
    ),
  ];
  update(state.registeredPage || 0);
  return { panel: panel('', [content], null, { ariaLabel: '已登记实例' }), filterControls };
}

function middlewareLists(state, panels, registeredControls = []) {
  const buttons = {
    registered: button('已登记实例', () => show('registered')),
    detect: button('检测结果', () => show('detect')),
    scenes: button('场景', () => show('scenes')),
  };
  const group = h('div', { className: 'actions list-switch', role: 'group', 'aria-label': '中间件列表' }, buttons.registered, buttons.scenes);
  const regWrap = h('div', { style: 'display:contents' }, ...registeredControls);
  const ribbon = h('div', { className: 'stage-control-ribbon' }, group, regWrap);
  const body = h('div', { className: 'list-stack middleware-lists' }, ribbon);
  let mounted;
  const show = (key) => {
    if (state.candidates && !buttons.detect.parentNode) group.insertBefore(buttons.detect, buttons.scenes);
    state.middlewareList = key;
    for (const [name, control] of Object.entries(buttons)) control.setAttribute('aria-pressed', String(name === key));
    for (const node of registeredControls) node.hidden = key !== 'registered';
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
  const reg = registeredPanel(ctx, items, detect, refreshSummary);
  const lists = middlewareLists(ctx.state, { registered: reg.panel, detect: detectArea, scenes: scenesPanel(ctx, items, scenes) }, reg.filterControls);
  return { actions: [button('检测本机', detect), button('登记中间件', () => saveMiddleware(ctx), 'primary')],
    sections: [summary, lists.body] };
}

function configFieldsEditor(item) {
  const rows = h('div', { className: 'kv-rows' });
  const emptyHint = h('p', { className: 'kv-empty muted' }, '暂无自定义字段，可点击右上角按需添加端口、库名、AppKey 等键值。');
  const syncEmpty = () => {
    emptyHint.hidden = rows.children.length > 0;
  };
  const add = (value = {}) => {
    const name = h('input', { value: value.name || '', placeholder: '字段名，如 appKey', 'aria-label': '自定义字段名', maxLength: 100, autocomplete: 'off' });
    const secret = h('input', { type: 'checkbox', checked: Boolean(value.secret) });
    const content = h('input', { type: secret.checked ? 'password' : 'text', value: value.value || '',
      placeholder: value.secret ? '留空保留原值' : '字段值', 'aria-label': '自定义字段值', maxLength: 16384, autocomplete: 'off' });
    secret.addEventListener('change', () => { content.type = secret.checked ? 'password' : 'text'; });
    const row = h('div', { className: 'kv-row' }, name, content,
      h('label', { className: 'check' }, secret, '敏感'),
      iconButton('trash', '删除字段', () => { row.remove(); syncEmpty(); }));
    rows.append(row);
    syncEmpty();
  };
  for (const value of item?.fields || []) add(value);
  syncEmpty();
  const editor = h('div', { className: 'kv-editor full' },
    h('div', { className: 'kv-head' },
      h('div', { className: 'kv-title' }, h('span', {}, '自定义字段'),
        h('small', { className: 'muted' }, '敏感值加密保存；删除行、改名或取消敏感会清除已存值')),
      button('添加字段', () => add(), 'import-quick-btn')),
    emptyHint,
    rows);
  const collect = () => [...rows.querySelectorAll('.kv-row')].map((row) => {
    const [name, content, secret] = row.querySelectorAll('input');
    return { name: name.value.trim(), value: content.value, secret: secret.checked };
  }).filter((value) => value.name || value.value);
  return { editor, collect };
}

const configTypePresets = ['web', 'MySQL', 'Redis', 'Kafka', 'MQTT', 'Elasticsearch', 'SSH'];

function editConfig(ctx, item, items = []) {
  const custom = configFieldsEditor(item);
  const typeOptions = suggestions(items.map((entry) => entry.type), builtinTypes);
  const environmentOptions = suggestions(items.map((entry) => entry.environment), builtinEnvironments);
  const fields = h('div', { className: 'dialog-sections' },
    formSection({ title: '基础连接', subtitle: '名称、地址与环境分类', icon: 'globe', tone: 'blue' }, formGrid(
      field('name', '名称', { required: true, full: true, value: item?.name, placeholder: '例如 测试环境 MySQL 或 管理后台' }),
      field('address', '地址', { value: item?.address, required: true, full: true, mono: true, placeholder: '例如 127.0.0.1:6379 或 https://example.com' }),
      comboField('type', '类型', { required: true, value: item?.type, options: typeOptions, presets: configTypePresets, placeholder: '选择或输入类型（web 表示网页）' }),
      comboField('environment', '环境', { required: true, value: item?.environment, options: environmentOptions, presets: builtinEnvironments, placeholder: '选择或输入环境' }),
    )),
    formSection({ title: '认证与安全', subtitle: '密码与敏感字段不在列表中明文展示', icon: 'shield', tone: 'violet' }, formGrid(
      field('username', '用户名', { value: item?.username, autocomplete: 'off', placeholder: '可选' }),
      passwordField('password', '秘密', {
        placeholder: item?.hasSecret ? '留空保留原秘密' : '可选，加密保存',
        help: item?.hasSecret ? '已保存加密秘密；留空则保持不变。' : '',
      }),
      item?.hasSecret && h('div', { className: 'full' }, check('clearSecret', '清除已保存的密码')),
      toggleRow('aiBlocked', '禁止 AI 读取此配置', '开启后 MCP 工具无法读取此条目的地址与凭据。', item?.aiBlocked),
    )),
    formSection({ title: '备注与扩展字段', subtitle: '补充说明以及端口、库名、AppKey 等键值', icon: 'layers', tone: 'cyan' },
      field('note', '备注', { multiline: true, compact: true, full: true, value: item?.note, placeholder: '可选说明，支持关键词搜索' }),
      custom.editor,
    ),
  );
  ctx.prompt({
    title: item ? '编辑环境配置' : '新建环境配置',
    subtitle: isMacPlatform()
      ? '按环境管理连接地址与加密凭据，敏感字段使用 macOS 钥匙串加密保护。'
      : '按环境管理连接地址与加密凭据，敏感字段使用 Windows DPAPI 保护。',
    fields,
    size: 'wide',
    onSubmit: async (form) => {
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
    },
  });
}

async function viewConfigSecret(ctx, item) {
  const details = await ctx.run(() => ctx.call('config.get', { id: item.id }));
  if (!details || !ctx.active()) return;
  const secretFields = (details.fields || []).filter((entry) => entry.secret && entry.value);
  const copyPlain = async (text) => Boolean(await ctx.run(() => ctx.call('quick.copy', { kind: 'plain', text })));
  const cards = [];
  if (typeof details.password === 'string' && details.password) {
    cards.push(secretFieldCard('主密码', details.password, () => copyPlain(details.password)));
  }
  for (const entry of secretFields) {
    cards.push(secretFieldCard(entry.name, entry.value, () => copyPlain(entry.value)));
  }
  ctx.prompt({
    title: `查看秘密：${item.name}`,
    subtitle: '仅在当前对话框临时显示，关闭后不保留明文。',
    size: 'compact',
    fields: cards.length
      ? h('div', { className: 'secret-card-list' }, cards)
      : h('p', { className: 'muted' }, '当前配置没有保存主密码或敏感字段。'),
  });
}

async function configView(ctx) {
  const items = await ctx.list('config.list');
  const selection = ctx.select('configs', items);
  const faviconCache = sharedFaviconCache;
  let renderSeq = 0;
  const content = h('div', { className: 'list-stack' });
  const remove = (ids) => ctx.remove({ title: '删除环境配置', description: `删除所选 ${ids.length} 项配置及其保存的秘密。`,
    action: 'config.delete', payload: { ids }, after: selection.clear });
  const move = (ids) => ctx.prompt({
    title: '批量更改环境',
    subtitle: `将同步更新已选 ${ids.length} 项配置的环境归属。`,
    label: '应用',
    size: 'compact',
    fields: h('div', { className: 'dialog-sections' },
      formSection({ title: '目标环境', subtitle: '可直接选择常用环境或输入自定义名称', icon: 'folder', tone: 'blue' },
        comboField('environment', '环境名称', {
          required: true,
          full: true,
          options: suggestions(items.map((item) => item.environment), builtinEnvironments),
          presets: builtinEnvironments,
          placeholder: '选择或输入目标环境',
        }),
      ),
    ),
    onSubmit: (form) => ctx.task(async () => {
      await ctx.call('config.batch', { ids, environment: requiredText(form, 'environment', '目标环境') });
      selection.clear();
    }, { reload: true, success: '所选配置的环境已更新。' }),
  });
  const { state } = ctx;
  const add = () => editConfig(ctx, null, items);
  const duplicate = (item) => ctx.run(async () => {
    const copy = await ctx.call('config.duplicate', { id: item.id });
    if (!ctx.active()) return;
    items.unshift(copy);
    state.configPage = 0;
    update(0);
    editConfig(ctx, copy, items);
  }, { success: '已创建副本，修改后保存。' });
  const isWebConfig = (item) => String(item.type || '').toLowerCase() === 'web' || isWebAddress(item.address);
  const openConfigSite = (item) => {
    if (String(item.type || '').toLowerCase() === 'web') {
      return ctx.run(() => ctx.call('config.open', { id: item.id }));
    }
    return ctx.run(() => ctx.call('quick.openURL', { url: item.address }));
  };
  const sortChoices = [
    ['', '默认顺序'],
    ['name:asc', '名称 A→Z'],
    ['environmentType:asc', '按环境 / 类型'],
    ['address:asc', '按地址'],
  ];

  const update = (index = state.configPage || 0) => {
    const { query = '', configEnvironment = '', configType = '', configSortKey = '' } = state;
    const activeFilter = Boolean(query.trim() || configEnvironment || configType || configSortKey);
    const filtered = items.filter((item) => (!configEnvironment || item.environment === configEnvironment) &&
      (!configType || item.type === configType) && textMatches(query,
        [item.name, item.type, item.environment, item.address, item.username, item.note,
          ...(item.fields || []).filter((entry) => !entry.secret).flatMap((entry) => [entry.name, entry.value])]));
    cfgFilterStatus.update(filtered.length, items.length, activeFilter);
    selection.retain(filtered);
    if (!filtered.length) {
      state.configPage = 0;
      content.replaceChildren(items.length
        ? empty('没有匹配的项目', '更改搜索词或筛选条件后重试。', button('清除筛选', clearFilters))
        : empty('还没有环境配置', '添加连接地址、账号和秘密，在此处统一查找。', button('新建配置', add, 'primary')));
      return;
    }
    const [sortKey, sortDir] = configSortKey ? configSortKey.split(':') : ['', ''];
    const sorted = sortKey ? sortBy(filtered, sortKey, sortDir || 'asc', {
      name: (item) => item.name, environmentType, address: (item) => item.address,
    }) : filtered;
    const page = pageSlice(sorted, index, CARD_PAGE_SIZE);
    state.configPage = page.current;
    const visibleIds = page.rows.map((item) => String(item.id));
    let cardEntries = [];
    const bar = cardBatchBar({
      selection,
      visibleIds,
      commands: [['更改环境', move], ['删除', remove, 'danger']],
      selectAllLabel: '全选当前页',
      onToggleAll: (checkedState) => {
        for (const entry of cardEntries) {
          selection.set(entry.id, checkedState);
          entry.checkbox.checked = checkedState;
          entry.card.classList.toggle('is-selected', checkedState);
        }
      },
    });

    cardEntries = page.rows.map((item) => {
      const id = String(item.id);
      const web = isWebConfig(item);
      const hasWebURL = web && isWebAddress(item.address);
      const cacheKey = hasWebURL ? `${id}|${item.address}` : '';
      const { host, display } = web ? siteHostInfo(item.address) : { host: '', display: item.address || '' };
      const visual = entityVisualSpec(item.type, `${item.name} ${item.environment}`);
      const cardAccent = item.aiBlocked ? 'purple' : visual.accent;
      const glowEl = h('div', { className: 'favorite-card-glow', 'aria-hidden': 'true' });
      const vectorNode = iconGlyph(visual.icon, 16);
      const avatarEl = h('div', { className: 'favorite-card-avatar is-vector', 'aria-hidden': 'true' }, vectorNode);
      const applyFavicon = (raw) => {
        const src = safeFavicon(raw);
        if (!src) return;
        const iconImg = h('img', {
          className: 'favorite-card-favicon',
          src,
          alt: '',
          decoding: 'async',
          onError: () => {
            avatarEl.classList.remove('has-icon');
            avatarEl.classList.add('is-vector');
            avatarEl.replaceChildren(iconGlyph(visual.icon, 16));
            glowEl.replaceChildren();
          },
        });
        avatarEl.classList.remove('is-vector');
        avatarEl.classList.add('has-icon');
        avatarEl.replaceChildren(iconImg);
        glowEl.replaceChildren(h('img', { className: 'favorite-card-glow-img', src, alt: '', decoding: 'async' }));
      };
      if (cacheKey && faviconCache.has(cacheKey)) {
        applyFavicon(faviconCache.get(cacheKey));
      }

      const checkbox = h('input', {
        type: 'checkbox',
        className: 'favorite-card-checkbox',
        checked: selection.has(id),
        'aria-label': `选择 ${item.name}`,
        onClick: (event) => { event.stopPropagation(); },
        onChange: (event) => {
          selection.set(id, event.target.checked);
          card.classList.toggle('is-selected', event.target.checked);
          bar.update();
        },
      });
      const stopAnd = (fn) => (event) => { event.stopPropagation(); return fn(event); };
      const copyPlain = (label, text) => ctx.run(() => ctx.call('quick.copy', { kind: 'plain', text: String(text || '') }), {
        success: `已复制 ${label}。`,
      });
      const copyAddress = () => copyPlain(`${item.name} 的地址`, item.address);

      const openConfigDrawer = () => {
        let secretData = null;
        let secretRevealed = false;
        const renderDrawerContent = () => {
          const kvRows = [
            h('div', { className: 'drawer-kv-row' },
              h('div', { className: 'drawer-kv-head' }, '连接地址', item.address && h('button', { type: 'button', className: 'drawer-mini-btn', onClick: () => copyAddress() }, '复制')),
              h('div', { className: 'drawer-kv-val mono' }, item.address || '未填写'),
            ),
            item.username && h('div', { className: 'drawer-kv-row' },
              h('div', { className: 'drawer-kv-head' }, '账号', h('button', { type: 'button', className: 'drawer-mini-btn', onClick: () => copyPlain('账号', item.username) }, '复制')),
              h('div', { className: 'drawer-kv-val mono' }, item.username),
            ),
            item.hasSecret && h('div', { className: 'drawer-kv-row' },
              h('div', { className: 'drawer-kv-head' },
                isMacPlatform() ? '加密秘密 (Keychain)' : '加密秘密 (Windows DPAPI)',
                h('span', { style: 'display:inline-flex;gap:5px' },
                  h('button', {
                    type: 'button',
                    className: 'drawer-mini-btn',
                    onClick: async () => {
                      if (!secretRevealed) {
                        if (!secretData) {
                          secretData = await ctx.run(() => ctx.call('config.get', { id: item.id }));
                          if (!secretData) return;
                        }
                        secretRevealed = true;
                      } else {
                        secretRevealed = false;
                      }
                      renderDrawerContent();
                    },
                  }, secretRevealed ? '隐藏' : '解密查看'),
                  secretRevealed && secretData?.password && h('button', {
                    type: 'button',
                    className: 'drawer-mini-btn',
                    onClick: () => copyPlain('密码', secretData.password),
                  }, '复制'),
                ),
              ),
              h('div', { className: `drawer-kv-val mono${secretRevealed ? ' is-secret-live' : ''}` },
                secretRevealed ? (secretData?.password || '无主密码（见下方敏感字段）') : '••••••••••••'),
            ),
          ].filter(Boolean);

          const fieldsToRender = (secretRevealed && Array.isArray(secretData?.fields) ? secretData.fields : item.fields) || [];
          const fieldsCard = fieldsToRender.length
            ? h('div', { className: 'drawer-kv-card' }, ...fieldsToRender.map((entry) => h('div', { className: 'drawer-kv-row' },
                h('div', { className: 'drawer-kv-head' },
                  entry.name,
                  (!entry.secret || secretRevealed) && entry.value
                    ? h('button', { type: 'button', className: 'drawer-mini-btn', onClick: () => copyPlain(entry.name, entry.value) }, '复制')
                    : null,
                ),
                h('div', { className: `drawer-kv-val mono${entry.secret && secretRevealed ? ' is-secret-live' : ''}` },
                  entry.secret && !secretRevealed ? '••••••••••••' : (entry.value || '—')),
              )))
            : null;

          const nodes = [
            h('div', { className: 'drawer-head' },
              h('div', { className: 'drawer-title-group' },
                h('div', { className: 'favorite-card-avatar is-vector drawer-avatar', 'data-accent': cardAccent, 'aria-hidden': 'true' }, iconGlyph(visual.icon, 18)),
                h('div', { className: 'drawer-title-copy' },
                  h('h2', {}, item.name),
                  h('span', { className: 'muted' }, [item.environment, item.type].filter(Boolean).join(' · ') || '环境配置'),
                ),
              ),
              iconButton('x', '关闭抽屉', () => ctx.closeDrawer(), 'drawer-close-btn'),
            ),
            item.note && h('p', { className: 'drawer-note' }, item.note),
            h('div', { className: 'drawer-kv-card' }, ...kvRows),
            fieldsCard && h('div', { className: 'drawer-section-label' }, `扩展字段 (${fieldsToRender.length})`),
            fieldsCard,
            h('div', { className: 'drawer-kv-card' },
              h('div', { className: 'drawer-kv-row drawer-guard-row' },
                h('div', {},
                  h('div', { className: 'drawer-guard-title' }, 'MCP AI 读取保护'),
                  h('div', { className: 'muted', style: 'font-size:.78rem' }, item.aiBlocked ? '已禁止 AI 读取此配置的任何信息' : '已授权受信任本机 AI 客户端读取非敏感元数据'),
                ),
                h('span', { className: item.aiBlocked ? 'tag entity-card-badge-warn' : 'tag entity-card-badge-ready' }, item.aiBlocked ? 'AI 隔离' : '允许读取'),
              ),
            ),
            h('div', { className: 'drawer-foot' },
              h('div', { className: 'drawer-foot-left' },
                web && button('打开站点', () => openConfigSite(item)),
                button('AI 引用', () => ctx.run(() => ctx.call('config.copy', { id: item.id }), { success: '无秘密引用已复制。' })),
                button('副本', () => { ctx.closeDrawer(); void duplicate(item); }),
              ),
              button('编辑配置', () => { ctx.closeDrawer(); editConfig(ctx, item, items); }, 'primary'),
            ),
          ];
          ctx.openDrawer(nodes, { onClose: () => { secretData = null; secretRevealed = false; } });
        };
        renderDrawerContent();
      };

      const displayType = String(item.type || '').toLowerCase() === 'web' ? 'Web' : (item.type || '');
      const subtitleText = [displayType, item.fields?.length ? `${item.fields.length} 扩展字段` : ''].filter(Boolean).join(' · ') || '配置项';
      const card = h('article', {
        className: selection.has(id) ? 'favorite-card config-card is-selected' : 'favorite-card config-card',
        'data-accent': cardAccent,
        tabindex: '0',
        role: 'group',
        'aria-label': item.name,
        onClick: (event) => {
          if (event.target.closest('button, input, label, a')) return;
          openConfigDrawer();
        },
        onKeydown: (event) => {
          if (event.target !== card) return;
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault();
            openConfigDrawer();
          }
        },
      },
        glowEl,
        checkbox,
        h('div', { className: 'favorite-card-body' },
          h('div', { className: 'favorite-card-head' },
            avatarEl,
            h('div', { className: 'favorite-card-titles' },
              h('button', {
                type: 'button',
                className: 'favorite-card-title-btn',
                title: `${item.name}（点击查看完整详情）`,
                onClick: stopAnd(() => openConfigDrawer()),
              }, item.name),
              h('div', { className: 'config-card-sub' }, subtitleText),
            ),
            item.environment && h('span', { className: 'env-pill-badge', title: item.environment }, item.environment),
          ),
          h('div', { className: 'host-line' },
            h('button', {
              type: 'button',
              className: 'favorite-card-url mono is-copyable',
              title: item.address ? `${item.address}（点击复制地址）` : '未填写地址',
              onClick: stopAnd(() => item.address && copyAddress()),
            }, display || '未填写地址'),
            item.address && iconButton('copy', `复制 ${item.name} 的地址`, stopAnd(() => copyAddress()), 'host-copy-btn'),
          ),
          h('div', { className: 'favorite-card-foot config-card-foot' },
            h('div', { className: 'favorite-card-meta' },
              item.username && h('span', { className: 'config-cred-user mono', title: item.username }, item.username),
              item.hasSecret && h('span', { className: 'config-flag is-ready', title: '已加密保存密码' }, '● 已加密'),
              item.aiBlocked && h('span', { className: 'config-flag is-lock', title: '禁止 AI 读取此配置' }, 'AI 隔离'),
              !item.username && !item.hasSecret && !item.aiBlocked && h('span', { className: 'config-cred-user' }, '点击查看详情'),
            ),
            h('div', { className: 'favorite-card-actions' },
              web && iconButton('open', `打开 ${item.name}`, stopAnd(() => openConfigSite(item))),
              item.hasSecret && iconButton('eye', `查看 ${item.name} 的秘密`, stopAnd(() => viewConfigSecret(ctx, item))),
              iconButton('link', `复制 ${item.name} 的 AI 引用`, stopAnd(() => ctx.run(() => ctx.call('config.copy', { id: item.id }), { success: '无秘密引用已复制。' }))),
              iconButton('edit', `编辑 ${item.name}`, stopAnd(() => editConfig(ctx, item, items))),
            ),
          ),
        ),
      );

      return { id, cacheKey, card, checkbox, applyFavicon };
    });
    bar.update();

    // 与收藏页一致：对涉及网站站点的环境配置分两阶段非阻塞加载 Favicon 图标与氛围光
    const seq = ++renderSeq;
    loadTwoPhaseFavicons({
      ctx,
      action: 'config.favicons',
      cache: faviconCache,
      entries: cardEntries,
      isStale: () => seq !== renderSeq,
    });

    const gridScroll = h('div', { className: 'favorite-grid-scroll', tabindex: '0', role: 'region', 'aria-label': '环境配置卡片列表' },
      h('div', { className: 'favorite-grid' }, cardEntries.map((entry) => entry.card)));
    const cfgFooter = page.last
      ? pagination(page, sorted.length, update)
      : h('footer', { className: 'stage-inline-footer' },
          h('span', {}, `共 ${items.length} 条环境配置 · 点按卡片查看完整凭据与扩展字段`),
          h('span', { className: 'mono' }, `当前显示 ${sorted.length} 项`),
        );
    content.replaceChildren(...[bar.node, gridScroll, cfgFooter].filter(Boolean));
  };
  const change = (key, value) => {
    state[key] = value;
    state.configPage = 0;
    selection.clear();
    update(0);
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
  const envValues = suggestions(items.map((item) => item.environment), []).filter((v) => items.some((it) => it.environment === v));
  if (state.configEnvironment && !envValues.includes(state.configEnvironment)) {
    state.configEnvironment = '';
    selection.clear();
  }
  const envPillGroup = h('div', { className: 'env-pill-ribbon', role: 'group', 'aria-label': '按环境筛选' });
  const renderEnvPills = () => {
    const pills = ['', ...envValues].map((val) => {
      const active = (state.configEnvironment || '') === val;
      return h('button', {
        type: 'button',
        className: `env-filter-pill${active ? ' is-active' : ''}`,
        'aria-pressed': String(active),
        onClick: () => {
          change('configEnvironment', val);
          renderEnvPills();
        },
      }, h('span', { className: 'ef-dot', 'aria-hidden': 'true' }), val || '全部');
    });
    envPillGroup.replaceChildren(...pills);
  };
  renderEnvPills();
  const type = configFilter('类型', 'type', 'configType');
  const sortSelect = h('select', {
    'aria-label': '排序',
    onChange: (event) => { state.configSortKey = event.target.value; state.configPage = 0; update(0); },
  }, sortChoices.map(([val, label]) => h('option', { value: val }, label)));
  sortSelect.value = state.configSortKey || '';
  const clearFilters = () => {
    const input = filter.querySelector('input');
    input.value = type.querySelector('select').value = sortSelect.value = '';
    state.configEnvironment = state.configType = state.configSortKey = '';
    renderEnvPills();
    change('query', '');
    input.focus();
  };
  const cfgFilterStatus = filterStatus(clearFilters);
  update(state.configPage || 0);
  const topRibbon = h('div', { className: 'stage-control-ribbon' },
    envPillGroup,
    h('span', { className: 'ribbon-divider', 'aria-hidden': 'true' }),
    filter,
    actions(type, h('label', {}, '排序', sortSelect), cfgFilterStatus.node),
  );
  return { actions: [button('新建配置', add, 'primary')], sections: [topRibbon, panel('', h('div', { className: 'list-stack' }, content), null, { ariaLabel: '环境配置' })] };
}

const envPathSeparator = () => (isMacPlatform() ? ':' : ';');
const isPathListEnv = (name, value) => /^(?:path|pathext|psmodulepath|classpath|include|lib|dyld_library_path|ld_library_path)$/i.test(String(name || '').trim()) || String(value || '').includes(envPathSeparator());

function envPathListEditor(initialValue) {
  const sep = envPathSeparator();
  const isMac = isMacPlatform();
  const rowsEl = h('div', { className: 'path-rows' });
  const countEl = h('small', { className: 'tag' });
  const hintEl = h('small', { className: 'muted' });
  let dirty = false;
  const syncMeta = () => {
    const count = rowsEl.querySelectorAll('.path-row').length;
    countEl.textContent = `共 ${count} 条`;
  };
  const addRow = (val = '', focus = false, markDirty = false) => {
    if (markDirty) dirty = true;
    const input = h('input', {
      type: 'text',
      className: 'mono',
      value: val,
      placeholder: isMac ? '例如 /opt/homebrew/bin' : '例如 D:\\DevTools\\bin',
      'aria-label': '路径项',
      autocomplete: 'off',
      onInput: () => { dirty = true; },
      onKeyDown: (e) => { if (e.key === 'Enter') { e.preventDefault(); addRow('', true, true); } },
    });
    const upBtn = iconButton('up', '上移一项', () => {
      const prev = row.previousElementSibling;
      if (prev) {
        rowsEl.insertBefore(row, prev);
        dirty = true;
      }
    });
    const downBtn = iconButton('down', '下移一项', () => {
      const next = row.nextElementSibling;
      if (next) {
        rowsEl.insertBefore(next, row);
        dirty = true;
      }
    });
    const delBtn = iconButton('trash', '删除此路径', () => {
      row.remove();
      dirty = true;
      syncMeta();
    });
    const row = h('div', { className: 'path-row' }, input, upBtn, downBtn, delBtn);
    rowsEl.append(row);
    syncMeta();
    if (focus) input.focus();
  };
  const setFromRaw = (raw) => {
    rowsEl.replaceChildren();
    const parts = String(raw ?? '').split(sep).map((s) => s.trim()).filter(Boolean);
    if (!parts.length) addRow('');
    else for (const part of parts) addRow(part);
    dirty = false;
    hintEl.textContent = '';
    syncMeta();
  };
  const getRaw = () => [...rowsEl.querySelectorAll('.path-row input')]
    .map((el) => el.value.trim())
    .filter(Boolean)
    .join(sep);
  const dedup = () => {
    const seen = new Set();
    let removed = 0;
    for (const row of [...rowsEl.querySelectorAll('.path-row')]) {
      const val = row.querySelector('input').value.trim();
      const key = val.replace(/[\\/]+$/, '').toLowerCase();
      if (!val || seen.has(key)) {
        row.remove();
        if (val) removed++;
      } else {
        seen.add(key);
      }
    }
    if (!rowsEl.children.length) addRow('');
    if (removed > 0) dirty = true;
    syncMeta();
    hintEl.textContent = removed > 0 ? `已移除 ${removed} 条重复路径` : '没有发现重复路径';
  };
  setFromRaw(initialValue);
  const node = h('div', { className: 'path-editor' },
    h('div', { className: 'path-editor-head' },
      h('div', { className: 'path-editor-meta' }, countEl, hintEl),
      actions(button('去重', dedup), button('添加路径', () => addRow('', true, true))),
    ),
    rowsEl,
  );
  return { node, setFromRaw, getRaw, isDirty: () => dirty };
}

function editEnv(ctx, scope, item) {
  const isMac = isMacPlatform();
  const sep = envPathSeparator();
  const defaultList = isPathListEnv(item?.name, item?.value);
  const modeSwitch = segmentedField('envEditMode', '编辑模式', {
    value: defaultList ? 'list' : 'raw',
    choices: [['list', `逐行路径列表（${sep} 分隔）`], ['raw', '原始文本']],
  });
  const valueField = field('value', '变量值', { value: item?.value, multiline: true, mono: true, full: true, autocomplete: 'off', placeholder: '输入变量值' });
  const textarea = valueField.querySelector('textarea');
  const listEditor = envPathListEditor(item?.value || '');

  const syncEditorMode = () => {
    const isList = modeSwitch.getValue() === 'list';
    if (isList) listEditor.setFromRaw(textarea.value);
    else if (listEditor.isDirty()) textarea.value = listEditor.getRaw();
    listEditor.node.hidden = !isList;
    valueField.hidden = isList;
  };
  modeSwitch.addEventListener('change', syncEditorMode);
  listEditor.node.hidden = !defaultList;
  valueField.hidden = defaultList;

  const fields = h('div', { className: 'dialog-sections' },
    formSection({
      title: '变量标识',
      subtitle: scope === 'system' ? '作用于系统级环境变量' : '作用于当前用户环境变量',
      icon: 'terminal',
      tone: 'blue',
    },
    field('name', '变量名', { required: true, readOnly: Boolean(item), value: item?.name, mono: true, full: true, placeholder: '例如 JAVA_HOME 或 PATH' }),
    ),
    formSection({ title: '变量内容', subtitle: '路径类变量支持按行增删、调序和一键去重', icon: 'layers', tone: 'violet' },
      modeSwitch,
      listEditor.node,
      valueField,
    ),
  );
  ctx.prompt({
    title: item ? '编辑环境变量' : '新增环境变量',
    subtitle: isMac
      ? (scope === 'system'
        ? 'macOS 系统级路径（/etc/paths）默认只读；建议在「当前用户」范围维护环境变量。'
        : '写入 ~/.zshrc 并同步到当前会话；新打开的终端会自动生效。')
      : (scope === 'system'
        ? '写入 Windows 系统环境变量；已运行的终端或程序通常需要重启生效。'
        : '写入当前用户环境变量；已运行的终端或程序通常需要重启生效。'),
    size: defaultList ? 'wide' : 'compact',
    fields,
    onSubmit: async (form) => {
      const name = requiredText(form, 'name', '变量名');
      if (name.includes('=')) throw new Error('变量名不能包含等号。');
      const finalValue = modeSwitch.getValue() === 'list' && listEditor.isDirty() ? listEditor.getRaw() : valueOf(form, 'value');
      await ctx.task(() => ctx.call('env.save', { scope, name, value: finalValue }),
        { reload: true, success: '环境变量已保存；已运行的应用可能需要重启。' });
    },
  });
}

function envValueCell(value, visible, name = '', onCopySeg = null) {
  if (typeof value !== 'string') return h('span', { className: 'muted' }, '值不可用');
  if (value === '') return h('span', { className: 'muted' }, '空值');
  if (!visible) {
    const isPath = isPathListEnv(name, value);
    const hint = isPath
      ? `路径列表 · ${value.split(envPathSeparator()).filter(Boolean).length} 项`
      : `${value.length} 字符`;
    return h('span', { className: 'env-masked-wrap' },
      h('span', { className: 'env-masked-pill', title: '点击右侧眼睛图标查看变量值' }, '••••••'),
      h('span', { className: 'env-masked-meta mono' }, hint),
    );
  }
  if (isPathListEnv(name, value)) {
    const segs = value.split(envPathSeparator()).map((s) => s.trim()).filter(Boolean);
    if (segs.length > 1) {
      return h('div', { className: 'env-path-chips' }, ...segs.map((seg) => h('button', {
        type: 'button',
        className: 'env-path-chip mono',
        title: `${seg}（点击复制单条路径）`,
        onClick: () => onCopySeg?.(seg),
      }, seg)));
    }
  }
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
  const revealedRows = new Set();
  const remove = (names) => ctx.remove({ title: '删除环境变量', description: `从${scope === 'system' ? '系统' : '当前用户'}环境删除 ${names.length} 个变量。`,
    action: 'env.delete', payload: { scope, names }, after: selection.clear });
  const switchScope = (nextScope) => {
    if (nextScope === scope) return;
    selection.clear();
    state.scope = nextScope;
    state.envPage = 0;
    void ctx.reload();
  };
  const scopeSwitch = h('div', { className: 'actions list-switch', role: 'group', 'aria-label': '作用范围' },
    h('button', { type: 'button', 'aria-pressed': String(scope === 'user'), onClick: () => switchScope('user') }, '当前用户'),
    h('button', { type: 'button', 'aria-pressed': String(scope === 'system'), onClick: () => switchScope('system') }, '系统'),
  );
  const content = h('div', { className: 'list-stack' });
  const update = () => {
    const { envQuery = '', envPage = 0 } = state;
    const filtered = items.filter(({ name, value }) => textMatches(envQuery, (showValues || revealedRows.has(name)) ? [name, value] : [name]));
    const sort = tableSort(state, 'envSort', () => { state.envPage = 0; update(); });
    const sorted = sortBy(filtered, sort.key, sort.direction, { name: (item) => item.name, value: (item) => item.value });
    const page = pageSlice(sorted, envPage);
    state.envPage = page.current;
    if (!items.length) {
      content.replaceChildren(empty('此范围没有环境变量', '选择另一作用范围，或新增一个变量。', button('新增变量', add)));
      return;
    }
    const envFooter = page.last
      ? pagination(page, filtered.length, (index) => { state.envPage = index; update(); })
      : h('footer', { className: 'stage-inline-footer' },
          h('span', {}, `${scope === 'system' ? '系统级' : '当前用户'}环境变量 · 共 ${items.length} 项`),
          h('span', { className: 'mono' }, `当前显示 ${filtered.length} 项`),
        );
    content.replaceChildren(...sortableCollection({ title: '变量列表', items: page.rows, sort,
      columns: [{ label: '名称', key: 'name' }, { label: '值', key: 'value' }, '操作'],
      row: (item) => {
        const rowVisible = showValues || revealedRows.has(item.name);
        const toggleRowBtn = iconButton(rowVisible ? 'eyeOff' : 'eye', `${rowVisible ? '隐藏' : '查看'} ${item.name} 的值`, () => {
          if (showValues) {
            showValues = false;
            revealedRows.clear();
            for (const entry of items) {
              if (entry.name !== item.name) revealedRows.add(entry.name);
            }
            syncVisibility();
          } else if (revealedRows.has(item.name)) {
            revealedRows.delete(item.name);
          } else {
            revealedRows.add(item.name);
          }
          update();
        });
        toggleRowBtn.setAttribute('aria-pressed', String(rowVisible));
        return {
          key: item.name,
          label: item.name,
          cells: [h('code', {}, item.name), envValueCell(item.value, rowVisible, item.name, (seg) => ctx.run(() => ctx.call('quick.copy', { kind: 'plain', text: seg }), { success: '已复制路径条目。' }))],
          controls: [
            toggleRowBtn,
            iconButton('copy', `复制 ${item.name} 的值`, () => ctx.run(() => ctx.call('quick.copy', { kind: 'plain', text: String(item.value ?? '') }), { success: `已复制 ${item.name} 的变量值。` })),
            editButton(item, () => editEnv(ctx, scope, item)),
          ],
        };
      },
      selection, commands: [['删除', remove, 'danger']], filtered: Boolean(envQuery.trim()),
    }).filter(Boolean), envFooter);
  };
  const filter = search('搜索', state.envQuery || '', (value) => {
    state.envQuery = value;
    state.envPage = 0;
    selection.clear();
    update();
  });
  const label = '显示全部变量值';
  const setVisibility = (visible) => {
    showValues = visible;
    revealedRows.clear();
    if (state.envQuery?.trim()) {
      state.envPage = 0;
      selection.clear();
    }
    syncVisibility();
    update();
  };
  const visibility = button('显示全部', () => {
    if (scope === 'system' && !showValues && !systemValuesConfirmed) {
      ctx.prompt({
        title: '显示系统变量值',
        subtitle: '系统变量可能包含令牌、路径或凭据信息。',
        size: 'confirm',
        fields: h('p', {}, '确认在当前页面明文显示全部系统环境变量的值吗？'),
        label: '确认显示',
        onSubmit: () => {
          if (!ctx.active()) return;
          systemValuesConfirmed = true;
          setVisibility(true);
        },
      });
      return;
    }
    setVisibility(!showValues);
  }, 'env-reveal-all-btn');
  const syncVisibility = () => {
    visibility.textContent = showValues ? '隐藏全部' : '显示全部';
    visibility.setAttribute('aria-pressed', String(showValues));
    visibility.title = showValues ? '隐藏全部变量值' : '明文显示全部变量值';
    filter.querySelector('input').placeholder = showValues ? '搜索变量名或变量值' : '搜索变量名';
  };
  syncVisibility();
  update();
  const envRibbon = h('div', { className: 'stage-control-ribbon' },
    scopeSwitch,
    h('span', { className: 'ribbon-divider', 'aria-hidden': 'true' }),
    filter,
    actions(visibility),
  );
  return { actions: [button('新增变量', add, 'primary')], sections: [envRibbon, panel('', h('div', { className: 'list-stack' }, content), null, { ariaLabel: '变量列表' })] };
}

export const environmentPages = {
  middleware: { title: '中间件', description: '检测本机实例，登记后可批量启停并保存为场景。', list: true, render: middlewareView },
  config: { title: '环境配置', description: '按环境查找连接配置，单独保存秘密。', list: true, render: configView },
  env: { title: '环境变量', description: '查看和维护本机的用户及系统环境变量。', list: true, render: envView },
};
