import {
  actions, button, cardBatchBar, check, checked, comboField, empty, field, filterStatus, formGrid, formSection, h, mutationId,
  iconButton, iconGlyph, isMacPlatform, loadTwoPhaseFavicons, pageSlice, pagination, panel, passwordField, radioCardGroup, requiredText, safeFavicon, search,
  segmentedField, setPlatform, sharedFaviconCache, siteAvatarSpec, siteHostInfo, sortBy, table, textMatches, textOf, toggleRow, tokens, valueOf,
} from './components.js';
import { renderMarkdownDOM } from './markdown.js';

const ZH_DATETIME_FMT = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'medium' });

function listSort(state, refresh) {
  return { ...state.sort, onChange(key) {
    const direction = state.sort?.key === key && state.sort.direction === 'asc' ? 'desc' : 'asc';
    state.sort = { key, direction };
    refresh();
  } };
}

function editFavorite(ctx, { groups, tags }, item) {
  const fields = h('div', { className: 'dialog-sections' },
    formSection({ title: '网址信息', subtitle: '自动匹配网站图标，支持快捷搜索直达', icon: 'globe', tone: 'blue' }, formGrid(
      field('name', '名称', { required: true, full: true, value: item?.name, placeholder: '例如 云效控制台' }),
      field('url', '网页地址', { type: 'url', required: true, full: true, mono: true, value: item?.url, placeholder: 'https://example.com' }),
    )),
    formSection({ title: '整理与备注', subtitle: '用于卡片分组、筛选和关键词搜索', icon: 'layers', tone: 'violet' }, formGrid(
      comboField('group', '分组', { value: item?.group, options: groups, presets: groups.slice(0, 6), placeholder: '选择或输入分组' }),
      comboField('tags', '标签', { value: item?.tags?.join(', '), options: tags, placeholder: '多个标签用逗号分隔' }),
      field('description', '说明', { full: true, multiline: true, compact: true, value: item?.description, placeholder: '可选备注' }),
    )),
  );
  ctx.prompt({
    title: item ? '编辑收藏' : '新增收藏',
    subtitle: '保存常用站点，支持拼音检索与快捷打开。',
    fields,
    size: 'form',
    onSubmit: async (form) => {
      const url = new URL(requiredText(form, 'url', '网页地址'));
      if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) throw new Error('请输入不含凭据的 HTTP 或 HTTPS 网页地址。');
      const payload = { ...mutationId(item), url: url.href, name: requiredText(form, 'name', '名称'),
        group: textOf(form, 'group'), tags: tokens(valueOf(form, 'tags')), description: valueOf(form, 'description') };
      await ctx.task(() => ctx.call('favorite.save', payload), { reload: true, success: '收藏已保存。' });
    },
  });
}

const FAVORITE_PAGE_SIZE = 48;

function favoriteCard(ctx, item, faviconCache, edit, selection, onSelectionChange) {
  const id = String(item.id);
  const cacheKey = `${id}|${item.url}`;
  const { host, display } = siteHostInfo(item.url);
  const { glyph, tone } = siteAvatarSpec(item.name, host);

  const avatarEl = h('div', { className: `favorite-card-avatar tone-${tone}`, 'aria-hidden': 'true' }, glyph);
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
        avatarEl.replaceChildren(glyph);
      },
    });
    avatarEl.classList.add('has-icon');
    avatarEl.replaceChildren(iconImg);
  };
  if (faviconCache.has(cacheKey)) {
    applyFavicon(faviconCache.get(cacheKey));
  }

  const openFavorite = () => ctx.run(() => ctx.call('favorite.open', { id: item.id }));

  const checkbox = h('input', {
    type: 'checkbox',
    className: 'favorite-card-checkbox',
    checked: selection.has(id),
    'aria-label': `选择 ${item.name}`,
    onClick: (event) => { event.stopPropagation(); },
    onChange: (event) => {
      selection.set(id, event.target.checked);
      card.classList.toggle('is-selected', event.target.checked);
      onSelectionChange();
    },
  });

  const stopAnd = (fn) => (event) => {
    event.stopPropagation();
    return fn(event);
  };

  const openBtn = iconButton('open', `打开 ${item.name}`, stopAnd(openFavorite));
  const editBtn = iconButton('edit', `编辑 ${item.name}`, stopAnd(() => edit(item)));

  const groupLower = String(item.group || '').trim().toLowerCase();
  const allTags = (item.tags || []).filter((tag) => !groupLower || String(tag || '').trim().toLowerCase() !== groupLower);
  const visibleTags = allTags.slice(0, 3);
  const extraTags = allTags.slice(3);

  const card = h('article', {
    className: selection.has(id) ? 'favorite-card bookmark-card is-selected' : 'favorite-card bookmark-card',
    'data-accent': 'blue',
    tabindex: '0',
    role: 'group',
    'aria-label': item.name,
    onClick: (event) => {
      if (event.target.closest('button, input, label, a')) return;
      void openFavorite();
    },
    onKeydown: (event) => {
      if (event.target !== card) return;
      if (event.key === 'Enter' || event.key === ' ') {
        event.preventDefault();
        void openFavorite();
      }
    },
  },
    checkbox,
    h('div', { className: 'favorite-card-body' },
      h('div', { className: 'favorite-card-head' },
        avatarEl,
        h('div', { className: 'favorite-card-titles' },
          h('h3', { className: 'favorite-card-title', title: item.name }, item.name),
          h('div', { className: 'favorite-card-url mono', title: item.url }, display),
        ),
      ),
      item.description && h('p', { className: 'favorite-card-desc', title: item.description }, item.description),
      h('div', { className: 'favorite-card-foot' },
        h('div', { className: 'favorite-card-meta' },
          h('span', { className: 'favorite-card-group' }, item.group || '未分组'),
          ...visibleTags.map((tag) => h('small', { className: 'tag tag-subtle' }, tag)),
          extraTags.length ? h('small', { className: 'favorite-card-group', title: allTags.join('、') }, `+${extraTags.length}`) : null,
        ),
        h('div', { className: 'favorite-card-actions' }, openBtn, editBtn),
      ),
    ),
  );

  return { id, cacheKey, card, checkbox, applyFavicon };
}

function formatFavoriteImportSummary(result) {
  const added = Number(result?.added || 0);
  const updated = Number(result?.updated || 0);
  const skipped = Number(result?.skipped || 0);
  const parts = [];
  if (added > 0) parts.push(`新增 ${added} 条`);
  if (updated > 0) parts.push(`更新 ${updated} 条`);
  if (skipped > 0) parts.push(`跳过 ${skipped} 条`);
  if (!parts.length) return '导入完成（未写入新条目）。';
  return `收藏导入完成：${parts.join('，')}。`;
}

function importBrowserBadgeSpec(browserName = '', kind = '') {
  if (kind === 'file') return { icon: 'folder', tone: 'file' };
  const name = String(browserName || '').trim();
  const low = name.toLowerCase();
  if (low.includes('chrome')) return { glyph: 'C', tone: 'chrome' };
  if (low.includes('edge')) return { glyph: 'E', tone: 'edge' };
  if (low.includes('ego')) return { glyph: 'EL', tone: 'ego' };
  if (low.includes('brave')) return { glyph: 'B', tone: 'brave' };
  if (low.includes('arc')) return { glyph: 'A', tone: 'violet' };
  if (low.includes('vivaldi')) return { glyph: 'V', tone: 'rose' };
  const first = [...name].find((ch) => /[a-z0-9]/i.test(ch));
  return first ? { glyph: first.toUpperCase(), tone: 'default' } : { icon: 'globe', tone: 'default' };
}

function importFavoritesDialog(ctx) {
  let preview = null;
  let activeSourceKey = '';
  let loadingSourceKey = '';
  let loadSeq = 0;
  const selected = new Set();
  const expandedGroups = new Set();
  const sourceButtons = new Map();
  let filterText = '';
  let tagValue = '';
  let conflictMode = 'skip';

  const makeSkeletonRows = () => [
    h('div', { className: 'import-source-skeleton', 'aria-hidden': 'true' }),
    h('div', { className: 'import-source-skeleton', 'aria-hidden': 'true' }),
  ];

  const browserBadge = h('span', { className: 'import-card-badge' }, '扫描中');
  const sourceList = h('div', { className: 'import-source-list' }, ...makeSkeletonRows());
  const infinityBadge = h('span', { className: 'import-card-badge' }, '扫描中');
  const infinitySourceList = h('div', { className: 'import-source-list' }, ...makeSkeletonRows());
  const previewArea = h('div', { className: 'import-preview-area' });

  const blockEnter = (event) => {
    if (event.key === 'Enter') event.preventDefault();
  };

  let summaryTitleEl = null;
  let summaryStatsEl = null;
  let treeEl = null;

  const syncSubmitButton = () => {
    const submitBtn = document.getElementById('dialog-submit');
    if (!submitBtn) return;
    const count = preview?.items?.length ? selected.size : 0;
    submitBtn.textContent = count > 0 ? `导入所选（${count}）` : '导入所选';
    submitBtn.disabled = count === 0;
  };

  const syncSourceStates = () => {
    for (const [key, btn] of sourceButtons.entries()) {
      const isActive = Boolean(activeSourceKey && key === activeSourceKey);
      const isLoading = Boolean(loadingSourceKey && key === loadingSourceKey);
      btn.classList.toggle('is-active', isActive);
      btn.classList.toggle('is-loading', isLoading);
      btn.setAttribute('aria-pressed', String(isActive));
      btn.disabled = Boolean(loadingSourceKey);
    }
  };

  const currentFilteredEntries = () => {
    const items = preview?.items || [];
    return items
      .map((item, idx) => ({ item, idx }))
      .filter(({ item }) => !filterText.trim() || textMatches(filterText, [item.name, item.url, item.group]));
  };

  const updateSummaryCount = () => {
    if (!preview || !summaryStatsEl) {
      syncSubmitButton();
      return;
    }
    const items = preview.items || [];
    const totalNew = items.filter((item) => !item.duplicate).length;
    const chips = [
      h('span', { className: 'sync-stat-chip mono' }, `共 ${items.length} 条`),
      h('span', { className: 'sync-stat-chip is-ready mono' }, `新增 ${totalNew}`),
    ];
    if (preview.duplicateCount > 0) {
      chips.push(h('span', { className: 'sync-stat-chip mono' }, `已存在 ${preview.duplicateCount}`));
    }
    if (preview.skippedInvalid > 0) {
      chips.push(h('span', { className: 'sync-stat-chip mono' }, `跳过非网页 ${preview.skippedInvalid}`));
    }
    chips.push(h('span', { className: 'sync-stat-chip is-accent mono' }, `已选 ${selected.size}`));
    summaryStatsEl.replaceChildren(...chips);
    syncSubmitButton();
  };

  const renderTreeOnly = () => {
    if (!preview || !treeEl) return;
    const prevScroll = treeEl.scrollTop;
    const filtered = currentFilteredEntries();
    const grouped = new Map();
    for (const entry of filtered) {
      const groupName = entry.item.group || '未分组';
      if (!grouped.has(groupName)) grouped.set(groupName, []);
      grouped.get(groupName).push(entry);
    }

    const groupNodes = [...grouped.entries()].map(([groupName, entries]) => {
      const checkedCount = entries.filter(({ idx }) => selected.has(idx)).length;
      const groupCountEl = h('small', { className: 'import-group-count mono' }, `${checkedCount} / ${entries.length}`);
      const rowBoxes = [];
      const syncGroupHeader = () => {
        const count = entries.filter(({ idx }) => selected.has(idx)).length;
        groupCheck.checked = entries.length > 0 && count === entries.length;
        groupCheck.indeterminate = count > 0 && count < entries.length;
        groupCountEl.textContent = `${count} / ${entries.length}`;
        updateSummaryCount();
      };
      const groupCheck = h('input', {
        type: 'checkbox',
        checked: entries.length > 0 && checkedCount === entries.length,
        onChange: (e) => {
          entries.forEach(({ idx }, i) => {
            if (e.target.checked) selected.add(idx);
            else selected.delete(idx);
            if (rowBoxes[i]) rowBoxes[i].checked = e.target.checked;
          });
          syncGroupHeader();
        },
      });
      groupCheck.indeterminate = checkedCount > 0 && checkedCount < entries.length;

      const itemsContainer = h('div', { className: 'import-group-items' });
      let rowsMounted = false;
      const mountRows = () => {
        if (rowsMounted) return;
        rowsMounted = true;
        const rows = entries.map(({ item, idx }) => {
          const box = h('input', {
            type: 'checkbox',
            checked: selected.has(idx),
            onChange: (e) => {
              if (e.target.checked) selected.add(idx);
              else selected.delete(idx);
              syncGroupHeader();
            },
          });
          rowBoxes.push(box);
          return h('label', { className: 'import-item-row' },
            box,
            h('span', { className: 'import-item-main' },
              h('span', { className: 'import-item-name' },
                h('span', { className: 'import-item-title', title: item.name }, item.name),
                item.duplicate && h('small', { className: 'import-dup-tag' }, '已存在'),
              ),
              h('small', { className: 'muted mono import-item-url', title: item.url }, item.url),
            ),
          );
        });
        itemsContainer.replaceChildren(...rows);
      };

      const isOpen = expandedGroups.has(groupName);
      if (isOpen) mountRows();

      const details = h('details', { className: 'import-group', open: isOpen },
        h('summary', { className: 'import-group-head' },
          h('span', { className: 'import-group-chevron', 'aria-hidden': 'true' }, iconGlyph('chevronRight', 13)),
          h('span', { className: 'import-group-check', onClick: (e) => e.stopPropagation() }, groupCheck),
          h('strong', { className: 'import-group-name', title: groupName }, groupName),
          groupCountEl,
        ),
        itemsContainer,
      );
      details.addEventListener('toggle', () => {
        if (details.open) {
          expandedGroups.add(groupName);
          mountRows();
        } else {
          expandedGroups.delete(groupName);
        }
      });
      return details;
    });

    treeEl.replaceChildren(...(groupNodes.length
      ? groupNodes
      : [h('div', { className: 'import-tree-empty muted' }, '当前筛选条件下没有匹配条目。')]));
    treeEl.scrollTop = prevScroll;
    updateSummaryCount();
  };

  const mountEmptyPreview = () => {
    summaryTitleEl = summaryStatsEl = treeEl = null;
    previewArea.replaceChildren(
      h('div', { className: 'import-empty-state' },
        h('span', { className: 'import-empty-icon', 'aria-hidden': 'true' }, iconGlyph('layers', 18)),
        h('div', { className: 'import-empty-copy' },
          h('strong', {}, '选择上方数据源以预览待导入列表'),
          h('p', { className: 'muted' }, '点击任意浏览器配置、Infinity 数据源或本地文件后，可按分组勾选、搜索筛选并设置标签与冲突策略。'),
        ),
      ),
    );
    syncSubmitButton();
  };

  const mountPreviewShell = () => {
    if (!preview) {
      mountEmptyPreview();
      return;
    }

    summaryTitleEl = h('strong', { className: 'import-summary-title' }, preview.sourceLabel);
    summaryStatsEl = h('div', { className: 'import-summary-stats' });
    const summary = h('div', { className: 'import-summary' },
      h('div', { className: 'import-summary-head' },
        h('span', { className: 'import-summary-dot', 'aria-hidden': 'true' }),
        summaryTitleEl,
      ),
      summaryStatsEl,
    );

    const tagInput = h('input', {
      type: 'text',
      value: tagValue,
      placeholder: '留空则不额外加标签，多个用逗号分隔',
      'aria-label': '来源标签',
      onKeydown: blockEnter,
      onInput: (e) => { tagValue = e.target.value; },
    });
    const modeSelect = h('select', {
      'aria-label': '重复网址处理方式',
      onChange: (e) => { conflictMode = e.target.value; },
    },
    h('option', { value: 'skip', selected: conflictMode === 'skip' }, '跳过已存在相同网址（推荐）'),
    h('option', { value: 'overwrite', selected: conflictMode === 'overwrite' }, '覆盖更新已存在网址'));
    modeSelect.value = conflictMode;

    const searchInput = h('input', {
      type: 'search',
      value: filterText,
      placeholder: '筛选待导入条目（支持拼音）',
      'aria-label': '筛选待导入条目',
      onKeydown: blockEnter,
      onInput: (e) => { filterText = e.target.value; renderTreeOnly(); },
    });

    const selectAllNew = button('仅选新增', () => {
      selected.clear();
      (preview.items || []).forEach((item, idx) => { if (!item.duplicate) selected.add(idx); });
      renderTreeOnly();
    }, 'import-quick-btn');
    const selectAll = button('全选当前', () => {
      currentFilteredEntries().forEach(({ idx }) => selected.add(idx));
      renderTreeOnly();
    }, 'import-quick-btn');
    const clearAll = button('清空勾选', () => {
      currentFilteredEntries().forEach(({ idx }) => selected.delete(idx));
      renderTreeOnly();
    }, 'import-quick-btn');

    treeEl = h('div', { className: 'import-tree' });
    previewArea.replaceChildren(
      h('section', { className: 'import-preview-panel' },
        summary,
        h('div', { className: 'import-options-grid' },
          h('div', { className: 'field' }, h('label', {}, '来源标签（便于后续筛选或清理）', tagInput)),
          h('div', { className: 'field' }, h('label', {}, '遇到重复网址时', modeSelect)),
        ),
        h('div', { className: 'import-filter-bar' },
          searchInput,
          h('div', { className: 'import-quick-actions' }, selectAllNew, selectAll, clearAll),
        ),
        treeEl,
      ),
    );
    renderTreeOnly();
  };

  const loadSource = async (payload, sourceKey = '') => {
    const seq = ++loadSeq;
    loadingSourceKey = sourceKey;
    syncSourceStates();
    if (!preview) {
      previewArea.replaceChildren(
        h('div', { className: 'import-empty-state is-loading', role: 'status' },
          h('span', { className: 'import-loading-spinner', 'aria-hidden': 'true' }),
          h('div', { className: 'import-empty-copy' },
            h('strong', {}, '正在读取并解析收藏数据…'),
            h('p', { className: 'muted' }, '解析完成后将按分组展示待导入清单。'),
          ),
        ),
      );
    }
    try {
      const result = await ctx.call('favorite.importParse', payload);
      if (seq !== loadSeq) return;
      loadingSourceKey = '';
      if (result?.cancelled) {
        syncSourceStates();
        if (!preview) mountEmptyPreview();
        return;
      }
      preview = result;
      activeSourceKey = sourceKey;
      tagValue = result.defaultTag || '';
      filterText = '';
      selected.clear();
      expandedGroups.clear();
      const groupSet = new Set();
      (result.items || []).forEach((item, idx) => {
        if (!item.duplicate) selected.add(idx);
        groupSet.add(item.group || '未分组');
      });
      if (groupSet.size <= 6) {
        for (const g of groupSet) expandedGroups.add(g);
      }
      syncSourceStates();
      mountPreviewShell();
    } catch (error) {
      if (seq !== loadSeq) return;
      loadingSourceKey = '';
      activeSourceKey = '';
      preview = null;
      selected.clear();
      expandedGroups.clear();
      summaryTitleEl = summaryStatsEl = treeEl = null;
      syncSourceStates();
      previewArea.replaceChildren(h('p', { className: 'feedback', 'data-state': 'error', role: 'alert' }, error?.message || '解析导入来源失败。'));
      syncSubmitButton();
    }
  };

  const makeSourceRow = ({ sourceKey, primary, secondary, kindTag, badgeSpec, count, onPick }) => {
    const badgeEl = badgeSpec.icon
      ? h('span', { className: 'import-row-badge', 'data-tone': badgeSpec.tone, 'aria-hidden': 'true' }, iconGlyph(badgeSpec.icon, 13))
      : h('span', { className: 'import-row-badge', 'data-tone': badgeSpec.tone, 'aria-hidden': 'true' }, badgeSpec.glyph);
    const row = h('button', {
      type: 'button',
      className: 'import-source-row',
      'data-source-key': sourceKey,
      'aria-pressed': 'false',
      title: secondary ? `${primary} · ${secondary}（${count} 条）` : `${primary}（${count} 条）`,
      onClick: onPick,
    },
      badgeEl,
      h('span', { className: 'import-row-copy' },
        h('span', { className: 'import-row-name' }, primary),
        secondary && h('span', { className: 'import-row-sep', 'aria-hidden': 'true' }, '·'),
        secondary && h('span', { className: 'import-row-sub' }, secondary),
        kindTag && h('span', { className: 'import-row-kind' }, kindTag),
      ),
      h('span', { className: 'import-row-tail' },
        h('span', { className: 'import-row-count mono' }, `${count} 条`),
        h('span', { className: 'import-row-arrow', 'aria-hidden': 'true' }, iconGlyph('chevronRight', 14)),
        h('span', { className: 'import-row-check', 'aria-hidden': 'true' }, iconGlyph('check', 13)),
      ),
    );
    sourceButtons.set(sourceKey, row);
    return row;
  };

  const makeFileTrigger = (sourceKey, label, extHint, payload) => {
    const btn = h('button', {
      type: 'button',
      className: 'import-file-btn',
      'data-source-key': sourceKey,
      'aria-pressed': 'false',
      onClick: () => { void loadSource(payload, sourceKey); },
    },
      h('span', { className: 'import-file-main' },
        h('span', { className: 'import-file-icon', 'aria-hidden': 'true' }, iconGlyph('upload', 14)),
        h('span', { className: 'import-file-label' }, label),
      ),
      h('span', { className: 'import-file-ext mono' }, extHint),
    );
    sourceButtons.set(sourceKey, btn);
    return btn;
  };

  const browserFileBtn = makeFileTrigger('file:browser', '选择本地书签文件', '.html / Bookmarks', { source: 'file' });
  const infinityFileBtn = makeFileTrigger('file:infinity', '手动选择备份文件', '.infinity / .json', { source: 'infinity' });

  const fileActions = h('div', { className: 'import-source-panels' },
    h('section', { className: 'import-source-card', 'data-kind': 'browser' },
      h('header', { className: 'import-card-head' },
        h('span', { className: 'import-card-icon is-browser', 'aria-hidden': 'true' }, iconGlyph('bookmark', 16)),
        h('div', { className: 'import-card-copy' },
          h('h3', {}, '本机浏览器书签'),
          h('p', { className: 'import-card-desc' }, '自动扫描 Chromium 书签配置，点击即刻预览'),
        ),
        browserBadge,
      ),
      sourceList,
      h('div', { className: 'import-card-foot' }, browserFileBtn),
    ),
    h('section', { className: 'import-source-card', 'data-kind': 'infinity' },
      h('header', { className: 'import-card-head' },
        h('span', { className: 'import-card-icon is-infinity', 'aria-hidden': 'true' }, iconGlyph('sparkles', 16)),
        h('div', { className: 'import-card-copy' },
          h('h3', {}, 'Infinity 新标签页'),
          h('p', { className: 'import-card-desc' }, '免手动找文件，直接读取插件与备份数据'),
        ),
        infinityBadge,
      ),
      infinitySourceList,
      h('div', { className: 'import-card-foot' }, infinityFileBtn),
    ),
  );

  mountEmptyPreview();

  void ctx.call('favorite.importSources').then(({ items = [], infinitySources = [] }) => {
    if (!items.length) {
      browserBadge.textContent = '未检测到';
      browserBadge.className = 'import-card-badge is-muted';
      sourceList.replaceChildren(
        h('p', { className: 'import-source-empty muted' }, '未检测到本机 Chromium 浏览器书签，可在下方选择导出的书签文件。'),
      );
    } else {
      browserBadge.textContent = `${items.length} 个配置`;
      browserBadge.className = 'import-card-badge is-found';
      sourceList.replaceChildren(...items.map((src, idx) => {
        const key = `browser:${src.id || src.path || idx}`;
        return makeSourceRow({
          sourceKey: key,
          primary: src.browser,
          secondary: src.profile,
          kindTag: '',
          badgeSpec: importBrowserBadgeSpec(src.browser, 'browser'),
          count: src.count,
          onPick: () => { void loadSource({ source: 'browser', path: src.path }, key); },
        });
      }));
    }

    if (!infinitySources.length) {
      infinityBadge.textContent = '未检测到';
      infinityBadge.className = 'import-card-badge is-muted';
      infinitySourceList.replaceChildren(
        h('p', { className: 'import-source-empty muted' }, '未检测到 Infinity 插件或备份文件，可在下方手动选择导出文件。'),
      );
    } else {
      infinityBadge.textContent = `${infinitySources.length} 个数据源`;
      infinityBadge.className = 'import-card-badge is-accent';
      infinitySourceList.replaceChildren(...infinitySources.map((src, idx) => {
        const key = `infinity:${src.id || src.path || idx}`;
        const isExt = src.kind === 'extension';
        const primary = isExt ? (src.browser || src.label) : src.label;
        const secondary = isExt ? (src.profile || '') : '';
        return makeSourceRow({
          sourceKey: key,
          primary,
          secondary,
          kindTag: isExt ? '插件' : '备份',
          badgeSpec: importBrowserBadgeSpec(src.browser || src.label, isExt ? 'extension' : 'file'),
          count: src.count,
          onPick: () => {
            const payload = isExt
              ? { source: 'infinity_ext', path: src.path, key: src.key }
              : { source: 'infinity_file', path: src.path };
            void loadSource(payload, key);
          },
        });
      }));
    }
    syncSourceStates();
  }).catch(() => {
    browserBadge.textContent = '扫描失败';
    browserBadge.className = 'import-card-badge is-muted';
    sourceList.replaceChildren(
      h('p', { className: 'import-source-empty muted' }, '扫描本机浏览器书签失败，可在下方手动选择书签文件。'),
    );
    infinityBadge.textContent = '扫描失败';
    infinityBadge.className = 'import-card-badge is-muted';
    infinitySourceList.replaceChildren(
      h('p', { className: 'import-source-empty muted' }, '自动识别 Infinity 失败，可在下方手动选择 .infinity 备份文件。'),
    );
  });

  ctx.prompt({
    title: '导入网页收藏',
    subtitle: '自动识别 Chrome / Edge / Ego Lite / Brave 等浏览器书签与 Infinity 新标签页。',
    label: '导入所选',
    size: 'import',
    fields: h('div', { className: 'import-dialog-root' }, fileActions, previewArea),
    onSubmit: async () => {
      if (!preview || !preview.items?.length) throw new Error('请先选择并加载要导入的书签或 Infinity 备份。');
      const chosen = preview.items.filter((_, idx) => selected.has(idx));
      if (!chosen.length) throw new Error('请至少勾选一条要导入的收藏。');
      await ctx.task(
        () => ctx.call('favorite.importCommit', { items: chosen, mode: conflictMode, defaultTag: tagValue }),
        { reload: true, success: formatFavoriteImportSummary },
      );
    },
  });
  syncSubmitButton();
}

function formatSyncTime(value) {
  if (!value) return '尚未同步';
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? String(value) : ZH_DATETIME_FMT.format(date);
}

function formatFavoriteSyncToast(status) {
  const parts = [];
  if (status.lastAdded > 0) parts.push(`新增 ${status.lastAdded} 条`);
  if (status.lastUpdated > 0) parts.push(`更新 ${status.lastUpdated} 条`);
  if (status.lastSkipped > 0) parts.push(`跳过 ${status.lastSkipped} 条`);
  if (!parts.length) return '同步完成：暂无新增网址。';
  return `单向同步完成：${parts.join('，')}。`;
}

function formatSyncTriggerLabel(trigger) {
  return { watch: '实时变更触发', interval: '定时触发', startup: '启动检查', manual: '手动触发' }[trigger] || '';
}

async function favoriteSyncDialog(ctx) {
  let status;
  try {
    status = await ctx.call('favorite.syncStatus');
  } catch (error) {
    ctx.notify(error?.message || '读取同步状态失败。', true);
    return;
  }

  const enabledRow = toggleRow(
    'favoriteSyncEnabled',
    '启用自动单向同步',
    '只读增量同步所选浏览器的新增网址并去重；手动删除的条目会记入忽略列表，不会反复复活。',
    status.enabled,
  );

  const initialMode = status.mode === 'interval' ? 'interval' : 'watch';
  const modeField = radioCardGroup('favoriteSyncMode', '', {
    ariaLabel: '同步方式',
    columns: 2,
    value: initialMode,
    choices: [
      ['watch', '实时监听变更（推荐）', '新增书签或 Infinity 变更后约 1–2 秒自动同步'],
      ['interval', '定时轮询', '按固定时间间隔定期扫描同步'],
    ],
  });

  const available = Array.isArray(status.availableBrowsers) ? status.availableBrowsers : [];
  const selectedSet = new Set((Array.isArray(status.browsers) && status.browsers.length ? status.browsers : ['chrome']).map((b) => String(b).toLowerCase()));
  // If none of the currently selected IDs exist on this machine, pre-select detected browsers so first-time setup is effortless.
  if (available.length && !available.some((b) => selectedSet.has(String(b.id).toLowerCase()))) {
    selectedSet.clear();
    available.forEach((b) => selectedSet.add(String(b.id).toLowerCase()));
  }
  const browserRows = available.map((b) => {
    const id = String(b.id).toLowerCase();
    const badgeSpec = importBrowserBadgeSpec(b.name, 'browser');
    const badgeEl = badgeSpec.icon
      ? h('span', { className: 'import-row-badge', 'data-tone': badgeSpec.tone, 'aria-hidden': 'true' }, iconGlyph(badgeSpec.icon, 13))
      : h('span', { className: 'import-row-badge', 'data-tone': badgeSpec.tone, 'aria-hidden': 'true' }, badgeSpec.glyph);
    const pills = [];
    if (b.hasBookmarks) {
      pills.push(h('span', { className: 'sync-browser-pill mono' }, `书签 ${b.bookmarkCount}`));
    }
    if (b.hasInfinity) {
      const infLabel = b.infinityCount > 0 ? `Infinity ${b.infinityCount}` : 'Infinity';
      pills.push(h('span', { className: 'sync-browser-pill is-accent mono' }, infLabel));
    }
    if (!pills.length) {
      pills.push(h('span', { className: 'sync-browser-pill mono' }, `${b.profileCount} 个配置`));
    }
    return h('label', { className: 'sync-browser-card' },
      h('span', { className: 'sync-browser-head' },
        badgeEl,
        h('span', { className: 'sync-browser-name' }, b.name),
        b.profileCount > 1 && h('span', { className: 'sync-browser-profiles mono' }, `${b.profileCount} 配置`),
        h('input', { type: 'checkbox', name: 'favoriteSyncBrowser', value: id, checked: selectedSet.has(id) }),
      ),
      h('span', { className: 'sync-browser-pills' }, ...pills),
    );
  });
  const browserGrid = browserRows.length
    ? h('div', { className: 'sync-browser-grid' }, ...browserRows)
    : h('p', { className: 'import-source-empty muted' }, '未在本机检测到已安装的 Chromium 浏览器配置。');

  const syncTypeCard = (name, title, desc, isChecked, iconName, tone) => h('label', { className: 'sync-type-card' },
    h('span', { className: 'sync-type-icon', 'data-tone': tone, 'aria-hidden': 'true' }, iconGlyph(iconName, 14)),
    h('span', { className: 'sync-type-copy' },
      h('strong', {}, title),
      h('small', { className: 'muted' }, desc),
    ),
    h('input', { type: 'checkbox', name, checked: Boolean(isChecked) }),
  );
  const syncTypeBlock = h('div', { className: 'sync-type-block' },
    h('div', { className: 'sync-type-head' },
      h('span', { className: 'sync-type-label' }, '同步内容'),
      h('small', { className: 'muted' }, '至少勾选一项'),
    ),
    h('div', { className: 'sync-type-grid' },
      syncTypeCard('favoriteSyncChromeBookmarks', '浏览器书签', '同步书签栏与文件夹层级分组', status.chromeBookmarks, 'bookmark', 'blue'),
      syncTypeCard('favoriteSyncChromeInfinity', 'Infinity 新标签页', '优先保留图标自定义名称，网页原标题写入备注', status.chromeInfinity, 'sparkles', 'violet'),
    ),
  );

  const intervals = [
    ['5', '每 5 分钟'],
    ['15', '每 15 分钟'],
    ['30', '每 30 分钟（推荐）'],
    ['60', '每 1 小时'],
    ['180', '每 3 小时'],
    ['360', '每 6 小时'],
  ];
  const currentInterval = String(status.intervalMinutes || 30);
  if (!intervals.some(([val]) => val === currentInterval)) {
    intervals.push([currentInterval, `每 ${currentInterval} 分钟`]);
  }
  const intervalField = field('favoriteSyncIntervalMinutes', '定时轮询间隔', {
    choices: intervals,
    value: currentInterval,
    full: true,
  });
  intervalField.hidden = initialMode !== 'interval';
  modeField.addEventListener('change', (ev) => {
    if (ev.target?.name === 'favoriteSyncMode') {
      intervalField.hidden = ev.target.value !== 'interval';
    }
  });

  const collectBrowsers = (form) => [...form.querySelectorAll('input[name="favoriteSyncBrowser"]:checked')]
    .map((el) => el.value)
    .filter(Boolean);

  const syncNowLabel = h('span', {}, '立即同步一次');
  const syncNowBtn = h('button', {
    type: 'button',
    className: 'sync-action-btn',
    onClick: async () => {
      syncNowBtn.disabled = true;
      syncNowLabel.textContent = '正在同步…';
      try {
        const form = syncNowBtn.closest('form');
        const data = new FormData(form);
        const browsers = collectBrowsers(form);
        const patch = {
          favoriteSyncBrowsers: browsers,
          favoriteSyncMode: valueOf(data, 'favoriteSyncMode') || 'watch',
          favoriteSyncChromeBookmarks: checked(data, 'favoriteSyncChromeBookmarks'),
          favoriteSyncChromeInfinity: checked(data, 'favoriteSyncChromeInfinity'),
        };
        if (!patch.favoriteSyncBrowsers.length) {
          throw new Error('请至少选择一个浏览器。');
        }
        if (!patch.favoriteSyncChromeBookmarks && !patch.favoriteSyncChromeInfinity) {
          throw new Error('请至少勾选一种同步内容（书签或 Infinity）。');
        }
        await ctx.call('settings.save', { patch });
        const fresh = await ctx.call('favorite.syncNow');
        status = fresh;
        renderStatus(fresh);
        ctx.notify(formatFavoriteSyncToast(fresh));
        if (fresh.lastAdded > 0 || fresh.lastUpdated > 0) {
          if (ctx.active()) void ctx.reload();
          else document.dispatchEvent(new Event('envdock:reload'));
        }
      } catch (error) {
        renderStatus({ ...status, lastError: error?.message || '同步未完成。' });
      } finally {
        syncNowBtn.disabled = false;
        syncNowLabel.textContent = '立即同步一次';
      }
    },
  }, iconGlyph('refresh', 13), syncNowLabel);

  const dedupBtn = button('清理重复收藏', async () => {
    dedupBtn.disabled = true;
    const prevText = dedupBtn.textContent;
    dedupBtn.textContent = '正在清理…';
    try {
      const fresh = await ctx.call('favorite.syncDeduplicate');
      status = fresh;
      renderStatus(fresh);
      const removed = Number(fresh.lastDeduplicated) || 0;
      ctx.notify(removed > 0 ? `已合并并清理 ${removed} 条重复收藏。` : '当前没有重复收藏。');
      if (removed > 0) {
        if (ctx.active()) void ctx.reload();
        else document.dispatchEvent(new Event('envdock:reload'));
      }
    } catch (error) {
      ctx.notify(error?.message || '清理重复收藏失败。', true);
    } finally {
      dedupBtn.textContent = prevText;
      dedupBtn.disabled = !status.duplicateCount;
    }
  });

  const resetIgnoredBtn = button('重置已删除忽略记录', async () => {
    resetIgnoredBtn.disabled = true;
    try {
      status = await ctx.call('favorite.syncResetIgnored');
      renderStatus(status);
      ctx.notify('已清空忽略记录，下次同步会重新补回之前删除的网址。');
    } catch (error) {
      ctx.notify(error?.message || '重置失败。', true);
    } finally {
      resetIgnoredBtn.disabled = !status.ignoredCount;
    }
  }, 'subtle-action-btn');

  const statusBody = h('div', { className: 'sync-status-body' });
  const statusActions = h('div', { className: 'sync-status-actions' }, syncNowBtn, dedupBtn, resetIgnoredBtn);
  const statusBox = h('section', { className: 'sync-status-card' }, statusBody, statusActions);

  const renderStatus = (st) => {
    const triggerText = formatSyncTriggerLabel(st.lastTrigger);
    const timeLine = st.lastSyncAt
      ? `上次同步：${formatSyncTime(st.lastSyncAt)}${triggerText ? ` · ${triggerText}` : ''}`
      : '尚未执行过自动同步。';
    let badgeText = '未开启';
    let badgeClass = 'import-card-badge';
    if (st.enabled) {
      badgeClass = 'audit-badge audit-badge-ok';
      if (st.mode === 'interval') {
        badgeText = `定时同步 · 每 ${st.intervalMinutes} 分钟`;
      } else if (st.watching) {
        badgeText = `实时监听中 · ${st.watchedDirs} 个目录`;
      } else {
        badgeText = '实时监听已开启';
      }
    }
    statusBox.classList.toggle('is-active', Boolean(st.enabled));
    const statChips = [];
    if (st.lastSyncAt) {
      statChips.push(h('span', { className: 'sync-stat-chip mono' }, `扫描 ${st.lastTotal}`));
      statChips.push(h('span', { className: st.lastAdded > 0 ? 'sync-stat-chip is-ready mono' : 'sync-stat-chip mono' }, `新增 ${st.lastAdded}`));
      if (st.lastUpdated > 0) {
        statChips.push(h('span', { className: 'sync-stat-chip is-accent mono' }, `更新 ${st.lastUpdated}`));
      }
      statChips.push(h('span', { className: 'sync-stat-chip mono' }, `跳过 ${st.lastSkipped}`));
    }
    if (st.ignoredCount > 0) {
      statChips.push(h('span', { className: 'sync-stat-chip mono' }, `忽略 ${st.ignoredCount}`));
    }
    if (st.duplicateCount > 0) {
      statChips.push(h('span', { className: 'sync-stat-chip is-warn mono' }, `重复 ${st.duplicateCount}`));
    }
    dedupBtn.hidden = !(st.duplicateCount > 0);
    dedupBtn.disabled = !(st.duplicateCount > 0);
    if (st.duplicateCount > 0) {
      dedupBtn.textContent = `清理重复收藏 (${st.duplicateCount})`;
    }
    resetIgnoredBtn.disabled = !(st.ignoredCount > 0);

    statusBody.replaceChildren(...[
      h('header', { className: 'dialog-section-head has-icon' },
        h('span', { className: 'dialog-section-icon', 'data-tone': st.enabled ? 'ready' : 'accent', 'aria-hidden': 'true' }, iconGlyph('activity', 15)),
        h('div', { className: 'dialog-section-copy' },
          h('h3', {}, '同步状态'),
          h('p', { className: 'dialog-section-desc mono' }, timeLine),
        ),
        h('span', { className: badgeClass }, badgeText),
      ),
      statChips.length > 0 && h('div', { className: 'sync-stat-row' }, ...statChips),
      st.lastError && h('p', { className: 'feedback', 'data-state': 'error', role: 'alert' }, `上次同步异常：${st.lastError}`),
    ].filter(Boolean));
  };
  renderStatus(status);

  ctx.prompt({
    title: '自动单向同步',
    subtitle: '支持 Chrome、Edge、Ego Lite、Brave 等 Chromium 浏览器，自动监听变更并增量去重入库。',
    label: '保存设置',
    size: 'wide',
    fields: h('div', { className: 'dialog-sections' },
      enabledRow,
      formSection({ title: '同步来源', subtitle: '支持多选，自动发现本机已安装浏览器', icon: 'globe', tone: 'blue' },
        browserGrid,
        syncTypeBlock,
      ),
      formSection({ title: '同步方式', subtitle: '仅单向读取浏览器数据，不改写原始书签', icon: 'zap', tone: 'violet' },
        modeField,
        intervalField,
      ),
      statusBox,
    ),
    onSubmit: async (data) => {
      const form = enabledRow.closest('form');
      const browsers = form ? collectBrowsers(form) : [];
      const mode = valueOf(data, 'favoriteSyncMode') || 'watch';
      const patch = {
        favoriteSyncEnabled: checked(data, 'favoriteSyncEnabled'),
        favoriteSyncMode: mode,
        favoriteSyncBrowsers: browsers,
        favoriteSyncChromeBookmarks: checked(data, 'favoriteSyncChromeBookmarks'),
        favoriteSyncChromeInfinity: checked(data, 'favoriteSyncChromeInfinity'),
        favoriteSyncIntervalMinutes: Number(valueOf(data, 'favoriteSyncIntervalMinutes')) || 30,
      };
      if (patch.favoriteSyncEnabled) {
        if (!patch.favoriteSyncBrowsers.length) {
          throw new Error('开启自动同步时，请至少选择一个浏览器。');
        }
        if (!patch.favoriteSyncChromeBookmarks && !patch.favoriteSyncChromeInfinity) {
          throw new Error('开启自动同步时，请至少勾选一种同步内容（书签或 Infinity）。');
        }
      }
      await ctx.task(() => ctx.call('settings.save', { patch }), {
        reload: true,
        success: patch.favoriteSyncEnabled
          ? (patch.favoriteSyncMode === 'interval'
            ? `已开启定时单向同步（每 ${patch.favoriteSyncIntervalMinutes} 分钟增量同步）。`
            : '已开启实时变更自动同步。')
          : '已保存同步设置（自动同步已关闭）。',
      });
    },
  });
}

async function favoriteView(ctx) {
  const [items, syncStatus] = await Promise.all([
    ctx.list('favorite.list'),
    ctx.call('favorite.syncStatus').catch(() => ({ enabled: false })),
  ]);
  const faviconCache = sharedFaviconCache;
  let renderSeq = 0;
  const unique = (values) => [...new Set(values.filter(Boolean))].sort((left, right) => left.localeCompare(right, 'zh-CN'));
  const groups = unique(items.map((item) => item.group));
  const tags = unique(items.flatMap((item) => item.tags || []));
  const edit = (item) => editFavorite(ctx, { groups, tags }, item);
  const add = () => edit();
  const selection = ctx.select('favorites', items);
  const content = h('div', { className: 'list-stack' });
  const remove = (ids) => ctx.remove({ title: '删除收藏', description: `删除所选 ${ids.length} 条收藏。`,
    action: 'favorite.delete', payload: { ids }, after: selection.clear });
  const clearFilters = () => {
    Object.assign(ctx.state, { query: '', group: '', tag: '', favoriteSort: '', favoritePage: 0 });
    selection.clear();
    for (const control of favRibbon.querySelectorAll('input, select')) control.value = '';
    update(0);
    searchControl.querySelector('input').focus();
  };
  const accessors = {
    name: (item) => item.name,
    group: (item) => item.group || '未分组',
  };
  const sortChoices = [
    ['', '默认顺序'],
    ['name:asc', '名称 A→Z'],
    ['name:desc', '名称 Z→A'],
    ['group:asc', '按分组'],
  ];
  const update = (index = ctx.state.favoritePage || 0) => {
    const { query = '', group, tag, favoriteSort = '' } = ctx.state;
    const activeFilter = Boolean(query.trim() || group || tag || favoriteSort);
    const filtered = items.filter((item) => (!group || item.group === group) && (!tag || item.tags?.includes(tag)) &&
      textMatches(query, [item.name, item.url, item.group, item.description, ...(item.tags || [])]));
    favFilterStatus.update(filtered.length, items.length, activeFilter);
    selection.retain(filtered);
    const [sortKey, sortDir] = favoriteSort ? favoriteSort.split(':') : ['', ''];
    const sorted = sortKey ? sortBy(filtered, sortKey, sortDir || 'asc', accessors) : filtered;
    const page = pageSlice(sorted, index, FAVORITE_PAGE_SIZE);
    ctx.state.favoritePage = page.current;

    let bar = null;
    let bodyNode;
    if (page.rows.length) {
      const visibleIds = page.rows.map((item) => String(item.id));
      let cardEntries = [];
      bar = cardBatchBar({
        selection,
        visibleIds,
        commands: [['删除', remove, 'danger']],
        selectAllLabel: '全选当前页',
        onToggleAll: (checkedState) => {
          for (const entry of cardEntries) {
            selection.set(entry.id, checkedState);
            entry.checkbox.checked = checkedState;
            entry.card.classList.toggle('is-selected', checkedState);
          }
        },
      });
      cardEntries = page.rows.map((item) => favoriteCard(ctx, item, faviconCache, edit, selection, () => bar.update()));
      bar.update();

      const seq = ++renderSeq;
      loadTwoPhaseFavicons({
        ctx,
        action: 'favorite.favicons',
        cache: faviconCache,
        entries: cardEntries,
        isStale: () => seq !== renderSeq,
      });

      bodyNode = h('div', { className: 'favorite-grid-scroll', tabindex: '0', role: 'region', 'aria-label': '网页收藏卡片列表' },
        h('div', { className: 'favorite-grid' }, cardEntries.map((entry) => entry.card)),
      );
    } else {
      bodyNode = items.length
        ? empty('没有匹配的项目', '清除搜索词或筛选条件以查看全部收藏。', button('清除筛选', clearFilters))
        : empty('没有收藏', '添加常用网页，按分组或标签整理，自动匹配网站图标。', button('新增收藏', add, 'primary'));
    }
    content.replaceChildren(...[bar?.node, bodyNode, page.last && pagination(page, sorted.length, update)].filter(Boolean));
  };
  const filter = (key, label, options) => {
    if (ctx.state[key] && !options.includes(ctx.state[key])) ctx.state[key] = '';
    const select = h('select', { onChange: (event) => { ctx.state[key] = event.target.value; ctx.state.favoritePage = 0; selection.clear(); update(0); } },
      h('option', { value: '' }, '全部'), options.map((name) => h('option', { value: name }, name)));
    select.value = ctx.state[key] || '';
    return h('label', {}, label, select);
  };
  const sortSelect = h('select', {
    onChange: (event) => { ctx.state.favoriteSort = event.target.value; ctx.state.favoritePage = 0; update(0); },
  }, sortChoices.map(([val, label]) => h('option', { value: val }, label)));
  sortSelect.value = ctx.state.favoriteSort || '';
  const searchControl = search('搜索', ctx.state.query || '', (value) => { ctx.state.query = value; ctx.state.favoritePage = 0; selection.clear(); update(0); });
  const favFilterStatus = filterStatus(clearFilters);
  const favRibbon = h('div', { className: 'stage-control-ribbon' },
    searchControl,
    actions(filter('group', '分组', groups), filter('tag', '标签', tags), h('label', {}, '排序', sortSelect), favFilterStatus.node),
  );
  update(ctx.state.favoritePage || 0);
  const clear = () => ctx.prompt({
    title: '清空图标缓存',
    subtitle: '仅清理本地缓存文件，不影响已保存的网页收藏。',
    label: '清空缓存',
    danger: true,
    size: 'confirm',
    fields: h('p', {}, '清空已缓存的网站 Favicon 图标，下次浏览收藏或配置时会自动重新拉取。'),
    onSubmit: () => ctx.task(async () => {
      await ctx.call('favorite.clearCache');
      faviconCache.clear();
    }, { reload: true, success: '图标缓存已清空。' }),
  });
  const syncLabel = syncStatus?.enabled
    ? (syncStatus.mode === 'interval' ? `自动同步（${syncStatus.intervalMinutes}m）` : '自动同步（实时）')
    : '自动同步';
  const syncBtn = h('button', {
    type: 'button',
    className: syncStatus?.enabled ? 'is-sync-active' : '',
    onClick: () => { void favoriteSyncDialog(ctx); },
  }, syncStatus?.enabled && h('span', { className: 'btn-live-dot', 'aria-hidden': 'true' }), syncLabel);
  return {
    actions: [
      button('清空图标缓存', clear, 'subtle-action-btn'),
      syncBtn,
      button('导入', () => importFavoritesDialog(ctx)),
      button('新增收藏', add, 'primary'),
    ],
    sections: [favRibbon, panel('', h('div', { className: 'list-stack' }, content), null, { ariaLabel: '网页收藏' })],
  };
}

function renderJSONHighlighted(raw) {
  const frag = document.createDocumentFragment();
  const str = String(raw || '');
  const tokenRE = /("(?:\\.|[^"\\])*")(\s*:)?|\b(true|false|null)\b|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?|[{}\[\],:]/g;
  let lastIdx = 0;
  let match;
  while ((match = tokenRE.exec(str)) !== null) {
    if (match.index > lastIdx) {
      frag.append(document.createTextNode(str.slice(lastIdx, match.index)));
    }
    const [full, quoted, colon, boolNull] = match;
    if (quoted) {
      if (colon) {
        frag.append(h('span', { className: 'json-key' }, quoted));
        frag.append(h('span', { className: 'json-punct' }, colon));
      } else {
        frag.append(h('span', { className: 'json-str' }, quoted));
      }
    } else if (boolNull) {
      frag.append(h('span', { className: 'json-bool' }, full));
    } else if (/^[{}\[\],:]$/.test(full)) {
      frag.append(h('span', { className: 'json-punct' }, full));
    } else {
      frag.append(h('span', { className: 'json-num' }, full));
    }
    lastIdx = match.index + full.length;
  }
  if (lastIdx < str.length) {
    frag.append(document.createTextNode(str.slice(lastIdx)));
  }
  return frag;
}

function buildMcpTopologyCard(items, ctx) {
  const svgNS = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(svgNS, 'svg');
  svg.setAttribute('class', 'mcp-topo-svg');

  const navigate = (page) => window.dispatchEvent(new CustomEvent('envdock:navigate', { detail: { page } }));
  const firstId = items[0]?.id;

  const wrap = h('div', { className: 'mcp-topo-stage' },
    h('div', { className: 'mcp-topo-wrap' },
      svg,
      h('div', { className: 'mcp-topo-col-title', style: 'grid-column:1;grid-row:1' }, '本地数据源'),
      h('div', { className: 'mcp-topo-col-title', style: 'grid-column:2;grid-row:1' }, '安全通信桥'),
      h('div', { className: 'mcp-topo-col-title', style: 'grid-column:3;grid-row:1' }, '受信任 AI 客户端'),
      h('div', { className: 'mcp-topo-col', style: 'grid-column:1;grid-row:2' },
        h('button', { type: 'button', className: 'mcp-node', 'data-node': 'n-cfg', 'data-accent': 'blue', onClick: () => navigate('config') },
          h('span', { className: 'favorite-card-avatar is-vector', 'aria-hidden': 'true' }, iconGlyph('shield', 15)),
          h('div', { className: 'mcp-node-copy' }, h('strong', {}, '环境配置与加密凭据'), h('span', {}, 'DPAPI 保护 · 独立 AI 隔离')),
        ),
        h('button', { type: 'button', className: 'mcp-node', 'data-node': 'n-mw', 'data-accent': 'cyan', onClick: () => navigate('middleware') },
          h('span', { className: 'favorite-card-avatar is-vector', 'aria-hidden': 'true' }, iconGlyph('db', 15)),
          h('div', { className: 'mcp-node-copy' }, h('strong', {}, '本地中间件与环境变量'), h('span', {}, '按需探活与受控读写')),
        ),
      ),
      h('div', { className: 'mcp-topo-col', style: 'grid-column:2;grid-row:2' },
        h('div', { className: 'mcp-node is-hub is-no-left-bar', 'data-node': 'n-hub', 'data-accent': 'purple' },
          h('span', { className: 'favorite-card-avatar is-vector', 'aria-hidden': 'true' }, iconGlyph('sparkles', 15)),
          h('div', { className: 'mcp-node-copy' }, h('strong', {}, 'EnvDock MCP 命名管道'), h('span', {}, '仅限本机进程 · 全程审计记录')),
        ),
      ),
      h('div', { className: 'mcp-topo-col', style: 'grid-column:3;grid-row:2' },
        h('button', {
          type: 'button',
          className: 'mcp-node is-no-left-bar',
          'data-node': 'n-ai',
          'data-accent': 'emerald',
          onClick: () => firstId && ctx.run(() => ctx.call('mcp.copy', { id: firstId }), { success: 'MCP 配置已复制到剪贴板。' }),
        },
          h('span', { className: 'favorite-card-avatar is-vector', 'aria-hidden': 'true' }, iconGlyph('terminal', 15)),
          h('div', { className: 'mcp-node-copy' }, h('strong', {}, 'Claude · Codex · Antigravity'), h('span', {}, '点击一键复制 Stdio 接入配置')),
          h('span', { className: 'mcp-node-tail', 'aria-hidden': 'true' }, iconGlyph('copy', 14)),
        ),
      ),
    ),
    h('div', { className: 'mcp-topo-foot' },
      h('div', { className: 'mcp-topo-legend' },
        h('span', { className: 'mcp-leg-item' }, h('span', { className: 'mcp-leg-line', style: 'background:#60a5fa' }), '配置与凭据'),
        h('span', { className: 'mcp-leg-item' }, h('span', { className: 'mcp-leg-line', style: 'background:#c084fc' }), '中间件与变量'),
        h('span', { className: 'mcp-leg-item' }, h('span', { className: 'mcp-leg-line', style: 'background:#34d399' }), 'Stdio 通道'),
      ),
      h('span', { className: 'mono' }, '本地命名管道 · 零网络端口暴露'),
    ),
  );

  const drawEdges = () => {
    const inner = wrap.querySelector('.mcp-topo-wrap');
    if (!inner || !inner.isConnected) return;
    const wr = inner.getBoundingClientRect();
    if (!wr.width || !wr.height) return;
    svg.setAttribute('viewBox', `0 0 ${wr.width} ${wr.height}`);
    svg.replaceChildren();
    const pt = (key, side, yBias = 0.5) => {
      const el = inner.querySelector(`[data-node="${key}"]`);
      if (!el) return null;
      const r = el.getBoundingClientRect();
      return { x: (side === 'right' ? r.right : r.left) - wr.left, y: (r.top + r.height * yBias) - wr.top };
    };
    const links = [
      { from: 'n-cfg', to: 'n-hub', color: '#60a5fa', fy: 0.5, ty: 0.36 },
      { from: 'n-mw', to: 'n-hub', color: '#c084fc', fy: 0.5, ty: 0.64 },
      { from: 'n-hub', to: 'n-ai', color: '#34d399', fy: 0.5, ty: 0.5 },
    ];
    for (const lk of links) {
      const p1 = pt(lk.from, 'right', lk.fy);
      const p2 = pt(lk.to, 'left', lk.ty);
      if (!p1 || !p2) continue;
      const dx = Math.max(24, (p2.x - p1.x) * 0.5);
      const d = `M ${p1.x} ${p1.y} C ${p1.x + dx} ${p1.y}, ${p2.x - dx} ${p2.y}, ${p2.x} ${p2.y}`;
      const glow = document.createElementNS(svgNS, 'path');
      glow.setAttribute('d', d); glow.setAttribute('fill', 'none');
      glow.setAttribute('stroke', lk.color); glow.setAttribute('stroke-width', '5'); glow.setAttribute('stroke-opacity', '0.2');
      svg.append(glow);
      const line = document.createElementNS(svgNS, 'path');
      line.setAttribute('d', d); line.setAttribute('fill', 'none');
      line.setAttribute('stroke', lk.color); line.setAttribute('stroke-width', '2');
      svg.append(line);
      for (const p of [p1, p2]) {
        const dot = document.createElementNS(svgNS, 'circle');
        dot.setAttribute('cx', String(p.x)); dot.setAttribute('cy', String(p.y));
        dot.setAttribute('r', '3.5'); dot.setAttribute('fill', lk.color);
        dot.setAttribute('stroke', '#14111f'); dot.setAttribute('stroke-width', '1.5');
        svg.append(dot);
      }
    }
  };
  requestAnimationFrame(() => requestAnimationFrame(drawEdges));
  let ro = null;
  if (typeof ResizeObserver === 'function') {
    ro = new ResizeObserver(drawEdges);
    ro.observe(wrap);
  }
  wrap._cleanup = () => ro?.disconnect();
  return wrap;
}

async function mcpView(ctx) {
  const items = await ctx.list('mcp.list');
  const cards = items.map((item) => h('article', { className: 'feature-card', 'data-accent': 'purple' },
    h('div', { className: 'feature-card-head' },
      h('div', { className: 'feature-card-title-group' },
        h('div', { className: 'feature-card-title-row' },
          h('h3', {}, item.name),
          h('span', { className: 'audit-badge audit-badge-ok' }, '本地服务就绪'),
        ),
        h('p', { className: 'muted' }, '通过本地命名管道与工作台安全通信，退出托盘后连接自动关闭。'),
      ),
      h('div', { className: 'actions' },
        button('复制 MCP 配置', () => ctx.run(() => ctx.call('mcp.copy', { id: item.id }), { success: 'MCP 配置已复制到剪贴板。' }), 'primary'),
      ),
    ),
    item.snippet && h('pre', { className: 'mcp-snippet' }, renderJSONHighlighted(item.snippet)),
    h('small', { className: 'muted' }, '粘贴到 Claude Code、Codex、Antigravity、Cursor 等受信任的本机 AI 客户端配置文件中即可使用。'),
  ));
  const topoCard = buildMcpTopologyCard(items, ctx);
  return {
    sections: [
      topoCard,
      cards.length
        ? h('div', { className: 'mcp-card-grid is-standalone' }, cards)
        : panel('', empty('没有可用的 MCP 配置', '本地应用提供配置后，可复制到受信任的本机客户端。'), null, { ariaLabel: '客户端接入' }),
    ],
    restoreAppearance: () => topoCard._cleanup?.(),
  };
}

const AUDIT_LIMIT = 50;

const AUDIT_ACTIONS = {
  config_list: { label: '查询环境配置列表', category: 'config', categoryLabel: '配置' },
  config_get: { label: '读取环境配置详情', category: 'config', categoryLabel: '配置' },
  config_save: { label: '保存环境配置', category: 'config', categoryLabel: '配置' },
  config_delete: { label: '删除环境配置', category: 'config', categoryLabel: '配置' },
  config_batch: { label: '批量修改配置环境', category: 'config', categoryLabel: '配置' },
  middleware_list: { label: '查询中间件列表', category: 'middleware', categoryLabel: '中间件' },
  middleware_detect: { label: '扫描本机中间件', category: 'middleware', categoryLabel: '中间件' },
  middleware_control: { label: '控制中间件启停', category: 'middleware', categoryLabel: '中间件' },
  middleware_delete: { label: '移除中间件登记', category: 'middleware', categoryLabel: '中间件' },
  scene_list: { label: '查询场景列表', category: 'scene', categoryLabel: '场景' },
  scene_run: { label: '执行场景启停', category: 'scene', categoryLabel: '场景' },
  env_list: { label: '查询环境变量', category: 'env', categoryLabel: '环境变量' },
  env_save: { label: '保存环境变量', category: 'env', categoryLabel: '环境变量' },
  env_delete: { label: '删除环境变量', category: 'env', categoryLabel: '环境变量' },
};

function auditActionMeta(action) {
  return AUDIT_ACTIONS[action] || { label: action || '未知操作', category: 'other', categoryLabel: '其他' };
}

function auditDurationText(msRaw) {
  const ms = Number(msRaw);
  if (!Number.isFinite(ms) || ms < 0) return '';
  return ms >= 1000 ? `${(ms / 1000).toFixed(2)} s` : `${ms} ms`;
}

function auditTargetText(item) {
  if (item.targetName) return item.targetName;
  const d = item.details && typeof item.details === 'object' ? item.details : null;
  if (d?.name) return d.name;
  if (d?.summary && d.summary !== '环境配置条目') return d.summary;
  if (item.target) return `已删除条目 (${String(item.target).slice(0, 8)}…)`;
  if (d?.environment) return `环境：${d.environment}`;
  if (d?.scope === 'system') return '系统环境变量';
  if (d?.scope === 'user') return '当前用户环境变量';
  if (item.action?.endsWith('_list') || item.action === 'middleware_detect') return '全部';
  return '—';
}

function auditResultMeta(result) {
  if (result === 'OK' || result === '成功') return { label: '成功', state: 'ok' };
  if (result === '部分失败') return { label: '部分失败', state: 'warn' };
  return { label: result || '失败', state: 'err' };
}

function auditCallerMeta(item) {
  const d = item.details && typeof item.details === 'object' ? item.details : null;
  const proc = d?.callerProcess || '';
  const pid = d?.callerPid || '';
  const chain = d?.callerChain || '';
  const client = d?.callerClient || '';
  if (!proc && !client && !pid) {
    return { primary: '—', secondary: '', tooltip: '历史记录（升级前未采集调用进程）', searchText: '', empty: true };
  }
  const primary = proc || client || `PID ${pid}`;
  let secondary = '';
  if (chain) {
    secondary = chain;
  } else if (client && proc) {
    const procBase = proc.replace(/\.exe$/i, '').toLowerCase();
    if (!client.toLowerCase().startsWith(procBase)) secondary = client;
  }
  const tipParts = [];
  if (proc) tipParts.push(pid ? `进程：${proc} (PID ${pid})` : `进程：${proc}`);
  else if (pid) tipParts.push(`PID：${pid}`);
  if (chain) tipParts.push(`调用链：${chain}`);
  if (client) tipParts.push(`MCP 客户端：${client}`);
  return {
    primary,
    secondary,
    tooltip: tipParts.join(' · '),
    searchText: [proc, pid, chain, client].filter(Boolean).join(' '),
    empty: false,
  };
}

function formatDetailSegments(details) {
  if (!details) return [];
  if (typeof details === 'string') return [details];
  const parts = [];
  if (details.reason) parts.push(`原因：${details.reason}`);
  if (details.operation) parts.push(details.operation === 'start' ? '动作：启动' : details.operation === 'stop' ? '动作：停止' : `动作：${details.operation}`);
  if (details.scope) parts.push(details.scope === 'system' ? '范围：系统变量' : details.scope === 'user' ? '范围：用户变量' : `范围：${details.scope}`);
  if (details.environment) parts.push(`环境：${details.environment}`);
  if (details.type) parts.push(`类型：${details.type}`);
  if (details.query) parts.push(`关键词：${details.query}`);
  if (details.idsCount) parts.push(`涉及 ${details.idsCount} 项`);
  if (details.namesCount) parts.push(`涉及 ${details.namesCount} 个变量`);
  if (details.fieldsCount) parts.push(`含 ${details.fieldsCount} 个自定义字段`);
  if (details.resultCount) parts.push(`返回 ${details.resultCount} 条`);
  if (Number(details.failedCount) > 0) parts.push(`失败 ${details.failedCount} 项`);
  if (details.password) parts.push('密码已脱敏');
  if (details.value) parts.push('变量值已脱敏');
  if (details.summary && details.summary !== '环境配置条目') parts.push(details.summary);
  const dur = auditDurationText(details.durationMs);
  if (dur) parts.push(`耗时 ${dur}`);
  const known = new Set([
    'reason', 'operation', 'scope', 'environment', 'type', 'query', 'name',
    'idsCount', 'namesCount', 'fieldsCount', 'resultCount', 'failedCount',
    'password', 'value', 'summary', 'durationMs',
    'callerProcess', 'callerPid', 'callerChain', 'callerClient',
  ]);
  for (const [k, v] of Object.entries(details)) {
    if (!known.has(k) && v != null && v !== '') parts.push(`${k}：${v}`);
  }
  return parts;
}

function formatDetails(details) {
  return formatDetailSegments(details).join(' · ');
}

const auditTimeFull = (value) => {
  if (!value) return '未知';
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? String(value) : ZH_DATETIME_FMT.format(date);
};

const auditTimeRelative = (value) => {
  const full = auditTimeFull(value);
  const ts = Date.parse(value);
  if (!Number.isFinite(ts)) return { label: full, full };
  const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000));
  if (diffSec < 60) return { label: '刚刚', full };
  if (diffSec < 3600) return { label: `${Math.floor(diffSec / 60)} 分钟前`, full };
  if (diffSec < 86400) return { label: `${Math.floor(diffSec / 3600)} 小时前`, full };
  return { label: full, full };
};

async function auditView(ctx) {
  const offset = ctx.state.auditOffset || 0;
  const category = ctx.state.auditCategory || '';
  const resultFilter = ctx.state.auditResult || '';
  const hideReadOnly = Boolean(ctx.state.auditHideReadOnly);
  const { items, hasMore, total = items?.length || 0 } = await ctx.call('audit.list', {
    limit: AUDIT_LIMIT,
    offset,
    category,
    result: resultFilter,
    hideReadOnly,
  });
  if (!Array.isArray(items)) throw new Error('本地接口未返回有效审计记录。');
  // 记录被保留策略清理或筛选变窄后，较深的页码会变成空页；直接回到第一页。
  if (offset > 0 && !items.length) {
    ctx.state.auditOffset = 0;
    return auditView(ctx);
  }
  if (!ctx.state.sort) ctx.state.sort = { key: 'time', direction: 'desc' };
  const content = h('div', { className: 'list-stack audit-table' });
  const columns = [{ label: '时间', key: 'time' }, { label: '调用方', key: 'caller' }, { label: '操作', key: 'action' },
    { label: '涉及对象', key: 'target' }, { label: '结果', key: 'result' }, { label: '详情', key: 'details' }];
  const accessors = {
    time: (item) => Date.parse(item.time) || 0,
    caller: (item) => auditCallerMeta(item).primary,
    action: (item) => auditActionMeta(item).label,
    target: (item) => auditTargetText(item),
    result: (item) => auditResultMeta(item).label,
    details: (item) => formatDetails(item.details),
  };
  const go = (next) => { ctx.state.auditOffset = next; void ctx.reload(); };
  const update = () => {
    const query = ctx.state.query || '';
    const filtered = items.filter((item) => {
      const meta = auditActionMeta(item.action);
      const resMeta = auditResultMeta(item.result);
      const callerMeta = auditCallerMeta(item);
      return textMatches(query, [meta.label, meta.categoryLabel, item.action, callerMeta.searchText, auditTargetText(item), item.target, resMeta.label, item.result, formatDetails(item.details)]);
    });
    const sort = listSort(ctx.state, () => update());
    const sorted = sortBy(filtered, sort.key, sort.direction, accessors);
    content.replaceChildren(sorted.length ? table({ title: '操作记录', columns, sort,
      rows: sorted.map((item) => {
        const meta = auditActionMeta(item.action);
        const resMeta = auditResultMeta(item.result);
        const callerMeta = auditCallerMeta(item);
        const targetLabel = auditTargetText(item);
        const timeInfo = auditTimeRelative(item.time);
        const timeCell = h('span', { title: timeInfo.full }, timeInfo.label);
        const callerCell = callerMeta.empty
          ? h('span', { className: 'muted', title: callerMeta.tooltip }, '—')
          : h('div', { className: 'audit-caller-cell', title: callerMeta.tooltip },
              h('div', { className: 'audit-caller-proc' }, h('span', { className: 'audit-caller-name' }, callerMeta.primary)),
              callerMeta.secondary && h('span', { className: 'audit-caller-sub' }, callerMeta.secondary.replace(/\s*→\s*/g, ' › ')),
            );
        const actionCell = h('div', { className: 'audit-action-cell', title: item.action },
          h('small', { className: 'tag', 'data-cat': meta.category || 'other' }, meta.categoryLabel),
          h('span', { className: 'audit-action-label' }, meta.label),
        );
        const targetCell = h('span', { className: targetLabel === '—' || targetLabel === '全部' ? 'muted' : 'audit-target-text', title: item.target || targetLabel }, targetLabel);
        const resultCell = h('span', { className: `audit-badge audit-badge-${resMeta.state}` }, resMeta.label);
        const detailSegs = formatDetailSegments(item.details);
        const detailCell = detailSegs.length
          ? h('div', { className: 'audit-detail-list', title: detailSegs.join(' · ') },
              detailSegs.map((seg) => h('span', { className: 'audit-detail-seg' }, seg)))
          : h('span', { className: 'audit-detail-text' }, '—');
        return { key: item.id, label: meta.label, cells: [timeCell, callerCell, actionCell, targetCell, resultCell, detailCell] };
      }),
    }) : empty(query.trim() || category || resultFilter || hideReadOnly ? '没有匹配的记录' : '没有审计记录',
      query.trim() || category || resultFilter || hideReadOnly ? '尝试放宽搜索词或筛选条件。' : 'AI 客户端通过 MCP 调用 EnvDock 时，操作记录会自动显示在这里。'));
  };
  const catSelect = h('select', { 'aria-label': '操作分类', onChange: (e) => { ctx.state.auditCategory = e.target.value; ctx.state.auditOffset = 0; void ctx.reload(); } },
    [['', '全部分类'], ['config', '环境配置'], ['middleware', '中间件'], ['scene', '场景'], ['env', '环境变量']].map(([v, l]) => h('option', { value: v }, l)));
  catSelect.value = category;
  const resSelect = h('select', { 'aria-label': '执行结果', onChange: (e) => { ctx.state.auditResult = e.target.value; ctx.state.auditOffset = 0; void ctx.reload(); } },
    [['', '全部结果'], ['ok', '仅成功'], ['err', '仅失败/部分失败']].map(([v, l]) => h('option', { value: v }, l)));
  resSelect.value = resultFilter;
  const hideReadOnlyBtn = h('button', {
    type: 'button',
    className: `audit-toggle-pill${hideReadOnly ? ' is-active' : ''}`,
    'aria-pressed': String(hideReadOnly),
    onClick: () => { ctx.state.auditHideReadOnly = !hideReadOnly; ctx.state.auditOffset = 0; void ctx.reload(); },
  }, h('span', { className: 'ef-dot', 'aria-hidden': 'true' }), '隐藏只读查询');
  update();
  const totalPages = Math.max(1, Math.ceil(total / AUDIT_LIMIT));
  const currentPage = Math.floor(offset / AUDIT_LIMIT) + 1;
  const previous = button('上一页', () => go(Math.max(0, offset - AUDIT_LIMIT)));
  previous.disabled = offset === 0;
  const next = button('下一页', () => go(offset + AUDIT_LIMIT));
  next.disabled = !hasMore;
  const clear = button('清空日志', () => ctx.prompt({
    title: '清空审计日志',
    subtitle: '此操作不可撤销，请先按需导出留存。',
    label: '清空日志',
    danger: true,
    size: 'confirm',
    fields: h('p', {}, '将永久删除全部审计记录，不只是当前页或当前筛选结果。'),
    onSubmit: () => ctx.task(async () => {
      await ctx.call('audit.clear');
      ctx.state.auditOffset = 0;
    }, { reload: true, success: '审计日志已清空。' }),
  }), 'danger danger-soft-btn');
  clear.disabled = total === 0 && offset === 0 && !category && !resultFilter && !hideReadOnly;
  const exportAll = button('导出全部日志', () => ctx.run(() => ctx.call('audit.export'), { success: '审计日志已导出。' }));
  exportAll.title = '导出全部保留的日志，不受当前页或筛选条件限制。';
  const auditSearch = search('搜索调用进程、操作、对象或详情', ctx.state.query || '', (value) => { ctx.state.query = value; update(); });
  auditSearch.classList.add('search-wide');
  const auditRibbon = h('div', { className: 'stage-control-ribbon' },
    auditSearch,
    actions(
      hideReadOnlyBtn,
      h('label', {}, '分类', catSelect),
      h('label', {}, '结果', resSelect),
    ),
  );
  const auditFooter = h('footer', { className: 'panel-footer' },
    h('small', { className: 'mono' }, totalPages > 1 ? `第 ${currentPage} / ${totalPages} 页 · 共 ${total} 条记录` : `共 ${total} 条记录`),
    totalPages > 1 ? actions(previous, next) : null,
  );
  return { actions: [exportAll, clear],
    sections: [auditRibbon, panel('', h('div', { className: 'list-stack' }, content, auditFooter), null, { ariaLabel: 'MCP 调用记录' })] };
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

function formatWebDAVTime(iso) {
  if (!iso) return '尚未同步';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return ZH_DATETIME_FMT.format(d);
}

function formatWebDAVReportSummary(report) {
  if (!report) return '';
  const parts = [];
  if (report.uploaded > 0) parts.push(`上传 ${report.uploaded}`);
  if (report.downloaded > 0) parts.push(`下载 ${report.downloaded}`);
  if (report.deleted > 0) parts.push(`删除 ${report.deleted}`);
  if (report.conflicts > 0) parts.push(`冲突合并 ${report.conflicts}`);
  const modeLabel = report.mode === 'push' ? '强制上传完成' : report.mode === 'pull' ? '强制拉取完成' : '同步完成';
  const detail = parts.length ? parts.join(' · ') : '两端已一致';
  return report.notice ? `${modeLabel}（${detail}）。${report.notice}` : `${modeLabel}（${detail}）。`;
}

function buildWebDAVPanel(ctx, initialStatus, counts) {
  let status = initialStatus || {
    config: {
      enabled: false,
      url: '',
      username: '',
      remotePath: '/EnvDock',
      hasPassword: false,
      hasEncryptionPassword: false,
      scopes: { config: true, favorite: true, settings: true, middleware: false, scene: false },
      configFilter: { mode: 'exclude', environments: ['本机'] },
      autoSyncOnStartup: true,
      autoSyncOnChange: true,
      autoSyncIntervalMins: 15,
    },
    availableEnvs: [],
    running: false,
  };
  const cfg = status.config || {};
  const scopes = {
    config: cfg.scopes?.config !== false,
    favorite: cfg.scopes?.favorite !== false,
    settings: cfg.scopes?.settings !== false,
    middleware: Boolean(cfg.scopes?.middleware),
    scene: Boolean(cfg.scopes?.scene),
  };
  let filterMode = cfg.configFilter?.mode === 'include' ? 'include' : 'exclude';
  const selectedEnvs = new Set(
    Array.isArray(cfg.configFilter?.environments) ? cfg.configFilter.environments.map((s) => String(s).trim()).filter(Boolean) : ['本机'],
  );
  const envCatalog = new Set(['本机', ...(Array.isArray(status.availableEnvs) ? status.availableEnvs : []), ...selectedEnvs]);
  let dirty = false;
  let busy = Boolean(status.running);
  let menuOpen = false;

  const markDirty = () => {
    dirty = true;
    syncBarState();
  };

  const statusBadge = h('span', { className: 'status stopped' });
  const statusMeta = h('span', { className: 'muted webdav-status-meta' });
  const errorBanner = h('div', { className: 'webdav-banner is-error', role: 'alert', hidden: true });
  const noticeBanner = h('div', { className: 'webdav-banner is-notice', hidden: true });
  const dirtyHint = h('span', { className: 'muted webdav-save-hint' });

  const form = h('form', { className: 'webdav-form', autocomplete: 'off' });

  const enabledToggle = toggleRow('enabled', '启用 WebDAV 同步', '开启后支持手动及自动跨设备加密同步', Boolean(cfg.enabled));
  const urlField = field('url', '服务器地址', {
    type: 'url',
    mono: true,
    full: true,
    value: cfg.url || '',
    placeholder: 'https://dav.jianguoyun.com/dav/',
  });
  const remotePathField = field('remotePath', '远端目录', {
    mono: true,
    value: cfg.remotePath || '/EnvDock',
    placeholder: '/EnvDock',
  });
  const userField = field('username', '账号', {
    value: cfg.username || '',
    placeholder: 'WebDAV 用户名或邮箱',
  });
  const passField = passwordField('password', '密码 / 应用密码', {
    autocomplete: 'new-password',
    placeholder: cfg.hasPassword ? '已保存，留空保持不变' : '输入 WebDAV 密码或应用专用密码',
  });
  const encPassField = passwordField('encryptionPassword', '同步加密密码', {
    minLength: 8,
    maxLength: 4096,
    autocomplete: 'new-password',
    placeholder: cfg.hasEncryptionPassword ? '已保存，留空保持不变' : '至少 8 位，用于端到端加密',
  });

  // Scope selection cards
  const scopeDefs = [
    { key: 'config', title: '环境配置', meta: `${counts.configs} 条 · 含加密凭据`, icon: 'folder' },
    { key: 'favorite', title: '网页收藏', meta: `${counts.favorites} 条`, icon: 'globe' },
    { key: 'settings', title: '通用设置', meta: '外观与快捷键，不含本机路径与自启', icon: 'sparkles' },
    { key: 'middleware', title: '中间件', meta: `${counts.middlewares} 条 · 绑定本机路径`, icon: 'server' },
    { key: 'scene', title: '组合场景', meta: `${counts.scenes} 条 · 依赖中间件`, icon: 'layers' },
  ];
  const scopeInputs = {};
  const scopeCards = scopeDefs.map((def) => {
    const input = h('input', {
      type: 'checkbox',
      name: `scope_${def.key}`,
      checked: scopes[def.key],
      className: 'webdav-scope-checkbox',
    });
    scopeInputs[def.key] = input;
    const card = h('label', { className: `webdav-scope-card${scopes[def.key] ? ' is-selected' : ''}` },
      h('span', { className: 'webdav-scope-top' },
        h('span', { className: 'webdav-scope-icon', 'aria-hidden': 'true' }, iconGlyph(def.icon, 15)),
        h('strong', {}, def.title),
        input,
      ),
      h('small', { className: 'muted' }, def.meta),
    );
    input.addEventListener('change', () => {
      scopes[def.key] = input.checked;
      card.classList.toggle('is-selected', input.checked);
      if (def.key === 'scene' && input.checked && !scopes.middleware) {
        scopes.middleware = true;
        scopeInputs.middleware.checked = true;
        scopeInputs.middleware.closest('.webdav-scope-card')?.classList.add('is-selected');
      }
      if (def.key === 'config') {
        envFilterBox.hidden = !input.checked;
      }
      markDirty();
    });
    return card;
  });

  // Environment filter controls for config scope
  const filterModeSeg = segmentedField('configFilterMode', '环境配置筛选', {
    value: filterMode,
    choices: [
      ['exclude', '排除所选环境'],
      ['include', '仅同步所选环境'],
    ],
  });
  const envChipHost = h('div', { className: 'webdav-env-chips', role: 'group', 'aria-label': '环境列表' });
  const customEnvInput = h('input', {
    type: 'text',
    className: 'webdav-env-input',
    placeholder: '添加环境名…',
    maxLength: 100,
    'aria-label': '添加环境名称',
  });
  const addCustomEnv = () => {
    const val = customEnvInput.value.trim();
    if (!val) return;
    const existing = [...envCatalog].find((item) => item.toLowerCase() === val.toLowerCase());
    const canonical = existing || val;
    envCatalog.add(canonical);
    selectedEnvs.add(canonical);
    customEnvInput.value = '';
    renderEnvChips();
    markDirty();
  };
  customEnvInput.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      addCustomEnv();
    }
  });
  const addEnvBtn = button('添加', addCustomEnv, 'ghost webdav-env-add-btn');

  const renderEnvChips = () => {
    const list = [...envCatalog].sort((a, b) => (a === '本机' ? -1 : b === '本机' ? 1 : a.localeCompare(b, 'zh-CN')));
    envChipHost.replaceChildren(...list.map((env) => {
      const active = selectedEnvs.has(env);
      const chip = h('button', {
        type: 'button',
        className: `webdav-env-chip${active ? ' is-active' : ''}`,
        'aria-pressed': String(active),
        onClick: () => {
          if (selectedEnvs.has(env)) selectedEnvs.delete(env);
          else selectedEnvs.add(env);
          renderEnvChips();
          markDirty();
        },
      }, env);
      return chip;
    }));
  };
  renderEnvChips();

  filterModeSeg.addEventListener('change', () => {
    filterMode = filterModeSeg.getValue();
    markDirty();
  });

  const envFilterBox = h('div', { className: 'webdav-env-filter', hidden: !scopes.config },
    filterModeSeg,
    h('div', { className: 'webdav-env-row' },
      envChipHost,
      h('div', { className: 'webdav-env-add' }, customEnvInput, addEnvBtn),
    ),
  );

  // Auto sync controls
  const autoStartupCheck = check('autoSyncOnStartup', '启动时自动同步', cfg.autoSyncOnStartup !== false);
  const autoChangeCheck = check('autoSyncOnChange', '数据修改后自动推送', cfg.autoSyncOnChange !== false);
  const intervalChoices = [
    ['0', '关闭定时'],
    ['5', '每 5 分钟'],
    ['15', '每 15 分钟'],
    ['30', '每 30 分钟'],
    ['60', '每 1 小时'],
    ['360', '每 6 小时'],
  ];
  const currentInterval = String(cfg.autoSyncIntervalMins ?? 15);
  if (!intervalChoices.some(([v]) => v === currentInterval)) {
    intervalChoices.push([currentInterval, `每 ${currentInterval} 分钟`]);
  }
  const intervalSelect = h('select', { name: 'autoSyncIntervalMins', className: 'webdav-interval-select', 'aria-label': '定时同步间隔' },
    intervalChoices.map(([val, label]) => h('option', { value: val }, label)),
  );
  intervalSelect.value = currentInterval;

  form.addEventListener('input', (e) => {
    if (e.target === customEnvInput) return;
    markDirty();
  });
  form.addEventListener('change', (e) => {
    if (e.target === customEnvInput) return;
    markDirty();
  });

  const collectSavePayload = () => {
    const data = new FormData(form);
    const payload = {
      enabled: checked(data, 'enabled'),
      url: textOf(data, 'url'),
      username: textOf(data, 'username'),
      remotePath: textOf(data, 'remotePath') || '/EnvDock',
      scopes: { ...scopes },
      configFilter: {
        mode: filterMode,
        environments: [...selectedEnvs],
      },
      autoSyncOnStartup: checked(data, 'autoSyncOnStartup'),
      autoSyncOnChange: checked(data, 'autoSyncOnChange'),
      autoSyncIntervalMins: Number(valueOf(data, 'autoSyncIntervalMins')) || 0,
    };
    const passVal = valueOf(data, 'password');
    if (passVal) payload.password = passVal;
    const encVal = valueOf(data, 'encryptionPassword');
    if (encVal) payload.encryptionPassword = encVal;
    return payload;
  };

  const applyStatus = (next) => {
    if (!next) return;
    status = next;
    const c = status.config || {};
    busy = Boolean(status.running);
    if (c.hasPassword) {
      const inp = form.elements.namedItem('password');
      if (inp) {
        inp.value = '';
        inp.placeholder = '已保存，留空保持不变';
      }
    }
    if (c.hasEncryptionPassword) {
      const inp = form.elements.namedItem('encryptionPassword');
      if (inp) {
        inp.value = '';
        inp.placeholder = '已保存，留空保持不变';
      }
    }
    if (Array.isArray(status.availableEnvs)) {
      for (const e of status.availableEnvs) envCatalog.add(e);
      renderEnvChips();
    }
    syncBarState();
  };

  const syncNowBtn = button('立即同步', () => runSync('sync'), 'primary');
  const testBtn = button('测试连接', () => runTest());
  const saveBtn = button('保存配置', () => runSave(), 'primary');

  // Overflow menu for secondary / destructive override actions
  const menuPopup = h('div', { className: 'webdav-more-menu', role: 'menu', hidden: true });
  const closeMenu = () => {
    menuOpen = false;
    menuPopup.hidden = true;
    moreBtn.setAttribute('aria-expanded', 'false');
  };
  const moreBtn = button('更多 ▾', (e) => {
    e.stopPropagation();
    menuOpen = !menuOpen;
    menuPopup.hidden = !menuOpen;
    moreBtn.setAttribute('aria-expanded', String(menuOpen));
  }, 'ghost');
  moreBtn.setAttribute('aria-haspopup', 'menu');
  moreBtn.setAttribute('aria-expanded', 'false');

  const menuItem = (label, onClick, danger = false) => h('button', {
    type: 'button',
    role: 'menuitem',
    className: `webdav-more-item${danger ? ' is-danger' : ''}`,
    onClick: () => {
      closeMenu();
      onClick();
    },
  }, label);

  menuPopup.append(
    menuItem('强制上传（以本机覆盖云端）', () => confirmForceSync('push'), true),
    menuItem('强制拉取（以云端覆盖本机）', () => confirmForceSync('pull'), true),
  );
  const moreWrap = h('div', { className: 'webdav-more-wrap' }, moreBtn, menuPopup);
  const onDocClick = (e) => {
    if (menuOpen && !moreWrap.contains(e.target)) closeMenu();
  };
  const onDocKeyDown = (e) => {
    if (menuOpen && e.key === 'Escape') {
      closeMenu();
      moreBtn.focus();
    }
  };
  document.addEventListener('click', onDocClick);
  document.addEventListener('keydown', onDocKeyDown);

  const syncBarState = () => {
    const data = new FormData(form);
    const c = status.config || {};
    const hasEndpoint = Boolean(textOf(data, 'url'));
    const typedEnc = valueOf(data, 'encryptionPassword').trim();
    const hasEnc = typedEnc.length >= 8 || (typedEnc.length === 0 && Boolean(c.hasEncryptionPassword));
    const anyScope = Object.values(scopes).some(Boolean);
    const canSync = !busy && hasEndpoint && hasEnc && anyScope;

    if (busy) {
      statusBadge.className = 'status running';
      statusBadge.textContent = '同步中…';
    } else if (status.lastError) {
      statusBadge.className = 'status stopped';
      statusBadge.textContent = '同步异常';
    } else if (c.enabled) {
      statusBadge.className = 'status running';
      statusBadge.textContent = '已启用';
    } else {
      statusBadge.className = 'status stopped';
      statusBadge.textContent = '未启用';
    }

    const metaParts = [];
    if (status.lastSyncAt) metaParts.push(`上次同步 ${formatWebDAVTime(status.lastSyncAt)}`);
    else metaParts.push('尚未同步');
    if (status.lastReport && !status.lastError) {
      const r = status.lastReport;
      const stats = [];
      if (r.uploaded > 0) stats.push(`↑${r.uploaded}`);
      if (r.downloaded > 0) stats.push(`↓${r.downloaded}`);
      if (r.deleted > 0) stats.push(`删除 ${r.deleted}`);
      if (r.conflicts > 0) stats.push(`合并 ${r.conflicts}`);
      if (stats.length) metaParts.push(stats.join(' '));
    }
    statusMeta.textContent = metaParts.join(' · ');

    if (status.lastError) {
      errorBanner.textContent = status.lastError;
      errorBanner.hidden = false;
    } else {
      errorBanner.hidden = true;
    }

    if (!status.lastError && status.lastReport?.notice) {
      noticeBanner.textContent = status.lastReport.notice;
      noticeBanner.hidden = false;
    } else {
      noticeBanner.hidden = true;
    }

    dirtyHint.textContent = dirty ? '有未保存的更改' : (c.hasEncryptionPassword ? '端到端 AES-256-GCM 加密' : '需设置至少 8 位同步加密密码');
    syncNowBtn.disabled = !canSync;
    testBtn.disabled = busy || !hasEndpoint;
    saveBtn.disabled = busy;
    moreBtn.disabled = !canSync;
  };

  const runSave = async ({ silent = false } = {}) => {
    const payload = collectSavePayload();
    busy = true;
    syncBarState();
    try {
      const saveJob = async () => {
        if (payload.encryptionPassword && payload.encryptionPassword.trim().length < 8) {
          throw new Error('同步加密密码至少需要 8 个字符。');
        }
        return ctx.call('webdav.save', payload);
      };
      const next = silent
        ? await saveJob()
        : await ctx.run(saveJob, { success: 'WebDAV 同步配置已保存。' });
      if (next) {
        dirty = false;
        applyStatus(next);
      }
      return next;
    } finally {
      busy = false;
      syncBarState();
    }
  };

  const runTest = () => {
    const data = new FormData(form);
    const payload = {
      url: textOf(data, 'url'),
      username: textOf(data, 'username'),
      remotePath: textOf(data, 'remotePath') || '/EnvDock',
    };
    const passVal = valueOf(data, 'password');
    if (passVal) payload.password = passVal;
    busy = true;
    syncBarState();
    void ctx.run(() => ctx.call('webdav.test', payload), {
      success: (res) => res?.message || 'WebDAV 连接成功。',
    }).finally(() => {
      busy = false;
      syncBarState();
    });
  };

  const runSync = async (mode) => {
    busy = true;
    syncBarState();
    try {
      return await ctx.run(async () => {
        if (dirty) {
          const payload = collectSavePayload();
          if (payload.encryptionPassword && payload.encryptionPassword.trim().length < 8) {
            throw new Error('同步加密密码至少需要 8 个字符。');
          }
          await ctx.call('webdav.save', payload);
          dirty = false;
        }
        const report = await ctx.call('webdav.sync', { mode });
        if (report && (report.downloaded > 0 || report.deleted > 0)) {
          const settings = await ctx.call('settings.get').catch(() => null);
          if (settings) applyAppearance(settings);
        }
        return report;
      }, {
        success: formatWebDAVReportSummary,
        reload: true,
      });
    } finally {
      busy = false;
      if (!ctx.active() || !form.isConnected) return;
      const latest = await ctx.call('webdav.status').catch(() => null);
      if (!ctx.active() || !form.isConnected) return;
      if (latest) applyStatus(latest);
      else syncBarState();
    }
  };

  const confirmForceSync = (mode) => {
    const isPush = mode === 'push';
    ctx.prompt({
      title: isPush ? '强制上传覆盖云端' : '强制拉取覆盖本机',
      subtitle: '请确认覆盖方向，未勾选模块及筛选范围外的环境不受影响。',
      fields: h('p', {}, isPush
        ? '将以当前本机已勾选范围的数据覆盖云端对应文件，云端多出的同范围记录会被标记删除。'
        : '将以云端已勾选范围的数据覆盖本机对应记录，本机多出的同范围记录会被删除，单机专属设置保持不变。'),
      label: isPush ? '确认强制上传' : '确认强制拉取',
      danger: true,
      size: 'confirm',
      onSubmit: async () => {
        await runSync(mode);
      },
    });
  };

  form.addEventListener('submit', (e) => {
    e.preventDefault();
    void runSave();
  });

  form.append(
    enabledToggle,
    h('div', { className: 'webdav-grid' }, urlField, userField, passField, remotePathField, encPassField),
    h('div', { className: 'webdav-block' },
      h('div', { className: 'webdav-block-head' }, h('strong', {}, '同步数据')),
      h('div', { className: 'webdav-scope-grid' }, scopeCards),
      envFilterBox,
    ),
    h('div', { className: 'webdav-block' },
      h('div', { className: 'webdav-block-head' }, h('strong', {}, '自动同步')),
      h('div', { className: 'webdav-auto-row' },
        autoStartupCheck,
        autoChangeCheck,
        h('label', { className: 'webdav-interval-wrap' }, h('span', { className: 'muted' }, '定时轮询'), intervalSelect),
      ),
    ),
    errorBanner,
    noticeBanner,
    h('div', { className: 'webdav-footer' },
      dirtyHint,
      h('div', { className: 'actions' }, testBtn, saveBtn),
    ),
  );

  syncBarState();

  const headerActions = h('div', { className: 'webdav-head-right' },
    h('div', { className: 'webdav-status-line' }, statusBadge, statusMeta),
    h('div', { className: 'actions' }, syncNowBtn, moreWrap),
  );

  return {
    node: panel('WebDAV 云同步', h('div', { className: 'section-body webdav-stage' }, form), headerActions),
    cleanup: () => {
      document.removeEventListener('click', onDocClick);
      document.removeEventListener('keydown', onDocKeyDown);
    },
  };
}

async function backupView(ctx) {
  const [configs, middlewares, scenes, favorites, webdavStatus] = await Promise.all([
    ctx.list('config.list').catch(() => []),
    ctx.list('middleware.list').catch(() => []),
    ctx.list('scene.list').catch(() => []),
    ctx.list('favorite.list').catch(() => []),
    ctx.call('webdav.status').catch(() => null),
  ]);
  const open = (operation) => {
    const exporting = operation === 'export';
    const label = exporting ? '导出备份' : '导入备份';
    ctx.prompt({
      title: label,
      subtitle: exporting ? '生成密码保护的离线 .envdock 文件，不上传云端。' : '输入导出时的解锁密码，按所选策略以原子事务恢复。',
      label,
      size: 'compact',
      fields: h('div', { className: 'dialog-sections' },
        formSection({
          title: exporting ? '加密密码' : '解锁凭据',
          subtitle: exporting ? '使用密码加密保护离线备份文件' : '使用导出该备份文件时设置的密码',
          icon: 'key',
          tone: 'violet',
        },
        passwordField('password', exporting ? '备份密码' : '解锁密码', {
          required: true, minLength: 8, maxLength: 4096, autocomplete: 'new-password', full: true,
          placeholder: exporting ? '至少 8 个字符' : '输入备份解锁密码',
          help: exporting ? '至少 8 个字符，请妥善保管，遗忘后无法找回。' : '',
        }),
        exporting && passwordField('confirmPassword', '确认密码', {
          required: true, minLength: 8, maxLength: 4096, autocomplete: 'new-password', full: true,
          placeholder: '再次输入备份密码',
          help: '避免输错密码导致后续无法解锁恢复。',
        }),
        ),
        !exporting && formSection({
          title: '冲突处理策略',
          subtitle: '遇到相同 ID 记录时的恢复方式',
          icon: 'shield',
          tone: 'blue',
        },
        radioCardGroup('mode', '', {
          ariaLabel: '遇到重复记录时',
          value: 'skip',
          choices: [
            ['skip', '跳过已存在（推荐）', '保留本机已有项，仅导入备份中的新记录'],
            ['overwrite', '覆盖已存在', '用备份中的记录替换本机同 ID 记录'],
            ['strict', '遇冲突中止', '任一记录 ID 重复则整批中止，不写入本机'],
          ],
        }),
        ),
        !exporting && h('div', { className: 'dialog-callout' },
          h('span', { className: 'dialog-callout-icon', 'aria-hidden': 'true' }, iconGlyph('shield', 15)),
          h('p', { className: 'muted' }, h('strong', {}, '只导入来源可信的备份。'),
            '导入前会校验完整备份文件；如发生校验或写入错误，整批事务自动回滚。'),
        ),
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
      }, { success: exporting ? '备份已导出。' : formatImportSummary }),
    });
  };
  const summaryGrid = h('section', { className: 'status-grid', 'aria-label': '本机数据概览' },
    h('div', { className: 'metric metric-tone-accent' }, h('span', { className: 'metric-label' }, '环境配置'), h('strong', { className: 'metric-value' }, configs.length), h('span', { className: 'metric-detail' }, '含加密凭据与字段')),
    h('div', { className: 'metric metric-tone-ready' }, h('span', { className: 'metric-label' }, '已登记中间件'), h('strong', { className: 'metric-value' }, middlewares.length), h('span', { className: 'metric-detail' }, '服务与进程配置')),
    h('div', { className: 'metric metric-tone-violet' }, h('span', { className: 'metric-label' }, '组合场景'), h('strong', { className: 'metric-value' }, scenes.length), h('span', { className: 'metric-detail' }, '一键启停分组')),
    h('div', { className: 'metric metric-tone-cyan' }, h('span', { className: 'metric-label' }, '网页收藏'), h('strong', { className: 'metric-value' }, favorites.length), h('span', { className: 'metric-detail' }, '书签与标签分类')),
  );
  const webdavSection = buildWebDAVPanel(ctx, webdavStatus, {
    configs: configs.length,
    middlewares: middlewares.length,
    scenes: scenes.length,
    favorites: favorites.length,
  });
  const localBackupPanel = panel('本地离线备份', h('div', { className: 'backup-stage-body' },
    h('div', { className: 'backup-card-grid' },
      h('article', { className: 'feature-card', 'data-accent': 'purple' },
        h('div', { className: 'feature-card-head' },
          h('div', { className: 'feature-card-id' },
            h('span', { className: 'favorite-card-avatar is-vector', 'aria-hidden': 'true' }, iconGlyph('shield', 16)),
            h('div', {}, h('h3', {}, '导出加密备份'), h('small', { className: 'muted' }, '完整打包本地工作台数据')),
          ),
          h('small', { className: 'tag' }, '离线加密'),
        ),
        h('p', { className: 'muted' }, '打包为密码保护的 ', h('code', { className: 'inline-pill-code' }, '.envdock'), ' 文件并保存至本机。'),
        h('div', { className: 'actions' }, button('导出备份', () => open('export'), 'primary')),
      ),
      h('article', { className: 'feature-card', 'data-accent': 'cyan' },
        h('div', { className: 'feature-card-head' },
          h('div', { className: 'feature-card-id' },
            h('span', { className: 'favorite-card-avatar is-vector', 'aria-hidden': 'true' }, iconGlyph('refresh', 16)),
            h('div', {}, h('h3', {}, '从备份恢复'), h('small', { className: 'muted' }, '跨设备迁移或灾备回滚')),
          ),
          h('small', { className: 'tag', 'data-cat': 'env' }, '原子事务'),
        ),
        h('p', { className: 'muted' }, '支持跳过、覆盖或遇冲突中止三种恢复策略，校验失败自动回滚。'),
        h('div', { className: 'actions' }, button('导入备份', () => open('import'))),
      ),
    ),
  ));
  return {
    sections: [summaryGrid, webdavSection.node, localBackupPanel],
    restoreAppearance: webdavSection.cleanup,
  };
}

const fonts = [
  ['mono', '等宽推荐（JetBrains Mono）'],
  ['system', '系统默认（无衬线）'],
  ['Consolas', 'Consolas'],
  ['Segoe UI', 'Segoe UI'],
  ['Microsoft YaHei UI', '微软雅黑 UI'],
  ['Cascadia Mono', 'Cascadia Mono'],
];
const themeGroups = [
  {
    label: '自动',
    items: [['system', '跟随系统']],
  },
  {
    label: '浅色主题',
    items: [
      ['light', '晴空浅色'],
      ['sand', '暖砂'],
      ['mint', '薄荷清茶'],
      ['sakura', '樱雾粉'],
      ['slate', '雾岩灰'],
      ['lavender', '鸢尾浅紫'],
    ],
  },
  {
    label: '深色主题',
    items: [
      ['dark', '极夜星云'],
      ['midnight', '午夜蓝'],
      ['forest', '松林绿'],
      ['violet', '暮紫星云'],
      ['obsidian', '黑曜石'],
      ['nord', '北欧冰蓝'],
      ['tokyo', '东京夜色'],
      ['rosepine', '玫瑰松'],
      ['ember', '琥珀余烬'],
      ['ocean', '深海青'],
    ],
  },
];
const themes = themeGroups.flatMap((group) => group.items);
const themeId = (value) => themes.some(([id]) => id === value) ? value : 'system';
const glassLevel = (value) => Number.isFinite(value) ? Math.min(100, Math.max(0, value)) : 0;

const lightThemeSet = new Set(['light', 'sand', 'mint', 'sakura', 'slate', 'lavender']);
let lastSyncedTitlebarTheme = '';

function applyPalette({ theme, glass, glassTransparency = glass }) {
  const root = document.documentElement;
  const resolved = themeId(theme);
  const transparency = glassLevel(glassTransparency);
  const blur = glassLevel(glass);
  const isLight = lightThemeSet.has(resolved)
    || (resolved === 'system' && window.matchMedia?.('(prefers-color-scheme: light)')?.matches);
  const effectiveMix = isLight ? Math.min(58, Math.round(transparency * 0.58)) : transparency;
  root.dataset.theme = resolved;
  root.dataset.glass = (effectiveMix > 0 || blur > 0) ? 'on' : 'off';
  root.style.setProperty('--glass-mix', `${effectiveMix}%`);
  root.style.setProperty(
    '--glass-filter',
    blur > 0 ? `blur(${(blur * 0.24).toFixed(1)}px) saturate(${(1 + blur * 0.0024).toFixed(2)})` : 'none',
  );
  if (resolved !== lastSyncedTitlebarTheme && typeof window !== 'undefined' && typeof window.envdockCall === 'function') {
    lastSyncedTitlebarTheme = resolved;
    void window.envdockCall('settings.previewTheme', { theme: resolved }).catch(() => {});
  }
}

export function applyAppearance(settings) {
  applyPalette(settings);
  const root = document.documentElement;
  const font = settings.font;
  if (font === 'mono' || font === 'JetBrains Mono' || font === 'EnvDock Mono') {
    root.style.fontFamily = 'var(--mono)';
  } else if (font === 'Consolas' || font === 'Cascadia Mono') {
    root.style.fontFamily = `"${font}", var(--mono)`;
  } else if (typeof font === 'string' && font !== 'system' && /^[\p{L}\p{N} ._-]{1,100}$/u.test(font)) {
    root.style.fontFamily = `"${font}", var(--sans)`;
  } else {
    root.style.fontFamily = '';
  }
  root.style.fontSize = Number.isFinite(settings.fontSize) ? `${Math.min(28, Math.max(11, settings.fontSize))}px` : '';
  if (Number.isFinite(settings.lineHeight)) root.style.setProperty('--leading', Math.min(2.2, Math.max(1.1, settings.lineHeight)));
  else root.style.removeProperty('--leading');
}

function glassSlider(name, label, value) {
  const intensity = glassLevel(value);
  const id = `${name}-slider`;
  const output = h('output', { className: 'glass-value', for: id }, `${intensity}%`);
  const slider = h('input', {
    type: 'range', name, id, min: 0, max: 100, step: 1, value: intensity,
    style: `--pct: ${intensity}%`,
    'aria-valuetext': `${intensity}%`,
    onInput: ({ target }) => {
      output.value = `${target.value}%`;
      target.style.setProperty('--pct', `${target.value}%`);
      target.setAttribute('aria-valuetext', output.value);
    },
  });
  return h('div', { className: 'glass-setting' },
    h('div', { className: 'glass-slider-head' }, h('label', { htmlFor: id }, label), output),
    h('div', { className: 'glass-slider' }, slider));
}

function paletteFields(settings) {
  const selected = themeId(settings.theme);
  const systemGroup = themeGroups[0];
  const colorGroups = themeGroups.slice(1);
  const makeOption = ([id, label]) => h('label', { className: 'theme-option' },
    h('input', { type: 'radio', name: 'theme', value: id, checked: id === selected }),
    h('span', { className: 'theme-swatch', 'data-theme': id, 'aria-hidden': 'true' }),
    h('span', { className: 'theme-option-label' }, label));

  const themeOptions = h('div', { className: 'settings-subblock theme-options full', role: 'radiogroup', 'aria-label': '主题配色' },
    h('div', { className: 'settings-subhead theme-head-row' },
      h('span', { style: 'display:inline-flex;align-items:baseline;gap:.6rem' }, '主题配色', h('small', { className: 'muted' }, '共 16 套精选配色 · 点击实时预览')),
      h('div', { className: 'theme-auto-slot' }, ...systemGroup.items.map(makeOption)),
    ),
    colorGroups.map((group) => h('div', { className: 'theme-group' },
      h('span', { className: 'theme-group-title' }, group.label),
      h('div', { className: `theme-group-grid ${group.items.length === 6 ? 'cols-6' : 'cols-5'}` }, group.items.map(makeOption)),
    )));
  return [themeOptions, h('div', { className: 'settings-subblock glass-options full' },
    h('div', { className: 'settings-subhead' }, '侧栏毛玻璃', h('small', { className: 'muted' }, '调节窗口透明材质与背景模糊')),
    h('div', { className: 'glass-options-grid' },
      glassSlider('glassTransparency', '透明度', settings.glassTransparency ?? settings.glass),
      glassSlider('glass', '模糊强度', settings.glass)))];
}

const CODE_PUNCTUATION = {
  Minus: '-', Equal: '=', BracketLeft: '[', BracketRight: ']', Backslash: '\\',
  Semicolon: ';', Quote: "'", Backquote: '`', Comma: ',', Period: '.', Slash: '/',
};

function formatRecordedShortcut(event) {
  const mods = [];
  if (event.ctrlKey) mods.push('Ctrl');
  if (event.altKey) mods.push('Alt');
  if (event.shiftKey) mods.push('Shift');
  if (event.metaKey) mods.push('Super');
  const ignore = new Set(['Control', 'Alt', 'Shift', 'Meta', 'OS', 'Process', 'Unidentified']);
  if (ignore.has(event.key)) return { mods, key: '' };
  let key = '';
  if (event.code === 'Space' || event.key === ' ') key = 'Space';
  else if (/^Key([A-Z])$/.test(event.code)) key = event.code.slice(3);
  else if (/^Digit([0-9])$/.test(event.code)) key = event.code.slice(5);
  else if (/^F([1-9]|1[0-2])$/.test(event.code)) key = event.code;
  else if (event.code in CODE_PUNCTUATION) key = CODE_PUNCTUATION[event.code];
  else if (['ArrowUp', 'ArrowDown', 'ArrowLeft', 'ArrowRight'].includes(event.key)) key = event.key.replace('Arrow', '');
  else if (['Tab', 'Enter', 'Escape', 'Backspace', 'Delete', 'Home', 'End', 'PageUp', 'PageDown', 'Insert'].includes(event.key)) key = event.key;
  return { mods, key };
}

function isDoubleCtrlValue(val) {
  const s = String(val || '').trim().toLowerCase();
  return s === 'double+ctrl' || s === 'double+control' || s === 'ctrl+ctrl' || s === 'control+control' || s === '双击 ctrl' || s === '双击ctrl';
}

function formatHotkeyDisplay(val, emptyText = '已禁用') {
  const trimmed = String(val || '').trim();
  if (!trimmed) return emptyText;
  if (isDoubleCtrlValue(trimmed)) return '双击 Ctrl';
  return trimmed;
}

function canonicalHotkeyJS(val) {
  const trimmed = String(val || '').trim();
  if (!trimmed) return '';
  if (isDoubleCtrlValue(trimmed)) return 'double+ctrl';
  const parts = trimmed.split('+').map((p) => p.trim().toLowerCase()).filter(Boolean);
  if (parts.length < 2) return trimmed.toLowerCase();
  const mods = new Set();
  let key = '';
  for (const part of parts) {
    if (part === 'ctrl' || part === 'control' || part === 'commandorcontrol' || part === 'cmdorctrl') mods.add('ctrl');
    else if (part === 'alt' || part === 'option') mods.add('alt');
    else if (part === 'shift') mods.add('shift');
    else if (part === 'super' || part === 'meta' || part === 'win' || part === 'cmd' || part === 'command') mods.add('super');
    else key = part;
  }
  return [...[...mods].sort(), key].join('+');
}

function hotkeyRecorderSlot(name, initialValue, {
  slotLabel = '',
  defaultValue = '',
  emptyText = '已禁用',
  conflictChecks = [],
  onStatus = null,
  ctx = null,
} = {}) {
  const hiddenInput = h('input', { type: 'hidden', name, value: initialValue || '' });
  const display = h('span', { className: 'hotkey-value mono' }, formatHotkeyDisplay(initialValue, emptyText));
  const idleTip = '点击录制（支持双击 Ctrl）';
  const tip = h('small', { className: 'muted' }, idleTip);
  let recording = false;
  let ctrlHeld = false;
  let ctrlTainted = false;
  let ctrlDownAt = 0;
  let lastCtrlUpAt = 0;

  const notifyRecording = (active) => {
    if (ctx) void ctx.call('settings.hotkeyRecording', { active }).catch(() => {});
  };

  const resetCtrlTap = () => {
    ctrlHeld = false;
    ctrlTainted = false;
    ctrlDownAt = 0;
    lastCtrlUpAt = 0;
  };

  let clearBtn = null;
  const setValue = (val, message = '', isError = false) => {
    hiddenInput.value = val;
    display.textContent = formatHotkeyDisplay(val, emptyText);
    if (clearBtn) clearBtn.disabled = !String(val || '').trim();
    if (onStatus) onStatus(message, isError);
    hiddenInput.dispatchEvent(new Event('change', { bubbles: true }));
  };

  const stopRecording = () => {
    const wasRecording = recording;
    recording = false;
    resetCtrlTap();
    recorder.classList.remove('recording');
    tip.textContent = idleTip;
    if (wasRecording) notifyRecording(false);
  };

  const checkConflict = (candidate) => {
    const canon = canonicalHotkeyJS(candidate);
    if (!canon) return null;
    const form = recorder.closest('form');
    for (const item of conflictChecks) {
      const otherRaw = form?.elements.namedItem(item.name)?.value?.trim();
      if (otherRaw && canonicalHotkeyJS(otherRaw) === canon) {
        return { label: item.label, display: formatHotkeyDisplay(otherRaw, emptyText) };
      }
    }
    return null;
  };

  const recorder = h('button', {
    type: 'button',
    className: 'hotkey-recorder-btn',
    onClick: () => {
      if (recording) {
        stopRecording();
        return;
      }
      recording = true;
      resetCtrlTap();
      recorder.classList.add('recording');
      tip.textContent = '按组合键或双击 Ctrl…';
      notifyRecording(true);
      recorder.focus();
    },
    onBlur: () => { if (recording) stopRecording(); },
    onKeydown: (event) => {
      if (!recording) return;
      event.preventDefault();
      event.stopPropagation();
      if (event.key === 'Escape' && !event.ctrlKey && !event.altKey && !event.shiftKey && !event.metaKey) {
        stopRecording();
        return;
      }
      if (event.key === 'Control') {
        if (event.repeat) return;
        if (event.altKey || event.shiftKey || event.metaKey) {
          ctrlTainted = true;
          lastCtrlUpAt = 0;
          return;
        }
        const now = performance.now();
        ctrlHeld = true;
        ctrlTainted = false;
        ctrlDownAt = now;
        if (lastCtrlUpAt > 0 && now - lastCtrlUpAt <= 450) {
          tip.textContent = '松开完成 双击 Ctrl';
        } else {
          tip.textContent = '再按一次 Ctrl 或加其他键…';
        }
        return;
      }
      ctrlTainted = true;
      lastCtrlUpAt = 0;
      const { mods, key } = formatRecordedShortcut(event);
      if (!key) return;
      if (!mods.length) {
        if (onStatus) onStatus('快捷键必须包含修饰键（如 Alt / Ctrl / Shift），或双击 Ctrl。', true);
        return;
      }
      const combo = [...mods, key].join('+');
      const conflict = checkConflict(combo);
      if (conflict) {
        if (onStatus) onStatus(`不能与${conflict.label}（${conflict.display}）重复，请换一组快捷键。`, true);
        return;
      }
      stopRecording();
      setValue(combo, `已录制 ${combo}，点击下方「保存设置」生效。`);
    },
    onKeyup: (event) => {
      if (!recording || event.key !== 'Control') return;
      event.preventDefault();
      event.stopPropagation();
      if (!ctrlHeld) return;
      const now = performance.now();
      const heldMs = now - ctrlDownAt;
      ctrlHeld = false;
      if (ctrlTainted || heldMs > 380) {
        ctrlTainted = false;
        lastCtrlUpAt = 0;
        tip.textContent = '按组合键或双击 Ctrl…';
        return;
      }
      if (lastCtrlUpAt > 0 && now - lastCtrlUpAt <= 450) {
        lastCtrlUpAt = 0;
        const conflict = checkConflict('Double+Ctrl');
        if (conflict) {
          if (onStatus) onStatus(`不能与${conflict.label}（${conflict.display}）重复，请换一组快捷键。`, true);
          tip.textContent = '按组合键或双击 Ctrl…';
          return;
        }
        stopRecording();
        setValue('Double+Ctrl', '已录制 双击 Ctrl，点击下方「保存设置」生效。');
        return;
      }
      lastCtrlUpAt = now;
      tip.textContent = '再按一次 Ctrl 确认双击';
    },
  }, display, tip);

  clearBtn = button(emptyText === '未设置' ? '清空' : '禁用', () => { stopRecording(); setValue('', `已清空${slotLabel || '快捷键'}，点击「保存设置」生效。`); });
  clearBtn.disabled = !String(initialValue || '').trim();

  return h('div', { className: 'hotkey-recorder-row' },
    hiddenInput,
    slotLabel ? h('span', { className: 'hotkey-slot-label muted' }, slotLabel) : null,
    recorder,
    h('div', { className: 'hotkey-slot-actions' },
      defaultValue ? button('恢复默认', () => {
        stopRecording();
        const conflict = checkConflict(defaultValue);
        if (conflict) {
          if (onStatus) onStatus(`不能与${conflict.label}（${conflict.display}）重复，请先修改另一组快捷键。`, true);
          return;
        }
        setValue(defaultValue, `已恢复默认 ${formatHotkeyDisplay(defaultValue)}，点击「保存设置」生效。`);
      }) : null,
      clearBtn,
    ),
  );
}

function hotkeyRecorderField(name, label, initialValue, { defaultValue = '', help = '', runtimeError = '', conflictChecks = [], ctx = null } = {}) {
  const status = h('small', { className: runtimeError ? 'hotkey-hint error' : 'hotkey-hint muted' }, runtimeError || help);
  const onStatus = (message, isError) => {
    status.textContent = message || help;
    status.className = isError ? 'hotkey-hint error' : 'hotkey-hint muted';
  };
  return h('div', { className: 'field full hotkey-field' },
    h('label', {}, label),
    hotkeyRecorderSlot(name, initialValue, { defaultValue, conflictChecks, onStatus, ctx }),
    status,
  );
}

function dualHotkeyRecorderField(label, slots, { help = '', runtimeError = '', ctx = null } = {}) {
  const status = h('small', { className: runtimeError ? 'hotkey-hint error' : 'hotkey-hint muted' }, runtimeError || help);
  const onStatus = (message, isError) => {
    status.textContent = message || help;
    status.className = isError ? 'hotkey-hint error' : 'hotkey-hint muted';
  };
  return h('div', { className: 'field full hotkey-field' },
    h('label', {}, label),
    h('div', { className: 'hotkey-slot-list' }, slots.map((slot) => hotkeyRecorderSlot(slot.name, slot.value, {
      slotLabel: slot.slotLabel,
      defaultValue: slot.defaultValue || '',
      emptyText: slot.emptyText || '未设置',
      conflictChecks: slot.conflictChecks || [],
      onStatus,
      ctx,
    }))),
    status,
  );
}

function settingsFields(settings, runtime = {}, ctx = null) {
  if (runtime?.platform) setPlatform(runtime.platform);
  const isMac = isMacPlatform(runtime?.platform);
  const engineName = isMac ? 'Spotlight' : 'Everything';
  const numbers = (key, label, min, max, step = 1, help) => field(key, label, {
    type: 'number', min, max, step, value: settings[key], help,
  });
  const fontChoices = fonts.some(([key]) => key === settings.font) || !settings.font ? fonts : [...fonts, [settings.font, settings.font]];
  const group = (title, ...fields) => panel(title, h('div', { className: 'section-body setting-grid' }, fields));

  const appCountSpan = h('span', { className: 'muted' }, runtime.appCount > 0 ? `已索引 ${runtime.appCount} 个应用` : '按需索引');
  const refreshAppsBtn = button('刷新索引', () => {
    refreshAppsBtn.disabled = true;
    void ctx.run(async () => {
      const res = await ctx.call('quick.refreshApps');
      appCountSpan.textContent = `已索引 ${res?.count ?? 0} 个应用`;
      return res;
    }, { success: (res) => `应用索引已更新（共 ${res?.count ?? 0} 个）。` }).finally(() => {
      refreshAppsBtn.disabled = false;
    });
  });

  const defaultEvFallback = isMac
    ? { available: false, installed: true, label: '未检测到 macOS Spotlight (mdfind)' }
    : { available: false, installed: false, label: '未安装 Everything' };
  let evStatus = runtime.everythingStatus || defaultEvFallback;
  const evBadge = h('span', { className: evStatus.available ? 'status running' : 'status stopped' }, evStatus.label || (evStatus.available ? `已连接 ${engineName}` : defaultEvFallback.label));
  let evIndexOverview = runtime.everythingIndexOverview || { supported: !isMac, everythingRunning: Boolean(evStatus.available), volumes: [], folders: [] };
  let evIndexBusy = false;
  let evIndexPanel = null;
  let renderEvIndexPanel = () => {};

  const refreshEvIndexOverview = async (inst) => {
    if (isMac || !ctx) return null;
    try {
      const ov = await ctx.call('quick.everythingIndexOverview', { instance: inst ?? '' });
      if (ov) {
        evIndexOverview = ov;
        renderEvIndexPanel();
      }
      return ov;
    } catch {
      return null;
    }
  };

  const evActionBtn = button('', () => {
    const isStart = Boolean(evStatus.installed);
    evActionBtn.disabled = true;
    detectEvBtn.disabled = true;
    evActionBtn.textContent = isStart ? '启动中…' : '安装中…';
    void ctx.run(async () => {
      const form = evActionBtn.closest('form');
      const inst = form?.elements.namedItem('everythingInstance')?.value?.trim() ?? '';
      const st = await ctx.call(isStart ? 'quick.startEverything' : 'quick.installEverything', { instance: inst });
      syncEvUI(st);
      await refreshEvIndexOverview(inst);
      return st;
    }, {
      success: (st) => (st?.available ? `${st.label}。` : (st?.label || '操作已完成。')),
    }).finally(() => {
      evActionBtn.disabled = false;
      detectEvBtn.disabled = false;
      syncEvUI(evStatus);
    });
  }, 'primary');
  const detectEvBtn = button('重新检测', () => {
    detectEvBtn.disabled = true;
    void ctx.run(async () => {
      const form = detectEvBtn.closest('form');
      const inst = form?.elements.namedItem('everythingInstance')?.value?.trim() ?? '';
      const st = await ctx.call('quick.everythingStatus', { instance: inst });
      syncEvUI(st);
      await refreshEvIndexOverview(inst);
      return st;
    }, { success: (st) => (st?.available ? `${st.label}。` : (st?.label || `未检测到 ${engineName} 运行。`)) }).finally(() => {
      detectEvBtn.disabled = false;
    });
  });
  const syncEvUI = (st) => {
    evStatus = st || defaultEvFallback;
    evBadge.className = evStatus.available ? 'status running' : 'status stopped';
    evBadge.textContent = evStatus.label || (evStatus.available ? `已连接 ${engineName}` : defaultEvFallback.label);
    if (isMac || evStatus.available) {
      evActionBtn.hidden = true;
    } else {
      evActionBtn.hidden = false;
      evActionBtn.textContent = evStatus.installed ? '一键启动' : '一键安装 Everything';
    }
  };
  syncEvUI(evStatus);

  if (!isMac) {
    const intervalSelect = h('select', { className: 'ev-interval-select', 'aria-label': '新增目录定时更新频率' },
      h('option', { value: '1' }, '每 1 小时更新'),
      h('option', { value: '3' }, '每 3 小时更新'),
      h('option', { value: '6', selected: true }, '每 6 小时更新（推荐）'),
      h('option', { value: '12' }, '每 12 小时更新'),
      h('option', { value: '24' }, '每 24 小时更新'),
      h('option', { value: '0' }, '仅手动更新'),
    );
    const volListBox = h('div', { className: 'ev-index-list' });
    const folderListBox = h('div', { className: 'ev-index-list' });
    const folderSection = h('div', { className: 'ev-index-sub' },
      h('div', { className: 'ev-index-subtitle' }, '已加入 Everything 的文件夹索引'),
      folderListBox,
    );
    const manualInput = h('input', {
      type: 'text',
      className: 'ev-manual-path-input',
      placeholder: '输入挂载盘路径或 UNC 共享路径，如 H:\\工作文档 或 \\\\nas\\share',
    });
    const manualRow = h('div', { className: 'ev-manual-row', hidden: true });

    const currentEvInst = () => {
      const form = evIndexPanel?.closest('form');
      return form?.elements.namedItem('everythingInstance')?.value?.trim() ?? '';
    };

    const runFolderSync = (payload, successMsg) => {
      if (!ctx || evIndexBusy) return;
      evIndexBusy = true;
      renderEvIndexPanel();
      const inst = currentEvInst();
      const hours = Number.parseInt(intervalSelect.value, 10);
      void ctx.run(async () => {
        const res = await ctx.call('quick.syncEverythingFolders', {
          instance: inst,
          updateIntervalHours: Number.isFinite(hours) ? hours : 6,
          ...payload,
        });
        if (res?.overview) evIndexOverview = res.overview;
        if (res?.everythingStatus) syncEvUI(res.everythingStatus);
        return res;
      }, { success: successMsg }).finally(() => {
        evIndexBusy = false;
        renderEvIndexPanel();
      });
    };

    const manualConfirmBtn = button('加入索引', () => {
      const target = manualInput.value.trim();
      if (!target) return;
      manualInput.value = '';
      manualRow.hidden = true;
      runFolderSync({ addPaths: [target] }, `已将「${target}」加入 Everything 索引并重载，首次扫描完成后即可搜索。`);
    }, 'primary');
    const manualCancelBtn = button('取消', () => {
      manualRow.hidden = true;
      manualInput.value = '';
    }, 'ghost');
    manualInput.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        manualConfirmBtn.click();
      } else if (e.key === 'Escape') {
        e.preventDefault();
        manualCancelBtn.click();
      }
    });
    manualRow.append(manualInput, manualConfirmBtn, manualCancelBtn);

    const addFolderBtn = button('+ 选择目录', () => {
      if (!ctx || evIndexBusy) return;
      void ctx.call('settings.pickFolder', { title: '选择要加入 Everything 索引的目录' }).then((res) => {
        const picked = String(res?.path || '').trim();
        if (!picked) return;
        runFolderSync({ addPaths: [picked] }, `已将「${picked}」加入 Everything 索引并重载，首次扫描完成后即可搜索。`);
      }).catch(() => {});
    });
    const addUncBtn = button('+ 输入共享/自定义路径', () => {
      manualRow.hidden = !manualRow.hidden;
      if (!manualRow.hidden) manualInput.focus();
    });
    const refreshVolBtn = button('刷新检测', () => {
      if (!ctx || evIndexBusy) return;
      evIndexBusy = true;
      renderEvIndexPanel();
      void ctx.run(async () => {
        const inst = currentEvInst();
        const [st, ov] = await Promise.all([
          ctx.call('quick.everythingStatus', { instance: inst }),
          ctx.call('quick.everythingIndexOverview', { instance: inst }),
        ]);
        if (st) syncEvUI(st);
        if (ov) evIndexOverview = ov;
        return ov;
      }, { success: '已刷新磁盘与 Everything 文件夹索引状态。' }).finally(() => {
        evIndexBusy = false;
        renderEvIndexPanel();
      });
    });

    const formatDriveType = (dt) => {
      if (dt === 'remote') return '网络驱动器';
      if (dt === 'removable') return '可移动磁盘';
      return '虚拟/非 NTFS 盘';
    };

    const formatInterval = (hours) => (hours > 0 ? `每 ${hours} 小时更新` : '仅手动更新');
    const normFolderPathKey = (p) => String(p || '').trim().replace(/[\\/]+$/, '').toLowerCase();

    const volSection = h('div', { className: 'ev-index-sub' },
      h('div', { className: 'ev-index-subtitle' }, '发现未索引的非 NTFS / 网络磁盘'),
      volListBox,
    );

    renderEvIndexPanel = () => {
      const volumes = Array.isArray(evIndexOverview?.volumes) ? evIndexOverview.volumes : [];
      const nonAutoVolumes = volumes.filter((v) => !v.autoIndexed);
      const unindexedVolumes = nonAutoVolumes.filter((v) => !v.folderIndexed);
      const folders = Array.isArray(evIndexOverview?.folders) ? evIndexOverview.folders : [];
      const volByRootKey = new Map(nonAutoVolumes.map((v) => [normFolderPathKey(v.root), v]));

      addFolderBtn.disabled = evIndexBusy;
      addUncBtn.disabled = evIndexBusy;
      refreshVolBtn.disabled = evIndexBusy;
      intervalSelect.disabled = evIndexBusy;
      manualConfirmBtn.disabled = evIndexBusy;

      const showEmptyAllIndexed = unindexedVolumes.length === 0 && folders.length === 0;
      volSection.hidden = unindexedVolumes.length === 0 && !showEmptyAllIndexed;
      volSection.querySelector('.ev-index-subtitle').hidden = showEmptyAllIndexed;

      if (showEmptyAllIndexed) {
        volListBox.replaceChildren(h('div', { className: 'dir-rule-empty' }, '当前挂载的磁盘均已由 Everything 自动索引（NTFS/ReFS）；如需索引未映射盘符的 UNC 网络共享，可点击下方「+ 输入共享/自定义路径」。'));
      } else if (unindexedVolumes.length > 0) {
        volListBox.replaceChildren(...unindexedVolumes.map((v) => {
          const subs = Array.isArray(v.indexedSubfolders) ? v.indexedSubfolders : [];
          const titleParts = [v.drive];
          if (v.label) titleParts.push(v.label);
          const metaParts = [v.fileSystem || formatDriveType(v.driveType)];
          if (v.remotePath) metaParts.push(v.remotePath);
          if (!v.accessible) metaParts.push('当前离线');

          const badgeClass = subs.length > 0 ? 'status running' : 'status stopped';
          const badgeText = subs.length > 0 ? `已索引 ${subs.length} 个子目录` : '未索引';

          const idxBtn = button('索引此盘', () => {
            runFolderSync({ addPaths: [v.root] }, `已将 ${v.drive} 加入 Everything 索引并重载，首次扫描完成后即可搜索。`);
          }, 'primary');
          idxBtn.disabled = evIndexBusy || !v.accessible;
          const subBtn = button('仅索引子目录…', () => {
            if (!ctx || evIndexBusy) return;
            void ctx.call('settings.pickFolder', { title: `选择 ${v.drive} 中需要索引的子目录` }).then((res) => {
              const picked = String(res?.path || '').trim();
              if (!picked) return;
              runFolderSync({ addPaths: [picked] }, `已将「${picked}」加入 Everything 索引并重载，首次扫描完成后即可搜索。`);
            }).catch(() => {});
          });
          subBtn.disabled = evIndexBusy || !v.accessible;

          return h('div', { className: 'ev-index-row' },
            h('div', { className: 'ev-index-info' },
              h('div', { className: 'ev-index-title-line' },
                h('strong', { className: 'ev-index-drive' }, titleParts.join(' ')),
                h('span', { className: badgeClass }, badgeText),
              ),
              h('div', { className: 'ev-index-meta', title: metaParts.join(' · ') }, metaParts.join(' · ')),
            ),
            h('div', { className: 'actions ev-index-actions' }, idxBtn, subBtn),
          );
        }));
      } else {
        volListBox.replaceChildren();
      }

      folderSection.hidden = folders.length === 0;
      if (folders.length > 0) {
        folderListBox.replaceChildren(...folders.map((f) => {
          const matchedVol = volByRootKey.get(normFolderPathKey(f.path));
          const rmBtn = button('取消索引', () => {
            runFolderSync({ removePaths: [f.path] }, `已从 Everything 文件夹索引中移除「${f.path}」。`);
          }, 'ghost');
          rmBtn.disabled = evIndexBusy;
          if (matchedVol) {
            const titleParts = [matchedVol.drive];
            if (matchedVol.label) titleParts.push(matchedVol.label);
            const metaParts = [matchedVol.fileSystem || formatDriveType(matchedVol.driveType)];
            if (matchedVol.remotePath) metaParts.push(matchedVol.remotePath);
            metaParts.push(formatInterval(f.updateIntervalHours));
            if (!f.available || !matchedVol.accessible) metaParts.push('当前离线');
            return h('div', { className: 'ev-index-row' },
              h('div', { className: 'ev-index-info' },
                h('div', { className: 'ev-index-title-line' },
                  h('strong', { className: 'ev-index-drive' }, titleParts.join(' ')),
                  h('span', { className: 'status running' }, '已索引整盘'),
                ),
                h('div', { className: 'ev-index-meta', title: metaParts.join(' · ') }, metaParts.join(' · ')),
              ),
              h('div', { className: 'actions ev-index-actions' }, rmBtn),
            );
          }
          const meta = `${formatInterval(f.updateIntervalHours)}${f.available ? '' : ' · 当前离线'}`;
          return h('div', { className: 'dir-rule-row' },
            h('span', { className: 'dir-rule-path', title: f.path }, f.path),
            h('span', { className: 'ev-folder-meta' }, meta),
            rmBtn,
          );
        }));
      }
    };

    renderEvIndexPanel();
    evIndexPanel = h('div', { className: 'field full ev-index-field' },
      h('label', {}, '网络磁盘与非 NTFS 索引（Everything 文件夹索引）'),
      h('div', { className: 'ev-index-help' }, 'Everything 默认仅自动索引本地 NTFS 盘；NAS/极空间挂载盘（FUSE/WebDAV）、SMB 网络驱动器与 exFAT 盘需加入文件夹索引。如网盘容量较大，建议点击「仅索引子目录…」以减少扫描开销。'),
      h('div', { className: 'ev-index-editor' },
        volSection,
        folderSection,
        manualRow,
        h('div', { className: 'actions ev-index-toolbar' },
          intervalSelect,
          addFolderBtn,
          addUncBtn,
          refreshVolBtn,
        ),
      ),
    );
  }

  const dirRuleField = (name, label, initialDirs, { allowRestoreDefaults = false } = {}) => {
    let dirs = Array.isArray(initialDirs) ? initialDirs.filter(Boolean) : [];
    const hiddenInput = h('input', { type: 'hidden', name, value: JSON.stringify(dirs) });
    const listBox = h('div', { className: 'dir-rule-list' });
    const notifyChange = () => {
      hiddenInput.value = JSON.stringify(dirs);
      hiddenInput.dispatchEvent(new Event('input', { bubbles: true }));
    };
    const renderList = () => {
      if (!dirs.length) {
        listBox.replaceChildren(h('div', { className: 'dir-rule-empty' }, '暂无目录'));
        return;
      }
      listBox.replaceChildren(...dirs.map((dir, idx) => h('div', { className: 'dir-rule-row' },
        h('span', { className: 'dir-rule-path', title: dir }, dir),
        h('button', {
          type: 'button',
          className: 'ghost',
          onClick: () => {
            dirs = dirs.filter((_, i) => i !== idx);
            renderList();
            notifyChange();
          },
        }, '移除'),
      )));
    };
    const addBtn = button('+ 添加目录', () => {
      if (!ctx) return;
      void ctx.call('settings.pickFolder', { title: `选择${label}` }).then((res) => {
        const picked = String(res?.path || '').trim();
        if (!picked) return;
        if (!dirs.some((d) => d.toLowerCase() === picked.toLowerCase())) {
          dirs = [...dirs, picked];
          renderList();
          notifyChange();
        }
      }).catch(() => {});
    });
    const restoreBtn = allowRestoreDefaults ? button('恢复默认', () => {
      if (!ctx) return;
      void ctx.call('settings.defaultPriorityDirs').then((res) => {
        dirs = Array.isArray(res?.dirs) ? res.dirs : [];
        renderList();
        notifyChange();
      }).catch(() => {});
    }) : null;
    renderList();
    return h('div', { className: 'field full' },
      h('label', {}, label),
      hiddenInput,
      h('div', { className: 'dir-rule-editor' },
        listBox,
        h('div', { className: 'actions' }, addBtn, restoreBtn),
      ),
    );
  };

  return [group('外观', ...paletteFields(settings),
    h('div', { className: 'settings-typo-row full' },
      field('font', '字体', { choices: fontChoices, value: settings.font || 'system' }),
      numbers('fontSize', '字号（px）', 11, 28),
      numbers('lineHeight', '行高', 1.1, 2.2, 'any'),
    )),
  group('启动与托盘',
    h('div', { className: 'settings-toggles full' },
      toggleRow('autostart', '开机启动', isMac ? '登录 macOS 后自动打开 EnvDock（LaunchAgents）。' : '登录 Windows 后自动打开 EnvDock。', settings.autostart),
      toggleRow('startMinimized', '静默启动到托盘', '启动时不弹出主窗口，直接在系统托盘后台运行。', Boolean(settings.startMinimized)),
      toggleRow('minimizeToTray', '最小化到托盘', '最小化主窗口时隐藏到系统托盘，保持后台快速搜索可用。', settings.minimizeToTray),
      toggleRow('closeToTray', '关闭窗口时保留在托盘', '点击关闭按钮时退居托盘而不退出服务与 MCP 通道。', settings.closeToTray),
    ),
    hotkeyRecorderField('hotkey', '打开主窗口快捷键', settings.hotkey, {
      help: '留空或禁用时不注册主窗口快捷键。',
      conflictChecks: [
        { name: 'quickSearchHotkey', label: '快速搜索快捷键 1' },
        { name: 'quickSearchHotkey2', label: '快速搜索快捷键 2' },
      ],
      ctx,
    }),
    dualHotkeyRecorderField('快速搜索工具条快捷键', [
      {
        name: 'quickSearchHotkey',
        slotLabel: '快捷键 1',
        value: settings.quickSearchHotkey,
        defaultValue: isMac ? 'Option+Space' : 'Alt+Space',
        emptyText: '未设置',
        conflictChecks: [
          { name: 'hotkey', label: '主窗口快捷键' },
          { name: 'quickSearchHotkey2', label: '快速搜索快捷键 2' },
        ],
      },
      {
        name: 'quickSearchHotkey2',
        slotLabel: '快捷键 2',
        value: settings.quickSearchHotkey2,
        emptyText: '未设置',
        conflictChecks: [
          { name: 'hotkey', label: '主窗口快捷键' },
          { name: 'quickSearchHotkey', label: '快速搜索快捷键 1' },
        ],
      },
    ], {
      help: isMac ? '支持同时启用两组快捷键，可录制任意组合键（默认 Option+Space）。' : '支持同时启用两组快捷键，可录制组合键或双击 Ctrl。',
      runtimeError: runtime.quickSearchHotkeyError || '',
      ctx,
    })),
  group('快速搜索扩展',
    h('div', { className: 'settings-toggles full' },
      toggleRow('quickSearchAppsEnabled', '搜索本机应用与系统组件（前缀 a）', isMac ? '索引应用程序与系统设置组件，支持拼音模糊匹配。' : '索引开始菜单、桌面、控制面板、系统组件与 Windows 应用，支持拼音模糊匹配。', settings.quickSearchAppsEnabled !== false),
      toggleRow(
        'quickSearchFilesEnabled',
        isMac ? '通过 Spotlight 搜索本机文件（前缀 l）' : '通过 Everything 搜索本机文件（前缀 l）',
        isMac ? '调用 macOS 内置聚焦索引（mdfind），无需安装第三方工具，支持拼音模糊搜索。' : '后台静默调用 Everything 索引，支持拼音全拼与首字母搜索。',
        settings.quickSearchFilesEnabled !== false,
      ),
      !isMac && toggleRow('explorerTypeToSearchEnabled', '资源管理器内直接打字筛选', '在文件资源管理器列表区直接敲字母或拼音筛选当前目录。', settings.explorerTypeToSearchEnabled !== false),
      !isMac && toggleRow('quickSwitchEnabled', '打开/保存对话框快速跳转（Ctrl+G）', '在系统文件对话框按 Ctrl+G 选择跳转目录，Ctrl+Shift+G 直跳最近资源管理器。', settings.quickSwitchEnabled !== false),
      toggleRow('fileSearchExcludeNoise', '自动排除系统缓存与依赖目录', isMac ? '默认过滤 Library/Caches、.Trash、node_modules、.git 对象等噪声路径。' : '默认过滤 WinSxS、Temp、回收站、node_modules、.git 对象等噪声路径。', settings.fileSearchExcludeNoise !== false),
    ),
    h('div', { className: 'settings-ev-row full' },
      !isMac && field('everythingInstance', 'Everything 实例名（可选）', {
        value: settings.everythingInstance || '',
        placeholder: '留空自动识别 1.4 / 1.5a',
      }),
      h('div', { className: 'field' },
        h('label', {}, '索引与连接状态'),
        h('div', { className: 'actions settings-index-status' },
          h('span', { className: 'settings-status-pair' }, appCountSpan, refreshAppsBtn),
          h('span', { className: 'settings-status-pair' }, evBadge, !isMac && evActionBtn, detectEvBtn),
        ),
      ),
    ),
    evIndexPanel,
    dirRuleField('fileSearchPriorityDirs', '优先目录（搜索与快速跳转优先展示）', settings.fileSearchPriorityDirs, { allowRestoreDefaults: true }),
    dirRuleField('fileSearchExcludeDirs', '自定义排除目录', settings.fileSearchExcludeDirs)),
  group('审计保留', numbers('auditRetentionDays', '保留天数', 1, 3650), numbers('auditMaxEntries', '最多保留条数', 10, 500000))];
}

async function settingsView(ctx) {
  let [settings, runtime] = await Promise.all([
    ctx.call('settings.get'),
    ctx.call('settings.runtime').catch(() => ({})),
  ]);
  if (ctx.active()) applyAppearance(settings);
  const arrayKeys = new Set(['fileSearchPriorityDirs', 'fileSearchExcludeDirs']);
  const allKeys = ['theme', 'glass', 'glassTransparency', 'font', 'hotkey', 'quickSearchHotkey', 'quickSearchHotkey2', 'fontSize', 'lineHeight',
    'auditRetentionDays', 'auditMaxEntries', 'autostart', 'startMinimized', 'minimizeToTray', 'closeToTray',
    'quickSearchAppsEnabled', 'quickSearchFilesEnabled', 'everythingInstance',
    'explorerTypeToSearchEnabled', 'quickSwitchEnabled', 'fileSearchExcludeNoise',
    'fileSearchPriorityDirs', 'fileSearchExcludeDirs'];
  const paletteInputs = ['theme', 'glass', 'glassTransparency'];
  const statusText = h('span', { className: 'settings-save-status muted' }, '所有设置均已保存');
  const discardBtn = button('放弃修改', () => {
    applyAppearance(settings);
    void ctx.reload();
  });
  discardBtn.hidden = true;
  const submitBtn = h('button', { type: 'submit', className: 'primary' }, '保存设置');
  const saveBar = h('div', { className: 'settings-save-bar' },
    statusText,
    h('div', { className: 'actions' }, discardBtn, submitBtn),
  );
  const form = h('form', { autocomplete: 'off' }, settingsFields(settings, runtime, ctx), saveBar);
  const collectPatch = () => {
    const data = new FormData(form);
    return Object.fromEntries(allKeys.map((key) => {
      const input = form.elements.namedItem(key);
      if (!input) return [key, settings[key]];
      if (arrayKeys.has(key)) {
        try {
          const parsed = JSON.parse(input?.value || '[]');
          return [key, Array.isArray(parsed) ? parsed : []];
        } catch {
          return [key, []];
        }
      }
      if (input.type === 'checkbox') return [key, checked(data, key)];
      const value = 'valueAsNumber' in input && (input.type === 'number' || input.type === 'range') ? input.valueAsNumber : valueOf(data, key);
      return [key, value];
    }));
  };
  const syncDirty = () => {
    const patch = collectPatch();
    const dirty = allKeys.some((key) => {
      const a = patch[key];
      const b = settings[key];
      if (arrayKeys.has(key)) return JSON.stringify(a || []) !== JSON.stringify(b || []);
      if (typeof a === 'number' && typeof b === 'number') return !Number.isFinite(a) || Math.abs(a - b) > 1e-6;
      return String(a ?? '') !== String(b ?? '');
    });
    saveBar.classList.toggle('is-dirty', dirty);
    discardBtn.hidden = !dirty;
    submitBtn.disabled = !dirty;
    statusText.textContent = dirty ? '有未保存的设置修改，切离本页前请记得保存' : '所有设置均已保存';
  };
  let previewRAF = 0;
  let dirtyTimer = null;
  const preview = () => {
    const inputs = form.elements;
    applyPalette({ theme: inputs.namedItem('theme').value, glass: inputs.namedItem('glass').valueAsNumber,
      glassTransparency: inputs.namedItem('glassTransparency').valueAsNumber });
  };
  const schedulePreview = () => {
    if (previewRAF) return;
    previewRAF = requestAnimationFrame(() => {
      previewRAF = 0;
      preview();
    });
  };
  const scheduleSyncDirty = () => {
    clearTimeout(dirtyTimer);
    dirtyTimer = setTimeout(syncDirty, 70);
  };
  form.addEventListener('input', ({ target }) => {
    if (paletteInputs.includes(target.name)) schedulePreview();
    scheduleSyncDirty();
  });
  form.addEventListener('change', ({ target }) => {
    if (paletteInputs.includes(target.name)) preview();
    clearTimeout(dirtyTimer);
    syncDirty();
  });
  form.addEventListener('submit', (event) => {
    event.preventDefault();
    const patch = collectPatch();
    void ctx.run(async () => {
      settings = await ctx.call('settings.save', { patch });
      applyAppearance(settings);
      syncDirty();
      return settings;
    }, { reload: true, success: '设置已保存。' });
  });
  syncDirty();
  return { sections: [form], restoreAppearance: () => applyPalette(settings) };
}

function formatUpdateBytes(bytes) {
  const n = Number(bytes);
  if (!Number.isFinite(n) || n <= 0) return '0 B';
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(2)} MB`;
}

async function aboutView(ctx) {
  let state = await ctx.call('update.status');
  if (state?.platform) setPlatform(state.platform);
  window.dispatchEvent(new CustomEvent('envdock:update-state', { detail: state }));

  let pollTimer = null;
  const stopPoll = () => {
    if (pollTimer) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
  };

  const platLabel = state.platform === 'darwin' ? 'macOS' : (state.platform || 'windows');
  const versionPills = [
    h('span', { className: 'about-pill is-version mono' }, `v${state.currentVersion || '0.4.0'}`),
    h('span', { className: 'about-pill mono' }, `${platLabel}/${state.arch || 'amd64'}`),
    h('span', { className: 'about-pill' }, `${state.license || 'MIT'} 开源协议`),
  ];
  if (state.gitCommit) {
    versionPills.push(h('span', { className: 'about-pill mono' }, state.gitCommit));
  }

  const openGitHub = (target) => {
    void ctx.run(() => ctx.call('update.openURL', { target }));
  };

  const heroPanel = h('section', { className: 'panel about-hero-panel', 'aria-label': '软件信息' },
    h('div', { className: 'section-body about-hero' },
      h('div', { className: 'about-brand' },
        h('div', { className: 'brand-mark about-brand-mark', 'aria-hidden': 'true' },
          h('img', { src: './envdock.svg', width: 54, height: 54, alt: '' }),
        ),
        h('div', { className: 'about-brand-copy' },
          h('h3', {}, '环境坞 · EnvDock'),
          h('p', { className: 'muted' }, '面向本地开发与 AI 协作的开源跨平台工作台'),
          h('div', { className: 'about-pills' }, versionPills),
        ),
      ),
      h('div', { className: 'actions' },
        button('GitHub 仓库', () => openGitHub('repo')),
        button('发行版本', () => openGitHub('releases')),
        button('反馈问题', () => openGitHub('issues')),
      ),
    ),
  );

  const statusBadge = h('span', { className: 'audit-badge' });
  const statusDetail = h('span', { className: 'muted' });
  const errorBox = h('div', { className: 'feedback', 'data-state': 'error', role: 'alert', hidden: true });
  const progressFill = h('div', { className: 'update-progress-fill' });
  const progressText = h('span', { className: 'muted mono' });
  const progressWrap = h('div', { className: 'update-progress', hidden: true },
    h('div', { className: 'update-progress-track' }, progressFill),
    progressText,
  );
  const actionRow = h('div', { className: 'actions' });
  const notesPanel = h('div', { className: 'update-notes', hidden: true });

  const autoToggle = toggleRow(
    'autoCheckUpdates',
    '自动检测更新',
    '启动及后台定时通过 GitHub Releases 检查新版本。',
    state.autoCheckUpdates !== false,
  );
  const autoInput = autoToggle.querySelector('input');
  autoInput.addEventListener('change', () => {
    const enabled = autoInput.checked;
    autoInput.disabled = true;
    void ctx.run(async () => {
      state = await ctx.call('update.setAutoCheck', { enabled });
      renderUpdate();
      return state;
    }, {
      concurrent: true,
      success: enabled ? '已开启自动检测更新。' : '已关闭自动检测更新。',
    }).then((res) => {
      if (!res) autoInput.checked = !enabled;
    }).finally(() => {
      autoInput.disabled = false;
    });
  });

  const stripReleaseNotesNoise = (raw) => {
    let text = String(raw || '').replace(/\r\n/g, '\n');
    text = text.replace(/<!--\s*sha256:[^->]*:start\s*-->[\s\S]*?<!--\s*sha256:[^->]*:end\s*-->/gi, '');
    text = text.replace(/<!--[\s\S]*?-->/g, '');
    text = text.replace(/^\uFEFF?\s*(?:#{1,3}\s+|\*\*)?(?:EnvDock\s+)?v?\d+\.\d+[^\n]*\n+/i, '');
    const lines = text.split('\n');
    const kept = [];
    let skipLevel = 0;
    for (const line of lines) {
      const m = /^\s*(#{1,6})\s+(.+?)\s*$/.exec(line);
      if (m) {
        const level = m[1].length;
        const title = m[2].trim();
        if (skipLevel > 0 && level <= skipLevel) skipLevel = 0;
        if (skipLevel === 0 && /sha[- ]?256|校验值|校验和|checksums?|^安装与更新$|^安装说明$|^installation\b/i.test(title)) {
          skipLevel = level;
          continue;
        }
      }
      if (skipLevel > 0) continue;
      if (/^\s*(?:[-*]\s+)?(?:`?[0-9a-f]{64}`?\s+\S+|\S[^\n]*[:：]\s*`?[0-9a-f]{64}`?)\s*$/i.test(line)) continue;
      if (/^\s*(?:\*\*)?full\s+changelog(?:\*\*)?\s*[:：]\s*https?:\/\/\S+\s*$/i.test(line)) continue;
      kept.push(line);
    }
    return kept.join('\n').replace(/\n{3,}/g, '\n\n').trim();
  };

  const schedulePoll = () => {
    stopPoll();
    if (!ctx.active() || state.status !== 'downloading') return;
    pollTimer = setTimeout(async () => {
      if (!ctx.active()) {
        stopPoll();
        return;
      }
      try {
        state = await ctx.call('update.status');
        if (!ctx.active()) return;
        renderUpdate();
        if (state.status === 'downloading') {
          schedulePoll();
        } else if (state.status === 'installing') {
          ctx.notify(`v${state.latestVersion} 已校验完成，正在自动安装并重启…`);
        } else if (state.status === 'downloaded') {
          if (state.error) {
            ctx.notify(state.error, true);
          } else {
            ctx.notify(`v${state.latestVersion} 安装包已下载并校验完成，点击「立即安装并重启」完成升级。`);
          }
        } else if (state.status === 'error' && state.error) {
          ctx.notify(state.error, true);
        }
      } catch {
        stopPoll();
      }
    }, 350);
  };

  const checkBtn = button('检查更新', () => {
    void ctx.run(async () => {
      state = { ...state, status: 'checking', error: '' };
      renderUpdate();
      state = await ctx.call('update.check');
      renderUpdate();
      return state;
    }, {
      success: (st) => {
        if (!st) return '';
        if (st.hasUpdate) return `发现新版本 v${st.latestVersion}。`;
        return `当前 v${st.currentVersion} 已是最新版本。`;
      },
    }).catch(() => {}).finally(() => {
      void ctx.call('update.status').then((fresh) => {
        if (ctx.active()) {
          state = fresh;
          renderUpdate();
        }
      }).catch(() => {});
    });
  });

  const downloadBtn = button('立即更新并重启', () => {
    void ctx.run(async () => {
      state = await ctx.call('update.download', { autoInstall: true });
      renderUpdate();
      if (state.status === 'downloading') {
        schedulePoll();
      } else if (state.status === 'installing') {
        ctx.notify('正在启动安装程序，EnvDock 即将退出并自动重启…');
      }
      return state;
    }, { concurrent: true });
  }, 'primary');

  const cancelDownloadBtn = button('取消下载', () => {
    stopPoll();
    void ctx.run(async () => {
      state = await ctx.call('update.cancelDownload');
      renderUpdate();
      return state;
    }, { concurrent: true, success: '已取消下载。' });
  });

  const installBtn = button('立即安装并重启', () => {
    void ctx.run(async () => {
      state = await ctx.call('update.install');
      renderUpdate();
      return state;
    }, { success: '正在启动安装程序，EnvDock 即将退出并自动重启…' });
  }, 'primary');

  const githubReleaseBtn = button('前往 GitHub 查看', () => openGitHub('latest'));

  function renderUpdate() {
    window.dispatchEvent(new CustomEvent('envdock:update-state', { detail: state }));
    autoInput.checked = state.autoCheckUpdates !== false;

    const checkedText = state.checkedAt ? `上次检查：${formatSyncTime(state.checkedAt)}` : '尚未检查';
    const sizeText = state.assetSize > 0 ? `安装包：${formatUpdateBytes(state.assetSize)}` : '';
    const verifiedText = state.verifiedSHA256 ? 'SHA-256 已校验' : '';

    const metaParts = [];
    if (state.status === 'checking') {
      statusBadge.className = 'audit-badge audit-badge-warn';
      statusBadge.textContent = '正在检查 GitHub 更新…';
    } else if (state.status === 'downloading') {
      statusBadge.className = 'audit-badge audit-badge-warn';
      statusBadge.textContent = `正在下载 v${state.latestVersion}`;
    } else if (state.status === 'downloaded') {
      statusBadge.className = 'audit-badge audit-badge-ok';
      statusBadge.textContent = `v${state.latestVersion} 已就绪`;
    } else if (state.status === 'installing') {
      statusBadge.className = 'audit-badge audit-badge-warn';
      statusBadge.textContent = '正在安装并重启…';
    } else if (state.status === 'error') {
      statusBadge.className = 'audit-badge audit-badge-err';
      statusBadge.textContent = '更新异常';
    } else if (state.hasUpdate) {
      statusBadge.className = 'audit-badge audit-badge-warn';
      statusBadge.textContent = `发现新版本 v${state.latestVersion}`;
    } else if (state.status === 'up-to-date') {
      statusBadge.className = 'audit-badge audit-badge-ok';
      statusBadge.textContent = '已是最新版本';
    } else {
      statusBadge.className = 'audit-badge';
      statusBadge.textContent = `当前 v${state.currentVersion || '0.4.0'}`;
    }

    metaParts.push(checkedText);
    if (state.hasUpdate && sizeText) metaParts.push(sizeText);
    if (verifiedText) metaParts.push(verifiedText);
    statusDetail.textContent = metaParts.join(' · ');

    if ((state.status === 'error' || state.status === 'downloaded') && state.error) {
      errorBox.textContent = state.error;
      errorBox.hidden = false;
    } else {
      errorBox.hidden = true;
      errorBox.textContent = '';
    }

    if (state.status === 'downloading' || state.status === 'downloaded') {
      const pct = Math.min(100, Math.max(0, Number(state.progress) || 0));
      progressFill.style.width = `${pct}%`;
      const total = state.totalBytes || state.assetSize || 0;
      progressText.textContent = total > 0
        ? `${formatUpdateBytes(state.downloadedBytes)} / ${formatUpdateBytes(total)} · ${pct}%`
        : `${formatUpdateBytes(state.downloadedBytes)}`;
      progressWrap.hidden = false;
    } else {
      progressWrap.hidden = true;
    }

    checkBtn.disabled = state.status === 'checking' || state.status === 'downloading' || state.status === 'installing';
    installBtn.disabled = state.status === 'installing';
    const isPrimaryCheck = !state.hasUpdate && state.status !== 'downloaded' && state.status !== 'downloading' && state.status !== 'installing';
    checkBtn.className = isPrimaryCheck ? 'primary' : '';

    const btns = [];
    if (state.status === 'downloading') {
      btns.push(cancelDownloadBtn, githubReleaseBtn);
    } else if (state.status === 'downloaded') {
      btns.push(installBtn, checkBtn, githubReleaseBtn);
    } else if (state.status === 'installing') {
      btns.push(installBtn);
    } else if (state.hasUpdate) {
      if (state.assetURL) btns.push(downloadBtn);
      btns.push(checkBtn, githubReleaseBtn);
    } else {
      btns.push(checkBtn);
    }
    actionRow.replaceChildren(...btns);

    const cleanedNotes = state.releaseNotes ? stripReleaseNotesNoise(state.releaseNotes) : '';
    if (cleanedNotes) {
      const notesKey = `${state.latestVersion || ''}|${state.publishedAt || ''}|${cleanedNotes}`;
      if (notesPanel.dataset.renderedKey !== notesKey) {
        notesPanel.dataset.renderedKey = notesKey;
        const pubText = state.publishedAt ? `发布于 ${formatSyncTime(state.publishedAt)}` : '';
        const heading = state.latestVersion ? `最新发行说明 · v${state.latestVersion}` : '版本说明';
        const mdBody = renderMarkdownDOM(cleanedNotes, {
          onOpenURL: (url) => { void ctx.call('quick.openURL', { url }).catch(() => {}); },
        });
        notesPanel.replaceChildren(
          h('div', { className: 'update-notes-head' },
            h('strong', {}, heading),
            pubText ? h('span', { className: 'muted' }, pubText) : null,
          ),
          h('div', { className: 'update-notes-body' }, mdBody),
        );
      }
      notesPanel.hidden = false;
    } else {
      notesPanel.dataset.renderedKey = '';
      notesPanel.hidden = true;
      notesPanel.replaceChildren();
    }
  }

  renderUpdate();
  if (state.status === 'downloading') schedulePoll();

  const updatePanel = panel('软件更新', h('div', { className: 'section-body update-card' },
    h('div', { className: 'update-status-head' },
      h('div', { className: 'update-status-line' }, statusBadge, statusDetail),
      actionRow,
    ),
    errorBox,
    progressWrap,
    autoToggle,
    notesPanel,
  ));
  updatePanel.classList.add('about-update-panel');

  return {
    sections: [h('div', { className: 'about-stack' }, heroPanel, updatePanel)],
    restoreAppearance: stopPoll,
  };
}

export const workspacePages = {
  favorite: { list: true, title: '收藏', description: '按分组和标签整理常用网页，支持卡片浏览、自动图标、多浏览器导入与实时同步。', render: favoriteView },
  mcp: { title: 'MCP', description: '复制连接配置，仅用于受信任的本机客户端。', render: mcpView },
  audit: { list: true, title: '审计日志', description: '查看、筛选和导出 MCP 调用记录；保留期限在设置中调整。', render: auditView },
  backup: { title: '备份与同步', description: 'WebDAV 云同步与本地加密备份。', render: backupView },
  settings: { title: '设置', description: '调整外观、Windows 托盘行为和审计保留规则。', render: settingsView },
  about: { title: '关于', description: '版本信息、开源仓库与 GitHub 自动更新。', render: aboutView },
};
