// Pixel Radio web player. Vanilla JS, no build step; served from the Go binary.
import * as tune from "./tune.js";
import * as catalog from "./catalog.js";
import * as library from "./library.js";

const $ = (s) => document.querySelector(s);
const XFADE = 3; // seconds of crossfade between station tracks

// ---------------------------------------------------------------- API

async function api(method, path, body) {
  const r = await fetch(path, {
    method,
    credentials: "same-origin",
    headers: body !== undefined ? { "Content-Type": "application/json" } : {},
    body: body !== undefined ? JSON.stringify(body) : undefined,
  });
  if (r.status === 401 && path !== "/api/login") {
    showLogin();
    throw Object.assign(new Error("signed out"), { status: 401 });
  }
  if (!r.ok) {
    let msg = r.statusText;
    try { msg = (await r.json()).error || msg; } catch {}
    throw Object.assign(new Error(msg), { status: r.status });
  }
  return r.status === 204 ? null : r.json();
}

const store = {
  get(k) { try { return localStorage.getItem(k); } catch { return null; } },
  set(k, v) { try { localStorage.setItem(k, v); } catch {} },
};

// ---------------------------------------------------------------- state

let me = null;        // { name, is_admin }
let artists = [];
let stations = [];
let station = null;   // current station (station mode)
let playlists = [];   // the person's playlists (summaries)
let pl = null;        // current playlist, with its songs (playlist mode): GET /api/playlists/{id}
let queueInfo = null; // the queue's tile: { id, name, songs, covers }; the queue plays as a playlist
let plOrder = [];     // the play order: indexes into pl.tracks (playable ones), shuffled or not
let plAt = -1;        // where the current song is in plOrder
let plSeed = 0;       // the shuffle permutation's seed
let queue = [];       // upcoming picks, not started
let queueGen = 0;     // bumped whenever the queue is dropped; a pick in flight from before is dropped too

// Drops the queued picks (chosen before a vote or a change) and tells the server, so they hold no cooldown,
// gap or fatigue against tracks never heard. Await it before asking for the next pick. A playlist's next song is
// the list's own; dropping it costs nothing.
function clearQueue() {
  const dropped = queue;
  queue = [];
  queueGen++;
  renderNext();
  return station && !pl ? discard(station.id, dropped) : Promise.resolve();
}

function discard(stationId, picks) {
  if (!picks.length) return Promise.resolve();
  return api("POST", `/api/stations/${stationId}/events`, picks.map((p) => ({ type: "discard", track_id: p.track_id }))).catch(() => {});
}
let current = null;   // { pick, deck, started }
let played = [];      // this session's history, newest first
let fetching = null;  // in-flight /next promise
let advancing = false;

// ---------------------------------------------------------------- audio engine

let ctx = null, master = null, decks = [], nextDeck = 0;

class Deck {
  constructor() {
    this.el = new Audio();
    this.el.preload = "auto";
    this.node = ctx.createMediaElementSource(this.el);
    this.gain = ctx.createGain();
    this.node.connect(this.gain).connect(master);
    this.pick = null;
  }
  load(pick) {
    if (this.pick && this.pick.track_id === pick.track_id && this.el.src) return;
    this.pick = pick;
    this.el.src = `/api/tracks/${encodeURIComponent(pick.track_id)}/stream`;
    this.el.load();
  }
  stop() {
    this.el.pause();
    this.gain.gain.cancelScheduledValues(ctx.currentTime);
    this.gain.gain.setValueAtTime(0, ctx.currentTime);
  }
}

function ensureAudio() {
  if (ctx) { if (ctx.state === "suspended") ctx.resume(); return; }
  ctx = new AudioContext();
  master = ctx.createGain();
  master.gain.value = Number(store.get("volume") ?? 1);
  $("#volume").value = master.gain.value;
  master.connect(ctx.destination);
  decks = [new Deck(), new Deck()];
  for (const d of decks) {
    d.el.addEventListener("timeupdate", () => onTime(d));
    d.el.addEventListener("ended", () => { if (current && current.deck === d) advance("natural"); });
    d.el.addEventListener("error", () => { if (current && current.deck === d) onDeckError(d); });
    d.el.addEventListener("play", renderPlayState);
    d.el.addEventListener("pause", renderPlayState);
  }
}

const dbToGain = (db) => Math.pow(10, (db || 0) / 20);

function startOnDeck(pick, fadeIn) {
  const deck = decks[nextDeck];
  nextDeck ^= 1;
  deck.load(pick);
  const t = ctx.currentTime, g = dbToGain(pick.gain_db);
  deck.gain.gain.cancelScheduledValues(t);
  deck.gain.gain.setValueAtTime(fadeIn > 0 ? 0.0001 : g, t);
  if (fadeIn > 0) deck.gain.gain.linearRampToValueAtTime(g, t + fadeIn);
  try { deck.el.currentTime = pick.resumeAt || 0; } catch {}
  delete pick.resumeAt;
  deck.el.play().catch((e) => setStatus(`Playback blocked: ${e.message}. Press play.`));
  return deck;
}

function fadeOut(deck, secs) {
  const t = ctx.currentTime;
  const g = deck.gain.gain;
  g.cancelScheduledValues(t);
  g.setValueAtTime(g.value, t);
  g.linearRampToValueAtTime(0.0001, t + secs);
  setTimeout(() => { if (!current || current.deck !== deck) deck.el.pause(); }, secs * 1000 + 100);
}

function onTime(deck) {
  if (!current || current.deck !== deck) return;
  const el = deck.el;
  if (!seeking && isFinite(el.duration)) {
    updateProgress(el.currentTime, el.duration);
  }
  if ("setPositionState" in navigator.mediaSession && isFinite(el.duration)) {
    try { navigator.mediaSession.setPositionState({ duration: el.duration, position: el.currentTime, playbackRate: 1 }); } catch {}
  }
  if (!advancing && queue.length && isFinite(el.duration) && el.duration - el.currentTime <= XFADE && !el.paused) {
    advance("natural");
  }
}

function onDeckError(deck) {
  if (current && current.resumed) { // the song left off is gone: start the station fresh on Play
    current = null;
    renderNow();
    return;
  }
  setStatus("Couldn't play that file; moving on.");
  advance("error");
}

// ---------------------------------------------------------------- station flow

function fetchNext() {
  if (pl) {
    if (!queue.length) {
      const p = plNextPick();
      if (p) queue.push(p);
      renderNext();
      preload();
    }
    return Promise.resolve();
  }
  if (fetching) return fetching;
  const id = station.id, gen = queueGen;
  fetching = api("POST", `/api/stations/${id}/next`, { n: 1 })
    .then(async (picks) => {
      if (gen !== queueGen || !station || station.id !== id) {
        // chosen before a vote or a change that dropped the queue: never queue it, and ask again
        await discard(id, picks);
        return station && station.id === id;
      }
      queue.push(...picks);
      renderNext();
      preload();
      return false;
    })
    .catch((e) => { setStatus(e.status === 409 ? "This station has run dry for now — every candidate is on cooldown." : e.message); return false; })
    .finally(() => { fetching = null; })
    .then((again) => (again ? fetchNext() : undefined));
  return fetching;
}

// Buffer the next pick on the idle deck (after any fade-out on it has finished).
function preload() {
  if (!ctx || !queue.length) return;
  const idle = decks[nextDeck];
  if (current && current.deck === idle) return;
  setTimeout(() => {
    if (queue.length && decks[nextDeck] === idle && (!current || current.deck !== idle)) idle.load(queue[0]);
  }, (XFADE + 0.5) * 1000);
}

async function advance(reason) {
  if (advancing) return;
  advancing = true;
  try {
    const prev = current;
    if (prev) {
      const pos = prev.deck.el.currentTime;
      if (reason === "natural") send({ type: "play_end", track_id: prev.pick.track_id, pos });
      else if (reason === "skip") send({ type: "skip", track_id: prev.pick.track_id, pos });
      prev.pick.outcome = reason;
      played.unshift(prev.pick);
      renderHistory();
    }
    if (!queue.length) await fetchNext();
    const pick = queue.shift();
    if (!pick) {
      if (prev) fadeOut(prev.deck, 0.3);
      current = null;
      if (prev && isQueue()) queueEnded();
      else renderNow();
      return;
    }
    const xfade = reason === "natural" ? XFADE : 0.05;
    const deck = startOnDeck(pick, xfade);
    if (prev) fadeOut(prev.deck, reason === "natural" ? XFADE : 0.3);
    current = { pick, deck };
    send({ type: "play_start", track_id: pick.track_id, pos: 0 });
    saveResume();
    if (pl && pick.plOrder) {
      plOrder = pick.plOrder;
      plAt = pick.plAt;
      plSeed = pick.plSeed;
      saveCursor();
      renderPlaylistPanel();
    }
    renderNow();
    fetchNext();
  } finally {
    // keep the crossfade from re-triggering while the outgoing deck is still in its last seconds
    setTimeout(() => { advancing = false; }, reason === "natural" ? (XFADE + 0.5) * 1000 : 300);
  }
}

const playlistEvents = new Set(["play_start", "play_end", "skip", "up", "love", "unvote"]);

function send(ev) {
  if (pl) {
    if (!playlistEvents.has(ev.type)) return Promise.resolve();
    return api("POST", `/api/playlists/${pl.id}/events`, [ev]).catch(() => {});
  }
  if (!station) return Promise.resolve();
  return api("POST", `/api/stations/${station.id}/events`, [ev]).catch(() => {});
}

function stopAll() {
  for (const d of decks) d.stop();
  clearQueue();
  current = null;
  played = [];
  renderHistory();
}

// ---------------------------------------------------------------- where you left off

// A station comes back as it was left, like the phone apps: the song, paused where it was (2 s back), its vote and
// the Played list, for a week. Kept in this browser per account; a playlist resumes from its cursor instead. The song
// is not started again on the server (its play_start went out when it began), and the next pick is asked for only
// when it plays, so a visit that never presses play takes nothing from the station.
const RESUME_FOR = 7 * 24 * 3600 * 1000, RESUME_REWIND = 2;
const resumeKey = () => `resume.${me ? me.name : ""}`;
const slim = (p) => { const { why, plOrder, plAt, plSeed, resumeAt, ...rest } = p; return rest; };

function saveResume() {
  if (!me || pl || !station || !current || !current.deck) return;
  const el = current.deck.el;
  let pos = isFinite(el.currentTime) ? el.currentTime : 0;
  // still where it was put back: keep the spot it was left at, so every reload doesn't rewind it again
  if (current.resumed && Math.abs(pos - Math.max(0, current.resumedAt - RESUME_REWIND)) < 1) pos = current.resumedAt;
  store.set(resumeKey(), JSON.stringify({ station: station.id, pick: current.pick, pos,
    played: played.slice(0, 50).map(slim), at: Date.now() }));
}

function loadResume(stationId) {
  let r;
  try { r = JSON.parse(store.get(resumeKey()) || "null"); } catch { return null; }
  if (!r || r.station !== stationId || !r.pick || !r.pick.track_id || !(Date.now() - r.at < RESUME_FOR)) return null;
  return r;
}

// restoreStation: the station's last song on a deck, paused at its place, and its Played list. Audio starts only
// on Play (a browser needs the click; the desktop apps would not, but stay paused like the phones).
function restoreStation(r) {
  played = Array.isArray(r.played) ? r.played : [];
  renderHistory();
  const dur = r.pick.duration || 0;
  if (dur && r.pos >= dur - 10) return; // it had all but ended: the next pick starts fresh
  ensureAudio();
  const deck = decks[nextDeck];
  nextDeck ^= 1;
  deck.load(r.pick);
  const t = ctx.currentTime;
  deck.gain.gain.cancelScheduledValues(t);
  deck.gain.gain.setValueAtTime(dbToGain(r.pick.gain_db), t);
  try { deck.el.currentTime = Math.max(0, r.pos - RESUME_REWIND); } catch {}
  current = { pick: r.pick, deck, resumed: true, resumedAt: r.pos };
}

// The address names what the player shows only while it is the player's own: a link into the library (an artist or
// album page, from a shared link or a bookmark) must survive the start-up, which opens the last station.
const playerHash = () => view === "player" && /^(#\/?)?$|^#\/(station|playlist)\/\d+$/.test(location.hash);

async function openStation(st, autoplay) {
  if (ctx) stopAll();
  if (pl) saveCursor();
  pl = null;
  station = st;
  hideSuggest();
  if (location.hash !== `#/station/${st.id}` && playerHash()) history.replaceState(null, "", `#/station/${st.id}`);
  store.set("station", String(st.id));
  renderStations();
  renderStation();
  const r = !autoplay && loadResume(st.id);
  if (r) restoreStation(r);
  renderNow();
  if (autoplay) {
    ensureAudio();
    await fetchNext();
    advance("start");
  }
}

// ---------------------------------------------------------------- playlists

// The player plays a playlist itself: in list order, or a seeded shuffle played through once and reshuffled at the
// end (never starting with the song that just played). It loops. Where it is goes to the server (the cursor), so
// another device carries on from there.

function mulberry(seed) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6D2B79F5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}
const newSeed = () => 1 + Math.floor(Math.random() * 2147483646);

// makeOrder: the playable songs in list order, or shuffled by seed; first (a track ID) leads when given.
function makeOrder(shuffle, seed, first) {
  const idx = pl.tracks.map((t, i) => i).filter((i) => pl.tracks[i].track_id);
  if (shuffle) {
    const r = mulberry(seed);
    for (let i = idx.length - 1; i > 0; i--) {
      const j = Math.floor(r() * (i + 1));
      [idx[i], idx[j]] = [idx[j], idx[i]];
    }
    if (first) {
      const k = idx.findIndex((i) => pl.tracks[i].track_id === first);
      if (k > 0) idx.unshift(...idx.splice(k, 1));
    }
  }
  return idx;
}

const plPick = (i, at, order, seed) => ({ ...pl.tracks[i], plIndex: i, plAt: at, plOrder: order, plSeed: seed });

// The song after the current one. At the end it loops: a shuffled list gets a new shuffle.
function plNextPick() {
  if (!pl || !plOrder.length) return null;
  let at = plAt + 1, order = plOrder, seed = plSeed;
  if (at >= order.length) {
    if (isQueue()) return null; // the queue stops at its end
    at = 0;
    if (pl.shuffle) {
      seed = newSeed();
      order = makeOrder(true, seed, null);
      const cur = current && current.pick.track_id;
      if (order.length > 1 && pl.tracks[order[0]].track_id === cur) [order[0], order[1]] = [order[1], order[0]];
    }
  }
  return plPick(order[at], at, order, seed);
}

// The order again after a change (shuffle switched, songs added, removed or moved), keeping the current song
// where it is: it stays playing, and the next song comes from the new order.
function rebuildOrder() {
  const cur = current && current.pick.plIndex !== undefined ? current.pick.track_id : null;
  if (pl.shuffle) {
    plOrder = makeOrder(true, plSeed, cur);
    plAt = cur ? 0 : -1;
  } else {
    plOrder = makeOrder(false);
    plAt = cur ? plOrder.findIndex((i) => pl.tracks[i].track_id === cur) : -1;
  }
}

const isQueue = () => !!pl && pl.kind === "queue";

// The queue's order after shuffle was switched: what has played stays played. On, the songs still to come are
// shuffled; off, the list order carries on after the current song.
function reorderQueue() {
  if (!pl.shuffle) { rebuildOrder(); return; }
  const done = plOrder.slice(0, plAt + 1);
  const rest = makeOrder(false).filter((i) => !done.includes(i));
  const r = mulberry(plSeed);
  for (let i = rest.length - 1; i > 0; i--) {
    const j = Math.floor(r() * (i + 1));
    [rest[i], rest[j]] = [rest[j], rest[i]];
  }
  plOrder = [...done, ...rest];
}

// The queue's order after songs came in (Play next, Add to queue) or left. Shuffled, the order so far holds and the
// new songs go next or last, as asked; in order, the list (which the server arranged) is the order.
function queueOrderAfter(before, added) {
  if (!pl.shuffle) { rebuildOrder(); return; }
  const byId = new Map();
  pl.tracks.forEach((t, i) => { if (t.track_id) byId.set(t.track_id, i); });
  const fresh = added ? makeOrder(false).filter((i) => added.items.includes(pl.tracks[i].item)) : [];
  const skip = new Set(fresh);
  const pick = (ids) => ids.map((id) => byId.get(id)).filter((i) => i !== undefined && !skip.has(i));
  const done = pick(before.ids.slice(0, before.at + 1));
  const rest = pick(before.ids.slice(before.at + 1));
  const known = new Set([...done, ...rest, ...fresh]);
  const other = makeOrder(false).filter((i) => !known.has(i)); // changed on another device
  plOrder = added && added.next ? [...done, ...fresh, ...rest, ...other] : [...done, ...rest, ...fresh, ...other];
  plAt = done.length - 1;
}

function setQueueInfo(q) {
  const songs = q.tracks.filter((t) => t.track_id);
  queueInfo = { id: q.id, name: q.name, songs: songs.length, covers: songs.slice(0, 1).map((t) => t.track_id) };
}

async function loadQueue() {
  try { setQueueInfo(await api("GET", "/api/queue")); } catch { /* an older server has no queue */ }
  renderStations();
}

// Play or Shuffle from the library: the songs replace the queue and play now. start: the song to begin with.
async function playQueue(req, { shuffle = false, start = "" } = {}) {
  let q;
  try { q = await api("PUT", "/api/queue", { ...req, shuffle, start }); } catch (e) { library.toast(e.message); return; }
  setQueueInfo(q);
  if (playerHash()) go(`#/playlist/${q.id}`);
  await openPlaylist(q.id, true);
}

// Play next (after the song playing) or Add to queue (at its end).
async function queueAdd(req, next, what) {
  const after = isQueue() && current && current.pick.item ? current.pick.item : 0;
  let r;
  try { r = await api("POST", "/api/queue/items", { ...req, next, after }); } catch (e) { library.toast(e.message); return; }
  library.toast(next && isQueue() && current ? `${what} plays next` : `${what}: added to the queue`);
  if (isQueue()) await refreshPlaylist(pl.id, { items: r.items, next });
  else loadQueue();
}

// The queue played to its end: it empties, and the player goes back to the stations.
function queueEnded() {
  const id = pl.id;
  pl = null;
  plOrder = [];
  plAt = -1;
  if (queueInfo) queueInfo = { ...queueInfo, songs: 0 };
  store.set("station", "");
  if (location.hash === `#/playlist/${id}`) history.replaceState(null, "", "#/");
  if (view === "playlist" && preview?.id === id) go("#/playlists");
  api("DELETE", "/api/queue").catch(() => {});
  renderStations();
  renderStation();
  renderNow();
}

async function loadPlaylists() {
  playlists = await api("GET", "/api/playlists").catch(() => playlists);
  renderStations();
}

let cursorTimer = null;
function saveCursor(keepalive) {
  if (!pl) return;
  const p = current && current.pick;
  const body = { track_id: p ? p.track_id : (pl.cursor && pl.cursor.track_id) || "", pos: p && current.deck ? Math.floor(current.deck.el.currentTime || 0) : 0,
    seed: plSeed, at: Math.max(0, plAt) };
  pl.cursor = body;
  clearTimeout(cursorTimer);
  const path = `/api/playlists/${pl.id}/cursor`;
  if (keepalive) {
    fetch(path, { method: "PUT", credentials: "same-origin", keepalive: true, headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }).catch(() => {});
  } else {
    cursorTimer = setTimeout(() => api("PUT", path, body).catch(() => {}), 300);
  }
}

// openPlaylist: fromIndex (into pl.tracks) plays that song, fromItems the first song of those rows (just added);
// else it resumes where the playlist was left.
let openingPl = null; // the playlist being opened (its songs are on the way), so the router doesn't open it again
async function openPlaylist(id, autoplay, fromIndex, fromItems) {
  let data;
  openingPl = id;
  try { data = await api("GET", `/api/playlists/${id}`); } catch (e) { setStatus(e.message); return; } finally { openingPl = null; }
  if (fromIndex === undefined && fromItems && fromItems.length) {
    const k = data.tracks.findIndex((t) => t.track_id && fromItems.includes(t.item));
    if (k >= 0) fromIndex = k;
  }
  if (ctx) stopAll();
  if (pl && pl.id !== id) saveCursor();
  station = null;
  pl = data;
  if (isQueue()) setQueueInfo(pl);
  hideSuggest();
  if (location.hash !== `#/playlist/${id}` && playerHash()) history.replaceState(null, "", `#/playlist/${id}`);
  store.set("station", `p${id}`);
  plSeed = (pl.cursor && pl.cursor.seed) || newSeed();
  const resume = pl.cursor && pl.cursor.track_id;
  let first = fromIndex !== undefined ? pl.tracks[fromIndex].track_id : resume;
  plOrder = makeOrder(pl.shuffle, plSeed, pl.shuffle ? first : null);
  if (isQueue() && pl.shuffle && fromIndex === undefined && resume) {
    // a shuffled queue resumes in its own order, so what has played stays played
    const o = makeOrder(true, plSeed, null), at = pl.cursor.at || 0;
    if (o[at] !== undefined && pl.tracks[o[at]].track_id === resume) plOrder = o;
  }
  const k = first ? plOrder.findIndex((i) => pl.tracks[i].track_id === first) : -1;
  plAt = k >= 0 ? k - 1 : -1; // the next pick is that song
  renderStations();
  renderStation();
  renderNow();
  renderPlaylistPanel();
  if (autoplay) {
    ensureAudio();
    const p = plNextPick();
    if (!p) { setStatus(isQueue() ? "The queue is empty: play an album from the Library." : "This playlist has nothing to play yet: add songs from the Library."); return; }
    if (fromIndex === undefined && resume === p.track_id && pl.cursor.pos > 5 && pl.cursor.pos < (p.duration || 0) - 10) p.resumeAt = pl.cursor.pos;
    queue = [p];
    advance("start");
  }
}

// After an add from the library: switch to that playlist and play what was just added. The playlist already playing
// just carries on, with the new songs in its list.
async function playAdded(id, items) {
  if (pl && pl.id === id && current) { refreshPlaylist(id); return; }
  loadPlaylists();
  const opening = openPlaylist(id, true, undefined, items); // first, so the router sees it opening
  go(`#/playlist/${id}`);
  await opening;
}

// Play a song of the current playlist now (a click on its row).
async function playFrom(index) {
  if (!pl) return;
  if (!current) { openPlaylist(pl.id, true, index); return; }
  const tid = pl.tracks[index].track_id;
  if (pl.shuffle) {
    plOrder = makeOrder(true, plSeed, tid);
    plAt = -1;
  } else {
    plAt = plOrder.indexOf(index) - 1;
  }
  await clearQueue();
  queue = [plPick(index, plAt + 1, plOrder, plSeed)];
  ensureAudio();
  advance("skip");
}

async function toggleShuffle() {
  if (!pl) return;
  pl.shuffle = !pl.shuffle;
  plSeed = newSeed();
  if (isQueue()) reorderQueue();
  else rebuildOrder();
  renderVotes();
  renderStation();
  await clearQueue();
  if (current) fetchNext();
  saveCursor();
  api("PATCH", `/api/playlists/${pl.id}`, { shuffle: pl.shuffle }).catch((e) => setStatus(e.message));
}

// After the playlist changed (songs added, removed, moved; from here or the library): its songs again.
async function refreshPlaylist(id, added) {
  loadPlaylists();
  if (preview?.id === id && view === "playlist") previewPlaylist(id);
  if (!pl || pl.id !== id) return;
  let data;
  try { data = await api("GET", `/api/playlists/${id}`); } catch { return; }
  if (pl?.id !== id) return;
  const shuffle = pl.shuffle;
  const before = isQueue() ? { ids: plOrder.map((i) => pl.tracks[i].track_id), at: plAt } : null;
  pl = { ...data, shuffle };
  if (isQueue()) setQueueInfo(pl);
  if (current && current.pick.plIndex !== undefined) {
    const i = pl.tracks.findIndex((t) => t.track_id === current.pick.track_id);
    if (i >= 0) current.pick.plIndex = i;
  }
  if (before) queueOrderAfter(before, added);
  else rebuildOrder();
  await clearQueue();
  if (current) fetchNext();
  renderPlaylistPanel();
  renderNow();
}

function playlistMosaic(p) {
  const ids = p.covers.slice(0, p.covers.length >= 4 ? 4 : 1);
  return el("span", { class: "mosaic" + (ids.length < 4 ? " one" : "") },
    ...ids.map((id) => el("img", { src: `/api/tracks/${encodeURIComponent(id)}/cover?w=160`, alt: "", loading: "lazy" })));
}

// Browsing and editing a list must not replace the active decks or queue.
let preview = null;
const isActiveList = (list) => list && list.id === pl?.id;
const displayedList = () => view === "playlist" ? preview : view === "player" ? pl : null;

async function previewPlaylist(id) {
  try {
    const data = await api("GET", `/api/playlists/${id}`);
    if (view !== "playlist" || location.hash !== `#/playlists/${id}`) return;
    preview = data;
    renderPlaylistPanel();
  } catch (e) {
    if (location.hash === `#/playlists/${id}`) { go("#/playlists"); library.toast(e.message); }
  }
}

async function playListSelection(index, shuffle) {
  const list = displayedList();
  if (!list) return;
  ensureAudio();
  if (shuffle !== undefined && list.shuffle !== shuffle) {
    try { await api("PATCH", `/api/playlists/${list.id}`, { shuffle }); }
    catch (e) { library.toast(e.message); return; }
    list.shuffle = shuffle;
  }
  if (index !== undefined && isActiveList(list)) return playFrom(index);
  if (shuffle !== undefined) {
    const available = list.tracks.flatMap((t, i) => t.track_id ? [i] : []);
    index = available[shuffle ? Math.floor(Math.random() * available.length) : 0];
  }
  return openPlaylist(list.id, true, index);
}

function renderPlaylistPanel() {
  const panel = $("#pl-panel");
  const pl = displayedList();
  panel.hidden = !pl;
  if (!pl) return;
  const queueMode = pl.kind === "queue";
  $("#pl-kind").textContent = queueMode ? "Queue" : "Playlist";
  $("#pl-end").textContent = queueMode ? "Stops at the end" : "Loops at the end";
  $("#edit-playlist").hidden = queueMode;
  $("#save-queue").hidden = !queueMode;
  $("#pl-play").disabled = $("#pl-shuffle").disabled = !pl.tracks.some(t => t.track_id);
  $("#pl-cover").replaceChildren(playlistMosaic({ covers: pl.tracks.map(t => t.track_id).filter(Boolean).slice(0, 4) }));
  $("#pl-title").textContent = pl.name;
  const n = pl.tracks.filter((t) => t.track_id).length;
  const minutes = Math.round(pl.tracks.reduce((s, t) => s + (t.duration || 0), 0) / 60);
  const hours = Math.floor(minutes / 60);
  const duration = minutes ? ` · ${hours ? hours + " h " : ""}${minutes % 60} min` : "";
  $("#pl-meta").textContent = `${n} ${n === 1 ? "song" : "songs"}${duration}`;
  const q = $("#pl-find").value.trim().toLowerCase();
  const curId = isActiveList(pl) && current && current.pick.plIndex !== undefined ? current.pick.track_id : null;
  const groups = new Map(pl.artists.map((a) => [a.id, a]));
  const rows = [];
  let lastItem = null, shownLive = false;
  pl.tracks.forEach((t, i) => {
    if (q && !`${t.title} ${t.artist} ${t.album}`.toLowerCase().includes(q)) return;
    const g = t.live ? groups.get(t.item) : null;
    if (g && t.item !== lastItem) {
      rows.push(el("li", { class: "pl-group", draggable: "true", "data-item": String(g.id) },
        el("img", { src: `/api/artists/${encodeURIComponent(g.artist)}/art/photo?w=160`, alt: "", onerror: (ev) => ev.target.replaceWith(el("span", { class: "ph" })) }),
        el("span", { class: "grow" }, el("b", {}, g.artist), " · every song",
          el("small", {}, `${g.songs} ${g.songs === 1 ? "song" : "songs"}${g.hidden ? ` (${g.hidden} hidden)` : ""} · new albums join on their own`)),
        el("span", { class: "badge accent" }, "Live"),
        el("button", { type: "button", class: "btn sm quiet", title: "Keep today's songs; stop following the artist", onclick: () => freezeRow(g.id) }, "Freeze"),
        el("button", { type: "button", class: "btn sm quiet", "aria-label": `Remove ${g.artist} from the playlist`, onclick: () => removeRow(g.id) }, svgUse("i-x", 14))));
      shownLive = true;
    } else if (!t.live && shownLive && lastItem !== null && pl.tracks[i - 1] && pl.tracks[i - 1].live) {
      rows.push(el("li", { class: "pl-sep label" }, "Added one by one"));
    }
    lastItem = t.item;
    const isCur = t.track_id && t.track_id === curId;
    rows.push(el("li", {
      class: `pl-row${isCur ? " current" : ""}${t.missing ? " missing" : ""}${t.live ? " sub" : ""}`,
      draggable: t.live || t.missing ? "false" : "true", "data-item": String(t.item), "data-index": String(i),
      title: t.missing ? "This song is no longer in the library" : t.replaced ? "Playing the copy from the release that replaced it" : "",
      onclick: (ev) => { if (!ev.target.closest("button") && !t.missing) playListSelection(i); },
    },
    el("span", { class: "grip" }, t.live || t.missing ? null : svgUse("i-grip", 16)),
    el("span", { class: "no" }, isCur && isPlaying() ? el("span", { class: "bars", style: "margin:0 0 0 auto" }, el("i"), el("i"), el("i"), el("i")) : String(i + 1)),
    t.track_id ? el("img", { src: `/api/tracks/${encodeURIComponent(t.track_id)}/cover?w=160`, alt: "", loading: "lazy" }) : el("span", { class: "ph" }),
    el("span", { class: "t" }, el("b", {}, t.title), el("small", {}, `${t.artist} · ${t.album}`)),
    el("span", { class: "like" }, t.vote >= 1 ? svgUse("i-up", 14) : null),
    el("span", { class: "dur" }, t.duration ? fmt(t.duration) : ""),
    el("button", { type: "button", class: "x", "aria-label": t.live ? `Hide ${t.title} from this playlist` : `Remove ${t.title}`,
      title: t.live ? "Hide from this playlist" : "Remove", onclick: () => (t.live ? hideSong(t.item, t.track_id) : removeRow(t.item)) }, svgUse("i-x", 16))));
  });
  if (!pl.tracks.length) rows.push(el("li", { class: "pl-empty" }, "Nothing here yet. Add songs, albums or whole artists from the Library."));
  const list = $("#pl-rows");
  const keep = list.scrollTop;
  list.replaceChildren(...rows);
  list.scrollTop = keep;
}

async function removeRow(item) {
  const pl = displayedList();
  try { await api("DELETE", `/api/playlists/${pl.id}/items/${item}`); } catch (e) { library.toast(e.message); return; }
  refreshPlaylist(pl.id);
}
async function hideSong(item, trackId) {
  const pl = displayedList();
  try { await api("DELETE", `/api/playlists/${pl.id}/items/${item}?track=${encodeURIComponent(trackId)}`); } catch (e) { library.toast(e.message); return; }
  refreshPlaylist(pl.id);
}
async function freezeRow(item) {
  const pl = displayedList();
  try { await api("POST", `/api/playlists/${pl.id}/items/${item}/freeze`); } catch (e) { library.toast(e.message); return; }
  refreshPlaylist(pl.id);
}

// Drag a row (or a live artist's header) onto another to move it there.
function wirePlaylistDrag() {
  let dragItem = null;
  const list = $("#pl-rows");
  const target = (ev) => ev.target.closest(".pl-row[data-item], .pl-group[data-item]");
  list.addEventListener("dragstart", (ev) => {
    const r = target(ev);
    if (!r || r.getAttribute("draggable") !== "true") { ev.preventDefault(); return; }
    dragItem = Number(r.dataset.item);
    ev.dataTransfer.effectAllowed = "move";
    ev.dataTransfer.setData("text/plain", String(dragItem));
  });
  const clear = () => list.querySelectorAll(".drop-before, .drop-after").forEach((x) => x.classList.remove("drop-before", "drop-after"));
  list.addEventListener("dragover", (ev) => {
    const r = target(ev);
    if (!r || dragItem === null) return;
    ev.preventDefault();
    clear();
    const before = ev.clientY < r.getBoundingClientRect().top + r.offsetHeight / 2;
    r.classList.add(before ? "drop-before" : "drop-after");
  });
  list.addEventListener("dragleave", clear);
  list.addEventListener("dragend", () => { clear(); dragItem = null; });
  list.addEventListener("drop", async (ev) => {
    const r = target(ev);
    clear();
    if (!r || dragItem === null) return;
    ev.preventDefault();
    const pl = displayedList();
    const moving = dragItem;
    dragItem = null;
    const before = ev.clientY < r.getBoundingClientRect().top + r.offsetHeight / 2;
    // rows in list order, one per playlist row (a live artist's songs are one row)
    const items = [];
    for (const t of pl.tracks) if (items[items.length - 1] !== t.item) items.push(t.item);
    const onto = Number(r.dataset.item);
    let k = items.indexOf(onto);
    if (k < 0 || onto === moving) return;
    const rest = items.filter((x) => x !== moving);
    k = rest.indexOf(onto);
    const after = before ? (k > 0 ? rest[k - 1] : 0) : onto;
    try { await api("POST", `/api/playlists/${pl.id}/items/${moving}/move`, { after }); } catch (e) { library.toast(e.message); return; }
    refreshPlaylist(pl.id);
  });
}

// The playlist dialog: name a new playlist, or rename or delete this one.
let editingPl = null;
function openPlaylistDialog(p) {
  editingPl = p;
  const saving = !!p && p.kind === "queue"; // Save as playlist: the queue's songs become a new playlist
  $("#playlist-dialog-title").textContent = saving ? "Save as playlist" : p ? "Edit playlist" : "New playlist";
  $("#pd-name").value = p && !(saving && p.name === "Queue") ? p.name : "";
  $("#pd-delete").hidden = !p || saving;
  $("#pd-error").textContent = "";
  showEditor($("#playlist-dialog"));
  $("#pd-name").focus();
}

async function savePlaylistDialog(ev) {
  ev.preventDefault();
  const name = $("#pd-name").value.trim();
  if (!name) { $("#pd-error").textContent = "Give it a name."; return; }
  try {
    if (editingPl && editingPl.kind === "queue") {
      const p = await api("POST", "/api/queue/save", { name });
      $("#playlist-dialog").close();
      await loadPlaylists();
      library.toast(`Saved as ${p.name}`);
    } else if (editingPl) {
      await api("PATCH", `/api/playlists/${editingPl.id}`, { name });
      if (preview?.id === editingPl.id) preview.name = name;
      if (pl && pl.id === editingPl.id) { pl.name = name; renderStation(); renderPlaylistPanel(); }
      $("#playlist-dialog").close();
      renderPlaylistPanel();
      renderMini();
      loadPlaylists();
    } else {
      const p = await api("POST", "/api/playlists", { name });
      $("#playlist-dialog").close();
      await loadPlaylists();
      go(`#/playlists/${p.id}`);
    }
  } catch (e) { $("#pd-error").textContent = e.message; }
}

async function deletePlaylist() {
  if (!editingPl) return;
  try {
    await api("DELETE", `/api/playlists/${editingPl.id}`);
    $("#playlist-dialog").close();
    if (pl && pl.id === editingPl.id) { if (ctx) stopAll(); pl = null; renderNow(); }
    await loadPlaylists();
    if (view === "playlist") go("#/playlists");
    renderStation();
    renderPlaylistPanel();
  } catch (e) { $("#pd-error").textContent = e.message; }
}

// ---------------------------------------------------------------- votes

// The vote is awaited before the next pick is requested, so the server has applied it.
// 👍 cycles: none → 👍 → 👍👍 (double weight, "love") → none. "love" (a long press) goes straight to 👍👍.
async function vote(kind) {
  if (kind === "down" && pl) { toggleShuffle(); return; } // in a playlist the 👎 button is shuffle
  if (!current) return;
  const p = current.pick;
  if (kind === "up" || kind === "love") {
    const was = p.vote || 0;
    const to = kind === "love" ? 2 : was >= 2 ? 0 : was >= 1 ? 2 : 1;
    if (to === was) return;
    p.vote = to;
    if (pl && p.plIndex !== undefined && pl.tracks[p.plIndex]) { pl.tracks[p.plIndex].vote = to; renderPlaylistPanel(); }
    renderVotes();
    saveResume();
    // the queued song stays: a 👍 takes effect from the pick after it (a 👎 or a change of mix replaces it)
    await send({ type: to === 2 ? "love" : to === 1 ? "up" : "unvote", track_id: p.track_id });
  } else {
    p.vote = -1;
    renderVotes();
    const r = await send({ type: "down", track_id: p.track_id });
    await clearQueue();
    await advance("skip");
    if (r && r.suggest_ban) suggestBan(r.suggest_ban.artist, r.suggest_ban.downs);
  }
}

// The third 👎 on one artist here: offer a station ban. "Keep" is remembered per station and artist.
let suggested = null;
function suggestBan(artist, downs) {
  const sid = station && station.id;
  if (!sid || store.get(`aip.keep.${sid}.${artist}`)) return;
  suggested = { sid, artist };
  $("#suggest-text").textContent = `That's ${downs} 👎 for ${artist} on this station.`;
  $("#suggest-ban").textContent = `Ban ${artist} here`;
  $("#suggest").hidden = false;
}
function hideSuggest() { suggested = null; $("#suggest").hidden = true; }

// ---------------------------------------------------------------- rendering

const fmt = (s) => !isFinite(s) ? "0:00" : `${Math.floor(s / 60)}:${String(Math.floor(s % 60)).padStart(2, "0")}`;
const pad2 = (n) => String(n).padStart(2, "0");
function setStatus(msg) { $("#status").textContent = msg || ""; }
function el(tag, attrs = {}, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "class") e.className = v; else if (k.startsWith("on")) e.addEventListener(k.slice(2), v); else e.setAttribute(k, v);
  }
  for (const k of kids) if (k !== null && k !== undefined && k !== false) e.append(k);
  return e;
}
function svgUse(id, size) {
  const ns = "http://www.w3.org/2000/svg";
  const s = document.createElementNS(ns, "svg");
  s.setAttribute("width", size); s.setAttribute("height", size); s.setAttribute("aria-hidden", "true");
  const u = document.createElementNS(ns, "use");
  u.setAttribute("href", "#" + id);
  s.append(u);
  return s;
}
const isPlaying = () => !!(current && !current.deck.el.paused);

// Presets are numbered in creation order, so a station keeps its number while the list changes.
const presets = () => [...stations].sort((a, b) => a.id - b.id);
const presetNum = (st) => pad2(presets().findIndex((s) => s.id === st.id) + 1);

function renderStations() {
  const idle = view === "player" && !station && !pl && booted;
  const first = idle && !stations.length && !playlists.length && !queueInfo?.songs;
  $("#empty").hidden = !first;
  $("#stations-section").hidden = view !== "stations" && !(idle && stations.length);
  $("#playlists-section").hidden = view !== "playlists" && !(idle && !first && !stations.length);
  if (!$("#stations-section").hidden) {
    const cards = presets().map((st, i) => {
      const on = station?.id === st.id;
      const play = el("button", { type: "button", class: "btn", onclick: () => {
        go(`#/station/${st.id}`);
        if (!on || !current) openStation(st, true);
      } }, svgUse(on && current ? "i-radio" : "i-play", 16), on && current ? "Player" : "Play");
      return el("section", { class: "card preset" },
        el("div", { class: "tile-top" }, el("span", { class: "label" }, "Preset " + pad2(i + 1)),
          on && current ? el("span", { class: "air" + (isPlaying() ? " on" : "") }, isPlaying() ? "On air" : "Paused") : null),
        el("h2", {}, st.name), el("p", { class: "muted" }, st.seeds.join(" · ")),
        el("div", { class: "act-row" }, play,
          el("a", { class: "btn", href: `#/station/${st.id}/tune` }, svgUse("i-tune", 16), "Tuning"),
          el("button", { type: "button", class: "navlink quiet", onclick: () => openDialog(st) }, "Edit")));
    });
    $("#stations").replaceChildren(...cards);
  }
  renderPlaylistTiles();
  publishState();
}

function renderPlaylistTiles() {
  if ($("#playlists-section").hidden) return;
  const row = (p) => el("div", { class: "tile pl" },
    el("a", { class: "list-link", href: `#/playlists/${p.id}` }, playlistMosaic(p),
      el("span", { class: "grow" }, el("strong", { class: "name" }, p.name),
        el("span", { class: "muted small" }, `${p.songs} ${p.songs === 1 ? "song" : "songs"}`))),
    el("button", { type: "button", class: "round", "aria-label": "Play " + p.name, onclick: () => {
      go(`#/playlist/${p.id}`);
      if (pl?.id !== p.id || !current) openPlaylist(p.id, true);
      else if (!isPlaying()) $("#play").click();
    } }, svgUse(pl?.id === p.id && isPlaying() ? "i-radio" : "i-play", 18)));
  $("#playlists").replaceChildren(
    ...(queueInfo && (queueInfo.songs || isQueue()) ? [el("h2", {}, "Queue"), row(queueInfo)] : []),
    el("h2", {}, "Saved playlists"), ...playlists.map(row),
    ...(!playlists.length ? [el("p", { class: "muted" }, "Add songs from the library or save your queue as a playlist.")] : []));
}

function renderStation() {
  $("#player").hidden = view !== "player" || (!station && !pl);
  const isPl = !!pl;
  $("#station-stack").hidden = isPl;
  $("#source-link").href = isPl ? "#/playlists" : "#/stations";
  $("#tune-link").replaceChildren(svgUse(isPl ? "i-list" : "i-tune", 18), el("span", {}, isPl ? "Track list" : "Tuning"));
  $("#tune-link").title = isPl ? "Track list" : "Tuning";
  $("#tune-link").setAttribute("aria-label", $("#tune-link").title);
  $("#add-current").hidden = !current;
  $("#pl-mode").hidden = !isPl;
  renderPlaylistPanel();
  if (isPl) {
    $("#tune-link").href = `#/playlists/${pl.id}`;
    $("#station-name").replaceChildren(svgUse("i-list", 15), " ", isQueue() ? `Queue · ${pl.name}` : pl.name);
    $("#pl-mode").replaceChildren(...(pl.shuffle ? [svgUse("i-shuffle", 13), "Shuffle"] : ["In order"]),
      ...(isQueue() ? [] : [" · ", svgUse("i-repeat", 13), "Loop"]));
    return;
  }
  if (!station) return;
  $("#tune-link").href = `#/station/${station.id}/tune`;
  $("#station-name").textContent = station.name;
  const k = station.knobs;
  $("#adventure").value = k.adventure;
  $("#seed-share").value = k.seed_share;
  $("#live").checked = !!k.live;
  renderMix();
}

function renderMix() {
  const k = station.knobs;
  $("#adventure-val").textContent = Number(k.adventure).toFixed(2);
  $("#seed-share-val").textContent = `${Math.round(k.seed_share * 100)}%`;
  $("#live-description").textContent = k.live ? "Includes live performances." : "Studio recordings only.";
  $("#mix-sum").textContent = "Changes apply to upcoming tracks on " + station.name + ".";
  for (const input of document.querySelectorAll(".mix input[type=range]")) paintSlider(input);
}

function renderNow() {
  const p = current && current.pick;
  for (const li of document.querySelectorAll(".trk li.song")) li.classList.toggle("cur", !!p && li.dataset.track === p.track_id);
  // Only split a trailing feature credit. Keep the original string in Media Session and the window title.
  const credit = p?.title?.match(/^(.+?)\s+[([]((?:feat\.?|ft\.?|featuring)\s+[^()[\]]+)[)\]]$/i);
  $("#title").textContent = credit ? credit[1] : p?.title || (pl || station)?.name || "—";
  $("#title").classList.toggle("long", $("#title").textContent.length > 32);
  $("#credit").hidden = !credit;
  $("#credit").textContent = credit ? credit[2] : "";
  $("#artist").textContent = p?.artist || "";
  $("#artist").href = p ? "#/artist/" + encodeURIComponent(p.artist) : "#/library";
  $("#album").textContent = p ? p.album : "";
  $("#album").disabled = $(".art-wrap").disabled = !p;
  const meta = [p?.year, p?.styles?.[0]].filter(Boolean);
  $("#metadata").textContent = p ? (p.album && meta.length ? " · " : "") + meta.join(" · ") :
    pl ? "Press play to start the playlist." : "Press play to start the station.";
  const labels = { seed: "From your seed artists", explore: "Exploring nearby", wildcard: "Linked by listeners" };
  $("#bucket").textContent = labels[p?.why?.bucket] || "Station pick";
  $("#add-current").hidden = !p;
  $("#why-box").hidden = !p?.why;
  $("#why-empty").hidden = !!p?.why;
  document.body.style.removeProperty("--glow");
  document.body.style.removeProperty("--glow-secondary");
  const art = $("#art");
  if (p) {
    art.hidden = false;
    $("#art-fallback").hidden = true;
    art.src = `/api/tracks/${encodeURIComponent(p.track_id)}/cover`;
  } else {
    art.hidden = true;
    $("#art-fallback").hidden = false;
  }
  updateProgress(current?.deck.el.currentTime || 0, p?.duration || 0);
  renderWhy();
  renderVotes();
  renderNext();
  renderPlayState();
  renderMini();
  if (p) {
    setStatus("");
    document.title = `${p.title} · ${p.artist}`;
    if ("mediaSession" in navigator) {
      navigator.mediaSession.metadata = new MediaMetadata({
        title: p.title, artist: p.artist, album: p.album,
        artwork: [{ src: `/api/tracks/${encodeURIComponent(p.track_id)}/cover`, sizes: "512x512", type: "image/jpeg" }],
      });
    }
  } else {
    document.title = "Pixel Radio";
  }
}

function renderNext() {
  const n = queue[0];
  $("#next").hidden = !n || !current;
  if (n) $("#next-text").title = $("#next-text").textContent = `${n.artist} · ${n.title}`;
}

const pct = (v) => Math.round(Math.max(0, Math.min(1, (v - 0.3) / 0.7)) * 100);

function renderWhy() {
  const box = $("#why");
  const p = current && current.pick;
  if (!p || !p.why) { box.replaceChildren(); $("#why-sum").textContent = ""; return; }
  const w = p.why;
  const rows = [["Sounds like your seeds", w.seed], ["Artist close to your seeds", w.artist], ["Style match", w.style]];
  // listener links are already 0..1; shift them onto the meters' 0.3..1 scale so 1.0 reads 100
  if (w.link) rows.unshift(["Linked by listeners", 0.3 + 0.7 * w.link]);
  // optional signals only when they register at all (a 0 meter is noise)
  if (w.up && pct(w.up) > 0) rows.push(["Like tracks you liked", w.up]);
  if (w.user && pct(w.user) > 0) rows.push(["Like your account profile", w.user]);
  if (w.down && pct(w.down) > 0) rows.push(["Like tracks you disliked", w.down]);
  const kids = [];
  for (const [label, v] of rows) {
    const meter = el("span", { class: "meter", "aria-hidden": "true" }, Object.assign(el("i"), { style: `width:${pct(v)}%` }));
    kids.push(el("span", {}, label), meter, el("span", { class: "mono", title: v.toFixed(3) }, String(pct(v))));
  }
  const extra = [];
  if (w.via) extra.push(w.through ? `listeners link ${w.via} → ${w.through} → this artist` : `listeners of ${w.via} also play this artist`);
  if (w.song) extra.push(w.song > 0 ? "you liked this song" : "you disliked this song");
  if (w.lean) extra.push(`your votes lean this artist ${w.lean > 0 ? "+" : ""}${w.lean.toFixed(2)}`);
  if (w.adjust) extra.push(`artist adjusted ${w.adjust > 0 ? "+" : ""}${w.adjust.toFixed(2)}`);
  if (w.relaxed) extra.push("gaps relaxed to find a pick");
  extra.push(`track #${w.track_rank} by this artist`);
  kids.push(el("span", { class: "note" }, extra.join(" · ")));
  box.replaceChildren(...kids);
  $("#why-sum").textContent = w.bucket === "wildcard"
    ? `wild card via ${w.via || "listeners"} · style match ${pct(w.style)}`
    : `Style match ${pct(w.style)}% · Artist #${w.artist_rank} in the ${w.bucket} pool`;
}

function renderVotes() {
  const v = current ? current.pick.vote : 0;
  const up = $("#up");
  up.setAttribute("aria-pressed", String(v >= 1));
  up.classList.toggle("loved", v >= 2);
  up.setAttribute("aria-label", v >= 2 ? "Loved (double like)" : "Thumbs up");
  const down = $("#down");
  if (pl) {
    // in a playlist there's nothing to steer away from: the button is shuffle
    down.classList.add("shuffle");
    down.replaceChildren(svgUse("i-shuffle", 22));
    down.setAttribute("aria-pressed", String(!!pl.shuffle));
    down.setAttribute("aria-label", "Shuffle");
    down.title = pl.shuffle ? "Shuffle is on (S)" : "Shuffle is off (S)";
  } else {
    if (down.classList.contains("shuffle")) {
      down.classList.remove("shuffle");
      down.replaceChildren(svgUse("i-down", 22));
      down.setAttribute("aria-label", "Thumbs down");
      down.title = "Not for this station (−)";
    }
    down.setAttribute("aria-pressed", String(v < 0));
  }
  publishState();
}

let nowPlayingSeen = true;
let suspended = null;

function renderMini() {
  const p = current?.pick;
  const mini = $("#mini");
  mini.hidden = !p || (view === "player" && nowPlayingSeen && !mini.closest("dialog"));
  if (!p) return;
  $("#mini-title").textContent = $("#title").textContent;
  $("#mini .mini-text").title = `Return to player · ${p.title} · ${p.artist}`;
  $("#mini-artist").textContent = [p.artist, (pl || station)?.name].filter(Boolean).join(" · ");
  const art = $("#mini-art");
  const src = `/api/tracks/${encodeURIComponent(p.track_id)}/cover?w=160`;
  if (art.getAttribute("src") !== src) {
    art.hidden = false;
    art.src = src;
  }
}

function paintSlider(input) {
  input.style.setProperty("--fill", `${Number(input.value) / Number(input.max) * 100}%`);
}

function updateProgress(pos, duration) {
  for (const input of [$("#seek"), $("#mini-seek")]) {
    input.value = duration ? Math.round(pos / duration * 1000) : 0;
    paintSlider(input);
  }
  $("#mini-cur").textContent = $("#t-cur").textContent = fmt(pos);
  $("#mini-dur").textContent = $("#t-dur").textContent = fmt(duration);
}

function returnToPlayer() {
  const dialog = $("dialog[open]");
  if (view !== "player" || dialog) {
    suspended = { view, hash: location.hash, scroll: window.scrollY, dialog, dialogScroll: dialog?.scrollTop };
    if (dialog) dialog.close();
    $("#resume-view").hidden = false;
    $("#resume-view").textContent = dialog ? "Resume edit" : "Back to " + view;
  }
  if (view !== "player") go("#/");
  else window.scrollTo(0, 0);
}

function resumeView() {
  const saved = suspended;
  if (!saved) return;
  suspended = null;
  $("#resume-view").hidden = true;
  // The inactive view is still mounted, including its search results and unsaved inputs.
  if (saved.view !== "player") {
    history.pushState(null, "", saved.hash);
    routedTo = location.href;
    showView(saved.view);
  }
  window.scrollTo(0, saved.scroll);
  if (saved.dialog) {
    showEditor(saved.dialog);
    saved.dialog.scrollTop = saved.dialogScroll;
  }
}

function showEditor(dialog) {
  if (suspended?.dialog === dialog) {
    suspended = null;
    $("#resume-view").hidden = true;
  }
  dialog.prepend($("#mini"));
  renderMini();
  dialog.showModal();
}

function renderPlayState() {
  const playing = isPlaying();
  const b = $("#play");
  b.classList.toggle("is-playing", playing);
  b.setAttribute("aria-label", playing ? "Pause" : "Play");
  $("#mini-play").setAttribute("aria-label", playing ? "Pause" : "Play");
  $("#mini-play").replaceChildren(svgUse(playing ? "i-pause" : "i-play", 18));
  const air = $("#air");
  air.textContent = playing ? "ON AIR" : "PAUSED";
  air.classList.toggle("on", playing);
  $("#np-pixel").src = playing ? "pixel-listening.webp" : "pixel-napping.webp"; // Pixel listens along, naps when paused
  renderStations();
  if (pl) {
    renderPlaylistPanel();
    if (!playing) saveCursor(); // a pause keeps the spot for another device
  } else saveResume();
  if ("mediaSession" in navigator) navigator.mediaSession.playbackState = playing ? "playing" : "paused";
  publishState();
}

function renderHistory() {
  const mark = (p) => p.vote >= 2 ? ["LOVE", "mark-like"] : p.vote === 1 ? ["LIKE", "mark-like"] : p.vote <= -1 ? ["DISLIKE", "mark-dislike"] : p.outcome === "skip" ? ["SKIP", ""] : ["", ""];
  const shown = played.slice(0, 50);
  $("#history").replaceChildren(...shown.map((p, i) => {
    const [m, cls] = mark(p);
    return el("li", {}, el("span", {}, pad2(i + 1)), el("span", { class: cls }, m), el("span", {}, `${p.artist} — ${p.title}`), el("span", {}, p.year || ""));
  }));
  const liked = played.filter((p) => p.vote >= 1).length;
  const skipped = played.filter((p) => p.outcome === "skip").length;
  $("#played-sum").textContent = played.length
    ? `${played.length} ${played.length === 1 ? "track" : "tracks"} · ${liked} liked · ${skipped} skipped` : "nothing yet";
}

// ---------------------------------------------------------------- station dialog

let editing = null; // station being edited, or null for new
let chosen = [];

function openDialog(st, seeds) {
  editing = st;
  chosen = st ? [...st.seeds] : seeds ? [...seeds] : [];
  $("#sd-preset").textContent = `PRESET CH ${st ? presetNum(st) : pad2(stations.length + 1)}`;
  $("#station-dialog-title").textContent = st ? "Edit station" : "New station";
  $("#sd-name").value = st ? st.name : "";
  $("#sd-delete").hidden = !st;
  $("#sd-error").textContent = "";
  $("#sd-search").value = "";
  renderChips();
  renderResults();
  showEditor($("#station-dialog"));
  $("#sd-search").focus();
}

function renderChips() {
  $("#sd-seeds-label").textContent = `SEED ARTISTS · ${chosen.length}`;
  $("#sd-chips").replaceChildren(...chosen.map((a) => el("span", { class: "chip" }, a,
    el("button", { type: "button", "aria-label": `Remove ${a}`, onclick: () => { chosen = chosen.filter((x) => x !== a); renderChips(); renderResults(); } }, "×"))));
}

function renderResults() {
  const q = $("#sd-search").value.trim().toLowerCase();
  const list = artists.filter((a) => !chosen.includes(a.name) && (!q || a.name.toLowerCase().includes(q))).slice(0, q ? 20 : 5);
  $("#sd-results").replaceChildren(...list.map((a) => el("li", {}, el("button", {
    type: "button", onclick: () => { chosen.push(a.name); $("#sd-search").value = ""; renderChips(); renderResults(); $("#sd-search").focus(); },
  }, el("span", { class: "grow" }, a.name, el("span", {}, a.styles.join(", "))), el("span", { class: "mono" }, String(a.tracks))))));
  $("#sd-results-foot").hidden = list.length === 0;
}

async function saveDialog(ev) {
  ev.preventDefault();
  if (!chosen.length) { $("#sd-error").textContent = "Pick at least one artist."; return; }
  const body = { name: $("#sd-name").value, seeds: chosen };
  try {
    const st = editing ? await api("PATCH", `/api/stations/${editing.id}`, body) : await api("POST", "/api/stations", body);
    $("#station-dialog").close();
    stations = await api("GET", "/api/stations");
    if (editing && station && station.id === st.id) {
      station = st;
      await clearQueue(); // seeds changed: drop the pick made under the old seeds
      renderStation();
      renderStations();
      if (current) fetchNext();
    } else if (editing) {
      renderStations();
    } else {
      go(`#/station/${st.id}`);
      await openStation(st, true);
    }
    if (view === "tune" && editing) tune.stationPage($("#tune"), st.id);
  } catch (e) {
    $("#sd-error").textContent = e.message;
  }
}

async function deleteStation() {
  if (!editing) return;
  try {
    await api("DELETE", `/api/stations/${editing.id}`);
    $("#station-dialog").close();
    if (view === "tune") go("#/stations");
    if (station && station.id === editing.id) { if (ctx) stopAll(); station = null; renderNow(); }
    stations = await api("GET", "/api/stations");
    renderStations();
    renderStation();
  } catch (e) {
    $("#sd-error").textContent = e.message;
  }
}

// ---------------------------------------------------------------- knobs

// Debounce per station. A user can switch stations while a save is pending.
const mixSaves = new Map();
function knobsChanged() {
  if (!station) return;
  const id = station.id;
  const knobs = { adventure: Number($("#adventure").value), seed_share: Number($("#seed-share").value), live: $("#live").checked };
  const previous = mixSaves.get(id);
  const saved = previous?.saved || station.knobs;
  station.knobs = knobs;
  renderMix();
  $("#mix-sum").textContent = "Updating upcoming tracks…";
  clearTimeout(previous?.timer);
  const change = { saved, pending: previous?.pending };
  mixSaves.set(id, change);
  change.timer = setTimeout(async () => {
    await change.pending;
    if (mixSaves.get(id) !== change) return;
    change.pending = api("PATCH", `/api/stations/${id}`, { knobs }).then(async (updated) => {
      const next = mixSaves.get(id);
      if (!next) return;
      next.saved = updated.knobs;
      if (next !== change) return;
      const preset = stations.find(s => s.id === id);
      if (preset) preset.knobs = updated.knobs;
      if (station?.id !== id) return;
      station.knobs = updated.knobs;
      $("#mix-sum").textContent = "Mix updated. Changes apply to upcoming tracks.";
      await clearQueue();
      if (current && station?.id === id) fetchNext();
    }).catch((e) => {
      if (mixSaves.get(id) !== change) return;
      const preset = stations.find(s => s.id === id);
      if (preset) preset.knobs = change.saved;
      if (station?.id !== id) return;
      station.knobs = change.saved;
      renderStation();
      $("#mix-sum").textContent = "Could not save the mix. " + e.message;
    }).finally(() => { if (mixSaves.get(id) === change) mixSaves.delete(id); });
  }, 400);
}

// ---------------------------------------------------------------- views

let view = "player";
let booted = false;

function showView(v) {
  view = v;
  $("#view-player").hidden = !["player", "stations", "playlists", "playlist"].includes(v);
  for (const id of ["tune", "account", "catalog", "library"]) $("#" + id).hidden = v !== id;
  const active = { tune: "stations", catalog: "library", playlist: "playlists" }[v] || v;
  for (const link of document.querySelectorAll(".topnav a")) {
    link.setAttribute("aria-current", link.hash === "#/" + active ? "page" : "false");
  }
  if (v !== "player") {
    suspended = null;
    $("#resume-view").hidden = true;
  }
  document.body.classList.toggle("on-player", v === "player");
  renderStations();
  renderStation();
  renderMini();
  window.scrollTo(0, 0);
}

// Moving between pages changes the address with pushState, never a hash navigation: WebKit (Safari, the Mac app) loads
// the whole page again after a hash navigation on a plain-http address other than localhost (a home server on the LAN),
// which stopped the music at every station switch. pushState is no navigation. The route follows a moment later, as
// hashchange did, so a click handler finishes first (a tile opens its station playing, then the route finds it open).
function go(hash) {
  if (hash === location.hash || (hash === "#/" && !location.hash)) return;
  history.pushState(null, "", hash);
  setTimeout(route);
}

let routedTo = null; // back and forward fire popstate, a typed address hashchange too: route each address once
const onAddress = () => { if (location.href !== routedTo) route(); };

function route() {
  routedTo = location.href;
  const h = location.hash;
  let m;
  if (h === "#/stations" || h === "#/playlists") {
    showView(h.slice(2));
  } else if ((m = h.match(/^#\/playlists\/(\d+)$/))) {
    preview = null;
    $("#pl-find").value = "";
    showView("playlist");
    previewPlaylist(Number(m[1]));
  } else if (/^#\/catalog(\?.*)?$/.test(h)) {
    showView("catalog");
    catalog.catalogPage($("#catalog"));
  } else if ((m = h.match(/^#\/library(?:\?q=(.*))?$/))) {
    showView("library");
    library.libraryPage($("#library"), m[1] ? decodeURIComponent(m[1]) : "");
  } else if ((m = h.match(/^#\/artist\/(.+)$/))) {
    showView("library");
    library.artistPage($("#library"), decodeURIComponent(m[1]));
  } else if ((m = h.match(/^#\/album\/(.+)$/))) {
    showView("library");
    library.albumPage($("#library"), decodeURIComponent(m[1]), current ? current.pick.track_id : null);
  } else if ((m = h.match(/^#\/playlist\/(\d+)$/))) {
    if ((!pl || pl.id !== Number(m[1])) && openingPl !== Number(m[1])) openPlaylist(Number(m[1]), false);
    showView("player");
  } else if ((m = h.match(/^#\/new-station\/(.+)$/))) {
    showView("player");
    history.replaceState(null, "", "#/");
    openDialog(null, [decodeURIComponent(m[1])]);
  } else if ((m = h.match(/^#\/account(?:\/(adjust|bans|liked|devices|family|analyzer))?$/))) {
    showView("account");
    tune.accountPage($("#account"), m[1] || null);
  } else if ((m = h.match(/^#\/station\/(\d+)\/tune$/))) {
    showView("tune");
    tune.stationPage($("#tune"), Number(m[1]));
  } else {
    if ((m = h.match(/^#\/station\/(\d+)$/)) && (!station || station.id !== Number(m[1]))) {
      const st = stations.find((s) => s.id === Number(m[1]));
      if (st) openStation(st, false);
    }
    showView("player");
  }
}

// After an edit on a tuning page: the queued pick predates it, so fetch a fresh one.
async function stationChanged(stationId) {
  if (!station || (stationId !== null && stationId !== station.id)) return;
  await clearQueue();
  if (current) fetchNext();
}

catalog.init({ api, el, svgUse });
library.init({ api, el, svgUse, go, onAdded: (id) => refreshPlaylist(id), onPlay: (id, items) => playAdded(id, items), playQueue, queueAdd,
  playing: () => (current ? current.pick.track_id : null) });

async function signOut() {
  if (ctx) stopAll();
  await api("POST", "/api/logout").catch(() => {});
  location.reload();
}

tune.init({
  api, el, fmt, svgUse, pad2,
  me: () => me,
  stations: () => stations,
  presets,
  artists: () => artists,
  changed: stationChanged,
  editStation: (st) => openDialog(st),
  currentStation: () => station?.id,
  mix: () => {
    returnToPlayer();
    setTimeout(() => $('button[aria-controls="mix-panel"]').click());
  },
  send: (sid, events) => api("POST", `/api/stations/${sid}/events`, events),
  logout: signOut,
});

// ---------------------------------------------------------------- boot

// The sign-in form, or on a new server (no accounts yet) the form that creates the first one.
async function showLogin() {
  $("#app").hidden = true;
  $("#login").hidden = false;
  let setup = false;
  try { setup = (await api("GET", "/api/setup")).needed; } catch {}
  $("#login-form").hidden = setup;
  $("#setup-form").hidden = !setup;
}

async function boot() {
  try {
    me = await api("GET", "/api/me");
  } catch (e) {
    if (e.status === 401) return;
    throw e;
  }
  $("#login").hidden = true;
  $("#app").hidden = false;
  try {
    [artists, stations, playlists] = await Promise.all([api("GET", "/api/artists"), api("GET", "/api/stations"),
      api("GET", "/api/playlists").catch(() => []), loadQueue()]);
  } catch (e) {
    const note = $("#empty-note");
    note.hidden = false;
    note.textContent = e.status === 503 ? "The library hasn't been imported yet." : e.message;
  }
  booted = true;
  // the remembered station or playlist ("p" and its ID), else preset 01 (selected, not playing: audio needs a click)
  const remembered = store.get("station") || "";
  const lastPl = remembered.startsWith("p") && (playlists.find((p) => `p${p.id}` === remembered) ||
    (queueInfo && queueInfo.songs && `p${queueInfo.id}` === remembered && queueInfo));
  const last = stations.find((s) => String(s.id) === remembered) || (!lastPl && presets()[0]);
  if (lastPl && !/^#\/(station|playlist)\//.test(location.hash)) await openPlaylist(lastPl.id, false);
  else if (last) openStation(last, false);
  route();
  renderHistory();
}

let seeking = false;

function wire() {
  $("#login-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const f = new FormData(ev.target);
    try {
      await api("POST", "/api/login", { name: f.get("name"), password: f.get("password") });
      $("#login-error").textContent = "";
      boot();
    } catch (e) {
      $("#login-error").textContent = e.status === 401 ? "Wrong name or password." : e.message;
    }
  });
  $("#setup-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const f = new FormData(ev.target);
    try {
      await api("POST", "/api/setup", { code: f.get("code"), name: f.get("name"), password: f.get("password"), device: "Web" });
      $("#setup-error").textContent = "";
      $("#setup-form").hidden = true;
      $("#login-form").hidden = false;
      boot();
    } catch (e) {
      if (e.status === 409) showLogin();
      $("#setup-error").textContent = e.message;
    }
  });
  $("#empty-new").addEventListener("click", () => openDialog(null));

  $("#edit-playlist").addEventListener("click", () => openPlaylistDialog(displayedList()));
  $("#save-queue").addEventListener("click", () => openPlaylistDialog(displayedList()));
  $("#add-current").addEventListener("click", (ev) => {
    // from a station's now playing: add it, and the station keeps playing
    if (current) library.openAdd(ev.currentTarget, { tracks: [current.pick.track_id] }, `${current.pick.artist} — ${current.pick.title}`, 1, "song", { play: false });
  });
  $("#playlist-form").addEventListener("submit", savePlaylistDialog);
  // Cancel is a plain button, not a submit one: Enter in a field submits with the form's first submit button, which is Save
  for (const b of document.querySelectorAll("dialog [data-close]")) b.addEventListener("click", () => b.closest("dialog").close());
  $("#pd-delete").addEventListener("click", deletePlaylist);
  $("#pl-play").addEventListener("click", () => playListSelection(undefined, false));
  $("#pl-shuffle").addEventListener("click", () => playListSelection(undefined, true));
  $("#pl-find").addEventListener("input", renderPlaylistPanel);
  wirePlaylistDrag();
  $("#station-form").addEventListener("submit", saveDialog);
  $("#sd-delete").addEventListener("click", deleteStation);
  $("#sd-search").addEventListener("input", renderResults);
  $("#sd-search").addEventListener("keydown", (ev) => {
    if (ev.key === "Enter") {
      ev.preventDefault();
      const first = $("#sd-results button");
      if (first) first.click();
    }
  });

  $("#play").addEventListener("click", async () => {
    ensureAudio();
    if (!current && pl) { openPlaylist(pl.id, true); return; }
    if (!current) { await fetchNext(); advance("start"); return; }
    if (current.deck.el.paused) {
      current.deck.el.play().catch((e) => setStatus(`Playback blocked: ${e.message}. Press play.`));
      if (current.resumed) { current.resumed = false; if (station && !pl && !queue.length) fetchNext(); }
    } else current.deck.el.pause();
  });
  $("#skip").addEventListener("click", () => { ensureAudio(); advance("skip"); });
  // 👍: a click cycles none → 👍 → 👍👍 → none; holding it half a second goes straight to 👍👍
  {
    const up = $("#up");
    let timer = null, held = false;
    const cancel = () => { clearTimeout(timer); timer = null; };
    up.addEventListener("pointerdown", (ev) => {
      if (ev.button !== 0) return;
      held = false;
      timer = setTimeout(() => { timer = null; held = true; if (navigator.vibrate) navigator.vibrate(15); vote("love"); }, 500);
    });
    for (const t of ["pointerup", "pointerleave", "pointercancel"]) up.addEventListener(t, cancel);
    up.addEventListener("contextmenu", (ev) => ev.preventDefault()); // a long touch would open the menu
    up.addEventListener("click", () => { if (held) { held = false; return; } vote("up"); });
  }
  $("#down").addEventListener("click", () => vote("down"));
  const banAndSkip = async (doBan, msg) => {
    if (!current) return;
    const p = current.pick;
    await doBan(p);
    await clearQueue();
    await advance("skip");
    setStatus(msg(p));
  };
  $("#suggest-no").addEventListener("click", () => {
    if (suggested) store.set(`aip.keep.${suggested.sid}.${suggested.artist}`, "1");
    hideSuggest();
  });
  $("#suggest-ban").addEventListener("click", async () => {
    const s = suggested;
    hideSuggest();
    if (!s || !station || station.id !== s.sid) return;
    await send({ type: "ban_artist", artist: s.artist });
    await clearQueue();
    if (current && current.pick.artist === s.artist) await advance("skip");
    else fetchNext();
    setStatus(`${s.artist} won't play on this station again (undo on the Tuning page).`);
  });
  $("#ban").addEventListener("click", () => banAndSkip(
    (p) => send({ type: "ban_artist", track_id: p.track_id, artist: p.artist }),
    (p) => `${p.artist} won't play on this station again (undo on the Tuning page).`));
  $("#ban-all").addEventListener("click", () => banAndSkip(
    (p) => api("PUT", "/api/account/overrides", { kind: "ban_artist", target: p.artist }),
    (p) => `${p.artist} won't play on any of your stations (undo under Account & taste).`));
  $("#ban-song").addEventListener("click", () => banAndSkip(
    (p) => send({ type: "ban_song", track_id: p.track_id }),
    (p) => `"${p.title}" won't play on this station again, from any release (undo on the Tuning page).`));
  $("#ban-song-all").addEventListener("click", () => banAndSkip(
    (p) => api("PUT", "/api/account/overrides", { kind: "ban_song", target: p.track_id }),
    (p) => `"${p.title}" won't play on any of your stations (undo under Account & taste).`));
  $("#mix-reset").addEventListener("click", () => {
    $("#adventure").value = 0.5;
    $("#seed-share").value = 0.35;
    $("#live").checked = false;
    knobsChanged();
  });
  for (const button of document.querySelectorAll("#station-stack .tabs button")) {
    button.addEventListener("click", () => {
      for (const tab of button.parentElement.children) {
        tab.setAttribute("aria-pressed", String(button === tab));
        document.getElementById(tab.getAttribute("aria-controls")).hidden = button !== tab;
      }
      document.getElementById(button.getAttribute("aria-controls")).scrollIntoView({ block: "nearest" });
    });
  }
  for (const node of [$(".art-wrap"), $("#album")]) {
    node.addEventListener("click", () => current && library.openAlbum(current.pick.track_id));
  }
  $("#more-current").addEventListener("click", (ev) => {
    if (!current) {
      if (station) openDialog(station);
      else if (pl) openPlaylistDialog(pl);
      return;
    }
    const p = current.pick;
    const extra = [
      { icon: "i-disc", label: "Open album", run: () => library.openAlbum(p.track_id) },
      { icon: "i-user", label: "View artist", run: () => go("#/artist/" + encodeURIComponent(p.artist)) },
    ];
    if (station) extra.push({ icon: "i-radio", label: "Edit station", run: () => openDialog(station) });
    else extra.push({ icon: "i-list", label: isQueue() ? "Save as playlist" : "Edit playlist", run: () => openPlaylistDialog(pl) });
    library.openMenu(ev.currentTarget, { tracks: [p.track_id] }, p.title, extra);
  });
  $("#mini-art").addEventListener("error", () => { $("#mini-art").hidden = true; });
  $("#mini-play").addEventListener("click", () => $("#play").click());
  $("#station-new").addEventListener("click", () => openDialog(null));
  $("#playlist-new").addEventListener("click", () => openPlaylistDialog(null));
  $("#mini-skip").addEventListener("click", () => $("#skip").click());
  $("#mini .mini-text").addEventListener("click", returnToPlayer);
  $("#resume-view").addEventListener("click", resumeView);
  for (const dialog of document.querySelectorAll("dialog")) {
    dialog.addEventListener("close", () => {
      if (dialog.open || !dialog.contains($("#mini"))) return;
      $("#app").append($("#mini"));
      renderMini();
    });
  }
  new IntersectionObserver(([entry]) => {
    nowPlayingSeen = entry.isIntersecting;
    renderMini();
  }).observe($(".transport"));
  window.addEventListener("popstate", onAddress);
  window.addEventListener("hashchange", onAddress);
  // in-app links ("#/…") go through go() as well
  document.addEventListener("click", (ev) => {
    if (ev.defaultPrevented || ev.button !== 0 || ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey) return;
    const a = ev.target instanceof Element && ev.target.closest('a[href^="#/"]');
    if (!a || a.target) return;
    ev.preventDefault();
    go(a.getAttribute("href"));
  });
  // closing the tab drops the queued pick unplayed; on a return from the back/forward cache it is gone server-side
  setInterval(() => { if (isPlaying()) saveResume(); }, 15000);
  window.addEventListener("pagehide", () => {
    if (pl) saveCursor(true);
    else saveResume();
    if (station && !pl && queue.length) {
      navigator.sendBeacon(`/api/stations/${station.id}/events`,
        new Blob([JSON.stringify(queue.map((p) => ({ type: "discard", track_id: p.track_id })))], { type: "application/json" }));
    }
  });
  window.addEventListener("pageshow", (e) => {
    if (e.persisted && queue.length) {
      queue = [];
      queueGen++;
      renderNext();
      if (current) fetchNext();
    }
  });
  $("#art").addEventListener("error", () => { $("#art").hidden = true; $("#art-fallback").hidden = false; });
  $("#art").addEventListener("load", captureArt);

  for (const seek of [$("#seek"), $("#mini-seek")]) {
    seek.addEventListener("input", () => { seeking = true; paintSlider(seek); });
    seek.addEventListener("change", () => {
      seeking = false;
      if (current && isFinite(current.deck.el.duration)) current.deck.el.currentTime = seek.value / 1000 * current.deck.el.duration;
    });
    seek.addEventListener("blur", () => { seeking = false; });
  }
  for (const id of ["#adventure", "#seed-share", "#live"]) $(id).addEventListener("input", knobsChanged);
  const volumes = [$("#volume"), $("#mini-volume")];
  function syncVolume(value) {
    for (const input of volumes) { input.value = value; paintSlider(input); }
  }
  for (const volume of volumes) volume.addEventListener("input", () => {
    if (master) master.gain.value = Number(volume.value);
    store.set("volume", volume.value);
    syncVolume(volume.value);
  });
  syncVolume(store.get("volume") ?? 1);

  if ("mediaSession" in navigator) {
    navigator.mediaSession.setActionHandler("play", () => current && current.deck.el.play());
    navigator.mediaSession.setActionHandler("pause", () => current && current.deck.el.pause());
    navigator.mediaSession.setActionHandler("nexttrack", () => advance("skip"));
  }

  document.addEventListener("keydown", (ev) => {
    if (ev.target.closest("input, dialog, textarea, summary, button, a") || ev.ctrlKey || ev.metaKey || ev.altKey || (!station && !pl)) return;
    if (ev.key === " ") { ev.preventDefault(); $("#play").click(); }
    else if (ev.key === "ArrowRight" || ev.key === "n") $("#skip").click();
    else if (ev.key === "+" || ev.key === "=") vote("up");
    else if (ev.key === "-" && !pl) vote("down");
    else if (ev.key === "s" && pl) toggleShuffle();
  });
}

// ---------------------------------------------------------------- desktop apps

// The Mac and Windows apps show this page in a web view (WKWebView, WebView2). The player posts its state to the
// app, which drives a widget or a mini player, and the app sends commands back: window.aiPlayerHost.command(name)
// on the Mac, a web message on Windows. In a plain browser none of this runs.
const hostPost = window.webkit && window.webkit.messageHandlers && window.webkit.messageHandlers.aiplayer
  ? (m) => window.webkit.messageHandlers.aiplayer.postMessage(m)
  : window.chrome && window.chrome.webview ? (m) => window.chrome.webview.postMessage(m) : null;
let hostArt = { id: null, data: "" };
let statePending = false;

function publishState() {
  if (!hostPost || statePending) return;
  statePending = true;
  queueMicrotask(() => {
    statePending = false;
    const p = current && current.pick;
    const a = current && current.deck.el;
    hostPost({
      type: "state",
      // a playlist shows as the "station" with mode "playlist"; the app then shows shuffle where 👎 was
      station: pl ? { id: pl.id, name: pl.name } : station ? { id: station.id, name: station.name } : null,
      mode: pl ? "playlist" : "station",
      shuffle: !!(pl && pl.shuffle),
      stations: presets().map((st) => ({ id: st.id, name: st.name })), // the tray's Stations menu
      track: p ? { id: p.track_id, artist: p.artist, title: p.title, album: p.album || "", year: p.year || "" } : null,
      art: p && hostArt.id === p.track_id ? hostArt.data : "",
      playing: isPlaying(),
      vote: p ? p.vote || 0 : 0,
      position: a && isFinite(a.currentTime) ? a.currentTime : 0,
      duration: a && isFinite(a.duration) ? a.duration : (p ? p.duration || 0 : 0),
    });
  });
}

// The cover as a small JPEG data URL, so the app needs no session of its own to show it.
function captureArt() {
  const p = current && current.pick, img = $("#art");
  if (!p || !img.naturalWidth) return;
  // A small sample gives the sleeve its ambient light without blurring a full-size cover.
  try {
    const canvas = document.createElement("canvas");
    canvas.width = canvas.height = 8;
    const c = canvas.getContext("2d");
    c.drawImage(img, 0, 0, 8, 8);
    const pixels = c.getImageData(0, 0, 8, 8).data;
    const colors = [];
    for (let i = 0; i < pixels.length; i += 4) {
      const rgb = [...pixels.slice(i, i + 3)];
      colors.push({ rgb, saturation: Math.max(...rgb) - Math.min(...rgb) });
    }
    colors.sort((a, b) => b.saturation - a.saturation);
    const main = colors[0].rgb;
    const second = colors.find(({ rgb }) => rgb.some((v, i) => Math.abs(v - main[i]) > 100));
    if (colors[0].saturation > 32) document.body.style.setProperty("--glow", `rgba(${main},.29)`);
    if (second) document.body.style.setProperty("--glow-secondary", `rgba(${second.rgb},.16)`);
  } catch { /* Keep the midnight palette when artwork pixels are unavailable. */ }
  if (!hostPost) return;
  try {
    const c = document.createElement("canvas");
    c.width = c.height = 300;
    c.getContext("2d").drawImage(img, 0, 0, 300, 300);
    hostArt = { id: p.track_id, data: c.toDataURL("image/jpeg", 0.85) };
  } catch { hostArt = { id: p.track_id, data: "" }; }
  publishState();
}

function hostCommand(name) {
  switch (name) {
    case "toggle": $("#play").click(); break;
    case "play": if (!isPlaying()) $("#play").click(); break;
    case "pause": if (isPlaying()) $("#play").click(); break;
    case "skip": if (current) $("#skip").click(); break;
    case "up": if (current) vote("up"); break;
    case "love": if (current) vote("love"); break;
    case "down": if (pl) toggleShuffle(); else if (current) vote("down"); break;
    case "shuffle": if (pl) toggleShuffle(); break;
    case "state": publishState(); break;
    default: {
      // "station:<id>": tune in from the app's Stations menu, as a station tile does
      const m = /^station:(\d+)$/.exec(name);
      const st = m && presets().find((s) => String(s.id) === m[1]);
      if (!st) break;
      go(`#/station/${st.id}`);
      if (!station || station.id !== st.id || !current || pl) openStation(st, true);
      else if (!isPlaying()) $("#play").click();
    }
  }
}

if (hostPost) {
  // signed out in an app: the app's own address screen is a click away (Change Server… in its menus otherwise)
  $("#login-host").textContent = location.host;
  $("#login-server").hidden = false;
  $("#change-server").addEventListener("click", (ev) => {
    ev.preventDefault();
    hostPost({ type: "changeServer" });
  });
  window.aiPlayerHost = { command: hostCommand };
  if (window.chrome && window.chrome.webview) window.chrome.webview.addEventListener("message", (ev) => hostCommand(String(ev.data)));
  // seeking and the position drift between track changes: a light refresh lets the app's progress bar stay true
  setInterval(() => { if (isPlaying()) publishState(); }, 15000);
}

wire();
boot();
