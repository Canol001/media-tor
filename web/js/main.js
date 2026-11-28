// Sign-in, navigation, the top bar, sidebar and details panel.

import { api, onSignedOut, list, search, urls, downloadFile } from './api.js';
import { $, el, icon, fileIcon, hasThumbnail, formatSize, formatDate, kindLabel, openMenu, closeMenu, toast, plural } from './ui.js';
import { showConsole, hideConsole, startConsole, stopConsole, markRoute, watchModel } from './console.js';
import { state, app, keep, keyOf, selectedItems, join, parentOf, nameOf, hashFor } from './state.js';
import { Tree } from './tree.js';
import * as view from './view.js';
import * as actions from './actions.js';
import { setUpUploads, uploading, clearUploads } from './upload.js';
import { preview, closePreview, isPicture, isSong } from './preview.js';
import * as player from './player.js';

const phone = matchMedia('(max-width: 860px)');
let request = 0; // ignores answers for places we have already left
let reveal = null; // an item to select once its folder is shown

// --- Appearance ---

// '' is dark, the usual look; 'light'; or 'auto' to follow the device.
function applyTheme(theme) {
  if (theme) document.documentElement.dataset.theme = theme;
  else delete document.documentElement.dataset.theme;
  keep('theme', theme);
}
try { applyTheme((localStorage.getItem('mediator.theme') || '').replace('dark', '')); } catch { /* the usual look */ }

for (const node of document.querySelectorAll('[data-icon]')) node.prepend(icon(node.dataset.icon));

// --- Sidebar tree ---

const tree = new Tree($('tree'), {
  files: true,
  label: 'My Drive',
  open: async (item) => {
    closeDrawer();
    if (item.dir) {
      app.go('drive', item.path);
      return;
    }
    if (isPicture(item) && !phone.matches) {
      // Go to its folder and show it in the side panel.
      if (!state.details) state.autoDetails = true;
      state.details = true;
      app.go('drive', parentOf(item.path), item.path);
      return;
    }
    if (isSong(item) && !phone.matches) {
      try {
        player.play(item, (await list(parentOf(item.path))).filter(isSong));
        if (!state.details) state.autoDetails = true;
        state.details = true;
        app.selectionChanged();
      } catch (error) {
        toast(error.message);
      }
      return;
    }
    try {
      const siblings = (await list(parentOf(item.path))).filter((i) => !i.dir);
      preview(siblings.find((i) => i.path === item.path) ?? item, siblings);
    } catch (error) {
      toast(error.message);
    }
  },
  menu: (item, point) => {
    // The tree's items are offered the same actions as in their folder.
    const here = state.route.place;
    if (here === 'trash') return;
    openMenu(actions.itemEntries([item]).filter((e) => e && e.label !== 'Details'), point);
  },
  drop: (node, item) => { if (item.dir) view.acceptDrop(node, item.path); },
});

const openDrawer = () => document.body.classList.add('drawer');
const closeDrawer = () => document.body.classList.remove('drawer');

// --- Routes ---

const consolePlaces = ['overview', 'devices', 'activity', 'phones'];
const filePlaces = ['drive', 'recent', 'starred', 'trash', 'search'];
const inConsole = () => consolePlaces.includes(state.route.place);

function readAddress() {
  const [, place = '', ...rest] = location.hash.split('/');
  let path = '';
  try {
    path = rest.map(decodeURIComponent).join('/').replace(/^\/+|\/+$/g, '');
  } catch { /* a broken address shows the top folder */ }
  return [...consolePlaces, ...filePlaces].includes(place) ? { place, path } : { place: 'overview', path: '' };
}

app.go = (place, path = '', selectKey = null) => {
  reveal = selectKey;
  const hash = hashFor(place, path);
  if (location.hash === hash) route();
  else location.hash = hash;
};

async function route() {
  closeMenu();
  closePreview();
  closeDrawer();
  state.route = readAddress();
  state.items = [];
  if (!reveal && state.autoDetails) state.details = state.autoDetails = false;
  state.selected.clear();
  state.cursor = state.anchor = null;
  state.filter = { type: '', when: '' };
  const { place, path } = state.route;

  const input = $('search-input');
  if (place === 'search') input.value = path;
  else if (document.activeElement !== input) input.value = '';
  $('search-clear').hidden = !input.value;

  for (const link of document.querySelectorAll('[data-place]')) {
    link.classList.toggle('current', link.dataset.place === place);
  }
  markRoute(state.route);
  const current = inConsole() ? place : 'files';
  document.body.dataset.app = current;
  for (const link of document.querySelectorAll('[data-app]')) {
    link.classList.toggle('current', link.dataset.app === current);
  }
  $('files').hidden = inConsole();
  $('console').hidden = !inConsole();
  $('search').hidden = inConsole();
  syncNowPlaying();
  if (inConsole()) {
    request++;
    state.shown = [];
    state.details = false;
    $('details').hidden = true;
    syncNowPlaying();
    document.body.classList.remove('has-selection');
    document.title = `${titles[place]} - MEDIA-TOR`;
    showConsole(state.route);
    return;
  }
  hideConsole();

  $('empty-trash').hidden = true;
  $('notice').hidden = true;
  drawTitle();
  $('items').replaceChildren();
  $('empty').hidden = true;
  $('loading').hidden = false;
  $('content').scrollTop = 0;
  drawTools();
  tree.show(place === 'drive' ? path : null).catch(() => {});
  await app.reload();
}

app.reload = async () => {
  const { place, path } = state.route;
  if (inConsole()) return;
  const current = ++request;
  try {
    let entries = [];
    let notice = '';
    if (place === 'drive') entries = await list(path);
    else if (place === 'search') {
      const found = await search(path);
      entries = found.entries;
      if (found.truncated) notice = `Showing the first ${entries.length} matches. Type more of the name to narrow the search.`;
    } else {
      const data = await api('GET', '/api/' + place);
      entries = data.entries;
      if (place === 'trash') {
        state.keptDays = data.keptDays;
        if (entries.length) notice = `Items in the trash are deleted forever after ${data.keptDays} days.`;
      }
    }
    if (current !== request) return;
    state.items = entries;
    $('notice').textContent = notice;
    $('notice').hidden = !notice;
    $('empty-trash').hidden = !(place === 'trash' && entries.length);
  } catch (error) {
    if (current !== request) return;
    state.items = [];
    $('notice').textContent = error.status === 404 ? 'This folder no longer exists.' : error.message;
    $('notice').hidden = false;
  }
  $('loading').hidden = true;
  if (reveal && state.items.some((i) => keyOf(i) === reveal)) {
    state.selected = new Set([reveal]);
    state.cursor = state.anchor = reveal;
  }
  view.render();
  if (reveal) $('items').querySelector('.selected')?.scrollIntoView({ block: 'center' });
  reveal = null;
};

app.changed = async () => {
  if (!state.user) return;
  await Promise.all([app.reload(), tree.refresh().catch(() => {}), drawStorage()]);
};

app.render = () => { view.render(); drawTools(); };

// --- Title and tools ---

const titles = { recent: 'Recent', starred: 'Starred', trash: 'Trash', search: 'Search results', overview: 'Overview', devices: 'Devices', activity: 'Activity', phones: 'Device backup' };

function drawTitle() {
  const { place, path } = state.route;
  const title = $('title');
  if (place !== 'drive') {
    title.replaceChildren(el('h1', { text: titles[place] }));
    document.title = `${titles[place]} - MEDIA-TOR`;
    return;
  }
  const crumbs = [{ name: 'My Drive', path: '' }];
  let sofar = '';
  for (const name of path ? path.split('/') : []) {
    sofar = join(sofar, name);
    crumbs.push({ name, path: sofar });
  }
  // Long paths keep the top folder and the last two.
  const limit = phone.matches ? 2 : 4;
  const hidden = crumbs.length > limit ? crumbs.splice(1, crumbs.length - limit) : [];
  const parts = crumbs.map((crumb, i) => {
    const last = i === crumbs.length - 1;
    const node = last
      ? el('button', {
        class: 'crumb current', 'aria-haspopup': 'menu',
        onclick: (event) => {
          if (!crumb.path) return actions.newMenu(event.currentTarget, '');
          const folder = { name: crumb.name, path: crumb.path, dir: true };
          openMenu([
            { label: 'New folder', icon: 'newFolder', run: () => actions.newFolder(crumb.path) },
            { label: 'Download', icon: 'download', run: () => actions.download([folder]) },
            { label: 'Show parent folder', icon: 'up', run: () => app.go('drive', parentOf(crumb.path), crumb.path) },
          ], event.currentTarget);
        },
      }, el('span', { text: crumb.name }), icon('down'))
      : el('a', { class: 'crumb', href: hashFor('drive', crumb.path), text: crumb.name });
    view.acceptDrop(node, crumb.path);
    return node;
  });
  if (hidden.length) {
    parts.splice(1, 0, el('button', {
      class: 'crumb', 'aria-label': 'More folders',
      onclick: (event) => openMenu(hidden.map((c) => ({ label: c.name, icon: 'folder', run: () => app.go('drive', c.path) })), event.currentTarget),
    }, '…'));
  }
  title.replaceChildren(...parts.flatMap((node, i) => (i ? [icon('right', 'separator'), node] : [node])));
  document.title = `${path ? nameOf(path) : 'My Drive'} - MEDIA-TOR`;
}

const labelOf = (options, value) => options.find(([v]) => v === value)[1];
const sortNames = { name: 'Name', modified: 'Date', size: 'Size' };

function drawTools() {
  const { type, when } = state.filter;
  const chip = (id, text, on) => {
    const node = $(id);
    node.replaceChildren(el('span', { text }), icon('down'));
    node.classList.toggle('on', on);
  };
  chip('filter-type', type ? labelOf(view.types, type) : 'Type', Boolean(type));
  chip('filter-when', when ? labelOf(view.periods, when) : 'Modified', Boolean(when));
  chip('sort', `Sort: ${sortNames[state.sort.by]}`, false);
  $('sort').hidden = view.fixedOrder() || state.view !== 'grid';
  for (const mode of ['list', 'grid']) {
    $('view-' + mode).setAttribute('aria-pressed', String(state.view === mode));
  }
}

function chooseFilter(key, options, button) {
  openMenu(options.map(([value, label]) => ({
    label, checked: state.filter[key] === value,
    run: () => { state.filter[key] = value; app.render(); },
  })), button);
}

// --- Selection bar and details ---

app.selectionChanged = () => {
  const items = selectedItems();
  const bar = $('selection');
  bar.hidden = items.length === 0;
  $('filters').hidden = items.length > 0;
  document.body.classList.toggle('has-selection', items.length > 0);
  if (items.length) {
    const button = (label, name, run) => el('button', { class: 'icon-button', 'aria-label': label, title: label, onclick: run }, icon(name));
    const buttons = state.route.place === 'trash' ? [
      button('Restore', 'restore', () => actions.restoreItems(selectedItems())),
      button('Delete forever', 'trash', () => actions.deleteForever(selectedItems())),
    ] : [
      button('Download', 'download', () => actions.download(selectedItems())),
      button('Move to', 'move', () => actions.chooseFolderAndMove(selectedItems())),
      button(items.every((i) => i.starred) ? 'Remove from starred' : 'Add to starred', 'star',
        () => actions.setStar(selectedItems(), !selectedItems().every((i) => i.starred))),
      button('Move to trash', 'trash', () => actions.moveToTrash(selectedItems())),
    ];
    bar.replaceChildren(
      button('Clear selection', 'close', () => view.select([])),
      el('span', { class: 'count', text: `${items.length} selected` }),
      ...buttons,
      el('button', {
        class: 'icon-button', 'aria-label': 'More actions',
        onclick: (event) => openMenu(actions.itemEntries(selectedItems()), event.currentTarget),
      }, icon('more')),
    );
  }
  drawDetails(items);
};

// The top bar controls the music while the panel cannot be seen.
function syncNowPlaying() {
  $('now-playing').hidden = !player.active() || (!inConsole() && state.details);
}

// Shows the song that is playing, in its folder.
function showSong(song) {
  if (!state.details) state.autoDetails = true;
  state.details = true;
  app.go('drive', parentOf(song.path), song.path);
}

let shownPicture = { key: '', nodes: [] };

// The picture itself, and ways to look closer or move to the next one.
function pictureView(item) {
  const key = item.path + item.modified;
  if (shownPicture.key !== key) {
    const size = el('span', { class: 'dimensions' });
    const img = el('img', { src: urls.view(item.path), alt: item.name });
    img.addEventListener('load', () => { size.textContent = img.naturalWidth ? `${img.naturalWidth} × ${img.naturalHeight} pixels` : ''; });
    img.addEventListener('error', () => img.replaceWith(fileIcon(item, 'big')));
    const frame = el('button', { class: 'picture', title: 'View full screen', 'aria-label': 'View full screen', onclick: () => actions.fullScreen(item) }, img);
    shownPicture = { key, nodes: [frame, size] };
  }
  const pictures = state.shown.filter(isPicture);
  const at = pictures.findIndex((p) => p.path === item.path);
  const step = (label, name, to) => el('button', {
    class: 'icon-button', 'aria-label': label, title: label, disabled: !pictures[to],
    onclick: () => actions.showPicture(pictures[to]),
  }, icon(name));
  const [frame, size] = shownPicture.nodes;
  const bar = el('div', { class: 'picture-bar' },
    step('Previous picture', 'left', at - 1),
    el('span', { class: 'position', text: at < 0 ? '' : `${at + 1} of ${pictures.length}` }),
    step('Next picture', 'right', at + 1),
    el('button', { class: 'icon-button', 'aria-label': 'Full screen', title: 'Full screen', onclick: () => actions.fullScreen(item) }, icon('screen')),
    el('button', { class: 'icon-button', 'aria-label': 'Download picture', title: 'Download', onclick: () => downloadFile(item.path, item.name) }, icon('download')));
  return el('div', { class: 'picture-view' }, frame, bar, size);
}

function drawDetails(items) {
  const panel = $('details');
  // A panel that opened for a picture leaves with it.
  if (state.autoDetails && !(items.length === 1 && isPicture(items[0])) && !player.active()) {
    state.details = state.autoDetails = false;
  }
  const picked = items.length === 1 && isPicture(items[0]) && state.route.place !== 'trash';
  panel.classList.toggle('has-picture', picked);
  panel.hidden = !state.details;
  syncNowPlaying();
  $('info').setAttribute('aria-pressed', String(state.details));
  if (panel.hidden) return;
  const { place, path } = state.route;
  const one = items.length === 1 ? items[0] : null;
  const title = one ? one.name : items.length ? plural(items.length, 'item') : place === 'drive' ? (path ? nameOf(path) : 'My Drive') : titles[place];
  const head = el('header', {},
    one ? fileIcon(one) : icon(items.length ? 'copy' : 'info'),
    el('h2', { text: title }),
    el('button', { class: 'icon-button', 'aria-label': 'Close details', onclick: () => actions.toggleDetails(false) }, icon('close')));
  const fields = [];
  const field = (label, value) => fields.push(el('dt', { text: label }), el('dd', { text: value }));
  let picture = null;
  if (one) {
    if (picked) picture = pictureView(one);
    else if (player.current()?.path !== one.path) {
      picture = el('div', { class: 'detail-picture' });
      if (hasThumbnail(one) && place !== 'trash') picture.append(el('img', { src: urls.thumb(one), alt: '' }));
      else picture.append(fileIcon(one, 'big'));
    }
    field('Type', kindLabel(one));
    if (!one.dir || place === 'trash') field('Size', formatSize(one.size));
    field(place === 'trash' ? 'Original location' : 'Location', parentOf(one.path) || 'My Drive');
    if (one.deleted) field('Deleted', new Date(one.deleted).toLocaleString());
    else field('Modified', new Date(one.modified).toLocaleString());
    if (one.starred) field('Starred', 'Yes');
  } else {
    const group = items.length ? items : state.shown;
    const folders = group.filter((i) => i.dir).length;
    field('Folders', String(folders));
    field('Files', String(group.length - folders));
    field('Size of files', formatSize(group.reduce((sum, i) => sum + (i.dir ? 0 : i.size), 0)));
    const newest = group.map((i) => i.deleted || i.modified).sort().at(-1);
    if (newest) field('Latest change', formatDate(newest));
  }
  panel.replaceChildren(...[head, player.active() ? player.playerPanel() : null, picture, el('h3', { text: 'Details' }), el('dl', {}, ...fields),
    one ? null : el('p', { class: 'muted', text: 'Select an item to see its details.' })].filter(Boolean));
}

// --- Storage ---

async function drawStorage() {
  try {
    const u = await api('GET', '/api/usage');
    const meter = document.querySelector('.meter');
    meter.hidden = !u.total;
    if (u.total) {
      $('meter-fill').style.width = Math.min(100, ((u.total - u.free) / u.total) * 100) + '%';
      meter.classList.toggle('full', u.free / u.total < 0.1);
    }
    const lines = [`${formatSize(u.used)} used`];
    if (u.trash) lines[0] += ` · ${formatSize(u.trash)} in trash`;
    if (u.total) lines.push(`${formatSize(u.free)} free of ${formatSize(u.total)}`);
    $('storage-text').replaceChildren(...lines.map((text) => el('span', { text })));
  } catch { /* shown again after the next change */ }
}

// --- Sign in and out ---

function showLogin() {
  state.user = '';
  request++;
  closeMenu();
  closePreview();
  closeDrawer();
  clearUploads();
  stopConsole();
  player.stop();
  for (const box of document.querySelectorAll('dialog[open]')) box.close();
  $('items').replaceChildren();
  tree.reset();
  $('toasts').replaceChildren();
  $('app').hidden = true;
  $('setup').hidden = true;
  $('login').hidden = false;
  document.title = 'MEDIA-TOR';
  $('login-form').username.focus();
}

function showApp(username) {
  state.user = username;
  $('user-name').textContent = username;
  $('account').title = username;
  $('login').hidden = true;
  $('app').hidden = false;
  drawStorage();
  startConsole();
  route();
}

onSignedOut(showLogin);

$('login-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.target;
  const button = form.querySelector('button');
  button.disabled = true;
  $('login-error').textContent = '';
  try {
    const me = await api('POST', '/api/login', {
      username: form.username.value.trim().toLowerCase(),
      password: form.password.value,
    });
    form.reset();
    showApp(me.username);
  } catch (error) {
    $('login-error').textContent = error.message;
  } finally {
    button.disabled = false;
  }
});

async function signOut() {
  if (uploading() && !confirm('Uploads are still running. Sign out anyway?')) return;
  await api('POST', '/api/logout').catch(() => {});
  history.replaceState(null, '', location.pathname);
  showLogin();
}

// --- Controls ---

// Only a device allowed to manage the network can add others.
watchModel((model) => { $('add-device').hidden = !model.devices[0]?.manager; });

view.setUpView();
setUpUploads();
player.setUpTopBar($('now-playing'), showSong);
player.onTrackChange(() => { if (state.user) app.selectionChanged(); });

addEventListener('hashchange', () => { if (state.user) route(); });
phone.addEventListener('change', () => { if (state.user) drawTitle(); });

$('menu').addEventListener('click', openDrawer);
$('scrim').addEventListener('click', closeDrawer);
$('sidebar').addEventListener('click', (event) => { if (event.target.closest('a')) closeDrawer(); });
$('new').addEventListener('click', (event) => { closeDrawer(); actions.newMenu(phone.matches ? { x: 16, y: innerHeight } : event.currentTarget); });
$('fab').addEventListener('click', () => actions.newMenu({ x: innerWidth, y: innerHeight }));

$('account').addEventListener('click', (event) => {
  const theme = document.documentElement.dataset.theme || '';
  const choice = (value, label) => ({ label, checked: theme === value, run: () => applyTheme(value) });
  openMenu([
    choice('', 'Dark'), choice('light', 'Light'), choice('auto', 'Follow this device'),
    '-',
    { label: 'Sign out', icon: 'logout', run: signOut },
  ], event.currentTarget, state.user);
});

for (const mode of ['list', 'grid']) {
  $('view-' + mode).addEventListener('click', () => {
    state.view = mode;
    keep('view', mode);
    app.render();
  });
}
$('info').addEventListener('click', () => actions.toggleDetails());
$('filter-type').addEventListener('click', (e) => chooseFilter('type', view.types, e.currentTarget));
$('filter-when').addEventListener('click', (e) => chooseFilter('when', view.periods, e.currentTarget));
$('sort').addEventListener('click', (event) => {
  openMenu([
    ...Object.entries(sortNames).map(([by, label]) => ({
      label, checked: state.sort.by === by, run: () => { if (state.sort.by !== by) view.sortBy(by); drawTools(); },
    })),
    '-',
    { label: 'Reverse order', checked: state.sort.reverse, run: () => view.sortBy(state.sort.by) },
  ], event.currentTarget);
});
$('empty-trash').addEventListener('click', actions.emptyTrash);

// Search as you type, without filling the browser's history.
let typing = 0;
let beforeSearch = hashFor('drive', '');
function runSearch() {
  clearTimeout(typing);
  const text = $('search-input').value.trim();
  $('search-clear').hidden = !$('search-input').value;
  if (!text) {
    if (state.route.place === 'search') location.hash = beforeSearch;
    return;
  }
  const hash = hashFor('search', text.replaceAll('/', ' '));
  if (state.route.place === 'search') {
    history.replaceState(null, '', hash);
    route();
  } else {
    beforeSearch = location.hash || beforeSearch;
    location.hash = hash;
  }
}
$('search-input').addEventListener('input', () => { clearTimeout(typing); typing = setTimeout(runSearch, 350); });
$('search').addEventListener('submit', (event) => { event.preventDefault(); runSearch(); });
$('search-clear').addEventListener('click', () => { $('search-input').value = ''; runSearch(); $('search-input').focus(); });

addEventListener('keydown', (event) => {
  if (!state.user || inConsole() || document.querySelector('dialog[open], .menu-layer')) return;
  const typingNow = event.target.closest('input, textarea');
  if (event.key === '/' && !typingNow) {
    event.preventDefault();
    $('search-input').focus();
  } else if (event.key === 'Escape') {
    if (document.body.classList.contains('drawer')) closeDrawer();
    else if (state.selected.size) view.select([]);
    else if (typingNow) event.target.blur();
  } else if (!typingNow && !event.target.closest('#content, .tree') && (event.key === 'ArrowDown') && state.shown.length) {
    event.preventDefault();
    view.select([keyOf(state.shown[0])]);
    $('items').querySelector('.selected')?.focus();
  }
});

// Another device may have changed the files while this page was out of sight.
document.addEventListener('visibilitychange', () => {
  if (!document.hidden && state.user && !uploading() && !document.querySelector('dialog[open], .menu-layer') && !state.selected.size) {
    app.changed();
  }
});

// A server with no account yet shows the setup page.
async function start() {
  try {
    showApp((await api('GET', '/api/me')).username);
  } catch (error) {
    const setup = error.status === 401 ? await api('GET', '/api/setup').catch(() => null) : null;
    showLogin();
    if (error.status !== 401) $('login-error').textContent = error.message;
    if (!setup?.needed) return;
    $('login').hidden = true;
    $('setup').hidden = false;
    $('setup-insecure').hidden = setup.protected;
    $('setup-https').href = `https://${location.hostname}:8444/`;
    $('setup-form').querySelector('button').disabled = !setup.protected;
  }
}

$('setup-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.target;
  const problem = $('setup-error');
  problem.textContent = '';
  if (form.password.value !== form.again.value) {
    problem.textContent = 'The passwords do not match.';
    return;
  }
  const button = form.querySelector('button');
  button.disabled = true;
  try {
    const me = await api('POST', '/api/setup', {
      code: form.code.value.trim(), username: form.username.value.trim(), password: form.password.value,
    });
    form.reset();
    $('setup').hidden = true;
    // A new server's first task is usually adding a phone.
    history.replaceState(null, '', '#/overview');
    showApp(me.username);
  } catch (error) {
    problem.textContent = error.message;
  }
  button.disabled = false;
});

start();
