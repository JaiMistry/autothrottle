// The end-to-end scenario: a fresh install driven through its web UI
// against a real Jellyfin, Emby or Plex, qBittorrent, Transmission and
// Deluge.
// Checks are made on the download clients too: the page saying
// "throttled" proves nothing if qBittorrent was never told. Run by run.sh.
const fs = require('fs');
const http = require('http');
const path = require('path');
// In the Puppeteer image, the full package and its own Chrome; on a CI
// runner, puppeteer-core and the Chrome already installed there.
const puppeteer = (() => {
  try { return require('puppeteer'); } catch (e) { return require('puppeteer-core'); }
})();

const env = JSON.parse(fs.readFileSync(path.join(__dirname, '.state/env.json')));
const APP = env.autothrottle;
const MEDIA = env.media; // Jellyfin, Emby or Plex, whichever this run provisioned
const PLEX = MEDIA.kind === 'plex';
// The Plex test account's token: from the environment, never from disk.
const PLEX_TOKEN = process.env.PLEX_E2E_TOKEN || '';
const NAME = MEDIA.label;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

let failures = 0;
let step = 0;
// The first failure also prints AutoThrottle's event log as it stood
// then: what was throttled and restored, and why.
let eventLog = null;
const eventLogDumps = [];
function check(ok, what, detail = '') {
  console.log(`  ${ok ? 'PASS' : 'FAIL'}  ${what}${!ok && detail ? `\n          ${detail}` : ''}`);
  if (!ok && ++failures === 1 && eventLog) {
    eventLogDumps.push(eventLog().then(
      (rows) => console.log(`\n--- event log at the first failure, newest first ---\n${rows.join('\n')}\n`),
      (e) => console.log(`\n(event log unavailable: ${e.message})\n`)));
  }
}
function section(title) { console.log(`\n${++step}. ${title}`); }

async function until(what, fn, timeoutMs = 90000) {
  const deadline = Date.now() + timeoutMs;
  let last;
  while (Date.now() < deadline) {
    try { last = await fn(); if (last) return last; } catch (e) { last = e.message; }
    await sleep(1000);
  }
  return null;
}

// --- the outside world: a player, and the download clients ---------------

// Jellyfin and Emby take playback reports on their sessions API; Plex takes
// the timeline a client sends. Either way the server holds a real session.
const AUTH = `MediaBrowser Client="AutoThrottle E2E", Device="Living Room TV", DeviceId="e2e-player", Version="1.0.0", Token="${MEDIA.userToken}"`;
// A Jellyfin or Emby settings call: read, or write when given a body.
async function mediaServer(endpoint, body) {
  const res = await fetch(MEDIA.base + endpoint, {
    method: body ? 'POST' : 'GET',
    headers: { 'Content-Type': 'application/json', Authorization: AUTH, 'X-Emby-Authorization': AUTH, 'X-Emby-Token': MEDIA.userToken },
    body: body && JSON.stringify(body),
  });
  if (!res.ok) throw new Error(`${MEDIA.kind} ${endpoint}: ${res.status}`);
  return body ? null : res.json();
}
const mediaBrowserPlayer = {
  async send(endpoint, item, positionSeconds, paused) {
    const res = await fetch(MEDIA.base + endpoint, {
      method: 'POST',
      // Jellyfin reads Authorization; Emby reads its own header.
      headers: { 'Content-Type': 'application/json', Authorization: AUTH, 'X-Emby-Authorization': AUTH, 'X-Emby-Token': MEDIA.userToken },
      body: JSON.stringify({
        ItemId: item.id, PlayMethod: 'DirectStream', CanSeek: true,
        PositionTicks: Math.round(positionSeconds * 1e7), IsPaused: paused, PlaySessionId: 'e2e-1',
      }),
    });
    if (!res.ok) throw new Error(`${MEDIA.kind} ${endpoint}: ${res.status}`);
  },
  start(item, pos) { return this.send('/Sessions/Playing', item, pos, false); },
  progress(item, pos, paused) { return this.send('/Sessions/Playing/Progress', item, pos, paused); },
  stop(item, pos) { return this.send('/Sessions/Playing/Stopped', item, pos, false); },
};
const plexPlayer = {
  async send(state, item, positionSeconds) {
    const q = new URLSearchParams({
      ratingKey: item.id, key: `/library/metadata/${item.id}`, state,
      time: String(Math.round(positionSeconds * 1000)), duration: String(item.durationMs),
      identifier: 'com.plexapp.plugins.library', playQueueItemID: '1',
    });
    const res = await fetch(`${MEDIA.base}/:/timeline?${q}`, {
      headers: {
        'X-Plex-Token': PLEX_TOKEN, 'X-Plex-Client-Identifier': 'e2e-player', 'X-Plex-Product': 'Plex Web',
        'X-Plex-Device-Name': 'Living Room TV', 'X-Plex-Platform': 'Chrome', 'X-Plex-Device': 'Linux', 'X-Plex-Version': '4.0',
      },
    });
    if (!res.ok) throw new Error(`plex timeline ${state}: ${res.status}`);
  },
  start(item, pos) { return this.send('playing', item, pos); },
  progress(item, pos, paused) { return this.send(paused ? 'paused' : 'playing', item, pos); },
  stop(item, pos) { return this.send('stopped', item, pos); },
};
const player = PLEX ? plexPlayer : mediaBrowserPlayer;

// The library's film, and its one TV episode (the same video, filed as
// one): what follows an episode decides when its throttle lifts.
const MOVIE = { id: MEDIA.itemId, durationMs: MEDIA.durationMs };
const EPISODE = { id: MEDIA.episodeId, durationMs: MEDIA.episodeDurationMs };
// The show's last episode: nothing comes after it for autoplay to play.
const FINALE = { id: MEDIA.finaleId, durationMs: MEDIA.finaleDurationMs };
// A 90-second track in a music library, for the audio exemption.
const TRACK = { id: MEDIA.trackId, durationMs: MEDIA.trackDurationMs };
// A 90-second audiobook in its own library, on Jellyfin and Emby. Plex
// keeps audiobooks in a music library, as tracks, so the track covers it.
const BOOK = MEDIA.bookId ? { id: MEDIA.bookId, durationMs: MEDIA.bookDurationMs } : null;

// A player keeps reporting progress while it plays; this does the same.
// from is where it starts, in seconds.
function startPlayer(item = MOVIE, from = 60) {
  let position = from, paused = false;
  player.start(item, position);
  const timer = setInterval(() => {
    if (!paused) position += 2;
    player.progress(item, position, paused).catch(() => {});
  }, 2000);
  return {
    pause() { paused = true; return player.progress(item, position, true); },
    resume() { paused = false; return player.progress(item, position, false); },
    async stop() { clearInterval(timer); await player.stop(item, position); },
  };
}

// Approves a "Sign in with Plex" request the way the account owner would
// on plex.tv, using the test account's token.
async function approvePlexPin(code) {
  const res = await fetch('https://plex.tv/api/v2/pins/link', {
    method: 'PUT',
    headers: {
      'X-Plex-Token': PLEX_TOKEN, 'X-Plex-Client-Identifier': process.env.PLEX_E2E_CLIENT_ID || 'autothrottle-e2e',
      // plex.tv only lets its own web app approve a sign-in.
      'X-Plex-Product': 'Plex Web', Accept: 'application/json', 'Content-Type': 'application/x-www-form-urlencoded',
    },
    body: new URLSearchParams({ code }).toString(),
  });
  if (!res.ok) throw new Error(`approving the Plex sign-in: ${res.status} ${(await res.text()).slice(0, 120)}`);
}

const qbittorrent = {
  async login() {
    const res = await fetch(env.qbittorrent.base + '/api/v2/auth/login', {
      method: 'POST', headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
      body: `username=${env.qbittorrent.username}&password=${env.qbittorrent.password}`,
    });
    return (res.headers.get('set-cookie') || '').split(';')[0];
  },
  async limits() {
    const cookie = await this.login();
    const get = async (p) => Number(await (await fetch(env.qbittorrent.base + p, { headers: { Cookie: cookie } })).text());
    return { down: await get('/api/v2/transfer/downloadLimit'), up: await get('/api/v2/transfer/uploadLimit') };
  },
  async get(p) {
    return (await fetch(env.qbittorrent.base + p, { headers: { Cookie: await this.login() } })).json();
  },
  async post(p, form) {
    const res = await fetch(env.qbittorrent.base + p, {
      method: 'POST', headers: { Cookie: await this.login() }, body: new URLSearchParams(form),
    });
    if (!res.ok) throw new Error(`qbittorrent ${p}: ${res.status}`);
  },
  // Changes the limits behind AutoThrottle's back.
  async unlimit() {
    const cookie = await this.login();
    for (const p of ['/api/v2/transfer/setDownloadLimit', '/api/v2/transfer/setUploadLimit']) {
      await fetch(env.qbittorrent.base + p, {
        method: 'POST', headers: { Cookie: cookie, 'Content-Type': 'application/x-www-form-urlencoded' }, body: 'limit=0',
      });
    }
  },
};

// Stops and starts containers through the Docker socket run.sh mounts in.
// What Docker's HEALTHCHECK last said of a container.
function dockerHealth(container = 'e2e-autothrottle') {
  return new Promise((resolve, reject) => {
    const req = http.request({ socketPath: '/var/run/docker.sock', path: `/containers/${container}/json` }, (res) => {
      let body = '';
      res.on('data', (d) => { body += d; });
      res.on('end', () => {
        try { resolve(JSON.parse(body).State?.Health?.Status || 'none'); } catch (e) { reject(e); }
      });
    });
    req.on('error', reject);
    req.end();
  });
}

function docker(action, container = 'e2e-autothrottle') {
  return new Promise((resolve, reject) => {
    const req = http.request({ socketPath: '/var/run/docker.sock', method: 'POST', path: `/containers/${container}/${action}` }, (res) => {
      res.resume();
      res.on('end', () => (res.statusCode < 300 ? resolve() : reject(new Error(`docker ${action}: ${res.statusCode}`))));
    });
    req.on('error', reject);
    req.end();
  });
}

const transmission = {
  sid: '',
  async call(method, args) {
    const auth = 'Basic ' + Buffer.from(`${env.transmission.username}:${env.transmission.password}`).toString('base64');
    for (let attempt = 0; attempt < 2; attempt++) {
      const res = await fetch(env.transmission.base + '/transmission/rpc', {
        method: 'POST', headers: { Authorization: auth, 'X-Transmission-Session-Id': this.sid },
        body: JSON.stringify({ method, arguments: args }),
      });
      if (res.status === 409) { this.sid = res.headers.get('x-transmission-session-id'); continue; }
      return (await res.json()).arguments;
    }
    throw new Error('transmission handshake failed');
  },
  async limits() {
    const a = await this.call('session-get', { fields: ['speed-limit-down', 'speed-limit-down-enabled', 'speed-limit-up'] });
    return { down: a['speed-limit-down-enabled'] ? a['speed-limit-down'] : 0, up: a['speed-limit-up'] };
  },
};

// Each client's own speed scheduler, and what it is running at right now:
// alternative limits while its alternative speed is on.
const schedulers = {
  // On at every hour, and slowing the client as it is found.
  qBittorrent: {
    async turnOn() {
      await qbittorrent.post('/api/v2/app/setPreferences', { json: JSON.stringify({ scheduler_enabled: true, schedule_from_hour: 0, schedule_from_min: 0, schedule_to_hour: 23, schedule_to_min: 59, scheduler_days: 0, alt_dl_limit: 10240, alt_up_limit: 10240 }) });
      await qbittorrent.post('/api/v2/transfer/setSpeedLimitsMode', { mode: '1' });
    },
    turnOff: () => qbittorrent.post('/api/v2/app/setPreferences', { json: JSON.stringify({ scheduler_enabled: false }) }),
    async state() {
      const prefs = await qbittorrent.get('/api/v2/app/preferences');
      return { on: prefs.scheduler_enabled, slow: (await qbittorrent.get('/api/v2/transfer/speedLimitsMode')) === 1, alt: prefs.alt_dl_limit / 1024 };
    },
  },
  Transmission: {
    turnOn: () => transmission.call('session-set', { 'alt-speed-time-enabled': true, 'alt-speed-time-begin': 0, 'alt-speed-time-end': 1439, 'alt-speed-time-day': 127, 'alt-speed-down': 10, 'alt-speed-up': 10, 'alt-speed-enabled': true }),
    turnOff: () => transmission.call('session-set', { 'alt-speed-time-enabled': false }),
    async state() {
      const a = await transmission.call('session-get', { fields: ['alt-speed-time-enabled', 'alt-speed-enabled', 'alt-speed-down', 'alt-speed-up'] });
      return { on: a['alt-speed-time-enabled'], slow: a['alt-speed-enabled'], alt: a['alt-speed-down'], altUp: a['alt-speed-up'] };
    },
  },
  Deluge: {
    async turnOn() {
      const { cookie } = await deluge.call('', 'auth.login', [env.deluge.password]);
      await deluge.call(cookie, 'core.enable_plugin', ['Scheduler']);
      await sleep(2000);
      // Red at every hour: the plugin pauses the whole session.
      await deluge.call(cookie, 'scheduler.set_config', [{ button_state: Array.from({ length: 24 }, () => Array(7).fill(2)) }]);
    },
    async state() {
      const { cookie } = await deluge.call('', 'auth.login', [env.deluge.password]);
      const on = (await deluge.call(cookie, 'core.get_enabled_plugins')).body.result.includes('Scheduler');
      return { on, slow: (await deluge.call(cookie, 'core.is_session_paused')).body.result };
    },
  },
};

// Deluge's Web UI JSON-RPC, signed in with its password alone. In KiB/s,
// as AutoThrottle counts; -1 is unlimited.
const deluge = {
  async call(cookie, method, params = []) {
    const res = await fetch(env.deluge.base + '/json', {
      method: 'POST', headers: { 'Content-Type': 'application/json', Cookie: cookie },
      body: JSON.stringify({ method, params, id: 1 }),
    });
    return { cookie: (res.headers.get('set-cookie') || '').split(';')[0], body: await res.json() };
  },
  async limits() {
    const { cookie } = await this.call('', 'auth.login', [env.deluge.password]);
    const { body } = await this.call(cookie, 'core.get_config_values', [['max_download_speed', 'max_upload_speed']]);
    if (body.error) throw new Error('deluge: ' + body.error.message);
    const r = body.result;
    return { down: r.max_download_speed < 0 ? 0 : r.max_download_speed, up: r.max_upload_speed < 0 ? 0 : r.max_upload_speed };
  },
  // Changes the limits behind AutoThrottle's back.
  async unlimit() {
    const { cookie } = await this.call('', 'auth.login', [env.deluge.password]);
    const { body } = await this.call(cookie, 'core.set_config', [{ max_download_speed: -1, max_upload_speed: -1 }]);
    if (body.error) throw new Error('deluge: ' + body.error.message);
  },
};

// --- the browser ------------------------------------------------------------

const CHROME_ARGS = ['--no-sandbox', '--disable-dev-shm-usage'];

// Puppeteer only says Chrome timed out, so run the same Chrome by itself
// for a few seconds and print what it says.
function explainChromeFailure() {
  let chrome = process.env.PUPPETEER_EXECUTABLE_PATH;
  try { chrome ||= puppeteer.executablePath(); } catch (e) { /* none to try */ }
  if (!chrome) return;
  const { spawnSync } = require('child_process');
  const version = spawnSync(chrome, ['--version'], { encoding: 'utf8', timeout: 10000 });
  console.log(`\nChrome didn't start: ${chrome}, ${(version.stdout || '').trim() || 'version unknown'}`);
  const profile = fs.mkdtempSync(path.join(require('os').tmpdir(), 'chrome-'));
  const run = spawnSync(chrome, [...CHROME_ARGS, '--headless=new', '--remote-debugging-port=0',
    `--user-data-dir=${profile}`, 'about:blank'], { encoding: 'utf8', timeout: 20000 });
  const said = `${run.stdout || ''}${run.stderr || ''}`.trim().split('\n').slice(-40).join('\n');
  console.log(`--- Chrome run alone (${run.error ? 'still running after 20s' : `exited ${run.status ?? run.signal}`}) ---\n${said || '(no output)'}\n`);
}

(async () => {
  let browser;
  try {
    browser = await puppeteer.launch({
      args: CHROME_ARGS,
      executablePath: process.env.PUPPETEER_EXECUTABLE_PATH || undefined,
    });
  } catch (e) {
    explainChromeFailure();
    throw e;
  }
  console.log(`  browser: ${await browser.version()}`);
  const page = await browser.newPage();
  await page.setViewport({ width: 1440, height: 1000 });
  page.setDefaultTimeout(30000);
  const pageErrors = [];
  // A page can throw anything; a rejection with no reason arrives as undefined.
  page.on('pageerror', (e) => pageErrors.push(e instanceof Error ? e.message : `${page.url()}: threw ${String(e)}`));
  // The nesting guard warning means a page was aimed at part of a page.
  page.on('console', (m) => { if (m.text().includes('a full page was aimed at')) pageErrors.push(m.text()); });
  const oneShell = () => page.evaluate(() => document.querySelectorAll('.at-shell').length === 1 && document.querySelectorAll('.at-rail').length === 1);
  // Counts live-block fetches, to tell pushed updates from polling.
  let liveFetches = 0;
  page.on('request', (r) => { if (r.url().includes('/dashboard/live')) liveFetches++; });
  const stream = () => page.evaluate(() => document.documentElement.dataset.liveStream || '');

  eventLog = () => page.evaluate(async () => {
    const doc = new DOMParser().parseFromString(await (await fetch('/logs?per=50')).text(), 'text/html');
    return [...doc.querySelectorAll('.at-logrow')].map((r) => r.textContent.replace(/\s+/g, ' ').trim());
  });
  const at = () => new URL(page.url()).pathname;
  const text = (sel) => page.$eval(sel, (e) => e.innerText.replace(/\s+/g, ' ').trim()).catch(() => '');
  const navigate = (p) => page.goto(APP + p, { waitUntil: 'networkidle2' });
  async function fill(sel, value) {
    await page.$eval(sel, (e) => { e.value = ''; });
    await page.type(sel, value);
  }
  // Requests still waiting on a response, which is what keeps the network
  // from going idle: named when it never does.
  const unanswered = new Map();
  let lastRequestEvent = Date.now();
  let loading = null; // a page load not yet committed
  page.on('request', (r) => {
    // Loading a page cancels what the last one still had in flight, but
    // Puppeteer can miss the cancel of a request whose response had begun
    // and count it in flight for good, so its own idle wait never ends.
    if (r.isNavigationRequest() && r.frame() === page.mainFrame()) { unanswered.clear(); loading = r; }
    unanswered.set(r, Date.now());
    lastRequestEvent = Date.now();
  });
  // The old page keeps running until the new one commits, and a live update
  // landing in between sends a request the commit cancels, which Puppeteer
  // never reports either. Nothing of the new page is asked for before the
  // commit, so what is still waiting then belongs to the old one. Only a
  // page load commits: pushState navigates too, but cancels nothing.
  page.on('framenavigated', (f) => {
    if (f !== page.mainFrame() || !loading) return;
    loading = null;
    unanswered.clear();
  });
  const answered = (r) => { unanswered.delete(r); lastRequestEvent = Date.now(); };
  page.on('response', (r) => answered(r.request()));
  page.on('requestfailed', (r) => {
    if (r === loading) loading = null; // a page load that never commits
    answered(r);
  });
  // htmx-boosted submits swap over XHR; wait for the network to settle.
  // The quiet is timed from the end of the action, not its start: a click
  // on a busy runner can take longer than the quiet itself, which once let
  // a sign-up's page load land after the wait had ended.
  async function settle(action) {
    await action();
    const start = Date.now();
    while (unanswered.size || Date.now() - Math.max(start, lastRequestEvent) < 400) {
      if (Date.now() - start > 30000) {
        const waiting = [...unanswered].map(([r, t]) => `${r.method()} ${r.url()} (${Math.round((Date.now() - t) / 1000)}s)`);
        throw new Error(`Timed out after waiting 30000ms; unanswered: ${waiting.join(', ') || 'none, but requests kept coming'}`);
      }
      await sleep(50);
    }
  }
  const submit = (formSel) => settle(() => page.click(`${formSel} [data-submit]`));
  async function testConnection(formSel) {
    // A real mouse click, so focus moves the way it does for a person.
    const buttons = await page.$$(`${formSel} button`);
    for (const b of buttons) {
      if (/test connection/i.test(await b.evaluate((el) => el.textContent))) { await b.click(); break; }
    }
    // Wait past the "testing" placeholder for the answer.
    await page.waitForFunction((f) => {
      const r = document.querySelector(`${f} .at-testresult[data-state]`);
      return r && r.dataset.state !== 'testing';
    }, {}, formSel);
    return {
      state: await page.$eval(`${formSel} .at-testresult`, (e) => e.dataset.state),
      text: await text(`${formSel} .at-testresult`),
      canSave: await page.$eval(`${formSel} [data-submit]`, (b) => !b.disabled),
    };
  }
  // Add and edit forms open in a drawer over the Connections tables.
  async function openSheet(trigger) {
    if (!page.url().includes('tab=connections')) await navigate('/configuration?tab=connections');
    await settle(() => page.click(trigger));
    await page.waitForSelector('#sheet.open');
    await sleep(300); // let it finish sliding in before clicking inside it
  }
  const toast = () => page.$eval('#toasts', (e) => e.textContent.trim());
  const asking = () => page.$eval('#discard-dialog', (d) => d.open);
  // Esc, giving up whatever was changed.
  async function abandonSheet() {
    await page.keyboard.press('Escape');
    if (await asking()) await page.click('#discard-dialog [data-discard]');
    await sleep(300);
  }
  const addServer = '.at-addrow[hx-get="/configuration/media-servers/new"]';
  const addDownloader = '.at-addrow[hx-get="/configuration/downloaders/new"]';
  const sheetOpen = () => page.$eval('#sheet', (e) => e.classList.contains('open'));
  // Names in the saved-entries table; the type dropdown names types too.
  const savedNames = () => page.$$eval('tbody tr td:first-child', (cells) => cells.map((c) => c.innerText.trim()));
  const dashboard = async () => page.evaluate(() => ({
    hero: document.querySelector('#dash-live p')?.innerText.trim() || '',
    // Outside the live block: it rides along with each refresh, out of band.
    // textContent: CSS shows the label in capitals.
    pill: document.querySelector('#dash-pill')?.textContent.trim() || '',
    downloaders: [...document.querySelectorAll('.at-dlrow-wrap')].map((r) => r.dataset.state),
    sessionTime: document.querySelector('.at-session-time')?.textContent.trim() || '',
    paused: document.querySelector('.at-session-progress')?.dataset.paused === '1',
  }));

  try {
    section('First run');
    await navigate('/');
    check(at() === '/setup', 'a fresh install opens on the setup screen', at());
    check((await page.$eval('[data-submit]', (b) => b.disabled)), 'Create account waits for both fields');
    await fill('[name=username]', 'admin');
    await fill('[name=password]', 'e2e-password');
    await page.click('[data-reveal]');
    check((await page.$eval('[name=password]', (i) => i.type)) === 'text' && (await text('[data-reveal]')) === 'Hide',
      'Show reveals the password');
    await page.click('[data-reveal]');
    await settle(() => page.click('button[type=submit]'));
    check(at() === '/', 'setup creates the account and signs in', at());
    check((await page.content()).includes('Nothing configured yet'), 'the empty Dashboard says nothing is configured');

    section('Media server');
    await openSheet(addServer);
    await page.select('#ms-form [name=type]', MEDIA.kind);
    await fill('#ms-form [name=name]', NAME);
    await fill('#ms-form [name=url]', MEDIA.internal);
    // Plex's token goes in its X-Plex-Token pane; Jellyfin and Emby take an API key.
    const keyField = PLEX ? '#ms-form [name=token]' : '#ms-form [name=api_token]';
    const goodKey = PLEX ? PLEX_TOKEN : MEDIA.apiKey;
    await fill(keyField, 'not-the-key');
    let result = await testConnection('#ms-form');
    check(result.state === 'failed' && !result.canSave, `a wrong ${PLEX ? 'token' : 'API key'} fails the test and blocks saving`, JSON.stringify(result));
    if (PLEX) {
      // Sign in with Plex, approved on plex.tv as the account owner would.
      await page.$eval(keyField, (e) => { e.value = ''; });
      await page.click('#ms-form [data-credtab="signin"]');
      await page.click('#ms-form [data-plexstart]');
      const authUrl = await page.waitForSelector('.at-plexsignin[data-authurl]').then((el) => el.evaluate((e) => e.dataset.authurl));
      const pin = new URLSearchParams(authUrl.split('#?')[1]);
      // For cleanup, which removes only this run's sign-ins while another
      // run may share the account. Without it they go once an hour old.
      try {
        fs.appendFileSync(path.join(__dirname, '.state/plex-signins'), pin.get('clientID') + '\n');
      } catch (err) {
        console.log(`      (could not note the sign-in for cleanup: ${err.message})`);
      }
      await approvePlexPin(pin.get('code'));
      const signedIn = await page.waitForSelector('.at-plexsignin[data-state="done"]', { timeout: 30000 }).catch(() => null);
      check(!!signedIn, 'Sign in with Plex picks up the approval by itself');
      // Plex closes its window once approved; the sign-in must survive that.
      // The app may already have closed it, between listing and closing.
      for (const p of await browser.pages()) if (p !== page) await p.close().catch(() => {});
      await sleep(4500);
      check(!!(await page.$('.at-plexsignin[data-state="done"]')), 'and survives the Plex window closing');
    } else {
      await fill(keyField, goodKey);
      check(!(await page.$('#ms-form .at-testresult[data-state="connected"]')), 'editing a field retires an old result');
    }
    result = await testConnection('#ms-form');
    check(result.state === 'connected' && result.canSave, `the right ${PLEX ? 'sign-in' : 'API key'} passes and allows saving`, JSON.stringify(result));
    await submit('#ms-form');
    check((await savedNames()).includes(NAME), 'the server is saved', JSON.stringify(await savedNames()));
    await sleep(300);
    check(!(await sheetOpen()), 'saving closes the drawer');
    check((await toast()) === `${NAME} added`, 'and says what was added', await toast());

    await openSheet(addServer);
    await page.select('#ms-form [name=type]', MEDIA.kind);
    await fill('#ms-form [name=name]', `${NAME} again`);
    await fill('#ms-form [name=url]', MEDIA.internal + '/');
    await fill(keyField, goodKey);
    await testConnection('#ms-form');
    await submit('#ms-form');
    check((await text('#sheet-error .at-alert')).includes('already added'), 'adding the same server twice is refused with a reason', await text('#sheet-error .at-alert'));
    check(await sheetOpen() && (await page.$eval('#ms-form [name=name]', (e) => e.value)) === `${NAME} again`,
      'the refusal leaves the drawer open with what was typed');
    await abandonSheet();
    check(!(await sheetOpen()), 'Esc closes the drawer');
    check((await savedNames()).filter((n) => n.startsWith(NAME)).length === 1, 'and nothing was added');

    // The container's own name reaches the same server by another address.
    await openSheet(addServer);
    await page.select('#ms-form [name=type]', MEDIA.kind);
    await fill('#ms-form [name=name]', `${NAME} elsewhere`);
    await fill('#ms-form [name=url]', MEDIA.internal.replace('//', '//e2e-'));
    await fill(keyField, goodKey);
    await testConnection('#ms-form');
    await submit('#ms-form');
    check((await text('#sheet-error .at-alert')).includes(`same server as "${NAME}"`),
      'the same server under another address is refused, by the ID it reports', await text('#sheet-error .at-alert'));
    await abandonSheet();
    check((await savedNames()).filter((n) => n.startsWith(NAME)).length === 1, 'and nothing was added');

    section('Download clients');
    for (const [name, type, conf, down, up, port] of [
      ['qBittorrent', 'qbittorrent', env.qbittorrent, 1500, 300, 8080],
      ['Transmission', 'transmission', env.transmission, 900, 180, 9091],
      ['Deluge', 'deluge', env.deluge, 1200, 240, 8112],
    ]) {
      await openSheet(addDownloader);
      await page.select('#dl-form [name=type]', type);
      const example = await page.$eval('#dl-form [name=url]', (e) => e.placeholder);
      check(example.endsWith(`:${port}`), `the address example uses ${name}'s port`, example);
      await fill('#dl-form [name=name]', name);
      await fill('#dl-form [name=url]', conf.internal);
      if (conf.username) await fill('#dl-form [name=username]', conf.username);
      else {
        check(await page.$eval('#dl-form [name=username]', (e) => e.disabled && !!e.closest('[hidden]')), `${name} asks for no username`);
        await fill('#dl-form [name=password]', 'wrong-password');
        result = await testConnection('#dl-form');
        check(result.state === 'failed' && /the password was rejected/.test(result.text) && !/username/i.test(result.text),
          `a wrong ${name} password fails, and says so`, JSON.stringify(result));
        check(await page.$eval('#dl-form [name=password]', (e) => e.classList.contains('at-input--invalid')), 'and outlines the password');
      }
      await fill('#dl-form [name=password]', conf.password);
      await fill('#dl-form [name=backup_download_limit]', String(down));
      await fill('#dl-form [name=backup_upload_limit]', String(up));
      result = await testConnection('#dl-form');
      check(result.state === 'connected', `${name} connects`, JSON.stringify(result));
      await submit('#dl-form');
      check((await savedNames()).includes(name), `${name} is saved`, JSON.stringify(await savedNames()));
    }

    section('Mappings');
    await navigate('/configuration?tab=mappings');
    check((await page.$$('.at-matrix-cell[aria-pressed="true"]')).length === 3, 'new pairings start as Throttle');
    for (const name of ['Transmission', 'Deluge']) {
      await page.click(`.at-matrix-cell[title="Leave ${name} at its default rate when ${NAME} plays"]`);
      await page.waitForSelector(`.at-matrix-cell[aria-pressed="false"][title="Throttle ${name} when ${NAME} plays"]`);
      check((await page.$$('.at-matrix-cell[aria-pressed="true"]')).length === 2, `a pairing can be switched off (${name})`);
      await page.click(`.at-matrix-cell[title="Throttle ${name} when ${NAME} plays"]`);
      await page.waitForSelector(`.at-matrix-cell[aria-pressed="true"][title="Leave ${name} at its default rate when ${NAME} plays"]`);
      check((await page.$$('.at-matrix-cell[aria-pressed="true"]')).length === 3, 'and back on');
    }

    section('Idle');
    await navigate('/');
    const idle = await until('the idle state', async () => {
      const d = await dashboard();
      return d.hero === 'Nothing is throttled' && d.downloaders.every((s) => s === 'normal') ? d : null;
    }, 30000);
    check(!!idle, 'the Dashboard says nothing is throttled', JSON.stringify(await dashboard()));
    const healthy = await until('Docker to call it healthy', async () => ((await dockerHealth()) === 'healthy' ? true : null), 60000);
    check(!!healthy, 'Docker\'s health check calls it healthy', await dockerHealth());
    check((await qbittorrent.limits()).down === 0, 'qBittorrent is unlimited');
    check((await transmission.limits()).down === 0, 'Transmission is unlimited');
    check((await deluge.limits()).down === 0, 'Deluge is unlimited');

    section('Live stream');
    const opened = await until('the stream to open', async () => (await stream()) === 'open', 15000);
    check(!!opened, 'the Dashboard opens a live stream', await stream());
    liveFetches = 0;
    // Longer than one 5-second poll: a page polling would show it.
    await sleep(7000);
    check(liveFetches === 0, 'with the stream up and nothing happening, the Dashboard does not poll', `${liveFetches} fetches in 7s`);
    // A tab in the background lets its stream go, and picks it up again.
    await page.evaluate(() => {
      Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' });
      document.dispatchEvent(new Event('visibilitychange'));
    });
    check((await stream()) === 'closed', 'a hidden tab closes its stream', await stream());
    liveFetches = 0;
    await page.evaluate(() => {
      Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'visible' });
      document.dispatchEvent(new Event('visibilitychange'));
    });
    const reopened = await until('the stream to reopen', async () => (await stream()) === 'open', 15000);
    check(!!reopened && liveFetches >= 1, 'coming back reopens it and catches up at once', `${await stream()}, ${liveFetches} fetches`);

    section('Playback starts — watched live, no reloads');
    const player = startPlayer();
    // From qBittorrent being limited to the page saying so: the app's own latency.
    let appliedAt = 0;
    while (!appliedAt) {
      if ((await qbittorrent.limits()).down === 1500 * 1024) appliedAt = Date.now();
      else await sleep(100);
    }
    let shownAt = 0;
    while (!shownAt && Date.now() - appliedAt < 30000) {
      if ((await dashboard()).downloaders.every((s) => s === 'throttled')) shownAt = Date.now();
      else await sleep(100);
    }
    const throttled = shownAt ? await dashboard() : null;
    check(!!throttled, 'every client shows as throttled without a reload', JSON.stringify(await dashboard()));
    check(shownAt && shownAt - appliedAt < 1500, 'the page shows the throttle within 1.5s of it landing', `${shownAt - appliedAt}ms`);
    console.log(`        (${shownAt - appliedAt}ms after qBittorrent was limited)`);
    console.log(`      (shown ${shownAt - appliedAt}ms after it landed)`);
    check(/throttled/.test((await dashboard()).hero), 'the headline says what is throttled');
    check((await dashboard()).pill === 'Throttling', 'so does the status beside the title', (await dashboard()).pill);
    const q = await qbittorrent.limits();
    check(q.down === 1500 * 1024 && q.up === 300 * 1024, 'qBittorrent really is limited to 1500/300 KB/s', JSON.stringify(q));
    const t = await transmission.limits();
    // Transmission counts a kB as 1,000 bytes; AutoThrottle, like the
    // others, as 1,024: 900/180 KB/s is 922/184 of Transmission's.
    check(t.down === 922 && t.up === 184, 'Transmission really is limited to 900/180 KB/s (922/184 kB/s)', JSON.stringify(t));
    const dl = await deluge.limits();
    check(dl.down === 1200 && dl.up === 240, 'Deluge really is limited to 1200/240 KB/s', JSON.stringify(dl));
    check((await page.content()).includes(MEDIA.itemName), 'the playing title is shown');
    const clock = () => page.$eval('.at-timer-clock', (e) => `${e.textContent.replace(/\s+/g, '')} since ${e.dataset.throttledSince}`).catch(() => '');
    const t1 = await clock(); await sleep(2100); const t2 = await clock();
    check(t1 && t2 && t1.split(' ')[0] !== t2.split(' ')[0], 'a session timer counts while throttled', `${t1} → ${t2}`);

    const before = (await dashboard()).sessionTime;
    await sleep(4000);
    const after = (await dashboard()).sessionTime;
    check(before && after && before !== after, 'the timecode advances while playing', `${before} → ${after}`);

    section('Restart while throttled');
    await docker('stop');
    await qbittorrent.unlimit();
    await deluge.unlimit();
    await docker('start');
    const reasserted = await until('the throttle to be re-applied', async () =>
      ((await qbittorrent.limits()).down === 1500 * 1024 ? true : null), 60000);
    check(!!reasserted, 'a restart re-applies the throttle the client lost');
    const delugeReasserted = await until('Deluge\'s throttle to be re-applied', async () =>
      ((await deluge.limits()).down === 1200 ? true : null), 60000);
    check(!!delugeReasserted, 'Deluge\'s too', JSON.stringify(await deluge.limits()));
    await until('AutoThrottle to answer again', async () => ((await fetch(APP + '/login')).ok ? true : null), 30000);
    // The page that was open across the restart reconnects by itself.
    const rejoined = await until('the stream to come back', async () => (await stream()) === 'open', 30000);
    check(!!rejoined, 'the open page reconnects its stream after the restart', await stream());
    await navigate('/');
    check(at() === '/', 'the browser is still signed in after the restart', at());
    const healthyAgain = await until('Docker to call it healthy again', async () => ((await dockerHealth()) === 'healthy' ? true : null), 60000);
    check(!!healthyAgain, 'and healthy again', await dockerHealth());
    const resumed = await until('the Dashboard to show it', async () =>
      ((await dashboard()).downloaders.every((s) => s === 'throttled') ? true : null), 30000);
    check(!!resumed, 'the Dashboard shows the clients throttled again');

    section('Pause and resume');
    await player.pause();
    const paused = await until('the pause to show', async () => ((await dashboard()).paused ? await dashboard() : null), 30000);
    check(!!paused, 'the session shows as paused');
    const p1 = (await dashboard()).sessionTime; await sleep(4000); const p2 = (await dashboard()).sessionTime;
    check(p1 === p2, 'the timecode holds still while paused', `${p1} → ${p2}`);
    check((await dashboard()).downloaders.every((s) => s === 'throttled'), 'a pause keeps the throttle on');
    await player.resume();

    section('Without the stream');
    // A proxy that will not pass the stream: the page falls back to
    // polling and still keeps up.
    const blocked = await browser.newPage();
    await blocked.setViewport({ width: 1440, height: 1000 });
    await blocked.setRequestInterception(true);
    let blockedFetches = 0;
    blocked.on('request', (r) => {
      if (r.url().includes('/events')) return r.abort();
      if (r.url().includes('/dashboard/live')) blockedFetches++;
      r.continue();
    });
    await blocked.goto(APP + '/', { waitUntil: 'networkidle2' });
    await sleep(6500);
    const state = await blocked.evaluate(() => document.documentElement.dataset.liveStream || '');
    check(state !== 'open' && blockedFetches >= 1, 'with the stream blocked, the Dashboard polls instead', `${state}, ${blockedFetches} fetches in 6.5s`);
    await blocked.close();

    section('Disable throttling');
    await settle(() => page.click('form[action="/pause-toggle"] button'));
    const overridden = await until('the override', async () => ((await qbittorrent.limits()).down === 0 ? true : null), 30000);
    check(!!overridden, 'turning throttling off restores default rates while still playing');
    const delugeOverridden = await until('Deluge\'s override', async () => ((await deluge.limits()).down === 0 ? true : null), 30000);
    check(!!delugeOverridden, 'Deluge\'s too', JSON.stringify(await deluge.limits()));
    for (const p of ['/configuration', '/logs']) {
      await navigate(p);
      check(/Throttling disabled since \d{1,2}:\d{2} [AP]M/.test(await text('.at-paused')), `the banner is on ${p}`, await text('.at-paused'));
    }
    await settle(() => page.click('.at-paused-resume'));
    check(at() === '/logs' && !(await page.$('.at-paused')), 'Resume on the banner stays on the page it was pressed on', at());
    await navigate('/');
    // Off and on again: the page must never nest a second sidebar.
    for (const p of ['/', '/', '/logs']) {
      if (p !== '/') await navigate(p);
      if (p === '/') await settle(() => page.click('#dash-actions form button'));
      else {
        await page.evaluate(async () => {
          const t = document.querySelector('input[name=csrf_token]').value;
          await fetch('/pause-toggle', { method: 'POST', headers: { 'Content-Type': 'application/x-www-form-urlencoded' }, body: 'csrf_token=' + encodeURIComponent(t) });
        });
        await page.waitForSelector('.at-paused', { timeout: 15000 });
      }
      const offOk = (await oneShell()) && !!(await page.$('.at-paused'));
      await settle(() => page.click('.at-paused-resume'));
      check(offOk && (await oneShell()) && !(await page.$('.at-paused')) && at() === p,
        `disabling and resuming from ${p} leaves one page, one sidebar`, at());
    }
    await navigate('/');
    const back = await until('throttling to come back', async () => ((await qbittorrent.limits()).down === 1500 * 1024 ? true : null), 30000);
    check(!!back, 'turning it back on re-throttles immediately');
    const delugeBack = await until('Deluge to be throttled again', async () => ((await deluge.limits()).down === 1200 ? true : null), 30000);
    check(!!delugeBack, 'Deluge too', JSON.stringify(await deluge.limits()));

    // With an end time it comes back by itself, still playing. The time is
    // the server's, a minute or two from now.
    await settle(() => page.click('#dash-actions form button'));
    await page.click('[data-pause-edit]');
    const endsAt = await page.evaluate(() => {
      const form = document.querySelector('.at-paused-editor');
      const at = new Date(Date.now() + Number(form.dataset.utcOffset) * 60000 + 80000).toISOString().slice(11, 16);
      form.elements.until.value = at;
      form.elements.until.dispatchEvent(new Event('input', { bubbles: true }));
      return at;
    });
    const endsIn = await text('.at-paused-in');
    await settle(() => page.click('.at-paused-editor .at-paused-main'));
    check(/^in [12] min$/.test(endsIn) && /Throttling disabled until \d{1,2}:\d{2} [AP]M/.test(await text('.at-paused-text')),
      'an end time is taken from the banner, and shown on it', `${endsAt}, "${endsIn}", ${await text('.at-paused')}`);
    const byItself = await until('throttling to turn itself back on', async () =>
      ((await qbittorrent.limits()).down === 1500 * 1024 && !(await page.$('.at-paused')) ? true : null), 120000);
    check(!!byItself, 'at that time throttling turns itself back on, and the banner goes');
    const delugeByItself = await until('Deluge to follow', async () => ((await deluge.limits()).down === 1200 ? true : null), 30000);
    check(!!delugeByItself, 'Deluge too, when its end time comes', JSON.stringify(await deluge.limits()));

    section('Playback stops');
    // A film: nothing follows it, so the downloads come back at once.
    await player.stop();
    const movieStopped = Date.now();
    const released = await until('the release', async () => {
      const d = await dashboard();
      return d.hero === 'Nothing is throttled' ? d : null;
    }, 30000);
    check(!!released, 'the Dashboard returns to nothing throttled without a reload', JSON.stringify(await dashboard()));
    const movieWait = Math.round((Date.now() - movieStopped) / 1000);
    check(movieWait <= 15, 'at once, for a film', `${movieWait}s`);
    check((await dashboard()).pill === 'Idle', 'and the status beside the title is back to Idle', (await dashboard()).pill);
    check((await qbittorrent.limits()).down === 0, 'qBittorrent is unlimited again');
    check((await transmission.limits()).down === 0, 'Transmission is unlimited again');
    check((await deluge.limits()).down === 0, 'Deluge is unlimited again');

    section('Between episodes');
    const throttledAgain = () => until('the throttle', async () => ((await qbittorrent.limits()).down === 1500 * 1024 ? true : null), 30000);
    // qBittorrent too: right after a throttle lands the Dashboard can still
    // read nothing throttled, and the next step would start from a throttle
    // about to be lifted.
    const releasedAgain = () => until('the release', async () => ((await dashboard()).hero === 'Nothing is throttled' && (await qbittorrent.limits()).down === 0 ? true : null), 60000);
    const closingStretch = Math.round(EPISODE.durationMs / 1000) - 150;
    const finaleClosing = Math.round(FINALE.durationMs / 1000) - 150;
    // An episode left midway was left by choice: it releases at once too.
    const midway = startPlayer(EPISODE, 60);
    check(!!(await throttledAgain()), 'an episode throttles like anything else');
    await midway.stop();
    const midwayStopped = Date.now();
    check(!!(await releasedAgain()) && Date.now() - midwayStopped <= 15000, 'one stopped midway releases at once',
      `${Math.round((Date.now() - midwayStopped) / 1000)}s`);
    // One stopped in its closing stretch may have autoplay's next coming
    // seconds later: the throttle holds, and qBittorrent itself is watched
    // all the way through.
    const ending = startPlayer(EPISODE, closingStretch);
    await throttledAgain();
    await sleep(3000); // its type and position reach AutoThrottle
    await ending.stop();
    const samples = [];
    const watch = async (ms) => {
      for (const end = Date.now() + ms; Date.now() < end; await sleep(250)) samples.push((await qbittorrent.limits()).down);
    };
    // Plex can take a few seconds to drop the session.
    let hint = '';
    for (const end = Date.now() + 20000; Date.now() < end && !/An episode just ended/.test(hint);) {
      await watch(1000);
      hint = await text('#dash-live .at-hero-reason');
    }
    check(/An episode just ended/.test(hint), 'one stopped near its end holds the throttle, and the Dashboard says why', hint);
    const rowReason = await text('.at-dlrow-wrap[data-state="throttled"] .at-dlrow-reason');
    check(rowReason === `waiting on ${NAME}'s next episode`, 'and each client says it is waiting on the next episode, not that it is playing', rowReason);
    // Autoplay's next is the show's last episode.
    const finale = startPlayer(FINALE, finaleClosing);
    await watch(4000);
    const nextShown = await until('the next episode to show', async () => ((await dashboard()).hero.includes('throttled') && !(await text('#dash-live .at-hero-reason')) ? true : null), 30000);
    check(!!nextShown, 'the next episode carries on the throttle', await text('#dash-live .at-hero-reason'));
    check(samples.length > 10 && samples.every((d) => d === 1500 * 1024), 'with qBittorrent never restored in between', JSON.stringify([...new Set(samples)]));
    // Nothing follows a finale, so even stopped in its credits it releases at once.
    await sleep(3000);
    await finale.stop();
    const finaleStopped = Date.now();
    check(!!(await releasedAgain()) && Date.now() - finaleStopped <= 15000, "the show's last episode releases at once, with nothing to autoplay",
      `${Math.round((Date.now() - finaleStopped) / 1000)}s`);
    // An episode with a next one, when the next never starts.
    const unfollowed = startPlayer(EPISODE, closingStretch);
    await throttledAgain();
    await sleep(3000);
    await unfollowed.stop();
    const stoppedAt = Date.now();
    check(!!(await releasedAgain()), 'an episode whose next never starts releases by itself');
    const waited = Math.round((Date.now() - stoppedAt) / 1000);
    check(waited >= 25 && waited <= 45, 'about 30 seconds after it ended', `${waited}s`);
    check((await qbittorrent.limits()).down === 0 && (await deluge.limits()).down === 0, 'and the clients are unlimited again');

    section('A download client restarting');
    // qBittorrent still coming up when rates are applied must not stay Unreachable.
    await docker('stop', 'e2e-qbittorrent');
    await docker('stop', 'e2e-deluge');
    await docker('restart');
    await until('AutoThrottle to answer again', async () => ((await fetch(APP + '/login')).ok ? true : null), 30000);
    await navigate('/configuration?tab=connections');
    const dlDot = (name) => page.evaluate((n) => {
      const row = [...document.querySelectorAll('#connections tbody tr')].find((r) => r.innerText.includes(n));
      return row ? row.querySelector('.at-st').dataset.label : '';
    }, name);
    for (const name of ['qBittorrent', 'Deluge']) {
      const red = await until(`${name} to read Unreachable`, async () => ((await dlDot(name)) === 'Unreachable' ? true : null), 60000);
      check(!!red, `a client down at startup reads Unreachable (${name})`, await dlDot(name));
    }
    await docker('start', 'e2e-qbittorrent');
    await docker('start', 'e2e-deluge');
    const cameBack = Date.now();
    for (const name of ['qBittorrent', 'Deluge']) {
      const green = await until(`${name} to come back`, async () => ((await dlDot(name)) === 'Default rates' ? true : null), 120000);
      check(!!green, `once it is back, its dot turns green on the open page, without a reload (${name})`, `${await dlDot(name)} after ${Math.round((Date.now() - cameBack) / 1000)}s`);
    }
    check((await qbittorrent.limits()).down === 0, 'and its rates were applied again');
    const logText0 = await (await fetch(APP + '/logs', { headers: { Cookie: (await page.cookies()).map((c) => `${c.name}=${c.value}`).join('; ') } })).text();
    for (const name of ['qBittorrent', 'Deluge']) {
      check((logText0.match(new RegExp(`failed to apply rate limits to ${name}`, 'g')) || []).length === 1, `the outage is logged once, not once per retry (${name})`);
    }
    // A restarted Deluge's Web UI comes back disconnected from its daemon:
    // throttling it again proves AutoThrottle connects it.
    const afterRestart = startPlayer();
    const delugeAgain = await until('the restarted Deluge to be throttled', async () => ((await deluge.limits()).down === 1200 ? true : null), 60000);
    check(!!delugeAgain, 'a restarted Deluge is throttled again', JSON.stringify(await deluge.limits()));
    await afterRestart.stop();
    const delugeFree = await until('the restarted Deluge to be released', async () => ((await deluge.limits()).down === 0 ? true : null), 60000);
    check(!!delugeFree, 'and released again', JSON.stringify(await deluge.limits()));

    section('A media server going away');
    await navigate('/');
    const serverState = () => page.$eval('.at-serverrow', (r) => r.dataset.state).catch(() => '');
    await docker('stop', `e2e-${MEDIA.kind}`);
    const down = await until('the Dashboard to notice', async () => ((await serverState()) === 'connecting' ? true : null), 45000);
    check(!!down, 'a stopped media server reads Connecting, not Idle', await serverState());
    await docker('start', `e2e-${MEDIA.kind}`);
    const reconnected = await until('it to reconnect', async () => ((await serverState()) === 'idle' ? true : null), 120000);
    check(!!reconnected, 'and Idle again once it is back, without a reload', await serverState());

    section('Local playback exemption');
    // The player runs on this machine, so the server sees local playback.
    async function setExempt(on, name = 'skip_local_playback') {
      await navigate('/configuration?tab=connections');
      await openSheet('button[hx-get^="/configuration/media-servers/"][hx-get$="/edit"]');
      const box = await page.$(`#ms-form [name=${name}]`);
      if ((await box.evaluate((b) => b.checked)) !== on) await box.click();
      // A server restarted moments ago can still answer 503 while it
      // finishes starting, though it already reads as Idle.
      let r = await testConnection('#ms-form');
      for (let i = 0; i < 20 && r.state !== 'connected' && /\b503\b/.test(r.text); i++) {
        await sleep(3000);
        await page.$eval('#ms-form .at-testresult', (e) => e.removeAttribute('data-state'));
        r = await testConnection('#ms-form');
      }
      if (r.state !== 'connected') throw new Error('re-testing the server failed: ' + JSON.stringify(r));
      await submit('#ms-form');
    }
    async function setLocalNetworks(networks) {
      const settings = MEDIA.kind === 'jellyfin' ? '/System/Configuration/network' : '/System/Configuration';
      await mediaServer(settings, { ...(await mediaServer(settings)), LocalNetworkSubnets: networks });
    }
    await setExempt(true);
    await navigate('/');
    const local = startPlayer();
    // Well past the ~1s a counted session takes to throttle.
    await sleep(7000);
    const d = await dashboard();
    check(d.hero === 'Nothing is throttled' && (await qbittorrent.limits()).down === 0,
      'local playback is ignored when the exemption is on', JSON.stringify(d));
    await local.stop();
    if (!PLEX) {
      // The server's own list of local networks decides, once it has one:
      // the player's address is private, but not in this one. Read when
      // AutoThrottle connects, so the exemption is switched off and on.
      await setExempt(false);
      await setLocalNetworks(['198.51.100.0/24']);
      await setExempt(true);
      await navigate('/');
      const outside = startPlayer();
      check(!!(await throttledAgain()), "a viewer outside the server's own local networks counts, exemption or not");
      await outside.stop();
      check(!!(await releasedAgain()), 'and releases when it stops', JSON.stringify(await dashboard()));
      await setLocalNetworks([]);
    }
    await setExempt(false);

    section('Audio playback exemption');
    // Back from the server form setExempt saved, to where the checks read.
    await navigate('/');
    check(!!(await releasedAgain()), 'nothing is throttled before the track starts',
      JSON.stringify({ dashboard: await dashboard(), sessions: await page.$$eval('.at-session-title', (es) => es.map((e) => e.textContent.trim())), qbittorrent: await qbittorrent.limits() }));
    // Counted first, so the track is known to play and throttle: its
    // not throttling below is then the exemption's doing.
    const audio = [['a track', TRACK], ...(BOOK ? [['an audiobook', BOOK]] : [])];
    for (const [what, item] of audio) {
      const counted = startPlayer(item, 5);
      check(!!(await throttledAgain()), `${what} throttles while audio counts`);
      await counted.stop();
      check(!!(await releasedAgain()), 'and releases when it stops',
        JSON.stringify({ dashboard: await dashboard(), sessions: await page.$$eval('.at-session-title', (es) => es.map((e) => e.textContent.trim())), qbittorrent: await qbittorrent.limits() }));
    }
    await setExempt(true, 'skip_audio_playback');
    await navigate('/');
    for (const [what, item] of audio) {
      const ignored = startPlayer(item, 5);
      await sleep(7000);
      const da = await dashboard();
      check(da.hero === 'Nothing is throttled' && (await qbittorrent.limits()).down === 0,
        `${what} is ignored when the audio exemption is on`, JSON.stringify(da));
      await ignored.stop();
    }
    await setExempt(false, 'skip_audio_playback');

    // Nothing in it depends on the media server, so one run covers it.
    if (MEDIA.kind === 'jellyfin') {
      section('Schedules');
      const sched = '#sheet [data-schedule]';
      const schedText = () => text(sched);
      const saysSoon = (what, says, ms = 15000) => until(what, async () => (says.test(await schedText()) ? true : null), ms);
      const settled = () => page.evaluate(() => Promise.all(document.getAnimations()
        .filter((a) => a.effect.getTiming().iterations !== Infinity).map((a) => a.finished.catch(() => {}))));
      const press = async (label, root = sched) => {
        await sleep(100);
        await settled();
        const b = await page.evaluateHandle((l, r) => [...document.querySelectorAll(`${r} button`)]
          .find((x) => x.offsetParent && x.textContent.trim() === l), label, root);
        if (!b.asElement()) throw new Error(`no "${label}" button in: ${await text(root)}`);
        await b.asElement().click();
      };
      const editorField = (name) => `${sched} .at-sched-editor [data-f="${name}"]`;
      const setField = (name, value) => page.$eval(editorField(name), (e, v) => { e.value = v; e.dispatchEvent(new Event('input', { bubbles: true })); }, String(value));
      const editDownloader = async (name) => {
        await navigate('/configuration?tab=connections');
        const row = await page.$$eval('button[hx-get^="/configuration/downloaders/"][hx-get$="/edit"]',
          (bs, n) => bs.find((b) => b.closest('tr').innerText.includes(n)).getAttribute('hx-get'), name);
        await openSheet(`button[hx-get="${row}"]`);
      };
      const dashRow = (name) => page.$$eval('.at-dlrow-wrap', (rows, n) => rows.map((r) => ({ state: r.dataset.state, text: r.textContent.replace(/\s+/g, ' ').trim() }))
        .find((r) => r.text.startsWith(n)) || { state: '', text: '' }, name);

      // The wall clock AutoThrottle runs on (compose.yml's TZ). The window
      // starts on a minute at least 100 seconds off, to set three up first.
      const wall = (ms) => new Intl.DateTimeFormat('en-GB', { timeZone: 'America/Los_Angeles', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }).format(ms);
      const startsAt = Math.ceil((Date.now() + 100000) / 60000) * 60000;
      const endsAt = startsAt + 2 * 60000;
      const windowRates = { qBittorrent: { down: 0, up: 0 }, Transmission: { down: 5000, up: 1000 }, Deluge: { down: 5000, up: 1000 } };

      for (const name of ['qBittorrent', 'Transmission', 'Deluge']) {
        await schedulers[name].turnOn();
        const was = await until(`${name}'s own scheduler to bite`, async () => { const s = await schedulers[name].state(); return s.on && s.slow ? s : null; }, 20000);
        check(!!was, `${name}'s own scheduler is on and slowing it`, JSON.stringify(await schedulers[name].state()));
        await editDownloader(name);
        await page.click(`${sched} .at-sched-tile`);
        check(!!(await saysSoon('the red box', new RegExp(`${name}'s scheduler is on`, 'i'))), `the panel finds ${name}'s own scheduler on`, await schedText());
        check(await page.$eval(editorField('lock'), (e) => e.inert), 'and keeps the window locked');
        if (name === 'Transmission') {
          await press("I'll do it myself");
          await press('Check again');
          check(!!(await saysSoon('it to be still on', /Still on at \d+:\d\d [AP]M/)), 'Check again finds it still on, and says when', await schedText());
          await schedulers[name].turnOff();
          await press('Check again');
        } else {
          await press('Turn it off for me');
          await press(name === 'Deluge' ? 'Disable the plugin' : 'Turn it off', '#sched-dialog');
        }
        check(!!(await saysSoon('the green box', new RegExp(`${name}'s scheduler is off You can set up your schedule now`))), 'the box turns green once it is off', await schedText());
        const now = await schedulers[name].state();
        // Turned off by hand, Transmission stays slow until AutoThrottle
        // next sets its rates.
        check(!now.on && (name === 'Transmission' || !now.slow), `${name} itself is off${name === 'Transmission' ? '' : ', and no longer slowed'}`, JSON.stringify(now));
        await setField('name', 'E2E window');
        for (const day of await page.$$(`${sched} .at-sched-day`)) await day.click();
        await setField('start', wall(startsAt));
        await setField('end', wall(endsAt));
        await setField('d', windowRates[name].down);
        await setField('u', windowRates[name].up);
        if (name === 'qBittorrent') await press("Don't throttle");
        await press('Add window');
        // Default rates that differ from the window's.
        await fill('#dl-form [name=default_download_limit]', '7000');
        await fill('#dl-form [name=default_upload_limit]', '700');
        await submit('#dl-form');
        check(!(await sheetOpen()), `saving ${name} closes the panel`, await text('#sheet'));
      }
      check(Date.now() < startsAt, 'all three are set up before the window starts', `${Date.now() - startsAt}ms late`);

      const running = async () => {
        const [q, t, d] = [await qbittorrent.limits(), await transmission.limits(), await deluge.limits()];
        // In AutoThrottle's KB/s; Transmission's kB are 1,000 bytes.
        return { qBittorrent: q.down / 1024, Transmission: Math.round(t.down * 1000 / 1024), Deluge: d.down };
      };
      const runningAt = (want, what, ms) => until(what, async () => (JSON.stringify(await running()) === JSON.stringify(want) ? true : null), ms);
      const defaults = { qBittorrent: 7000, Transmission: 7000, Deluge: 7000 };
      const inWindow = { qBittorrent: 0, Transmission: 5000, Deluge: 5000 };
      await navigate('/');
      check(!!(await runningAt(defaults, 'the Default rates', 20000)), 'before it, every client runs at Default', JSON.stringify(await running()));
      check(/E2E window starts at \d+:\d\d [AP]M/.test((await dashRow('Deluge')).text), 'the Dashboard says when it starts', (await dashRow('Deluge')).text);

      const started = await runningAt(inWindow, 'the window to start', startsAt - Date.now() + 15000);
      check(!!started && Date.now() >= startsAt, "at its start, every client gets the window's rates", JSON.stringify(await running()));
      console.log(`        (${((Date.now() - startsAt) / 1000).toFixed(1)}s after the minute)`);
      const left = await schedulers.Transmission.state();
      check(!left.slow, 'Transmission, its schedule turned off by hand while it was slow, is taken off alternative speed', JSON.stringify(left));
      const violet = await until('the Dashboard to follow', async () => (/Until \d+:\d\d [AP]M, then Default rates/.test((await dashRow('Deluge')).text) ? true : null), 10000);
      check(!!violet && (await page.$eval('.at-hero', (e) => e.dataset.border)) === 'schedule', 'and the Dashboard follows, without a reload', JSON.stringify(await dashRow('Deluge')));

      await deluge.unlimit(); // so only AutoThrottle can have put them back
      await docker('restart');
      await until('AutoThrottle to be back', async () => ((await fetch(APP + '/health').catch(() => null))?.ok ? true : null), 30000);
      check(!!(await runningAt(inWindow, 'the window after a restart', 20000)), 'a restart in the middle puts its rates back', JSON.stringify(await running()));

      const watching = startPlayer();
      const during = { qBittorrent: 0, Transmission: 900, Deluge: 1200 };
      check(!!(await runningAt(during, 'playback in the window', 30000)), "playback throttles two, and leaves the Don't throttle window alone", JSON.stringify(await running()));
      await navigate('/');
      check(new RegExp(`Not throttling while ${NAME} plays, until`).test((await dashRow('qBittorrent')).text), 'which the Dashboard explains', (await dashRow('qBittorrent')).text);
      await watching.stop();
      if (Date.now() < endsAt - 5000) check(!!(await runningAt(inWindow, "the window's rates again", 20000)), "stopping goes back to the window's rates, not Default", JSON.stringify(await running()));
      check(!!(await runningAt(defaults, 'the window to end', Math.max(0, endsAt - Date.now()) + 15000)) && Date.now() >= endsAt, 'at its end, every client goes back to Default', JSON.stringify(await running()));
      const lines = (await eventLog()).join('\n');
      check(/E2E window started for Transmission: ↑ 1,000 \/ ↓ 5,000 KB\/s until \d+:\d\d [AP]M/.test(lines) && /E2E window ended for Deluge: back to Default/.test(lines) && /qBittorrent not throttled: E2E window says don't throttle/.test(lines),
        'the Logs tell all of it', lines.slice(0, 1500));

      section("Schedules: a client's scheduler turned back on");
      await navigate('/');
      await schedulers.qBittorrent.turnOn();
      const noticed = await until('the Dashboard to notice', async () => ((await dashRow('qBittorrent')).state === 'conflict' ? true : null), 75000);
      check(!!noticed && /Schedule not applied/.test((await dashRow('qBittorrent')).text), 'the Dashboard notices within a minute, without a reload', (await dashRow('qBittorrent')).text);
      await settle(() => page.click('.at-dlrow-wrap[data-state="conflict"] .at-btn'));
      await page.waitForSelector('#sheet.open');
      check(/Schedule not applied/i.test(await schedText()) && (await page.$eval(`${sched} .at-sched-lock`, (e) => e.inert)), 'Configure opens its panel, on what is wrong', await schedText());
      await press('Turn it off for me');
      await press('Turn it off', '#sched-dialog');
      check(!!(await saysSoon('the green box', /Your schedule here applies now/)), 'and it is fixed there', await schedText());
      const fixed = await schedulers.qBittorrent.state();
      check(!fixed.on && !fixed.slow, 'qBittorrent is off its own schedule, and not left slow', JSON.stringify(fixed));
      const dotClear = await until('the table to follow', async () => ((await page.$$eval('.at-st[data-caution="true"]', (d) => d.length)) === 0 ? true : null), 10000);
      check(!!dotClear, 'the table behind it follows without a reload');

      // The panel is still open, on a check that passed a moment ago.
      await schedulers.qBittorrent.turnOn();
      await press('Add a time window');
      check(!!(await saysSoon('the red box', /qBittorrent's scheduler is on/i)) && (await page.$eval(editorField('lock'), (e) => e.inert)),
        'turned on again behind an open panel, it stops the next window too', await schedText());
      await press('Turn it off for me');
      await press('Turn it off', '#sched-dialog');
      check(!!(await until('the window to unlock', async () => ((await page.$eval(editorField('lock'), (e) => !e.inert)) ? true : null), 15000)), 'until it is off', await schedText());
      await press('Cancel');

      section('Alternative speed while throttling');
      for (const name of ['qBittorrent', 'Transmission']) {
        await editDownloader(name);
        await press('Remove');
        await page.$eval('#dl-form [name=use_alt_speed]:not([disabled])', (e) => { if (!e.checked) e.click(); });
        await fill('#dl-form [name=default_download_limit]', '0');
        await fill('#dl-form [name=default_upload_limit]', '0');
        // Unlimited on one side has to stay unlimited in this mode too.
        await fill('#dl-form [name=backup_upload_limit]', '0');
        await submit('#dl-form');
      }
      const alone = startPlayer();
      const q = await until('qBittorrent on alternative speed', async () => { const s = await schedulers.qBittorrent.state(); return s.slow && s.alt === 1500 ? s : null; }, 30000);
      check(!!q, "qBittorrent is throttled through its alternative speed", JSON.stringify(await schedulers.qBittorrent.state()));
      const t = await until('Transmission on alternative speed', async () => { const s = await schedulers.Transmission.state(); return s.slow && s.alt === 922 ? s : null; }, 15000);
      check(!!t && t.altUp > 1000000, 'so is Transmission, its unlimited side not stopped at 0', JSON.stringify(await schedulers.Transmission.state()));
      await alone.stop();
      const both = await until('both off it', async () => (!(await schedulers.qBittorrent.state()).slow && !(await schedulers.Transmission.state()).slow ? true : null), 30000);
      check(!!both, 'both leave it when playback stops', JSON.stringify([await schedulers.qBittorrent.state(), await schedulers.Transmission.state()]));
      // As they were, for what follows.
      for (const [name, up] of [['qBittorrent', 300], ['Transmission', 180], ['Deluge', 240]]) {
        await editDownloader(name);
        if (name === 'Deluge') {
          await press('Remove');
          await fill('#dl-form [name=default_download_limit]', '0');
          await fill('#dl-form [name=default_upload_limit]', '0');
        } else {
          await page.$eval('#dl-form [name=use_alt_speed]:not([disabled])', (e) => { if (e.checked) e.click(); });
          await fill('#dl-form [name=backup_upload_limit]', String(up));
        }
        await submit('#dl-form');
      }

      section('Schedules: overlapping, editing and removing windows');
      const field = (name) => page.$eval(editorField(name), (e) => (e.hidden ? '' : e.textContent.trim()));
      const canAdd = () => page.$eval(editorField('save'), (b) => !b.disabled);
      const cards = () => page.$$eval(`${sched} .at-sched-card`, (cs) => cs.map((c) => [
        c.querySelector('.at-sched-name').textContent, c.querySelector('.at-badge').textContent,
        c.querySelector('.at-sched-days').getAttribute('aria-label'), c.querySelector('.at-sched-range').getAttribute('aria-label'),
      ].join(' | ')));
      const onCard = async (action, name) => { await settled(); await page.click(`${sched} [aria-label="${action} ${name}"]`); };
      const pickDays = async (...days) => { for (const d of days) await page.click(`${sched} .at-sched-day[aria-label="${d}"]`); };
      const newWindow = async () => {
        await settled();
        await page.click(`${sched} [data-sched-add]`);
        // Deluge is asked about its own scheduler first.
        await until('the window to unlock', async () => ((await page.$eval(editorField('lock'), (e) => !e.inert)) ? true : null), 15000);
      };
      const closePanel = async () => { await abandonSheet(); await until('the panel to close', async () => ((await sheetOpen()) ? null : true), 5000); };

      await editDownloader('Deluge');
      await newWindow();
      check(!(await canAdd()), 'a window needs a name and a day');
      await setField('name', 'Night');
      check(!(await canAdd()), 'a name alone is not enough');
      await pickDays('Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday');
      await setField('start', '23:00');
      await setField('end', '23:00');
      check(/The start and end are the same time/.test(await field('error')) && !(await canAdd()), 'it cannot start and end at the same time', await field('error'));
      await setField('end', '07:00');
      check((await field('endhint')) === 'Until 7:00 AM the next day' && (await canAdd()), 'one past midnight says it ends the next day', await field('endhint'));
      await setField('d', '1.5');
      check(/Rates are whole numbers/.test(await field('error')) && !(await canAdd()), 'a rate must be a whole number', await field('error'));
      await setField('d', 4000);
      await press('Add window');

      await newWindow();
      await setField('name', 'Morning');
      await pickDays('Saturday');
      await setField('start', '06:00');
      await setField('end', '09:00');
      check(/^Overlaps Night on Saturday, 6:00 AM–7:00 AM\./.test(await field('error')) && !(await canAdd()),
        "Saturday morning overlaps Friday's night, and it says when", await field('error'));
      await setField('start', '07:00');
      check((await field('error')) === '' && (await canAdd()), 'starting as the other ends is no overlap', await field('error'));
      await page.click('#dl-form [data-submit]');
      check((await field('error')) === 'Add this window or cancel it before you save.' && (await sheetOpen()), 'Save waits for the window still open', await field('error'));
      await press('Add window');
      await submit('#dl-form');
      check(!(await sheetOpen()), 'both are saved', await text('#sheet'));

      const night = 'Night | Throttle | Weekdays | 11:00 PM until 7:00 AM the next day';
      const morning = 'Morning | Throttle | Sat | 7:00 AM–9:00 AM';
      const list = async (...want) => { await editDownloader('Deluge'); const got = await cards(); return [JSON.stringify(got) === JSON.stringify(want), JSON.stringify(got)]; };
      let [same, got] = await list(night, morning);
      check(same, 'and are there when the panel opens again', got);

      await onCard('Edit', 'Night');
      check((await page.$eval(editorField('d'), (e) => e.value)) === '4000', 'editing one starts from what was saved');
      check((await field('error')) === '' && (await canAdd()), 'and it does not overlap itself', await field('error'));
      await setField('end', '08:00');
      check(/^Overlaps Morning on Saturday, 7:00 AM–8:00 AM\./.test(await field('error')) && !(await canAdd()), 'moving it onto the other is refused', await field('error'));
      await press('Cancel');
      check(JSON.stringify(await cards()) === JSON.stringify([night, morning]), 'Cancel leaves it as it was', JSON.stringify(await cards()));
      await onCard('Edit', 'Night');
      await setField('name', 'Weeknights');
      await pickDays('Friday');
      await setField('end', '08:00');
      await press("Don't throttle");
      await press('Update window');
      await submit('#dl-form');
      const weeknights = "Weeknights | Don't throttle | Mon–Thu | 11:00 PM until 8:00 AM the next day";
      [same, got] = await list(weeknights, morning);
      check(same, 'an edited window is saved with its changes', got);

      await onCard('Remove', 'Morning');
      check(JSON.stringify(await cards()) === JSON.stringify([weeknights]), 'Remove takes one off the list', JSON.stringify(await cards()));
      await closePanel();
      [same, got] = await list(weeknights, morning);
      check(same, 'closing without saving keeps it', got);
      await onCard('Remove', 'Morning');
      await onCard('Remove', 'Weeknights');
      check(!!(await page.$(`${sched} .at-sched-tile`)), 'with none left, it offers the first again');

      // One in force from an hour ago to an hour from now, whatever the time.
      const delugeAt = (down, up, what) => until(what, async () => { const l = await deluge.limits(); return l.down === down && l.up === up ? true : null; }, 20000);
      await newWindow();
      await setField('name', 'Right now');
      await pickDays('Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday', 'Sunday');
      await setField('start', wall(Date.now() - 3600000));
      await setField('end', wall(Date.now() + 3600000));
      await setField('d', 3000);
      await setField('u', 300);
      await press('Add window');
      await submit('#dl-form');
      check(!!(await delugeAt(3000, 300, "the new window's rates")), 'a window saved during its own hours applies at once', JSON.stringify(await deluge.limits()));
      await editDownloader('Deluge');
      await onCard('Edit', 'Right now');
      await setField('d', 2000);
      await setField('u', 200);
      await press('Update window');
      await submit('#dl-form');
      check(!!(await delugeAt(2000, 200, 'the edited rates')), 'editing it changes the rates in force', JSON.stringify(await deluge.limits()));
      await editDownloader('Deluge');
      await onCard('Remove', 'Right now');
      await submit('#dl-form');
      check(!!(await delugeAt(0, 0, 'the Default rates')), 'removing it goes back to Default', JSON.stringify(await deluge.limits()));
      await editDownloader('Deluge');
      check((await cards()).length === 0, 'and no window is left', JSON.stringify(await cards()));
      await closePanel();
    }

    section('Editing');
    // Only a server's own connection fields need a new test, and a client's
    // address or username its password again; nothing is saved here.
    await navigate('/configuration?tab=connections');
    await openSheet('button[hx-get^="/configuration/media-servers/"][hx-get$="/edit"]');
    const canSave = (form) => page.$eval(`${form} [data-submit]`, (b) => !b.disabled);
    const savedUrl = await page.$eval('#ms-form [name=url]', (e) => e.value);
    await fill('#ms-form [name=name]', `${NAME} renamed`);
    check(await canSave('#ms-form'), 'renaming a server needs no new test');
    await page.click('#ms-form [name=skip_local_playback]');
    check(await canSave('#ms-form'), 'nor does the local playback switch');
    await page.click('#ms-form [name=skip_audio_playback]');
    check(await canSave('#ms-form'), 'or the audio playback switch');
    await fill('#ms-form [name=url]', 'http://192.0.2.1:8096');
    check(!(await canSave('#ms-form')), 'changing its address does');
    await fill('#ms-form [name=url]', savedUrl);
    check(await canSave('#ms-form'), 'and changing it back does not');
    await abandonSheet();
    const qbRow = await page.$$eval('button[hx-get^="/configuration/downloaders/"][hx-get$="/edit"]',
      (bs) => bs.find((b) => b.closest('tr').innerText.includes('qBittorrent')).getAttribute('hx-get'));
    await openSheet(`button[hx-get="${qbRow}"]`);
    await fill('#dl-form [name=name]', 'qBittorrent renamed');
    await fill('#dl-form [name=backup_download_limit]', '1234');
    check(await canSave('#dl-form'), 'renaming a downloader or changing its rates needs no new test');
    await fill('#dl-form [name=username]', 'someone-else');
    check(!(await canSave('#dl-form')), 'changing its username asks for the password again');
    await abandonSheet();
    const delugeRow = await page.$$eval('button[hx-get^="/configuration/downloaders/"][hx-get$="/edit"]',
      (bs) => bs.find((b) => b.closest('tr').innerText.includes('Deluge')).getAttribute('hx-get'));
    await openSheet(`button[hx-get="${delugeRow}"]`);
    check(await page.$eval('#dl-form [name=username]', (e) => e.disabled && !!e.closest('[hidden]')), 'editing Deluge shows no username');
    check(await canSave('#dl-form'), 'and opens ready to save');
    await fill('#dl-form [name=name]', 'Deluge renamed');
    await fill('#dl-form [name=backup_upload_limit]', '250');
    check(await canSave('#dl-form'), 'renaming Deluge or changing its rates needs no new test');
    await fill('#dl-form [name=password]', 'another-password');
    check(await canSave('#dl-form'), 'nor does a new password: saving tests it');
    await fill('#dl-form [name=password]', '');
    await page.$eval('#dl-form [name=password]', (e) => e.dispatchEvent(new Event('input', { bubbles: true })));
    check(await canSave('#dl-form'), 'or clearing it again');
    await fill('#dl-form [name=url]', 'http://192.0.2.1:8112');
    check(!(await canSave('#dl-form')), 'changing its address asks for the password again');
    await abandonSheet();

    section('Unsaved changes');
    const firstEdit = (kind) => `button[hx-get^="/configuration/${kind}/"][hx-get$="/edit"]`;
    const closes = async (how) => { await how(); await sleep(300); return !(await asking()) && !(await sheetOpen()); };
    const asks = async (how) => { await how(); await sleep(100); return (await asking()) && (await sheetOpen()); };
    const esc = () => page.keyboard.press('Escape');
    const closeButton = () => page.click('#sheet [data-sheet-close]');
    const outside = () => page.mouse.click(20, 450);
    const discard = async () => { await page.click('#discard-dialog [data-discard]'); await sleep(300); };
    const formValue = (sel) => page.$eval(sel, (e) => e.value);

    await openSheet(addServer);
    check(await closes(esc), 'an untouched new entry closes without asking');
    await openSheet(addServer);
    await fill('#ms-form [name=url]', 'http://192.0.2.1');
    check(await asks(closeButton) && (await text('#discard-dialog')).includes("What you entered hasn't been saved."), 'one with something in it asks first', await text('#discard-dialog'));
    await discard();
    check(!(await sheetOpen()), 'and closes once told to');

    await openSheet(firstEdit('media-servers'));
    check(await closes(outside), 'an untouched one closes without asking');
    await openSheet(firstEdit('media-servers'));
    await fill('#ms-form [name=name]', 'Something else');
    check(await asks(esc) && (await text('#discard-dialog')).includes(`Your changes to ${NAME} haven't been saved.`), 'a renamed one asks, by its saved name', await text('#discard-dialog'));
    await esc();
    await sleep(100);
    check(!(await asking()) && (await sheetOpen()) && (await formValue('#ms-form [name=name]')) === 'Something else', 'Esc again goes back to what was typed');
    check(await asks(outside), 'a click outside asks too');
    await page.click('#discard-dialog [data-discard-keep]');
    check(!(await asking()) && (await sheetOpen()), 'Keep editing does as it says');
    await fill('#ms-form [name=name]', `${NAME} `);
    await page.click('#ms-form [name=enabled]');
    await page.click('#ms-form [name=enabled]');
    check(await closes(closeButton), 'put back as it was, it does not ask');
    await openSheet(firstEdit('media-servers'));
    await submit('#ms-form');
    check((await toast()) === `${NAME} saved`, 'saving says so', await toast());
    check(!!(await until('it to leave', async () => ((await toast()) ? null : true), 8000)), 'and the message leaves by itself');

    const deluge2 = `button[hx-get="${delugeRow}"]`;
    await openSheet(deluge2);
    await fill('#dl-form [name=default_download_limit]', '');
    check(await closes(esc), 'a rate of 0 left blank is no change');
    await openSheet(deluge2);
    const savedRate = await formValue('#dl-form [name=backup_download_limit]');
    await fill('#dl-form [name=backup_download_limit]', '4321');
    check(await asks(esc), 'another rate is');
    await discard();
    await openSheet(deluge2);
    check((await formValue('#dl-form [name=backup_download_limit]')) === savedRate, 'discarding leaves the saved one');
    await page.select('#dl-form [name=type]', 'transmission');
    check(await asks(esc), 'so is another type');
    await page.click('#discard-dialog [data-discard-keep]');
    await page.select('#dl-form [name=type]', 'deluge');
    check(await closes(esc), 'until it is put back');

    await openSheet(deluge2);
    await page.click('#dl-form [data-sched-add]');
    await until('the window to unlock', async () => ((await page.$eval('#dl-form .at-sched-editor [data-f="lock"]', (e) => !e.inert)) ? true : null), 15000);
    check(await closes(esc), 'a time window with nothing filled in is no change');
    await openSheet(deluge2);
    await page.click('#dl-form [data-sched-add]');
    await until('the window to unlock', async () => ((await page.$eval('#dl-form .at-sched-editor [data-f="lock"]', (e) => !e.inert)) ? true : null), 15000);
    await page.type('#dl-form .at-sched-editor [data-f="name"]', 'Half done');
    check(await asks(esc), 'a half-filled one is');
    await page.click('#discard-dialog [data-discard-keep]');
    await page.$eval('#dl-form .at-hint-link', (a) => a.click());
    await sleep(100);
    check((await asking()) && page.url().includes('tab=connections'), 'a link out of the panel asks too');
    await page.click('#discard-dialog [data-discard]');
    check(!!(await until('the link to be followed', async () => (page.url().includes('tab=mappings') ? true : null), 5000)), 'and is followed once told to', page.url());

    section('Logs');
    // Every client's lines, not just the newest twenty.
    await navigate('/logs?per=50');
    const logText = await text('#log-panel');
    check(logText.includes(`throttled qBittorrent because ${NAME} is playing`), 'the throttle is logged with its cause');
    check(/restored default rate for qBittorrent/.test(logText), 'the restore is logged');
    check(logText.includes(`throttled Deluge because ${NAME} is playing`) && /restored default rate for Deluge/.test(logText),
      'so are Deluge\'s');
    await page.click('#log-panel form[action="/logs/clear"] button');
    await page.waitForFunction(() => document.querySelectorAll('.at-logrow').length === 0);
    check(true, 'Clear empties the log, with no confirmation');
    const p2player = startPlayer();
    const relogged = await until('a new event to appear live', async () =>
      (await page.$$eval('.at-logrow', (r) => r.length)) > 0 ? true : null);
    check(!!relogged, 'a new event appears without a reload after clearing');
    await p2player.stop();

    section('Delete');
    await navigate('/configuration?tab=connections');
    for (const name of ['Transmission', 'Deluge']) {
      const row = await page.$$eval('button[hx-get^="/configuration/downloaders/"][hx-get$="/edit"]',
        (bs, n) => bs.find((b) => b.closest('tr').innerText.includes(n)).getAttribute('hx-get'), name);
      await openSheet(`button[hx-get="${row}"]`);
      await page.click('#sheet .at-sheet-bar .at-btn--danger');
      await page.waitForSelector('dialog[open]');
      check((await text('dialog[open] .at-dialog-title')) === `Delete ${name}?`, `Delete asks first, naming what goes (${name})`, await text('dialog[open] .at-dialog-title'));
      await settle(() => page.click('dialog[open] .at-btn--danger'));
      check(!(await savedNames()).includes(name) && !(await page.$('#sheet.open')), 'confirming removes it and closes the drawer', JSON.stringify(await savedNames()));
      check((await toast()) === `${name} deleted` && !(await page.$('dialog[open]')), 'and says so', await toast());
    }

    section('Navigation');
    await navigate('/');
    await settle(() => page.click('.at-nav-item[href="/logs"]'));
    check(at() === '/logs' && (await page.$$('.at-shell')).length === 1, 'moving between pages swaps cleanly', at());
    check((await page.title()) === 'Logs', 'the tab is named after the page', await page.title());
    const missing = await page.goto(APP + '/no-such-page', { waitUntil: 'networkidle2' });
    check(missing.status() === 404 && (await page.title()) === 'Page not found', 'an unknown address gets the 404 page', `${missing.status()} ${await page.title()}`);
    check((await page.$$('.at-shell')).length === 0 && (await text('.at-nf-msg')) === 'no route for GET /no-such-page',
      'it stands alone and names the address', await text('.at-nf-msg'));
    const shownTime = await text('.at-nf-time');
    await navigate('/logs');
    const logged = await page.$$eval('.at-logrow', (rows) => rows.map((r) => ({
      time: r.querySelector('.at-logrow-time').textContent.trim(),
      level: r.dataset.level,
      msg: r.querySelector('.at-logrow-msg').textContent.trim(),
    })).find((r) => r.msg === 'no route for GET /no-such-page'));
    check(!!logged && logged.level === 'warn' && logged.time === shownTime, 'the 404 is in the log as shown, at the same time', JSON.stringify(logged) + ' vs ' + shownTime);
    await page.goto(APP + '/no-such-page', { waitUntil: 'networkidle2' });
    await settle(() => page.click('.at-nf-actions .at-btn--primary'));
    check(at() === '/' && (await page.title()) === 'AutoThrottle' && (await page.$$('.at-shell')).length === 1,
      'and its button goes back to the Dashboard', `${at()} ${await page.title()}`);

    section('Signed out');
    const anon = await (await browser.createBrowserContext()).newPage();
    await anon.setViewport({ width: 1440, height: 1000 });
    const anonAt = () => new URL(anon.url()).pathname + new URL(anon.url()).search;
    await anon.goto(APP + '/no-such-page', { waitUntil: 'networkidle2' });
    check(anonAt() === '/login' && !(await anon.$('.at-nf')), 'a dead link signed out goes to the sign-in page, not a 404', anonAt());
    await anon.type('[name=username]', 'admin');
    await anon.type('[name=password]', 'e2e-password');
    await Promise.all([anon.waitForNavigation(), anon.click('button[type=submit]')]);
    check(anonAt() === '/' && (await anon.title()) === 'AutoThrottle', 'and signing in goes to the Dashboard, not back to the dead link', anonAt());
    const anon2 = await (await browser.createBrowserContext()).newPage();
    await anon2.goto(APP + '/logs?level=warn', { waitUntil: 'networkidle2' });
    check(new URL(anon2.url()).pathname === '/login', 'a real page signed out asks for a sign-in first', anon2.url());
    await anon2.type('[name=username]', 'admin');
    await anon2.type('[name=password]', 'e2e-password');
    await Promise.all([anon2.waitForNavigation(), anon2.click('button[type=submit]')]);
    check(new URL(anon2.url()).pathname + new URL(anon2.url()).search === '/logs?level=warn', 'and lands on that page after', anon2.url());
    check(pageErrors.length === 0, 'no JavaScript errors on any page', pageErrors.join(' | '));
  } catch (e) {
    check(false, 'the scenario ran to the end', e.stack);
    await page.screenshot({ path: path.join(__dirname, '.state/failure.png'), fullPage: true }).catch(() => {});
  } finally {
    await Promise.all(eventLogDumps);
    await browser.close();
  }

  console.log(`\n${failures === 0 ? 'ALL PASSED' : `${failures} FAILED`}`);
  process.exit(failures === 0 ? 0 : 1);
})();
