// A full-screen viewer for pictures, video, audio, PDF and text.

import { urls, downloadFile } from './api.js';
import { el, icon, fileIcon, extension, kindOf, formatSize } from './ui.js';
import * as player from './player.js';
import { browseArchive } from './archive.js';

const shownImages = 'jpg jpeg png gif webp bmp avif svg'.split(' ');
const shownVideo = 'mp4 m4v webm ogv mov'.split(' ');
const shownAudio = 'mp3 wav ogg opus m4a aac flac'.split(' ');
const shownText = 'txt md csv log json xml yml yaml ini conf toml env go js mjs ts css html htm php py rb sh bat ps1 sql java c h cpp hpp cs rs kt swift srt vtt'.split(' ');
const TEXT_LIMIT = 256 * 1024;

const shown = new Set([...shownImages, ...shownVideo, ...shownAudio, ...shownText, 'pdf']);
export const viewable = (name) => shown.has(extension(name));
export const isPicture = (item) => !item.dir && shownImages.includes(extension(item.name));
export const isSong = (item) => !item.dir && shownAudio.includes(extension(item.name));
export const isArchive = (item) => !item.dir && extension(item.name) === 'zip';

let viewer = null;
export const previewOpen = () => viewer !== null;
export const closePreview = () => viewer?.close();

function cannot(item, message) {
  return el('div', { class: 'no-preview' },
    fileIcon(item, 'big'),
    el('p', { text: message }),
    el('button', { class: 'button primary', onclick: () => downloadFile(item.path, item.name) }, 'Download'));
}

function body(item) {
  const ext = extension(item.name);
  const src = urls.view(item.path);
  const failed = (node, message) => node.addEventListener('error', () => node.replaceWith(cannot(item, message)));
  if (shownImages.includes(ext)) {
    const img = el('img', { src, alt: item.name, class: 'fit', onclick: () => img.classList.toggle('fit') });
    failed(img, 'This picture cannot be shown.');
    return img;
  }
  if (shownVideo.includes(ext)) {
    const video = el('video', { src, controls: true, autoplay: true, playsInline: true });
    failed(video, 'This browser cannot play this video. Download it instead.');
    return video;
  }
  if (shownAudio.includes(ext)) {
    const audio = el('audio', { src, controls: true, autoplay: true });
    failed(audio, 'This browser cannot play this audio. Download it instead.');
    return el('div', { class: 'audio-box' }, fileIcon(item, 'big'), audio);
  }
  if (ext === 'pdf') {
    // Phone browsers do not show PDFs inside a page.
    if (!navigator.pdfViewerEnabled) {
      const box = cannot(item, 'This browser cannot show PDFs here.');
      box.append(el('a', { class: 'button', href: src, target: '_blank', rel: 'noopener', text: 'Open in new tab' }));
      return box;
    }
    return el('iframe', { src, title: item.name });
  }
  if (shownText.includes(ext)) {
    const pre = el('pre', { text: 'Loading…' });
    fetch(src, item.size > TEXT_LIMIT ? { headers: { Range: `bytes=0-${TEXT_LIMIT - 1}` } } : {})
      .then((r) => { if (!r.ok) throw new Error(); return r.text(); })
      .then((text) => {
        pre.textContent = text + (item.size > TEXT_LIMIT ? `\n\n… only the first ${formatSize(TEXT_LIMIT)} is shown.` : '');
      })
      .catch(() => pre.replaceWith(cannot(item, 'This file could not be loaded.')));
    return pre;
  }
  const reason = kindOf(item) === 'video' ? 'This video format cannot be played in a browser.' : 'No preview is available.';
  return cannot(item, reason);
}

export function preview(item, siblings) {
  closePreview();
  // A ZIP file is opened like a folder.
  if (isArchive(item)) return browseArchive(item);
  // Two things must not sound at once.
  if ([...shownAudio, ...shownVideo].includes(extension(item.name))) player.pause();
  const returnTo = document.activeElement;
  const items = siblings.length ? siblings : [item];
  let index = Math.max(0, items.findIndex((i) => i.path === item.path));

  const name = el('span', { class: 'name' });
  const stage = el('div', { class: 'stage' });
  const count = el('span', { class: 'count' });
  const arrow = (side, step) => el('button', {
    class: 'arrow ' + side, 'aria-label': step < 0 ? 'Previous' : 'Next', onclick: () => show(index + step),
  }, icon(side));
  const previous = arrow('left', -1);
  const next = arrow('right', 1);
  const close = el('button', { class: 'icon-button', 'aria-label': 'Close preview', onclick: () => box.close() }, icon('close'));
  const box = el('dialog', { class: 'viewer' },
    el('header', {},
      close, name, count,
      el('button', {
        class: 'icon-button', 'aria-label': 'Download',
        onclick: () => downloadFile(items[index].path, items[index].name),
      }, icon('download'))),
    stage, previous, next);

  function show(to) {
    if (to < 0 || to >= items.length) return;
    index = to;
    const current = items[index];
    name.textContent = current.name;
    count.textContent = items.length > 1 ? `${index + 1} / ${items.length}` : '';
    previous.hidden = index === 0;
    next.hidden = index === items.length - 1;
    stage.replaceChildren(body(current));
  }

  box.addEventListener('keydown', (event) => {
    // The arrows seek inside a focused video.
    if (event.target.closest('video, audio, pre')) return;
    if (event.key === 'ArrowLeft') show(index - 1);
    else if (event.key === 'ArrowRight') show(index + 1);
  });
  stage.addEventListener('click', (event) => { if (event.target === stage) box.close(); });
  let startX = null;
  stage.addEventListener('touchstart', (e) => { startX = e.touches.length === 1 ? e.touches[0].clientX : null; }, { passive: true });
  stage.addEventListener('touchend', (e) => {
    if (startX === null || e.target.closest('video, audio, pre, img:not(.fit)')) return;
    const moved = e.changedTouches[0].clientX - startX;
    if (Math.abs(moved) > 60) show(index + (moved < 0 ? 1 : -1));
  });
  box.addEventListener('close', () => {
    box.remove();
    if (viewer === box) viewer = null;
    if (returnTo?.isConnected) returnTo.focus({ preventScroll: true });
  });

  viewer = box;
  document.body.append(box);
  box.showModal();
  close.focus();
  show(index);
}
