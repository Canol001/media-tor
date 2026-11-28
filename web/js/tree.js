// A tree of folders and files, used in the sidebar and when choosing where to
// move things. Folders are loaded when first opened.

import { list } from './api.js';
import { el, icon, fileIcon } from './ui.js';
import { inside, parentOf } from './state.js';

export class Tree {
  // options: files (show files too), open(item), menu(item, point), drop(node, item),
  // disabled(item), label for the top folder.
  constructor(root, options) {
    this.root = root;
    this.options = options;
    this.expanded = new Set(['']);
    this.children = new Map(); // path -> entries, once loaded
    this.current = null;
  }

  reset() {
    this.expanded = new Set(['']);
    this.children.clear();
    this.current = null;
    this.root.replaceChildren();
  }

  async load(path) {
    try {
      this.children.set(path, await list(path));
    } catch (error) {
      if (error.status !== 404 && error.status !== 400) throw error;
      // The folder has gone.
      this.children.delete(path);
      this.expanded.delete(path);
    }
  }

  // Fetches every open folder again.
  async refresh() {
    const open = [...this.expanded];
    for (const path of [...this.children.keys()]) {
      if (!this.expanded.has(path)) this.children.delete(path);
    }
    await Promise.all(open.map((path) => this.load(path)));
    this.draw();
  }

  // Highlights a folder, opening the folders above it.
  async show(path) {
    this.current = path;
    if (path !== null) {
      const above = [''];
      for (let p = parentOf(path); p; p = parentOf(p)) above.push(p);
      for (const p of above) this.expanded.add(p);
    }
    await Promise.all([...this.expanded].filter((p) => !this.children.has(p)).map((p) => this.load(p)));
    this.draw();
  }

  async toggle(path) {
    if (this.expanded.has(path)) {
      this.expanded.delete(path);
    } else {
      this.expanded.add(path);
      await this.load(path);
    }
    this.draw();
  }

  draw() {
    const focused = this.root.contains(document.activeElement) ? document.activeElement.dataset.path : null;
    const top = { name: this.options.label, path: '', dir: true };
    this.root.replaceChildren(this.node(top, 0));
    if (focused !== null) {
      [...this.root.querySelectorAll('.tree-row')].find((r) => r.dataset.path === focused)?.focus();
    }
  }

  node(item, depth) {
    const open = item.dir && this.expanded.has(item.path);
    let children = item.dir ? this.children.get(item.path) : undefined;
    if (children && !this.options.files) children = children.filter((c) => c.dir);
    const empty = !item.dir || (children && children.length === 0);
    const disabled = this.options.disabled?.(item);

    const twisty = el('button', {
      type: 'button',
      class: 'twisty' + (empty ? ' invisible' : ''),
      tabindex: '-1',
      'aria-label': open ? 'Close folder' : 'Open folder',
      onclick: (event) => { event.stopPropagation(); this.toggle(item.path); },
    }, icon(open ? 'down' : 'right'));

    const row = el('div', {
      class: 'tree-row' + (this.current === item.path && item.dir ? ' current' : '') + (disabled ? ' disabled' : ''),
      role: 'treeitem',
      tabindex: '0',
      title: item.name,
      'aria-expanded': empty ? undefined : String(open),
      'data-path': item.path,
      onclick: () => { if (!disabled) this.options.open(item); },
      ondblclick: () => { if (!empty) this.toggle(item.path); },
      onkeydown: (event) => {
        if (event.key === 'Enter' && !disabled) this.options.open(item);
        else if (event.key === 'ArrowRight' && !empty && !open) this.toggle(item.path);
        else if (event.key === 'ArrowLeft' && open) this.toggle(item.path);
        else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
          const rows = [...this.root.querySelectorAll('.tree-row')];
          rows[rows.indexOf(row) + (event.key === 'ArrowDown' ? 1 : -1)]?.focus();
        } else return;
        event.preventDefault();
        event.stopPropagation();
      },
      oncontextmenu: (event) => {
        if (!this.options.menu || item.path === '') return;
        event.preventDefault();
        this.options.menu(item, { x: event.clientX, y: event.clientY });
      },
    }, twisty, item.path === '' ? icon('drive') : fileIcon(item), el('span', { text: item.name }));
    row.style.paddingLeft = 4 + depth * 14 + 'px';
    this.options.drop?.(row, item);

    const group = el('div', { role: 'group' });
    if (open && children) {
      group.append(...children.filter((c) => !(disabled && inside(c.path, item.path))).map((c) => this.node(c, depth + 1)));
    }
    return el('div', {}, row, group);
  }
}
