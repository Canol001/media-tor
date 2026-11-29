// The settings page of MEDIA-TOR Backup.

import { showFiles } from './files.js';

const $ = (id) => document.getElementById(id);

// The key arrives after the # of the address, and is kept for reloads.
if (location.hash.length > 1) {
  sessionStorage.setItem('key', location.hash.slice(1));
  history.replaceState(null, '', location.pathname);
}
export const key = sessionStorage.getItem('key') ?? '';

let status = null;
let tab = sessionStorage.getItem('tab') ?? 'backup';
let draft = null; // folders being chosen, before backing up starts
let closed = false;

export async function call(path, body) {
  const options = { headers: { 'X-Key': key } };
  if (body !== undefined) {
    options.method = 'POST';
    options.headers['Content-Type'] = 'application/json';
    options.body = JSON.stringify(body);
  }
  let response;
  try {
    response = await fetch(path, options);
  } catch {
    throw new Error('MEDIA-TOR Backup is not running. Start it again, then open this page from the icon near the clock.');
  }
  const data = await response.json().catch(() => null);
  if (!response.ok) throw new Error(data?.error || `Request failed (${response.status})`);
  return data;
}

// Runs an action, showing what goes wrong and the new state.
export async function act(path, body, button) {
  $('error').textContent = '';
  if (button) button.disabled = true;
  try {
    const answer = await call(path, body);
    if (answer?.computer !== undefined) show(answer);
    return answer;
  } catch (error) {
    $('error').textContent = error.message;
    return null;
  } finally {
    if (button) button.disabled = false;
  }
}

export const element = (tag, props = {}, ...children) => {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children);
  return node;
};

let painted = '';
function paintFolders() {
  const choosing = !status.chosen;
  const items = choosing ? draft : status.folders.map((f) => ({ path: f.path, on: true }));
  // Redrawn only when something changed, so that a click is never lost.
  const signature = JSON.stringify([choosing, items]);
  if (signature === painted) return;
  painted = signature;
  $('folders-title').textContent = choosing ? 'Choose what to back up' : 'Folders';
  $('folders-help').textContent = choosing
    ? 'Nothing is copied until you press “Start backing up”.'
    : 'These are checked for new and changed files every 30 minutes.';
  $('start').hidden = !choosing;
  $('start').disabled = !items.some((i) => i.on);
  $('folder-list').replaceChildren(...items.map((item) => {
    if (choosing) {
      const box = element('input', {
        type: 'checkbox', checked: item.on, onchange: () => {
          item.on = box.checked;
          $('start').disabled = !items.some((i) => i.on);
          painted = JSON.stringify([true, items]);
        },
      });
      return element('li', {}, element('label', {}, box, element('span', { textContent: item.path })));
    }
    return element('li', {}, element('span', { textContent: item.path }), element('button', {
      textContent: 'Remove',
      onclick: () => {
        if (!confirm(`Stop backing up ${item.path}?\n\nCopies already on the server stay there.`)) return;
        act('api/folders', { folders: status.folders.map((f) => f.path).filter((p) => p !== item.path) });
      },
    }));
  }));
}

function describe() {
  const p = status.progress;
  if (status.paused) return ['Paused', 'Nothing is copied until you continue.'];
  if (status.running && p.total > 0) {
    const part = p.size > 0 ? Math.floor((p.bytes / p.size) * 100) : 100;
    return [`Copying ${p.number} of ${p.total}`, `${p.file}\n${part}%`];
  }
  if (status.running) return ['Looking for new files…', ''];
  const last = status.last;
  if (!last) return ['Starting…', ''];
  const when = new Date(last.when).toLocaleString();
  const online = last.result.onlineOnly ? `\n${last.result.onlineOnly} files kept only online were left out.` : '';
  return [last.ok ? 'Up to date' : 'Needs attention', `${last.text}\nChecked ${when}${online}`];
}

function show(next) {
  status = next;
  const paired = Boolean(status.paired);
  const choosing = paired && !status.chosen;
  const onFiles = paired && tab === 'files';
  $('tabs').hidden = !paired;
  $('tab-backup').setAttribute('aria-pressed', String(!onFiles));
  $('tab-files').setAttribute('aria-pressed', String(onFiles));
  document.querySelector('main').classList.toggle('wide', onFiles);
  $('connect').hidden = paired;
  $('state').hidden = !paired || choosing || onFiles;
  $('folders').hidden = !paired || onFiles;
  $('settings').hidden = onFiles;
  showFiles(status, onFiles);
  $('server').textContent = paired
    ? `Connected to ${status.paired.address.replace('https://', '')} as ${status.paired.user}. Files arrive in Computer backup / ${status.paired.name}.`
    : 'Not connected.';
  if (paired) $('server').append(' ', element('a', { href: status.paired.address, target: '_blank', rel: 'noopener', textContent: 'Open the server' }));
  $('disconnect').hidden = !paired;
  $('autostart-label').hidden = !status.installed;
  $('uninstall').hidden = !status.installed;
  $('autostart').checked = status.autostart;

  const name = $('link-form').elements.name;
  if (!paired && !name.value) name.placeholder = status.computer;

  if (!choosing) draft = null;
  else draft ??= (status.folders.length ? status.folders.map((f) => f.path) : status.suggested ?? []).map((path) => ({ path, on: true }));
  if (paired) paintFolders();

  if (paired && !choosing && !onFiles) {
    const [headline, detail] = describe();
    $('headline').textContent = headline;
    $('detail').textContent = detail;
    const p = status.progress;
    $('bar').hidden = !(status.running && p.total > 0);
    $('bar').value = p.total > 0 ? ((p.number - 1 + (p.size > 0 ? p.bytes / p.size : 1)) / p.total) * 100 : 0;
    const problems = !status.running && !status.paused ? status.last?.result.problems ?? [] : [];
    $('problems').replaceChildren(...problems.map((text) => element('li', { textContent: text })));
    $('run').hidden = status.paused;
    $('run').disabled = status.running;
    $('pause').textContent = status.paused ? 'Continue' : 'Pause';
  }
}

for (const name of ['backup', 'files']) {
  $('tab-' + name).addEventListener('click', () => {
    tab = name;
    sessionStorage.setItem('tab', name);
    $('error').textContent = '';
    show(status);
  });
}

$('link-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.target;
  const { link, address, code, name } = Object.fromEntries(new FormData(form));
  if (await act('api/connect', { link, address, code, name }, form.querySelector('button'))) form.reset();
});
$('add').addEventListener('click', async () => {
  const picked = await act('api/pick', {}, $('add'));
  if (!picked?.folder) return;
  if (status.chosen) {
    await act('api/folders', { folders: [...status.folders.map((f) => f.path), picked.folder] });
  } else if (!draft.some((i) => i.path.toLowerCase() === picked.folder.toLowerCase())) {
    draft.push({ path: picked.folder, on: true });
    paintFolders();
  }
});
$('start').addEventListener('click', () => act('api/folders', { folders: draft.filter((i) => i.on).map((i) => i.path) }, $('start')));
$('run').addEventListener('click', () => act('api/run', {}));
$('pause').addEventListener('click', () => act('api/pause', { on: !status.paused }));
$('autostart').addEventListener('change', () => act('api/autostart', { on: $('autostart').checked }));
$('disconnect').addEventListener('click', () => {
  if (confirm('Disconnect from the server?\n\nBacking up stops. Files already copied stay on the server. Remove this computer on the server’s Backups page too.')) act('api/disconnect', {});
});

async function leave(path, message) {
  if (!await act(path, {})) return;
  closed = true;
  for (const section of document.querySelectorAll('section')) section.hidden = true;
  $('gone').hidden = false;
  $('gone').textContent = message;
}
$('quit').addEventListener('click', () => leave('api/quit', 'MEDIA-TOR Backup has stopped. You can close this tab.'));
$('uninstall').addEventListener('click', () => {
  if (confirm('Remove MEDIA-TOR Backup from this computer?\n\nYour files here, and the copies on the server, are not touched.')) {
    leave('api/uninstall', 'MEDIA-TOR Backup has been removed. You can close this tab.');
  }
});

async function refresh() {
  if (closed) return;
  try {
    show(await call('api/status'));
    if ($('error').dataset.lost) {
      $('error').textContent = '';
      delete $('error').dataset.lost;
    }
  } catch (error) {
    $('error').textContent = error.message;
    $('error').dataset.lost = '1';
  }
  setTimeout(refresh, 1500);
}
refresh();
