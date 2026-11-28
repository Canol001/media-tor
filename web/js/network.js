// The Devices page: this device's connection, the others it can reach, and,
// on a device allowed to, managing the whole network.

import { api } from './api.js';
import { el, icon, confirmAction, toast, formatSize } from './ui.js';

const REFRESH = 3000;

let timer = 0;
let view = 0; // changes when the page is left, so late answers are ignored
let parts = null;

export function hideNetwork() {
  view++;
  clearTimeout(timer);
  parts = null;
}

export function showNetwork(box) {
  hideNetwork();
  // Each part is redrawn only when what it shows changes, so that typing in a
  // form or reading a join key is never interrupted.
  parts = {};
  for (const name of ['notice', 'self', 'join', 'peers', 'manage']) parts[name] = el('div');
  box.replaceChildren(...Object.values(parts));
  poll(view);
}

async function poll(current) {
  clearTimeout(timer);
  try {
    const data = await api('GET', '/api/network');
    const manage = data.status?.manager
      ? await api('GET', '/api/network/devices').catch((error) => ({ error: error.message }))
      : null;
    if (current !== view) return;
    draw(data, manage);
  } catch (error) {
    if (current !== view) return;
    paint('notice', error.message, () => section(null, el('p', { class: 'error', text: error.message })));
  }
  if (current === view) timer = setTimeout(() => poll(current), REFRESH);
}

function paint(name, signature, build) {
  const part = parts[name];
  const key = JSON.stringify(signature);
  if (part.dataset.key === key) return;
  part.dataset.key = key;
  part.replaceChildren(...[build()].flat().filter(Boolean));
}

const section = (title, ...body) => el('section', {}, title ? el('h2', {}, ...[title].flat()) : null, ...body);
const text = (value) => el('p', { class: 'muted', text: value });

function button(label, run, cls = '') {
  return el('button', {
    class: 'button ' + cls,
    onclick: async (event) => {
      const node = event.currentTarget;
      node.disabled = true;
      try {
        await run();
      } catch (error) {
        toast(error.message);
      }
      node.disabled = false;
      if (parts) poll(view);
    },
  }, label);
}

const badge = (label, kind = '') => el('span', { class: 'badge ' + kind, text: label });

function device(name, detail, ...extra) {
  return el('div', { class: 'device' },
    icon('devices'),
    el('div', { class: 'who' }, el('strong', { text: name }), el('span', { text: detail })),
    ...extra);
}

function draw(data, manage) {
  const status = data.status;
  const joined = status && status.state !== 'not joined';
  const can = Boolean(data.canChange);

  paint('notice', [data.installed, data.owner, data.why], () => {
    if (!data.installed) {
      return section('Private network',
        text('The network agent is not installed or not running on this device.'),
        text('Install it with: sudo ./install.sh network files'));
    }
    if (!data.owner) return section('Private network', text('Only the owner of this device can see and manage its network.'));
    return data.why ? el('p', { class: 'notice', text: data.why[0].toUpperCase() + data.why.slice(1) + '.' }) : null;
  });
  if (!status) {
    for (const name of ['self', 'join', 'peers', 'manage']) paint(name, null, () => null);
    return;
  }

  paint('self', [status.state, status.error, status.name, status.address, status.server, status.relay, can], () => {
    if (!joined) return null;
    const off = status.state === 'disconnected' && !status.error;
    const dl = el('dl');
    for (const [label, value] of [
      ['Network address', status.address], ['Hub', status.server], ['Relay', status.relay ? 'Ready' : '—'],
    ]) dl.append(el('dt', { text: label }), el('dd', { text: value || '—' }));
    return section(
      [el('span', { text: 'This device' + (status.name ? `: ${status.name}` : '') }),
        badge(status.state, status.state === 'connected' ? 'good' : status.error ? 'bad' : '')],
      status.error ? el('p', { class: 'error', text: status.error }) : null,
      dl,
      can ? el('div', { class: 'actions' },
        button(off ? 'Connect' : 'Disconnect', () => api('POST', off ? '/api/network/up' : '/api/network/down'), off ? 'primary' : ''),
        button('Leave network', async () => {
          if (await confirmAction('Leave the network?', 'This device will need a new join key to return.', 'Leave')) {
            await api('POST', '/api/network/leave');
          }
        }, 'risky')) : null,
    );
  });

  paint('join', [joined, can], () => {
    if (joined) return null;
    if (!can) return section('Not joined', text('This device has not joined a network yet.'));
    const input = (name, label, placeholder, required = true) =>
      el('label', {}, label, el('input', { name, placeholder, required, autocomplete: 'off', spellcheck: 'false', autocapitalize: 'none' }));
    const submit = el('button', { class: 'button primary' }, 'Join');
    const form = el('form', {
      onsubmit: async (event) => {
        event.preventDefault();
        submit.disabled = true;
        try {
          await api('POST', '/api/network/join', {
            server: form.elements.server.value, key: form.elements.key.value.trim(), name: form.elements.device.value.trim(),
          });
        } catch (error) {
          toast(error.message);
        }
        submit.disabled = false;
        if (parts) poll(view);
      },
    },
    input('server', 'Hub address', 'https://hub.example.com:8443'),
    input('key', 'Join key', 'mtk_…'),
    input('device', 'Name for this device (optional)', '', false),
    el('div', { class: 'actions' }, submit));
    return section('Join your network', form);
  });

  paint('peers', [joined, status.peers.map((p) => [p.name, p.address, p.connected, p.relayed, formatSize(p.received), formatSize(p.sent)])], () => {
    if (!joined) return null;
    if (!status.peers.length) return section('Connected devices', text('No other devices yet.'));
    return section('Connected devices', ...status.peers.map((p) => device(
      p.name,
      `${p.address} · received ${formatSize(p.received)}, sent ${formatSize(p.sent)}`,
      p.connected ? badge(p.relayed ? 'relayed' : 'direct', p.relayed ? '' : 'good') : badge('no connection'),
    )));
  });

  paintManage(status, manage, joined, can);
}

function paintManage(status, manage, joined, can) {
  const part = parts.manage;
  if (!status.manager) {
    paint('manage', [joined, 'no'], () => joined && status.state === 'connected'
      ? section('All devices', text('To add and remove devices here, open the hub dashboard and choose “Allow managing” for this device.'))
      : null);
    return;
  }
  // The list and the join key have separate places, so refreshing the list
  // keeps the key on screen.
  if (part.dataset.key !== 'yes' + can) {
    part.dataset.key = 'yes' + can;
    const list = el('div');
    const command = el('pre', { hidden: true });
    const hint = el('p', { class: 'muted', hidden: true, text: 'Run this on the new device within one hour. The key works once and is shown only now.' });
    const auto = el('input', { type: 'checkbox' });
    const add = can ? [
      el('div', { class: 'actions' },
        button('Create join key', async () => {
          const { key } = await api('POST', '/api/network/keys', { autoApprove: auto.checked });
          command.textContent = `sudo mediator join -server ${status.server} -key ${key}`;
          command.hidden = hint.hidden = false;
        }, 'primary'),
        el('label', { class: 'check' }, auto, 'Approve automatically')),
      hint, command,
    ] : [];
    part.list = list;
    part.replaceChildren(section('All devices', list), section('Add a device', ...(add.length ? add : [text('Not available over this connection.')])));
  }
  const signature = JSON.stringify([manage.error, manage.nodes?.map((n) => [n.id, n.name, n.approved, n.online, n.manager])]);
  if (part.list.dataset.key === signature) return;
  part.list.dataset.key = signature;
  if (manage.error) {
    part.list.replaceChildren(el('p', { class: 'error', text: manage.error }));
    return;
  }
  const nodes = [...manage.nodes].sort((a, b) => a.approved - b.approved || a.name.localeCompare(b.name));
  part.list.replaceChildren(...nodes.map((n) => {
    const own = n.address === status.address;
    return device(
      n.name + (own ? ' (this device)' : ''),
      `${n.address} · ${n.os}${n.manager ? ' · manager' : ''}`,
      !n.approved ? badge('waiting for approval') : badge(n.online ? 'online' : 'offline', n.online ? 'good' : ''),
      can && !n.approved ? button('Approve', () => api('POST', `/api/network/devices/${n.id}/approve`), 'primary') : null,
      // Removing this device is "Leave network", above.
      can && !own ? button('Remove', async () => {
        if (await confirmAction(`Remove “${n.name}”?`, 'It will lose access to your network.', 'Remove')) {
          await api('DELETE', `/api/network/devices/${n.id}`);
        }
      }, 'risky') : null,
    );
  }));
}
