// The main area: list and grid layouts, selection, keyboard, touch and
// dragging.

import { $, el, icon, fileIcon, hasThumbnail, formatSize, formatDate, kindOf, openMenu, menuOpen } from './ui.js';
import { state, app, keyOf, selectedItems, parentOf, nameOf, keep } from './state.js';
import { urls } from './api.js';
import * as actions from './actions.js';
import { dropped } from './upload.js';
import { isPicture, isSong } from './preview.js';

const content = () => $('content');
const touch = () => matchMedia('(pointer: coarse)').matches;
const inTrash = () => state.route.place === 'trash';

// --- Filtering and sorting ---

export const types = [
  ['', 'Any type'], ['folder', 'Folders'], ['image', 'Images'], ['video', 'Videos'], ['audio', 'Audio'],
  ['pdf', 'PDFs'], ['document', 'Documents'], ['sheet', 'Spreadsheets'], ['slides', 'Presentations'],
  ['archive', 'Archives'], ['code', 'Code'],
];
const day = 86_400_000;
export const periods = [['', 'Any time'], ['today', 'Today'], ['7', 'Last 7 days'], ['30', 'Last 30 days'], ['year', 'This year']];

function since(period) {
  const now = new Date();
  if (period === 'today') return new Date(now.getFullYear(), now.getMonth(), now.getDate());
  if (period === 'year') return new Date(now.getFullYear(), 0, 1);
  return new Date(now - Number(period) * day);
}

export const whenOf = (item) => item.deleted || item.modified;

const compare = {
  name: (a, b) => a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' }),
  modified: (a, b) => new Date(whenOf(a)) - new Date(whenOf(b)),
  size: (a, b) => a.size - b.size,
};

// Recent and trash have a natural order, newest first, which the server sends.
export const fixedOrder = () => state.route.place === 'recent';

function arrange() {
  const { type, when } = state.filter;
  const from = when && since(when);
  const shown = state.items.filter((item) =>
    (!type || kindOf(item) === type) && (!from || new Date(whenOf(item)) >= from));
  if (!fixedOrder()) {
    const by = compare[state.sort.by];
    const sign = state.sort.reverse ? -1 : 1;
    // Folders stay above files.
    shown.sort((a, b) => (b.dir - a.dir) || sign * by(a, b) || compare.name(a, b));
  }
  state.shown = shown;
  const keys = new Set(shown.map(keyOf));
  for (const key of state.selected) if (!keys.has(key)) state.selected.delete(key);
  if (!keys.has(state.cursor)) state.cursor = null;
}

export function sortBy(by) {
  state.sort = { by, reverse: state.sort.by === by ? !state.sort.reverse : by !== 'name' };
  keep('sort', state.sort.by);
  keep('reverse', state.sort.reverse ? 'yes' : '');
  app.render();
}

// --- Drawing ---

function thumbnail(item) {
  const box = el('div', { class: 'thumb' });
  if (!inTrash() && hasThumbnail(item)) {
    const img = el('img', { src: urls.thumb(item), alt: '', loading: 'lazy', decoding: 'async', draggable: 'false' });
    img.addEventListener('error', () => img.replaceWith(fileIcon(item, 'big')));
    box.append(img);
  } else {
    box.append(fileIcon(item, 'big'));
  }
  return box;
}

const folderName = (item) => {
  const folder = parentOf(item.path);
  return folder ? nameOf(folder) : 'My Drive';
};

function moreButton(item) {
  return el('button', {
    class: 'icon-button more', 'aria-label': `Actions for ${item.name}`, tabindex: '-1',
    onclick: (event) => {
      event.stopPropagation();
      if (touch() && !state.selected.size) {
        openMenu(actions.itemEntries([item]), event.currentTarget);
        return;
      }
      if (!state.selected.has(keyOf(item))) select([keyOf(item)]);
      openMenu(actions.itemEntries(selectedItems()), event.currentTarget);
    },
  }, icon('more'));
}

const starMark = (item) => (item.starred ? icon('star', 'star-mark') : null);

function listView() {
  const place = state.route.place;
  const showLocation = place !== 'drive';
  const dateLabel = place === 'trash' ? 'Date deleted' : 'Last modified';
  const column = (by, label, cls) => {
    const active = !fixedOrder() && state.sort.by === by;
    return el('div', { class: cls, role: 'columnheader' },
      el('button', { disabled: fixedOrder(), onclick: () => sortBy(by) },
        label, active ? icon(state.sort.reverse ? 'arrowDown' : 'up') : null));
  };
  const head = el('div', { class: 'row head-cells' + (showLocation ? ' with-location' : ''), role: 'row' },
    column('name', 'Name', 'c-name'),
    showLocation ? el('div', { class: 'c-where', role: 'columnheader', text: place === 'trash' ? 'Original location' : 'Location' }) : null,
    column('modified', dateLabel, 'c-date'),
    column('size', 'File size', 'c-size'),
    el('div', { class: 'c-more' }),
  );
  const rows = state.shown.map((item) => {
    const row = el('div', { class: 'row item' + (showLocation ? ' with-location' : ''), role: 'row' },
      el('div', { class: 'c-name', role: 'gridcell' },
        fileIcon(item),
        el('div', { class: 'name-block' },
          el('div', { class: 'name-line' }, el('span', { class: 'name', text: item.name }), starMark(item)),
          // Shown instead of the other columns on narrow screens.
          el('div', { class: 'sub', text: `${formatDate(whenOf(item))}${item.dir ? '' : ' · ' + formatSize(item.size)}` }),
        )),
      showLocation ? el('div', { class: 'c-where', role: 'gridcell' },
        inTrash() ? el('span', { text: folderName(item) })
          : el('button', {
            class: 'where', tabindex: '-1',
            onclick: (event) => { event.stopPropagation(); app.go('drive', parentOf(item.path), keyOf(item)); },
          }, icon('folder'), el('span', { text: folderName(item) }))) : null,
      el('div', { class: 'c-date', role: 'gridcell', text: formatDate(whenOf(item)) }),
      el('div', { class: 'c-size', role: 'gridcell', text: item.dir && !inTrash() ? '—' : formatSize(item.size) }),
      el('div', { class: 'c-more', role: 'gridcell' }, moreButton(item)),
    );
    return wire(row, item);
  });
  return el('div', { class: 'list', role: 'grid', 'aria-multiselectable': 'true' }, head, ...rows);
}

function gridView() {
  const folders = state.shown.filter((i) => i.dir);
  const files = state.shown.filter((i) => !i.dir);
  const section = (title, cls, items, build) => items.length ? [
    el('h3', { text: title }),
    el('div', { class: cls, role: 'row' }, ...items.map((item) => wire(build(item), item))),
  ] : [];
  return el('div', { class: 'cards', role: 'grid', 'aria-multiselectable': 'true' },
    ...section('Folders', 'folder-cards', folders, (item) =>
      el('div', { class: 'folder-card item', role: 'gridcell' },
        fileIcon(item), el('span', { class: 'name', text: item.name }), starMark(item), moreButton(item))),
    ...section('Files', 'file-cards', files, (item) =>
      el('div', { class: 'file-card item', role: 'gridcell' },
        el('div', { class: 'card-head' }, fileIcon(item), el('span', { class: 'name', text: item.name }), moreButton(item)),
        thumbnail(item),
        el('div', { class: 'card-foot' }, starMark(item), el('span', { text: `${formatDate(whenOf(item))} · ${formatSize(item.size)}` })))),
  );
}

const emptyTexts = {
  drive: ['folder', 'Drop files here', 'or use the “New” button.'],
  recent: ['clock', 'No recent files', 'Files you add or change appear here.'],
  starred: ['star', 'No starred items', 'Add stars to things you want to find quickly.'],
  trash: ['trash', 'Trash is empty', ''],
  search: ['search', 'No results', 'Try a different name.'],
};

export function render() {
  arrange();
  const focused = content().contains(document.activeElement);
  const items = $('items');
  items.replaceChildren(...(state.shown.length ? [state.view === 'grid' ? gridView() : listView()] : []));
  const filtered = state.items.length && !state.shown.length;
  const [iconName, title, text] = filtered
    ? ['search', 'Nothing matches the filters', 'Change or clear the filters above.']
    : emptyTexts[state.route.place];
  $('empty').hidden = state.shown.length > 0 || !$('loading').hidden;
  $('empty-icon').replaceChildren(icon(iconName));
  $('empty-title').textContent = title;
  $('empty-text').textContent = !filtered && state.route.place === 'drive' && touch() ? 'Tap + to add files.' : text;
  paintSelection();
  if (focused) focusCursor();
}

// --- Selection ---

const nodes = () => [...$('items').querySelectorAll('.item')];

export function paintSelection() {
  for (const node of nodes()) {
    const selected = state.selected.has(node.dataset.key);
    node.classList.toggle('selected', selected);
    node.setAttribute('aria-selected', String(selected));
    // Exactly one item is reached with the Tab key.
    node.tabIndex = node.dataset.key === (state.cursor ?? (state.shown[0] && keyOf(state.shown[0]))) ? 0 : -1;
  }
  content().classList.toggle('selecting', state.selected.size > 0);
  app.selectionChanged();
}

export function select(keys, cursor = keys.at(-1) ?? null) {
  state.selected = new Set(keys);
  state.cursor = cursor;
  state.anchor = cursor;
  paintSelection();
}

function toggle(key) {
  if (!state.selected.delete(key)) state.selected.add(key);
  state.cursor = state.anchor = key;
  paintSelection();
}

function range(to, add) {
  const keys = state.shown.map(keyOf);
  const a = keys.indexOf(state.anchor);
  const b = keys.indexOf(to);
  if (a < 0 || b < 0) return select([to]);
  const slice = keys.slice(Math.min(a, b), Math.max(a, b) + 1);
  state.selected = new Set(add ? [...state.selected, ...slice] : slice);
  state.cursor = to;
  paintSelection();
}

function focusCursor() {
  const node = nodes().find((n) => n.dataset.key === state.cursor) ?? nodes()[0];
  node?.focus({ preventScroll: true });
  node?.scrollIntoView({ block: 'nearest' });
}

// --- Mouse, touch and dragging on one item ---

let dragging = null; // items being dragged inside the page

function wire(node, item) {
  const key = keyOf(item);
  node.dataset.key = key;
  node.title = item.name;
  let held = 0;
  let longPressed = false;
  const release = () => clearTimeout(held);

  node.addEventListener('pointerdown', (event) => {
    longPressed = false;
    if (event.pointerType === 'mouse' || event.target.closest('button')) return;
    const { clientX, clientY } = event;
    held = setTimeout(() => {
      longPressed = true;
      toggle(key);
      navigator.vibrate?.(20);
    }, 450);
    const moved = (e) => { if (Math.hypot(e.clientX - clientX, e.clientY - clientY) > 10) release(); };
    node.addEventListener('pointermove', moved);
    node.addEventListener('pointerup', () => node.removeEventListener('pointermove', moved), { once: true });
  });
  node.addEventListener('pointerup', release);
  node.addEventListener('pointercancel', release);

  node.addEventListener('click', (event) => {
    if (longPressed || event.target.closest('button')) return;
    if (touch()) {
      // A tap opens, unless items are being picked.
      if (state.selected.size) toggle(key);
      else actions.open(item);
    } else if (event.shiftKey) range(key, event.ctrlKey || event.metaKey);
    else if (event.ctrlKey || event.metaKey) toggle(key);
    else if (isPicture(item) && !inTrash()) actions.showPicture(item);
    else if (isSong(item) && !inTrash()) actions.playSong(item);
    else select([key]);
  });
  node.addEventListener('dblclick', (event) => {
    if (!touch() && !event.target.closest('button') && !event.ctrlKey && !event.metaKey && !event.shiftKey) actions.open(item);
  });
  node.addEventListener('contextmenu', (event) => {
    event.preventDefault();
    event.stopPropagation();
    if (touch()) return; // the long press selects instead
    if (!state.selected.has(key)) select([key]);
    openMenu(actions.itemEntries(selectedItems()), { x: event.clientX, y: event.clientY });
  });

  if (!inTrash() && !touch()) {
    node.draggable = true;
    node.addEventListener('dragstart', (event) => {
      if (!state.selected.has(key)) select([key]);
      dragging = selectedItems();
      event.dataTransfer.effectAllowed = 'move';
      event.dataTransfer.setData('text/plain', item.name);
      const ghost = el('div', { class: 'drag-ghost' }, fileIcon(item),
        el('span', { text: dragging.length > 1 ? `${dragging.length} items` : item.name }));
      document.body.append(ghost);
      event.dataTransfer.setDragImage(ghost, 20, 20);
      setTimeout(() => ghost.remove());
    });
    node.addEventListener('dragend', () => { dragging = null; });
    if (item.dir) acceptDrop(node, item.path);
  }
  return node;
}

// --- Dropping ---

const carriesFiles = (event) => event.dataTransfer?.types.includes('Files');

// Lets items from the page, or files from the computer, be dropped on a folder.
export function acceptDrop(node, folder) {
  const allowed = (event) => (dragging
    ? dragging.some((i) => parentOf(i.path) !== folder && !(i.dir && (folder === i.path || folder.startsWith(i.path + '/'))))
    : carriesFiles(event));
  node.addEventListener('dragover', (event) => {
    if (!allowed(event)) return;
    event.preventDefault();
    event.stopPropagation();
    node.classList.add('drop-target');
    hint(dragging ? null : folder);
  });
  node.addEventListener('dragleave', (event) => {
    if (!node.contains(event.relatedTarget)) node.classList.remove('drop-target');
  });
  node.addEventListener('drop', (event) => {
    node.classList.remove('drop-target');
    if (!allowed(event)) return;
    event.preventDefault();
    event.stopPropagation();
    hint(undefined);
    if (dragging) actions.moveTo(dragging, folder);
    else dropped(event.dataTransfer, folder);
  });
}

// folder: where files would go; undefined hides the hint.
function hint(folder) {
  const box = $('drop-hint');
  box.hidden = folder === undefined || folder === null;
  if (!box.hidden) {
    box.replaceChildren(icon('upload'), el('span', { text: `Drop to upload to “${folder ? nameOf(folder) : 'My Drive'}”` }));
  }
}

// --- Set up once ---

export function setUpView() {
  const area = content();
  const surface = $('surface');

  area.addEventListener('keydown', (event) => {
    if (menuOpen()) return;
    const keys = state.shown.map(keyOf);
    if (!keys.length) return;
    const index = Math.max(0, keys.indexOf(state.cursor));
    const chosen = selectedItems();
    // In the grid, up and down jump over a whole row of cards.
    const step = (down) => {
      if (state.view !== 'grid') return down ? 1 : -1;
      const all = nodes();
      const from = all[index].getBoundingClientRect();
      const candidates = all
        .map((n, i) => ({ i, r: n.getBoundingClientRect() }))
        .filter(({ r }) => (down ? r.top > from.top + 4 : r.top < from.top - 4))
        .sort((a, b) => Math.abs(a.r.top - from.top) - Math.abs(b.r.top - from.top) || Math.abs(a.r.left - from.left) - Math.abs(b.r.left - from.left));
      return candidates.length ? candidates[0].i - index : 0;
    };
    const go = (to) => {
      const key = keys[Math.min(keys.length - 1, Math.max(0, to))];
      if (event.shiftKey) range(key); else select([key]);
      focusCursor();
    };
    const first = state.cursor === null;
    switch (event.key) {
      case 'ArrowDown': go(first ? 0 : index + step(true)); break;
      case 'ArrowUp': go(first ? 0 : index + step(false)); break;
      case 'ArrowRight': if (state.view !== 'grid') return; go(first ? 0 : index + 1); break;
      case 'ArrowLeft': if (state.view !== 'grid') return; go(first ? 0 : index - 1); break;
      case 'Home': go(0); break;
      case 'End': go(keys.length - 1); break;
      case ' ': toggle(keys[index]); break;
      case 'Enter':
        if (event.target.closest('button')) return;
        if (chosen.length === 1) actions.open(chosen[0]);
        break;
      case 'Delete':
      case 'Backspace':
        if (!chosen.length) return;
        if (inTrash()) actions.deleteForever(chosen); else actions.moveToTrash(chosen);
        break;
      case 'F2':
        if (chosen.length === 1 && !inTrash()) actions.rename(chosen[0]);
        break;
      case 'a':
        if (!event.ctrlKey && !event.metaKey) return;
        select(keys, state.cursor);
        break;
      case 'ContextMenu':
        if (!chosen.length) return;
        openMenu(actions.itemEntries(chosen), nodes()[index]);
        break;
      default: return;
    }
    event.preventDefault();
  });

  area.addEventListener('contextmenu', (event) => {
    event.preventDefault();
    if (touch()) return;
    select([]);
    actions.backgroundMenu({ x: event.clientX, y: event.clientY });
  });

  // Dragging over empty space selects with a rectangle.
  const box = $('marquee');
  area.addEventListener('pointerdown', (event) => {
    if (event.button !== 0 || event.target.closest('.item, .head-cells, button')) return;
    // Clicks on the scrollbar are not for us.
    const bounds = area.getBoundingClientRect();
    if (event.clientX - bounds.left >= area.clientWidth) return;
    const kept = event.ctrlKey || event.metaKey ? new Set(state.selected) : new Set();
    if (!kept.size && state.selected.size) select([]);
    if (event.pointerType !== 'mouse') return;
    area.focus({ preventScroll: true });
    const startX = event.clientX;
    const startY = event.clientY + area.scrollTop;
    const move = (e) => {
      const y = startY - area.scrollTop;
      if (box.hidden && Math.hypot(e.clientX - startX, e.clientY - y) < 6) return;
      box.hidden = false;
      const left = Math.max(bounds.left, Math.min(startX, e.clientX));
      const right = Math.min(bounds.right, Math.max(startX, e.clientX));
      const top = Math.max(bounds.top, Math.min(y, e.clientY));
      const bottom = Math.min(bounds.bottom, Math.max(y, e.clientY));
      Object.assign(box.style, { left: left + 'px', top: top + 'px', width: right - left + 'px', height: bottom - top + 'px' });
      const hit = nodes().filter((n) => {
        const r = n.getBoundingClientRect();
        return r.left < right && r.right > left && r.top < bottom && r.bottom > top;
      }).map((n) => n.dataset.key);
      state.selected = new Set([...kept, ...hit]);
      paintSelection();
    };
    const up = () => {
      box.hidden = true;
      removeEventListener('pointermove', move);
      removeEventListener('pointerup', up);
    };
    addEventListener('pointermove', move);
    addEventListener('pointerup', up);
    event.preventDefault();
  });

  // Files from the computer dropped anywhere on the main area go into the
  // folder being shown.
  surface.addEventListener('dragover', (event) => {
    if (dragging || !carriesFiles(event)) return;
    event.preventDefault();
    surface.classList.add('drop-target');
    hint(actions.currentFolder());
  });
  surface.addEventListener('drop', (event) => {
    if (dragging || !carriesFiles(event)) return;
    event.preventDefault();
    surface.classList.remove('drop-target');
    dropped(event.dataTransfer, actions.currentFolder());
  });
  surface.addEventListener('dragleave', (event) => {
    if (!surface.contains(event.relatedTarget)) surface.classList.remove('drop-target');
  });

  // Never let the browser open a file dropped beside a target.
  addEventListener('dragover', (event) => {
    if (carriesFiles(event) && !event.defaultPrevented) {
      event.preventDefault();
      event.dataTransfer.dropEffect = 'none';
      hint(undefined);
      surface.classList.remove('drop-target');
    }
  });
  addEventListener('drop', (event) => {
    if (carriesFiles(event)) event.preventDefault();
    hint(undefined);
    surface.classList.remove('drop-target');
  });
  addEventListener('dragleave', (event) => {
    if (!event.relatedTarget) {
      hint(undefined);
      surface.classList.remove('drop-target');
    }
  });
}
