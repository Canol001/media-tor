// The page a phone reaches by scanning the square code. Everything it needs is
// after the # in the address, which the browser never sends anywhere.

const given = new URLSearchParams(location.hash.slice(1));
const code = given.get('c') ?? '';
const fingerprint = given.get('f') ?? '';
const addresses = given.getAll('a').filter((a) => /^[a-z0-9.\-[\]:]+$/i.test(a));
const valid = /^[A-Z0-9-]{12,20}$/i.test(code) && /^[0-9a-f]{64}$/.test(fingerprint) && addresses.length > 0;
const $ = (id) => document.getElementById(id);

$('invalid').hidden = valid;
$('steps').hidden = !valid;
if (valid) {
  $('address').textContent = addresses[0];
  $('code').textContent = code;
  const query = new URLSearchParams([['c', code], ['f', fingerprint], ...addresses.map((a) => ['a', a])]);
  // Android's way of opening an installed app from a web page.
  $('open').href = `intent://pair?${query}#Intent;scheme=mediator;package=com.mediator.backup;end`;
}
