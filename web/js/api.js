// Requests to the server.

export class ApiError extends Error {
  constructor(message, status) {
    super(message);
    this.status = status;
  }
}

let signedOut = () => {};
export const onSignedOut = (handler) => { signedOut = handler; };

export async function api(method, url, body, signal) {
  const options = { method, headers: {}, signal };
  if (body instanceof Blob) {
    options.headers['Content-Type'] = 'application/octet-stream';
    options.body = body;
  } else if (body !== undefined) {
    options.headers['Content-Type'] = 'application/json';
    options.body = JSON.stringify(body);
  }
  let response;
  try {
    response = await fetch(url, options);
  } catch {
    throw new ApiError('Cannot reach the server', 0);
  }
  const data = response.status === 204 ? null : await response.json().catch(() => null);
  if (!response.ok) {
    if (response.status === 401 && !['/api/login', '/api/setup', '/api/me'].includes(url)) signedOut();
    throw new ApiError(data?.error || `Request failed (${response.status})`, response.status);
  }
  return data;
}

const query = (params) => new URLSearchParams(params).toString();

export const urls = {
  download: (path) => '/api/download?' + query({ path }),
  view: (path) => '/api/view?' + query({ path }),
  // One file from inside a ZIP file, to save, or with show to open.
  packed: (path, entry, show) => '/api/archive/file?' + query({ path, entry, ...(show ? { view: '1' } : {}) }),
  // The date in the address makes the browser fetch a changed picture again.
  thumb: (item) => '/api/thumb?' + query({ path: item.path, v: item.modified }),
};

export const list = async (path) => (await api('GET', '/api/files?' + query({ path }))).entries;
export const search = (q) => api('GET', '/api/search?' + query({ q }));
export const makeFolder = (path) => api('POST', '/api/folders', { path });
export const move = (from, to) => api('POST', '/api/move', { from, to });
export const copy = (from, to) => api('POST', '/api/copy', { from, to });
export const star = (paths, starred) => api('POST', '/api/star', { paths, starred });
export const trash = (path) => api('DELETE', '/api/files?' + query({ path }));
export const restore = (id) => api('POST', '/api/trash/' + id);
export const purge = (id) => api('DELETE', '/api/trash/' + id);

// Several items are fetched as one ZIP through a form, so that the browser
// writes it straight to disk.
export function downloadZip(paths) {
  const form = document.createElement('form');
  form.method = 'post';
  form.action = '/api/zip';
  for (const path of paths) {
    const input = document.createElement('input');
    input.type = 'hidden';
    input.name = 'path';
    input.value = path;
    form.append(input);
  }
  document.body.append(form);
  form.submit();
  form.remove();
}

export function downloadFile(path, name) {
  const link = document.createElement('a');
  link.href = urls.download(path);
  link.download = name;
  document.body.append(link);
  link.click();
  link.remove();
}
