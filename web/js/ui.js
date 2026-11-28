// Small building blocks: elements, icons, formatting, menus, dialogs, toasts.

export const $ = (id) => document.getElementById(id);

export function el(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(props)) {
    if (value === undefined || value === false) continue;
    if (key === 'class') node.className = value;
    else if (key === 'text') node.textContent = value;
    else if (key.startsWith('on')) node.addEventListener(key.slice(2), value);
    else if (key in node && typeof value !== 'string') node[key] = value;
    else node.setAttribute(key, value);
  }
  node.append(...children.filter((c) => c !== null && c !== undefined && c !== false));
  return node;
}

// --- Icons, drawn on a 24 by 24 grid ---

const paths = {
  menu: 'M4 6h16M4 12h16M4 18h16',
  search: 'M11 18a7 7 0 1 0 0-14 7 7 0 0 0 0 14zM20.5 20.5 16 16',
  close: 'M6 6l12 12M18 6 6 18',
  plus: 'M12 5v14M5 12h14',
  drive: 'M5.500 5h13L21 13v5a1.500 1.500 0 0 1-1.500 1.500h-15A1.500 1.500 0 0 1 3 18v-5zM3 13h18M17 16.300h.01M13.500 16.300h.01',
  clock: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18zM12 7.500V12l3 2',
  star: 'M12 3.600l2.550 5.200 5.750.850-4.150 4.050 1 5.700L12 16.700 6.850 19.400l1-5.700L3.700 9.650l5.750-.850z',
  trash: 'M4 6.500h16M9 6.500V4.500h6v2M6.500 6.500 7.500 20h9l1-13.500M10 10v6.500M14 10v6.500',
  cloud: 'M7.500 18.500a4.500 4.500 0 0 1-.500-8.970A5.500 5.500 0 0 1 17.600 10a4.250 4.250 0 0 1-.350 8.500z',
  list: 'M9 6h11M9 12h11M9 18h11M4.500 6h.01M4.500 12h.01M4.500 18h.01',
  grid: 'M4 4h6.500v6.500H4zM13.500 4H20v6.500h-6.500zM4 13.500h6.500V20H4zM13.500 13.500H20V20h-6.500z',
  info: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18zM12 11v5.500M12 7.700h.01',
  more: 'M12 5.500h.01M12 12h.01M12 18.500h.01',
  download: 'M12 4v11M7.500 10.500 12 15l4.500-4.500M5 19.500h14',
  upload: 'M12 15V4M7.500 8.500 12 4l4.500 4.500M5 19.500h14',
  folder: 'M3 7a2 2 0 0 1 2-2h4l2 2.500h8a2 2 0 0 1 2 2V17a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z',
  newFolder: 'M3 7a2 2 0 0 1 2-2h4l2 2.500h8a2 2 0 0 1 2 2V17a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2zM12 10.500v5.500M9.250 13.250h5.500',
  folderUp: 'M3 7a2 2 0 0 1 2-2h4l2 2.500h8a2 2 0 0 1 2 2V17a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2zM12 16v-5M9.500 13 12 10.500l2.500 2.500',
  rename: 'M4 20h4L19 9l-4-4L4 16zM13.500 6.500l4 4',
  move: 'M3 7a2 2 0 0 1 2-2h4l2 2.500h8a2 2 0 0 1 2 2V17a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2zM8.500 13h7M13 10.500l2.500 2.500-2.500 2.500',
  copy: 'M8.500 8.500H19V20H8.500zM5 15.500V4h10.500',
  restore: 'M4.500 12a7.500 7.500 0 1 0 2.200-5.300M4.500 4v4.500H9',
  right: 'M9.500 6l6 6-6 6',
  left: 'M14.500 6l-6 6 6 6',
  down: 'M6 9.500l6 6 6-6',
  up: 'M12 19V5.500M6.500 11 12 5.500 17.500 11',
  arrowDown: 'M12 5v13.500M6.500 13l5.500 5.500 5.500-5.500',
  check: 'M5 12.500 10 17.500 19.500 7',
  eye: 'M2.500 12S6 5.500 12 5.500 21.500 12 21.500 12 18 18.500 12 18.500 2.500 12 2.500 12zM12 14.800a2.800 2.800 0 1 0 0-5.600 2.800 2.800 0 0 0 0 5.600z',
  logout: 'M14 4.500h4a1.500 1.500 0 0 1 1.500 1.500v12a1.500 1.500 0 0 1-1.500 1.500h-4M9.500 16 5.500 12l4-4M5.500 12H15',
  sun: 'M12 16a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM12 2.500v2M12 19.500v2M2.500 12h2M19.500 12h2M5.300 5.300l1.400 1.400M17.300 17.300l1.400 1.400M5.300 18.700l1.400-1.400M17.300 6.700l1.400-1.400',
  moon: 'M19.500 14.500A8 8 0 0 1 9.500 4.500a8 8 0 1 0 10 10z',
  screen: 'M4 5h16v11H4zM9 20h6M12 16v4',
  external: 'M13.500 4.500h6v6M19 5l-8 8M18 14v5.500H4.500V6H10',
  overview: 'M4 4h7v8H4zM13 4h7v5h-7zM13 11h7v9h-7zM4 14h7v6H4z',
  activity: 'M3 12h4l2.500-6.500 5 13L17 12h4',
  monitor: 'M4 5h16v11H4zM8.500 20h7M12 16v4',
  network: 'M12 8.500a2.500 2.500 0 1 0 0-5 2.500 2.500 0 0 0 0 5zM5.500 20.500a2.500 2.500 0 1 0 0-5 2.500 2.500 0 0 0 0 5zM18.500 20.500a2.500 2.500 0 1 0 0-5 2.500 2.500 0 0 0 0 5zM10.800 8.200 6.700 15.800M13.200 8.200l4.100 7.600M8 18h8',
  gear: 'M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM12 3v3M12 18v3M3 12h3M18 12h3M5.600 5.600l2.100 2.100M16.300 16.300l2.100 2.100M5.600 18.400l2.100-2.100M16.300 7.700l2.100-2.100',
  play: 'M7 5l12 7-12 7z',
  pause: 'M8 5v14M16 5v14',
  stop: 'M6.500 6.500h11v11h-11z',
  previous: 'M6 5v14M19 5.500 9 12l10 6.500z',
  next: 'M18 5v14M5 5.500 15 12 5 18.500z',
  note: 'M9 18.500a2.500 2.500 0 1 1-.010 0zM11.500 18.500V5.500l8 2v3.500',
  volume: 'M4 9.500h3.500L12 5.500v13l-4.500-4H4zM15.500 9a4 4 0 0 1 0 6',
  phone: 'M8 3h8a1.500 1.500 0 0 1 1.500 1.500v15A1.500 1.500 0 0 1 16 21H8a1.500 1.500 0 0 1-1.500-1.500v-15A1.500 1.500 0 0 1 8 3zM11 18h2',
  devices: 'M4 17V6a1 1 0 0 1 1-1h13M2.500 19.500H13M16 9.500h4.500a1 1 0 0 1 1 1v8a1 1 0 0 1-1 1H16a1 1 0 0 1-1-1v-8a1 1 0 0 1 1-1z',
};

const SVG = 'http://www.w3.org/2000/svg';

function svg(tag, attributes) {
  const node = document.createElementNS(SVG, tag);
  for (const [key, value] of Object.entries(attributes)) node.setAttribute(key, value);
  return node;
}

export function icon(name, extra = '') {
  const node = svg('svg', { viewBox: '0 0 24 24', class: `icon icon-${name} ${extra}`, 'aria-hidden': 'true' });
  node.append(svg('path', { d: paths[name] }));
  return node;
}

// --- File kinds ---

const kinds = {
  image: { label: 'Image', color: '#d93025', glyph: 'M6.500 16.500l3.500-4.500 2.500 3 2-2.500 3 4zM15.500 8.500h.01', ext: 'jpg jpeg png gif webp bmp avif heic heif svg tif tiff' },
  video: { label: 'Video', color: '#c5221f', glyph: 'M9.500 8l7 4-7 4z', ext: 'mp4 m4v mov webm ogv mkv avi wmv flv 3gp' },
  audio: { label: 'Audio', color: '#8430ce', glyph: 'M10 16.500a1.800 1.800 0 1 1-.01 0zM11.800 16.500V7.500l5 1.500v2.500', ext: 'mp3 wav ogg opus m4a aac flac amr wma' },
  pdf: { label: 'PDF', color: '#ea4335', text: 'PDF', ext: 'pdf' },
  document: { label: 'Document', color: '#1a73e8', glyph: 'M7.500 8.500h9M7.500 12h9M7.500 15.500h6', ext: 'doc docx odt rtf txt md log pages' },
  sheet: { label: 'Spreadsheet', color: '#188038', glyph: 'M7 8h10v8H7zM7 12h10M11 8v8', ext: 'xls xlsx ods csv tsv numbers' },
  slides: { label: 'Presentation', color: '#e8710a', glyph: 'M7 8.500h10v7H7z', ext: 'ppt pptx odp key' },
  archive: { label: 'Archive', color: '#8d6e63', glyph: 'M12 6.500v2M12 10v2M12 13.500v4', ext: 'zip rar 7z tar gz bz2 xz iso apk' },
  code: { label: 'Code', color: '#00796b', glyph: 'M9.500 8.500 6 12l3.500 3.500M14.500 8.500 18 12l-3.500 3.500', ext: 'js mjs ts jsx tsx json html htm css php py go rs java c h cpp hpp cs rb sh bat ps1 sql xml yml yaml toml ini conf env swift kt' },
  other: { label: 'File', color: '#5f6368', glyph: 'M8 9h8M8 13h8', ext: '' },
};

const byExtension = new Map();
for (const [kind, info] of Object.entries(kinds)) {
  for (const ext of info.ext.split(' ')) byExtension.set(ext, kind);
}

export function extension(name) {
  const dot = name.lastIndexOf('.');
  return dot > 0 ? name.slice(dot + 1).toLowerCase() : '';
}

export const kindOf = (item) => item.dir ? 'folder' : byExtension.get(extension(item.name)) || 'other';
export const kindLabel = (item) => item.dir ? 'Folder' : kinds[kindOf(item)].label;

export function fileIcon(item, extra = '') {
  if (item.dir) return icon('folder', 'folder-icon ' + extra);
  const kind = kinds[kindOf(item)];
  const node = svg('svg', { viewBox: '0 0 24 24', class: 'icon file-icon ' + extra, 'aria-hidden': 'true' });
  node.append(svg('rect', { x: 3, y: 3, width: 18, height: 18, rx: 4, fill: kind.color, stroke: 'none' }));
  if (kind.text) {
    const text = svg('text', { x: 12, y: 14.8, 'text-anchor': 'middle', fill: '#fff', stroke: 'none', 'font-size': 7.5, 'font-weight': 700 });
    text.textContent = kind.text;
    node.append(text);
  } else {
    node.append(svg('path', { d: kind.glyph, stroke: '#fff' }));
  }
  return node;
}

// Pictures the server can make small copies of.
export const hasThumbnail = (item) => !item.dir && ['jpg', 'jpeg', 'png', 'gif'].includes(extension(item.name));

// --- Formatting ---

export function formatSize(bytes) {
  const units = ['bytes', 'KB', 'MB', 'GB', 'TB'];
  let unit = 0;
  while (bytes >= 1024 && unit < units.length - 1) {
    bytes /= 1024;
    unit++;
  }
  return `${unit && bytes < 100 ? bytes.toFixed(1).replace(/\.0$/, '') : Math.round(bytes)} ${units[unit]}`;
}

export function formatDate(value) {
  const date = new Date(value);
  const now = new Date();
  if (date.toDateString() === now.toDateString()) {
    return date.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
  }
  const sameYear = date.getFullYear() === now.getFullYear();
  return date.toLocaleDateString([], { month: 'short', day: 'numeric', year: sameYear ? undefined : 'numeric' });
}

export const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;

// --- Menus ---

let closeCurrentMenu = null;
export const closeMenu = () => closeCurrentMenu?.();
export const menuOpen = () => closeCurrentMenu !== null;

// entries: {label, icon, run, danger, checked, disabled}, or '-' for a divider.
// at is an element to hang the menu from, or a point {x, y}.
export function openMenu(entries, at, heading) {
  closeMenu();
  const returnTo = document.activeElement;
  const menu = el('div', { class: 'menu', role: 'menu' });
  if (heading) menu.append(el('div', { class: 'menu-heading', text: heading }));
  for (const entry of entries) {
    if (!entry) continue;
    if (entry === '-') {
      menu.append(el('hr'));
      continue;
    }
    const button = el('button', {
      role: 'menuitem',
      class: entry.danger ? 'danger' : '',
      disabled: Boolean(entry.disabled),
      onclick: () => { close(); entry.run(); },
    });
    button.append(
      entry.checked !== undefined ? icon('check', entry.checked ? '' : 'invisible') : icon(entry.icon || 'right', entry.icon ? '' : 'invisible'),
      el('span', { text: entry.label }),
    );
    menu.append(button);
  }
  const layer = el('div', { class: 'menu-layer' }, menu);
  document.body.append(layer);

  const rect = at instanceof Element ? at.getBoundingClientRect() : null;
  const x = rect ? rect.left : at.x;
  const y = rect ? rect.bottom + 4 : at.y;
  menu.style.left = Math.max(8, Math.min(x, innerWidth - menu.offsetWidth - 8)) + 'px';
  menu.style.top = Math.max(8, Math.min(y, innerHeight - menu.offsetHeight - 8)) + 'px';

  function close() {
    if (closeCurrentMenu !== close) return;
    closeCurrentMenu = null;
    layer.remove();
    document.removeEventListener('keydown', keys, true);
    if (returnTo?.isConnected) returnTo.focus({ preventScroll: true });
  }
  function keys(event) {
    const buttons = [...menu.querySelectorAll('button:not(:disabled)')];
    const index = buttons.indexOf(document.activeElement);
    const step = { ArrowDown: 1, ArrowUp: -1 }[event.key];
    if (step) buttons[(index + step + buttons.length) % buttons.length]?.focus();
    else if (event.key === 'Escape' || event.key === 'Tab') close();
    else return;
    event.preventDefault();
    event.stopPropagation();
  }
  layer.addEventListener('pointerdown', (event) => { if (event.target === layer) close(); });
  layer.addEventListener('contextmenu', (event) => { event.preventDefault(); if (event.target === layer) close(); });
  document.addEventListener('keydown', keys, true);
  closeCurrentMenu = close;
  menu.querySelector('button:not(:disabled)')?.focus({ preventScroll: true });
}

// --- Dialogs ---

// Shows a modal dialog and resolves with the value of the confirm function, or
// null if it is dismissed.
export function dialog({ title, body, confirm, danger, value = () => true, ready }) {
  return new Promise((resolve) => {
    const ok = el('button', { class: 'button primary' + (danger ? ' destructive' : ''), text: confirm });
    const form = el('form', { method: 'dialog' },
      el('h2', { text: title }),
      ...[body].flat(),
      el('div', { class: 'dialog-buttons' },
        el('button', { type: 'button', class: 'button', text: 'Cancel', onclick: () => box.close() }),
        ok),
    );
    const box = el('dialog', {}, form);
    let result = null;
    form.addEventListener('submit', (event) => {
      event.preventDefault();
      result = value();
      if (result !== null) box.close();
    });
    box.addEventListener('close', () => { box.remove(); resolve(result); });
    document.body.append(box);
    box.showModal();
    ready?.(ok);
  });
}

export function ask(title, initial, confirm, selectLength) {
  const input = el('input', { value: initial, 'aria-label': title, spellcheck: 'false', required: true, maxlength: '255' });
  const problem = el('p', { class: 'error' });
  return dialog({
    title,
    confirm,
    body: [input, problem],
    value: () => {
      const name = input.value.trim();
      if (name && !name.includes('/')) return name;
      problem.textContent = name ? 'A name cannot contain /' : 'Enter a name';
      return null;
    },
    ready: () => {
      input.focus();
      input.setSelectionRange(0, selectLength ?? initial.length);
    },
  });
}

export const confirmAction = (title, text, confirm) =>
  dialog({ title, body: el('p', { text }), confirm, danger: true, ready: (ok) => ok.focus() });

// --- Toasts ---

export function toast(message, action) {
  const node = el('div', { class: 'toast' }, el('span', { text: message }));
  const remove = () => node.remove();
  if (action) {
    node.append(el('button', { text: action.label, onclick: () => { remove(); action.run(); } }));
  }
  node.append(el('button', { class: 'dismiss', 'aria-label': 'Dismiss', onclick: remove }, icon('close')));
  $('toasts').replaceChildren(node);
  setTimeout(remove, action ? 8000 : 5000);
}
