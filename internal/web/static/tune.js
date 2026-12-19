// Tuning pages: a station's scoring state, and the account layer shared by all stations.
// Everything shown here is derived from the event log and overrides; edits append events or
// set overrides, and the recommender recomputes from them.

let ctx; // { api, el, fmt, svgUse, pad2, me(), stations(), presets(), artists(), changed(id|null), send(id, events), logout() }
export function init(c) { ctx = c; }

const when = (ts) => {
  const d = (Date.now() - new Date(ts).getTime()) / 1000;
  if (d < 90) return "just now";
  if (d < 3600) return `${Math.round(d / 60)} min ago`;
  if (d < 86400) return `${Math.round(d / 3600)} h ago`;
  return `${Math.round(d / 86400)} d ago`;
};
const trackName = (t) => `${t.artist} — ${t.title}`;
const trackSub = (t) => [t.album, t.year].filter(Boolean).join(" · ");
const signed = (v) => (v > 0 ? "+" : v < 0 ? "−" : "") + Math.abs(v).toFixed(2);
const plural = (n, one, many) => `${n} ${n === 1 ? one : many}`;

function btn(label, onclick, cls = "") {
  return ctx.el("button", { type: "button", class: `btn sm ${cls}`.trim(), onclick }, label);
}

function table(head, rows) {
  const { el } = ctx;
  return el("table", {},
    el("thead", {}, el("tr", {}, ...head.map(([label, cls]) => el("th", cls ? { class: cls } : {}, label)))),
    el("tbody", {}, ...rows));
}

function chev() {
  const s = ctx.svgUse("i-chev", 16);
  s.classList.add("chev");
  s.style.color = "var(--muted)";
  return s;
}

function fold(title, meta, body, open = false, titleSize = 19) {
  const { el } = ctx;
  const d = el("details", { class: "fold" },
    el("summary", {}, chev(),
      el("span", { class: "fold-title", style: `font-size:${titleSize}px` }, title),
      meta ? el("span", { class: "fold-meta" }, meta) : null),
    body);
  if (open) d.open = true;
  return d;
}

function head(eyebrow, title, sub, actions) {
  const { el } = ctx;
  return el("header", { class: "panel page-head" },
    el("div", { style: "min-width:0" }, el("div", { class: "label", style: "font-size:12px" }, eyebrow),
      el("h1", { class: "display" }, title), sub ? el("p", {}, sub) : null),
    el("div", { class: "acts" }, ...actions));
}

function sw(checked, label, onchange, danger = false) {
  const input = ctx.el("input", { type: "checkbox", role: "switch", class: `sw${danger ? " danger" : ""}`, "aria-label": label });
  input.checked = checked;
  input.addEventListener("change", () => onchange(input.checked, input));
  return input;
}

function artistDatalist() {
  const { el } = ctx;
  let dl = document.getElementById("artist-list");
  if (!dl) {
    dl = el("datalist", { id: "artist-list" });
    document.body.append(dl);
  }
  dl.replaceChildren(...ctx.artists().map((a) => el("option", { value: a.name })));
  return "artist-list";
}

const playerLink = (id) => ctx.el("a", { class: "btn lg", href: id ? `#/station/${id}` : "#/" }, "← Player");

// ---------------------------------------------------------------- station page

export async function stationPage(root, id, selected = 0) {
  const { el, api } = ctx;
  root.replaceChildren(el("p", { class: "muted" }, "Loading…"));
  let data;
  try {
    data = await api("GET", `/api/stations/${id}/insight`);
  } catch (e) {
    root.replaceChildren(el("p", { class: "error" }, e.message));
    return;
  }
  const { station, insight } = data;
  const send = async (events) => { await ctx.send(id, events); ctx.changed(id); };
  const reload = () => stationPage(root, id, selected);
  const num = ctx.pad2(Math.max(1, ctx.presets().findIndex((s) => s.id === id) + 1));
  let filter = "", showAll = false;

  // ---- artists
  const scores = insight.artists.map((a) => a.score);
  const lo = Math.min(...scores), hi = Math.max(...scores);
  const wrap = el("div", { class: "table-wrap" });
  const renderArtists = () => {
    const interesting = (a) => a.seed || a.adjust || a.account_adjust || a.banned || a.account_banned || a.ups || a.downs;
    const list = insight.artists.filter((a, i) =>
      (filter ? a.name.toLowerCase().includes(filter) : showAll || i < 40 || interesting(a)));
    const rows = list.map((a) => {
      const out = el("output", {}, signed(a.adjust));
      const slider = el("input", { type: "range", min: "-1", max: "1", step: "0.25", value: String(a.adjust), "aria-label": `Adjust ${a.name}` });
      slider.addEventListener("input", () => { out.textContent = signed(Number(slider.value)); });
      slider.addEventListener("change", async () => {
        a.adjust = Number(slider.value);
        await send([{ type: "artist_adjust", artist: a.name, value: a.adjust }]);
      });
      const tr = el("tr", { class: a.banned || a.account_banned ? "banned" : "" });
      const ban = sw(a.banned, `Ban ${a.name} on this station`, async (on) => {
        a.banned = on;
        tr.classList.toggle("banned", a.banned || a.account_banned);
        await send([{ type: on ? "ban_artist" : "unban_artist", artist: a.name }]);
      }, true);
      const name = el("td", { class: "name" }, el("strong", {}, a.name));
      if (a.seed) name.append(el("span", { class: "badge accent" }, "SEED"));
      if (a.account_banned) name.append(el("span", { class: "badge bad" }, "BANNED EVERYWHERE"));
      if (a.account_adjust) name.append(el("span", { class: "badge warn" }, `ACCOUNT ${signed(a.account_adjust)}`));
      name.append(el("small", {}, a.styles.join(", ")));
      const pct = hi > lo ? (a.score - lo) / (hi - lo) : 1;
      tr.append(name,
        el("td", {}, el("span", { class: "score-cell" }, el("span", { class: "mono" }, a.score.toFixed(3)),
          el("span", { class: "meter sm", "aria-hidden": "true" }, Object.assign(el("i"), { style: `width:${Math.max(2, pct * 100)}%` })))),
        el("td", { class: "num" }, a.similarity.toFixed(2)),
        el("td", { class: "num", title: a.link_via ? `via ${a.link_via}` : "no listener link" }, a.link ? a.link.toFixed(2) : "–"),
        el("td", { class: "num" }, String(a.playable)),
        el("td", { class: "num" }, String(a.plays)),
        el("td", { class: "num", title: `${a.early_skips} in the first 30 s` }, a.skips ? `${a.skips} (${a.early_skips})` : "0"),
        el("td", { class: "num", title: a.lean ? `votes lean this artist ${signed(a.lean)}` : "" },
          el("span", { class: "c-good" }, String(a.ups)), " / ", el("span", { class: "c-bad" }, String(a.downs))),
        el("td", {}, el("div", { class: "adj" }, slider, out)),
        el("td", { class: "center" }, ban));
      return tr;
    });
    wrap.replaceChildren(table(
      [["Artist"], ["Score"], ["Sim", "num"], ["Link", "num"], ["Tracks", "num"], ["Plays", "num"], ["Skips (early)", "num"], ["+ / −", "num"],
        ["Less ↔ more"], ["Ban", "center"]], rows));
  };
  const search = el("input", { placeholder: "Filter artists…", "aria-label": "Filter artists" });
  search.addEventListener("input", () => { filter = search.value.trim().toLowerCase(); renderArtists(); });
  const all = sw(false, "Show all artists", (on) => { showAll = on; renderArtists(); });
  const scoresToggle = sw(false, "Detailed scores", (on) => wrap.classList.toggle("detailed", on));
  renderArtists();

  // ---- recent picks
  const skippedN = insight.recent.filter((p) => p.outcome === "skipped").length;
  const outcomeCls = { playing: "c-accent", played: "c-good", skipped: "c-bad", stopped: "c-muted", replaced: "c-muted", queued: "c-muted" };
  const recentRows = insight.recent.map((p) => {
    const w = p.why;
    const why = [`seed ${w.seed.toFixed(2)}`, `artist ${w.artist.toFixed(2)}`, `style ${w.style.toFixed(2)}`]
      .concat(w.song ? [`this song ${signed(w.song)}`] : [], w.lean ? [`artist votes ${signed(w.lean)}`] : [],
        w.up ? [`liked-like ${w.up.toFixed(2)}`] : [], w.down ? [`disliked-like ${w.down.toFixed(2)}`] : [],
        w.user ? [`account ${w.user.toFixed(2)}`] : [], w.adjust ? [`adjust ${signed(w.adjust)}`] : [],
        w.link ? [`link ${w.link.toFixed(2)} via ${w.via}${w.through ? " → " + w.through : ""}`] : []).join(" · ");
    // a phone played it from its own cache while offline: the recommender didn't choose it
    const offline = !!p.offline;
    const outcome = p.outcome === "skipped" ? `Skipped at ${ctx.fmt(p.pos)}` : p.outcome[0].toUpperCase() + p.outcome.slice(1);
    return el("tr", {},
      el("td", { class: "time" }, new Date(p.at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })),
      el("td", { class: "mono-sub", style: "min-width:280px" }, trackName(p.track), el("small", {}, offline ? "played offline, from the phone's cache" : why)),
      el("td", { class: "pool" }, offline ? "offline" : w.bucket),
      el("td", { class: "num" }, offline ? "–" : w.total.toFixed(3)),
      el("td", { class: outcomeCls[p.outcome] || "", style: "white-space:nowrap" }, outcome),
      el("td", { class: "acts-cell" }, el("div", { class: "acts", style: "flex-wrap:nowrap" },
        btn("Like", () => send([{ type: "up", track_id: p.track.track_id }]).then(reload)),
        btn("Dislike", () => send([{ type: "down", track_id: p.track.track_id }]).then(reload)),
        btn("Ban song", () => send([{ type: "ban_song", track_id: p.track.track_id }]).then(reload), "danger"))));
  });

  // ---- votes
  const nLike = insight.votes.filter((v) => v.vote >= 1).length;
  const nDis = insight.votes.filter((v) => v.vote <= -1).length;
  const nSkip = insight.votes.length - nLike - nDis;
  const voteRows = insight.votes.map((v) => {
    const [label, cls] = v.vote >= 2 ? ["like ×2", "c-good"] : v.vote === 1 ? ["like", "c-good"] : v.vote <= -1 ? ["dislike", "c-bad"] : ["early skip", "c-muted"];
    const acts = el("div", { class: "acts", style: "justify-content:flex-end" });
    if (v.vote !== 1) acts.append(btn("Make like", () => send([{ type: "up", track_id: v.track.track_id }]).then(reload)));
    if (v.vote < 2) acts.append(btn("Make like ×2", () => send([{ type: "love", track_id: v.track.track_id }]).then(reload)));
    if (v.vote > -1) acts.append(btn("Make dislike", () => send([{ type: "down", track_id: v.track.track_id }]).then(reload)));
    acts.append(btn("Clear", () => send([{ type: "unvote", track_id: v.track.track_id }]).then(reload), "quiet"));
    return el("tr", {},
      el("td", { class: "name" }, trackName(v.track), el("small", {}, trackSub(v.track))),
      el("td", {}, el("span", { class: `vote-tag ${cls}` }, label)),
      el("td", { class: "c-muted", style: "font-size:13px;white-space:nowrap" }, when(v.at)),
      el("td", { class: "acts-cell" }, acts));
  });

  // ---- banned songs
  const songRows = insight.banned_songs.map((t) => el("div", { class: "list-row" },
    el("div", { class: "grow" }, trackName(t), el("small", {}, trackSub(t))),
    btn("Unban", () => send([{ type: "unban_song", track_id: t.track_id }]).then(reload)),
    btn("Ban everywhere", async () => {
      await api("PUT", "/api/account/overrides", { kind: "ban_song", target: t.track_id });
      ctx.changed(null);
      reload();
    }, "danger")));

  const tableBox = (rows, headCols) => el("div", { class: "table-wrap" }, headCols ? table(headCols, rows) : el("table", {}, el("tbody", {}, ...rows)));

  const page = el("div", { class: "page" },
    head(`TUNING · CH ${num}`, station.name, "Seeds: " + station.seeds.join(" · "),
      [ctx.currentStation() === id ? btn("Station mix", ctx.mix, "lg") :
        el("a", { class: "btn", href: `#/station/${id}` }, "Open station"),
      btn("Edit station", () => ctx.editStation(station)), btn("Refresh", reload, "quiet")]),
    fold("How the score works", null, el("p", { class: "fold-body muted", style: "max-width:72ch;padding-top:0" },
      "Score is how strongly the station leans toward an artist right now: similarity to your seeds, style match, your likes, dislikes " +
      "and early skips, the account profile, and adjustments. A vote counts most on the song itself, a little on its artist, and " +
      "on songs that sound very close to it: a dislike doesn't turn the station off the whole artist. About a third of picks come " +
      "from the seeds; the rest go to the top-scoring other artists, with recently played ones held back. Use the slider to ask " +
      "for more or less of an artist on this station, or ban it."), false, 18),
    el("section", { class: "artist-tuning stack" },
      el("div", { class: "sec-toolbar" }, search,
        el("label", { class: "switch-label" }, all, "Show all artists"),
        el("label", { class: "switch-label" }, scoresToggle, "Detailed scores")),
      wrap),
    fold("Recent picks", `last ${insight.recent.length} · ${skippedN} skipped`,
      recentRows.length ? tableBox(recentRows, [["Time"], ["Track and why"], ["Pool"], ["Score", "num"], ["Outcome"], [""]])
        : el("p", { class: "fold-body empty-note" }, "Nothing played yet."), true),
    fold("Votes", insight.votes.length ? `${insight.votes.length} · ${plural(nLike, "like", "likes")} · ${plural(nDis, "dislike", "dislikes")} · ${plural(nSkip, "early skip", "early skips")}` : "none",
      voteRows.length ? tableBox(voteRows) : el("p", { class: "fold-body empty-note" }, "No votes yet. Likes and dislikes in the player land here.")),
    replayFold(id),
    fold("Banned songs", String(insight.banned_songs.length),
      el("div", { style: "padding:0 20px 12px" }, ...(songRows.length ? songRows : [el("p", { class: "empty-note" }, "None.")]))));
  const [header, explanation, artists, ...folds] = page.children;
  const tabs = el("div", { class: "tabs", role: "group", "aria-label": "Station tuning" });
  const groups = [[explanation, artists], ...folds.map(fold => [fold])];
  function select(index) {
    selected = index;
    groups.forEach((group, i) => {
      tabs.children[i].setAttribute("aria-pressed", String(i === index));
      for (const panel of group) panel.hidden = i !== index;
      if (i === index && i > 0) group[0].open = true;
    });
  }
  ["Artists", "Recent picks", "Votes", "Replay", "Banned songs"].forEach((label, i) => {
    tabs.append(el("button", { type: "button", onclick: () => select(i) }, label));
  });
  header.after(tabs);
  select(selected);
  root.replaceChildren(page);
}

// ---------------------------------------------------------------- replay

// The weights the form shows first; "All weights" adds the rest. Names are the server's (radio.Params).
const REPLAY_MAIN = [
  ["Votes", [["w_song_up", "Liked song itself"], ["w_song_down", "Disliked song itself"], ["artist_lean", "Lean on the artist"],
    ["w_up", "Liked-like (sound)"], ["up_floor", "Liked-like reach floor"], ["w_down", "Disliked-like (sound)"], ["down_floor", "Disliked-like reach floor"]]],
  ["Station", [["adventure", "Adventure"], ["seed_share", "Seed share"], ["w_user", "Account likes"], ["fatigue", "Artist fatigue"]]],
  ["Similarity", [["w_seed", "Seed tracks"], ["w_artist", "Seed artists"], ["w_style", "Style"]]],
];
const VERDICT = { up: "👍", down: "👎", early_skip: "Early skip", played: "Played" };

function replayFold(id) {
  const { el, api } = ctx;
  const body = el("div", { class: "fold-body replay" });
  const d = fold("Replay", "judge weights against your votes", body, false);
  let defaults = null, knobs = null, inputs = {}, showAll = false;
  const out = el("div", { class: "replay-out" });
  const grid = el("div", { class: "replay-groups" });
  const status = el("span", { class: "fold-meta", style: "margin-left:0" });

  const field = (name, label) => {
    const value = name in knobs ? knobs[name] : defaults[name];
    const input = el("input", { type: "number", step: "any", value: String(value), "aria-label": label || name });
    input.dataset.base = String(value);
    input.addEventListener("input", () => input.classList.toggle("changed", Number(input.value) !== Number(input.dataset.base)));
    inputs[name] = input;
    return el("label", { class: "replay-field", title: name }, el("span", {}, label || name), input);
  };
  const renderForm = () => {
    inputs = {};
    const shown = new Set();
    const groups = REPLAY_MAIN.map(([title, fields]) => {
      fields.forEach(([n]) => shown.add(n));
      return el("div", { class: "replay-group" }, el("div", { class: "label" }, title), ...fields.map(([n, l]) => field(n, l)));
    });
    if (showAll) {
      const rest = Object.keys(defaults).filter((n) => !shown.has(n)).sort();
      groups.push(el("div", { class: "replay-group" }, el("div", { class: "label" }, "Everything else"), ...rest.map((n) => field(n))));
    }
    grid.replaceChildren(...groups);
  };
  const changedWeights = () => {
    const w = {};
    for (const [n, input] of Object.entries(inputs)) {
      if (input.value !== "" && Number(input.value) !== Number(input.dataset.base)) w[n] = Number(input.value);
    }
    return w;
  };
  const ratio = (r) => (r >= 1 ? "×" + r.toFixed(2) : "×" + r.toFixed(2));
  const renderReport = (rep) => {
    const names = rep.variants.map((v) => v.name);
    const cls = rep.classes;
    const verdictLine = (v) => {
      const net = rep.net[v], noise = rep.noise[v];
      const clear = Math.abs(Math.log(net)) > Math.log(noise);
      if (!clear) return `no clear difference: ${ratio(net)} is inside the noise band (±${ratio(noise).slice(1)}) of ${rep.judged} judged picks`;
      const few = rep.judged < 60 ? ` (only ${rep.judged} judged picks: a hint, not a verdict)` : "";
      return (net > 1 ? `favors what you liked: ${ratio(net)} more than the rest you heard` : `favors what you liked less: ${ratio(net)}`) + few;
    };
    const rows = names.map((n, v) => el("tr", {},
      el("td", { class: "name" }, el("strong", {}, n === "current" ? "Current weights" : n === "changed" ? "Your change" : "Before the vote split"),
        el("small", {}, v === 0 ? "the baseline" : verdictLine(v))),
      el("td", { class: "num" }, v === 0 ? "1.00" : rep.net[v].toFixed(2)),
      ...cls.map((c) => el("td", { class: "num" }, (v === 0 ? "1.00" : c.ratio[v].toFixed(2)) + `  #${c.median_rank[v]}`))));
    const picks = rep.picks.slice().reverse().map((p) => el("tr", {},
      el("td", { class: "time" }, new Date(p.at).toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })),
      el("td", { class: "name" }, trackName(p.track)),
      el("td", {}, VERDICT[p.verdict]),
      ...p.prob.map((q, v) => el("td", { class: "num", title: `${(q * 100).toFixed(3)}% chance, ${p.rank[v]} tracks ahead or level` },
        `${(q * 100).toFixed(2)}%  #${p.rank[v]}`))));
    out.replaceChildren(
      el("p", { class: "muted", style: "margin:0" }, `${rep.logged} picks in the last ${Math.round((Date.now() - new Date(rep.since)) / 864e5)} days, ` +
        `${rep.judged} with a verdict (` + cls.map((c) => `${c.n} ${VERDICT[c.verdict].toLowerCase()}`).join(", ") + `) · ${rep.took_ms} ms` +
        (rep.missed ? ` · ${rep.missed} the current weights could not have picked` : "")),
      el("div", { class: "table-wrap" }, table([["Weights"], ["Net", "num"], ...cls.map((c) => [`${VERDICT[c.verdict]} odds · rank`, "num"])], rows)),
      fold("Every judged pick", `${rep.picks.length}`, el("div", { class: "table-wrap" },
        table([["When"], ["Track"], ["Verdict"], ...names.map((n) => [n, "num"])], picks)), false, 16));
  };
  const run = async () => {
    status.textContent = "Replaying…";
    try {
      const r = await api("POST", `/api/stations/${id}/replay`, defaults ? { weights: changedWeights() } : {});
      if (!defaults) {
        defaults = r.defaults;
        knobs = r.knobs;
        renderForm();
      }
      renderReport(r.report);
      status.textContent = "";
    } catch (e) {
      status.textContent = e.message;
      if (!defaults) out.replaceChildren(el("p", { class: "empty-note" }, e.message));
    }
  };
  const allSw = sw(false, "Show all weights", (on) => {
    const keep = changedWeights();
    showAll = on;
    renderForm();
    for (const [n, v] of Object.entries(keep)) if (inputs[n]) { inputs[n].value = String(v); inputs[n].classList.add("changed"); }
  });
  body.append(
    el("p", { class: "muted", style: "max-width:76ch;margin:0" },
      "Replays this station's log: at every pick you then liked, disliked, skipped early or played through, it rebuilds the " +
      "station as it was and asks how likely each set of weights was to pick that track. Change a weight and replay: Net above " +
      "1 means the change favors the tracks you liked over the rest you heard. Nothing is changed or played; it needs votes to say much."),
    grid,
    el("div", { class: "acts" }, btn("Replay", run, "lg"), btn("Reset", () => { renderForm(); run(); }, "lg quiet"),
      el("label", { class: "switch-label" }, allSw, "All weights"), status),
    out);
  d.addEventListener("toggle", () => { if (d.open && !defaults) run(); });
  return d;
}

// ---------------------------------------------------------------- account page

// The account page shows a summary card per part of the account layer; each opens its own page
// (#/account/adjust, #/account/bans, #/account/liked) where it is edited.
export async function accountPage(root, sub = null) {
  const { el, api } = ctx;
  root.replaceChildren(el("p", { class: "muted" }, "Loading…"));
  let a;
  try {
    a = await api("GET", "/api/account/insight");
  } catch (e) {
    root.replaceChildren(el("p", { class: "error" }, e.message));
    return;
  }
  const reload = () => accountPage(root, sub);
  const put = async (o) => { await api("PUT", "/api/account/overrides", o); ctx.changed(null); };
  const del = async (kind, target) => {
    await api("DELETE", `/api/account/overrides?kind=${encodeURIComponent(kind)}&target=${encodeURIComponent(target)}`);
    ctx.changed(null);
  };
  const presets = ctx.presets();
  const stationName = (sid) => (presets.find((s) => s.id === sid) || { name: `#${sid}` }).name;
  const me = ctx.me() || { name: "" };
  const eyebrow = `ALL STATIONS · ${me.name.toUpperCase()}`;
  const backLink = el("a", { class: "btn lg", href: "#/account" }, "← Account");

  // ---- the three editable parts, each a full page
  const adjustPage = () => {
    const list = artistDatalist();
    const rows = a.adjust.map((o) => {
      const out = el("output", {}, signed(o.value));
      const slider = el("input", { type: "range", min: "-1", max: "1", step: "0.25", value: String(o.value), "aria-label": `Adjust ${o.target}` });
      slider.addEventListener("input", () => { out.textContent = signed(Number(slider.value)); });
      slider.addEventListener("change", () => put({ kind: "artist_adjust", target: o.target, value: Number(slider.value) }).then(reload));
      return el("div", { class: "adj-row" }, el("span", { style: "font-weight:500" }, o.target), slider, out,
        btn("Remove", () => del("artist_adjust", o.target).then(reload), "quiet"));
    });
    const input = el("input", { list, placeholder: "Artist…", "aria-label": "Artist to adjust" });
    return [head(eyebrow, "Artist adjustments", "Lean every station you own toward or away from an artist. These add to each station's own adjustments.",
      [backLink, btn("Refresh", reload, "lg")]),
    el("section", { class: "card" },
      el("div", { class: "inline-form" }, input,
        btn("More of them", () => input.value && put({ kind: "artist_adjust", target: input.value, value: 0.5 }).then(reload), "lg"),
        btn("Less of them", () => input.value && put({ kind: "artist_adjust", target: input.value, value: -0.5 }).then(reload), "lg")),
      ...(rows.length ? rows : [el("p", { class: "empty-note" }, "None yet.")]))];
  };

  const bansPage = () => {
    const list = artistDatalist();
    const input = el("input", { list, placeholder: "Artist…", "aria-label": "Artist to ban" });
    return [head(eyebrow, "Banned everywhere", "Artists and songs that never play on any of your stations.", [backLink, btn("Refresh", reload, "lg")]),
    el("div", { class: "cards" },
      el("section", { class: "card" }, el("h2", {}, "Artists"),
        el("div", { class: "inline-form" }, input,
          btn("Ban everywhere", () => input.value && put({ kind: "ban_artist", target: input.value }).then(reload), "lg danger")),
        a.banned_artists.length
          ? el("div", { class: "chips" }, ...a.banned_artists.map((n) => el("span", { class: "chip bad" }, n,
            el("button", { type: "button", "aria-label": `Unban ${n}`, onclick: () => del("ban_artist", n).then(reload) }, "×"))))
          : el("p", { class: "empty-note" }, "None.")),
      el("section", { class: "card" }, el("h2", {}, "Songs"),
        ...(a.banned_songs.length ? a.banned_songs.map((t) => el("div", { class: "list-row" },
          el("div", { class: "grow" }, trackName(t), el("small", {}, trackSub(t))),
          btn("Unban", () => del("ban_song", t.track_id).then(reload))))
          : [el("p", { class: "empty-note" }, "None yet. Use \"Never play this song · anywhere\" under Why this track on the player.")])))];
  };

  const likedPage = () => {
    const wrap = el("div", {});
    let filter = "";
    const render = () => {
      const where = (l) => {
        const parts = [];
        if (l.stations.length) parts.push("on " + l.stations.map(stationName).join(", "));
        const pls = l.playlists || [];
        if (pls.length) parts.push(`in ${pls.length === 1 ? "a playlist" : `${pls.length} playlists`}`);
        if (l.kept) parts.push("kept from a deleted station or playlist");
        return parts.join(", ");
      };
      const rows = a.liked.filter((l) => !filter || trackName(l.track).toLowerCase().includes(filter)).map((l) => el("div", { class: "list-row" },
        el("div", { class: "grow" }, trackName(l.track), el("small", {}, [l.loved ? "liked ×2" : "", trackSub(l.track), where(l)].filter(Boolean).join(" · "))),
        btn("Remove like", async () => {
          const unvote = [{ type: "unvote", track_id: l.track.track_id }];
          for (const sid of l.stations) await ctx.send(sid, unvote);
          for (const pid of l.playlists || []) await ctx.api("POST", `/api/playlists/${pid}/events`, unvote);
          if (l.kept) await ctx.api("DELETE", `/api/account/kept/${encodeURIComponent(l.track.track_id)}`);
          ctx.changed(null);
          reload();
        }, "quiet")));
      wrap.replaceChildren(...(rows.length ? rows : [el("p", { class: "empty-note" }, a.liked.length ? "No match." : "No likes yet.")]));
    };
    const search = el("input", { placeholder: "Filter tracks…", "aria-label": "Filter liked tracks" });
    search.addEventListener("input", () => { filter = search.value.trim().toLowerCase(); render(); });
    render();
    return [head(eyebrow, "Liked profile", "Every track you like on any station. Each like gently pulls all your stations toward that sound.",
      [backLink, btn("Refresh", reload, "lg")]),
    el("section", { class: "card", style: "gap:10px" },
      el("div", { class: "sec-toolbar" }, el("span", { class: "fold-meta", style: "margin-left:0" },
        `${plural(a.liked.length, "track", "tracks")} · ${plural(new Set(a.liked.map((l) => l.track.artist)).size, "artist", "artists")}`), search),
      wrap)];
  };

  const pages = { adjust: adjustPage, bans: bansPage, liked: likedPage };
  const links = [["", "Overview"], ["adjust", "Artist adjustments"], ["liked", "Liked profile"],
    ["bans", "Banned everywhere"], ["devices", "Devices"]];
  if (me.is_admin) links.push(["family", "Family"], ["analyzer", "Analyzer"]);
  const nav = el("nav", { class: "tabs", "aria-label": "Account" }, ...links.map(([key, label]) =>
    el("a", { href: key ? "#/account/" + key : "#/account", "aria-current": (sub || "") === key ? "page" : "false" }, label)));
  if (sub === "devices" || (me.is_admin && (sub === "family" || sub === "analyzer"))) {
    const sections = sub === "devices" ? [sessionsFold(), passwordFold(me)] : [sub === "family" ? usersFold() : activityFold()];
    sections[0].open = true;
    root.replaceChildren(el("div", { class: "page" }, head(eyebrow, "Account & taste", "", [backLink]), nav, ...sections));
    return;
  }
  if (pages[sub]) {
    const [header, ...sections] = pages[sub]();
    root.replaceChildren(el("div", { class: "page" }, header, nav, ...sections));
    return;
  }

  // ---- the summary
  // preview tags: [name, figure] pairs (the figure may be empty); read-only, unlike the removable .chip
  const chips = (items, cls = "") => items.length ? el("div", { class: "tags" }, ...items.map(([name, fig]) =>
    el("span", { class: `tag ${cls}`.trim() }, el("span", { class: "tag-name" }, name), fig ? el("span", { class: "tag-fig" }, fig) : null))) : null;
  const summary = (title, n, unit, detail, preview, href) => el("section", { class: "card summary-card" },
    el("h2", {}, title),
    el("div", { class: "summary-num" }, el("span", { class: "mono" }, String(n)), el("span", { class: "label" }, unit)),
    detail ? el("p", { class: "muted", style: "margin:0" }, detail) : null,
    preview,
    el("a", { class: "go-link", href }, "Update →"));
  const top = (counts, k) => [...counts.entries()].sort((x, y) => y[1] - x[1] || x[0].localeCompare(y[0])).slice(0, k);
  const likedBy = new Map();
  for (const l of a.liked) likedBy.set(l.track.artist, (likedBy.get(l.track.artist) || 0) + 1);
  const adjCard = summary("Artist adjustments", a.adjust.length, a.adjust.length === 1 ? "artist" : "artists",
    a.adjust.length ? null : "None yet. Lean every station toward or away from an artist.",
    chips(a.adjust.slice(0, 6).map((o) => [o.target, signed(o.value)])), "#/account/adjust");
  const nBans = a.banned_artists.length + a.banned_songs.length;
  const banCard = summary("Banned everywhere", nBans, nBans === 1 ? "ban" : "bans",
    `${plural(a.banned_artists.length, "artist", "artists")} · ${plural(a.banned_songs.length, "song", "songs")}`,
    chips(a.banned_artists.slice(0, 6).map((n) => [n, ""]), "bad"), "#/account/bans");
  const likedCard = summary("Liked profile", a.liked.length, a.liked.length === 1 ? "track" : "tracks",
    a.liked.length ? `by ${plural(likedBy.size, "artist", "artists")}` : "No likes yet. A like on any station or playlist shows up here and nudges all your stations.",
    chips(top(likedBy, 6).map(([n, c]) => [n, String(c)])), "#/account/liked");

  // ---- stations
  const stationsCard = el("section", { class: "card", style: "gap:10px" }, el("h2", {}, "Stations"),
    ...(presets.length ? presets.map((s, i) => {
      const st = a.stations[s.id] || { plays: 0, skips: 0, ups: 0, downs: 0 };
      return el("a", { class: "station-row", href: `#/station/${s.id}/tune` },
        el("span", { class: "mono" }, ctx.pad2(i + 1)),
        el("span", { class: "grow" }, s.name, el("small", {}, s.seeds.join(", "))),
        el("span", { class: "stats" }, `${plural(st.plays, "play", "plays")} · ${plural(st.skips, "skip", "skips")} · `,
          el("span", { class: "c-good" }, String(st.ups)), "/", el("span", { class: "c-bad" }, String(st.downs))),
        el("span", { class: "go" }, "Tuning →"));
    }) : [el("p", { class: "empty-note" }, "No stations yet.")]));

  root.replaceChildren(el("div", { class: "page" },
    head(eyebrow, "Account & taste",
      "Your likes influence all stations. Dislikes stay with the station where you gave them.",
      [playerLink(null), btn("Refresh", reload, "lg"), btn("Sign out", () => ctx.logout(), "lg quiet")]),
    nav, listeningCard(),
    el("div", { class: "summary-cards" }, adjCard, banCard, likedCard),
    stationsCard));
}

// ---------------------------------------------------------------- your listening

const listened = (sec) => {
  const m = Math.round(sec / 60);
  return m >= 60 ? [`${Math.floor(m / 60)}`, `h ${String(m % 60).padStart(2, "0")} min`] : [String(m), "min"];
};

// The last week and month on every station, playlist and the queue, and a few artists missing from the library
// that listeners link to what this account likes. Loads after the rest of the page.
function listeningCard() {
  const { el, api } = ctx;
  const card = el("section", { class: "card listening" }, el("h2", {}, "Your listening"), el("p", { class: "muted" }, "Loading…"));
  const period = (title, p) => {
    const [num, unit] = listened(p.seconds);
    const top = p.top_artists.length ? el("div", { class: "tags" }, ...p.top_artists.map((t) =>
      el("span", { class: "tag" }, el("span", { class: "tag-name" }, t.name), el("span", { class: "tag-fig" }, String(t.plays))))) : null;
    return el("div", { class: "period" },
      el("div", { class: "label" }, title),
      el("div", { class: "summary-num" }, el("span", { class: "mono" }, num), el("span", { class: "label" }, unit)),
      p.plays
        ? el("p", { class: "muted", style: "margin:0" },
          `${plural(p.plays, "track", "tracks")} by ${plural(p.artists, "artist", "artists")} · `,
          el("span", { class: "c-good" }, `${p.ups} 👍`), " · ", el("span", { class: "c-bad" }, `${p.downs} 👎`),
          ` · ${plural(p.skips, "skip", "skips")}`)
        : el("p", { class: "muted", style: "margin:0" }, "Nothing played."),
      top,
      p.sources.length > 1 ? el("small", { class: "muted" }, p.sources.map((x) => `${x.name} ${x.plays}`).join(" · ")) : null);
  };
  const mbLink = (s) => s.mbid ? `https://musicbrainz.org/artist/${encodeURIComponent(s.mbid)}`
    : `https://musicbrainz.org/search?type=artist&query=${encodeURIComponent(s.name)}`;
  const load = async () => {
    let st;
    try { st = await api("GET", "/api/me/stats"); } catch (e) { card.replaceChildren(el("h2", {}, "Your listening"), el("p", { class: "muted" }, e.message)); return; }
    const msg = el("p", { class: "muted small", role: "status" });
    const act = (method, body) => async () => {
      try { await api(method, "/api/me/hidden-suggestions", body); load(); } catch (e) { msg.textContent = e.message; }
    };
    const sugg = st.suggestions.length
      ? st.suggestions.map((s) => el("div", { class: "list-row" },
        el("span", { class: "grow" },
          el("a", { href: mbLink(s), target: "_blank", rel: "noopener", style: "font-weight:500" }, s.name),
          el("small", {}, `listeners link them to ${s.via.join(", ")}`)),
        btn("Not interested", act("POST", { name: s.name, mbid: s.mbid || "" }), "quiet")))
      : [el("p", { class: "empty-note" }, st.graph_ready
        ? "Nothing to suggest yet. Likes, seeds and songs you play through tell the radio what you like."
        : "Suggestions appear once the analyzer has built the artist graph.")];
    const hidden = st.hidden.length ? el("details", { class: "hidden-fold" },
      el("summary", { class: "muted small" }, `${plural(st.hidden.length, "artist", "artists")} marked not interested`),
      el("div", { class: "hidden-list" }, ...st.hidden.map((h) => el("div", { class: "hidden-row" },
        el("span", { class: "grow" }, h.name), btn("Suggest again", act("DELETE", { name: h.name }), "quiet"))))) : null;
    card.replaceChildren(el("h2", {}, "Your listening"),
      el("div", { class: "periods" }, period("Last 7 days", st.week), period("Last 30 days", st.month)),
      el("div", { class: "you-might" }, el("h3", {}, "You might like"),
        el("p", { class: "muted small", style: "margin:0" }, "Artists missing from the library that other listeners pair with what you like."),
        ...sugg, msg, hidden));
  };
  load();
  return card;
}

// ---------------------------------------------------------------- password + family accounts

function passwordFold(me) {
  const { el, api } = ctx;
  const cur = el("input", { type: "password", autocomplete: "current-password", placeholder: "Current password", "aria-label": "Current password", style: "flex:0 1 260px" });
  const next = el("input", { type: "password", autocomplete: "new-password", placeholder: "New password (8+ characters)", "aria-label": "New password", style: "flex:0 1 260px" });
  const msg = el("p", { class: "muted small", role: "status" });
  const form = el("form", { class: "inline-form" }, cur, next, el("button", { class: "btn lg", type: "submit" }, "Change password"));
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    try {
      await api("POST", "/api/me/password", { current: cur.value, new: next.value });
      cur.value = next.value = "";
      msg.textContent = "Password changed. Other devices were signed out; this one stays signed in.";
    } catch (e) { msg.textContent = e.message; }
  });
  return fold("Your password", me.name, el("div", { class: "fold-body form" }, form, msg));
}

// ---------------------------------------------------------------- signed-in browsers and devices

// A readable name for a session: the device an app gave, else app or browser + OS from the user agent.
function sessionLabel(s) {
  if (s.device) return s.device;
  const ua = s.user_agent || "";
  const app = /ai-player-(mac|windows)\//i.exec(ua);
  if (app) return app[1].toLowerCase() === "mac" ? "ai-player for Mac" : "ai-player for Windows";
  const browser = /Edg\//.test(ua) ? "Edge" : /Firefox\//.test(ua) ? "Firefox" : /Chrome\//.test(ua) ? "Chrome"
    : /Safari\//.test(ua) ? "Safari" : "Browser";
  const os = /iPhone|iPad/.test(ua) ? "iOS" : /Android/.test(ua) ? "Android" : /Mac OS X/.test(ua) ? "macOS"
    : /Windows/.test(ua) ? "Windows" : /Linux/.test(ua) ? "Linux" : "";
  return os ? `${browser} on ${os}` : browser;
}

function sessionsFold() {
  const { el, api } = ctx;
  const list = el("div", { class: "list" });
  const msg = el("p", { class: "muted small", role: "status" });
  const day = (ts) => ts ? new Date(ts).toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" }) : "";
  const d = fold("Signed in", "…", el("div", { class: "fold-body" }, list, msg));
  const load = async () => {
    let ss;
    try { ss = await api("GET", "/api/me/sessions"); } catch (e) { msg.textContent = e.message; return; }
    const meta = d.querySelector(".fold-meta");
    if (meta) meta.textContent = ss.length === 1 ? "1 place" : `${ss.length} places`;
    list.replaceChildren(...ss.map((s) => el("div", { class: "list-row" },
      el("span", { class: "grow" }, sessionLabel(s),
        el("small", { class: "muted", style: "display:block" },
          `${s.current ? "this one · " : ""}since ${day(s.created_at)} · last used ${day(s.last_seen)}`)),
      s.current ? null : btn("Sign out", async () => {
        try { await api("DELETE", `/api/me/sessions/${s.id}`); load(); } catch (e) { msg.textContent = e.message; }
      }, "danger"))));
  };
  d.addEventListener("toggle", () => { if (d.open) load(); });
  load();
  return d;
}

// What the analyzer did (GET /api/activity): the newest events, one line each, newest first. Admins can ask for a scan
// of the music folder right away (POST /api/scan) instead of waiting for the next one.
function activityText(e) {
  const d = e.data || {};
  const n = (k, one, many) => `${k} ${k === 1 ? one : many}`;
  switch (e.kind) {
    case "analysis_started": {
      const albums = (d.albums || []).map((a) => `${a.artist} — ${a.album}`).join(", ");
      return `Picking up ${n(d.tracks || 0, "new or changed track", "new or changed tracks")}` +
        (albums ? `: ${albums}${d.more_albums ? ` and ${d.more_albums} more` : ""}` : "");
    }
    case "analysis_done": {
      const parts = [];
      if (d.added) parts.push(`added ${n(d.added, "track", "tracks")}`);
      if (d.updated) parts.push(`updated ${d.updated}`);
      if (d.removed) parts.push(`removed ${d.removed}`);
      let t = `Analysis done: ${parts.join(", ") || "nothing new"} in ${d.seconds || 0} s; the library has ${(d.library || 0).toLocaleString()} tracks.`;
      if (d.errors) t += ` ${n(d.errors, "file", "files")} couldn't be analyzed (see the analyzer's log).`;
      return t;
    }
    case "analysis_failed": return `Analysis failed: ${d.error || "?"}. It keeps retrying.`;
    case "analysis_recovered": return "Analysis works again.";
    case "graph_failed": return `Artist graph refresh failed: ${d.error || "?"}. Playback is unaffected.`;
    case "graph_recovered": return "Artist graph refreshes work again.";
    case "unresolved_artists": return `Not found on MusicBrainz (no wild cards or biography yet): ${(d.names || []).join(", ")}`;
    default: return e.kind;
  }
}

function activityFold() {
  const { el, api } = ctx;
  const list = el("div", { class: "list" });
  const msg = el("p", { class: "muted small", role: "status" });
  const when = (ts) => new Date(ts).toLocaleString(undefined, { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });
  const scanBtn = el("button", { class: "btn", type: "button" }, "Scan the music folder now");
  scanBtn.addEventListener("click", async () => {
    scanBtn.disabled = true;
    try {
      await api("POST", "/api/scan");
      msg.textContent = "Asked the analyzer to scan. New music shows up here when it's done.";
      setTimeout(load, 15000);
    } catch (e) { msg.textContent = e.message; }
    setTimeout(() => { scanBtn.disabled = false; }, 5000);
  });
  const d = fold("Analyzer", "…", el("div", { class: "fold-body" }, list, el("div", { class: "row" }, scanBtn), msg));
  const load = async () => {
    let r;
    try { r = await api("GET", "/api/activity?limit=30"); } catch (e) { msg.textContent = e.message; return; }
    const ev = (r.events || []).slice().reverse();
    const meta = d.querySelector(".fold-meta");
    const bad = ev.find((e) => /_(failed|recovered)$/.test(e.kind) && e.kind.startsWith("analysis_"));
    if (meta) meta.textContent = !ev.length ? "nothing yet" : bad && bad.kind === "analysis_failed" ? "failing" : `last ${when(ev[0].at)}`;
    list.replaceChildren(...(ev.length ? ev.map((e) => el("div", { class: "list-row" },
      el("span", { class: "grow" }, activityText(e),
        el("small", { class: "muted", style: "display:block" }, when(e.at))))) :
      [el("p", { class: "empty-note" }, "The analyzer hasn't reported anything yet.")]));
  };
  d.addEventListener("toggle", () => { if (d.open) load(); });
  load();
  return d;
}

// 16 characters from an unambiguous alphabet, for handing a new account its first password.
function genPassword() {
  const alphabet = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789";
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  return Array.from(bytes, (b) => alphabet[b % alphabet.length]).join("");
}

// A date over its time ("Dec 12" / "3:22 PM", with the year when it isn't this one), or "never".
function whenCell(ts) {
  const { el } = ctx;
  if (!ts) return el("span", { class: "muted" }, "never");
  const d = new Date(ts);
  const day = d.toLocaleDateString(undefined, { month: "short", day: "numeric",
    ...(d.getFullYear() !== new Date().getFullYear() ? { year: "numeric" } : {}) });
  return el("span", {}, day, el("small", { class: "muted", style: "display:block" },
    d.toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" })));
}

// Time listened over its tracks ("6 h 01 min" / "101 tracks"), or "—" for nothing played.
function listenedCell(p) {
  const { el } = ctx;
  if (!p || !p.plays) return el("span", { class: "muted" }, "—");
  const [num, unit] = listened(p.seconds);
  return el("span", {}, `${num} ${unit}`, el("small", { class: "muted", style: "display:block" }, plural(p.plays, "track", "tracks")));
}

function usersFold() {
  const { el, api } = ctx;
  const body = el("div", { class: "table-wrap" });
  const msg = el("p", { class: "muted small", role: "status" });
  const say = (t) => { msg.textContent = t; };
  const count = el("span", { class: "fold-meta" });

  const load = async () => {
    let users;
    try { users = await api("GET", "/api/admin/users"); } catch (e) { say(e.message); return; }
    count.textContent = plural(users.length, "account", "accounts");
    body.replaceChildren(table([["Name"], ["Admin"], ["Last sign-in"], ["Last played"], ["7 days"], ["30 days"], ["Stations", "num"],
      ["Created"], [el("span", { class: "sr-only" }, "Actions")]], users.map((u) => {
      const isMe = ctx.me() && u.name.toLowerCase() === ctx.me().name.toLowerCase();
      const admin = sw(u.is_admin, `${u.name} is an admin`, async (on, input) => {
        try {
          await api("PATCH", `/api/admin/users/${u.id}`, { is_admin: on });
          say(`${u.name} is ${on ? "now an admin" : "no longer an admin"}.`);
        } catch (e) { input.checked = !on; say(e.message); }
      });
      const reset = btn("Reset password", async () => {
        const pw = genPassword();
        try {
          await api("PATCH", `/api/admin/users/${u.id}`, { password: pw });
          say(`New password for ${u.name}: ${pw} (shown once; they were signed out everywhere).`);
        } catch (e) { say(e.message); }
      });
      // two-step delete instead of a browser confirm() dialog
      let armed = null;
      const delBtn = btn("Delete", async () => {
        if (!armed) {
          delBtn.textContent = `Click again to delete ${u.name} and ${plural(u.stations, "station", "stations")}`;
          armed = setTimeout(() => { delBtn.textContent = "Delete"; armed = null; }, 5000);
          return;
        }
        clearTimeout(armed);
        try { await api("DELETE", `/api/admin/users/${u.id}`); say(`${u.name} deleted.`); load(); } catch (e) { say(e.message); }
      }, "danger");
      return el("tr", {},
        el("td", { class: "name" }, u.name, isMe ? el("span", { class: "badge accent" }, "YOU") : null),
        el("td", {}, admin),
        el("td", { class: "time" }, whenCell(u.last_login)),
        el("td", { class: "time" }, whenCell(u.last_listened)),
        el("td", { class: "time" }, listenedCell(u.week)),
        el("td", { class: "time" }, listenedCell(u.month)),
        el("td", { class: "num" }, String(u.stations)),
        el("td", { class: "time" }, new Date(u.created_at).toISOString().slice(0, 10)),
        el("td", { class: "acts-cell" }, el("div", { class: "acts", style: "justify-content:flex-end" }, reset, ...(isMe ? [] : [delBtn]))));
    })));
  };

  const name = el("input", { placeholder: "Name", autocomplete: "off", "aria-label": "Name", style: "flex:0 1 200px" });
  const pw = el("input", { placeholder: "First password", autocomplete: "off", spellcheck: "false", "aria-label": "First password", style: "flex:0 1 220px" });
  const adm = el("input", { type: "checkbox", role: "switch", class: "sw" });
  const form = el("form", { class: "inline-form", style: "padding-top:14px;border-top:1px solid var(--line-soft)" }, name, pw,
    btn("Generate", () => { pw.value = genPassword(); }, "lg quiet"),
    el("label", { class: "switch-label" }, adm, "Admin"),
    el("button", { class: "btn lg primary", type: "submit" }, "Create account"));
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    try {
      await api("POST", "/api/admin/users", { name: name.value, password: pw.value, is_admin: adm.checked });
      say(`Created ${name.value}. Their password: ${pw.value} (they can change it under Account & taste).`);
      name.value = pw.value = "";
      adm.checked = false;
      load();
    } catch (e) { say(e.message); }
  });
  load();

  const d = fold("Family accounts", null, el("div", { class: "fold-body form" },
    el("p", { class: "muted small" }, "Admins can create, reset and delete accounts here. Each person's stations, votes and taste are private to them."),
    body, form, msg));
  // the summary carries an ADMIN badge and the account count
  const summary = d.querySelector("summary");
  summary.append(el("span", { class: "badge" }, "ADMIN"), count);
  return d;
}
