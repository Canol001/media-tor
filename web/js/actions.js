// Everything that can be done to files, and the menus that offer it.

import * as server from './api.js';
import { api, urls } from './api.js';
import { el, ask, confirmAction, dialog, toast, openMenu, plural } from './ui.js';
import { state, app, join, parentOf, nameOf, inside, keyOf, hashFor, freeName } from './state.js';
import { Tree } from './tree.js';
import { preview, viewable, isPicture, isSong, isArchive } from './preview.js';
import * as player from './player.js';
import { pickFiles, pickFolder } from './upload.js';

// Runs one step per item, reports the first failure and refreshes the page.
async function forEach(items, step) {
  const done = [];
  let failure = null;
  for (const item of items) {
    try {
      done.push({ item, result: await step(item) });
    } catch (error) {
      failure ??= error;
    }
  }
  await app.changed();
  if (failure) {
    const failed = items.length - done.length;
    toast(failed > 1 ? `${failed} items failed: ${failure.message}` : failure.message);
  }
  return done;
}

const describe = (items) => items.length === 1 ? `“${items[0].name}”` : plural(items.length, 'item');

export function open(item) {
  if (state.route.place === 'trash') return toast('Restore this item to open it', { label: 'Restore', run: () => restoreItems([item]) });
  if (item.dir) return app.go('drive', item.path);
  // On a computer, a picture is shown beside the files.
  if (isPicture(item) && !touchScreen()) return showPicture(item);
  if (isSong(item) && !touchScreen()) return playSong(item);
  fullScreen(item);
}

const touchScreen = () => matchMedia('(pointer: coarse)').matches;

export const fullScreen = (item) => preview(item, state.shown.filter((i) => !i.dir));

// Plays a song in the side panel, followed by the others shown after it.
export function playSong(item) {
  player.play(item, state.shown.filter(isSong));
  showPicture(item);
}

// Opens the side panel for a picture. It closes by itself once something else
// is selected.
export function showPicture(item) {
  if (!state.details) state.autoDetails = true;
  state.details = true;
  state.selected = new Set([keyOf(item)]);
  state.cursor = state.anchor = keyOf(item);
  app.render();
}

export function download(items) {
  if (items.length === 1 && !items[0].dir) server.downloadFile(items[0].path, items[0].name);
  else if (items.length) server.downloadZip(items.map((i) => i.path));
}

export const currentFolder = () => (state.route.place === 'drive' ? state.route.path : '');

export async function newFolder(parent = currentFolder()) {
  const name = await ask('New folder', 'Untitled folder', 'Create');
  if (!name) return;
  try {
    await server.makeFolder(join(parent, name));
    if (state.route.place !== 'drive') app.go('drive', parent);
    await app.changed();
  } catch (error) {
    toast(error.message);
  }
}

export async function rename(item) {
  const dot = item.dir ? -1 : item.name.lastIndexOf('.');
  const name = await ask('Rename', item.name, 'Rename', dot > 0 ? dot : undefined);
  if (!name || name === item.name) return;
  const to = join(parentOf(item.path), name);
  const done = await forEach([item], () => server.move(item.path, to));
  if (done.length) {
    state.selected = new Set([to]);
    app.render();
  }
}

export async function moveTo(items, folder) {
  const moving = items.filter((i) => parentOf(i.path) !== folder && !(i.dir && inside(folder, i.path)));
  if (!moving.length) return;
  const done = await forEach(moving, (item) => server.move(item.path, join(folder, item.name)));
  if (!done.length) return;
  toast(`Moved ${describe(done.map((d) => d.item))} to “${folder ? nameOf(folder) : 'My Drive'}”`, {
    label: 'Undo',
    run: () => forEach(done, ({ item }) => server.move(join(folder, item.name), item.path)),
  });
}

export async function chooseFolderAndMove(items) {
  let target = null;
  let confirmButton = null;
  const box = el('div', { class: 'tree picker', role: 'tree' });
  const tree = new Tree(box, {
    files: false,
    label: 'My Drive',
    disabled: (folder) => items.some((i) => i.dir && inside(folder.path, i.path)),
    open: (folder) => {
      target = folder.path;
      confirmButton.disabled = items.every((i) => parentOf(i.path) === target);
      tree.show(folder.path).then(() => { if (!tree.expanded.has(folder.path)) tree.toggle(folder.path); });
    },
  });
  const chosen = await dialog({
    title: `Move ${describe(items)}`,
    body: box,
    confirm: 'Move here',
    value: () => target,
    ready: (ok) => {
      confirmButton = ok;
      ok.disabled = true;
      tree.show(null).catch((error) => toast(error.message));
    },
  });
  if (chosen !== null) await moveTo(items, chosen);
}

export async function makeCopy(items) {
  const done = await forEach(items, async (item) => {
    const folder = parentOf(item.path);
    const taken = new Set((await server.list(folder)).map((i) => i.name));
    return server.copy(item.path, join(folder, freeName('Copy of ' + item.name, taken)));
  });
  if (done.length) toast(`Copied ${describe(done.map((d) => d.item))}`);
}

export async function setStar(items, on) {
  try {
    await server.star(items.map((i) => i.path), on);
    await app.changed();
  } catch (error) {
    toast(error.message);
  }
}

export async function moveToTrash(items) {
  // A folder and something inside it may both be selected, in search results.
  const top = items.filter((i) => !items.some((o) => o !== i && o.dir && inside(i.path, o.path)));
  const done = await forEach(top, (item) => server.trash(item.path));
  if (!done.length) return;
  const song = player.current();
  if (song && done.some((d) => inside(song.path, d.item.path))) player.stop();
  toast(`Moved ${describe(done.map((d) => d.item))} to trash`, {
    label: 'Undo',
    run: () => forEach(done, ({ result }) => server.restore(result.id)),
  });
}

export async function restoreItems(items) {
  const done = await forEach(items, (item) => server.restore(item.id));
  if (!done.length) return;
  const where = done.length === 1 ? parentOf(done[0].result.path) : null;
  toast(`Restored ${describe(done.map((d) => d.item))}`,
    where === null ? undefined : { label: 'Show', run: () => app.go('drive', where) });
}

export async function deleteForever(items) {
  if (!await confirmAction('Delete forever?', `${describe(items)} will be permanently deleted. This cannot be undone.`, 'Delete forever')) return;
  await forEach(items, (item) => server.purge(item.id));
}

export async function emptyTrash() {
  if (!await confirmAction('Empty trash?', 'Everything in the trash will be permanently deleted. This cannot be undone.', 'Empty trash')) return;
  try {
    await api('DELETE', '/api/trash');
  } catch (error) {
    toast(error.message);
  }
  await app.changed();
}

export function toggleDetails(show = !state.details) {
  state.details = show;
  state.autoDetails = false;
  // On a phone the selection is only there for the panel that is closing.
  if (!show && matchMedia('(pointer: coarse)').matches && state.selected.size === 1) {
    state.selected.clear();
    app.render();
  } else {
    app.selectionChanged();
  }
}

function showDetails(item) {
  state.selected = new Set([keyOf(item)]);
  state.details = true;
  state.autoDetails = false;
  app.render();
}

// --- Menus ---

export function newMenu(at, parent = currentFolder()) {
  openMenu([
    { label: 'New folder', icon: 'newFolder', run: () => newFolder(parent) },
    '-',
    { label: 'File upload', icon: 'upload', run: () => pickFiles(parent) },
    // Phones cannot choose a whole folder.
    !matchMedia('(pointer: coarse)').matches && { label: 'Folder upload', icon: 'folderUp', run: () => pickFolder(parent) },
  ], at);
}

export function itemEntries(items) {
  if (state.route.place === 'trash') {
    return [
      { label: 'Restore', icon: 'restore', run: () => restoreItems(items) },
      { label: 'Delete forever', icon: 'trash', danger: true, run: () => deleteForever(items) },
    ];
  }
  const one = items.length === 1 ? items[0] : null;
  const allStarred = items.every((i) => i.starred);
  const away = one && state.route.place !== 'drive';
  return [
    one && {
      label: one.dir ? 'Open' : isSong(one) ? 'Play' : isArchive(one) ? 'See contents' : 'Preview',
      icon: one.dir ? 'folder' : isSong(one) ? 'play' : 'eye', run: () => open(one),
    },
    one && isPicture(one) && { label: 'View full screen', icon: 'screen', run: () => fullScreen(one) },
    one && !one.dir && viewable(one.name) && { label: 'Open in new tab', icon: 'external', run: () => window.open(urls.view(one.path), '_blank', 'noopener') },
    away && { label: 'Show file location', icon: 'drive', run: () => app.go('drive', parentOf(one.path), keyOf(one)) },
    one && '-',
    { label: 'Download', icon: 'download', run: () => download(items) },
    one && { label: 'Rename', icon: 'rename', run: () => rename(one) },
    { label: 'Make a copy', icon: 'copy', run: () => makeCopy(items) },
    { label: 'Move to…', icon: 'move', run: () => chooseFolderAndMove(items) },
    { label: allStarred ? 'Remove from starred' : 'Add to starred', icon: 'star', run: () => setStar(items, !allStarred) },
    '-',
    one && { label: 'Details', icon: 'info', run: () => showDetails(one) },
    { label: 'Move to trash', icon: 'trash', danger: true, run: () => moveToTrash(items) },
  ];
}

export function backgroundMenu(at) {
  const { place } = state.route;
  if (place === 'drive') return newMenu(at);
  if (place === 'trash' && state.items.length) {
    openMenu([{ label: 'Empty trash', icon: 'trash', danger: true, run: emptyTrash }], at);
  }
}

export const goTo = (place, path) => { location.hash = hashFor(place, path); };
