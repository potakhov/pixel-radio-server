// The music catalog (#/catalog): the whole collection by album, searchable down to track titles, with
// filters, the artist and genre clouds (both folded by default). Albums and artists open the library's own
// pages (#/album/<folder>, #/artist/<name>); a genre filters the list. The data comes from /api/catalog (internal/catalog, built from
// the library). Filter state lives in the hash after "?", so a filtered view can be bookmarked: #/catalog?artist=Insomnium&sort=year-desc.

let ctx; // { api, el, svgUse }
export function init(c) { ctx = c; }

const PAGE = 300;
let data = null, albums = null, etag = null;

// Search folds case and diacritics: "motorhead" finds Motörhead and "εσοπτρον" finds Έσοπτρον.
// Cyrillic and Greek otherwise match as typed (no transliteration).
const fold = (s) => (s || "").normalize("NFD").replace(/[̀-ͯ]/g, "").toLowerCase();

function prepare(d) {
  data = d;
  albums = d.albums.map((a, i) => {
    const artist = d.artists[a.a];
    const titles = a.tr || [];
    return { ...a, i, artist, genres: (a.g || []).map((g) => d.genres[g].n),
      head: fold(`${artist.n} ${a.n} ${a.y || ""}`), titlesFolded: titles.map(fold) };
  });
}

async function load() {
  // the browser revalidates with the ETag; a 304 keeps what is already prepared
  const res = await fetch("/api/catalog", { credentials: "same-origin", headers: etag ? { "If-None-Match": etag } : {} });
  if (res.status === 304 && data) return;
  if (!res.ok) {
    let msg = res.statusText;
    try { msg = (await res.json()).error || msg; } catch {}
    throw new Error(msg);
  }
  etag = res.headers.get("ETag");
  prepare(await res.json());
}

function readState() {
  const q = location.hash.includes("?") ? location.hash.slice(location.hash.indexOf("?") + 1) : "";
  const p = new URLSearchParams(q);
  return { q: p.get("q") || "", artist: p.get("artist") || "", genre: p.get("genre") || "", y1: p.get("from") || "",
    y2: p.get("to") || "", sort: p.get("sort") || "artist", kinds: new Set((p.get("kind") || "").split(",").filter(Boolean)),
    reissues: p.get("reissues") !== "0", all: false };
}

function writeState(st) {
  const p = new URLSearchParams();
  if (st.q) p.set("q", st.q);
  if (st.artist) p.set("artist", st.artist);
  if (st.genre) p.set("genre", st.genre);
  if (st.y1) p.set("from", st.y1);
  if (st.y2) p.set("to", st.y2);
  if (st.sort !== "artist") p.set("sort", st.sort);
  if (st.kinds.size) p.set("kind", [...st.kinds].join(","));
  if (!st.reissues) p.set("reissues", "0");
  const h = p.toString();
  // replaceState: no hashchange, so the router doesn't rebuild the page on every keystroke
  history.replaceState(null, "", "#/catalog" + (h ? "?" + h : ""));
}

export async function catalogPage(root) {
  const { el } = ctx;
  root.replaceChildren(el("p", { class: "muted" }, "Loading the catalog…"));
  try {
    await load();
  } catch (e) {
    root.replaceChildren(el("p", { class: "error" }, e.message));
    return;
  }
  const D = data;
  const st = readState();
  const artistLink = (name, cls) => el("a", { href: `#/artist/${encodeURIComponent(name)}`, class: cls, title: "Open the artist" }, name);
  const albumLink = (a, cls) => el("a", { href: `#/album/${encodeURIComponent(a.p)}`, class: cls, title: "Open the album" }, a.n);
  const genreLink = (name) => el("a", { href: "#", title: `Show only ${name}`, onclick: (e) => {
    e.preventDefault(); st.genre = name; st.all = false; sync(); render(); status.scrollIntoView({ behavior: "smooth" });
  } }, name);

  // ---- controls
  const field = (label, control, cls = "") => el("label", { class: `cat-field ${cls}`.trim() }, el("span", { class: "label" }, label), control);
  const q = el("input", { type: "search", placeholder: "e.g. Septicflesh, Έσοπτρον, Wingless Soul", autocomplete: "off", "aria-label": "Search" });
  const artistSel = el("select", { "aria-label": "Artist" }, el("option", { value: "" }, "All artists"),
    ...[...D.artists].sort((x, y) => x.n.localeCompare(y.n)).map((a) => el("option", { value: a.n }, `${a.n} (${a.c})`)));
  const genreSel = el("select", { "aria-label": "Genre" }, el("option", { value: "" }, "All genres"),
    ...[...D.genres].sort((x, y) => x.n.localeCompare(y.n)).map((g) => el("option", { value: g.n }, g.n)));
  const sortSel = el("select", { "aria-label": "Sort" }, ...[["artist", "Artist, then year"], ["added", "Recently added"],
    ["year-desc", "Newest releases"], ["year-asc", "Oldest releases"], ["tracks", "Most tracks"]].map(([v, t]) => el("option", { value: v }, t)));
  const y1 = el("input", { type: "number", placeholder: "from", min: "1900", max: "2100", "aria-label": "From year" });
  const y2 = el("input", { type: "number", placeholder: "to", min: "1900", max: "2100", "aria-label": "To year" });
  const kinds = [...new Set(albums.map((a) => a.k))].sort();
  const kindBtns = kinds.map((k) => el("button", { type: "button", class: "toggle", "data-kind": k, "aria-pressed": "false",
    onclick: () => { st.kinds.has(k) ? st.kinds.delete(k) : st.kinds.add(k); st.all = false; sync(); render(); } }, k));
  const reissueBtn = el("button", { type: "button", class: "toggle", "aria-pressed": "true", title: "Include reissues and remasters",
    onclick: () => { st.reissues = !st.reissues; sync(); render(); } }, "Reissues");
  const reset = el("button", { type: "button", class: "btn sm quiet", onclick: () => {
    Object.assign(st, { q: "", artist: "", genre: "", y1: "", y2: "", sort: "artist", kinds: new Set(), reissues: true, all: false });
    sync(); render();
  } }, "Reset filters");

  const sync = () => {
    q.value = st.q; artistSel.value = st.artist; genreSel.value = st.genre; sortSel.value = st.sort; y1.value = st.y1; y2.value = st.y2;
    for (const b of kindBtns) b.setAttribute("aria-pressed", String(st.kinds.has(b.dataset.kind)));
    reissueBtn.setAttribute("aria-pressed", String(st.reissues));
  };

  // ---- clouds (folded: the artist cloud alone is several screens on a phone)
  const cloud = (items, weight, link) => {
    const ws = items.map(weight), lo = Math.min(...ws), hi = Math.max(...ws);
    const size = (w) => 12 + (hi === lo ? 0.5 : Math.log(w - lo + 1) / Math.log(hi - lo + 1)) * 16;
    const box = el("div", { class: "cat-cloud" });
    for (const it of [...items].sort((x, y) => x.n.localeCompare(y.n))) {
      const a = link(it.n);
      a.style.fontSize = size(weight(it)).toFixed(1) + "px";
      a.append(el("span", { class: "n" }, String(weight(it))));
      box.append(a, " ");
    }
    return box;
  };
  const fold_ = (title, meta, body) => {
    const chev = ctx.svgUse("i-chev", 16);
    chev.classList.add("chev");
    chev.style.color = "var(--muted)";
    return el("details", { class: "fold" }, el("summary", {}, chev, el("span", { class: "fold-title", style: "font-size:18px" }, title),
      el("span", { class: "fold-meta" }, meta)), el("div", { class: "fold-body", style: "padding-left:20px" }, body));
  };
  const genres = D.genres.filter((g) => g.c > 0);

  // ---- results
  const status = el("div", { class: "cat-status" });
  const tbody = el("tbody", {});
  const more = el("button", { type: "button", class: "btn lg", hidden: true, onclick: () => { st.all = true; render(); } });

  const filtered = () => {
    const terms = fold(st.q).split(/\s+/).filter(Boolean);
    const a1 = parseInt(st.y1, 10), a2 = parseInt(st.y2, 10);
    const out = [];
    for (const a of albums) {
      if (st.artist && a.artist.n !== st.artist) continue;
      if (st.genre && !a.genres.includes(st.genre)) continue;
      if (st.kinds.size && !st.kinds.has(a.k)) continue;
      if (!st.reissues && a.r) continue;
      if (!isNaN(a1) && !(a.y >= a1)) continue;
      if (!isNaN(a2) && !(a.y <= a2)) continue;
      let hits = null;
      if (terms.length && !terms.every((t) => a.head.includes(t))) {
        // every term must match the artist/album/year line or one track title
        hits = [];
        a.titlesFolded.forEach((tf, j) => { if (terms.every((t) => a.head.includes(t) || tf.includes(t))) hits.push(j); });
        if (!hits.length) continue;
      }
      out.push({ a, hits });
    }
    const by = {
      artist: (x, y) => x.a.artist.n.localeCompare(y.a.artist.n) || (x.a.y || 0) - (y.a.y || 0) || x.a.n.localeCompare(y.a.n),
      added: (x, y) => (y.a.m || "").localeCompare(x.a.m || "") || x.a.artist.n.localeCompare(y.a.artist.n),
      "year-desc": (x, y) => (y.a.y || 0) - (x.a.y || 0) || x.a.artist.n.localeCompare(y.a.artist.n),
      "year-asc": (x, y) => (x.a.y || 9999) - (y.a.y || 9999) || x.a.artist.n.localeCompare(y.a.artist.n),
      tracks: (x, y) => y.a.t - x.a.t,
    };
    return out.sort(by[st.sort] || by.artist);
  };

  const highlight = (text, terms) => {
    const f = fold(text);
    const span = el("span", {});
    const marks = [];
    for (const t of terms) { const k = f.indexOf(t); if (k >= 0) marks.push([k, k + t.length]); }
    marks.sort((p, r) => p[0] - r[0]);
    let i = 0;
    for (const [s, e] of marks) {
      if (s < i) continue;
      span.append(text.slice(i, s), el("mark", {}, text.slice(s, e)));
      i = e;
    }
    span.append(text.slice(i));
    return span;
  };

  const render = () => {
    writeState(st);
    const list = filtered();
    const terms = fold(st.q).split(/\s+/).filter(Boolean);
    const shown = st.all ? list : list.slice(0, PAGE);
    tbody.replaceChildren(...shown.map(({ a, hits }) => {
      const sub = [a.k !== "Album" ? a.k : null, a.d > 1 ? `${a.d} discs` : null, a.r ? "reissue" : null].filter(Boolean).join(" · ");
      const albumCell = el("td", { class: "name" }, albumLink(a, "cat-album"), sub ? el("small", {}, sub) : null);
      if (hits && hits.length) {
        const box = el("div", { class: "cat-hits" }, "♪ ");
        hits.slice(0, 4).forEach((j, n) => { if (n) box.append(" · "); box.append(highlight(a.tr[j], terms)); });
        if (hits.length > 4) box.append(` · +${hits.length - 4} more`);
        albumCell.append(box);
      }
      const artistCell = el("td", { class: "cat-artist" }, artistLink(a.artist.n),
        el("button", { type: "button", class: "cat-only", title: `Show only ${a.artist.n}`, "aria-label": `Show only ${a.artist.n}`,
          onclick: () => { st.artist = a.artist.n; st.all = false; sync(); render(); } }, "⏷"));
      const genreCell = el("td", { class: "cat-genres" }, el("div", { class: "tags" }, ...a.genres.map((g) =>
        el("button", { type: "button", class: "tag", title: `Show only ${g}`, onclick: () => { st.genre = g; st.all = false; sync(); render(); } }, g))));
      const size = a.mb >= 1024 ? (a.mb / 1024).toFixed(1) + " GB" : a.mb + " MB";
      return el("tr", {}, el("td", { class: "num cat-year" }, a.y ? String(a.y) : "—"), albumCell, artistCell, genreCell,
        el("td", { class: "num" }, `${a.t} tr · ${size}`));
    }));
    more.hidden = st.all || list.length <= PAGE;
    more.textContent = `Show all ${list.length}`;
    status.replaceChildren(el("span", {}, `${list.length} of ${albums.length} albums`));
    const chip = (label, clear) => status.append(el("button", { type: "button", class: "tag", title: "Clear",
      onclick: () => { clear(); sync(); render(); } }, el("span", { class: "tag-name" }, label), el("span", { class: "tag-fig" }, "×")));
    if (st.artist) chip(`artist: ${st.artist}`, () => (st.artist = ""));
    if (st.genre) chip(`genre: ${st.genre}`, () => (st.genre = ""));
    if (st.q) chip(`“${st.q}”`, () => (st.q = ""));
    if (st.y1 || st.y2) chip(`${st.y1 || "…"}–${st.y2 || "…"}`, () => { st.y1 = ""; st.y2 = ""; });
  };

  let timer;
  q.addEventListener("input", () => { clearTimeout(timer); timer = setTimeout(() => { st.q = q.value.trim(); st.all = false; render(); }, 120); });
  for (const [ctl, key] of [[artistSel, "artist"], [genreSel, "genre"], [sortSel, "sort"], [y1, "y1"], [y2, "y2"]]) {
    ctl.addEventListener("change", () => { st[key] = ctl.value; st.all = false; render(); });
  }

  const T = D.totals;
  root.replaceChildren(el("div", { class: "page catalog" },
    el("header", { class: "panel page-head" },
      el("div", { style: "min-width:0" }, el("div", { class: "label", style: "font-size:12px" }, "THE WHOLE COLLECTION"),
        el("h1", { class: "display" }, "Catalog"),
        el("p", {}, `${T.artists} artists · ${T.albums.toLocaleString()} albums · ${T.tracks.toLocaleString()} tracks · ${T.gb} GB`)),
      el("div", { class: "acts" }, el("a", { class: "btn lg", href: "#/" }, "← Player"))),
    el("section", { class: "card cat-controls" },
      el("div", { class: "cat-grid" },
        field("Search artists, albums and tracks", q, "cat-search"), field("Artist", artistSel), field("Genre", genreSel),
        field("Sort", sortSel), field("Years", el("div", { class: "cat-years" }, y1, y2))),
      el("div", { class: "cat-kinds" }, ...kindBtns, reissueBtn, reset)),
    fold_("Artists", `${D.artists.length}`, cloud(D.artists, (a) => a.c, artistLink)),
    fold_("Genres", `${genres.length}`, cloud(genres, (g) => g.c, genreLink)),
    status,
    el("div", { class: "table-wrap" }, el("table", { class: "cat-table" },
      el("thead", {}, el("tr", {}, el("th", { class: "num" }, "Year"), el("th", {}, "Album"), el("th", {}, "Artist"),
        el("th", { class: "cat-genres" }, "Genres"), el("th", { class: "num" }, "Tracks"))),
      tbody)),
    more,
    el("p", { class: "cat-foot" }, `Built ${D.generated} from the intake catalog. Albums the radio hasn't analyzed yet ` +
      "open once it has (within a few hours of an intake).")));
  sync();
  render();
}
