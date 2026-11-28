// What the page is showing, shared between the modules.

function remember(key, fallback) {
  try {
    return localStorage.getItem('mediator.' + key) ?? fallback;
  } catch {
    return fallback;
  }
}

export function keep(key, value) {
  try {
    localStorage.setItem('mediator.' + key, value);
  } catch { /* a private window: forget it */ }
}

export const state = {
  user: '',
  // place: overview, devices, activity (the console); drive, recent, starred,
  // trash, search (the Files app)
  route: { place: 'overview', path: '' },
  items: [],          // everything in the place
  shown: [],          // after filtering and sorting, in screen order
  selected: new Set(), // keys
  anchor: null,       // where a shift-selection starts
  cursor: null,       // the item the keyboard is on
  view: remember('view', 'list'),
  sort: { by: remember('sort', 'name'), reverse: remember('reverse', '') === 'yes' },
  filter: { type: '', when: '' },
  details: false,
  autoDetails: false, // the panel was opened by clicking a picture
  keptDays: 30,
};

// Set by main.js, so other modules can ask for changes without importing it.
export const app = {
  go: () => {},          // show a route
  reload: async () => {}, // fetch the current place again
  changed: async () => {}, // files changed: refresh everything affected
  render: () => {},      // draw the items again
  selectionChanged: () => {},
};

export const keyOf = (item) => item.id || item.path;
export const selectedItems = () => state.shown.filter((item) => state.selected.has(keyOf(item)));

export const join = (dir, name) => (dir ? dir + '/' + name : name);
export const parentOf = (path) => path.slice(0, Math.max(0, path.lastIndexOf('/')));
export const nameOf = (path) => path.slice(path.lastIndexOf('/') + 1);
export const inside = (path, folder) => path === folder || path.startsWith(folder + '/');

export function hashFor(place, path = '') {
  const encoded = path.split('/').map(encodeURIComponent).join('/');
  if (place === 'drive' || place === 'search') return `#/${place}/${encoded}`;
  return place === 'devices' && path ? `#/devices/${encoded}` : `#/${place}`; // others have no path
}

// The first name like wanted that is not taken: "name", "name (2)", ...
export function freeName(wanted, taken) {
  const dot = wanted.lastIndexOf('.');
  const stem = dot > 0 ? wanted.slice(0, dot) : wanted;
  const ext = dot > 0 ? wanted.slice(dot) : '';
  let name = wanted;
  for (let n = 2; taken.has(name); n++) name = `${stem} (${n})${ext}`;
  return name;
}
