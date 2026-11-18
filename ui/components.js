const byId = (id) => document.getElementById(id);

export function h(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(props)) {
    if (key.startsWith('on')) node.addEventListener(key.slice(2).toLowerCase(), value);
    else if (value != null && key in node && !key.startsWith('aria')) node[key] = value;
    else if (value != null) node.setAttribute(key, value);
  }
  node.append(...children.flat().filter((child) => child != null && child !== false));
  return node;
}

export function button(label, onClick, className = '', ariaLabel = label) {
  return h('button', { type: 'button', className, onClick, 'aria-label': ariaLabel }, label);
}

export function panel(title, body, actions) {
  return h('section', { className: 'panel', 'aria-label': title },
    h('header', { className: 'panel-title' }, h('h2', {}, title), actions), body);
}

export const empty = (title, body, action) => h('div', { className: 'state' },
  h('h2', {}, title), h('p', {}, body), action);
export const actions = (...children) => h('div', { className: 'actions' }, children);
export const code = (value) => h('code', {}, value || '未填写');
let fieldCount = 0;

export function field(name, label, options = {}) {
  const { value, choices, help, full, multiline, ...attrs } = options;
  let input;
  if (choices) {
    input = h('select', { name, ...attrs }, choices.map(([key, text]) => h('option', { value: key }, text)));
  } else {
    input = h(multiline ? 'textarea' : 'input', { name, ...attrs });
  }
  if (value != null) input.value = value;
  const helpId = help ? `field-help-${++fieldCount}` : null;
  if (helpId) input.setAttribute('aria-describedby', helpId);
  return h('div', { className: full ? 'field full' : 'field' },
    h('label', {}, label, input), help && h('small', { id: helpId }, help));
}

export function check(name, label, checked = false, value = 'on') {
  return h('label', { className: 'check' }, h('input', { type: 'checkbox', name, checked, value }), label);
}

export function search(label, value, onInput) {
  return h('label', {}, h('span', {}, label),
    h('input', { type: 'search', value, onInput: (event) => onInput(event.target.value), autocomplete: 'off' }));
}

export function table({ title, columns, rows, selection, buttons }) {
  const visibleKeys = rows.map((row) => String(row.key));
  const all = selection && h('input', {
    type: 'checkbox', 'aria-label': '选择当前页全部项目', checked: visibleKeys.every((key) => selection.has(key)),
  });
  const rowChecks = [];
  const update = () => {
    const count = visibleKeys.filter((key) => selection.has(key)).length;
    all.checked = count === visibleKeys.length;
    all.indeterminate = count > 0 && !all.checked;
    if (buttons) buttons.update();
  };
  const body = rows.map(({ key, label, cells, controls }) => {
    const id = String(key);
    const checkbox = selection && h('input', {
      type: 'checkbox', checked: selection.has(id), 'aria-label': `选择 ${label}`,
      onChange: (event) => { selection.set(id, event.target.checked); update(); },
    });
    if (checkbox) rowChecks.push(checkbox);
    return h('tr', {}, checkbox && h('td', { className: 'selector' }, checkbox),
      cells.map((cell, index) => h(index === 0 ? 'th' : 'td', index === 0 ? { scope: 'row' } : {}, cell)),
      controls && h('td', { className: 'action-cell' }, actions(...controls)));
  });
  if (all) {
    all.addEventListener('change', () => {
      visibleKeys.forEach((key) => selection.set(key, all.checked));
      rowChecks.forEach((checkbox) => { checkbox.checked = all.checked; });
      update();
    });
    update();
  }
  return h('div', { className: 'table-scroll', tabindex: '0', role: 'region', 'aria-label': title },
    h('table', { 'aria-label': title }, h('thead', {}, h('tr', {},
      all && h('th', { scope: 'col', className: 'selector' }, all), columns.map((title) => h('th', { scope: 'col' }, title)))),
    h('tbody', {}, body)));
}

export function batchBar(selection, commands) {
  const label = h('small', { role: 'status' });
  const buttons = commands.map(([name, run, style]) => button(name, () => run(selection.keys()), style));
  const update = () => {
    const count = selection.keys().length;
    label.textContent = `已选 ${count} 项`;
    for (const item of buttons) item.disabled = count === 0;
  };
  update();
  return { node: h('div', { className: 'toolbar' }, label, actions(...buttons)), update };
}

export function collection({ title, columns, items, row, selection, commands, emptyTitle, emptyBody, filtered = false }) {
  const bar = selection && batchBar(selection, commands);
  return [bar?.node, items.length ? table({ title, columns, rows: items.map(row), selection, buttons: bar }) :
    empty(filtered ? '没有匹配的项目' : emptyTitle, filtered ? '更改搜索词或筛选条件后重试。' : emptyBody)];
}

export function makeDialog() {
  const dialog = byId('dialog');
  const form = byId('dialog-form');
  const body = byId('dialog-body');
  const error = byId('dialog-error');
  const submit = byId('dialog-submit');
  const cancel = byId('dialog-cancel');
  let run;
  let busy = false;
  let previous;
  cancel.addEventListener('click', () => dialog.close());
  dialog.addEventListener('cancel', (event) => { if (busy) event.preventDefault(); });
  dialog.addEventListener('close', () => {
    body.replaceChildren();
    run = undefined;
    if (previous?.isConnected) previous.focus();
    else if (!document.activeElement || document.activeElement === document.body) byId('page-title').focus();
  });
  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    if (busy || !run) return;
    error.hidden = true;
    const values = new FormData(form);
    busy = true;
    submit.disabled = cancel.disabled = true;
    form.setAttribute('aria-busy', 'true');
    try {
      await run(values);
      dialog.close();
    } catch (failure) {
      error.textContent = failure?.message || '操作未完成。';
      error.hidden = false;
    } finally {
      values.delete('password');
      form.setAttribute('aria-busy', 'false');
      busy = false;
      submit.disabled = cancel.disabled = false;
    }
  });
  return ({ title, fields, label = '保存', onSubmit, danger = false }) => {
    if (dialog.open) return;
    previous = document.activeElement;
    byId('dialog-title').textContent = title;
    body.replaceChildren(fields);
    error.hidden = true;
    error.textContent = '';
    submit.textContent = label;
    submit.className = danger ? 'danger' : 'primary';
    submit.hidden = !onSubmit;
    cancel.textContent = onSubmit ? '取消' : '关闭';
    run = onSubmit;
    dialog.showModal();
    if (danger || !onSubmit) cancel.focus();
  };
}

export const formGrid = (...children) => h('div', { className: 'field-grid' }, children);
export const mutationId = (item) => item?.id == null ? {} : { id: item.id };
export const checked = (data, key) => data.has(key);
export const valueOf = (data, key) => String(data.get(key) ?? '');
export const textOf = (data, key) => valueOf(data, key).trim();
export function requiredText(data, key, label) {
  const value = textOf(data, key);
  if (!value) throw new Error(`请填写${label}。`);
  return value;
}
export const tokens = (value) => [...new Set(value.split(/[,，\n]/).map((item) => item.trim()).filter(Boolean))];
export const textMatches = (value, fields) => fields.some((field) => String(field ?? '').toLocaleLowerCase().includes(value.trim().toLocaleLowerCase()));
export const safeThumbnail = (value) => typeof value === 'string' && /^data:image\/(?:png|jpeg|webp);base64,[a-z\d+/]+={0,2}$/i.test(value) ? value : '';

export function pageSlice(items, index, size = 50) {
  const last = Math.max(0, Math.ceil(items.length / size) - 1);
  const current = Math.min(index, last);
  return { rows: items.slice(current * size, (current + 1) * size), current, last };
}

export function pagination(page, total, change) {
  if (page.last === 0) return null;
  const previous = button('上一页', () => change(page.current - 1));
  previous.disabled = page.current === 0;
  const next = button('下一页', () => change(page.current + 1));
  next.disabled = page.current === page.last;
  return h('footer', { className: 'panel-footer' }, h('small', {}, `第 ${page.current + 1} / ${page.last + 1} 页，共 ${total} 项`), actions(previous, next));
}
