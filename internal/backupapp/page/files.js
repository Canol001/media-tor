// The server's files: browse, search, choose and download.

import { call, act, element, key } from './app.js';

const $ = (id) => document.getElementById(id);
const pictures = /\.(jpe?g|png|gif)$/i;
const MOST_SHOWN = 1000; // more would slow the page

let folder = '';
let query = '';
let listing = null; // what the server answered
let loading = false;
let token = 0; // only the latest answer is shown
const chosen = new Map(); // path -> entry
let layout = sessionStorage.getItem('layout') ?? 'list';
let server = ''; // which pairing the list belongs to
let visible = false;

const size = (bytes) => {
  const units = ['bytes', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (bytes >= 1024 && i < units.length - 1) { bytes /= 1024; i++; }
  return `${i === 0 || bytes >= 100 ? Math.round(bytes) : bytes.toFixed(1)} ${units[i]}`;
};

// --- Small pictures, fetched as they come into view ---

const made = new Map(); // path and date -> address of the picture
const without = new Set(); // files no small picture can be made of
const waiting = [];
let fetching = 0;

function nextPicture() {
  while (fetching < 4 && waiting.length) {
    const { entry, face } = waiting.shift();
    if (!face.isConnected) continue;
    fetching++;
    // The key must go in a header, which a plain picture address cannot carry.
    fetch('api/thumb?' + new URLSearchParams({ path: entry.path }), { headers: { 'X-Key': key } })
      .then((r) => (r.ok ? r.blob() : Promise.reject(new Error())))
      .then((blob) => {
        const address = URL.createObjectURL(blob);
        made.set(entry.path + entry.modified, address);
        face.replaceChildren(element('img', { src: address, alt: '' }));
      })
      .catch(() => without.add(entry.path + entry.modified)) // the plain icon stays
      .finally(() => { fetching--; nextPicture(); });
  }
}

const seen = new IntersectionObserver((changes) => {
  for (const change of changes) {
    if (!change.isIntersecting) continue;
    seen.unobserve(change.target);
    waiting.push({ entry: change.target.entry, face: change.target });
  }
  nextPicture();
});

function face(entry) {
  const extension = entry.name.includes('.') ? entry.name.split('.').pop().slice(0, 4) : '';
  const node = element('span', { className: entry.dir ? 'face folder' : 'face', textContent: entry.dir ? '' : extension, ariaHidden: 'true' });
  if (entry.dir) node.textContent = '▣';
  else if (pictures.test(entry.name)) {
    const ready = made.get(entry.path + entry.modified);
    if (ready) node.replaceChildren(element('img', { src: ready, alt: '' }));
    else if (!without.has(entry.path + entry.modified)) {
      node.entry = entry;
      seen.observe(node);
    }
  }
  return node;
}

// --- The list ---

function buttons() {
  $('get').disabled = chosen.size === 0;
  $('get').textContent = chosen.size ? `Download ${chosen.size} selected` : 'Download';
}

function draw() {
  buttons();
  const all = listing?.all;
  const top = all ? 'All files' : 'This computer’s backup';
  $('where').textContent = query ? `Search results for “${query}”` : top;
  $('scope').textContent = !listing ? '' : all ? ''
    : 'Only this computer’s backup is shown. To reach all your files, change “Can download” for this computer on the server’s Backups page, then press Refresh.';
  const parts = folder ? folder.split('/') : [];
  $('path').replaceChildren(...(query
    ? [element('button', { type: 'button', className: 'link', textContent: '‹ Back to folders', onclick: () => { $('search').value = ''; query = ''; open(folder); } })]
    : [top, ...parts].flatMap((name, i) => [
      i ? element('span', { textContent: '›' }) : '',
      element('button', {
        type: 'button', className: 'link', textContent: name, disabled: i === parts.length,
        onclick: () => open(parts.slice(0, i).join('/')),
      }),
    ])));
  $('get-all').hidden = Boolean(query);
  $('get-all').disabled = loading || !listing?.entries.length;
  $('layout').textContent = layout === 'list' ? 'Grid' : 'List';
  $('entries').className = 'entries ' + layout;
  if (loading) {
    $('entries').replaceChildren(element('p', { className: 'empty', textContent: 'Loading…' }));
    return;
  }
  const entries = listing?.entries ?? [];
  $('entries').replaceChildren(...entries.slice(0, MOST_SHOWN).map((entry) => {
    const box = element('input', {
      type: 'checkbox', checked: chosen.has(entry.path), ariaLabel: `Choose ${entry.name}`,
      onchange: () => {
        if (box.checked) chosen.set(entry.path, entry);
        else chosen.delete(entry.path);
        buttons();
      },
    });
    const inside = query && entry.path.includes('/') ? ` · in ${entry.path.slice(0, entry.path.lastIndexOf('/'))}` : '';
    return element('div', { className: 'entry' }, box,
      element('button', {
        type: 'button', className: 'open', title: entry.dir ? 'Open folder' : 'Choose',
        onclick: () => {
          if (entry.dir) {
            $('search').value = '';
            query = '';
            open(entry.path);
          } else box.click();
        },
      }, face(entry), element('span', { textContent: entry.name + inside })),
      element('span', { className: 'about', textContent: entry.dir ? 'Folder' : `${size(entry.size)} · ${new Date(entry.modified).toLocaleDateString()}` }));
  }));
  if (listing && !entries.length) {
    $('entries').append(element('p', { className: 'empty', textContent: query ? 'Nothing found.' : folder ? 'This folder is empty.' : 'Nothing here yet.' }));
  }
  if (listing?.truncated || entries.length > MOST_SHOWN) {
    $('entries').append(element('p', { className: 'empty', textContent: 'Not everything is listed. Search, or open a folder.' }));
  }
}

async function load(request) {
  const mine = ++token;
  loading = true;
  listing = null;
  chosen.clear();
  waiting.length = 0;
  $('files-error').textContent = '';
  draw();
  try {
    const answer = await call(request);
    if (mine !== token) return;
    listing = answer;
  } catch (error) {
    if (mine !== token) return;
    $('files-error').textContent = error.message;
  }
  loading = false;
  draw();
}

function open(path) {
  folder = path;
  load('api/files?' + new URLSearchParams({ path }));
}

function refresh() {
  if (query) load('api/search?' + new URLSearchParams({ q: query }));
  else open(folder);
}

function download(items) {
  act('api/get', { items }).then((answer) => {
    if (!answer) return;
    chosen.clear();
    for (const box of $('entries').querySelectorAll('input')) box.checked = false;
    buttons();
    $('downloads').scrollIntoView({ behavior: 'smooth', block: 'nearest' });
  });
}

// Called with each new state of the program.
export function showFiles(status, on) {
  $('files').hidden = !on;
  $('downloads').hidden = !on;
  const now = status.paired ? status.paired.fingerprint + status.paired.name : '';
  if (now !== server) {
    // Another server: what was listed belongs to the old one.
    server = now;
    folder = '';
    query = '';
    listing = null;
    visible = false;
  }
  // Looked at afresh each time the tab is opened.
  if (on && !visible && !loading) refresh();
  visible = on;
  if (!on) return;
  const d = status.download;
  $('destination').textContent = status.destination;
  const part = d.size > 0 ? Math.floor((d.bytes / d.size) * 100) : 100;
  $('get-title').textContent = d.active ? (d.total ? `Downloading ${d.number} of ${d.total}` : 'Preparing…') : 'Downloads';
  $('get-detail').textContent = d.active ? (d.file ? `${d.file}\n${part}%` : '') : d.text;
  $('get-detail').style.whiteSpace = 'pre-line';
  $('get-bar').hidden = !(d.active && d.total);
  $('get-bar').value = d.total ? ((d.number - 1 + (d.size > 0 ? d.bytes / d.size : 1)) / d.total) * 100 : 0;
  $('get-problems').replaceChildren(...(d.problems ?? []).map((text) => element('li', { textContent: text })));
  $('cancel-get').hidden = !d.active;
  $('change-destination').disabled = d.active;
}

let typing = 0;
$('search').addEventListener('input', () => {
  clearTimeout(typing);
  typing = setTimeout(() => {
    const next = $('search').value.trim();
    if (next === query) return;
    query = next;
    refresh();
  }, 350);
});
$('search-form').addEventListener('submit', (event) => event.preventDefault());
$('layout').addEventListener('click', () => {
  layout = layout === 'list' ? 'grid' : 'list';
  sessionStorage.setItem('layout', layout);
  draw();
});
$('again').addEventListener('click', refresh);
$('get').addEventListener('click', () => download([...chosen.values()]));
$('get-all').addEventListener('click', () => download([{ path: folder, name: folder.split('/').pop(), dir: true }]));
$('cancel-get').addEventListener('click', () => act('api/get/cancel', {}));
$('open-destination').addEventListener('click', () => act('api/destination/open', {}));
$('change-destination').addEventListener('click', () => act('api/destination', {}, $('change-destination')));
