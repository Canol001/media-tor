'use strict';

const $ = (id) => document.getElementById(id);
let timer = 0;

async function api(method, url, body) {
  const options = { method };
  if (body !== undefined) {
    options.headers = { 'Content-Type': 'application/json' };
    options.body = JSON.stringify(body);
  }
  const response = await fetch(url, options);
  const data = response.status === 204 ? null : await response.json().catch(() => null);
  if (!response.ok) {
    if (response.status === 401 && url !== '/api/login') showLogin();
    throw new Error(data?.error || `request failed (${response.status})`);
  }
  return data;
}

function showLogin() {
  clearInterval(timer);
  $('app').hidden = true;
  $('invite').hidden = true;
  $('command').textContent = '';
  $('login').hidden = false;
}

function showApp() {
  $('login').hidden = true;
  $('app').hidden = false;
  clearInterval(timer);
  timer = setInterval(refresh, 4000);
}

function element(tag, text, className) {
  const node = document.createElement(tag);
  if (text !== undefined) node.textContent = text;
  if (className) node.className = className;
  return node;
}

function button(label, className, task) {
  const node = element('button', label, className);
  node.addEventListener('click', () => act(task));
  return node;
}

function size(bytes) {
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let unit = 0;
  while (bytes >= 1024 && unit < units.length - 1) {
    bytes /= 1024;
    unit++;
  }
  return `${unit ? bytes.toFixed(1) : bytes} ${units[unit]}`;
}

function row(node) {
  const [text, style] = !node.approved ? ['Waiting for approval', 'warn']
    : node.online ? ['Online', 'good']
    : [node.lastSeen ? 'Offline since ' + new Date(node.lastSeen).toLocaleTimeString() : 'Offline', 'muted'];
  const actions = element('td');
  if (!node.approved) {
    actions.append(button('Approve', 'primary', () => api('POST', `/api/nodes/${node.id}/approve`)));
  }
  if (node.approved) {
    actions.append(button(node.manager ? 'Stop managing' : 'Allow managing', '', async () => {
      const question = `Let "${node.name}" add and remove devices? Only do this for a device you control.`;
      if (node.manager || confirm(question)) await api('POST', `/api/nodes/${node.id}/manager`, { manager: !node.manager });
    }));
  }
  actions.append(button('Remove', 'danger', async () => {
    if (confirm(`Remove "${node.name}" from the network?`)) await api('DELETE', `/api/nodes/${node.id}`);
  }));
  const tr = element('tr');
  tr.append(
    element('td', node.manager ? node.name + ' (manager)' : node.name),
    element('td', node.address),
    element('td', node.os),
    element('td', text, style),
    element('td', (node.endpoints || []).join(', '), 'muted wrap'),
    element('td', node.relay ? 'Ready' : '—', node.relay ? 'good' : 'muted'),
    actions,
  );
  return tr;
}

async function refresh() {
  const { subnet, nodes, relayedBytes } = await api('GET', '/api/nodes');
  $('subnet').textContent = relayedBytes === undefined ? subnet
    : `${subnet} · relayed ${size(relayedBytes)}`;
  // Devices waiting for approval come first.
  nodes.sort((a, b) => a.approved - b.approved || a.name.localeCompare(b.name));
  $('rows').replaceChildren(...nodes.map(row));
  $('empty').hidden = nodes.length > 0;
}

async function act(task) {
  $('message').textContent = '';
  try {
    await task();
    await refresh();
  } catch (error) {
    $('message').textContent = error.message;
  }
}

$('login-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.target;
  $('login-error').textContent = '';
  try {
    await api('POST', '/api/login', { password: form.password.value });
    form.reset();
    await refresh();
    showApp();
  } catch (error) {
    $('login-error').textContent = error.message;
  }
});

$('logout').addEventListener('click', async () => {
  await api('POST', '/api/logout').catch(() => {});
  showLogin();
});

$('new-key').addEventListener('click', () => act(async () => {
  const { key } = await api('POST', '/api/keys', { autoApprove: $('auto').checked });
  $('command').textContent = `sudo mediator join -server ${location.origin} -key ${key}`;
  $('invite').hidden = false;
}));

refresh().then(showApp).catch(showLogin);
