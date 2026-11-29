// Looking inside a ZIP file, and taking files out of it.

import { api, urls, downloadFile } from './api.js';
import { el, icon, fileIcon, formatSize, plural, toast } from './ui.js';
import { app, parentOf, nameOf } from './state.js';
import { viewable } from './preview.js';

const MOST_ROWS = 2000; // more would slow the page

// Turns the list of what is inside into folders, including those the ZIP file
// only implies. Each folder knows the size of what it holds.
function arrange(entries) {
  const top = { name: '', path: '', dir: true, size: 0, children: new Map() };
  for (const entry of entries) {
    const parts = entry.path.split('/');
    let folder = top;
    parts.forEach((name, i) => {
      const last = i === parts.length - 1;
      let node = folder.children.get(name);
      if (!node) {
        node = last && !entry.dir ? { ...entry, name, dir: false }
          : { name, path: parts.slice(0, i + 1).join('/'), dir: true, size: 0, children: new Map() };
        folder.children.set(name, node);
      }
      if (!entry.dir) folder.size += entry.size;
      // A file and a folder of the same name: only the first can be shown.
      if (!last && node.dir) folder = node;
    });
  }
  return top;
}

export function browseArchive(item) {
  const returnTo = document.activeElement;
  let contents = null; // what the server says is inside
  let top = null;
  let here = null;
  let working = null; // stops an extraction

  const rows = el('div', { class: 'packed-rows' });
  const crumbs = el('nav', { class: 'packed-path', 'aria-label': 'Folder inside the ZIP file' });
  const status = el('p', { class: 'muted', role: 'status', text: 'Reading…' });
  const problem = el('p', { class: 'error', role: 'alert' });
  const all = el('button', { class: 'button primary', disabled: true, onclick: () => extract('') }, 'Extract all');
  const close = el('button', { class: 'icon-button', 'aria-label': 'Close', onclick: () => box.close() }, icon('close'));
  const box = el('dialog', { class: 'archive', 'aria-label': `Inside ${item.name}` },
    el('header', {},
      close, fileIcon(item), el('span', { class: 'name', text: item.name }),
      el('button', { class: 'button', onclick: () => downloadFile(item.path, item.name) }, 'Download'),
      all),
    crumbs, rows, el('footer', {}, status, problem));

  async function extract(entry) {
    problem.textContent = '';
    working = new AbortController();
    const said = status.textContent;
    status.textContent = 'Extracting… Closing this window stops it.';
    const buttons = [...box.querySelectorAll('button')].filter((b) => b !== close);
    for (const button of buttons) button.disabled = true;
    try {
      const made = await api('POST', '/api/archive/extract', { path: item.path, entry }, working.signal);
      working = null;
      box.close();
      await app.changed();
      const left = made.skipped ? ` ${plural(made.skipped, 'item')} could not be extracted.` : '';
      toast(`Extracted to “${nameOf(made.path)}”.${left}`,
        { label: 'Show', run: () => app.go('drive', parentOf(made.path), made.path) });
    } catch (error) {
      if (!working || working.signal.aborted) return; // the window was closed
      working = null;
      problem.textContent = error.message;
      status.textContent = said;
      for (const button of buttons) button.disabled = false;
    }
  }

  function row(node) {
    const address = () => urls.packed(item.path, node.path);
    const show = () => window.open(urls.packed(item.path, node.path, true), '_blank', 'noopener');
    const canShow = !node.dir && !node.locked && viewable(node.name);
    const action = (label, run) => el('button', { class: 'link', 'aria-label': `${label} ${node.name}`, onclick: run }, label);
    const name = el('button', {
      class: 'packed-name', disabled: !node.dir && node.locked,
      title: node.dir ? 'Open folder' : canShow ? 'Open in a new tab' : 'Download',
      onclick: () => {
        if (node.dir) go(node);
        else if (canShow) show();
        else save(address(), node.name);
      },
    }, fileIcon(node), el('span', { text: node.name }));
    return el('div', { class: 'packed-row' }, name,
      el('span', { class: 'packed-size', text: node.locked ? 'Password protected' : formatSize(node.size) }),
      el('span', { class: 'packed-actions' },
        canShow ? action('Open', show) : null,
        !node.dir && !node.locked ? action('Download', () => save(address(), node.name)) : null,
        node.locked ? null : action('Extract', () => extract(node.path))));
  }

  function save(address, name) {
    const link = el('a', { href: address, download: name });
    box.append(link);
    link.click();
    link.remove();
  }

  function go(folder) {
    here = folder;
    const trail = [top];
    const parts = folder.path ? folder.path.split('/') : [];
    for (const part of parts) trail.push(trail.at(-1).children.get(part));
    crumbs.replaceChildren(...trail.flatMap((node, i) => [
      i ? el('span', { text: '›', 'aria-hidden': 'true' }) : null,
      el('button', { class: 'link', disabled: node === folder, onclick: () => go(node) }, node.name || 'Top'),
    ]).filter(Boolean));
    const items = [...folder.children.values()].sort((a, b) => (b.dir - a.dir) || a.name.localeCompare(b.name));
    rows.replaceChildren(...items.slice(0, MOST_ROWS).map(row));
    if (!items.length) rows.append(el('p', { class: 'muted packed-note', text: 'This folder is empty.' }));
    if (items.length > MOST_ROWS || contents.truncated) {
      rows.append(el('p', { class: 'muted packed-note', text: 'There are too many files to list them all. “Extract all” takes out every one.' }));
    }
    rows.scrollTop = 0;
    rows.querySelector('button:not(:disabled)')?.focus();
  }

  box.addEventListener('close', () => {
    if (working) {
      working.abort();
      working = null;
      toast('Extraction stopped');
    }
    box.remove();
    if (returnTo?.isConnected) returnTo.focus({ preventScroll: true });
  });

  document.body.append(box);
  box.showModal();
  close.focus();
  api('GET', '/api/archive?' + new URLSearchParams({ path: item.path })).then((answer) => {
    contents = answer;
    top = arrange(answer.entries);
    status.textContent = `${plural(answer.files, 'file')}, ${formatSize(answer.size)} when extracted, ${formatSize(item.size)} as a ZIP file`;
    all.disabled = answer.entries.length === 0;
    go(top);
  }).catch((error) => {
    status.textContent = '';
    problem.textContent = error.message;
  });
}
