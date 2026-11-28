// Small line charts of a machine's history, with a crosshair, a tooltip and a
// table of the same figures.

import { el } from './ui.js';

const SVG = 'http://www.w3.org/2000/svg';
const WIDTH = 1000;
const HEIGHT = 200;

function svg(tag, attributes) {
  const node = document.createElementNS(SVG, tag);
  for (const [key, value] of Object.entries(attributes)) node.setAttribute(key, value);
  return node;
}

const clock = (seconds) => new Date(seconds * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });

// A round number a little above v, so that the axis labels are easy to read.
function niceCeiling(v, binary) {
  if (binary) {
    let unit = 1;
    while (v / unit > 1024) unit *= 1024;
    return niceCeiling(v / unit, false) * unit;
  }
  const power = 10 ** Math.floor(Math.log10(v || 1));
  return [1, 2, 4, 5, 8, 10].map((m) => m * power).find((n) => n >= v) ?? 10 * power;
}

// options: title, axis (its name), series [{key, label}], format(value), unit,
// max (fixed top of the axis), binary (round the axis in steps of 1024), floor
// (smallest top).
export function chart(options) {
  const { title, series } = options;
  const format = options.format;
  const full = (v) => format(v) + (options.unit ?? '');
  const plot = el('div', { class: 'plot', tabindex: '0', role: 'img' });
  const yAxis = el('div', { class: 'y-axis', 'aria-hidden': 'true' });
  const xAxis = el('div', { class: 'x-axis', 'aria-hidden': 'true' });
  const cross = el('div', { class: 'crosshair', hidden: true });
  const tip = el('div', { class: 'tip', hidden: true });
  const empty = el('div', { class: 'chart-empty', text: 'Collecting data…' });
  const table = el('div', { class: 'chart-table', hidden: true });
  const toggle = el('button', {
    class: 'link', 'aria-pressed': 'false', onclick: () => {
      table.hidden = !table.hidden;
      toggle.setAttribute('aria-pressed', String(!table.hidden));
      toggle.textContent = table.hidden ? 'Table' : 'Hide table';
      drawTable();
    },
  }, 'Table');
  const legend = el('div', { class: 'legend' }, ...series.map((s, i) => el('span', {}, el('i', { class: `key s${i + 1}` }), s.label)));
  const node = el('figure', { class: 'chart xpanel' },
    el('figcaption', {}, el('h2', { text: title }), legend, toggle),
    el('div', { class: 'chart-body' }, el('span', { class: 'axis-name', text: options.axis ?? '' }), yAxis,
      el('div', { class: 'plot-box' }, plot, cross, tip, empty), el('span'), el('span'), xAxis),
    table);

  let samples = [];
  let span = 3600;
  let start = 0;
  let pointed = -1;

  const left = (s) => Math.max(0, Math.min(100, ((s.time - start) / span) * 100));

  function drawTable() {
    if (table.hidden) return;
    const head = el('tr', {}, el('th', { text: 'Time' }), ...series.map((s) => el('th', { text: s.label })));
    const rows = samples.slice(-30).reverse().map((sample) =>
      el('tr', {}, el('td', { text: clock(sample.time) }), ...series.map((s) => el('td', { text: full(sample[s.key]) }))));
    table.replaceChildren(el('table', {}, el('thead', {}, head), el('tbody', {}, ...rows)));
  }

  function point(index) {
    pointed = Math.max(0, Math.min(samples.length - 1, index));
    const sample = samples[pointed];
    if (!sample) return;
    const x = left(sample);
    cross.style.left = x + '%';
    tip.style.left = x + '%';
    tip.classList.toggle('flip', x > 55);
    tip.replaceChildren(el('div', { class: 'tip-time', text: clock(sample.time) }),
      ...series.map((s, i) => el('div', {}, el('i', { class: `key s${i + 1}` }), el('strong', { text: full(sample[s.key]) }), el('span', { text: s.label }))));
    cross.hidden = tip.hidden = false;
  }
  const leave = () => {
    pointed = -1;
    cross.hidden = tip.hidden = true;
  };
  plot.addEventListener('pointermove', (event) => {
    if (!samples.length) return;
    const box = plot.getBoundingClientRect();
    const at = start + ((event.clientX - box.left) / box.width) * span;
    let best = 0;
    for (let i = 1; i < samples.length; i++) {
      if (Math.abs(samples[i].time - at) < Math.abs(samples[best].time - at)) best = i;
    }
    point(best);
  });
  plot.addEventListener('pointerleave', leave);
  plot.addEventListener('blur', leave);
  plot.addEventListener('keydown', (event) => {
    const step = { ArrowLeft: -1, ArrowRight: 1 }[event.key];
    if (!step) return;
    event.preventDefault();
    point(pointed < 0 ? samples.length - 1 : pointed + step);
  });

  node.update = (history, range) => {
    // Redrawing would move the figures from under the reader's pointer.
    if (pointed >= 0 && range * 1 === span) return;
    samples = history;
    span = range;
    const last = samples.at(-1);
    start = (last?.time ?? 0) - span;
    empty.hidden = samples.length > 1;

    const highest = Math.max(0, ...samples.flatMap((s) => series.map((line) => s[line.key])));
    const top = options.max?.(last) || niceCeiling(Math.max(highest, options.floor ?? 1), options.binary);
    const picture = svg('svg', { viewBox: `0 0 ${WIDTH} ${HEIGHT}`, preserveAspectRatio: 'none', 'aria-hidden': 'true' });
    const ticks = [0, 0.2, 0.4, 0.6, 0.8, 1];
    const times = [0, 0.25, 0.5, 0.75, 1];
    for (const t of times) picture.append(svg('line', { x1: t * WIDTH, x2: t * WIDTH, y1: 0, y2: HEIGHT, class: 'grid' }));
    for (const t of ticks) {
      const y = HEIGHT - t * HEIGHT;
      picture.append(svg('line', { x1: 0, x2: WIDTH, y1: y, y2: y, class: t ? 'grid' : 'base' }));
    }
    // A longer silence than this is shown as a gap, not joined by a line.
    const gap = span > 3600 ? 900 : 75;
    const x = (s) => (left(s) / 100) * WIDTH;
    const y = (v) => HEIGHT - Math.min(1, v / top) * HEIGHT;
    series.forEach((line, i) => {
      const runs = [];
      for (const s of samples) {
        const run = runs.at(-1);
        if (run && s.time - run.at(-1).time <= gap) run.push(s);
        else runs.push([s]);
      }
      for (const run of runs) {
        const points = run.map((s) => `${x(s).toFixed(1)},${y(s[line.key]).toFixed(1)}`).join(' L');
        picture.append(svg('path', { class: `area s${i + 1}`, d: `M${x(run[0])},${HEIGHT} L${points} L${x(run.at(-1))},${HEIGHT} Z` }));
        picture.append(svg('path', { class: `line s${i + 1}`, d: `M${points}${run.length === 1 ? ` L${points}` : ''}` }));
      }
    });
    plot.replaceChildren(picture);
    plot.setAttribute('aria-label', last
      ? `${title}. Latest: ${series.map((s) => `${s.label} ${full(last[s.key])}`).join(', ')}`
      : `${title}. No data yet.`);
    yAxis.replaceChildren(...ticks.map((t) => {
      const label = el('span', { text: format(t * top) });
      label.style.bottom = t * 100 + '%';
      return label;
    }));
    // Date above time, under each upright line.
    xAxis.replaceChildren(...(last ? times.map((t) => {
      const at = start + t * span;
      const label = el('span', {}, el('b', { text: new Date(at * 1000).toLocaleDateString('en-CA') }), el('b', { text: clock(at) }));
      label.style.left = t * 100 + '%';
      return label;
    }) : []));
    drawTable();
  };
  return node;
}
