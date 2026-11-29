// The console around the apps: the resource tree on the left, the task log at
// the bottom, and the pages about the network and its devices.

import { api } from './api.js';
import { $, el, icon, formatSize, plural, confirmAction, toast } from './ui.js';
import { hashFor, keep, state } from './state.js';
import { chart } from './chart.js';
import { showNetwork, hideNetwork } from './network.js';

const REFRESH = 5000;        // while a console page is shown
const BACKGROUND = 15000;    // while it is not
const WEB_PORT = 8080;

const empty = () => ({ devices: [], network: null, local: null, activity: [] });

let session = 0;  // changes on sign-out, so late answers are ignored
let view = 0;     // changes with each page
let running = false;
let timer = 0;
let page = null;  // the update function of the page shown
let route = { place: 'overview', path: '' };
let span = 'hour';
let filter = '';
let tab = 'all';  // of the task log
let model = empty();
let onModel = () => {};

// Lets the top bar know what the signed-in person may do.
export const watchModel = (listener) => { onModel = listener; };

export function startConsole() {
  stopConsole();
  running = true;
  drawTree();
  drawTasks();
  poll(session);
}

export function stopConsole() {
  session++;
  running = false;
  clearTimeout(timer);
  hideConsole();
  model = empty();
  filter = '';
  $('resource-tree').replaceChildren();
  $('tasks').replaceChildren();
  delete $('resource-tree').dataset.key;
  onModel(model);
}

export function hideConsole() {
  view++;
  page = null;
  hideNetwork();
  $('console').replaceChildren();
}

// Called on every change of address, also for pages of the Files app.
export function markRoute(next) {
  route = next;
  drawTree();
}

export function showConsole(next) {
  hideConsole();
  const build = next.place === 'phones' ? phonesPage : next.place === 'activity' ? activityPage
    : next.place === 'devices' && next.path && next.path !== 'network' ? devicePage
      : next.place === 'devices' && next.path === 'network' ? connectPage : networkPage;
  page = build(next.path);
  page(model, view);
  if (running) poll(session); // fresh figures at once
}

// --- Data ---

const attempt = (request) => request.catch((error) => ({ failed: error.message }));
const good = (answer) => (answer && !answer.failed ? answer : null);

async function load() {
  const [network, local, activity] = await Promise.all([
    attempt(api('GET', '/api/network')),
    attempt(api('GET', '/api/system')),
    attempt(api('GET', '/api/activity')),
  ]);
  const status = good(network)?.status;
  const list = status?.manager ? good(await attempt(api('GET', '/api/network/devices'))) : null;
  const machine = good(local);
  return {
    network: good(network),
    local: machine,
    activity: good(activity)?.entries ?? [],
    devices: combine(status, list?.nodes, machine),
    problem: network.failed,
  };
}

// One list of devices from what this device, its network agent and the hub say.
function combine(status, nodes, machine) {
  const peers = new Map((status?.peers ?? []).map((p) => [p.address, p]));
  const here = {
    key: 'this', local: true, approved: true, online: true,
    name: status?.name || machine?.details?.hostname || 'This device',
    address: status?.address || '',
    stats: machine?.latest ?? null,
    manager: Boolean(status?.manager),
  };
  let others;
  if (nodes) {
    others = [];
    for (const n of nodes) {
      if (n.address === status.address) {
        Object.assign(here, { name: n.name, nodeId: n.id });
        continue;
      }
      others.push({
        key: n.id, nodeId: n.id, name: n.name, address: n.address,
        approved: n.approved, online: n.online, stats: n.stats, link: peers.get(n.address),
      });
    }
  } else {
    others = [...peers.values()].map((p) => ({
      key: 'peer-' + p.address, name: p.name, address: p.address,
      approved: true, online: p.connected, stats: null, link: p,
    }));
  }
  others.sort((a, b) => a.name.localeCompare(b.name));
  return [here, ...others];
}

async function poll(current) {
  clearTimeout(timer);
  try {
    const fresh = await load();
    if (current !== session) return;
    model = fresh;
    onModel(model);
    drawTree();
    drawTasks();
    await page?.(model, view);
  } catch (error) {
    if (current !== session) return;
    console.warn(error);
  }
  if (current !== session) return;
  clearTimeout(timer);
  timer = setTimeout(() => poll(current), page && !document.hidden ? REFRESH : BACKGROUND);
}

// Redraws a part of the page only when what it shows has changed.
function paint(node, signature, build) {
  const key = JSON.stringify(signature);
  if (node.dataset.key === key) return;
  node.dataset.key = key;
  node.replaceChildren(...[build()].flat().filter(Boolean));
}

// --- Formatting ---

const percent = (part, whole) => (whole ? (part / whole) * 100 : 0);
const pct = (v) => `${v < 100 ? v.toFixed(2) : Math.round(v)}%`;
const bytes = (v) => (v ? formatSize(v) : '0');
const rate = (v) => `${bytes(Math.round(v))}/s`;
const stamp = (seconds) => new Date(seconds * 1000).toLocaleString([], {
  month: 'short', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false,
});

function uptime(seconds) {
  const days = Math.floor(seconds / 86400);
  const clock = [Math.floor((seconds % 86400) / 3600), Math.floor((seconds % 3600) / 60), Math.floor(seconds % 60)]
    .map((v) => String(v).padStart(2, '0')).join(':');
  return days ? `${plural(days, 'day')} ${clock}` : clock;
}

function statusOf(d) {
  if (!d.approved) return ['Waiting for approval', 'warn'];
  if (d.online) return ['Online', 'good'];
  return ['Offline', 'bad'];
}
const flag = (kind, text) => el('span', { class: 'flag ' + kind }, el('i', { class: 'dot' }), text);
const badge = (d) => {
  const [text, kind] = statusOf(d);
  return flag(kind, text);
};

// A figure with a thin bar below, as in the summary panel.
function meter(name, label, value, detail) {
  const level = value >= 90 ? 'critical' : value >= 80 ? 'high' : '';
  const fill = el('i');
  fill.style.width = Math.min(100, value ?? 0) + '%';
  return el('div', { class: 'meter-row ' + level },
    el('div', {}, el('span', {}, icon(name), label),
      // The word accompanies the colour.
      el('span', { class: 'meter-value', text: `${level ? (level === 'high' ? 'High · ' : 'Critical · ') : ''}${detail}` })),
    el('div', { class: 'track', role: 'meter', 'aria-label': label, 'aria-valuenow': String(Math.round(value ?? 0)), 'aria-valuemin': '0', 'aria-valuemax': '100' }, fill));
}

function table(headings, rows, nothing) {
  return el('div', { class: 'table-box' }, el('table', {},
    el('thead', {}, el('tr', {}, ...headings.map((h) => el('th', { text: h })))),
    el('tbody', {}, ...(rows.length ? rows : [el('tr', { class: 'none' }, el('td', { colSpan: headings.length, text: nothing }))]))));
}
const row = (cells, onclick) => el('tr', {
  class: onclick ? 'clickable' : '', onclick, tabindex: onclick ? '0' : undefined,
  onkeydown: onclick ? (e) => { if (e.key === 'Enter') onclick(); } : undefined,
}, ...cells.map((c) => el('td', {}, c ?? '')));

const open = (path) => { location.hash = hashFor('devices', path); };

const panel = (title, tools, ...body) => el('section', { class: 'xpanel' },
  el('header', {}, el('h2', {}, ...[title].flat()), tools), el('div', { class: 'xbody' }, ...body));

const toolButton = (name, label, href, outside) => el('a', {
  class: 'tool', href, target: outside ? '_blank' : undefined, rel: outside ? 'noopener' : undefined,
}, icon(name), el('span', { text: label }));

// The title bar, section menu and body every console page has.
function frame(sections, current) {
  const title = el('div', { class: 'toolbar-title' });
  const tools = el('div', { class: 'toolbar-tools' });
  const body = el('div', { class: 'body' });
  $('console').replaceChildren(
    el('div', { class: 'toolbar' }, title, tools),
    el('div', { class: 'split' },
      el('nav', { class: 'sections', 'aria-label': 'Sections' }, ...sections.map(([id, label, name, href]) =>
        el('a', { class: id === current ? 'current' : '', href }, icon(name), label))),
      body));
  return { title, tools, body };
}

// --- Resource tree ---

function drawTree() {
  const tree = $('resource-tree');
  const files = !['overview', 'devices', 'activity', 'phones'].includes(route.place);
  let selected = 'network';
  if (files) selected = 'files';
  else if (route.place === 'phones') selected = 'phones';
  else if (route.place === 'devices' && route.path && route.path !== 'network') selected = route.path.split('/')[0];
  const devices = model.devices.length ? model.devices : [{ key: 'this', local: true, name: state.user ? 'This device' : '', online: true, approved: true }];

  paint(tree, [selected, devices.map((d) => [d.key, d.name, d.online, d.approved])], () => {
    const item = (key, depth, name, label, href, status, parent) => {
      const link = el('a', { class: 'resource' + (key === selected ? ' current' : ''), href, 'aria-current': key === selected ? 'page' : undefined },
        parent ? icon('down', 'twisty') : el('span', { class: 'twisty' }),
        el('span', { class: 'resource-icon' }, icon(name), status ? el('i', { class: 'dot ' + status[1], title: status[0] }) : null),
        el('span', { class: 'label', text: label }));
      link.style.paddingLeft = 4 + depth * 16 + 'px';
      return link;
    };
    return [
      item('network', 0, 'network', 'My network', hashFor('overview'), null, true),
      ...devices.flatMap((d) => [
        item(d.key, 1, d.local ? 'monitor' : 'devices', d.name, hashFor('devices', d.key), statusOf(d), d.local),
        d.local ? item('files', 2, 'drive', 'Files', hashFor('drive'), null, false) : null,
        d.local ? item('phones', 2, 'phone', 'Backups', '#/phones', null, false) : null,
      ]),
    ];
  });
}

// --- Task log ---

function taskRows(entries) {
  const node = model.devices[0]?.name ?? '';
  return entries.map((e) => row([
    stamp(e.time), node, e.user,
    el('span', { class: 'wide', text: e.detail ? `${e.action}: ${e.detail}` : e.action }),
    e.error ? el('span', { class: 'flag bad', title: e.error }, el('i', { class: 'dot' }), `Error: ${e.error}`) : 'OK',
  ]));
}
const taskHeadings = ['Time ↓', 'Node', 'User name', 'Description', 'Status'];

function drawTasks() {
  const dock = $('tasks');
  if (!dock.firstChild) {
    let shown = true;
    try { shown = localStorage.getItem('mediator.dock') !== 'closed'; } catch { /* shown */ }
    const body = el('div', { class: 'tasks-body', hidden: !shown });
    const toggle = el('button', {
      class: 'collapse', 'aria-expanded': String(shown), 'aria-label': 'Show or hide the task log',
      onclick: () => {
        body.hidden = !body.hidden;
        toggle.setAttribute('aria-expanded', String(!body.hidden));
        toggle.replaceChildren(icon(body.hidden ? 'up' : 'down'));
        keep('dock', body.hidden ? 'closed' : 'open');
      },
    }, icon(shown ? 'down' : 'up'));
    const tabs = [['all', 'Tasks'], ['problems', 'Problems']].map(([id, label]) => el('button', {
      class: 'tab', 'aria-pressed': String(tab === id),
      onclick: (event) => {
        tab = id;
        for (const b of event.currentTarget.parentNode.querySelectorAll('.tab')) b.setAttribute('aria-pressed', String(b === event.currentTarget));
        drawTasks();
      },
    }, label));
    dock.replaceChildren(el('header', {}, ...tabs, toggle), body);
  }
  const entries = (tab === 'problems' ? model.activity.filter((e) => e.error) : model.activity).slice(0, 50);
  paint(dock.lastChild, [tab, model.devices[0]?.name, entries], () =>
    table(taskHeadings, taskRows(entries), tab === 'problems' ? 'No problems recorded.' : 'Nothing yet.'));
}

// --- The network ---

const networkSections = (current) => frame([
  ['summary', 'Summary', 'info', hashFor('overview')],
  ['connect', 'Connect & manage', 'network', hashFor('devices', 'network')],
  ['activity', 'Activity', 'list', hashFor('activity')],
  ['phones', 'Backups', 'phone', '#/phones'],
], current);

function ring(label, value, detail) {
  const radius = 46;
  const around = 2 * Math.PI * radius;
  const svg = (tag, attributes) => {
    const node = document.createElementNS('http://www.w3.org/2000/svg', tag);
    for (const [k, v] of Object.entries(attributes)) node.setAttribute(k, v);
    return node;
  };
  const picture = svg('svg', { viewBox: '0 0 120 120', role: 'img', 'aria-label': `${label}: ${Math.round(value)}%` });
  const circle = (cls, extra) => svg('circle', { cx: 60, cy: 60, r: radius, class: cls, ...extra });
  const text = svg('text', { x: 60, y: 66, 'text-anchor': 'middle' });
  text.textContent = `${Math.round(value)}%`;
  picture.append(circle('ring-track', {}), circle('ring-fill' + (value >= 90 ? ' critical' : value >= 80 ? ' high' : ''), {
    'stroke-dasharray': `${(Math.min(100, value) / 100) * around} ${around}`, transform: 'rotate(-90 60 60)',
  }), text);
  return el('div', { class: 'ring-box' }, el('strong', { text: label }), picture, el('span', { text: detail }));
}

function networkPage() {
  const { title, tools, body } = networkSections('summary');
  title.textContent = 'My network';
  tools.replaceChildren(toolButton('drive', 'Open Files', hashFor('drive')), toolButton('network', 'Connect & manage', hashFor('devices', 'network')));
  const notice = el('div');
  const health = el('div');
  const counts = el('div');
  const resources = el('div', { class: 'rings' });
  const list = el('div');
  body.replaceChildren(notice,
    el('div', { class: 'pgrid' }, panel('Health', null, health), panel('Devices', null, counts)),
    panel('Resources', null, resources),
    panel('Nodes', null, list));

  return (m) => {
    const approved = m.devices.filter((d) => d.approved);
    const online = approved.filter((d) => d.online).length;
    const waiting = m.devices.length - approved.length;
    const offline = approved.length - online;
    const stats = approved.map((d) => d.stats).filter(Boolean);
    const sum = (key) => stats.reduce((total, s) => total + s[key], 0);
    const loaded = Boolean(m.network);

    paint(notice, waiting, () => waiting
      ? el('a', { class: 'banner', href: hashFor('devices', 'network') }, icon('devices'), `${plural(waiting, 'device')} waiting for approval. Review`)
      : null);
    paint(health, [loaded, offline, m.problem], () => {
      const kind = !loaded ? '' : offline ? 'warn' : 'good';
      return el('div', { class: 'health ' + kind }, icon(offline ? 'info' : 'check'),
        el('strong', { text: m.problem ?? (!loaded ? 'Loading…' : offline ? `${plural(offline, 'device')} offline` : 'All devices online') }));
    });
    paint(counts, [online, offline, waiting], () => el('dl', { class: 'facts counts' },
      ...[['good', 'Online', online], ['bad', 'Offline', offline], ['warn', 'Waiting for approval', waiting]]
        .flatMap(([kind, name, n]) => [el('dt', {}, flag(kind, name)), el('dd', { text: String(n) })])));
    paint(resources, stats.map((s) => [Math.round(s.cpu), s.memUsed, s.diskUsed]), () => {
      if (!stats.length) return el('p', { class: 'muted', text: 'No figures yet.' });
      const cpu = sum('cpu') / stats.length;
      return [
        ring('CPU', cpu, `average of ${plural(stats.length, 'device')}`),
        ring('Memory', percent(sum('memUsed'), sum('memTotal')), `${bytes(sum('memUsed'))} of ${bytes(sum('memTotal'))}`),
        ring('Storage', percent(sum('diskUsed'), sum('diskTotal')), `${bytes(sum('diskUsed'))} of ${bytes(sum('diskTotal'))}`),
      ];
    });
    paint(list, m.devices.map((d) => [d.key, d.name, d.online, d.approved, d.stats?.time]), () =>
      table(['Name', 'Status', 'CPU usage', 'Memory usage', 'Disk usage', 'Uptime', 'Network address', 'Link'], m.devices.map((d) => {
        const s = d.stats;
        return row([
          el('span', { class: 'name-cell' }, icon(d.local ? 'monitor' : 'devices'), d.name + (d.local ? ' (this device)' : '')), badge(d),
          s ? pct(s.cpu) : '—', s ? pct(percent(s.memUsed, s.memTotal)) : '—',
          s?.diskTotal ? pct(percent(s.diskUsed, s.diskTotal)) : '—', s ? uptime(s.uptime) : '—', d.address || '—',
          d.local ? '—' : d.link?.connected ? (d.link.relayed ? 'Relayed' : 'Direct') : 'Not connected',
        ], () => open(d.key));
      }), 'No devices.'));
  };
}

function connectPage() {
  const { title, body } = networkSections('connect');
  title.textContent = 'My network';
  const box = el('div', { class: 'network' });
  body.replaceChildren(box);
  showNetwork(box);
  return () => {};
}

function activityPage() {
  const { title, body } = networkSections('activity');
  title.textContent = 'My network';
  const list = el('div');
  body.replaceChildren(panel('Activity on this device', null, list));
  return (m) => paint(list, m.activity, () => table(taskHeadings, taskRows(m.activity), 'Nothing yet.'));
}

// --- Phones and computers ---

// Chooses what a device may download.
function accessChoice(device, changed) {
  const choice = el('select', { class: 'range', 'aria-label': `What ${device.name} can download` },
    el('option', { value: 'own', text: 'Its own backup' }), el('option', { value: 'all', text: 'All files' }));
  choice.value = device.allFiles ? 'all' : 'own';
  choice.addEventListener('change', async () => {
    const all = choice.value === 'all';
    if (all && !await confirmAction(`Let “${device.name}” download all files?`,
      'Whoever holds that device can then read everything stored here, including other devices’ backups. Remove the device if it is lost.', 'Allow')) {
      choice.value = 'own';
      return;
    }
    const answer = await attempt(api('POST', `/api/phones/${device.id}/access`, { all }));
    if (answer?.failed) {
      choice.value = device.allFiles ? 'all' : 'own';
      toast(answer.failed);
    }
    changed();
  });
  return choice;
}

// A line of text with a button that copies it.
function copyRow(text) {
  const field = el('input', { readonly: true, value: text, onfocus: () => field.select() });
  const button = el('button', {
    type: 'button', class: 'button', onclick: async () => {
      field.select();
      // The clipboard is only offered to pages opened privately.
      try { await navigator.clipboard.writeText(text); } catch { document.execCommand('copy'); }
      button.textContent = 'Copied';
    },
  }, 'Copy');
  return el('span', { class: 'copy-row' }, field, button);
}

// Draws a QR code. It is dark on white in every theme, so cameras can read it.
function squareCode(rows) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  const side = rows.length + 8; // with the light border readers need
  svg.setAttribute('viewBox', `0 0 ${side} ${side}`);
  svg.setAttribute('class', 'qr');
  svg.setAttribute('role', 'img');
  svg.setAttribute('aria-label', 'QR code for adding a phone');
  const shape = (tag, attributes) => {
    const node = document.createElementNS('http://www.w3.org/2000/svg', tag);
    for (const [k, v] of Object.entries(attributes)) node.setAttribute(k, v);
    svg.append(node);
  };
  shape('rect', { width: side, height: side, fill: '#fff' });
  let path = '';
  rows.forEach((row, y) => [...row].forEach((dark, x) => { if (dark === '1') path += `M${x + 4} ${y + 4}h1v1h-1z`; }));
  shape('path', { d: path, fill: '#000' });
  return svg;
}

function phonesPage() {
  const { title, body } = networkSections('phones');
  title.textContent = 'Device backup';
  let windowsApp = false; // whether this server offers the Windows program
  const pairing = el('div', { class: 'pairing', hidden: true });
  const list = el('div');
  let expires = 0;
  let known = -1;
  const show = el('button', {
    class: 'button primary', onclick: async () => {
      const answer = await attempt(api('POST', '/api/phones/code'));
      pairing.hidden = false;
      if (answer.failed) {
        pairing.replaceChildren(el('p', { class: 'error', text: answer.failed }));
        return;
      }
      expires = new Date(answer.expires).getTime();
      const address = answer.addresses[0] ?? `(this computer’s home network address):${answer.port}`;
      pairing.replaceChildren(...[
        answer.qr ? el('div', { class: 'scan' }, squareCode(answer.qr),
          el('p', {}, el('strong', { text: 'Scan with the phone’s camera' }), 'Open the link it finds. Accept the one-time certificate warning, then follow the two steps.')) : null,
        // The same link connects a computer.
        windowsApp && answer.link ? el('label', { class: 'pair-link' },
          el('strong', { text: 'On a Windows computer, paste this link into MEDIA-TOR Backup' }),
          copyRow(answer.link)) : null,
        el('p', { class: 'muted', text: 'Or type these into the app:' }),
        el('dl', { class: 'facts' },
          el('dt', { text: 'Server address' }), el('dd', { text: address }),
          el('dt', { text: 'Pairing code' }), el('dd', {}, el('strong', { class: 'code', text: answer.code }))),
        el('p', { class: 'muted', text: 'Valid for 10 minutes, for one device.' }),
      ].filter(Boolean));
    },
  }, 'Show pairing code');
  const windowsLink = el('span', { hidden: true }, ' · ',
    el('a', { class: 'link', href: '/mediator-backup.exe', download: 'MediatorBackup.exe' }, 'Windows app'));
  body.replaceChildren(
    panel('Add a phone or computer', null,
      el('p', { text: 'Connect it to the same home network as this server, then:' }),
      show, pairing,
      el('p', { class: 'muted' }, 'Download: ',
        el('a', { class: 'link', href: '/mediator-backup.apk', download: 'mediator-backup.apk' }, 'Android app'), windowsLink)),
    panel('Paired devices', el('span', { class: 'muted', text: 'Files arrive in the “Phone backup” and “Computer backup” folders' }), list));

  return async (m, current) => {
    const answer = await attempt(api('GET', '/api/phones'));
    if (current !== view) return;
    if (answer.failed) {
      paint(list, answer.failed, () => el('p', { class: 'muted', text: 'Device backup is not switched on for this server.' }));
      return;
    }
    windowsApp = answer.windowsApp;
    windowsLink.hidden = !windowsApp;
    // A new device, or time running out, ends the code.
    if (!pairing.hidden && expires && (Date.now() > expires || (known >= 0 && answer.phones.length > known))) {
      pairing.hidden = true;
      expires = 0;
    }
    known = answer.phones.length;
    paint(list, answer.phones, () => table(['Device', 'Can download', 'Paired', 'Last seen', ''], answer.phones.map((p) => row([
      el('span', { class: 'name-cell' }, icon(p.kind === 'computer' ? 'monitor' : 'phone'), p.name),
      accessChoice(p, () => poll(session)),
      new Date(p.created).toLocaleString(), new Date(p.lastSeen).toLocaleString(),
      el('button', {
        class: 'link', onclick: async () => {
          if (!await confirmAction(`Remove “${p.name}”?`, 'It can no longer back up. Files already sent stay here.', 'Remove')) return;
          await attempt(api('DELETE', '/api/phones/' + p.id));
          poll(session);
        },
      }, 'Remove'),
    ])), 'No devices paired yet.'));
  };
}

// --- One device ---

function devicePage(path) {
  const [key, wanted = ''] = path.split('/');
  const sections = [
    ['summary', 'Summary', 'info'], ['services', 'Services', 'gear'], ['processes', 'Processes', 'activity'],
    ['disks', 'Disks', 'drive'], ['files', 'Files', 'folder'],
  ];
  const section = sections.some(([id]) => id === wanted) ? wanted : 'summary';
  const { title, tools, body } = frame(sections.map(([id, label, name]) => [id, label, name, hashFor('devices', `${key}/${id}`)]), section);
  const actions = el('div', { class: 'toolbar-actions' });
  const range = section === 'summary' ? el('select', { class: 'range', 'aria-label': 'Time range' },
    el('option', { value: 'hour', text: 'Hour (average)' }), el('option', { value: 'day', text: 'Day (average)' })) : null;
  if (range) range.value = span;
  tools.replaceChildren(...[actions, range].filter(Boolean));

  const content = { summary: summarySection, services: servicesSection, processes: processSection, disks: disksSection, files: filesSection }[section](body, range);

  return async (m, current) => {
    const device = m.devices.find((d) => d.key === key);
    title.textContent = device ? `Node '${device.name}'` : m.network ? 'Unknown device' : 'Loading…';
    paint(actions, device && [device.online, device.approved, device.address, device.local], () => device && [
      badge(device),
      device.local ? toolButton('drive', 'Open Files', hashFor('drive'))
        : toolButton('external', 'Open its web app', `http://${device.address}:${WEB_PORT}`, true),
      device.local ? toolButton('network', 'Network', hashFor('devices', 'network')) : null,
    ]);
    await content(m, device, current);
  };
}

// Why there are no figures for a device.
function missing(m, d) {
  if (!m.network) return 'Loading…';
  if (!d) return 'This device is not on your network.';
  if (d.local) return 'Only the owner of this device can see how it is doing.';
  if (!m.devices[0].manager) return 'To watch other devices from here, open the hub dashboard and choose “Allow managing” for this device.';
  if (!d.approved) return 'This device is waiting for approval.';
  return 'No current figures. The device is offline, or runs an older version of MEDIA-TOR.';
}

// Fetches a device's history and details, then draws them.
function withHealth(body, draw) {
  const message = el('p', { class: 'message', text: 'Loading…' });
  const content = el('div', { hidden: true });
  body.replaceChildren(message, content);
  return async (m, device, current) => {
    let health = null;
    if (device?.local) health = good(await attempt(api('GET', '/api/system?range=' + span)));
    else if (device?.nodeId && m.devices[0].manager) {
      health = good(await attempt(api('GET', `/api/network/devices/${device.nodeId}/stats?range=${span}`)));
    }
    if (current !== view) return;
    // Old figures stay on screen if one request fails.
    if (!health && !content.hidden && device?.online) return;
    const usable = Boolean(health?.details || health?.latest);
    message.hidden = usable;
    content.hidden = !usable;
    if (!usable) message.textContent = missing(m, device);
    else draw(content, health, device);
  };
}

function summarySection(body, range) {
  const stale = el('p', { class: 'banner', hidden: true, text: 'This device is not reporting at the moment. These are its last figures.' });
  const heading = el('span', { text: 'Summary' });
  const gauges = el('div', { class: 'gauges' });
  const facts = el('dl', { class: 'facts' });
  const charts = [
    chart({ title: 'CPU usage', axis: '%', series: [{ key: 'cpu', label: 'CPU usage' }, { key: 'iowait', label: 'IO delay' }], format: (v) => `${Math.round(v * 100) / 100}`, unit: '%', floor: 5 }),
    chart({ title: 'Server load', axis: 'Load average', series: [{ key: 'load1', label: 'Load average' }], format: (v) => `${Math.round(v * 100) / 100}`, floor: 1 }),
    chart({ title: 'Memory usage', axis: 'Bytes', series: [{ key: 'memTotal', label: 'Total' }, { key: 'memUsed', label: 'RAM usage' }], format: bytes, max: (last) => last?.memTotal }),
    chart({ title: 'Network traffic', axis: 'Per second', series: [{ key: 'netIn', label: 'netin' }, { key: 'netOut', label: 'netout' }], format: rate, binary: true, floor: 1024 }),
  ];
  const grid = el('div', {}, stale, el('div', { class: 'pgrid' }, panel(heading, null, gauges, facts), ...charts));
  let mounted = false;
  const update = withHealth(body, (content, health, device) => {
    if (!mounted) {
      content.replaceChildren(grid);
      mounted = true;
    }
    const d = health.details;
    const s = health.latest ?? health.history.at(-1);
    stale.hidden = Boolean(health.latest);
    heading.textContent = s ? `${device.name} (Uptime: ${uptime(s.uptime)})` : device.name;
    if (s) {
      paint(gauges, s, () => [
        meter('gear', 'CPU usage', s.cpu, `${pct(s.cpu)}${d ? ` of ${plural(d.cpus, 'CPU')}` : ''}`),
        meter('clock', 'IO delay', s.iowait, pct(s.iowait)),
        meter('list', 'Load average', percent(s.load1, d?.cpus), [s.load1, s.load5, s.load15].map((v) => v.toFixed(2)).join(', ')),
        s.battery >= 0 ? plain('info', 'Battery', `${s.battery}%${s.charging ? ', charging' : ''}`) : plain('info', 'Temperature', s.temp ? `${Math.round(s.temp)} °C` : 'unknown'),
        meter('grid', 'RAM usage', percent(s.memUsed, s.memTotal), `${pct(percent(s.memUsed, s.memTotal))} (${bytes(s.memUsed)} of ${bytes(s.memTotal)})`),
        meter('restore', 'SWAP usage', percent(s.swapUsed, s.swapTotal), s.swapTotal ? `${pct(percent(s.swapUsed, s.swapTotal))} (${bytes(s.swapUsed)} of ${bytes(s.swapTotal)})` : 'no swap'),
        meter('drive', '/ HD space', percent(s.diskUsed, s.diskTotal), s.diskTotal ? `${pct(percent(s.diskUsed, s.diskTotal))} (${bytes(s.diskUsed)} of ${bytes(s.diskTotal)})` : 'unknown'),
        s.battery >= 0 && s.temp ? plain('sun', 'Temperature', `${Math.round(s.temp)} °C`) : null,
      ]);
    }
    const values = [
      ['CPU(s)', d ? `${d.cpus} x ${d.cpuModel || d.arch}` : '—'],
      ['Kernel Version', d?.kernel || '—'],
      ['Boot Mode', d?.boot || '—'],
      ['System', d ? `${d.os} (${d.arch})` : '—'],
      ['Host name', d?.hostname || '—'],
      ['Network address', device.address || '—'],
      device.link ? ['Link', device.link.connected ? (device.link.relayed ? 'Relayed through the hub' : `Direct, ${device.link.endpoint}`) : 'Not connected'] : null,
    ].filter(Boolean);
    paint(facts, values, () => values.flatMap(([name, value]) => [el('dt', { text: name }), el('dd', { text: value })]));
    const seconds = span === 'day' ? 86400 : 3600;
    for (const c of charts) c.update(health.history, seconds);
  });
  let last = null;
  range.addEventListener('change', () => {
    span = range.value;
    if (last) update(...last);
  });
  return (m, device, current) => {
    last = [m, device, current];
    return update(m, device, current);
  };
}

// A figure without a bar.
const plain = (name, label, value) => el('div', { class: 'meter-row plain' },
  el('div', {}, el('span', {}, icon(name), label), el('span', { class: 'meter-value', text: value })));

function servicesSection(body) {
  return withHealth(body, (content, health) => {
    if (!content.firstChild) {
      const input = el('input', { type: 'search', class: 'filter', placeholder: 'Filter services', 'aria-label': 'Filter services', value: filter });
      const count = el('span', { class: 'muted' });
      const list = el('div');
      input.addEventListener('input', () => { filter = input.value; draw(list.services); });
      content.append(panel('Services', el('div', { class: 'panel-tools' }, count, input), list));
    }
    const count = content.querySelector('.panel-tools .muted');
    const list = content.querySelector('.xbody > div');
    const all = health.details?.services ?? [];
    const failed = all.filter((s) => s.state === 'failed').length;
    count.textContent = all.length ? `${all.length} running or failed${failed ? `, ${failed} failed` : ''}` : '';
    draw(all);
    function draw(services) {
      list.services = services;
      const wanted = filter.toLowerCase();
      const shown = services.filter((s) => (s.name + ' ' + s.description).toLowerCase().includes(wanted));
      paint(list, [wanted, shown], () => table(['Name', 'Status', 'Detail', 'Description'], shown.map((s) => row([
        s.name, flag(s.state === 'active' ? 'good' : s.state === 'failed' ? 'bad' : 'warn', s.state),
        s.detail, el('span', { class: 'wide', text: s.description }),
      ])), 'No services to show.'));
    }
  });
}

function processSection(body) {
  return withHealth(body, (content, health) => paint(content, health.details?.processes, () =>
    panel('Busiest programs', el('span', { class: 'muted', text: 'CPU is the share of one processor' }),
      table(['Name', 'PID', 'CPU usage', 'Memory'], (health.details?.processes ?? []).map((p) =>
        row([p.name, String(p.pid), pct(p.cpu), bytes(p.memory)])), 'No programs to show.'))));
}

function disksSection(body) {
  return withHealth(body, (content, health) => paint(content, health.details?.disks, () => {
    const disks = health.details?.disks ?? [];
    return panel('Disks', null, table(['Mount point', 'Device', 'Type', 'Size', 'Used', 'Free', 'Usage'], disks.map((d) => row([
      d.mount, d.device, d.type, bytes(d.total), bytes(d.used), bytes(d.total - d.used),
      meter('drive', 'Used', percent(d.used, d.total), pct(percent(d.used, d.total))),
    ])), 'No disks to show.'));
  }));
}

function filesSection(body) {
  return (m, device) => paint(body, device && [device.key, device.address], () => {
    if (!device) return el('p', { class: 'message', text: missing(m, device) });
    const here = device.local;
    return panel(here ? 'Files on this device' : `Files on ${device.name}`, null,
      el('p', { text: here ? 'Upload, preview and organise your files.'
        : 'If this device runs the Files app, open it from a device on your private network. Seeing every device’s files in one place is not built yet.' }),
      el('a', { class: 'button primary', href: here ? hashFor('drive') : `http://${device.address}:${WEB_PORT}`, target: here ? undefined : '_blank', rel: 'noopener' }, here ? 'Open Files' : 'Open its web app'));
  });
}
