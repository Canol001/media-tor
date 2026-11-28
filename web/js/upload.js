// Uploads, a few at a time, in chunks that resume after interruptions.

import { api, list, makeFolder } from './api.js';
import { $, el, icon, fileIcon, formatSize, plural, toast } from './ui.js';
import { app, join, parentOf, freeName } from './state.js';

const PARALLEL = 3;

const jobs = [];   // everything shown in the panel
let running = 0;
let collapsed = false;
let refreshTimer = 0;

export const uploading = () => jobs.some((j) => j.status === 'waiting' || j.status === 'sending');

// --- Choosing files ---

let pickTarget = '';
export function pickFiles(folder) { pickTarget = folder; $('pick-files').click(); }
export function pickFolder(folder) { pickTarget = folder; $('pick-folder').click(); }

export function setUpUploads() {
  for (const id of ['pick-files', 'pick-folder']) {
    $(id).addEventListener('change', (event) => {
      const files = [...event.target.files].map((file) => ({ file, relative: file.webkitRelativePath || file.name }));
      event.target.value = '';
      upload(files, [], pickTarget);
    });
  }
  addEventListener('beforeunload', (event) => { if (uploading()) event.preventDefault(); });
}

// Reads dropped files and folders. The entries must be taken at once: the
// browser empties the list when the drop handler returns.
export function dropped(transfer, folder) {
  const entries = [...transfer.items].filter((i) => i.kind === 'file')
    .map((i) => ({ entry: i.webkitGetAsEntry?.(), file: i.getAsFile() }));
  (async () => {
    const files = [];
    const folders = [];
    const visit = async (entry, prefix) => {
      const relative = prefix + entry.name;
      if (entry.isFile) {
        files.push({ file: await new Promise((ok, no) => entry.file(ok, no)), relative });
        return;
      }
      folders.push(relative);
      const reader = entry.createReader();
      // Folders come in batches; an empty batch is the end.
      for (;;) {
        const batch = await new Promise((ok, no) => reader.readEntries(ok, no));
        if (!batch.length) return;
        for (const child of batch) await visit(child, relative + '/');
      }
    };
    for (const { entry, file } of entries) {
      if (entry) await visit(entry, '');
      else if (file) files.push({ file, relative: file.name });
    }
    await upload(files, folders, folder);
  })().catch((error) => toast('Could not read the dropped files: ' + error.message));
}

// files: [{file, relative}]; folders: relative paths to create even if empty.
export async function upload(files, folders, destination) {
  if (!files.length && !folders.length) return;
  try {
    // An uploaded folder never merges into an existing one: like a file, it
    // gets a new name.
    const tops = new Set([...folders, ...files.filter((f) => f.relative.includes('/')).map((f) => f.relative)]
      .map((p) => p.split('/')[0]));
    const renamed = new Map();
    if (tops.size) {
      const taken = new Set((await list(destination)).map((i) => i.name));
      for (const top of tops) {
        const name = freeName(top, taken);
        taken.add(name);
        renamed.set(top, name);
      }
    }
    const place = (relative) => {
      const [top, ...rest] = relative.split('/');
      return join(destination, [renamed.get(top) ?? top, ...rest].join('/'));
    };
    // Parents come before their children.
    const needed = new Set(folders);
    for (const { relative } of files) {
      for (let p = parentOf(relative); p; p = parentOf(p)) needed.add(p);
    }
    for (const folder of [...needed].sort((a, b) => a.split('/').length - b.split('/').length)) {
      await makeFolder(place(folder)).catch((error) => { if (error.status !== 409) throw error; });
    }
    if (needed.size) await app.changed();

    for (const { file, relative } of files) {
      jobs.push({ file, path: place(relative), sent: 0, status: 'waiting', note: '', id: null });
    }
  } catch (error) {
    toast(error.message);
    return;
  }
  collapsed = false;
  draw();
  pump();
}

// --- Sending ---

function pump() {
  while (running < PARALLEL) {
    const job = jobs.find((j) => j.status === 'waiting');
    if (!job) return;
    running++;
    job.status = 'sending';
    update(job);
    send(job).catch((error) => {
      if (job.status !== 'cancelled') {
        job.status = 'failed';
        job.note = error.message;
      }
    }).finally(async () => {
      // Discard the partial file, now that no chunk is being written.
      if (job.status === 'cancelled' && job.id) await api('DELETE', '/api/uploads/' + job.id).catch(() => {});
      running--;
      update(job);
      // Many small files would otherwise refresh the page constantly.
      clearTimeout(refreshTimer);
      refreshTimer = setTimeout(() => app.changed(), uploading() ? 800 : 100);
      pump();
    });
  }
}

const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

async function send(job) {
  const { file } = job;
  let upload = null;
  let chunkSize = 0;
  let failures = 0;
  while (job.status === 'sending') {
    try {
      if (!upload) {
        upload = await api('POST', '/api/uploads', { path: job.path, size: file.size, modified: file.lastModified });
        job.id = upload.id;
        chunkSize = upload.chunkSize;
      } else {
        const chunk = file.slice(upload.offset, upload.offset + chunkSize);
        upload = await api('PATCH', `/api/uploads/${upload.id}?offset=${upload.offset}`, chunk);
        failures = 0;
      }
      job.sent = upload.done ? file.size : upload.offset;
      job.note = '';
      if (upload.done) {
        job.status = 'done';
        const saved = upload.path.slice(upload.path.lastIndexOf('/') + 1);
        if (saved !== file.name) job.note = 'Saved as ' + saved;
        return;
      }
      update(job);
    } catch (error) {
      // Retry network trouble and conflicts; other refusals will not change.
      const retry = !error.status || error.status === 409 || (error.status >= 500 && error.status !== 507);
      if (!retry || ++failures > 8) throw error;
      job.note = 'Connection problem, retrying…';
      update(job);
      await pause(Math.min(1000 * 2 ** failures, 15000));
      upload = null; // asking again returns the position to resume from
    }
  }
}

// --- The panel ---

const ring = (job) => {
  const percent = job.file.size ? Math.floor((job.sent / job.file.size) * 100) : 0;
  const node = el('div', { class: 'ring', role: 'progressbar', 'aria-valuenow': String(percent) });
  node.style.setProperty('--p', percent);
  return node;
};

function row(job) {
  const status = {
    waiting: () => el('button', { class: 'icon-button', 'aria-label': 'Cancel upload', onclick: () => cancel(job) }, icon('close')),
    sending: () => el('button', { class: 'icon-button cancel-ring', 'aria-label': 'Cancel upload', onclick: () => cancel(job) }, ring(job), icon('close')),
    done: () => icon('check', 'ok'),
    failed: () => el('button', { class: 'icon-button', 'aria-label': 'Try again', title: 'Try again', onclick: () => retry(job) }, icon('restore')),
    cancelled: () => el('span', { class: 'muted', text: 'Cancelled' }),
  }[job.status]();
  const note = job.note || (job.status === 'sending' ? `${formatSize(job.sent)} of ${formatSize(job.file.size)}` : '');
  return el('li', { class: job.status },
    fileIcon({ name: job.file.name }),
    el('div', {}, el('div', { class: 'name', text: job.file.name, title: job.path }), note ? el('div', { class: 'note', text: note }) : null),
    status);
}

function update(job) {
  if (job.node?.isConnected) {
    const fresh = row(job);
    job.node.replaceWith(fresh);
    job.node = fresh;
  }
  drawTitle();
}

function drawTitle() {
  const title = $('uploads').querySelector('h2');
  if (!title) return;
  const left = jobs.filter((j) => j.status === 'waiting' || j.status === 'sending').length;
  const failed = jobs.filter((j) => j.status === 'failed').length;
  const done = jobs.filter((j) => j.status === 'done').length;
  title.textContent = left ? `Uploading ${plural(left, 'item')}`
    : failed ? `${plural(failed, 'upload')} failed`
      : `${plural(done, 'upload')} complete`;
}

function draw() {
  const panel = $('uploads');
  panel.hidden = jobs.length === 0;
  if (panel.hidden) return panel.replaceChildren();
  panel.classList.toggle('collapsed', collapsed);
  const items = el('ul', {}, ...jobs.map((job) => (job.node = row(job))));
  panel.replaceChildren(
    el('header', {},
      el('h2'),
      el('button', {
        class: 'icon-button', 'aria-label': collapsed ? 'Show uploads' : 'Hide uploads',
        onclick: () => { collapsed = !collapsed; draw(); },
      }, icon(collapsed ? 'up' : 'down')),
      el('button', { class: 'icon-button', 'aria-label': 'Close', onclick: dismiss }, icon('close'))),
    items);
  drawTitle();
}

function cancel(job) {
  job.status = 'cancelled';
  update(job);
  pump();
}

function retry(job) {
  job.status = 'waiting';
  job.note = '';
  update(job);
  pump();
}

function dismiss() {
  if (uploading() && !confirm('Cancel the uploads that are still running?')) return;
  for (const job of jobs) if (job.status === 'waiting' || job.status === 'sending') job.status = 'cancelled';
  jobs.length = 0;
  draw();
}

// Used when signing out.
export function clearUploads() {
  for (const job of jobs) job.status = 'cancelled';
  jobs.length = 0;
  draw();
}
