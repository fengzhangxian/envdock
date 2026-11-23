import { matchesQuery } from './pinyin.js';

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

const icons = {
  edit: '', trash: '', refresh: '', eye: '', eyeOff: '',
  open: '', play: '', stop: '', copy: '',
  link: '',
  chevronLeft: '', chevronRight: '', image: '', search: '',
};

function iconGlyph(icon) {
  return h('span', { className: 'glyph', 'aria-hidden': 'true' }, icons[icon]);
}

export function setButtonIcon(control, icon, label) {
  control.setAttribute('aria-label', label);
  control.title = label;
  control.replaceChildren(iconGlyph(icon));
}

export function iconButton(icon, label, onClick, className = '') {
  const control = button(label, onClick, ['icon-button', className].filter(Boolean).join(' '));
  setButtonIcon(control, icon, label);
  return control;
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
  const { value, choices, help, full, multiline, sizeHint, ...attrs } = options;
  let input;
  if (choices) {
    input = h('select', { name, ...attrs }, choices.map(([key, text]) => h('option', { value: key }, text)));
  } else {
    input = h(multiline ? 'textarea' : 'input', { name, ...attrs });
  }
  if (value != null) input.value = value;
  const helpId = help ? `field-help-${++fieldCount}` : null;
  if (helpId) input.setAttribute('aria-describedby', helpId);
  const size = sizeHint || (input.type === 'number' ? 'short' : choices ? 'medium' : '');
  return h('div', { className: ['field', full && 'full', size && `field-${size}`].filter(Boolean).join(' ') },
    h('label', {}, label, input), help && h('small', { id: helpId }, help));
}

export function check(name, label, checked = false, value = 'on') {
  return h('label', { className: 'check' }, h('input', { type: 'checkbox', name, checked, value }), label);
}

let comboCount = 0;
export function comboField(name, label, { value, options = [], help, required, full, placeholder, sizeHint = 'medium' } = {}) {
  const id = `combo-${++comboCount}`;
  const input = h('input', { name, required, placeholder, autocomplete: 'off' });
  input.setAttribute('list', id);
  if (value != null) input.value = value;
  const helpId = help ? `field-help-${++fieldCount}` : null;
  if (helpId) input.setAttribute('aria-describedby', helpId);
  return h('div', { className: ['field', full && 'full', sizeHint && `field-${sizeHint}`].filter(Boolean).join(' ') },
    h('label', {}, label, input), h('datalist', { id }, options.map((option) => h('option', { value: option }))),
    help && h('small', { id: helpId }, help));
}

export function search(label, value, onInput) {
  return h('label', { className: 'search-control' }, iconGlyph('search'),
    h('input', { type: 'search', 'aria-label': label, placeholder: label, value,
      onInput: (event) => onInput(event.target.value), autocomplete: 'off' }));
}

// sortBy returns a sorted copy; accessors map a column key to its value.
export function sortBy(items, key, direction, accessors) {
  const read = accessors?.[key];
  if (!read) return items;
  const factor = direction === 'desc' ? -1 : 1;
  return [...items].sort((left, right) => {
    const a = read(left);
    const b = read(right);
    if (typeof a === 'number' && typeof b === 'number') return (a - b) * factor;
    return String(a ?? '').localeCompare(String(b ?? ''), 'zh-CN', { numeric: true }) * factor;
  });
}

function columnCell(column, sort) {
  const label = typeof column === 'string' ? column : column.label;
  const key = typeof column === 'string' ? '' : column.key;
  if (!sort || !key) return h('th', { scope: 'col' }, label);
  const active = sort.key === key;
  const arrow = active ? (sort.direction === 'desc' ? '▼' : '▲') : '↕';
  return h('th', { scope: 'col', 'aria-sort': active ? (sort.direction === 'desc' ? 'descending' : 'ascending') : 'none' },
    h('button', { type: 'button', className: 'sort-button', 'aria-label': `按${label}排序`, onClick: () => {
      sort.onChange(key);
      focusByLabel(`按${label}排序`);
    } },
      label, h('span', { className: 'sort-arrow', 'aria-hidden': 'true' }, arrow)));
}

// 排序/翻页会整体重绘表格；焦点落在 body 时，把它放回同名的控件。
function focusByLabel(label, fallback = '') {
  if (document.activeElement && document.activeElement !== document.body) return false;
  for (const name of [label, fallback]) {
    if (!name) continue;
    const target = [...document.querySelectorAll('main button[aria-label]')].find((item) => item.getAttribute('aria-label') === name && !item.disabled);
    if (target) { target.focus(); return true; }
  }
  return false;
}

export function table({ title, columns, rows, selection, buttons, sort }) {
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
      all && h('th', { scope: 'col', className: 'selector' }, all), columns.map((column) => columnCell(column, sort)))),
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
  const header = dialog.querySelector('.dialog-header');
  const resize = dialog.querySelector('.dialog-resize');
  let drag;
  const clamp = (value, min, max) => Math.min(Math.max(value, min), max);
  // 恢复为系统居中布局，并清除手动位置与尺寸。
  const resetPlacement = () => {
    for (const property of ['inset', 'margin', 'left', 'top', 'width', 'height']) dialog.style.removeProperty(property);
  };
  const beginDrag = (event, mode) => {
    if (event.button !== 0) return;
    const rect = dialog.getBoundingClientRect();
    drag = { mode, x: event.clientX, y: event.clientY, rect };
    dialog.style.inset = 'auto';
    dialog.style.margin = '0';
    dialog.style.left = `${rect.left}px`;
    dialog.style.top = `${rect.top}px`;
    dialog.style.width = `${rect.width}px`;
    dialog.style.height = `${rect.height}px`;
    event.preventDefault();
  };
  const moveDrag = (event) => {
    if (!drag) return;
    const dx = event.clientX - drag.x;
    const dy = event.clientY - drag.y;
    if (drag.mode === 'move') {
      dialog.style.left = `${clamp(drag.rect.left + dx, 120 - drag.rect.width, window.innerWidth - 120)}px`;
      dialog.style.top = `${clamp(drag.rect.top + dy, 0, window.innerHeight - 60)}px`;
    } else {
      // 尺寸上限要扣掉对话框当前的 left/top，避免右下角被推出视口。
      const maxWidth = Math.max(320, window.innerWidth - drag.rect.left - 8);
      const maxHeight = Math.max(200, window.innerHeight - drag.rect.top - 8);
      dialog.style.width = `${clamp(drag.rect.width + dx, 320, maxWidth)}px`;
      dialog.style.height = `${clamp(drag.rect.height + dy, 200, maxHeight)}px`;
    }
    event.preventDefault();
  };
  const endDrag = () => { drag = undefined; };
  header.addEventListener('pointerdown', (event) => beginDrag(event, 'move'));
  header.addEventListener('dblclick', resetPlacement);
  resize.addEventListener('pointerdown', (event) => beginDrag(event, 'resize'));
  window.addEventListener('pointermove', moveDrag);
  window.addEventListener('pointerup', endDrag);
  window.addEventListener('pointercancel', endDrag);
  cancel.addEventListener('click', () => dialog.close());
  dialog.addEventListener('cancel', (event) => { if (busy) event.preventDefault(); });
  dialog.addEventListener('close', () => {
    resetPlacement();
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
  return ({ title, fields, label = '保存', onSubmit, danger = false, size = '' }) => {
    if (dialog.open) return;
    previous = document.activeElement;
    dialog.dataset.size = size;
    byId('dialog-title').textContent = title;
    body.replaceChildren(fields);
    error.hidden = true;
    error.textContent = '';
    submit.textContent = label;
    submit.className = danger ? 'danger' : 'primary';
    submit.hidden = !onSubmit;
    cancel.textContent = onSubmit ? '取消' : '关闭';
    run = onSubmit;
    resetPlacement();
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
export const textMatches = (value, fields) => {
  const query = String(value ?? '').trim();
  if (!query) return true;
  return fields.some((field) => matchesQuery(String(field ?? ''), query));
};
export const safeThumbnail = (value) => typeof value === 'string' && /^data:image\/(?:png|jpeg|webp);base64,[a-z\d+/]+={0,2}$/i.test(value) ? value : '';

export function pageSlice(items, index, size = 50) {
  const last = Math.max(0, Math.ceil(items.length / size) - 1);
  const current = Math.min(index, last);
  return { rows: items.slice(current * size, (current + 1) * size), current, last };
}

export function pagination(page, total, change) {
  if (page.last === 0) return null;
  const previous = iconButton('chevronLeft', '上一页', () => { change(page.current - 1); focusByLabel('上一页', '下一页'); });
  previous.disabled = page.current === 0;
  const next = iconButton('chevronRight', '下一页', () => { change(page.current + 1); focusByLabel('下一页', '上一页'); });
  next.disabled = page.current === page.last;
  return h('footer', { className: 'panel-footer' }, h('small', {}, `第 ${page.current + 1} / ${page.last + 1} 页，共 ${total} 项`), actions(previous, next));
}
