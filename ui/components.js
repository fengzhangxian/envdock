import { matchesQuery } from './pinyin.js';

const byId = (id) => document.getElementById(id);

let detectedPlatform = '';

export function setPlatform(platform) {
  const norm = String(platform || '').trim().toLowerCase();
  if (!norm) return;
  detectedPlatform = norm === 'macos' ? 'darwin' : norm;
  if (typeof window !== 'undefined') window.__envdockPlatform = detectedPlatform;
  if (typeof document !== 'undefined' && document.documentElement) {
    document.documentElement.dataset.platform = detectedPlatform;
  }
}

export function getPlatform(explicit = '') {
  const norm = String(explicit || '').trim().toLowerCase();
  if (norm) return norm === 'macos' ? 'darwin' : norm;
  if (detectedPlatform) return detectedPlatform;
  if (typeof window !== 'undefined' && window.__envdockPlatform) return String(window.__envdockPlatform);
  if (typeof navigator !== 'undefined') {
    const ua = `${navigator.platform || ''} ${navigator.userAgent || ''}`;
    if (/mac/i.test(ua)) return 'darwin';
  }
  return 'windows';
}

export function isMacPlatform(explicit = '') {
  return getPlatform(explicit) === 'darwin';
}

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

const SVG_NS = 'http://www.w3.org/2000/svg';
const iconPaths = {
  edit: ['M12 20h9', 'M16.5 3.5a2.12 2.12 0 1 1 3 3L7 19l-4 1 1-4Z'],
  trash: ['M3 6h18', 'M8 6V4h8v2', 'M19 6l-1 14H6L5 6', 'M10 11v6', 'M14 11v6'],
  refresh: ['M21 12a9 9 0 1 1-2.64-6.36', 'M21 3v6h-6'],
  eye: ['M2 12s3.5-6 10-6 10 6 10 6-3.5 6-10 6-10-6-10-6Z', 'M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6Z'],
  eyeOff: ['M17.94 17.94A10.94 10.94 0 0 1 12 18c-6.5 0-10-6-10-6a21.8 21.8 0 0 1 5.06-5.94', 'M9.9 4.24A10.9 10.9 0 0 1 12 4c6.5 0 10 6 10 6a21.8 21.8 0 0 1-3.17 4.28', 'M3 3l18 18'],
  open: ['M14 3h7v7', 'M10 14L21 3', 'M21 14v5a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5'],
  play: ['M6 4l14 8-14 8V4Z'],
  stop: ['M6 6h12v12H6Z'],
  copy: ['M9 9h11v11H9Z', 'M5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1'],
  clone: ['M9 9h11v11H9Z', 'M5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1', 'M14.5 12v5', 'M12 14.5h5'],
  link: ['M10 13a5 5 0 0 0 7.07 0l2.83-2.83a5 5 0 0 0-7.07-7.07L11 4.93', 'M14 11a5 5 0 0 0-7.07 0L4.1 13.83a5 5 0 0 0 7.07 7.07L13 19.07'],
  up: ['M6 15l6-6 6 6'],
  down: ['M6 9l6 6 6-6'],
  chevronLeft: ['M15 18l-6-6 6-6'],
  chevronRight: ['M9 18l6-6-6-6'],
  search: ['M11 19a8 8 0 1 0 0-16 8 8 0 0 0 0 16Z', 'M21 21l-4.35-4.35'],
  cloud: ['M17.5 19H9a5 5 0 1 1 .9-9.9A6 6 0 0 1 21 12a4.5 4.5 0 0 1-3.5 7z'],
  db: ['M5 6c0 1.7 3.1 3 7 3s7-1.3 7-3-3.1-3-7-3-7 1.3-7 3z', 'M5 6v12c0 1.7 3.1 3 7 3s7-1.3 7-3V6', 'M5 12c0 1.7 3.1 3 7 3s7-1.3 7-3'],
  activity: ['M22 12h-4l-3 8-6-16-3 8H2'],
  radio: ['M4.9 19.1a10 10 0 0 1 0-14.2', 'M7.8 16.2a6 6 0 0 1 0-8.4', 'M16.2 7.8a6 6 0 0 1 0 8.4', 'M19.1 4.9a10 10 0 0 1 0 14.2', 'M12 12h.01'],
  webhook: ['M18 16.98h-5.99c-1.1 0-1.95.94-2.48 1.9A4 4 0 0 1 2 17c.01-.7.2-1.4.57-2', 'M6 17l3.13-5.78c.53-.97.1-2.18-.5-3.1a4 4 0 1 1 6.89-4.06', 'M12 6l3.13 5.73C15.66 12.7 16.9 13 18 13a4 4 0 0 1 0 8'],
  folder: ['M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z'],
  layers: ['M12 2L2 7l10 5 10-5-10-5z', 'M2 17l10 5 10-5', 'M2 12l10 5 10-5'],
  stream: ['M4 6h10', 'M4 12h16', 'M10 18h10', 'M18 4l2 2-2 2', 'M6 16l-2 2 2 2'],
  compass: ['M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18z', 'M16.2 7.8l-2.1 6.3-6.3 2.1 2.1-6.3 6.3-2.1z'],
  shield: ['M12 3l7 3v6c0 4.5-3 7.8-7 9-4-1.2-7-4.5-7-9V6l7-3z'],
  key: ['M21 2l-2 2m-7.61 7.61a5.5 5.5 0 1 1-7.78 7.78 5.5 5.5 0 0 1 7.78-7.78zm0 0L15.5 7.5m0 0l3 3L22 7l-3-3m-3.5 3.5L19 4'],
  zap: ['M13 2L3 14h7l-1 8 10-12h-7l1-8z'],
  sparkles: ['M12 3l1.8 5.2L19 10l-5.2 1.8L12 17l-1.8-5.2L5 10l5.2-1.8L12 3z', 'M19 3l.8 2.2L22 6l-2.2.8L19 9l-.8-2.2L16 6l2.2-.8L19 3z'],
  terminal: ['M4 17l6-6-6-6', 'M12 19h8'],
  globe: ['M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18z', 'M3.6 9h16.8', 'M3.6 15h16.8', 'M12 3a14 14 0 0 1 0 18', 'M12 3a14 14 0 0 0 0 18'],
  server: ['M3 6a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2v3a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V6z', 'M3 15a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2v3a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-3z', 'M7 7.5h.01', 'M7 16.5h.01'],
  bookmark: ['M19 21l-7-5-7 5V5a2 2 0 0 1 2-2h10a2 2 0 0 1 2 2z'],
  upload: ['M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4', 'M17 8l-5-5-5 5', 'M12 3v12'],
  check: ['M20 6L9 17l-5-5'],
  x: ['M18 6L6 18', 'M6 6l12 12'],
};

const iconSvgTemplateCache = new Map();

export function iconGlyph(icon, size = 15) {
  const wrap = h('span', { className: 'glyph', 'aria-hidden': 'true' });
  const paths = iconPaths[icon];
  if (!paths) return wrap;
  const cacheKey = `${icon}:${size}`;
  let tpl = iconSvgTemplateCache.get(cacheKey);
  if (!tpl) {
    tpl = document.createElementNS(SVG_NS, 'svg');
    tpl.setAttribute('viewBox', '0 0 24 24');
    tpl.setAttribute('width', String(size));
    tpl.setAttribute('height', String(size));
    tpl.setAttribute('fill', 'none');
    tpl.setAttribute('stroke', 'currentColor');
    tpl.setAttribute('stroke-width', '1.8');
    tpl.setAttribute('stroke-linecap', 'round');
    tpl.setAttribute('stroke-linejoin', 'round');
    for (const d of paths) {
      const path = document.createElementNS(SVG_NS, 'path');
      path.setAttribute('d', d);
      tpl.appendChild(path);
    }
    iconSvgTemplateCache.set(cacheKey, tpl);
  }
  wrap.appendChild(tpl.cloneNode(true));
  return wrap;
}

export function entityVisualSpec(typeOrKind = '', envOrName = '') {
  const t = String(typeOrKind || '').toLowerCase();
  const n = String(envOrName || '').toLowerCase();
  const text = `${t} ${n}`;
  if (/mysql|mariadb|postgres|mongo|oracle|sql|db|库/.test(text)) return { icon: 'db', accent: 'cyan' };
  if (/redis|memurai|cache|缓存/.test(text)) return { icon: 'layers', accent: 'purple' };
  if (/mqtt|emqx|broker|网关/.test(text)) return { icon: 'radio', accent: 'emerald' };
  if (/kafka|rabbit|mq|rocket|队列/.test(text)) return { icon: 'stream', accent: 'cyan' };
  if (/apollo|nacos|consul|zookeeper|注册|配置中心/.test(text)) return { icon: 'compass', accent: 'blue' };
  if (/ssh|jump|堡垒|生产|prod|vpn|密钥/.test(text)) return { icon: 'shield', accent: 'purple' };
  if (/监控|monitor|夜莺|grafana|prometheus|kibana|elastic/.test(text)) return { icon: 'activity', accent: 'purple' };
  if (/路径|目录|path|dir|本机|local|file|文件夹/.test(text)) return { icon: 'folder', accent: 'violet' };
  if (/钉钉|ding|webhook|api|开放平台/.test(text)) return { icon: 'webhook', accent: 'blue' };
  if (/云效|aliyun|codeup|git|ci|jenkins|cloud|云/.test(text)) return { icon: 'cloud', accent: 'blue' };
  if (/web|http|nginx|apache|站点/.test(text)) return { icon: 'globe', accent: 'blue' };
  if (/minio|s3|oss|存储/.test(text)) return { icon: 'server', accent: 'cyan' };
  return { icon: 'server', accent: 'violet' };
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

export function panel(title, body, actions, options = {}) {
  const ariaLabel = options.ariaLabel || title || '内容面板';
  const header = (title || actions)
    ? h('header', { className: 'panel-title' }, title ? h('h2', {}, title) : null, actions)
    : null;
  return h('section', { className: 'panel', 'aria-label': ariaLabel }, header, body);
}

export const empty = (title, body, action) => h('div', { className: 'state' },
  h('h2', {}, title), h('p', {}, body), action);
export const actions = (...children) => h('div', { className: 'actions' }, children);
export const sharedFaviconCache = new Map();
let fieldCount = 0;

function labelNode(label, required) {
  if (!required) return label;
  return h('span', { className: 'field-label-text' }, label, h('span', { className: 'field-required', 'aria-hidden': 'true' }, '*'));
}

export function field(name, label, options = {}) {
  const { value, choices, help, full, multiline, sizeHint, mono, compact, ...attrs } = options;
  let input;
  if (choices) {
    input = h('select', { name, ...attrs }, choices.map(([key, text]) => h('option', { value: key }, text)));
  } else {
    const extraCls = [mono && 'mono', compact && 'textarea-compact'].filter(Boolean).join(' ');
    input = h(multiline ? 'textarea' : 'input', { name, ...(extraCls ? { className: extraCls } : {}), ...attrs });
  }
  if (value != null) input.value = value;
  const helpId = help ? `field-help-${++fieldCount}` : null;
  if (helpId) input.setAttribute('aria-describedby', helpId);
  const size = sizeHint || (input.type === 'number' ? 'short' : choices ? 'medium' : '');
  return h('div', { className: ['field', full && 'full', size && `field-${size}`].filter(Boolean).join(' ') },
    h('label', {}, labelNode(label, attrs.required), input), help && h('small', { id: helpId }, help));
}

export function check(name, label, checked = false, value = 'on') {
  return h('label', { className: 'check' }, h('input', { type: 'checkbox', name, checked, value }), label);
}

export function toggleRow(name, title, description, checked = false, value = 'on') {
  const input = h('input', { type: 'checkbox', name, checked, value, className: 'toggle-input' });
  return h('label', { className: 'toggle-row full' },
    h('span', { className: 'toggle-copy' },
      h('strong', {}, title),
      description && h('small', { className: 'muted' }, description),
    ),
    h('span', { className: 'toggle-switch' }, input, h('span', { className: 'toggle-track', 'aria-hidden': 'true' })),
  );
}

export function passwordField(name, label, options = {}) {
  const { value, help, full, required, minLength, maxLength, autocomplete = 'new-password', placeholder } = options;
  const input = h('input', { type: 'password', name, required, minLength, maxLength, autocomplete, placeholder });
  if (value != null) input.value = value;
  const helpId = help ? `field-help-${++fieldCount}` : null;
  if (helpId) input.setAttribute('aria-describedby', helpId);
  const toggle = iconButton('eye', `显示${label}`, () => {
    const show = input.type === 'password';
    input.type = show ? 'text' : 'password';
    setButtonIcon(toggle, show ? 'eyeOff' : 'eye', show ? `隐藏${label}` : `显示${label}`);
  }, 'input-suffix-btn');
  return h('div', { className: ['field', full && 'full'].filter(Boolean).join(' ') },
    h('label', {}, labelNode(label, required), h('div', { className: 'input-with-suffix' }, input, toggle)),
    help && h('small', { id: helpId }, help));
}

export function formSection(titleOrConfig, subtitleOrChild, ...children) {
  let title = '';
  let subtitle = '';
  let icon = '';
  let tone = 'accent';
  let badge = null;
  let body = children;
  if (titleOrConfig && typeof titleOrConfig === 'object' && !(titleOrConfig instanceof Node)) {
    ({ title = '', subtitle = '', icon = '', tone = 'accent', badge = null } = titleOrConfig);
    body = [subtitleOrChild, ...children];
  } else {
    title = titleOrConfig || '';
    subtitle = subtitleOrChild || '';
  }
  const hasHeader = Boolean(title || subtitle || icon || badge);
  const head = hasHeader
    ? (icon
      ? h('header', { className: 'dialog-section-head has-icon' },
        h('span', { className: 'dialog-section-icon', 'data-tone': tone, 'aria-hidden': 'true' }, iconGlyph(icon, 15)),
        h('div', { className: 'dialog-section-copy' },
          title && h('h3', {}, title),
          subtitle && h('p', { className: 'dialog-section-desc' }, subtitle),
        ),
        badge,
      )
      : h('header', { className: 'dialog-section-head' },
        title && h('h3', {}, title),
        subtitle && h('small', { className: 'muted' }, subtitle),
        badge,
      ))
    : null;
  return h('section', { className: 'dialog-section', ...(icon ? { 'data-tone': tone } : {}) },
    head,
    ...body,
  );
}

export function segmentedField(name, label, { value, choices = [], full = true } = {}) {
  const hidden = h('input', { type: 'hidden', name, value: value ?? choices[0]?.[0] ?? '' });
  const btns = [];
  const select = (nextVal) => {
    if (hidden.value === nextVal) return;
    hidden.value = nextVal;
    for (const [val, btn] of btns) btn.setAttribute('aria-pressed', String(val === nextVal));
    wrapper.dispatchEvent(new Event('change', { bubbles: true }));
  };
  const group = h('div', { className: 'segmented-control', role: 'group', 'aria-label': label },
    choices.map(([val, text]) => {
      const btn = h('button', {
        type: 'button',
        className: 'segmented-btn',
        'aria-pressed': String(val === hidden.value),
        onClick: () => select(val),
      }, text);
      btns.push([val, btn]);
      return btn;
    }),
  );
  const wrapper = h('div', { className: ['field', full && 'full'].filter(Boolean).join(' ') },
    h('span', { className: 'field-group-label' }, label),
    hidden,
    group,
  );
  wrapper.getValue = () => hidden.value;
  return wrapper;
}

export function radioCardGroup(name, label, { value, choices = [], full = true, ariaLabel = '', columns = 1 } = {}) {
  const listClasses = ['radio-card-list', columns === 2 && 'radio-card-list-cols-2'].filter(Boolean).join(' ');
  return h('div', { className: ['field', full && 'full'].filter(Boolean).join(' ') },
    label && h('span', { className: 'field-group-label' }, label),
    h('div', { className: listClasses, role: 'radiogroup', 'aria-label': ariaLabel || label || name },
      choices.map(([val, title, desc]) => h('label', { className: 'radio-card' },
        h('input', { type: 'radio', name, value: val, checked: val === value }),
        h('span', { className: 'radio-card-copy' },
          h('strong', {}, title),
          desc && h('small', { className: 'muted' }, desc),
        ),
      )),
    ),
  );
}

let comboCount = 0;
export function comboField(name, label, { value, options = [], presets = [], help, required, full, placeholder, sizeHint = 'medium' } = {}) {
  const id = `combo-${++comboCount}`;
  const input = h('input', { name, required, placeholder, autocomplete: 'off' });
  input.setAttribute('list', id);
  if (value != null) input.value = value;
  const helpId = help ? `field-help-${++fieldCount}` : null;
  if (helpId) input.setAttribute('aria-describedby', helpId);

  const quickList = [...new Set(presets.filter(Boolean))];
  const pillButtons = [];
  const syncPills = () => {
    const cur = input.value.trim().toLowerCase();
    for (const [val, btn] of pillButtons) {
      btn.classList.toggle('is-active', cur === val.toLowerCase());
    }
  };
  let pillsNode = null;
  if (quickList.length) {
    pillsNode = h('div', { className: 'quick-pills', role: 'group', 'aria-label': `${label}快捷选项` },
      quickList.map((val) => {
        const btn = h('button', {
          type: 'button',
          className: 'quick-pill',
          onClick: () => {
            input.value = val;
            syncPills();
            input.dispatchEvent(new Event('input', { bubbles: true }));
          },
        }, val);
        pillButtons.push([val, btn]);
        return btn;
      }),
    );
    input.addEventListener('input', syncPills);
    syncPills();
  }

  return h('div', { className: ['field', full && 'full', sizeHint && `field-${sizeHint}`].filter(Boolean).join(' ') },
    h('label', {}, labelNode(label, required), input),
    h('datalist', { id }, options.map((option) => h('option', { value: option }))),
    pillsNode,
    help && h('small', { id: helpId }, help));
}

export function secretFieldCard(label, value, onCopy) {
  const copyLabel = h('span', {}, '复制');
  const copyIcon = iconGlyph('copy', 13);
  const copyBtn = h('button', {
    type: 'button',
    className: 'secret-copy-btn',
    'aria-label': `复制 ${label}`,
    onClick: async () => {
      const ok = await onCopy();
      if (ok === false) return;
      copyBtn.replaceChildren(iconGlyph('check', 13), h('span', {}, '已复制'));
      copyBtn.classList.add('copied');
      setTimeout(() => {
        if (!copyBtn.isConnected) return;
        copyBtn.replaceChildren(copyIcon, copyLabel);
        copyBtn.classList.remove('copied');
      }, 1400);
    },
  }, copyIcon, copyLabel);
  return h('div', { className: 'secret-card' },
    h('div', { className: 'secret-card-head' },
      h('span', { className: 'secret-card-title' },
        h('span', { className: 'secret-card-icon', 'aria-hidden': 'true' }, iconGlyph('key', 13)),
        h('strong', {}, label),
      ),
      copyBtn,
    ),
    h('code', { className: 'credential-value secret-card-value' }, value),
  );
}

const zhCollator = new Intl.Collator('zh-CN', { numeric: true });

export function search(label, value, onInput) {
  let timer = null;
  const emit = (val) => {
    clearTimeout(timer);
    timer = setTimeout(() => { timer = null; onInput(val); }, 70);
  };
  return h('label', { className: 'search-control' }, iconGlyph('search'),
    h('input', {
      type: 'search',
      'aria-label': label,
      placeholder: label,
      value,
      onInput: (event) => {
        if (event.isComposing) return;
        if (!event.target.value) {
          clearTimeout(timer);
          timer = null;
          onInput('');
          return;
        }
        emit(event.target.value);
      },
      onCompositionend: (event) => emit(event.target.value),
      autocomplete: 'off',
    }));
}

export function filterStatus(onReset) {
  const count = h('small', { className: 'filter-count muted' });
  const resetBtn = button('重置', onReset, 'filter-reset-btn', '重置筛选条件');
  const node = h('div', { className: 'filter-status', hidden: true }, count, resetBtn);
  return {
    node,
    update(matched, total, active) {
      node.hidden = !active;
      if (active) count.textContent = `匹配 ${matched} / ${total}`;
    },
  };
}

// sortBy returns a sorted copy; accessors map a column key to its value.
// Uses Schwartzian transform so accessor evaluation is strictly O(N) instead of O(N log N).
export function sortBy(items, key, direction, accessors) {
  const read = accessors?.[key];
  if (!read || items.length <= 1) return items;
  const factor = direction === 'desc' ? -1 : 1;
  const decorated = new Array(items.length);
  for (let i = 0; i < items.length; i++) {
    const raw = read(items[i]);
    const isNum = typeof raw === 'number';
    decorated[i] = { item: items[i], isNum, val: isNum ? raw : String(raw ?? '') };
  }
  decorated.sort((left, right) => {
    if (left.isNum && right.isNum) return (left.val - right.val) * factor;
    return zhCollator.compare(String(left.val), String(right.val)) * factor;
  });
  const out = new Array(decorated.length);
  for (let i = 0; i < decorated.length; i++) out[i] = decorated[i].item;
  return out;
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
  const node = h('div', { className: 'toolbar card-batch-bar' }, label, actions(...buttons));
  const update = () => {
    const count = selection.keys().length;
    label.textContent = `已选 ${count} 项`;
    node.hidden = count === 0;
    node.classList.toggle('has-selection', count > 0);
    for (const item of buttons) item.disabled = count === 0;
  };
  update();
  return { node, update };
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
  const closeBtn = byId('dialog-close');
  const subtitleEl = byId('dialog-subtitle');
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
    if (event.button !== 0 || (mode === 'move' && event.target.closest('button'))) return;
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
  let dragRaf = 0;
  let pendingDragEvent = null;
  const applyDrag = () => {
    dragRaf = 0;
    const event = pendingDragEvent;
    pendingDragEvent = null;
    if (!drag || !event) return;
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
  };
  const moveDrag = (event) => {
    if (!drag) return;
    pendingDragEvent = event;
    if (!dragRaf) dragRaf = requestAnimationFrame(applyDrag);
    event.preventDefault();
  };
  const endDrag = () => {
    drag = undefined;
    pendingDragEvent = null;
    if (dragRaf) {
      cancelAnimationFrame(dragRaf);
      dragRaf = 0;
    }
  };
  header.addEventListener('pointerdown', (event) => beginDrag(event, 'move'));
  header.addEventListener('dblclick', (event) => { if (!event.target.closest('button')) resetPlacement(); });
  resize.addEventListener('pointerdown', (event) => beginDrag(event, 'resize'));
  window.addEventListener('pointermove', moveDrag);
  window.addEventListener('pointerup', endDrag);
  window.addEventListener('pointercancel', endDrag);
  cancel.addEventListener('click', () => dialog.close());
  closeBtn?.addEventListener('click', () => { if (!busy) dialog.close(); });
  dialog.addEventListener('cancel', (event) => { if (busy) event.preventDefault(); });
  dialog.addEventListener('close', () => {
    resetPlacement();
    body.replaceChildren();
    submit.disabled = false;
    run = undefined;
    if (previous?.isConnected) previous.focus();
    else if (!document.activeElement || document.activeElement === document.body) byId('page-title').focus();
    previous = undefined;
  });
  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    if (busy || !run) return;
    error.hidden = true;
    const values = new FormData(form);
    busy = true;
    submit.disabled = cancel.disabled = true;
    if (closeBtn) closeBtn.disabled = true;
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
      if (closeBtn) closeBtn.disabled = false;
    }
  });
  return ({ title, subtitle = '', fields, label = '保存', onSubmit, danger = false, size = '' }) => {
    if (dialog.open) return;
    previous = document.activeElement;
    dialog.dataset.size = size || (danger ? 'confirm' : 'compact');
    dialog.dataset.tone = danger ? 'danger' : '';
    byId('dialog-title').textContent = title;
    if (subtitleEl) {
      subtitleEl.textContent = subtitle;
      subtitleEl.hidden = !subtitle;
    }
    body.replaceChildren(fields);
    error.hidden = true;
    error.textContent = '';
    submit.textContent = label;
    submit.className = danger ? 'danger-solid' : 'primary';
    submit.disabled = false;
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

export const safeFavicon = (value) => typeof value === 'string' && /^data:image\/(?:png|jpeg|webp|gif|x-icon|vnd\.microsoft\.icon);base64,[a-z\d+/]+={0,2}$/i.test(value) ? value : '';
export const isWebAddress = (value) => /^https?:\/\//i.test(String(value || '').trim());

const TRACKING_QUERY_PARAM_RE = /^(?:utm_.*|vfm|fv|r_area|r_source|bkt|vfrm|spm|spm_id_from|vd_source|fbclid|gclid|igshid|mc_cid|mc_eid|from|ref)$/i;
const siteHostInfoCache = new Map();

export function siteHostInfo(rawURL) {
  const key = String(rawURL || '');
  const cached = siteHostInfoCache.get(key);
  if (cached) return cached;
  let info;
  try {
    const u = new URL(key);
    const host = u.hostname.replace(/^www\./i, '');
    let qs = '';
    if (u.search) {
      const cleanParams = new URLSearchParams();
      for (const [k, v] of u.searchParams.entries()) {
        if (!TRACKING_QUERY_PARAM_RE.test(k)) cleanParams.append(k, v);
      }
      qs = cleanParams.toString();
    }
    const pathPart = u.pathname === '/' ? '' : u.pathname;
    const rest = pathPart + (qs ? `?${qs}` : '') + u.hash;
    info = { host, display: host + rest };
  } catch {
    info = { host: '', display: key };
  }
  if (siteHostInfoCache.size >= 512) siteHostInfoCache.clear();
  siteHostInfoCache.set(key, info);
  return info;
}

export function siteAvatarSpec(name, seed, twoChar = false) {
  const src = String(name || seed || '?').trim();
  const chars = [...src];
  const glyph = twoChar && chars.length >= 2 && /^[a-z0-9]{2}$/i.test(chars[0] + chars[1])
    ? (chars[0] + chars[1]).toUpperCase()
    : (chars[0] || '?').toUpperCase();
  let hash = 0;
  const key = String(seed || src).toLowerCase();
  for (let i = 0; i < key.length; i++) {
    hash = ((hash << 5) - hash + key.charCodeAt(i)) | 0;
  }
  return { glyph, tone: Math.abs(hash) % 6 };
}

export function cardBatchBar({ selection, visibleIds, commands, selectAllLabel = '全选当前页', onToggleAll }) {
  const selectAll = h('input', { type: 'checkbox', 'aria-label': selectAllLabel });
  const label = h('small', { role: 'status', className: 'muted' });
  const buttons = commands.map(([name, run, style]) => button(name, () => run(selection.keys()), style));
  const actionGroup = actions(...buttons);
  const node = h('div', { className: 'toolbar card-batch-bar' },
    h('div', { className: 'favorite-batch-left' },
      h('label', { className: 'favorite-select-all' }, selectAll, selectAllLabel),
      label,
    ),
    actionGroup,
  );
  const update = () => {
    const totalSelected = selection.keys().length;
    const onPage = visibleIds.filter((id) => selection.has(id)).length;
    selectAll.checked = visibleIds.length > 0 && onPage === visibleIds.length;
    selectAll.indeterminate = onPage > 0 && onPage < visibleIds.length;
    label.textContent = totalSelected > 0 ? `已选 ${totalSelected} 项` : '';
    node.classList.toggle('has-selection', totalSelected > 0);
    actionGroup.hidden = totalSelected === 0;
    for (const item of buttons) item.disabled = totalSelected === 0;
  };
  selectAll.addEventListener('change', () => {
    onToggleAll(selectAll.checked);
    update();
  });
  update();
  return { node, update };
}

const faviconMissingKeys = new Set();
const faviconPendingKeys = new Set();

export function clearFaviconNegativeCache() {
  faviconMissingKeys.clear();
  faviconPendingKeys.clear();
}

export function loadTwoPhaseFavicons({ ctx, action, cache, entries, isStale }) {
  const missing = entries.filter((entry) => (
    entry.cacheKey
    && !cache.has(entry.cacheKey)
    && !faviconMissingKeys.has(entry.cacheKey)
    && !faviconPendingKeys.has(entry.cacheKey)
  ));
  if (!missing.length) return;
  for (const entry of missing) faviconPendingKeys.add(entry.cacheKey);
  const byId = new Map(missing.map((entry) => [entry.id, entry]));
  const ids = missing.map((entry) => entry.id);
  const applyMap = (iconsObj) => {
    if (!iconsObj || typeof iconsObj !== 'object') return;
    for (const [id, raw] of Object.entries(iconsObj)) {
      const safe = safeFavicon(raw);
      const entry = byId.get(id);
      if (!safe || !entry) continue;
      if (!cache.has(entry.cacheKey) && cache.size >= 300) {
        const oldest = cache.keys().next().value;
        if (oldest !== undefined) cache.delete(oldest);
      }
      cache.set(entry.cacheKey, safe);
      faviconMissingKeys.delete(entry.cacheKey);
      entry.applyFavicon(safe);
    }
  };
  const releasePending = () => {
    for (const entry of missing) faviconPendingKeys.delete(entry.cacheKey);
  };
  void ctx.call(action, { ids, fetchRemote: false })
    .then((res) => {
      if (isStale() || !ctx.active()) {
        releasePending();
        return;
      }
      applyMap(res?.icons);
      const stillMissingEntries = missing.filter((entry) => !cache.has(entry.cacheKey));
      if (!stillMissingEntries.length) {
        releasePending();
        return;
      }
      return ctx.call(action, { ids: stillMissingEntries.map((entry) => entry.id), fetchRemote: true }).then((remoteRes) => {
        if (!isStale() && ctx.active()) {
          applyMap(remoteRes?.icons);
          for (const entry of stillMissingEntries) {
            if (!cache.has(entry.cacheKey)) {
              if (faviconMissingKeys.size >= 512) faviconMissingKeys.clear();
              faviconMissingKeys.add(entry.cacheKey);
            }
          }
        }
        releasePending();
      });
    })
    .catch(() => {
      releasePending();
    });
}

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
