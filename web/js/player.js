// The music player. One audio element, never placed in the page, keeps playing
// while the page changes around it. Its controls appear in the side panel and,
// when that is closed, in the top bar.

import { urls } from './api.js';
import { el, icon } from './ui.js';
import { keep } from './state.js';

const audio = new Audio();
audio.preload = 'metadata';
try {
  const saved = Number(localStorage.getItem('mediator.volume') ?? 1);
  if (saved >= 0 && saved <= 1) audio.volume = saved;
} catch { /* full volume */ }

let tracks = [];
let index = -1;
let listener = () => {};

// Called when the track changes or the player stops.
export const onTrackChange = (fn) => { listener = fn; };
export const current = () => tracks[index] ?? null;
export const active = () => index >= 0;

export function play(item, playlist = [item]) {
  // Clicking the song already loaded must not start it again.
  if (current()?.path === item.path) {
    if (audio.paused) resume();
    return;
  }
  tracks = playlist.some((t) => t.path === item.path) ? playlist : [item];
  load(tracks.findIndex((t) => t.path === item.path));
}

function load(to) {
  if (!tracks[to]) return;
  index = to;
  problem = '';
  audio.src = urls.view(current().path);
  resume();
  if ('mediaSession' in navigator) {
    navigator.mediaSession.metadata = new MediaMetadata({ title: current().name, artist: 'MEDIA-TOR' });
  }
  draw();
  listener();
}

// A browser may refuse to start by itself; the play button then works.
const resume = () => audio.play().catch(() => draw());
export const pause = () => audio.pause();
const toggle = () => (audio.paused ? resume() : audio.pause());

export function stop() {
  if (!active()) return;
  tracks = [];
  index = -1;
  audio.pause();
  audio.removeAttribute('src');
  audio.load();
  draw();
  listener();
}

if ('mediaSession' in navigator) {
  // The keyboard's media keys.
  navigator.mediaSession.setActionHandler('previoustrack', () => load(index - 1));
  navigator.mediaSession.setActionHandler('nexttrack', () => load(index + 1));
}

// --- Controls ---

let problem = '';
let seeking = false;

function time(seconds) {
  if (!Number.isFinite(seconds)) return '–:––';
  const s = Math.floor(seconds);
  const minutes = Math.floor(s / 60) % 60;
  const hours = Math.floor(s / 3600);
  const tail = String(s % 60).padStart(2, '0');
  return hours ? `${hours}:${String(minutes).padStart(2, '0')}:${tail}` : `${minutes}:${tail}`;
}

function control(label, name, run) {
  const node = el('button', { class: 'icon-button', 'aria-label': label, title: label, onclick: run }, icon(name));
  node.show = (nextLabel, nextName) => {
    if (node.title === nextLabel) return;
    node.title = nextLabel;
    node.setAttribute('aria-label', nextLabel);
    node.replaceChildren(icon(nextName));
  };
  return node;
}

let panel = null;
let bar = null;

function buildPanel() {
  const title = el('div', { class: 'track-name' });
  const position = el('span', { class: 'position', text: '' });
  const seek = el('input', { type: 'range', class: 'seek', min: '0', max: '1000', value: '0', 'aria-label': 'Position in the song' });
  const now = el('span', { class: 'time', text: '0:00' });
  const length = el('span', { class: 'length', text: '–:––' });
  const previous = control('Previous song', 'previous', () => load(index - 1));
  const playing = control('Play', 'play', toggle);
  const next = control('Next song', 'next', () => load(index + 1));
  const volume = el('input', { type: 'range', class: 'volume', min: '0', max: '1', step: '0.05', value: String(audio.volume), 'aria-label': 'Volume' });
  const message = el('p', { class: 'error' });
  seek.addEventListener('pointerdown', () => { seeking = true; });
  addEventListener('pointerup', () => { seeking = false; });
  seek.addEventListener('input', () => {
    if (Number.isFinite(audio.duration)) audio.currentTime = (seek.value / 1000) * audio.duration;
  });
  volume.addEventListener('input', () => {
    audio.volume = Number(volume.value);
    keep('volume', volume.value);
  });
  const node = el('div', { class: 'player' },
    el('div', { class: 'player-head' }, icon('note'), el('div', {}, el('small', { text: 'Now playing' }), title)),
    seek,
    el('div', { class: 'player-times' }, now, position, length),
    el('div', { class: 'player-buttons' }, previous, playing, next, control('Stop', 'stop', stop),
      el('label', { class: 'volume-box' }, icon('volume'), volume)),
    message);
  node.refresh = () => {
    title.textContent = current()?.name ?? '';
    title.title = current()?.path ?? '';
    position.textContent = tracks.length > 1 ? `${index + 1} of ${tracks.length}` : '';
    now.textContent = time(audio.currentTime);
    length.textContent = time(audio.duration);
    if (!seeking) seek.value = String(audio.duration ? Math.round((audio.currentTime / audio.duration) * 1000) : 0);
    playing.show(audio.paused ? 'Play' : 'Pause', audio.paused ? 'play' : 'pause');
    previous.disabled = index <= 0;
    next.disabled = index >= tracks.length - 1;
    message.textContent = problem;
  };
  return node;
}

// The panel's controls. The same element is returned every time.
export function playerPanel() {
  panel ??= buildPanel();
  panel.refresh();
  return panel;
}

// Fills the small controls in the top bar; open shows the song in its folder.
export function setUpTopBar(node, open) {
  const playing = control('Play', 'play', toggle);
  const name = el('button', { class: 'track-name', onclick: () => open(current()) });
  node.replaceChildren(playing, name, control('Stop music', 'stop', stop));
  bar = { playing, name };
}

function draw() {
  panel?.refresh();
  if (bar) {
    bar.name.textContent = current()?.name ?? '';
    bar.playing.show(audio.paused ? 'Play' : 'Pause', audio.paused ? 'play' : 'pause');
  }
}

for (const event of ['play', 'pause', 'timeupdate', 'durationchange', 'loadedmetadata']) {
  audio.addEventListener(event, draw);
}
audio.addEventListener('ended', () => {
  if (index < tracks.length - 1) load(index + 1);
  else draw();
});
audio.addEventListener('error', () => {
  if (!active()) return;
  problem = 'This song cannot be played. It may have moved, or use a format this browser does not support.';
  draw();
});
