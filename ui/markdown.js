// Pure-DOM Markdown renderer (zero innerHTML on untrusted text) with inline Mermaid hook.

function el(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined && text !== null) node.textContent = String(text);
  return node;
}

function isSafeHttpURL(raw) {
  const s = String(raw || '').trim();
  if (!/^https?:\/\/[^\s]+$/i.test(s)) return '';
  return s;
}

const AUTOLINK_RE = /https?:\/\/[^\s<>()]+/iy;

function appendInline(parent, text, opts) {
  const s = String(text || '');
  let i = 0;
  let buf = '';

  const flush = () => {
    if (buf) {
      parent.append(document.createTextNode(buf));
      buf = '';
    }
  };

  while (i < s.length) {
    const ch = s[i];

    // Backslash escape for ASCII punctuation
    if (ch === '\\' && i + 1 < s.length && /[\\`*_{}[\]()#+\-.!|~>]/.test(s[i + 1])) {
      buf += s[i + 1];
      i += 2;
      continue;
    }

    // Inline code span: `...` or ``...``
    if (ch === '`') {
      let tickLen = 1;
      while (i + tickLen < s.length && s[i + tickLen] === '`') tickLen++;
      const closer = '`'.repeat(tickLen);
      const end = s.indexOf(closer, i + tickLen);
      if (end !== -1) {
        flush();
        let codeText = s.slice(i + tickLen, end);
        if (codeText.length >= 2 && codeText.startsWith(' ') && codeText.endsWith(' ') && codeText.trim()) {
          codeText = codeText.slice(1, -1);
        }
        parent.append(el('code', 'md-inline-code', codeText));
        i = end + tickLen;
        continue;
      }
    }

    // Image: ![alt](src) -> safe offline chip (never triggers remote network load)
    if (ch === '!' && s[i + 1] === '[') {
      const altEnd = s.indexOf(']', i + 2);
      if (altEnd !== -1 && s[altEnd + 1] === '(') {
        const urlEnd = findMatchingParen(s, altEnd + 1);
        if (urlEnd !== -1) {
          flush();
          const alt = s.slice(i + 2, altEnd).trim() || '图片';
          const chip = el('span', 'md-img-chip', `🖼 ${alt}`);
          chip.title = s.slice(altEnd + 2, urlEnd).trim();
          parent.append(chip);
          i = urlEnd + 1;
          continue;
        }
      }
    }

    // Link: [label](url)
    if (ch === '[') {
      const labelEnd = findBracketEnd(s, i);
      if (labelEnd !== -1 && s[labelEnd + 1] === '(') {
        const urlEnd = findMatchingParen(s, labelEnd + 1);
        if (urlEnd !== -1) {
          flush();
          const label = s.slice(i + 1, labelEnd);
          const rawTarget = s.slice(labelEnd + 2, urlEnd).trim();
          const urlPart = rawTarget.replace(/^<([^>]+)>$/, '$1').split(/\s+/)[0] || '';
          const safeURL = isSafeHttpURL(urlPart);
          if (safeURL && typeof opts?.onOpenURL === 'function') {
            const btn = el('button', 'md-link');
            btn.type = 'button';
            btn.title = safeURL;
            appendInline(btn, label || safeURL, opts);
            btn.addEventListener('click', (e) => {
              e.stopPropagation();
              opts.onOpenURL(safeURL);
            });
            parent.append(btn);
          } else {
            const span = el('span', 'md-link-plain');
            span.title = urlPart;
            appendInline(span, label || urlPart, opts);
            parent.append(span);
          }
          i = urlEnd + 1;
          continue;
        }
      }
    }

    // Bold + Italic: ***...***
    if (s.startsWith('***', i) && s[i + 3] && !/\s/.test(s[i + 3])) {
      const end = s.indexOf('***', i + 3);
      if (end > i + 3) {
        flush();
        const strong = el('strong');
        const em = el('em');
        appendInline(em, s.slice(i + 3, end), opts);
        strong.append(em);
        parent.append(strong);
        i = end + 3;
        continue;
      }
    }

    // Bold: **...** or __...__
    if ((s.startsWith('**', i) || s.startsWith('__', i)) && s[i + 2] && !/\s/.test(s[i + 2])) {
      const marker = s.slice(i, i + 2);
      const end = s.indexOf(marker, i + 2);
      if (end > i + 2 && !/\s/.test(s[end - 1])) {
        flush();
        const strong = el('strong');
        appendInline(strong, s.slice(i + 2, end), opts);
        parent.append(strong);
        i = end + 2;
        continue;
      }
    }

    // Strikethrough: ~~...~~
    if (s.startsWith('~~', i) && s[i + 2] && !/\s/.test(s[i + 2])) {
      const end = s.indexOf('~~', i + 2);
      if (end > i + 2) {
        flush();
        const del = el('del');
        appendInline(del, s.slice(i + 2, end), opts);
        parent.append(del);
        i = end + 2;
        continue;
      }
    }

    // Italic: *...* (avoid breaking snake_case words for _)
    if (ch === '*' && s[i + 1] && s[i + 1] !== '*' && !/\s/.test(s[i + 1])) {
      const end = findSingleDelimiter(s, '*', i + 1);
      if (end > i + 1 && !/\s/.test(s[end - 1])) {
        flush();
        const em = el('em');
        appendInline(em, s.slice(i + 1, end), opts);
        parent.append(em);
        i = end + 1;
        continue;
      }
    }
    if (ch === '_' && (i === 0 || !/[A-Za-z0-9]/.test(s[i - 1])) && s[i + 1] && s[i + 1] !== '_' && !/\s/.test(s[i + 1])) {
      const end = findSingleDelimiter(s, '_', i + 1);
      if (end > i + 1 && !/\s/.test(s[end - 1]) && (end + 1 >= s.length || !/[A-Za-z0-9]/.test(s[end + 1]))) {
        flush();
        const em = el('em');
        appendInline(em, s.slice(i + 1, end), opts);
        parent.append(em);
        i = end + 1;
        continue;
      }
    }

    // Autolink bare http(s)://... (sticky regex avoids O(L^2) string slicing)
    if (ch === 'h' || ch === 'H') {
      AUTOLINK_RE.lastIndex = i;
      const m = AUTOLINK_RE.exec(s);
      if (m) {
        const rawUrl = m[0].replace(/[.,;:!?]+$/, '');
        const safeURL = isSafeHttpURL(rawUrl);
        if (safeURL && typeof opts?.onOpenURL === 'function') {
          flush();
          const btn = el('button', 'md-link', safeURL);
          btn.type = 'button';
          btn.title = safeURL;
          btn.addEventListener('click', (e) => {
            e.stopPropagation();
            opts.onOpenURL(safeURL);
          });
          parent.append(btn);
          i += rawUrl.length;
          continue;
        }
      }
    }

    buf += ch;
    i++;
  }
  flush();
}

function findBracketEnd(s, startIdx) {
  let depth = 0;
  for (let i = startIdx; i < s.length; i++) {
    if (s[i] === '\\') { i++; continue; }
    if (s[i] === '[') depth++;
    else if (s[i] === ']') {
      depth--;
      if (depth === 0) return i;
    }
  }
  return -1;
}

function findMatchingParen(s, startIdx) {
  let depth = 0;
  for (let i = startIdx; i < s.length; i++) {
    if (s[i] === '\\') { i++; continue; }
    if (s[i] === '(') depth++;
    else if (s[i] === ')') {
      depth--;
      if (depth === 0) return i;
    }
  }
  return -1;
}

function findSingleDelimiter(s, delim, startIdx) {
  for (let i = startIdx; i < s.length; i++) {
    if (s[i] === '\\') { i++; continue; }
    if (s[i] === '`') {
      const next = s.indexOf('`', i + 1);
      if (next !== -1) { i = next; continue; }
    }
    if (s[i] === delim && s[i + 1] !== delim && s[i - 1] !== delim) {
      return i;
    }
  }
  return -1;
}

function splitTableCells(line) {
  let trimmed = line.trim();
  if (trimmed.startsWith('|')) trimmed = trimmed.slice(1);
  if (trimmed.endsWith('|') && !trimmed.endsWith('\\|')) trimmed = trimmed.slice(0, -1);
  const cells = [];
  let cur = '';
  let inCode = false;
  for (let i = 0; i < trimmed.length; i++) {
    const ch = trimmed[i];
    if (ch === '\\' && trimmed[i + 1] === '|') {
      cur += '|';
      i++;
      continue;
    }
    if (ch === '`') {
      inCode = !inCode;
      cur += ch;
      continue;
    }
    if (ch === '|' && !inCode) {
      cells.push(cur.trim());
      cur = '';
      continue;
    }
    cur += ch;
  }
  cells.push(cur.trim());
  return cells;
}

function parseTableAlignRow(line) {
  const trimmed = line.trim();
  if (!trimmed.includes('-')) return null;
  const cells = splitTableCells(trimmed);
  if (!cells.length) return null;
  const aligns = [];
  for (const c of cells) {
    if (!/^:?-{2,}:?$/.test(c)) return null;
    if (c.startsWith(':') && c.endsWith(':')) aligns.push('center');
    else if (c.endsWith(':')) aligns.push('right');
    else aligns.push('left');
  }
  return aligns;
}

function isHorizontalRule(line) {
  const t = line.trim();
  return /^(?:(?:\*\s*){3,}|(?:-\s*){3,}|(?:_\s*){3,})$/.test(t);
}

function parseFenceOpen(line) {
  const m = line.match(/^\s{0,3}(`{3,}|~{3,})\s*([^\s`~]*)(.*)$/);
  if (!m) return null;
  return {
    char: m[1][0],
    len: m[1].length,
    lang: (m[2] || '').trim().toLowerCase(),
  };
}

function isFenceClose(line, fence) {
  const t = line.trim();
  if (t.length < fence.len || t[0] !== fence.char) return false;
  for (let i = 0; i < t.length; i++) {
    if (t[i] !== fence.char) return false;
  }
  return true;
}

function matchListItem(line) {
  const ul = line.match(/^(\s*)([-*+])\s+(.*)$/);
  if (ul) {
    return { indent: ul[1].replace(/\t/g, '  ').length, ordered: false, content: ul[3] };
  }
  const ol = line.match(/^(\s*)(\d{1,4})[.)]\s+(.*)$/);
  if (ol) {
    return { indent: ol[1].replace(/\t/g, '  ').length, ordered: true, start: Number(ol[2]), content: ol[3] };
  }
  return null;
}

function isBlockStart(lines, idx) {
  const line = lines[idx];
  if (!line || !line.trim()) return true;
  if (/^\s{0,3}#{1,6}\s+/.test(line)) return true;
  if (parseFenceOpen(line)) return true;
  if (/^\s{0,3}>\s?/.test(line)) return true;
  if (isHorizontalRule(line)) return true;
  if (matchListItem(line)) return true;
  if (line.includes('|') && idx + 1 < lines.length && parseTableAlignRow(lines[idx + 1])) return true;
  return false;
}

function parseFrontmatter(lines) {
  if (lines.length < 3 || lines[0].trim() !== '---') return null;
  const pairs = [];
  for (let i = 1; i < Math.min(lines.length, 32); i++) {
    const t = lines[i].trim();
    if (t === '---' || t === '...') {
      return { endIdx: i + 1, pairs };
    }
    const kv = lines[i].match(/^([A-Za-z0-9_\u4e00-\u9fff-]+)\s*:\s*(.*)$/);
    if (kv) {
      const val = kv[2].trim().replace(/^["']|["']$/g, '');
      if (val) pairs.push([kv[1].trim(), val]);
    }
  }
  return null;
}

function renderBlocks(container, lines, opts) {
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];

    // Blank lines
    if (!line.trim()) {
      i++;
      continue;
    }

    // Fenced code block (including inline Mermaid!)
    const fence = parseFenceOpen(line);
    if (fence) {
      const codeLines = [];
      i++;
      while (i < lines.length && !isFenceClose(lines[i], fence)) {
        codeLines.push(lines[i]);
        i++;
      }
      if (i < lines.length) i++;
      const code = codeLines.join('\n').replace(/\n+$/, '');
      if (fence.lang === 'mermaid') {
        const holder = el('div', 'md-mermaid-slot');
        holder.append(el('div', 'detail-preview-note', '正在渲染 Mermaid 图…'));
        container.append(holder);
        if (typeof opts?.onMermaidBlock === 'function') {
          opts.onMermaidBlock(code.trim(), holder);
        } else {
          const pre = el('pre', 'md-code-pre');
          pre.append(el('code', '', code));
          holder.replaceChildren(pre);
        }
      } else {
        const wrap = el('div', 'md-code-block');
        if (fence.lang) {
          wrap.append(el('div', 'md-code-lang', fence.lang));
        }
        const pre = el('pre', 'md-code-pre');
        pre.append(el('code', '', code));
        wrap.append(pre);
        container.append(wrap);
      }
      continue;
    }

    // Heading: # .. ######
    const headingMatch = line.match(/^\s{0,3}(#{1,6})\s+(.*?)(?:\s+#+\s*)?$/);
    if (headingMatch) {
      const level = headingMatch[1].length;
      const hNode = el(`h${level}`, `md-h md-h${level}`);
      appendInline(hNode, headingMatch[2].trim(), opts);
      container.append(hNode);
      i++;
      continue;
    }

    // Horizontal rule
    if (isHorizontalRule(line)) {
      container.append(el('hr', 'md-hr'));
      i++;
      continue;
    }

    // GFM Table
    if (line.includes('|') && i + 1 < lines.length) {
      const aligns = parseTableAlignRow(lines[i + 1]);
      if (aligns) {
        const headers = splitTableCells(line);
        const tableWrap = el('div', 'md-table-wrap');
        const table = el('table', 'md-table');
        const thead = el('thead');
        const headRow = el('tr');
        const colCount = Math.max(headers.length, aligns.length);
        for (let c = 0; c < colCount; c++) {
          const th = el('th');
          if (aligns[c]) th.style.textAlign = aligns[c];
          appendInline(th, headers[c] || '', opts);
          headRow.append(th);
        }
        thead.append(headRow);
        table.append(thead);

        const tbody = el('tbody');
        i += 2;
        while (i < lines.length && lines[i].trim() && lines[i].includes('|') && !parseFenceOpen(lines[i])) {
          const rowCells = splitTableCells(lines[i]);
          const tr = el('tr');
          for (let c = 0; c < colCount; c++) {
            const td = el('td');
            if (aligns[c]) td.style.textAlign = aligns[c];
            appendInline(td, rowCells[c] || '', opts);
            tr.append(td);
          }
          tbody.append(tr);
          i++;
        }
        table.append(tbody);
        tableWrap.append(table);
        container.append(tableWrap);
        continue;
      }
    }

    // Blockquote
    if (/^\s{0,3}>\s?/.test(line)) {
      const quoteLines = [];
      while (i < lines.length && (/^\s{0,3}>\s?/.test(lines[i]) || (lines[i].trim() && quoteLines.length && !isBlockStart(lines, i)))) {
        quoteLines.push(lines[i].replace(/^\s{0,3}>\s?/, ''));
        i++;
      }
      const bq = el('blockquote', 'md-quote');
      renderBlocks(bq, quoteLines, opts);
      container.append(bq);
      continue;
    }

    // Lists (unordered / ordered / task checklist, with indentation nesting)
    const firstItem = matchListItem(line);
    if (firstItem) {
      const listItems = [];
      while (i < lines.length) {
        const item = matchListItem(lines[i]);
        if (item) {
          listItems.push(item);
          i++;
          continue;
        }
        if (!lines[i].trim()) {
          // Allow single blank line between list items of the same list
          if (i + 1 < lines.length && matchListItem(lines[i + 1])) {
            i++;
            continue;
          }
          break;
        }
        // Continuation indented line
        if (/^\s{2,}/.test(lines[i]) && listItems.length > 0) {
          listItems[listItems.length - 1].content += ` ${lines[i].trim()}`;
          i++;
          continue;
        }
        break;
      }

      const rootStack = [];
      const makeListEl = (item) => {
        const tag = item.ordered ? 'ol' : 'ul';
        const listEl = el(tag, item.ordered ? 'md-list md-ol' : 'md-list md-ul');
        if (item.ordered && item.start && item.start !== 1) {
          listEl.start = item.start;
        }
        return listEl;
      };

      for (const item of listItems) {
        while (rootStack.length > 1 && item.indent < rootStack[rootStack.length - 1].indent) {
          rootStack.pop();
        }
        let top = rootStack[rootStack.length - 1];
        if (!top) {
          const listEl = makeListEl(item);
          container.append(listEl);
          top = { indent: item.indent, ordered: item.ordered, listEl, lastLi: null };
          rootStack.push(top);
        } else if (item.indent >= top.indent + 2 && top.lastLi) {
          const subEl = makeListEl(item);
          top.lastLi.append(subEl);
          top = { indent: item.indent, ordered: item.ordered, listEl: subEl, lastLi: null };
          rootStack.push(top);
        } else if (item.ordered !== top.ordered && rootStack.length === 1) {
          const listEl = makeListEl(item);
          container.append(listEl);
          rootStack[0] = { indent: item.indent, ordered: item.ordered, listEl, lastLi: null };
          top = rootStack[0];
        }

        const li = el('li', 'md-li');
        const taskMatch = !item.ordered ? item.content.match(/^\[([ xX])\]\s+(.*)$/) : null;
        if (taskMatch) {
          const checked = taskMatch[1].toLowerCase() === 'x';
          li.classList.add('md-task-item');
          if (checked) li.classList.add('is-done');
          const box = el('span', `md-task-box${checked ? ' checked' : ''}`, checked ? '✓' : '');
          box.setAttribute('aria-hidden', 'true');
          const txt = el('span', 'md-task-text');
          appendInline(txt, taskMatch[2], opts);
          li.append(box, txt);
        } else {
          appendInline(li, item.content, opts);
        }
        top.listEl.append(li);
        top.lastLi = li;
      }
      continue;
    }

    // Paragraph: collect contiguous non-block lines
    const paraLines = [];
    while (i < lines.length && lines[i].trim() && (paraLines.length === 0 || !isBlockStart(lines, i))) {
      paraLines.push(lines[i]);
      i++;
    }
    const p = el('p', 'md-p');
    paraLines.forEach((pLine, idx) => {
      if (idx > 0) p.append(document.createElement('br'));
      appendInline(p, pLine.trimEnd(), opts);
    });
    container.append(p);
  }
}

/**
 * Renders Markdown text into a safe pure-DOM container element.
 * @param {string} markdown
 * @param {{ onMermaidBlock?: (code: string, holder: HTMLElement) => void, onOpenURL?: (url: string) => void }} [opts]
 * @returns {HTMLElement}
 */
export function renderMarkdownDOM(markdown, opts = {}) {
  const root = el('div', 'md-doc');
  const raw = String(markdown || '').replace(/\r\n/g, '\n').replace(/\r/g, '\n');
  if (!raw.trim()) {
    root.append(el('div', 'detail-preview-note', '（空 Markdown 文件）'));
    return root;
  }

  let lines = raw.split('\n');
  const fm = parseFrontmatter(lines);
  if (fm) {
    lines = lines.slice(fm.endIdx);
    if (fm.pairs.length > 0) {
      const metaBar = el('div', 'md-frontmatter');
      for (const [k, v] of fm.pairs.slice(0, 6)) {
        const chip = el('span', 'md-fm-chip');
        chip.append(el('span', 'md-fm-key', `${k}:`), el('span', 'md-fm-val', v));
        metaBar.append(chip);
      }
      root.append(metaBar);
    }
  }

  renderBlocks(root, lines, opts);
  return root;
}
