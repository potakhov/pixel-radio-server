// The library: search and browse everything the radio can play, artist and album pages, and
// the "Add to playlist" popover used everywhere. Play and Shuffle put songs in the queue and play them now; Play
// next and Add to queue line them up.

let api, el, svgUse, onAdded, onPlay, playQueue, queueAdd, playing, go;

export function init(deps) {
  ({ api, el, svgUse, onAdded, onPlay, playQueue, queueAdd, playing, go } = deps);
}

// ---------------------------------------------------------------- data

let doc = null;      // { artists, albums, songs } from /api/library
let loading = null;
let folded = null;   // search keys, built once per document

async function load() {
  if (!loading) {
    loading = api("GET", "/api/library").then((d) => {
      doc = d;
      folded = {
        artists: d.artists.map((a) => fold(a.n)),
        albums: d.albums.map((a) => fold(a.n)),
        songs: d.songs.map((s) => fold(s[1])),
      };
      return d;
    }).finally(() => { loading = null; });
  }
  return doc || loading;
}

// case, accents and punctuation don't matter in a search
const fold = (s) => (s || "").normalize("NFKD").replace(/[̀-ͯ]/g, "").toLowerCase().replace(/[^\p{L}\p{N}]+/gu, " ").trim();

const cover = (trackId, w) => `/api/tracks/${encodeURIComponent(trackId)}/cover?w=${w}`;
const art = (name, kind, w) => `/api/artists/${encodeURIComponent(name)}/art/${kind}?w=${w}`;
const artistHref = (name) => `#/artist/${encodeURIComponent(name)}`;
const albumHref = (al) => `#/album/${encodeURIComponent(al.p)}`;
const fmtLen = (s) => !s ? "" : `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
const plural = (n, one, many) => `${n.toLocaleString()} ${n === 1 ? one : many}`;
const TYPES = [["album", "Albums"], ["single", "Singles & EPs"], ["ep", "Singles & EPs"], ["live", "Live"],
  ["compilation", "Compilations"], ["demo", "Demos"]];
const typeLabel = (t) => (TYPES.find(([k]) => k === t) || [t, "Albums"])[1];

function img(src, cls, alt = "") {
  const i = el("img", { src, alt, loading: "lazy", class: cls || "" });
  i.addEventListener("error", () => { i.replaceWith(el("span", { class: "ph " + (cls || "") })); });
  return i;
}

// An artist's photo, or a collage of their covers when the folder has none.
function photo(artist, a, cls, w) {
  if (artist.p) return el("span", { class: cls }, img(art(artist.n, "photo", w)));
  const covers = doc.albums.filter((al) => al.a === a).map((al) => al.c).slice(0, 4);
  if (covers.length === 1) return el("span", { class: cls }, img(cover(covers[0], w)));
  while (covers.length && covers.length < 4) covers.push(covers[0]);
  return el("span", { class: cls + " collage" }, ...covers.map((c) => img(cover(c, 160))));
}

function albumCard(al, showArtist) {
  return el("a", { class: "album-card", href: albumHref(al) },
    el("span", { class: "cv" }, img(cover(al.c, 320)),
      el("span", { class: "hover-acts" }, el("button", {
        type: "button", class: "fab play", title: "Play", "aria-label": `Play ${al.n}`,
        onclick: (ev) => { ev.preventDefault(); ev.stopPropagation(); playQueue({ album: al.p }); },
      }, svgUse("i-play", 16)), el("button", {
        type: "button", class: "fab", title: "Add to playlist", "aria-label": `Add ${al.n} to a playlist`,
        onclick: (ev) => { ev.preventDefault(); ev.stopPropagation(); openAdd(ev.currentTarget, { album: al.p }, al.n, al.k, "album"); },
      }, svgUse("i-plus", 18)))),
    el("b", { title: al.n }, al.n),
    el("small", {}, [showArtist ? doc.artists[al.a].n : null, al.y].filter(Boolean).join(" · ")));
}

// Play and Shuffle for an album or an artist: the songs replace the queue and play now.
function playButtons(req) {
  return [
    el("button", { type: "button", class: "btn primary lg", onclick: () => playQueue(req) }, svgUse("i-play", 16), "Play"),
    el("button", { type: "button", class: "btn lg", onclick: () => playQueue(req, { shuffle: true }) }, svgUse("i-shuffle", 16), "Shuffle"),
  ];
}

// The ⋯ menu: Play next, Add to queue, and whatever else the page offers (extra: [{icon, label, run}]).
function moreButton(req, what, extra = [], label = "More") {
  return el("button", { type: "button", class: "btn lg icon-only", title: label, "aria-label": `${label} for ${what}`, "aria-haspopup": "menu",
    onclick: (ev) => { ev.preventDefault(); ev.stopPropagation(); openMenu(ev.currentTarget, req, what, extra); } }, svgUse("i-more", 18));
}

export function openMenu(anchor, req, what, extra = []) {
  closePop();
  opening = true;
  setTimeout(() => { opening = false; });
  const items = [
    { icon: "i-next", label: "Play next", run: () => queueAdd(req, true, what) },
    { icon: "i-queue", label: "Add to queue", run: () => queueAdd(req, false, what) },
    ...extra,
  ];
  const pop = el("div", { class: "pop menu", role: "menu", "aria-label": what },
    el("ul", {}, ...items.map((it) => el("li", {}, el("button", { type: "button", role: "menuitem",
      onclick: () => { closePop(); it.run(); } }, svgUse(it.icon, 18), el("span", {}, it.label))))));
  document.body.append(pop);
  const r = anchor.getBoundingClientRect(), w = pop.offsetWidth, h = pop.offsetHeight;
  pop.style.left = Math.max(16, Math.min(innerWidth - w - 16, r.left)) + "px";
  pop.style.top = (r.bottom + h + 8 < innerHeight ? r.bottom + 8 : Math.max(16, r.top - h - 8)) + "px";
  pop.querySelector("button").focus();
}

function addButton(label, req, what, n, kind) {
  return el("button", { type: "button", class: "btn sm", title: "Add to playlist", "aria-label": `Add ${what} to a playlist`,
    onclick: (ev) => { ev.preventDefault(); ev.stopPropagation(); openAdd(ev.currentTarget, req, what, n, kind); } },
  svgUse("i-plus", 14), label || null);
}

// A small play button in a result row: an album from its start, a song alone.
function playOne(req, what) {
  return el("button", { type: "button", class: "btn sm", title: "Play", "aria-label": `Play ${what}`,
    onclick: (ev) => { ev.preventDefault(); ev.stopPropagation(); playQueue(req); } }, svgUse("i-play", 14));
}

// ---------------------------------------------------------------- the library page

export async function openAlbum(trackId) {
  const origin = location.href;
  try {
    await load();
    if (location.href !== origin) return;
    const song = doc.songs.find(s => s[0] === trackId);
    if (song) go(albumHref(doc.albums[song[2]]));
    else toast("This track is no longer in the library.");
  } catch (e) { toast(e.message); }
}

let tab = "artists";

export async function libraryPage(root, q, which) {
  if (which) tab = which;
  if (!doc) root.replaceChildren(el("div", { class: "page" }, el("p", { class: "muted" }, "Loading the library…")));
  try { await load(); } catch (e) { root.replaceChildren(el("div", { class: "page" }, el("p", { class: "error" }, e.message))); return; }
  const input = el("input", { type: "search", placeholder: "Artists, albums or songs", "aria-label": "Search the library", value: q || "" });
  let timer = null;
  input.addEventListener("input", () => {
    clearTimeout(timer);
    timer = setTimeout(() => {
      const v = input.value.trim();
      if (!input.isConnected) return;
      if (!root.hidden) history.replaceState(null, "", v ? `#/library?q=${encodeURIComponent(v)}` : "#/library");
      renderBody(body, v);
    }, 150);
  });
  const body = el("div", { class: "stack" });
  const counts = [plural(doc.artists.length, "artist", "artists"), plural(doc.albums.length, "album", "albums"),
    plural(doc.songs.length, "song", "songs")];
  root.replaceChildren(el("div", { class: "page" },
    el("header", { class: "page-head library-head" },
      el("div", {}, el("span", { class: "label" }, "Collection"), el("h1", {}, "Library"), el("p", {}, counts.join(" · "))),
      el("label", { class: "lib-search" }, svgUse("i-search", 19), input)), body));
  renderBody(body, q);
}

function renderBody(body, q) {
  if (q && fold(q)) renderResults(body, q);
  else renderBrowse(body);
}

function renderBrowse(body) {
  const tabs = el("div", { class: "lib-tabs" },
    ...[["artists", "Artists"], ["newest", "Newest releases"]].map(([k, label]) =>
      el("button", { type: "button", class: "toggle", "aria-pressed": String(tab === k), onclick: () => { tab = k; renderBrowse(body); } }, label)),
    el("a", { class: "toggle", href: "#/catalog" }, "All albums"));
  let content;
  if (tab === "newest") {
    const recent = [...doc.albums].filter((a) => /^\d{4}$/.test(a.y)).sort((a, b) => b.y.localeCompare(a.y)).slice(0, 36);
    content = el("div", { class: "album-grid" }, ...recent.map((a) => albumCard(a, true)));
  } else {
    const order = doc.artists.map((a, i) => i).sort((x, y) => doc.artists[x].n.localeCompare(doc.artists[y].n));
    content = el("div", { class: "artist-grid" }, ...order.map((i) => {
      const a = doc.artists[i];
      return el("a", { class: "artist-card", href: artistHref(a.n) }, photo(a, i, "pic", 320), el("b", { title: a.n }, a.n),
        el("small", {}, plural(a.r, "release", "releases")));
    }));
  }
  body.replaceChildren(tabs, content);
}

function mark(text, q) {
  const f = fold(q);
  const i = fold(text).indexOf(f);
  // fold() keeps lengths for most text; when it doesn't, show it unmarked
  if (i < 0 || fold(text).length !== text.length) return document.createTextNode(text);
  return el("span", {}, text.slice(0, i), el("mark", {}, text.slice(i, i + f.length)), text.slice(i + f.length));
}

function renderResults(body, q) {
  const f = fold(q);
  const hits = (keys, max) => {
    const out = [];
    for (let i = 0; i < keys.length && out.length < max; i++) if (keys[i].includes(f)) out.push(i);
    return out;
  };
  const arts = hits(folded.artists, 12).sort((x, y) => (folded.artists[y].startsWith(f) ? 1 : 0) - (folded.artists[x].startsWith(f) ? 1 : 0));
  const albs = hits(folded.albums, 12);
  const songs = hits(folded.songs, 30);
  const sect = (title, n, rows) => el("div", { class: "pl-panel" },
    el("div", { class: "pl-head" }, el("span", { class: "fold-title" }, title), el("span", { class: "fold-meta" }, String(n))),
    rows.length ? el("ul", { class: "res-list" }, ...rows) : el("p", { class: "pl-empty" }, "Nothing here."));
  const best = arts[0] !== undefined ? doc.artists[arts[0]] : null;
  const left = [];
  if (best) {
    left.push(el("a", { class: "panel best", href: artistHref(best.n) },
      best.p ? img(art(best.n, "photo", 320)) : null,
      el("span", {}, el("span", { class: "label" }, "Top result · artist"), el("h2", { class: "display" }, best.n),
        el("span", { class: "muted small" }, `${plural(best.r, "release", "releases")} · ${plural(best.s, "song", "songs")}`),
        el("span", { class: "act-row", style: "margin-top:12px" }, playOne({ artist: best.n }, best.n),
          addButton("Add to playlist", { artist: best.n }, best.n, best.s, "artist")))));
  }
  left.push(sect("Artists", arts.length, arts.map((i) => {
    const a = doc.artists[i];
    return el("li", {}, el("a", { class: "res-row", href: artistHref(a.n) },
      a.p ? img(art(a.n, "photo", 160), "round-pic") : el("span", { class: "ph round-pic" }),
      el("span", {}, el("b", {}, mark(a.n, q)), el("small", {}, plural(a.r, "release", "releases"))),
      addButton(null, { artist: a.n }, a.n, a.s, "artist")));
  })));
  left.push(sect("Albums", albs.length, albs.map((i) => {
    const al = doc.albums[i];
    return el("li", {}, el("a", { class: "res-row", href: albumHref(al) }, img(cover(al.c, 160)),
      el("span", {}, el("b", {}, mark(al.n, q)), el("small", {}, `${doc.artists[al.a].n} · ${al.y} · ${plural(al.k, "song", "songs")}`)),
      el("span", { class: "act-row" }, playOne({ album: al.p }, al.n), addButton(null, { album: al.p }, al.n, al.k, "album"))));
  })));
  const right = sect("Songs", songs.length, songs.map((i) => {
    const s = doc.songs[i], al = doc.albums[s[2]];
    return el("li", {}, el("a", { class: "res-row", href: albumHref(al) }, img(cover(s[0], 160)),
      el("span", {}, el("b", {}, mark(s[1], q)), el("small", {}, `${doc.artists[al.a].n} · ${al.n}`)),
      el("span", { class: "act-row" }, playOne({ tracks: [s[0]] }, s[1]), addButton(null, { tracks: [s[0]] }, s[1], 1, "song"))));
  }));
  body.replaceChildren(el("div", { class: "results-groups" }, el("div", { class: "stack" }, ...left), right));
}

// ---------------------------------------------------------------- artist page

export async function artistPage(root, name) {
  root.replaceChildren(el("div", { class: "page" }, el("p", { class: "muted" }, "Loading…")));
  let info;
  try {
    [, info] = await Promise.all([load(), api("GET", `/api/artists/${encodeURIComponent(name)}`)]);
  } catch (e) {
    root.replaceChildren(el("div", { class: "page" }, el("p", { class: "error" }, e.status === 404 ? `No artist called ${name} in the library.` : e.message)));
    return;
  }
  const a = doc.artists.findIndex((x) => x.n === info.name);
  const artist = doc.artists[a];
  const albums = doc.albums.filter((al) => al.a === a).sort((x, y) => (y.y || "").localeCompare(x.y || ""));
  const years = albums.map((al) => Number(al.y)).filter((y) => y > 0);
  const has = (k) => info.art.includes(k);

  const hero = el("section", { class: "artist-hero" + (has("logo") ? " has-logo" : "") },
    has("backdrop") ? el("span", { class: "bd", style: `background-image:url("${art(info.name, "backdrop", 1280)}")` }) : null,
    has("logo") ? el("img", { class: "logo-img", src: art(info.name, "logo", 640), alt: "" }) : null,
    el("div", { class: "row" }, photo(artist, a, "photo", 640),
      el("div", { class: "who" }, el("span", { class: "label" }, "Artist"), el("h1", { class: "display" }, info.name),
        el("span", { class: "facts" }, el("span", {}, plural(artist.r, "release", "releases")), el("span", {}, plural(artist.s, "song", "songs")),
          years.length ? el("span", {}, `${Math.min(...years)}–${Math.max(...years)}`) : null,
          info.liked ? el("span", { class: "c-good" }, `${info.liked} liked`) : null),
        el("span", { class: "act-row" }, ...playButtons({ artist: info.name }),
          el("button", { type: "button", class: "btn lg", onclick: (ev) => openAdd(ev.currentTarget, { artist: info.name }, info.name, artist.s, "artist") },
            svgUse("i-plus", 16), "Add to playlist"),
          el("a", { class: "btn lg", href: `#/new-station/${encodeURIComponent(info.name)}` }, svgUse("i-radio", 16), "Start a station"),
          moreButton({ artist: info.name }, info.name)))));

  const paras = (info.bio || "").split(/\n\s*\n/).filter(Boolean);
  const bioText = el("p", { class: paras.length > 1 || (paras[0] || "").length > 600 ? "clamp" : "" }, paras.join("\n\n") || "No biography yet.");
  const more = bioText.className ? el("button", { type: "button", class: "btn sm quiet", style: "margin-top:10px",
    onclick: (ev) => { bioText.classList.remove("clamp"); ev.currentTarget.remove(); } }, "Read more") : null;
  const side = [];
  if (info.tags.length) side.push(el("div", {}, el("span", { class: "label" }, "Tags"), el("div", { class: "tags" }, ...info.tags.map((t) => el("span", { class: "tag" }, t)))));
  if (info.similar.length) {
    side.push(el("div", {}, el("span", { class: "label" }, "Similar artists"), el("div", { class: "tags" },
      ...info.similar.map((s) => s.in_library
        ? el("a", { class: "tag", href: artistHref(s.name) }, s.name)
        : el("span", { class: "tag out", title: "Not in the library" }, s.name)))));
  }
  const yours = [...info.stations.map((s) => el("a", { class: "tag", href: `#/station/${s.id}` }, s.name)),
    ...info.playlists.map((p) => el("a", { class: "tag", href: `#/playlists/${p.id}` }, svgUse("i-list", 12), p.name))];
  if (yours.length) side.push(el("div", {}, el("span", { class: "label" }, "Your stations and playlists"), el("div", { class: "tags" }, ...yours)));
  const bio = el("section", { class: "panel bio" },
    el("div", {}, bioText, more, info.url ? el("p", { class: "src" }, "Biography from ", el("a", { href: info.url, target: "_blank", rel: "noopener" }, info.bio_source === "wikipedia" ? "Wikipedia" : "Last.fm"), " (CC BY-SA).") : null),
    el("div", { class: "side" }, ...side));

  const groups = new Map();
  for (const al of albums) {
    const k = typeLabel(al.t);
    if (!groups.has(k)) groups.set(k, []);
    groups.get(k).push(al);
  }
  const order = ["Albums", "Singles & EPs", "Live", "Compilations", "Demos"];
  const secs = order.filter((k) => groups.has(k)).map((k) => el("section", { class: "disc-sec" },
    el("div", { class: "sec-head" }, el("h2", {}, k), el("span", { class: "label" }, String(groups.get(k).length))),
    el("div", { class: "album-grid" }, ...groups.get(k).map((al) => albumCard(al, false)))));
  root.replaceChildren(el("div", { class: "page" }, el("a", { class: "back", href: "#/library" }, "← Library"), hero, bio, ...secs));
}

// ---------------------------------------------------------------- album page

export async function albumPage(root, path, nowId) {
  root.replaceChildren(el("div", { class: "page" }, el("p", { class: "muted" }, "Loading…")));
  try { await load(); } catch (e) { root.replaceChildren(el("div", { class: "page" }, el("p", { class: "error" }, e.message))); return; }
  const k = doc.albums.findIndex((a) => a.p.toLowerCase() === path.toLowerCase());
  if (k < 0) { root.replaceChildren(el("div", { class: "page" }, el("p", { class: "error" }, "That album isn't in the library."))); return; }
  const al = doc.albums[k], artist = doc.artists[al.a];
  const songs = doc.songs.filter((s) => s[2] === k);
  const discs = new Set(songs.map((s) => s[3] || 1)).size > 1;
  const secs = songs.reduce((n, s) => n + (s[5] || 0), 0);
  const [inPl, liked] = await Promise.all([
    api("GET", `/api/playlists/contains?tracks=${songs.map((s) => encodeURIComponent(s[0])).join(",")}`).catch(() => ({})),
    api("GET", "/api/account/insight").then((r) => new Set(r.liked.map((l) => l.track.track_id))).catch(() => new Set()),
  ]);
  const head = el("section", { class: "panel album-head" }, el("span", { class: "cv" }, img(cover(al.c, 640))),
    el("div", { class: "who" }, el("span", { class: "label" }, `${typeLabel(al.t).replace(/s$/, "").replace("Singles & EP", "Single")} · ${al.y}`),
      el("h1", { class: "display" }, al.n), el("p", { class: "by" }, el("a", { href: artistHref(artist.n) }, artist.n)),
      el("span", { class: "facts" }, el("span", {}, plural(songs.length, "song", "songs")), secs ? el("span", {}, `${Math.round(secs / 60)} min`) : null),
      el("span", { class: "act-row" }, ...playButtons({ album: al.p }), el("button", { type: "button", class: "btn lg",
        onclick: (ev) => openAdd(ev.currentTarget, { album: al.p }, al.n, songs.length, "album") }, svgUse("i-plus", 16), "Add to playlist"),
      moreButton({ album: al.p }, al.n, [{ icon: "i-radio", label: `Start a station from ${artist.n}`,
        run: () => go(`#/new-station/${encodeURIComponent(artist.n)}`) }]))));
  let lastDisc = null;
  const rows = [];
  for (const s of songs) {
    if (discs && s[3] !== lastDisc) { lastDisc = s[3]; rows.push(el("li", { class: "disc label" }, `Disc ${s[3] || 1}`)); }
    const isIn = !!inPl[s[0]];
    rows.push(el("li", { class: "song" + (nowId === s[0] ? " cur" : ""), "data-track": s[0], title: "Play the album from here",
      onclick: (ev) => { if (!ev.target.closest("button")) playQueue({ album: al.p }, { start: s[0] }); } },
      el("span", { class: "n" }, String(s[4] || "")),
      el("span", { class: "t" }, s[1], s[6] ? el("span", { class: "badge", style: "margin-left:8px", title: "Stations skip intros; playlists play them" }, "intro") : null),
      el("span", { class: "like" }, liked.has(s[0]) ? svgUse("i-up", 14) : null),
      el("span", { class: "d" }, fmtLen(s[5])),
      el("button", { type: "button", class: "add" + (isIn ? " in" : ""), title: isIn ? "Already in a playlist; add to another" : "Add to playlist",
        "aria-label": `Add ${s[1]} to a playlist`, onclick: (ev) => openAdd(ev.currentTarget, { tracks: [s[0]] }, s[1], 1, "song") },
      svgUse(isIn ? "i-check" : "i-plus", 16)),
      el("button", { type: "button", class: "add", title: "Play next, add to queue", "aria-label": `More for ${s[1]}`, "aria-haspopup": "menu",
        onclick: (ev) => openMenu(ev.currentTarget, { tracks: [s[0]] }, s[1]) }, svgUse("i-more", 16))));
  }
  root.replaceChildren(el("div", { class: "page" }, el("a", { class: "back", href: "#/library" }, "← Library"), head, el("section", { class: "pl-panel" }, el("ol", { class: "trk" }, ...rows))));
}

// ---------------------------------------------------------------- add to playlist

function mosaicOf(trackIds) {
  const ids = trackIds.slice(0, trackIds.length >= 4 ? 4 : 1);
  return el("span", { class: "mosaic" + (ids.length < 4 ? " one" : "") }, ...ids.map((id) => img(cover(id, 160))));
}

function closePop() { document.querySelectorAll(".pop").forEach((p) => p.remove()); }
// the click that opens the popover is still on its way up to the document: don't let it close what it opened
let opening = false;
document.addEventListener("click", (ev) => { if (!opening && !ev.target.closest(".pop")) closePop(); });
document.addEventListener("keydown", (ev) => { if (ev.key === "Escape") closePop(); });

// The name a new playlist gets unless changed: the artist, or "Artist - Album" (a song gets none).
function suggestedName(req, what, kind) {
  if (kind === "artist") return what;
  if (kind === "album" && doc) {
    const al = doc.albums.find((a) => a.p.toLowerCase() === String(req.album).toLowerCase());
    if (al) return `${doc.artists[al.a].n} - ${al.n}`;
  }
  return "";
}

// openAdd shows the popover: the person's playlists, a new one (named after the artist or album already, unless a
// playlist has that name), and for a whole artist the "keep it up to date" switch. req is what
// POST /api/playlists/{id}/items takes ({tracks}, {album} or {artist}). What plays keeps playing (Play is for that,
// §10.7); play: true switches to the playlist and plays what was added.
export async function openAdd(anchor, req, what, n, kind, { play = false } = {}) {
  closePop();
  opening = true;
  setTimeout(() => { opening = false; });
  const pop = el("div", { class: "pop", role: "dialog", "aria-label": "Add to playlist" });
  const title = kind === "artist" ? `Add every ${what} song` : kind === "album" ? "Add the album" : "Add the song";
  pop.append(el("h3", {}, title), el("p", { class: "what" }, n > 1 ? `${what} · ${plural(n, "song", "songs")}` : what));
  const list = el("ul", {}, el("li", { class: "note" }, "Loading your playlists…"));
  pop.append(list);
  let live = null;
  if (kind === "artist") {
    live = el("input", { type: "checkbox", class: "sw", "aria-label": "Keep it up to date" });
    pop.append(el("label", { class: "live-opt" }, live, el("span", {}, el("strong", {}, "Keep it up to date"),
      `New ${what} albums join this playlist when they arrive. Off: today's songs only.`)),
    el("span", { class: "note" }, "One copy of each recording; intros and demos left out; a single's song only when no album has it."));
  }
  const name = el("input", { placeholder: "New playlist…", maxlength: "80", "aria-label": "New playlist name" });
  const err = el("p", { class: "error" });
  const add = async (pid, pname) => {
    const body = { ...req };
    if (live && live.checked) body.live = true;
    try {
      const r = await api("POST", `/api/playlists/${pid}/items`, body);
      closePop();
      toast(r.added ? `Added ${plural(r.added, "song", "songs")} to ${pname}${r.skipped ? ` · ${r.skipped} already there` : ""}`
        : `Already in ${pname}`, r.items.length ? async () => {
        await api("POST", `/api/playlists/${pid}/items/remove`, { items: r.items });
        if (onAdded) onAdded(pid);
      } : null);
      if (play && onPlay) onPlay(pid, r.items);
      else if (onAdded) onAdded(pid);
    } catch (e) { err.textContent = e.message; }
  };
  const create = async () => {
    const v = name.value.trim();
    if (!v) { name.focus(); return; }
    try {
      const p = await api("POST", "/api/playlists", { name: v });
      await add(p.id, p.name);
    } catch (e) { err.textContent = e.message; }
  };
  name.addEventListener("keydown", (ev) => { if (ev.key === "Enter") { ev.preventDefault(); create(); } });
  pop.append(el("div", { class: "newpl" }, name, el("button", { type: "button", class: "btn sm primary", onclick: create }, "Create")), err);
  document.body.append(pop);
  const place = () => {
    const r = anchor.getBoundingClientRect(), w = pop.offsetWidth, h = pop.offsetHeight;
    pop.style.left = Math.max(16, Math.min(innerWidth - w - 16, r.left)) + "px";
    pop.style.top = (r.bottom + h + 8 < innerHeight ? r.bottom + 8 : Math.max(16, r.top - h - 8)) + "px";
  };
  place();
  try {
    const pls = await api("GET", "/api/playlists");
    list.replaceChildren(...pls.map((p) => el("li", {}, el("button", { type: "button", onclick: () => add(p.id, p.name) },
      mosaicOf(p.covers), el("span", {}, el("b", {}, p.name), el("small", {}, plural(p.songs, "song", "songs")))))));
    if (!pls.length) list.replaceChildren(el("li", { class: "note" }, "No playlists yet: name your first one below."));
    const suggest = suggestedName(req, what, kind);
    if (suggest && !pls.some((p) => p.name.trim().toLowerCase() === suggest.trim().toLowerCase())) name.value = suggest;
    place();
    (pls.length && !name.value ? list.querySelector("button") : name).focus();
  } catch (e) { err.textContent = e.message; }
}

let toastTimer = null;
export function toast(text, undo) {
  document.querySelectorAll(".toast").forEach((t) => t.remove());
  const t = el("div", { class: "toast", role: "status" }, el("span", {}, text),
    undo ? el("button", { type: "button", onclick: async () => { t.remove(); try { await undo(); toast("Undone"); } catch (e) { toast(e.message); } } }, "Undo") : null);
  document.body.append(t);
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => t.remove(), 5000);
}
