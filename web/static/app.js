// Polycarbonate v0 UI: album grid with an iTunes-11-style expanding shelf,
// artwork-derived expander colors, and a simple queue player.
"use strict";

const $ = s => document.querySelector(s);
const grid = $("#grid");

// Settings saved under the app's previous name ("stacks") carry over once.
try {
  if (!localStorage.getItem("polycarbonate.renamed")) {
    for (const k of Object.keys(localStorage)) {
      const m = /^stacks([._])(.+)$/.exec(k);
      if (!m) continue;
      const nk = `polycarbonate${m[1]}${m[2]}`;
      if (localStorage.getItem(nk) === null) localStorage.setItem(nk, localStorage.getItem(k));
      localStorage.removeItem(k);
    }
    localStorage.setItem("polycarbonate.renamed", "1");
  }
} catch {}

// ---------- connection: which server, signed in as whom ----------
// Nothing on a Polycarbonate server is readable without an account, so the UI starts
// at a sign-in screen: pick a server, give a username and password. The choice
// and the session token live in this browser's storage.
//
// On the web the default server is the one the page came from (address "");
// the packaged app has no server of its own and always needs an address.
const IS_APP = !!(window.__TAURI_INTERNALS__ || window.__TAURI__);
const ROLE_RANK = { playback: 1, library: 2, admin: 3 };

function loadConn() {
  let c = null;
  try { c = JSON.parse(localStorage.getItem("polycarbonate.conn")); } catch {}
  if (!c || typeof c !== "object") c = {};
  c.servers = Array.isArray(c.servers) ? c.servers.filter(x => typeof x === "string" && x) : [];
  c.auth = c.auth && typeof c.auth === "object" ? c.auth : {};
  c.server = typeof c.server === "string" ? c.server : "";
  // Carry over the pre-accounts keys once.
  try {
    const oldSrv = (localStorage.getItem("polycarbonate.server") || "").replace(/\/+$/, "");
    const oldTok = localStorage.getItem("polycarbonate_token");
    if (oldSrv && !c.servers.includes(oldSrv)) { c.servers.push(oldSrv); if (IS_APP) c.server = oldSrv; }
    if (oldTok && !c.auth[IS_APP ? oldSrv : ""]) c.auth[IS_APP ? oldSrv : ""] = { token: oldTok, user: "", role: "" };
    localStorage.removeItem("polycarbonate.server");
    localStorage.removeItem("polycarbonate_token");
  } catch {}
  if (IS_APP && !c.server) c.server = c.servers[0] || "";
  return c;
}
function saveConn() { try { localStorage.setItem("polycarbonate.conn", JSON.stringify(conn)); } catch {} }

const conn = loadConn();
saveConn();
// A share link (#share/<token>) opens one track, album or artist for whoever
// holds it: no sign-in, and nothing outside what it points at is reachable.
// Views inside a shared album/artist live under the same prefix (#share/<token>/album/5).
// A listening party's link (#party/<id>) opened in a browser that is not
// signed in comes in the same way: as a guest who hears the party and nothing
// else. (Signed in, the same address is an ordinary route: see party.js.)
const PARTY_GUEST = (!IS_APP && !conn.auth[""]?.token && (/^#party\/([A-Za-z0-9_-]{22})(?:\/|$)/.exec(location.hash) || [])[1]) || "";
const SHARE = (/^#share\/([A-Za-z0-9_-]{20,64})(?:\/|$)/.exec(location.hash) || [])[1] || PARTY_GUEST;
const SHARE_PREFIX = PARTY_GUEST ? "party" : "share";
const shareData = { kind: "", releases: new Map(), home: "" }; // filled by openShare
const API_BASE = SHARE ? "" : conn.server;
let authToken = SHARE ? "" : (conn.auth[API_BASE]?.token || "");
let authUser = conn.auth[API_BASE]?.user || "";
let authRole = conn.auth[API_BASE]?.role || "";
// Signed out (or, in the app, no server yet, or "switch server" was asked for):
// the sign-in screen is shown and no API request leaves the page.
let pickServer = false;
try { pickServer = sessionStorage.getItem("polycarbonate.pick") === "1"; sessionStorage.removeItem("polycarbonate.pick"); } catch {}
const NEEDS_SIGNIN = !SHARE && (!authToken || (IS_APP && !API_BASE) || pickServer);
const api = path => API_BASE + path; // for URLs handed to <audio>/<img> (fetch resolves by itself)
// Media elements and images can't send headers; their URLs carry the token.
const tokQ = () => `tok=${encodeURIComponent(authToken)}`;
// Does the signed-in account have at least this access level?
const can = level => (ROLE_RANK[authRole] || 0) >= ROLE_RANK[level];

const _fetch = window.fetch.bind(window);
window.fetch = (input, init) => {
  const url = typeof input === "string" ? input : (input && input.url) || "";
  if (!url.startsWith("/api/")) return _fetch(input, init);
  if (NEEDS_SIGNIN) return new Promise(() => {}); // nothing loads until signed in
  if (SHARE) {
    // The link's scope stands in for a library: releases come from what the
    // link carried, lyrics and media go through the link's own endpoints, and
    // every other request simply never happens.
    if (url.startsWith("/api/share/")) return _fetch(input, init);
    if (PARTY_GUEST && (url.startsWith(`/api/parties/${PARTY_GUEST}/`) || url === "/api/ping")) return _fetch(input, init);
    let m;
    if ((m = /^\/api\/releases\/(\d+)$/.exec(url))) {
      const rel = shareData.releases.get(Number(m[1]));
      return Promise.resolve(new Response(JSON.stringify(rel || {}), { status: rel ? 200 : 404, headers: { "Content-Type": "application/json" } }));
    }
    if ((m = /^\/api\/tracks\/(\d+)\/lyrics$/.exec(url))) return _fetch(`/api/share/${SHARE}/lyrics/${m[1]}`);
    return new Promise(() => {});
  }
  if (API_BASE && typeof input === "string") input = API_BASE + url;
  init = init ? { ...init } : {};
  const h = new Headers(init.headers || (typeof input !== "string" ? input.headers : undefined));
  h.set("Authorization", "Bearer " + authToken);
  init.headers = h;
  return _fetch(input, init).then(res => {
    if (res.status === 401) onAuthExpired();
    else if (res.status === 403) showToast("Your account doesn't have access to that.");
    return res;
  });
};

// Lucide icons from the vendored sprite (web/static/lucide.svg).
// The lucide-static sprite has bare paths: the referencing svg must supply
// the viewBox, and CSS supplies stroke styling.
function icon(name) {
  return `<svg class="ic" viewBox="0 0 24 24" aria-hidden="true"><use href="lucide.svg#${name}"/></svg>`;
}

let releases = [];        // full list from the server
const artV = new Map();   // release id -> art version token (for cacheable art URLs)
let view = "albums";      // albums | artists | tracks | playlists
// Per-account data (filled in by userdata.js once signed in): what the account
// has saved, and whether the lists show everything or only that.
let libScope = "all";     // all | mine
// (`owned`: albums this account owns; they are in "my library" without being saved.)
const myLib = { albums: new Set(), tracks: new Set(), artists: new Set(), trackAlbums: new Set(), owned: new Set() };
const releaseIsMine = r => myLib.owned.has(r.id) || myLib.albums.has(r.id) || myLib.trackAlbums.has(r.id) || myLib.artists.has(r.albumArtist);
const trackIsMine = t => myLib.owned.has(t.releaseId) || myLib.tracks.has(t.id) || myLib.albums.has(t.releaseId) || myLib.artists.has(t.albumArtist);
let filterFacet = null;   // active facet filter (null = none)
let filterValue = null;
let sortBy = "artist";    // artist | album | year | duration | size
let sortDir = 1;
let query = "";
let searchIds = null;     // Set of release ids matching the server search
let openId = null;        // currently expanded release id

// ---------- data ----------

function gridSkeleton() {
  if (grid.children.length) return;
  grid.classList.add("loading");
  grid.innerHTML = Array.from({ length: 24 }, () => `<div class="tile skel"><div class="cover sk"></div><div class="sk skLine" style="width:72%"></div><div class="sk skLine" style="width:44%"></div></div>`).join("");
}
let firstGrid = true;
async function loadReleases() {
  releases = await (await fetch("/api/releases")).json();
  if (firstGrid) { firstGrid = false; grid.classList.remove("loading"); grid.classList.add("fresh"); setTimeout(() => grid.classList.remove("fresh"), 900); }
  artV.clear();
  for (const r of releases) if (r.artV) artV.set(r.id, r.artV);
  tracksData = null; // library may have changed; the tracks view refetches lazily
  renderChips();
  renderGrid();
  if (view === "tracks") ensureTracks(); // refresh if a rescan happened while viewing tracks
}

function splitMulti(s) {
  return (s || "").split(/[;,]/).map(x => x.trim()).filter(Boolean);
}
function decadeOf(r) {
  return r.year ? `${Math.floor(r.year / 10) * 10}s` : "unknown";
}

// Facet views: label → values-of-release. Every cataloged dimension is here;
// new columns just need a row in this table.
const FACETS = {
  source: r => [r.source].filter(Boolean),
  genre: r => splitMulti(r.genre),
  decade: r => [decadeOf(r)],
  media: r => [r.media].filter(Boolean),
  codec: r => splitMulti(r.codecs),
  label: r => [r.label].filter(Boolean),
  owner: r => [r.owner || "Nobody"],
};
const SORTS = { artist: "Artist", album: "Album", year: "Year", duration: "Duration", size: "Size" };

// What an album is ordered by. The server works these out in the form of the
// names this account sorts by, which need not be the form it is shown
// (Settings, Names): 植松伸夫 on screen, filed under U.
function keyArtist(r) {
  return r.sortArtist || (r.albumArtistSort || r.albumArtist).toLowerCase().replace(/^(the|a|an) /, "");
}
function keyAlbum(r) {
  return r.sortAlbum || (r.album || "").toLowerCase();
}
// Titles in order, numbers by value ("Volume 9" before "Volume 10").
const cmpAlbum = (a, b) => keyAlbum(a).localeCompare(keyAlbum(b), undefined, { numeric: true });

function visibleReleases() {
  // Confirmed variant groups collapse to their primary release in the grid.
  let out;
  if (libScope === "mine") {
    // My library: a variant group counts if any copy in it is mine, and the
    // copy shown is my own where I have one (otherwise the group's primary).
    const rank = r => (myLib.owned.has(r.id) ? 2 : 0) + (r.groupPrimary ? 1 : 0);
    const pick = new Map();
    out = [];
    for (const r of releases) {
      if (!releaseIsMine(r)) continue;
      if (!r.groupId) { out.push(r); continue; }
      const c = pick.get(r.groupId);
      if (!c || rank(r) > rank(c)) pick.set(r.groupId, r);
    }
    out.push(...pick.values());
  } else out = releases.filter(r => !r.groupId || r.groupPrimary);
  if (searchIds) out = out.filter(r => searchIds.has(r.id));
  if (filterFacet && filterValue != null) {
    out = out.filter(r => FACETS[filterFacet](r).includes(filterValue));
  }
  const d = sortDir;
  const byArtist = view === "artists"; // grouped view is always alphabetical
  return [...out].sort((a, b) => {
    if (byArtist || sortBy === "artist") {
      if (a.isVarious !== b.isVarious) return a.isVarious ? 1 : -1; // VA last, always
      const dd = byArtist ? 1 : d;
      return keyArtist(a).localeCompare(keyArtist(b)) * dd ||
        (a.year - b.year) * dd || cmpAlbum(a, b);
    }
    if (sortBy === "album") {
      return cmpAlbum(a, b) * d || keyArtist(a).localeCompare(keyArtist(b));
    }
    if (sortBy === "duration") return (a.totalMs - b.totalMs) * d;
    if (sortBy === "size") return (a.totalBytes - b.totalBytes) * d;
    return (a.year - b.year) * d || keyArtist(a).localeCompare(keyArtist(b));
  });
}

// ---------- input mode (touch / phone) ----------
// Touch has no hover, double-click or right-click, so on touch a tap plays a
// track and a long-press stands in for the context menu.
let lastPointer = "mouse";
addEventListener("pointerdown", e => { lastPointer = e.pointerType || "mouse"; }, true);
const isTouch = () => lastPointer === "touch";
const phoneMQ = matchMedia("(max-width: 680px)");
// Touch-first devices (phones, tablets): the mobile version.
const TOUCH_FIRST = matchMedia("(hover: none) and (pointer: coarse)").matches;
const isPhone = () => phoneMQ.matches;

// Long-press -> a synthetic `contextmenu` on the pressed element, so every
// existing right-click handler works unchanged. (iOS never fires contextmenu;
// Android does natively, which we defer to.)
{
  let timer = 0, sx = 0, sy = 0, target = null, firedAt = 0, nativeAt = 0, swallow = false;
  const cancel = () => { clearTimeout(timer); timer = 0; };
  addEventListener("pointerdown", e => {
    cancel();
    swallow = false;
    if (e.pointerType !== "touch" || !e.isPrimary) return;
    sx = e.clientX; sy = e.clientY; target = e.target;
    timer = setTimeout(() => {
      timer = 0;
      if (Date.now() - nativeAt < 700 || !target.isConnected) return;
      const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: sx, clientY: sy });
      if (!target.dispatchEvent(ev)) { firedAt = Date.now(); swallow = true; } // a handler took it
    }, 480);
  }, true);
  addEventListener("pointermove", e => { if (timer && Math.hypot(e.clientX - sx, e.clientY - sy) > 9) cancel(); }, true);
  for (const ev of ["pointerup", "pointercancel", "scroll"]) addEventListener(ev, cancel, true);
  addEventListener("contextmenu", e => {
    if (!e.isTrusted) return;
    if (Date.now() - firedAt < 900) { e.preventDefault(); e.stopImmediatePropagation(); return; }
    nativeAt = Date.now();
    cancel();
  }, true);
  // Lifting the finger after a long-press must not also "click" the row (which
  // would close the sheet we just opened and start playback).
  addEventListener("click", e => {
    if (!swallow || !e.isTrusted) return;
    swallow = false;
    e.preventDefault();
    e.stopImmediatePropagation();
  }, true);
}

// ---------- header ----------

function cap(s) { return s[0].toUpperCase() + s.slice(1); }
const check = on => `<span class="ck">${on ? icon("check") : ""}</span>`;

function renderChips() {
  document.querySelectorAll("#tabs button").forEach(b =>
    b.classList.toggle("on", b.dataset.tab === view));
  const chip = $("#filterChip");
  if (filterFacet && filterValue != null) {
    chip.hidden = false;
    chip.innerHTML = `<span class="fcK">${esc(cap(filterFacet))}</span>${esc(filterValue)} ${icon("x")}`;
  } else {
    chip.hidden = true;
  }
  $("#sortBtn").innerHTML = `${SORTS[sortBy]} ${icon(sortDir === 1 ? "arrow-up" : "arrow-down")}`;
  $("#filterBtn").classList.toggle("on", !!filterFacet);
}

function selectView(v) {
  closeExpander();
  go(v === "albums" ? "" : v);
}
document.querySelectorAll("#tabs button").forEach(b => b.onclick = () => selectView(b.dataset.tab));

// ---------- mobile nav drawer ----------
// A left slide-out (mirror of the queue drawer) that absorbs the top bar's
// overflow on phones: view tabs, sort, filter, the library menu, and account.
// Library/account items just trigger the existing (hidden) header controls.
let navFacetOpen = null;
function buildNavDrawer() {
  const sec = (title, inner) => inner ? `<div class="navSec">${title ? `<div class="navSecT">${title}</div>` : ""}${inner}</div>` : "";
  const facetNames = { source: "Source", genre: "Genre", decade: "Decade", media: "Media", codec: "Codec", label: "Label", owner: "Owner" };

  const browse = [["albums", "Albums"], ["artists", "Artists"], ["tracks", "Tracks"], ["playlists", "Playlists"]]
    .map(([v, l]) => `<button class="navItem${view === v ? " on" : ""}" data-view="${v}">${l}</button>`).join("")
    + (view === "playlists" ? "" : `<div class="navSecT">Show</div>`
      + [["all", "Full library"], ["mine", "My library"]].map(([v, l]) => `<button class="navItem" data-scope="${v}">${l}${libScope === v ? check(true) : ""}</button>`).join(""));

  let sort = "", trkTop = "", trkCols = "";
  if (view === "tracks") {
    const n = (tracksData || []).length;
    trkTop = `<button class="navItem" data-trkshuffle="1">Shuffle all<span class="navN">${n ? n.toLocaleString() : ""}</span></button>`;
    sort = TRK_COLS.filter(c => trkVisible.has(c.key)).map(c =>
      `<button class="navItem" data-trksort="${c.key}">${esc(c.label === "#" ? "Track number" : c.label)}${trkSort.key === c.key ? check(true) : ""}</button>`).join("")
      + `<button class="navItem" data-trkdir="1">Direction<span class="navN">${trkSort.dir === 1 ? "Asc ↑" : "Desc ↓"}</span></button>`;
    const open = navFacetOpen === "__cols";
    trkCols = `<button class="navItem" data-trkcols="1">Shown fields<span class="navN">${open ? "▾" : "▸"}</span></button>`
      + (open ? `<div class="navSub">${TRK_COLS.map(c =>
          `<button class="navItem" data-trkcol="${c.key}">${esc(c.label === "#" ? "Track number" : c.label)}${trkVisible.has(c.key) ? check(true) : ""}</button>`).join("")}</div>` : "");
  }
  if (view !== "tracks") {
    sort = Object.entries(SORTS).map(([k, lbl]) =>
      `<button class="navItem" data-sort="${k}">${lbl}${sortBy === k ? check(true) : ""}</button>`).join("")
      + `<button class="navItem" data-dir="1">Direction<span class="navN">${sortDir === 1 ? "Asc ↑" : "Desc ↓"}</span></button>`;
  }

  let filter = "";
  if (view !== "tracks") {
    if (filterFacet) filter += `<button class="navItem on" data-clearfilter="1">Clear: ${esc(filterValue)}</button>`;
    filter += Object.keys(facetNames).map(f => {
      const counts = new Map();
      for (const r of releases) for (const v of FACETS[f](r)) counts.set(v, (counts.get(v) || 0) + 1);
      if (!counts.size) return "";
      const open = navFacetOpen === f;
      const vals = [...counts.keys()].sort((a, b) => a.localeCompare(b));
      return `<button class="navItem" data-facet="${f}">${facetNames[f]}<span class="navN">${open ? "▾" : "▸"}</span></button>`
        + (open ? `<div class="navSub">${vals.map(v =>
            `<button class="navItem${filterFacet === f && filterValue === v ? " on" : ""}" data-facet="${f}" data-value="${esc(v)}">${esc(v)}<span class="navN">${counts.get(v)}</span></button>`).join("")}</div>` : "");
    }).join("");
  }

  const lib = [["#partyMenuBtn", "Listening party"], ["#uploadBtn", "Upload"], ["#scan", "Rescan library"], ["#matchBtn", "Match library"], ["#batchBtn", "Analyze library"], ["#cdBtn", "CD"],
    ["#exportBtn", "Library export"], ["#variantsBtn", "Variants"], ["#settingsBtn", "Settings"]]
    .filter(([id]) => !$(id).hidden)
    .map(([id, l]) => `<button class="navItem" data-click="${id}">${l}</button>`).join("");

  let acct = `<button class="navItem" data-click="#switchBtn">Switch server</button>`;
  if (canChangePw) acct += `<button class="navItem" data-click="#pwBtn">Change password</button>`;
  acct += `<button class="navItem" data-click="#authBtn">Sign out<span class="navN">${esc(authUser)}</span></button>`;

  $("#navBody").innerHTML = sec("", browse) + sec("", trkTop) + sec("Sort", sort) + sec("Filter", filter) + sec("List", trkCols) + sec("Library", lib) + sec("Account", acct);
}
// A closed drawer is taken out of layout and out of the accessibility tree
// (parked off-screen it widened the page on phones and its buttons were still
// announced). It comes back a frame before the slide-in so that still animates.
function showDrawer(el) {
  clearTimeout(el._shut);
  el.classList.remove("shut");
  el.inert = false;
  void el.offsetWidth;
  el.classList.add("open");
}
function hideDrawer(el) {
  el.classList.remove("open");
  el.inert = true;
  clearTimeout(el._shut);
  el._shut = setTimeout(() => el.classList.add("shut"), 280);
}
function openNavDrawer() { buildNavDrawer(); showDrawer($("#navDrawer")); $("#navScrim").hidden = false; }
function closeNavDrawer() { hideDrawer($("#navDrawer")); $("#navScrim").hidden = true; }
$("#navBtn").onclick = () => $("#navDrawer").classList.contains("open") ? closeNavDrawer() : openNavDrawer();
$("#navClose").onclick = closeNavDrawer;
$("#navScrim").onclick = closeNavDrawer;
$("#navBody").addEventListener("click", e => {
  const b = e.target.closest(".navItem");
  if (!b) return;
  const d = b.dataset;
  if (d.view) { selectView(d.view); closeNavDrawer(); }
  else if (d.trkshuffle) { closeNavDrawer(); $("#trkShuffle").onclick(); }
  else if (d.trksort) { trkSort = { key: d.trksort, dir: trkSort.key === d.trksort ? trkSort.dir : 1 }; trkSaveSort(); renderTracksView(); buildNavDrawer(); }
  else if (d.trkdir) { trkSort.dir *= -1; trkSaveSort(); renderTracksView(); buildNavDrawer(); }
  else if (d.trkcols) { navFacetOpen = navFacetOpen === "__cols" ? null : "__cols"; buildNavDrawer(); }
  else if (d.trkcol) { trkToggleCol(d.trkcol); buildNavDrawer(); }
  else if (d.sort) { sortBy = d.sort; renderChips(); renderGrid(); buildNavDrawer(); }
  else if (d.dir) { sortDir = -sortDir; renderChips(); renderGrid(); buildNavDrawer(); }
  else if (d.clearfilter) { filterFacet = filterValue = null; renderChips(); renderGrid(); buildNavDrawer(); }
  else if (d.facet && b.hasAttribute("data-value")) { filterFacet = d.facet; filterValue = d.value; renderChips(); renderGrid(); buildNavDrawer(); }
  else if (d.facet) { navFacetOpen = navFacetOpen === d.facet ? null : d.facet; buildNavDrawer(); }
  else if (d.click) { closeNavDrawer(); $(d.click)?.click(); }
});

$("#filterChip").onclick = () => {
  filterFacet = filterValue = null;
  closeExpander();
  renderChips();
  renderGrid();
};

function closeMenus() {
  document.querySelectorAll("#appMenuDrop, .menu, .dd:not(.sub)").forEach(x => x.hidden = true);
}

function wireHeaderMenu(btnSel, menuSel, build) {
  $(btnSel).onclick = e => {
    e.stopPropagation();
    const m = $(menuSel);
    const was = m.hidden;
    closeMenus();
    if (was) { build(); m.hidden = false; }
  };
}

function buildFilterMenu() {
  const names = { source: "Source", genre: "Genre", decade: "Decade", media: "Media", codec: "Codec", label: "Label", owner: "Owner" };
  const facetRow = f => {
    const counts = new Map();
    for (const r of releases) for (const v of FACETS[f](r)) counts.set(v, (counts.get(v) || 0) + 1);
    const values = [...counts.keys()].sort((a, b) => a.localeCompare(b));
    return `<div class="ddRow hasSub">${check(filterFacet === f)}${names[f]}<span class="subArrow">${icon("chevron-right")}</span>
      <div class="dd sub ddScroll">
        ${values.map(v => `<button data-facet="${f}" data-value="${esc(v)}">${check(filterFacet === f && filterValue === v)}${esc(v)} <span class="ddN">${counts.get(v)}</span></button>`).join("")}
      </div></div>`;
  };
  $("#filterMenu").innerHTML =
    (filterFacet ? `<button data-clear="1">${check(false)}Clear filter</button>` : "") +
    Object.keys(names).map(facetRow).join("");
}

function buildSortMenu() {
  $("#sortMenu").innerHTML =
    Object.entries(SORTS).map(([k, lbl]) =>
      `<button data-sort="${k}">${check(sortBy === k)}${lbl}</button>`).join("") +
    `<div class="ddSep"></div>
     <button data-dir="1">${check(sortDir === 1)}Ascending</button>
     <button data-dir="-1">${check(sortDir === -1)}Descending</button>`;
}

wireHeaderMenu("#filterBtn", "#filterMenu", buildFilterMenu);
wireHeaderMenu("#sortBtn", "#sortMenu", buildSortMenu);

$("#filterMenu").addEventListener("click", e => {
  const t = e.target.closest("[data-facet],[data-clear]");
  if (!t) { e.stopPropagation(); return; }
  if (t.dataset.clear) { filterFacet = filterValue = null; }
  else { filterFacet = t.dataset.facet; filterValue = t.dataset.value; }
  closeExpander();
  renderChips();
  renderGrid();
});
$("#sortMenu").addEventListener("click", e => {
  const t = e.target.closest("[data-sort],[data-dir]");
  if (!t) { e.stopPropagation(); return; }
  if (t.dataset.sort) sortBy = t.dataset.sort;
  if (t.dataset.dir) sortDir = Number(t.dataset.dir);
  closeExpander();
  renderChips();
  renderGrid();
});

let searchTimer = null;
$("#searchClear").onclick = () => {
  const s = $("#search");
  s.value = "";
  s.focus();
  s.dispatchEvent(new Event("input", { bubbles: true }));
};
$("#search").addEventListener("input", e => {
  query = e.target.value;
  $("#searchClear").hidden = !query;
  clearTimeout(searchTimer);
  searchTimer = setTimeout(async () => {
    if (view === "tracks") { renderTracksView(); return; } // tracks filter is client-side
    closeExpander();
    const q = query.trim();
    if (!q) {
      searchIds = null;
    } else {
      const ids = await (await fetch(`/api/search?q=${encodeURIComponent(q)}`)).json();
      searchIds = new Set(ids);
    }
    renderChips();
    renderGrid();
  }, 250);
});

// Hamburger menus close on any outside click.
document.addEventListener("click", () => closeMenus());
$("#appMenu").onclick = e => {
  e.stopPropagation();
  const d = $("#appMenuDrop");
  const was = d.hidden;
  closeMenus();
  d.hidden = !was;
};

$("#scan").onclick = async () => {
  await fetch("/api/scan", { method: "POST" });
  pollScan();
};

let scanTimer = null;
async function pollScan() {
  clearTimeout(scanTimer);
  const st = await (await fetch("/api/scan/status")).json();
  const el = $("#scanStatus");
  if (st.running) {
    el.textContent = st.total ? `${st.phase} ${st.done}/${st.total}` : st.phase;
    scanTimer = setTimeout(pollScan, 800);
  } else {
    el.textContent = st.error ? `scan error: ${st.error}` : "";
    loadReleases();
  }
}

// ---------- grid ----------

function letterOf(r) {
  const s = sortBy === "album" ? keyAlbum(r) : keyArtist(r);
  const c = (s[0] || "#").toUpperCase();
  return /[A-Z]/.test(c) ? c : "#";
}

function buildRail(rels) {
  const rail = $("#rail");
  rail.innerHTML = "";
  if (sortBy !== "artist" && sortBy !== "album") return; // letters need an alphabetical sort
  for (const L of [...new Set(rels.map(letterOf))]) {
    const b = document.createElement("button");
    b.textContent = L;
    b.onclick = () => {
      grid.querySelector(`[data-letter="${CSS.escape(L)}"]`)
        ?.scrollIntoView({ behavior: "smooth", block: "start" });
    };
    rail.appendChild(b);
  }
}

function renderGrid() {
  grid.innerHTML = "";
  const rels = visibleReleases();
  const groupCounts = new Map();
  for (const r of releases) if (r.groupId) groupCounts.set(r.groupId, (groupCounts.get(r.groupId) || 0) + 1);
  buildRail(rels);
  if (!rels.length) {
    const d = document.createElement("div");
    d.className = "empty";
    d.textContent = releases.length ? "No matches." : "Library is empty (a scan may still be running).";
    grid.appendChild(d);
    return;
  }
  // Tiles ask for art at the width they're actually drawn (one grid column).
  const tilePx = Math.ceil(parseFloat(getComputedStyle(grid).gridTemplateColumns) || 220);
  let lastHead = null;
  for (const r of rels) {
    if (view === "artists") {
      const head = r.isVarious ? "Various Artists" : r.albumArtist;
      if (head !== lastHead) {
        lastHead = head;
        const h = document.createElement(r.isVarious ? "div" : "a");
        h.className = "ghead";
        h.textContent = head;
        h.dataset.letter = letterOf(r);
        if (!r.isVarious) h.href = `#artist/${encodeURIComponent(head)}`;
        grid.appendChild(h);
      }
    }
    const t = document.createElement("div");
    t.className = "tile";
    t.dataset.id = r.id;
    if (view !== "artists") t.dataset.letter = letterOf(r);
    t.innerHTML = `
      <div class="cover">${r.hasArt
        ? `<img loading="lazy" src="${artURL(r.id, tilePx)}" alt="">`
        : `<div class="noart">♫</div>`}</div>
      <a class="t1" href="#album/${r.id}"><span class="mq"></span></a>
      <div class="t2"><a class="t2a" href="#artist/${encodeURIComponent(r.albumArtist)}"><span class="mq"></span></a><span class="t2y"></span></div>`;
    // Real links (the router picks them up), so they can be tabbed to, opened
    // in a new tab, and are announced as links.
    t.querySelector(".t1 .mq").textContent = r.album;
    t.querySelector(".t1").title = otherName(r.album, r.albumOriginal, r.albumTranslated);
    t.querySelector(".t1").onclick = e => { e.stopPropagation(); };
    t.querySelector(".t2a .mq").textContent = r.albumArtist;
    t.querySelector(".t2a").title = otherName(r.albumArtist, r.albumArtistOriginal, r.albumArtistTranslated);
    t.querySelector(".t2a").onclick = e => { e.stopPropagation(); };
    // The cover itself opens the shelf: a button for keyboards and screen readers.
    const cover = t.querySelector(".cover");
    cover.tabIndex = 0;
    cover.setAttribute("role", "button");
    cover.setAttribute("aria-label", `${r.album}, ${r.albumArtist}. Show tracks`);
    cover.onkeydown = e => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); toggleExpander(t, r); } };
    t.querySelector(".t2y").textContent = r.year || "";
    const vn = r.groupId ? groupCounts.get(r.groupId) : 0;
    if (vn > 1) {
      const b = document.createElement("span");
      b.className = "varBadge";
      b.innerHTML = `${icon("layers")}${vn}`;
      b.title = `${vn} versions`;
      t.querySelector(".cover").appendChild(b);
    }
    t.onclick = () => toggleExpander(t, r);
    t.oncontextmenu = async e => {
      e.preventDefault();
      const rel = await (await fetch(`/api/releases/${r.id}`)).json();
      openContextMenu(e.clientX, e.clientY, releaseToEntries(rel), {
        album: () => openAlbumView(r.id),
        artist: () => gotoArtist(r.albumArtist),
        save: { kind: "album", id: r.id },
      }, linkFor("album", r.id));
    };
    t.querySelector(".t2a").oncontextmenu = e => {
      e.preventDefault();
      e.stopPropagation();
      openContextMenu(e.clientX, e.clientY, [], { artist: () => gotoArtist(r.albumArtist), save: { kind: "artist", name: r.albumArtist } }, linkFor("artist", r.albumArtist));
    };
    grid.appendChild(t);
  }
}

// A name tagged in two forms (original and translated) is shown in the form
// this account chose; the other one is the tooltip. Returns "" if there is
// only one form.
function otherName(shown, original, translated) {
  if (!original || !translated || original === translated) return "";
  return shown === original ? translated : original;
}
// A track's number as tagged: "11a" where it carries a letter.
const trackNoOf = t => t.trackLabel || t.trackNo || "";
// ...and its place in the order: 11, 11a, 11b, 12.
const trackOrder = t => (t.trackNo || 0) * 100 + (t.trackLabel ? Math.min(99, parseInt(t.trackLabel.replace(/^\d+/, ""), 36) - 9 || 0) : 0);

// ---------- tracks view (flat, column-configurable detailed list) ----------
// Every selectable column is a row here ("all metadata"). `w` is the default
// px width (resizable; table-layout:fixed). `cmp` sorts, `get` displays.
const TRK_COLS = [
  { key: "trackNo",         label: "#",               num: true, w: 46,  get: r => trackNoOf(r),                    cmp: r => (r.disc || 0) * 1000000 + trackOrder(r) },
  { key: "title",           label: "Title",                      w: 260, get: r => r.title,                         cmp: r => r.sortTitle || (r.title || "").toLowerCase() },
  { key: "artist",          label: "Artist",                     w: 180, get: r => r.artist || r.albumArtist,       cmp: r => r.sortArtist || r.sortAlbumArtist || (r.artist || r.albumArtist || "").toLowerCase() },
  { key: "album",           label: "Album",                      w: 220, get: r => r.album,                         cmp: r => r.sortAlbum || (r.album || "").toLowerCase() },
  { key: "albumArtist",     label: "Album Artist",               w: 180, get: r => r.albumArtist,                   cmp: r => r.sortAlbumArtist || (r.albumArtist || "").toLowerCase() },
  { key: "albumArtistSort", label: "Album Artist (sort)",        w: 180, get: r => r.albumArtistSort,               cmp: r => (r.albumArtistSort || "").toLowerCase() },
  { key: "year",            label: "Year",            num: true, w: 56,  get: r => r.year || "",                    cmp: r => r.year || 0 },
  { key: "genre",           label: "Genre",                      w: 150, get: r => r.genre,                         cmp: r => (r.genre || "").toLowerCase() },
  { key: "duration",        label: "Length",          num: true, w: 66,  get: r => fmtDur(r.durationMs),            cmp: r => r.durationMs || 0 },
  { key: "codec",           label: "Codec",                      w: 72,  get: r => (r.codec || "").toUpperCase(),   cmp: r => (r.codec || "").toLowerCase() },
  { key: "format",          label: "Format",                     w: 110, get: r => trkFormat(r),                    cmp: r => (r.sampleRate || 0) * 100 + (r.bits || 0) },
  { key: "sampleRate",      label: "Sample Rate",     num: true, w: 96,  get: r => r.sampleRate ? (r.sampleRate / 1000) + " kHz" : "", cmp: r => r.sampleRate || 0 },
  { key: "bits",            label: "Bit Depth",       num: true, w: 84,  get: r => r.bits ? r.bits + "-bit" : "",   cmp: r => r.bits || 0 },
  { key: "bitrate",         label: "Bitrate",         num: true, w: 86,  get: r => trkBitrate(r),                   cmp: r => trkBitrateVal(r) },
  { key: "channels",        label: "Channels",        num: true, w: 84,  get: r => trkChannels(r.channels),         cmp: r => r.channels || 0 },
  { key: "disc",            label: "Disc",            num: true, w: 54,  get: r => r.disc || "",                    cmp: r => r.disc || 0 },
  { key: "size",            label: "Size",            num: true, w: 84,  get: r => trkSize(r.size),                 cmp: r => r.size || 0 },
  { key: "media",           label: "Media",                      w: 92,  get: r => r.media,                         cmp: r => (r.media || "").toLowerCase() },
  { key: "label",           label: "Label",                      w: 150, get: r => r.label,                         cmp: r => (r.label || "").toLowerCase() },
  { key: "source",          label: "Source",                     w: 100, get: r => r.source,                        cmp: r => (r.source || "").toLowerCase() },
  { key: "various",         label: "Various",                    w: 70,  get: r => r.isVarious ? "Yes" : "",        cmp: r => r.isVarious ? 1 : 0 },
  { key: "discogsId",       label: "Discogs ID",                 w: 100, get: r => r.discogsId,                     cmp: r => (r.discogsId || "").toLowerCase() },
  { key: "mbid",            label: "MusicBrainz ID",             w: 250, get: r => r.mbid,                          cmp: r => (r.mbid || "").toLowerCase() },
];
const TRK_COL_BY = Object.fromEntries(TRK_COLS.map(c => [c.key, c]));
const TRK_DEFAULT = ["trackNo", "title", "artist", "album", "year", "duration"];
const TRK_ADDW = 38; // the trailing +queue action column

function trkFormat(r) {
  const khz = r.sampleRate ? r.sampleRate / 1000 : 0;
  const k = khz ? (Number.isInteger(khz) ? khz : khz.toFixed(1)) + "k" : "";
  return [k, r.bits ? r.bits + "-bit" : ""].filter(Boolean).join(" / ");
}
function trkSize(b) {
  if (!b) return "";
  const mb = b / 1048576;
  return mb >= 1000 ? (mb / 1024).toFixed(2) + " GB" : mb.toFixed(1) + " MB";
}
function trkChannels(n) { return n === 1 ? "Mono" : n === 2 ? "Stereo" : n ? n + " ch" : ""; }
function trkBitrateVal(r) { return (r.size && r.durationMs) ? Math.round(r.size * 8 / (r.durationMs / 1000) / 1000) : 0; }
function trkBitrate(r) { const v = trkBitrateVal(r); return v ? v + " kbps" : ""; }

let tracksData = null, trkShown = [];
let trkVisible = new Set(trkLoadCols());
let trkSort = trkLoadSort();
let trkWidths = trkLoadWidths();

function trkLoadCols() {
  try { const a = JSON.parse(localStorage.getItem("polycarbonate.trkCols")); if (Array.isArray(a)) { const v = a.filter(k => TRK_COL_BY[k]); if (v.length) return v; } } catch {}
  return TRK_DEFAULT.slice();
}
function trkSaveCols() { try { localStorage.setItem("polycarbonate.trkCols", JSON.stringify([...trkVisible])); } catch {} }
function trkLoadSort() {
  try { const s = JSON.parse(localStorage.getItem("polycarbonate.trkSort")); if (s && TRK_COL_BY[s.key]) return { key: s.key, dir: s.dir === -1 ? -1 : 1 }; } catch {}
  return { key: "artist", dir: 1 };
}
function trkSaveSort() { try { localStorage.setItem("polycarbonate.trkSort", JSON.stringify(trkSort)); } catch {} }
function trkLoadWidths() { try { const w = JSON.parse(localStorage.getItem("polycarbonate.trkWidths")); if (w && typeof w === "object") return w; } catch {} return {}; }
function trkSaveWidths() { try { localStorage.setItem("polycarbonate.trkWidths", JSON.stringify(trkWidths)); } catch {} }
function trkColW(c) { return Math.max(40, trkWidths[c.key] || c.w || 100); }

// A player queue entry from a flat track row (mirrors srcEntry for a lib track).
function trkEntry(r) {
  return {
    kind: "lib", tid: r.id, title: r.title, artist: r.artist || r.albumArtist,
    titleOriginal: r.titleOriginal, titleTranslated: r.titleTranslated,
    album: r.album, albumArtist: r.albumArtist, year: r.year,
    durationMs: r.durationMs, sampleRate: r.sampleRate, codec: r.codec, bits: r.bits,
    art: r.hasArt ? artURL(r.releaseId, 64) : "", artFallbacks: [], releaseId: r.releaseId, hasArt: r.hasArt,
  };
}

async function ensureTracks() {
  if (!tracksData) {
    $("#trkCount").textContent = "";
    $("#tracksView").classList.add("loading");
    try { tracksData = await (await fetch("/api/tracks")).json(); }
    catch { $("#trkCount").textContent = "Couldn't load tracks."; return; }
    finally { $("#tracksView").classList.remove("loading"); }
    $("#tracksView").classList.add("fresh"); setTimeout(() => $("#tracksView").classList.remove("fresh"), 500);
  }
  renderTracksView();
  if (trkReveal) { trkReveal = false; trkRevealSelected(); }
}

// On arriving at the Tracks tab, bring the selected track (chosen here or on
// an album) into the middle of the screen. Only the rows near the viewport
// exist, so this scrolls by arithmetic and lets the window fill in.
let trkReveal = false;
let trkRevealedId = null; // the selection the list was last brought to (or made in)
function trkRevealSelected() {
  if (trkSelId == null || view !== "tracks") return;
  trkRevealedId = trkSelId;
  const i = trkShown.findIndex(r => r.id === trkSelId);
  if (i < 0) return; // filtered out of the list as it stands
  const rowH = trkWin.rowH || (trkWin.phone ? 54 : 23);
  const listTop = $("#trkBody").getBoundingClientRect().top + scrollY;
  scrollTo({ top: Math.max(0, listTop + i * rowH - innerHeight / 2 + rowH / 2) });
  trkRenderWindow(true);
}

function renderTracksView() {
  const cols = TRK_COLS.filter(c => trkVisible.has(c.key));
  let rows = tracksData || [];
  if (libScope === "mine") rows = rows.filter(trackIsMine);
  const q = query.trim().toLowerCase();
  if (q) rows = rows.filter(r => (r.title + " " + (r.artist || r.albumArtist) + " " + r.album).toLowerCase().includes(q));
  const col = TRK_COL_BY[trkSort.key] || TRK_COL_BY.title;
  rows = [...rows].sort((a, b) => {
    const av = col.cmp(a), bv = col.cmp(b);
    const c = typeof av === "number" ? av - bv : String(av).localeCompare(String(bv));
    return c * trkSort.dir
      || (a.sortAlbumArtist || a.albumArtist || "").localeCompare(b.sortAlbumArtist || b.albumArtist || "")
      || (a.year - b.year) || (a.disc - b.disc) || (trackOrder(a) - trackOrder(b));
  });
  trkShown = rows;
  $("#trkCount").textContent = `${rows.length.toLocaleString()} track${rows.length !== 1 ? "s" : ""}`;

  const phone = isPhone();
  $("#trkTable").classList.toggle("phone", phone);
  // Fixed table layout takes column widths from the header cells; the phone
  // list has no header, so it gets explicit columns instead.
  $("#trkColGroup").innerHTML = phone
    ? `<col>${trkVisible.has("duration") ? `<col style="width:52px">` : ""}<col style="width:48px">` : "";
  $("#trkHead").innerHTML = phone ? "" : cols.map(c =>
    `<th data-col="${c.key}" class="${c.num ? "num" : ""}" style="width:${trkColW(c)}px">` +
    `<span class="thL">${esc(c.label)}</span>` +
    (trkSort.key === c.key ? `<span class="sCar">${trkSort.dir === 1 ? "▲" : "▼"}</span>` : "") +
    `<span class="rzH" title="Drag to resize"></span></th>`
  ).join("") + `<th class="trkAddCol"></th><th class="trkFill"></th>`;
  trkWin = { start: -1, end: -1, rowH: trkWin.phone === phone ? trkWin.rowH : 0, phone };
  trkRenderWindow(true);
}

// Only the rows near the viewport exist in the page (plus spacer rows that hold
// the scroll height), so the list costs the same at 5,000 tracks or 500,000.
let trkWin = { start: -1, end: -1, rowH: 0, phone: false };
let trkSelId = null;
function trkRowHTML(r, i, cols, phone) {
  const cls = `${i % 2 ? "" : "z"}${r.id === trkSelId ? " sel" : ""}`;
  const add = `<td class="trkAddCol"><button class="trkAdd" title="Add to queue" aria-label="Add to queue"></button></td>`;
  if (phone) {
    // Two-line rows: title, then the other shown fields; length and +queue right.
    const sub = cols.filter(c => !["title", "trackNo", "duration"].includes(c.key));
    return `<tr class="${cls}" data-ti="${i}" data-tid="${r.id}"><td class="trkM"><div class="trkM1">${esc(r.title || "")}</div><div class="trkM2">${
      sub.map(c => { const v = c.get(r); return v ? `<span class="mPart">${esc(String(v))}</span>` : ""; }).join("")
    }</div></td>${trkVisible.has("duration") ? `<td class="num trkDur">${fmtDur(r.durationMs)}</td>` : ""}${add}</tr>`;
  }
  return `<tr class="${cls}" data-ti="${i}" data-tid="${r.id}">${
    cols.map(c => `<td class="${c.num ? "num" : ""}">${esc(String(c.get(r) ?? ""))}</td>`).join("")}${add}<td class="trkFill"></td></tr>`;
}
function trkRenderWindow(force) {
  if (view !== "tracks" || $("#tracksView").hidden) return;
  const body = $("#trkBody"), n = trkShown.length, phone = trkWin.phone;
  const rowH = trkWin.rowH || (phone ? 54 : 23);
  const top = body.getBoundingClientRect().top; // where the list starts, relative to the viewport
  const firstVisible = Math.max(0, Math.floor(-top / rowH));
  const visible = Math.ceil(innerHeight / rowH);
  // Re-render only when scrolling gets within a screenful of the rendered edge.
  // Keep several screens rendered either side and refill well before the edge,
  // so a fast flick rarely outruns the rows (spacers are striped like rows for
  // the moments it does).
  if (!force && trkWin.start >= 0 &&
      (firstVisible - trkWin.start >= visible * 3 || trkWin.start === 0) &&
      (trkWin.end - (firstVisible + visible) >= visible * 3 || trkWin.end === n)) return;
  const start = Math.max(0, firstVisible - visible * 6), end = Math.min(n, firstVisible + visible * 7);
  body.style.setProperty("--trkRowH", rowH + "px");
  const cols = TRK_COLS.filter(c => trkVisible.has(c.key));
  // Spacer cells span exactly the real columns (an over-wide colspan would
  // invent extra columns in a fixed-layout table and squeeze the real ones).
  const span = phone ? (trkVisible.has("duration") ? 3 : 2) : cols.length + 2;
  const pad = h => (h > 0 ? `<tr class="trkPad" aria-hidden="true" style="height:${h}px"><td colspan="${span}"></td></tr>` : "");
  let html = pad(start * rowH);
  for (let i = start; i < end; i++) html += trkRowHTML(trkShown[i], i, cols, phone);
  body.innerHTML = html + pad((n - end) * rowH);
  trkWin.start = start;
  trkWin.end = end;
  if (!trkWin.rowH) {
    // Measure a real row once; if the guess was off, lay out again with the truth.
    const h = body.querySelector("tr[data-ti]")?.getBoundingClientRect().height;
    if (h) { trkWin.rowH = h; if (Math.abs(h - rowH) > 0.5) return trkRenderWindow(true); }
  }
  markPlaying();
}
addEventListener("scroll", () => trkRenderWindow(false), { passive: true });
addEventListener("resize", () => trkRenderWindow(true));

function trkRenderColsMenu() {
  $("#trkColsMenu").innerHTML = TRK_COLS.map(c =>
    `<button data-col="${c.key}">${check(trkVisible.has(c.key))}${esc(c.label)}</button>`).join("");
}
function trkOpenColsMenu(x, y) {
  trkRenderColsMenu();
  const m = $("#trkColsMenu");
  m.hidden = false;
  const w = m.offsetWidth, h = m.offsetHeight;
  m.style.left = Math.min(x, innerWidth - w - 8) + "px";
  m.style.top = Math.min(y, innerHeight - h - 8) + "px";
}

// Layout geometry tracks the (responsive) header + footer heights: --footerH also
// positions the phone bottom sheets and the toast, so it's kept current always.
function fitTrkSticky() {
  document.documentElement.style.setProperty("--hdrH", (document.querySelector("header")?.offsetHeight || 52) + "px");
  document.documentElement.style.setProperty("--footerH", (document.querySelector("footer")?.offsetHeight || 56) + "px");
}
addEventListener("resize", fitTrkSticky);
if (window.ResizeObserver) {
  const ro = new ResizeObserver(fitTrkSticky);
  ro.observe(document.querySelector("footer"));
  ro.observe(document.querySelector("header"));
}
fitTrkSticky();
// Crossing the phone breakpoint swaps the tracks table <-> two-line list.
phoneMQ.addEventListener("change", () => { if (view === "tracks" && tracksData) renderTracksView(); });

function trkToggleCol(k) {
  if (trkVisible.has(k)) { if (trkVisible.size > 1) trkVisible.delete(k); } else trkVisible.add(k);
  trkSaveCols();
  renderTracksView();
}
// Play from the tracks list: a filtered (search) list queues just that track;
// the full list queues everything from that point.
function trkPlayAt(i) {
  if (query.trim()) setQueue([trkEntry(trkShown[i])], 0);
  else setQueue(trkShown.map(trkEntry), i);
}

$("#trkShuffle").onclick = () => {
  const entries = (tracksData || []).map(trkEntry);
  if (!entries.length) return;
  for (let i = entries.length - 1; i > 0; i--) { const j = Math.floor(Math.random() * (i + 1)); [entries[i], entries[j]] = [entries[j], entries[i]]; }
  setQueue(entries, 0);
  showToast(`Shuffling ${entries.length.toLocaleString()} tracks.`);
};

// Column resize: drag the handle on a header's right edge.
let trkSuppressSort = false;
$("#trkHead").addEventListener("pointerdown", e => {
  const h = e.target.closest(".rzH");
  if (!h) return;
  e.preventDefault();
  const th = h.closest("th[data-col]");
  const key = th.dataset.col, startX = e.clientX, startW = th.getBoundingClientRect().width;
  let moved = false;
  const onMove = ev => {
    moved = true;
    const w = Math.max(40, Math.round(startW + (ev.clientX - startX)));
    trkWidths[key] = w;
    th.style.width = w + "px";
  };
  const onUp = () => {
    document.removeEventListener("pointermove", onMove);
    document.removeEventListener("pointerup", onUp);
    document.body.style.userSelect = "";
    if (moved) { trkSaveWidths(); trkSuppressSort = true; } // don't let the trailing click sort
  };
  document.body.style.userSelect = "none";
  document.addEventListener("pointermove", onMove);
  document.addEventListener("pointerup", onUp);
});
$("#trkHead").addEventListener("click", e => {
  if (trkSuppressSort) { trkSuppressSort = false; return; }
  if (e.target.closest(".rzH")) return;
  const th = e.target.closest("th[data-col]");
  if (!th) return;
  const k = th.dataset.col;
  if (trkSort.key === k) trkSort.dir *= -1; else { trkSort.key = k; trkSort.dir = 1; }
  trkSaveSort();
  renderTracksView();
});
// Right-click a header to pick visible columns (no separate Columns button).
$("#trkHead").addEventListener("contextmenu", e => { e.preventDefault(); trkOpenColsMenu(e.clientX, e.clientY); });
$("#trkColsMenu").addEventListener("click", e => {
  const b = e.target.closest("[data-col]");
  e.stopPropagation();
  if (!b) return;
  trkToggleCol(b.dataset.col);
  trkRenderColsMenu();
});
$("#trkBody").addEventListener("click", e => {
  const tr = e.target.closest("tr[data-ti]");
  if (!tr) return;
  const r = trkShown[Number(tr.dataset.ti)];
  if (!r) return;
  if (e.target.closest(".trkAdd")) { enqueue([trkEntry(r)]); showToast("Added to queue."); return; }
  $("#trkBody").querySelectorAll("tr.sel").forEach(x => x.classList.remove("sel"));
  tr.classList.add("sel");
  trkSelId = trkRevealedId = r.id;
  if (isTouch()) trkPlayAt(Number(tr.dataset.ti)); // no double-click on touch: a tap plays
});
$("#trkBody").addEventListener("dblclick", e => {
  const tr = e.target.closest("tr[data-ti]");
  if (!tr) return;
  if (isTouch()) return; // the tap already played it
  trkPlayAt(Number(tr.dataset.ti));
});
$("#trkBody").addEventListener("contextmenu", e => {
  const tr = e.target.closest("tr[data-ti]");
  if (!tr) return;
  e.preventDefault();
  const r = trkShown[Number(tr.dataset.ti)];
  openContextMenu(e.clientX, e.clientY, [trkEntry(r)], {
    album: () => openAlbumView(r.releaseId),
    artist: () => gotoArtist(r.albumArtist),
  }, linkFor("song", r.releaseId, r.id));
});

// Show the grid or the tracks table for the active top-level tab.
function switchMainView() {
  const tracks = view === "tracks", lists = view === "playlists";
  $("#grid").hidden = tracks || lists;
  $("#tracksView").hidden = !tracks;
  $("#playlistsView").hidden = !lists;
  $("#rail").hidden = tracks || lists;
  $("#sortBtn").closest(".menuWrap").hidden = tracks || lists;
  $("#filterBtn").closest(".menuWrap").hidden = tracks || lists;
  $("#trkShuffle").hidden = !tracks;
  $("#trkCount").hidden = !tracks;
  if (tracks) { fitTrkSticky(); trkReveal = true; ensureTracks(); } else if (lists) renderPlaylists(); else { renderGrid(); }
  const shown = tracks ? $("#tracksView") : lists ? $("#playlistsView") : grid;
  shown.classList.remove("tabIn"); void shown.offsetWidth; shown.classList.add("tabIn");
}

// ---------- expander ----------

function closeExpander(animate) {
  const exp = $("#expander");
  document.querySelectorAll(".tile.open").forEach(t => t.classList.remove("open"));
  openId = null;
  if (!exp) return;
  const clip = exp.querySelector(".expClip");
  if (!animate || !clip) { exp.remove(); return; }
  // Re-clip (overflow was opened for the ☰ menu), then fold the row 1fr -> 0fr
  // and fade the shell; remove once the row finishes collapsing.
  const inner = exp.querySelector(".expInner");
  if (inner) inner.style.overflow = "hidden";
  exp.classList.remove("open");
  let removed = false;
  const done = () => { if (!removed) { removed = true; exp.remove(); } };
  clip.addEventListener("transitionend", e => { if (e.propertyName === "grid-template-rows") done(); });
  setTimeout(done, 450); // fallback if transitionend doesn't fire
}

async function toggleExpander(tile, rel) {
  if (openId === rel.id) { closeExpander(true); return; }
  closeExpander();
  openId = rel.id;
  tile.classList.add("open");

  // Find the last tile sharing this visual row; insert the shelf after it.
  const tiles = [...grid.querySelectorAll(".tile")];
  const top = tile.offsetTop;
  let last = tile;
  for (let i = tiles.indexOf(tile) + 1; i < tiles.length && tiles[i].offsetTop === top; i++) {
    last = tiles[i];
  }

  const exp = document.createElement("div");
  exp.id = "expander";
  exp.innerHTML = `
    <div class="arrow"></div>
    <div class="expClip">
      <div class="expInner">
        <div class="expBody">
          <img class="bigart" src="${rel.hasArt ? artURL(rel.id, isPhone() ? innerWidth : 300) : ""}" alt="">
          <div class="info">
            <h2></h2>
            <div class="sub"></div>
            <div class="meta"></div>
            <div class="actions">
              <div class="menuWrap">
                <button class="act" data-act="menu" title="Album actions">${icon("menu")}</button>
                <div class="menu" hidden></div>
              </div>
            </div>
            <div class="tracks">Loading…</div>
          </div>
        </div>
      </div>
    </div>`;
  // The album menu (same as the album/artist pages) is wired once the full
  // release (with its tracklist for enqueueing) has loaded, in renderTracks.
  exp.querySelector("h2").textContent = rel.album;
  exp.querySelector("h2").onclick = e => { e.stopPropagation(); openAlbumView(rel.id); };
  exp.querySelector(".sub").textContent = rel.albumArtist;
  exp.querySelector(".sub").onclick = e => { e.stopPropagation(); gotoArtist(rel.albumArtist); };
  wireArtistCtx(exp.querySelector(".sub"), () => rel.albumArtist);

  // Inserted collapsed (CSS: .expClip is 0fr, #expander opacity 0) so nothing
  // shows at full size before the tracklist is in.
  last.after(exp);

  // Point the arrow at the clicked tile.
  exp.querySelector(".arrow").style.left = `${tile.offsetLeft + tile.offsetWidth / 2 - exp.offsetLeft - 9}px`;

  // Default colors until the artwork palette resolves.
  applyColors(exp, { bg: "#2b2d31", fg: "#e3e5e8", dim: "#9a9da3" });
  if (rel.hasArt) {
    paletteFromImage(artURL(rel.id, 96)).then(p => p && applyColors(exp, p)).catch(() => {});
  }

  // Load the tracklist BEFORE unfolding so there's no post-load jump.
  try {
    const full = await (await fetch(`/api/releases/${rel.id}`)).json();
    if (openId !== rel.id) return; // closed or superseded while loading
    renderTracks(exp, full);
  } catch { return; }

  // Unfold via the clip row 0fr -> 1fr (clips the body cleanly; fixed-size art
  // is cropped, never resized). When the row finishes, un-clip so the album ☰
  // menu can escape, and scroll the shelf into view.
  const clip = exp.querySelector(".expClip");
  clip.addEventListener("transitionend", function unfolded(e) {
    if (e.propertyName !== "grid-template-rows") return;
    clip.removeEventListener("transitionend", unfolded);
    exp.querySelector(".expInner").style.overflow = "visible";
    const fits = exp.offsetHeight < window.innerHeight - 170;
    exp.scrollIntoView({ behavior: "smooth", block: fits ? "center" : "start" });
  });
  requestAnimationFrame(() => exp.classList.add("open"));
}

function renderTracks(exp, rel) {
  // Same album menu as the album/artist pages, now that tracks are available.
  buildAlbumMenu(rel, exp.querySelector('[data-act="menu"]'), exp.querySelector(".menu"));
  const codecs = [...new Set(rel.tracks.map(fmtCodec).filter(Boolean))];
  exp.querySelector(".meta").innerHTML = sepSpans([
    rel.year || "",
    `${rel.tracks.length} tracks`,
    fmtDur(rel.totalMs),
    codecs.join(", "),
    rel.source,
  ]);

  const box = exp.querySelector(".tracks");
  box.innerHTML = "";
  const multiDisc = new Set(rel.tracks.map(t => t.disc)).size > 1;
  let lastDisc = null;
  for (const t of rel.tracks) {
    if (multiDisc && t.disc !== lastDisc) {
      lastDisc = t.disc;
      const h = document.createElement("div");
      h.className = "discHead";
      h.textContent = `Disc ${t.disc || "?"}`;
      box.appendChild(h);
    }
    const row = document.createElement("div");
    row.className = "trk";
    row.dataset.trackId = t.id;
    row.innerHTML = `<span class="no"></span><span class="nm"><span class="mq"></span></span><span class="trkBy"></span><span class="du"></span>`;
    row.querySelector(".no").textContent = trackNoOf(t);
    row.querySelector(".nm .mq").textContent = t.title;
    row.querySelector(".nm").title = otherName(t.title, t.titleOriginal, t.titleTranslated);
    if (t.artist && t.artist !== rel.albumArtist) {
      row.querySelector(".trkBy").textContent = t.artist;
    }
    row.querySelector(".du").textContent = fmtDur(t.durationMs);
    const play = () => playQueue(rel, rel.tracks.indexOf(t));
    row.onclick = e => {
      e.stopPropagation();
      selectTrack(row, box);
      if (isTouch()) play(); // no double-click on touch: a tap plays
    };
    row.ondblclick = e => { e.stopPropagation(); if (!isTouch()) play(); };
    row.oncontextmenu = e => {
      e.preventDefault();
      openContextMenu(e.clientX, e.clientY, [srcEntry(rel, t)], {
        album: () => openAlbumView(rel.id),
        artist: () => gotoArtist(rel.albumArtist),
      }, linkFor("song", rel.id, t.id));
    };
    box.appendChild(row);
  }
  markPlaying();
}

function applyColors(exp, p) {
  exp.style.background = p.bg;
  exp.style.color = p.fg;
  exp.querySelectorAll(".sub, .meta").forEach(e => e.style.color = p.dim);
}

// ---------- artwork palette (iTunes-11-ish) ----------
// Background = dominant edge cluster. Accent = the most saturated, populous
// cluster whose hue sits far from the background's (near-complementary wins).
// Text colors are then pushed to a guaranteed WCAG contrast by adjusting
// lightness while keeping the hue: vivid but always readable.

function paletteFromImage(src) {
  return new Promise((resolve, reject) => {
    const img = new Image();
    img.crossOrigin = "anonymous";
    img.onload = () => {
      const N = 48;
      const cv = document.createElement("canvas");
      cv.width = cv.height = N;
      const cx = cv.getContext("2d", { willReadFrequently: true });
      cx.drawImage(img, 0, 0, N, N);
      let data;
      try { data = cx.getImageData(0, 0, N, N).data; } catch { return resolve(null); }

      const buckets = new Map(); // 12-bit color key -> accumulator
      for (let y = 0; y < N; y++) for (let x = 0; x < N; x++) {
        const i = (y * N + x) * 4;
        const r = data[i], g = data[i + 1], b = data[i + 2];
        const key = (r >> 4) << 8 | (g >> 4) << 4 | (b >> 4);
        let e = buckets.get(key);
        if (!e) buckets.set(key, e = { n: 0, r: 0, g: 0, b: 0, edge: 0 });
        e.n++; e.r += r; e.g += g; e.b += b;
        if (x === 0 || y === 0 || x === N - 1 || y === N - 1) e.edge++;
      }
      const cs = [...buckets.values()].map(e => ({
        n: e.n, edge: e.edge,
        r: e.r / e.n | 0, g: e.g / e.n | 0, b: e.b / e.n | 0,
      }));
      cs.sort((a, b) => b.edge - a.edge || b.n - a.n);
      const bg = cs[0];
      const [bh, bs] = rgb2hsl(bg);
      const minN = N * N * 0.004; // ignore sub-0.4% noise clusters

      let accent = null, best = -1;
      for (const c of cs) {
        if (c === bg || c.n < minN) continue;
        const [h, s, l] = rgb2hsl(c);
        if (l < 0.04 || l > 0.97) continue; // near black/white: not an accent
        let hueDist = 90; // neutral when either side is achromatic
        if (s > 0.12 && bs > 0.12) {
          hueDist = Math.abs(h - bh);
          if (hueDist > 180) hueDist = 360 - hueDist;
        } else if (s > 0.12) {
          hueDist = 140; // colorful accent on gray/black bg: strong
        }
        const sc = Math.pow(c.n, 0.7) * Math.pow(0.15 + s, 1.6) * (0.35 + hueDist / 180);
        if (sc > best) { best = sc; accent = c; }
      }
      if (!accent) {
        accent = relLum(bg) > 0.4 ? { r: 25, g: 25, b: 28 } : { r: 235, g: 236, b: 238 };
      }
      const fg = ensureContrast(accent, bg, 4.5);
      const dim = ensureContrast(mixRGB(accent, bg, 0.35), bg, 3.2);
      resolve({ bg: cssRGB(bg), fg: cssRGB(fg), dim: cssRGB(dim) });
    };
    img.onerror = reject;
    img.src = src;
  });
}

// ensureContrast keeps a color's hue/sat but walks its lightness away from
// the background until the WCAG ratio is met (falls back to white/black).
function ensureContrast(c, bg, target) {
  if (wcag(c, bg) >= target) return c;
  let [h, s, l] = rgb2hsl(c);
  const lighten = relLum(bg) < 0.35;
  for (let i = 0; i < 24; i++) {
    l += lighten ? 0.035 : -0.035;
    if (l >= 1 || l <= 0) break;
    const cand = hsl2rgb(h, s, l);
    if (wcag(cand, bg) >= target) return cand;
  }
  // Keep a hint of the hue even at the extreme.
  const extreme = lighten ? hsl2rgb(h, Math.min(s, 0.55), 0.92) : hsl2rgb(h, Math.min(s, 0.55), 0.10);
  if (wcag(extreme, bg) >= target) return extreme;
  return lighten ? { r: 245, g: 245, b: 247 } : { r: 16, g: 16, b: 18 };
}

function relLum(c) {
  const f = v => { v /= 255; return v <= 0.04045 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4); };
  return 0.2126 * f(c.r) + 0.7152 * f(c.g) + 0.0722 * f(c.b);
}
function wcag(a, b) {
  const la = relLum(a), lb = relLum(b);
  return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05);
}
function rgb2hsl({ r, g, b }) {
  r /= 255; g /= 255; b /= 255;
  const mx = Math.max(r, g, b), mn = Math.min(r, g, b), l = (mx + mn) / 2;
  if (mx === mn) return [0, 0, l];
  const d = mx - mn;
  const s = l > 0.5 ? d / (2 - mx - mn) : d / (mx + mn);
  let h;
  if (mx === r) h = ((g - b) / d + (g < b ? 6 : 0)) * 60;
  else if (mx === g) h = ((b - r) / d + 2) * 60;
  else h = ((r - g) / d + 4) * 60;
  return [h, s, l];
}
function hsl2rgb(h, s, l) {
  h = ((h % 360) + 360) % 360;
  const c = (1 - Math.abs(2 * l - 1)) * s, x = c * (1 - Math.abs((h / 60) % 2 - 1)), m = l - c / 2;
  let [r, g, b] = h < 60 ? [c, x, 0] : h < 120 ? [x, c, 0] : h < 180 ? [0, c, x]
    : h < 240 ? [0, x, c] : h < 300 ? [x, 0, c] : [c, 0, x];
  return { r: Math.round((r + m) * 255), g: Math.round((g + m) * 255), b: Math.round((b + m) * 255) };
}
function mixRGB(a, b, k) {
  return { r: a.r * (1 - k) + b.r * k | 0, g: a.g * (1 - k) + b.g * k | 0, b: a.b * (1 - k) + b.b * k | 0 };
}
function cssRGB(c) { return `rgb(${c.r},${c.g},${c.b})`; }

// ---------- player ----------

// Two media elements alternate for gapless playback: the idle one preloads
// the next track and the "ended" handler swaps instantly.
//
// Playback goes through a Deck: the slice of the <audio> element API the player
// uses (src, play/pause, currentTime, loop, the media events), with two
// interchangeable outputs behind it:
//   browser: the wrapped <audio> element, as on the web.
//   native:  on a computer, the app's own engine, which owns an audio device
//            exclusively and feeds it the decoded samples untouched
//            (bit-perfect); on a phone, the system's player (Player.swift,
//            PlayerService.kt), which is what gives the lock screen, the
//            notification, headphones and the car their controls and keeps
//            music going in the background without leaning on a web view.
// Everything above this layer is unaware of which one is in use.
const TAURI = window.__TAURI__ || null;
const nativeOut = {
  on: false,       // native output is the active path
  uid: "",         // chosen device ("" = play through the browser)
  rate: 0,         // fixed output rate (0 = match each track)
  bits: 0,         // wire bit depth (0 = the device's widest)
  devices: [],     // [{uid, name, transport, rates, max_bits}]
  format: null,    // what the device is doing right now, from the engine
  mobile: false,   // native output is the phone's own player (not a device taken over)
  av: false,       // ...and it is Apple's, which cannot play Ogg streams
  invoke(cmd, args) {
    // Android's player is reached through the activity, not through Tauri.
    if (window.PolycarbonateAndroid) {
      if (cmd.startsWith("audio_")) { try { window.PolycarbonateAndroid.postMessage(JSON.stringify({ cmd: "audio", op: cmd.slice(6), ...args })); } catch (err) { console.error(cmd, err); } }
      return Promise.resolve();
    }
    return TAURI.core.invoke(cmd, args).catch(err => { console.error(cmd, err); });
  },
};
// What the phone's player shows on the lock screen for the track at `url`.
function deckMeta(url) {
  const id = Number((/\/api\/stream\/(\d+)/.exec(url) || [])[1]);
  const e = [cur(), ...Q].find(x => x && x.kind === "lib" && x.tid === id);
  if (!e) return {};
  const art = e.hasArt && e.releaseId ? new URL(artURL(e.releaseId, 600), location.href).href : "";
  return { title: e.title || "", artist: e.artist || e.albumArtist || "", album: e.album || "", art, duration: (e.durationMs || 0) / 1000 };
}
const DECK_EVENTS = ["play", "pause", "playing", "waiting", "ended", "timeupdate", "progress", "seeked", "error", "loadedmetadata"];
const NO_RANGES = { length: 0 };

class Deck extends EventTarget {
  constructor(el, idx) {
    super();
    this.el = el;
    this.idx = idx;
    this.resetNative();
    for (const t of DECK_EVENTS) el.addEventListener(t, () => { if (!nativeOut.on) this.fire(t); });
  }
  resetNative() { this.n = { src: "", paused: true, t: 0, dur: NaN, loop: false }; }
  fire(type) { this.dispatchEvent(new Event(type)); }

  get src() { return nativeOut.on ? this.n.src : (this.el.getAttribute("src") ? this.el.src : ""); }
  set src(v) {
    if (!nativeOut.on) { this.el.src = v; return; }
    Object.assign(this.n, { src: v, t: 0, dur: NaN });
    nativeOut.invoke("audio_load", nativeOut.mobile ? { deck: this.idx, url: v, meta: deckMeta(v) } : { deck: this.idx, url: v });
  }
  play() {
    if (!nativeOut.on) return this.el.play();
    this.n.paused = false;
    this.fire("play");
    nativeOut.invoke("audio_play", { deck: this.idx });
    return Promise.resolve();
  }
  pause() {
    if (!nativeOut.on) { this.el.pause(); return; }
    if (this.n.paused) return;
    this.n.paused = true;
    nativeOut.invoke("audio_pause", { deck: this.idx });
    this.fire("pause");
  }
  get paused() { return nativeOut.on ? this.n.paused : this.el.paused; }
  get currentTime() { return nativeOut.on ? this.n.t : this.el.currentTime; }
  set currentTime(v) {
    if (!nativeOut.on) { this.el.currentTime = v; return; }
    this.n.t = v;
    this.n.tAt = performance.now();
    nativeOut.invoke("audio_seek", { deck: this.idx, secs: v });
    this.fire("seeked");
    this.fire("timeupdate");
  }
  // The position this instant. A native player reports where it is only every
  // so often; between reports, a playing one has moved on by the time passed.
  get now() {
    if (!nativeOut.on) return this.el.currentTime || 0;
    const n = this.n;
    return (n.t || 0) + (!n.paused && n.tAt ? Math.min(1, (performance.now() - n.tAt) / 1000) : 0);
  }
  get duration() { return nativeOut.on ? this.n.dur : this.el.duration; }
  get loop() { return nativeOut.on ? this.n.loop : this.el.loop; }
  set loop(v) {
    this.el.loop = v;
    this.n.loop = v;
    if (nativeOut.on) nativeOut.invoke("audio_loop", { deck: this.idx, on: !!v });
  }
  get preload() { return this.el.preload; }
  set preload(v) { this.el.preload = v; }
  get volume() { return this.el.volume; }
  set volume(v) { this.el.volume = v; } // native output is fixed-level by design
  // Drop whatever is loaded (the deck reads as empty again).
  unload() {
    if (nativeOut.on) { this.resetNative(); nativeOut.invoke("audio_load", { deck: this.idx, url: "" }); }
    else { this.el.removeAttribute("src"); this.el.load(); }
  }
  get buffered() { return nativeOut.on ? NO_RANGES : this.el.buffered; }
  get ended() { return nativeOut.on ? false : this.el.ended; }
}

const audioA = new Deck($("#audio"), 0);
const audioB = new Deck($("#audioB"), 1);
const audioEls = [audioA, audioB];
// A remote backend is cross-origin: without CORS mode the visualizer's WebAudio
// tap would only ever see silence.
if (API_BASE) audioEls.forEach(d => { d.el.crossOrigin = "anonymous"; });

// Engine -> deck events.
function onNativeAudio(e) {
  if (!nativeOut.on) return;
  const d = audioEls[e.deck];
  if (!d) return;
  switch (e.kind) {
    // (the phone's player) changes the page did not ask for: a headphone
    // button, a call, the lock screen
    case "pause": if (!d.n.paused) { d.n.paused = true; d.fire("pause"); } break;
    case "play": if (d.n.paused) { d.n.paused = false; d.fire("play"); } break;
    case "remote": window.polycarbonateMedia(e.action); break;
    case "time":
      d.n.t = e.pos;
      d.n.tAt = performance.now(); // (reports come twice a second: see Deck.now)
      if (e.dur) d.n.dur = e.dur;
      d.fire("timeupdate");
      break;
    case "playing": d.n.paused = false; d.fire("playing"); break;
    case "waiting": d.fire("waiting"); break;
    case "ended": d.n.paused = true; d.fire("ended"); break;
    case "format": nativeOut.format = e.format; paintOutInfo(); break;
    case "error":
      d.n.paused = true;
      T.lastErr = e.msg || "";
      if (d !== audio || !T.want) showToast(e.msg || "Playback failed.");
      d.fire("error");
      break;
  }
}
if (TAURI) TAURI.event.listen("polycarbonate-audio", ({ payload: e }) => onNativeAudio(e));
window.polycarbonateAudio = onNativeAudio; // (Android calls this directly)

// ---------- playback chain chip ----------
// A small tag in the transport bar naming the output path; hovering it lays out
// the whole chain for the current track: file -> server -> decoder -> device.
const kHz = hz => { const k = hz / 1000; return `${Number.isInteger(k) ? k : k.toFixed(1)} kHz`; };
const FMT_NAMES = { opus128: "Opus 128 kbps", opus64: "Opus 64 kbps", mp3v0: "MP3 V0" };

// The signal path for the current track, stage by stage. Each stage says what
// it does and what the audio is when it leaves; `alters` marks a stage that
// changes the samples (those are what cost the "bit-perfect" verdict).
function chainInfo() {
  const e = cur();
  if (!e) return null;
  const f = nativeOut.on ? nativeOut.format : null;
  const st = e.stream || { fmt: outFmt(), rs: e.kind === "lib" ? resampleRate(e) : 0, dsdRate: Number(dsdRate) };
  const fmt = st.fmt, lossy = e.kind !== "cd" && fmt !== "flac";
  const srcRate = e.kind === "cd" ? 44100 : (e.sampleRate || 0);
  const srcBits = e.kind === "cd" ? 16 : (e.bits || 0);
  const pcm = (rate, bits) => [bits ? `${bits}-bit` : "", rate ? kHz(rate) : ""].filter(Boolean).join(" ");
  const stages = [];
  const add = (name, does, out, alters) => stages.push({ name, does, out, alters: !!alters });

  // 1. the file (or disc)
  if (e.kind === "cd") add("Source", "CD in this machine's drive", "CD audio 16-bit 44.1 kHz");
  else if (isDSD(e)) add("Source", "File on the server", `DSD ${(e.sampleRate / 1e6).toFixed(2)} MHz 1-bit`);
  else add("Source", "File on the server", `${(e.codec || "").toUpperCase()} ${pcm(srcRate, srcBits)}`.trim());

  // 2. what the server does to it, and the rate/depth that reaches the decoder
  let rate = srcRate, bits = srcBits;
  if (e.kind === "cd") { /* no server in the path: the app reads the disc */ }
  else if (lossy) { rate = 48000; bits = 0; add("Server", `Transcodes to ${FMT_NAMES[fmt] || fmt}`, `${(FMT_NAMES[fmt] || fmt).split(" ")[0]} 48 kHz, lossy`, true); }
  else if (isDSD(e)) { rate = st.rs || st.dsdRate; bits = nativeOut.on ? 24 : Number(dsdBits); add("Server", "Converts DSD to PCM", `FLAC ${pcm(rate, bits)}`, true); }
  else if (st.rs) { rate = st.rs; bits = 24; add("Server", `Resamples ${kHz(srcRate)} to ${kHz(rate)}`, `FLAC ${pcm(rate, bits)}`, true); }
  else add("Server", "Sends the file as it is", `${(e.codec || "").toUpperCase()} ${pcm(rate, bits)}`.trim());

  // 3. decode, 4. (browser only) the mixer, 5. the device
  let exact = false, verdict;
  if (nativeOut.mobile) {
    add("Decoder", "System player", `PCM ${pcm(rate, lossy ? 0 : bits)}`.trim());
    add("Device", "System output", "the phone's volume and rate", true);
    verdict = "Not bit-perfect";
  } else if (nativeOut.on) {
    add("Decoder", "Polycarbonate engine", `PCM ${pcm(f ? f.rate : rate, lossy ? 0 : bits)}`.trim());
    const dev = nativeOut.devices.find(d => d.uid === nativeOut.uid);
    if (!f) add("Device", dev ? dev.name : "Device", "starting");
    else {
      const shared = !f.exclusive;
      add("Device", `${f.device}${f.exclusive ? ", exclusive" : ", shared with the system mixer"}`,
        `${f.device_bits}-bit ${kHz(f.rate)}${f.integer ? ", integer mode" : ""}`, shared || f.rate !== rate);
    }
    exact = !!(f && f.bit_perfect) && !stages.some(x => x.alters);
    verdict = !f ? "" : exact ? "Bit-perfect" : "Not bit-perfect";
  } else {
    add("Decoder", "Browser", `PCM ${pcm(rate, lossy ? 0 : bits)}`.trim());
    const v = Math.round(Number(vol.value) * 100);
    add("Mixer", "Browser and system audio", `${v < 100 ? `volume ${v}%, ` : ""}device rate`, true);
    add("Device", "System output", "");
    verdict = "Not bit-perfect";
  }
  const altered = stages.filter(x => x.alters).map(x => x.name.toLowerCase());
  if (verdict === "Not bit-perfect" && altered.length) verdict += `: changed at ${altered.join(", ")}`;

  const label = nativeOut.on && !nativeOut.mobile ? (f ? `${kHz(f.rate)} ${f.device_bits}-bit` : "DIRECT")
    : !lossy ? (e.kind === "cd" ? "CD" : isDSD(e) ? "FLAC" : (e.codec || "flac").toUpperCase())
    : (FMT_NAMES[fmt] || fmt).replace(" kbps", "").toUpperCase();
  return { label, exact, stages, verdict, rows: stages.map(x => [x.name, [x.does, x.out].filter(Boolean).join(" > ")]) };
}

function paintChain() {
  const chip = $("#chainChip"), c = chainInfo();
  $("#volBtn").disabled = nativeOut.on; // fixed level: the samples go out untouched
  $("#volBtn").title = nativeOut.mobile ? "Use the device's volume buttons" : nativeOut.on ? "Volume is fixed for direct output" : "Volume";
  if (!c) { chip.hidden = true; $("#chainPop").hidden = true; return; }
  chip.hidden = false;
  chip.textContent = c.label;
  chip.classList.toggle("direct", nativeOut.on && !nativeOut.mobile);
  chip.classList.toggle("exact", c.exact);
  $("#chainPop").innerHTML = c.stages.map((x, i) => `
    <div class="chStage${x.alters ? " alters" : ""}">
      <span class="chMark"></span>
      <span class="chN">${i + 1}</span>
      <span class="chK">${x.name}</span>
      <span class="chDoes">${esc(x.does)}</span>
      <span class="chOut">${esc(x.out)}</span>
    </div>`).join("")
    + (c.verdict ? `<div class="chVerdict${c.exact ? " exact" : ""}">${esc(c.verdict)}</div>` : "")
    + chainNote();
}
// A line under the chain about what happens to this play besides being heard
// (scrobbling). Filled in by userdata.js.
function chainNote() {
  const st = typeof scrobbleStatus === "function" ? scrobbleStatus() : "";
  return st ? `<div class="chNote"><span class="chK">Last.fm</span><span>${esc(st)}</span></div>` : "";
}
const paintOutInfo = paintChain;
{
  const wrap = $("#chainWrap");
  wrap.addEventListener("mouseenter", () => { if (!isTouch() && !$("#chainChip").hidden) $("#chainPop").hidden = false; });
  wrap.addEventListener("mouseleave", () => { $("#chainPop").hidden = true; });
  $("#chainChip").onclick = e => { e.stopPropagation(); $("#chainPop").hidden = !$("#chainPop").hidden; };
  document.addEventListener("click", () => { $("#chainPop").hidden = true; });
}

// Direct output plays each track at its own rate unless a fixed rate is chosen
// or the device can't do it; then the server resamples (losslessly coded, but
// no longer the original samples). Returns the target rate, or 0 for "as is".
function resampleRate(trk) {
  if (!nativeOut.on || nativeOut.mobile || !trk || trk.kind === "cd" || outFmt() !== "flac") return 0; // lossy profiles are fixed at 48 kHz
  const dev = nativeOut.devices.find(d => d.uid === nativeOut.uid);
  const ok = r => SERVER_RATES.includes(r) && (!dev || dev.rates.includes(r));
  const src = trk.sampleRate || 0;
  if (isDSD(trk)) return nativeOut.rate && ok(nativeOut.rate) ? nativeOut.rate : 0; // 0 = the DSD setting's rate
  if (nativeOut.rate && ok(nativeOut.rate)) return nativeOut.rate === src ? 0 : nativeOut.rate;
  if (!dev || dev.rates.includes(src)) return 0;
  const cands = dev.rates.filter(r => SERVER_RATES.includes(r));
  return cands.find(r => r >= src) || cands[cands.length - 1] || 0;
}
const SERVER_RATES = [44100, 48000, 88200, 96000, 176400, 192000, 352800, 384000];

// A streaming setting changed: restart the current track's stream at the same
// spot so the change is heard (and shown) now, not at the next track.
function restream() {
  const e = cur();
  paintChain();
  aheadKeep([]);
  if (!e || e.kind !== "lib" || !audio.src) return;
  pending = null;
  loadAt(seekBase + (audio.currentTime || 0));
  if (T.want) tryPlay();
  if (visFeeder) visFeeder.setSourceRate(elementRate(e));
  paintChain();
}

// Switch output path ("" = browser, else a device uid), carrying on from the
// same spot in the same track.
async function setOutput(uid) {
  const e = cur();
  const wasPlaying = !!(e && T.want);
  const pos = T.pos;
  T.loading = true; // the pauses below are ours
  audioEls.forEach(d => { try { d.pause(); } catch {} });
  if (nativeOut.on) await nativeOut.invoke("audio_release");
  else audioEls.forEach(d => { d.el.removeAttribute("src"); d.el.load(); });
  audioEls.forEach(d => d.resetNative());
  nativeOut.uid = uid || "";
  nativeOut.on = !!(uid && TAURI);
  nativeOut.format = null;
  try { localStorage.setItem("polycarbonate.output", nativeOut.uid); } catch {}
  nativeOut.mobile = nativeOut.on && !!(nativeOut.devices.find(d => d.uid === uid) || {}).system;
  if (nativeOut.on) await nativeOut.invoke("audio_set_device", { uid, exclusive: true, bits: nativeOut.bits });
  paintOutInfo();
  pending = null;
  T.loading = false;
  if (wasPlaying) {
    playCurrent();
    if (pos > 1) seekTo(pos);
  } else paintTransport();
}

// Restore the saved output device once the engine has listed what's connected.
async function initNativeOut() {
  if (!TAURI) return;
  // A phone has one entry, its own player, and uses it unless told otherwise.
  const SYSTEM = { uid: "system", name: "This device", transport: "system", rates: [], bit_depths: [], max_bits: 0, system: true };
  nativeOut.devices = window.PolycarbonateAndroid ? [SYSTEM] : ((await nativeOut.invoke("audio_devices")) || []).map(d => d.system ? { ...SYSTEM, ...d } : d);
  const phone = nativeOut.devices.find(d => d.system);
  nativeOut.av = !!(phone && phone.codecs === "avplayer");
  let saved = "";
  try {
    saved = localStorage.getItem("polycarbonate.output");
    if (saved === null) saved = phone ? phone.uid : "";
    nativeOut.rate = Number(localStorage.getItem("polycarbonate.outRate")) || 0;
    nativeOut.bits = Number(localStorage.getItem("polycarbonate.outBits")) || 0;
  } catch {}
  if (saved && nativeOut.devices.some(d => d.uid === saved)) {
    nativeOut.uid = saved;
    nativeOut.on = true;
    nativeOut.mobile = !!(phone && phone.uid === saved);
    await nativeOut.invoke("audio_set_device", { uid: saved, exclusive: true, bits: nativeOut.bits });
  }
  paintOutInfo();
}
let audio = audioA; // the ACTIVE element
const otherEl = () => (audio === audioA ? audioB : audioA);
const eachAudio = (ev, fn) => audioEls.forEach(el => el.addEventListener(ev, fn));
const onActive = fn => e => { if (e.target === audio) fn(e); };

// The play queue is a flat list of self-contained entries; qIndex points at
// the current one. Playing an album/track replaces the queue with that album
// (jumping to the chosen index); enqueue/playNext append or insert.
let Q = [];
let qIndex = -1;
let queueOrig = null;  // shadow of the pre-shuffle order (null when not shuffled)
let pending = null;    // preloaded next: {el, index}
// A listening party being taken part in (party.js). While there is one, the
// queue and the transport belong to the party: what the listener asks for is
// sent to it, and the player follows what comes back.
let party = null;
const partyOn = () => !!(party && party.live);
function cur() { return qIndex >= 0 && qIndex < Q.length ? Q[qIndex] : null; }

// Build a queue entry from a release-like source (library release, or the CD
// pseudo-release from cdAlbum in cd.js) and one of its tracks.
function srcEntry(src, t) {
  if (src.kind === "cd") {
    return {
      kind: "cd", n: t.n, title: t.title, artist: t.artist || src.albumArtist,
      album: src.album, albumArtist: src.albumArtist, year: src.year,
      durationMs: t.durationMs, sampleRate: 44100, bits: 16, codec: "cdda", url: t.url,
      art: src.artUrl, artFallbacks: src.artFallbacks || [], discid: src.discid,
      releaseId: null,
    };
  }
  return {
    kind: "lib", tid: t.id, title: t.title, artist: t.artist || src.albumArtist,
    titleOriginal: t.titleOriginal, titleTranslated: t.titleTranslated,
    album: src.album, albumArtist: src.albumArtist, year: src.year,
    durationMs: t.durationMs, sampleRate: t.sampleRate, codec: t.codec,
    art: src.hasArt ? artURL(src.id, 64) : "", artFallbacks: [], hasArt: src.hasArt,
    releaseId: src.id, bits: t.bits,
  };
}
function releaseToEntries(src) { return src.tracks.map(t => srcEntry(src, t)); }
let seekBase = 0;   // seconds already skipped server-side (transcoded streams)
// "auto" (the default on the mobile version) streams the original and drops to
// Opus for a while whenever the connection shows it can't keep up.
let streamFmt = localStorage.getItem("polycarbonate.fmt") || (TOUCH_FIRST ? "auto" : "flac");
let netPoorUntil = 0;
const netPoor = () => Date.now() < netPoorUntil;
let dsdRate = localStorage.getItem("polycarbonate.dsdRate") || "48000";
let dsdBits = localStorage.getItem("polycarbonate.dsdBits") || "16";

function isDSD(trk) { return (trk?.codec || "") === "dsd"; }
// A stream is transcoded (no native seeking) unless it's a browser-decodable
// original. DSD in "FLAC" mode resamples to PCM FLAC at the configured rate.
// Converted streams are complete, seekable files on the server (its transcode
// cache), so nothing needs the old restart-at-offset handling any more.
function isTranscoded(trk) { return false; }
// The stream format asked of the server; the same choice applies to browser
// and direct output (a lossy one simply shows up as a stage in the chain).
function outFmt() {
  const f = streamFmt === "auto" ? (netPoor() ? "opus128" : "flac") : streamFmt;
  return nativeOut.av && nativeOut.on && f.startsWith("opus") ? "mp3v0" : f; // Apple's player has no Ogg
}
// Originals Apple's player can take as they are; anything else is converted.
const AV_CODECS = ["flac", "mp3", "alac", "aac", "pcm", "wav", "aiff", "dsd"];

function streamURL(id, t, trk) {
  // Inside a share link the link's token stands in for a session.
  if (SHARE) return libStreamURL(id, t, trk).replace("/api/stream/", `/api/share/${SHARE}/stream/`).replace(/[?&]tok=[^&]*/, "").replace(/\/(\d+)&/, "/$1?");
  return libStreamURL(id, t, trk);
}
function libStreamURL(id, t, trk) {
  // Remember what this entry is actually being streamed as, so the chain chip
  // describes the stream in play rather than whatever the settings say now.
  const fmt = outFmt() === "flac" && nativeOut.av && nativeOut.on && trk && trk.codec && !AV_CODECS.includes(trk.codec) ? "mp3v0" : outFmt();
  if (trk) trk.stream = { fmt, rs: resampleRate(trk), dsdRate: Number(dsdRate) };
  const off = t ? `&t=${t.toFixed(2)}` : "";
  const tok = `&${tokQ()}`;
  if (fmt === "flac") {
    const rs = resampleRate(trk);
    if (isDSD(trk)) return api(`/api/stream/${id}?fmt=flacpcm&rate=${rs || dsdRate}&bits=${nativeOut.on ? 24 : dsdBits}${off}${tok}`);
    if (rs) return api(`/api/stream/${id}?fmt=flacpcm&rate=${rs}&bits=24${off}${tok}`);
    return api(`/api/stream/${id}?${tokQ()}`); // direct file, no transcode slot
  }
  return api(`/api/stream/${id}?fmt=${fmt}${off}${tok}`);
}
// Transcoded streams carry no duration header; use the catalog's.
function curTrackDur() {
  if (cdPlaying) return cdPlaying.sec;
  const ms = cur()?.durationMs || 0;
  return ms ? ms / 1000 : (audio.duration || 0);
}

// Replace the queue with an album and play from `index` (the normal flow:
// double-clicking a track mid-album loads the whole album and jumps there).
function playQueue(src, index) {
  setQueue(releaseToEntries(src), index);
}
function setQueue(entries, index) {
  if (partyOn()) { partySetQueue(entries, index); return; }
  Q = entries;
  qIndex = index;
  queueOrig = null;
  if (playMode === "shuffle") shuffleNow();
  playCurrent();
  renderQueuePanel();
}
function enqueue(entries) {
  if (partyOn()) { partyAdd(entries, false); return; }
  const wasEmpty = Q.length === 0;
  Q.push(...entries);
  if (queueOrig) queueOrig.push(...entries); // keep the shadow in sync
  if (wasEmpty && Q.length) { qIndex = 0; if (playMode === "shuffle") shuffleNow(); playCurrent(); }
  renderQueuePanel();
}
function playNextInQueue(entries) {
  if (partyOn()) { partyAdd(entries, true); return; }
  if (!Q.length) { enqueue(entries); return; }
  Q.splice(qIndex + 1, 0, ...entries);
  if (queueOrig) queueOrig.push(...entries);
  renderQueuePanel();
}
function removeFromQueue(i) {
  if (i < 0 || i >= Q.length) return;
  if (partyOn()) { partyOp({ op: "remove", index: i }); return; }
  const e = Q[i];
  Q.splice(i, 1);
  if (queueOrig) { const j = queueOrig.indexOf(e); if (j >= 0) queueOrig.splice(j, 1); }
  if (i < qIndex) qIndex--;
  else if (i === qIndex) {
    // Removing what's playing skips to the next entry; if it was the last one,
    // playback stops.
    if (qIndex >= Q.length) qIndex = Q.length - 1;
    if (Q.length) playCurrent(); else stopPlayback();
  }
  renderQueuePanel();
}
// Nothing left to play: silence both decks and clear the player bar.
function stopPlayback() {
  pending = null;
  seekBase = 0;
  cdPlaying = null;
  T.want = false;
  T.pos = 0;
  clearTimeout(T.timer);
  T.loading = true; // the pauses below are ours
  audioEls.forEach(d => { try { d.pause(); } catch {} d.unload(); });
  T.loading = false;
  T.state = "idle";
  qIndex = Q.length ? Math.min(Math.max(qIndex, 0), Q.length - 1) : -1;
  $("#npMeta").hidden = !cur();
  if (!cur()) { $("#npArt").hidden = true; $("#npBtnTop").hidden = true; }
  paintSeek(0);
  paintChain();
  paintTransport();
  setSystemMedia();
  if (routeKind(curRoute) === "now" && !cur()) closeNowPlaying();
}
// Drag-reorder. insertAt is the slot in the current list to drop before; the
// currently-playing entry keeps playing, we just follow it to its new index.
function moveInQueue(from, insertAt) {
  if (from < 0 || from >= Q.length) return;
  if (insertAt === from || insertAt === from + 1) return; // dropped in place
  if (partyOn()) { partyOp({ op: "move", from, to: insertAt }); return; }
  const e = Q[qIndex];
  const [m] = Q.splice(from, 1);
  let to = insertAt > from ? insertAt - 1 : insertAt;
  to = Math.max(0, Math.min(to, Q.length));
  Q.splice(to, 0, m);
  qIndex = Q.indexOf(e);
  renderQueuePanel();
}

// Shuffle physically reorders the queue (current entry first, rest random),
// saving the original order so un-shuffle can restore it and re-find position.
function shuffleNow() {
  if (!Q.length) return;
  if (!queueOrig) queueOrig = Q.slice();
  const e = cur();
  const rest = Q.filter(x => x !== e);
  for (let i = rest.length - 1; i > 0; i--) {
    const j = Math.floor(Math.random() * (i + 1));
    [rest[i], rest[j]] = [rest[j], rest[i]];
  }
  Q = e ? [e, ...rest] : rest;
  qIndex = e ? 0 : 0;
}
function unshuffle() {
  if (!queueOrig) return;
  const e = cur();
  Q = queueOrig;
  queueOrig = null;
  qIndex = Math.max(0, Q.indexOf(e));
}

// ---------- the queue survives a reload ----------
// Saved per browser: the entries around the current one, which one is current,
// and how far in. On load it comes back paused at that spot.
let resumeAt = 0;
let saveQTimer = 0;
const Q_KEEP = 1500;
function saveQueue() {
  if (SHARE || partyOn()) return; // a shared-link visit or a party never touches this browser's saved queue
  clearTimeout(saveQTimer);
  saveQTimer = setTimeout(() => {
    try {
      const e = cur();
      if (!e || e.kind !== "lib") { localStorage.removeItem("polycarbonate.queue"); return; }
      const start = Math.max(0, qIndex - 200);
      const entries = Q.slice(start, start + Q_KEEP).filter(x => x.kind === "lib").map(x => ({
        tid: x.tid, title: x.title, artist: x.artist, album: x.album, albumArtist: x.albumArtist, year: x.year,
        durationMs: x.durationMs, sampleRate: x.sampleRate, codec: x.codec, bits: x.bits, releaseId: x.releaseId, hasArt: !!x.hasArt,
      }));
      localStorage.setItem("polycarbonate.queue", JSON.stringify({ server: API_BASE, tid: e.tid, entries }));
    } catch {}
  }, 400);
}
function savePosition() {
  if (SHARE || partyOn()) return;
  try {
    if (cur() && audio.src && !T.loading) savePositionAt(Math.floor(seekBase + (audio.currentTime || 0)));
  } catch {}
}
// The position is stored with the track it belongs to. On its own it outlives
// a track change by a few seconds, and a restart in that window would resume
// the new track at the old one's last position: its tail end, or past it.
function savePositionAt(pos) {
  const e = cur();
  try { if (e && e.kind === "lib" && !SHARE && !partyOn()) localStorage.setItem("polycarbonate.queuePos", `${e.tid}:${Math.max(0, Math.floor(pos))}`); } catch {}
}
function restoreQueue() {
  if (Q.length || SHARE) return;
  try {
    const d = JSON.parse(localStorage.getItem("polycarbonate.queue"));
    if (!d || d.server !== API_BASE || !Array.isArray(d.entries) || !d.entries.length) return;
    Q = d.entries.map(x => ({ kind: "lib", ...x, art: x.hasArt ? artURL(x.releaseId, 64) : "", artFallbacks: [] }));
    qIndex = Math.max(0, Q.findIndex(x => x.tid === d.tid));
    queueOrig = null;
    const [posTid, posAt] = String(localStorage.getItem("polycarbonate.queuePos") || "").split(":");
    resumeAt = Number(posTid) === Q[qIndex].tid ? (Number(posAt) || 0) : 0;
    T.want = false;
    T.pos = resumeAt;
    refreshPlayingUI();
    const dur = curTrackDur();
    if (dur) paintSeek(Math.min(1, resumeAt / dur));
  } catch {}
}
addEventListener("pagehide", savePosition);

// ---------- system media controls ----------
// Tell the OS what is playing and take its transport commands: lock screen and
// Control Center on a phone, CarPlay's Now Playing screen, media keys and
// headset buttons on a computer.
// Two of the apps tell the system themselves what is playing, through native
// code, because the web view can't be relied on to:
// - Windows (smtc.rs): the web view's own media session is switched off there,
//   as it can't see what direct output is playing;
// - Android (PlaybackService.kt): a web view gets no media notification and is
//   stopped in the background unless a playback service is running for it.
//   (The page posts to an object the app gives its own pages only.)
// Both take the same report, and send button presses back as actions.
const WIN_APP = IS_APP && /Windows/.test(navigator.userAgent);
const ANDROID_APP = !!window.PolycarbonateAndroid;
let nativeMediaSent = "", nativeMediaAt = 0;
function setNativeMedia(force) {
  if (!WIN_APP && !ANDROID_APP) return;
  if (nativeOut.mobile) return; // the phone's player reports for itself
  const e = cur();
  let art = "";
  if (e && e.kind === "lib" && e.hasArt && e.releaseId) art = new URL(artURL(e.releaseId, 300), location.href).href;
  else if (e && e.art) art = e.art;
  const m = { title: e ? e.title || "" : "", artist: e ? e.artist || e.albumArtist || "" : "", album: e ? e.album || "" : "", art, status: !e ? "none" : T.want ? "playing" : "paused" };
  const key = JSON.stringify(m);
  // (Android also shows a position, so it hears again now and then while playing)
  const due = ANDROID_APP && e && (force || Date.now() - nativeMediaAt > 15000);
  if (key === nativeMediaSent && !due) return;
  nativeMediaSent = key;
  nativeMediaAt = Date.now();
  if (WIN_APP) { if (window.__TAURI__) window.__TAURI__.core.invoke("media_update", m).catch(() => {}); return; }
  const d = curTrackDur();
  try { window.PolycarbonateAndroid.postMessage(JSON.stringify({ ...m, position: Math.round(Math.max(0, T.pos || 0) * 1000), duration: Math.round((d || 0) * 1000) })); } catch {}
}
// What the system's buttons ask for (Android calls this directly; Windows sends an event).
window.polycarbonateMedia = (action, value) => {
  if (action === "play") { if (!T.want) transportPlay(); }
  else if (action === "pause" || action === "stop") { if (cur() && T.want) userPause(); }
  else if (action === "next") nextTrack();
  else if (action === "previous") $("#prev").onclick();
  else if (action === "seek" && cur()) { seekTo(Number(value) / 1000); setTimeout(() => setNativeMedia(true), 300); }
};
// Android, once: this phone restricts background apps, which can stop music
// with the screen off. Offer the way to the setting; the choice is the listener's.
window.polycarbonateHint = what => {
  if (what !== "battery" || !ANDROID_APP) return;
  setTimeout(() => showToast("If music stops when the screen is off, allow this app to run in the background.", false,
    { label: "Battery settings", fn: () => { try { window.PolycarbonateAndroid.postMessage(JSON.stringify({ cmd: "batterySettings" })); } catch {} } }), 4000);
};
if (WIN_APP && window.__TAURI__) window.__TAURI__.event.listen("polycarbonate-media", ({ payload: action }) => window.polycarbonateMedia(action));

function setSystemMedia() {
  setNativeMedia();
  if (!("mediaSession" in navigator) || !window.MediaMetadata || nativeOut.mobile) return;
  const e = cur();
  if (!e) { navigator.mediaSession.metadata = null; return; }
  let artwork = [];
  if (e.kind === "lib" && e.hasArt && e.releaseId) {
    const dpr = window.devicePixelRatio || 1;
    artwork = [192, 384, 768].map(px => ({ src: new URL(artURL(e.releaseId, px / Math.min(dpr, 3)), location.href).href, sizes: `${px}x${px}`, type: "image/jpeg" }));
  } else if (e.art) artwork = [{ src: new URL(e.art, location.href).href }];
  navigator.mediaSession.metadata = new MediaMetadata({
    title: e.title || "", artist: e.artist || e.albumArtist || "", album: e.album || "", artwork,
  });
}
if ("mediaSession" in navigator) {
  const ms = navigator.mediaSession;
  const on = (action, fn) => { try { ms.setActionHandler(action, fn); } catch {} }; // not every browser knows every action
  const pos = () => seekBase + (audio.currentTime || 0);
  // Which commands the system offers (and so which buttons the lock screen and
  // CarPlay draw) is taken from the handlers registered here. WebKit only
  // records a registration while it has a now-playing session to attach it to;
  // one made earlier (at page load, before anything has played) is dropped
  // without a word, and the system is then told the default set: play, pause
  // and 15-second skips where previous / next track should be. So this runs
  // again every time playback starts. Registering the same handler twice is
  // harmless.
  const wire = () => {
    // Explicit, never a toggle: the system's idea of the state may be stale, and
    // "play" must always mean play.
    on("play", () => {
      if (!T.want) { transportPlay(); return; }
      // Pressed while it is already meant to be playing: then it is not, as far
      // as the listener can hear. Start the stream again rather than wait it out.
      if (T.state !== "playing" && (T.state === "retrying" || Date.now() - T.moved > 1500)) kickPlayback();
    });
    on("pause", () => { if (cur()) userPause(); });
    on("stop", () => { if (cur()) userPause(); });
    on("previoustrack", () => $("#prev").onclick());
    on("nexttrack", () => nextTrack());
    on("seekto", d => { if (d && d.seekTime != null) seekTo(d.seekTime); });
    // No seekbackward / seekforward handlers: iOS and CarPlay have room for one
    // pair of buttons, and registering those replaces previous / next track with
    // skips. Scrubbing still works through "seekto".
    on("seekbackward", null);
    on("seekforward", null);
  };
  wire();
  const state = () => paintTransport();
  let lastPos = 0;
  const position = force => {
    const now = Date.now();
    if (!force && now - lastPos < 1000) return;
    lastPos = now;
    const d = curTrackDur();
    try { if (d > 0 && ms.setPositionState) ms.setPositionState({ duration: d, position: Math.min(d, Math.max(0, pos())), playbackRate: 1 }); } catch {}
  };
  // (decks are created just below; wire once they exist)
  queueMicrotask(() => {
    eachAudio("play", onActive(() => { wire(); state(); position(true); }));
    eachAudio("playing", onActive(wire));
    eachAudio("pause", onActive(() => { state(); position(true); }));
    eachAudio("seeked", onActive(() => position(true)));
    eachAudio("timeupdate", onActive(() => position(false)));
  });
}

// Art source for the current entry.
function queueArt() {
  const e = cur();
  return e ? e.art : "";
}

// Set an <img> with the queue's fallback chain (CD art often 404s on the
// pressing but resolves on the release group).
function setArtImg(img, primary, fallbacks) {
  const chain = [primary, ...(fallbacks || [])].filter(Boolean);
  const hide = () => { img.style.display = "none"; img.removeAttribute("src"); };
  // A different picture is wanted: take the old one down first. Left up, it
  // stays for as long as the new one takes to arrive, which on a poor
  // connection is long enough to be showing the wrong album's cover.
  const want = chain.join("\n");
  const changed = img.dataset.want !== want;
  img.dataset.want = want;
  clearTimeout(img._artRetry);
  if (!chain.length) { hide(); return; }
  if (!changed && img.getAttribute("src") && img.complete && img.naturalWidth > 0) return; // already showing it
  if (changed) hide();
  let i = 0, round = 0;
  const tryNext = () => {
    if (img.dataset.want !== want) return; // superseded
    if (i >= chain.length) {
      hide();
      // Nothing loaded. If that was the connection, it may well work shortly.
      if (round++ < 4) img._artRetry = setTimeout(() => { if (img.dataset.want === want) { i = 0; tryNext(); } }, 4000 * round);
      return;
    }
    img.src = chain[i++];
  };
  // Safari can swallow onerror on CoverArtArchive's 302-redirected images;
  // verify the decoded image actually has pixels, not just that it "loaded".
  img.onload = () => {
    if (img.dataset.want !== want) return;
    if (img.naturalWidth > 0) { img.hidden = false; img.style.display = ""; }
    else tryNext();
  };
  img.onerror = tryNext;
  tryNext();
}
function setQueueArt(img) {
  const e = cur();
  // Library art is requested at the size of the element showing it (the big
  // static-view cover vs. the transport thumbnails); CD art is an external URL.
  let src = queueArt();
  if (e && e.kind === "lib" && e.hasArt && e.releaseId) {
    src = artURL(e.releaseId, img.id === "stArt" ? Math.min(innerWidth, 420) : 64);
  }
  setArtImg(img, src, e?.artFallbacks);
}

// UI refresh shared by normal starts and gapless swaps.
function refreshPlayingUI() {
  const e = cur();
  if (!e) return;
  if (visFeeder) visFeeder.setSourceRate(elementRate(e));
  $("#npBtnTop").hidden = false;
  $("#npMeta").hidden = false;
  $("#npAddBtn").hidden = !!SHARE || e.kind !== "lib" || e.tid == null; // Now Playing: this track into a playlist
  setSystemMedia();
  setQueueArt($("#npArt"));
  $("#npTitle .mq").textContent = e.title;
  fillNpSub($("#npSub .mq"), e, false); // artist and album link to their pages
  paintTransport();
  paintChain();
  markPlaying();
  renderQueuePanel();
  if (typeof updateNpView === "function") updateNpView();
  if (typeof updateCrumbs === "function") updateCrumbs();
}

function playCurrent() {
  const e = cur();
  if (!e) return;
  clearTimeout(T.timer);
  pending = null; // manual navigation invalidates any preload
  resumeAt = 0;
  T.want = true;
  T.attempt = 0;
  T.pos = 0;
  T.started = Date.now();
  if (!document.hidden) T.asked = T.started; // (in the background this is the queue moving on, not the listener)
  audio.loop = playMode === "looptrack";
  setState("loading");
  loadAt(0);
  tryPlay();
  savePositionAt(0);
  refreshPlayingUI();
}

// ---------- transport: intent, supervision, recovery ----------
// One place decides what the player is doing. `want` is the listener's intent
// (should be sounding or not); everything on screen and everything reported to
// the system (lock screen, CarPlay, media keys) is painted from it, so they can
// not drift apart. The stream itself is supervised: a start that never comes, a
// stall, an error or a stream that ends early is retried from the last position
// that actually played, with backoff, instead of being left hanging or mistaken
// for the end of the track.
// Phones and tablets play everything through one media element. Starting a
// second element from the background (which is where a track change usually
// happens on a phone) is something mobile browsers refuse, and the result is
// playback that stops between tracks. The cost is a short gap at each change.
// (Not so with the phone's own player, which lines the next track up itself.)
const singleDeck = () => TOUCH_FIRST && !nativeOut.on;
const T = {
  lastErr: "", startAt: 0, pauseTimer: 0, endHandled: false,
  want: false,     // intent
  state: "idle",   // idle | loading | playing | buffering | retrying | paused | failed
  attempt: 0,      // consecutive recoveries for this track
  loading: false,  // a source swap is in flight (its pause/emptied events are ours)
  pos: 0,          // last position that really played, seconds
  moved: 0,        // when playback last advanced (or a load began)
  started: 0,      // when this track was asked for
  timer: 0,
  asked: 0,        // when the listener last asked for sound (a tap, a key, a system control)
  pausedAt: 0,     // when the sound last stopped (0 while playing)
  resuming: false, // picking a paused stream back up: it either starts at once or is dead
};
const STALL_MS = { loading: 15000, buffering: 12000, playing: 8000, retrying: 1e9 };
// A paused stream is not kept alive for ever: the server, a proxy on the way or
// the phone itself drops an idle connection, and what is left plays out its
// buffer (or nothing) and stalls. After this long paused, resuming asks for a
// fresh stream at the same spot instead of trusting the old one.
const RESUME_FRESH_MS = 30000;
// ...and a resume on the old stream that has not produced sound by now is
// treated as dead straight away, rather than after the full stall timeout.
const RESUME_STALL_MS = 3500;
// Is everything from here to the end of the track already downloaded?
function bufferedToEnd() {
  const d = audio.duration, b = audio.buffered, t = audio.currentTime || 0;
  if (!(d > 0) || !b) return false;
  for (let i = 0; i < b.length; i++) if (b.start(i) <= t + 0.5 && b.end(i) >= d - 1) return true;
  return false;
}
// Retries back off to one every 15 s, so this is about four minutes of trying:
// long enough to drive out of a dead spot without the player giving up.
const MAX_ATTEMPTS = 20;

function setState(st) {
  T.state = st;
  paintTransport();
}
// Everything that shows play/pause state, in one go.
function paintTransport() {
  const has = !!cur();
  $("#toggle").innerHTML = icon(T.want && has ? "pause" : "play");
  $("#toggle").classList.toggle("busy", has && T.want && T.state !== "playing");
  if ("mediaSession" in navigator) navigator.mediaSession.playbackState = !has ? "none" : T.want ? "playing" : "paused";
  setNativeMedia();
  markPlaying();
}

// Point the active deck at the current entry, positioned at `pos`.
function loadAt(pos) {
  const e = cur();
  if (!e) return;
  T.loading = true;
  T.resuming = false;
  T.endHandled = false;
  T.moved = Date.now();
  T.pos = pos || 0;
  seekBase = 0;
  if (e.kind === "cd") {
    cdPlaying = { n: e.n, sec: (e.durationMs || 0) / 1000 };
    // The app serves the track from the drive as it reads it (cd.rs).
    audio.src = e.url;
    T.startAt = pos > 0.5 ? pos : 0;
    if (T.startAt) audio.currentTime = pos;
    showToast("Reading the disc", true); // cleared when it starts playing
  } else {
    cdPlaying = null;
    const local = aheadReady(e);
    if (local) { audio.src = local.url; e.stream = { ...local.stream }; }
    else audio.src = streamURL(e.tid, 0, e);
    T.startAt = pos > 0.5 ? pos : 0;
    if (T.startAt) audio.currentTime = pos;
    // A position given to a stream that then failed to load is kept by the
    // element and applied to whatever loads next, so a track played after a
    // failed resume would begin part-way in. Starting from the top says so.
    else if (!nativeOut.on) { try { audio.el.currentTime = 0; } catch {} }
  }
}
// Some browsers drop a position set before the stream's header has arrived.
eachAudio("loadedmetadata", e => {
  if (e.target !== audio) return;
  if (T.startAt && Math.abs((audio.currentTime || 0) - T.startAt) > 1) audio.currentTime = T.startAt;
  T.startAt = 0;
});
function tryPlay() {
  const p = audio.play();
  if (p && p.catch) p.catch(err => {
    if (!T.want) return;
    const name = err && err.name;
    if (name === "AbortError") return; // superseded by a newer load
    if (name === "NotAllowedError") {
      // Refused. On a phone that is usually the system not handing over the
      // audio yet: a call that is still winding down, a car or headphones that
      // have only just connected. The listener did ask, so keep trying for a
      // few seconds before giving up; one press should be enough.
      if (Date.now() - T.asked < 6000) {
        clearTimeout(T.timer);
        T.timer = setTimeout(() => { if (T.want && cur()) tryPlay(); }, 400);
        return;
      }
      T.want = false; // (no one asked: the browser wants a tap first)
      if (partyOn()) party.localPaused = true; // (the party goes on; pressing play joins back in)
      T.pausedAt = T.pausedAt || Date.now();
      setState("paused");
      showToast("Press play to start.");
      return;
    }
    recover();
  });
}
function userPause() {
  if (partyOn() && !party.applying) { partyPause(); return; }
  T.want = false;
  T.asked = 0;
  T.resuming = false;
  T.pausedAt = T.pausedAt || Date.now();
  clearTimeout(T.timer);
  if (T.state === "retrying" || T.state === "failed") hideToast();
  try { audio.pause(); } catch {}
  setState("paused");
  savePosition();
}
// Something went wrong with the stream: try again from where it got to.
function recover() {
  if (!T.want || !cur()) return;
  // One failure is often reported twice (the element's error event and the
  // refused play()); the second report is not a second failure.
  if (T.state === "retrying") return;
  clearTimeout(T.timer);
  T.attempt++;
  // "auto" quality plays it safe for a while. (Not for a stream that died while
  // paused: that says nothing about the connection.)
  const poorBefore = netPoorUntil;
  if (!T.resuming) netPoorUntil = Date.now() + 10 * 60 * 1000;
  T.resuming = false;
  if (T.attempt > MAX_ATTEMPTS) {
    T.want = false;
    setState("failed");
    showToast(nativeOut.on && T.lastErr ? `${T.lastErr} Press play to try again.` : "Lost the connection to the server. Press play to try again.", true);
    return;
  }
  setState("retrying");
  showToast(navigator.onLine === false ? "Offline. Waiting for a connection" : "Reconnecting", true);
  // A queue saved a while ago can name a track the library has since lost
  // (deleted, or brought in again under a new number). No retry will bring
  // that back: say so and move on.
  const e = cur();
  if (T.attempt === 1) trackGone(e).then(gone => {
    if (!gone || cur() !== e || !T.want || partyOn()) return;
    clearTimeout(T.timer);
    netPoorUntil = poorBefore; // (a missing track says nothing about the connection)
    removeFromQueue(qIndex);
    showToast(`\u201c${e.title || "That track"}\u201d is no longer in the library. Skipped.`);
  });
  const delay = T.attempt === 1 ? 250 : Math.min(15000, 1000 * 2 ** (T.attempt - 2));
  T.timer = setTimeout(retryNow, delay);
}
// Does the server say this track does not exist? (One byte of the file itself:
// no conversion is started for the question.)
async function trackGone(e) {
  if (!e || e.kind !== "lib" || SHARE) return false;
  try {
    const r = await fetch(`/api/stream/${e.tid}`, { headers: { Range: "bytes=0-0" } });
    try { r.body && r.body.cancel(); } catch {}
    return r.status === 404;
  } catch { return false; }
}
// The listener (or waking up after a freeze) says: get it going again now.
function kickPlayback() {
  if (!T.want || !cur()) return;
  T.attempt = 0;
  T.asked = Date.now();
  hideToast();
  retryNow();
}
function retryNow() {
  clearTimeout(T.timer);
  if (!T.want || !cur()) return;
  if (navigator.onLine === false) { T.timer = setTimeout(retryNow, 3000); return; } // no point yet
  pending = null;
  setState("loading");
  loadAt(T.pos);
  tryPlay();
}
addEventListener("online", () => { if (T.want && (T.state === "retrying" || T.state === "failed")) { T.attempt = Math.min(T.attempt, 1); retryNow(); } });
addEventListener("offline", () => { if (T.want) showToast("Offline. Waiting for a connection", true); });
// Watchdog: intent says "playing" but nothing has moved for too long.
// "Too long" only means something if this page was running to see it. A phone
// freezes the page's scripts at times (in the background, under a system
// screen) while the audio itself carries on; on waking, the last progress noted
// is as old as the freeze, and taking that for a stall would tear down a stream
// that is playing fine. So a tick that arrives late starts the clock again.
let watchdogAt = Date.now();
setInterval(() => {
  const now = Date.now(), gap = now - watchdogAt, slept = gap > 2500;
  watchdogAt = now;
  if (slept) {
    T.moved = now;
    // Frozen for a good while with a stream that was still on its way: the
    // connection it was arriving over is gone. Ask again rather than wait.
    if (gap > 8000 && T.want && cur() && (T.state === "loading" || T.state === "buffering" || T.state === "retrying")) kickPlayback();
    return;
  }
  if (!T.want || !cur() || T.state === "retrying") return;
  // sitting at the end with no "ended" event: that was the end
  const d = curTrackDur(), idle = Date.now() - T.moved;
  if (!T.loading && !audio.loop && (audio.ended || (d > 0 && T.pos >= d - 0.5 && idle > 1500))) { trackEnd(); return; }
  const limit = T.resuming && T.state === "loading" ? RESUME_STALL_MS : cur().kind === "cd" ? 60000 : (STALL_MS[T.state] || 12000);
  if (idle > limit) recover();
}, 500);

// What plays after the current entry under the active mode. The queue is
// already physically shuffled, so shuffle just plays through it (looping).
function plannedNext() {
  if (!Q.length) return -1;
  if (partyOn()) return qIndex < Q.length - 1 ? qIndex + 1 : -1; // a party plays straight through
  if (playMode === "looptrack") return qIndex;
  if (qIndex < Q.length - 1) return qIndex + 1;
  return (playMode === "loopall" || playMode === "shuffle") ? 0 : -1;
}

// ---------- phones: tracks ahead are downloaded whole ----------
// A phone plays through one media element, so a track change means pointing it
// at a new stream. Done over the network, that is the weakest moment of the
// whole session: the sound has stopped, the app is usually in the background,
// and if the new stream takes more than a moment to arrive (a car in patchy
// coverage) the system suspends an app that is making no sound. Playback then
// sits frozen at the end of a song until the app is opened.
//
// So the next track is fetched in full while the current one plays, kept as a
// blob, and the change is made to that local copy: no network, no wait. If the
// original would not arrive before it is needed ("auto" quality), the download
// starts over as Opus, which is an eighth of the size. A track that never made
// it is streamed as before.
const ahead = new Map(); // track id -> { tid, state: "loading" | "ready" | "failed", fmt, url, stream, ctrl, chunks, got, type }
const AHEAD_MAX_BYTES = 160e6; // (a longer or denser file than this is streamed rather than held in memory)
function aheadReady(e) {
  const a = e && e.kind === "lib" && !nativeOut.on ? ahead.get(e.tid) : null;
  return a && a.state === "ready" ? a : null;
}
// Forget every downloaded or downloading track except these.
function aheadKeep(tids) {
  for (const [tid, a] of ahead) {
    if (tids.includes(tid)) continue;
    a.ctrl.abort();
    if (a.url) URL.revokeObjectURL(a.url);
    ahead.delete(tid);
  }
}
function aheadStart(e) {
  aheadKeep([cur()?.tid, e.tid]);
  if (e.kind !== "lib" || ahead.has(e.tid) || SHARE) return;
  const a = { tid: e.tid, state: "loading", fmt: "", url: "", stream: null, ctrl: new AbortController(), chunks: [], got: 0, type: "" };
  ahead.set(e.tid, a);
  aheadFetch(a, e);
}
async function aheadFetch(a, e) {
  let fmt = outFmt();
  for (let attempt = 0; attempt < 7 && ahead.get(e.tid) === a && !a.ctrl.signal.aborted; attempt++) {
    try {
      const r = await aheadDownload(a, e, fmt);
      if (r === "slow") { fmt = "opus128"; attempt = -1; continue; }
      return;
    } catch {
      if (a.ctrl.signal.aborted) return;
      if (navigator.onLine === false) attempt = Math.min(attempt, 2); // being offline is not the track's fault
      await new Promise(r => setTimeout(r, Math.min(8000, 1000 * 2 ** Math.max(0, attempt))));
    }
  }
  if (ahead.get(e.tid) === a) { a.state = "failed"; a.chunks = []; }
}
// One download attempt in one format. Picks up where an earlier attempt in the
// same format stopped. Resolves "slow" if it should be tried again smaller.
async function aheadDownload(a, e, fmt) {
  if (a.fmt !== fmt) { a.fmt = fmt; a.chunks = []; a.got = 0; }
  const as = { ...e };
  const keep = streamFmt;
  let url;
  try { streamFmt = fmt; url = streamURL(e.tid, 0, as); } finally { streamFmt = keep; } // (the URL for this format, whatever the setting says now)
  const res = await fetch(url, { signal: a.ctrl.signal, headers: a.got ? { Range: `bytes=${a.got}-` } : {} });
  if (!res.ok) throw new Error("status " + res.status);
  if (a.got && res.status !== 206) { a.chunks = []; a.got = 0; } // the server sent it from the top again
  const total = a.got + (Number(res.headers.get("Content-Length")) || 0);
  if (total > AHEAD_MAX_BYTES) { a.state = "failed"; a.chunks = []; a.ctrl.abort(); return "ok"; }
  a.type = res.headers.get("Content-Type") || a.type;
  const rd = res.body.getReader();
  const t0 = Date.now(), g0 = a.got;
  for (;;) {
    let timer;
    const quiet = new Promise((_, no) => { timer = setTimeout(() => no(new Error("stalled")), 25000); });
    let step;
    try { step = await Promise.race([rd.read(), quiet]); }
    catch (err) { try { rd.cancel(); } catch {} throw err; }
    finally { clearTimeout(timer); }
    if (step.done) break;
    a.chunks.push(step.value);
    a.got += step.value.length;
    // Will the original be here by the time it is wanted? If not, a smaller
    // copy that is. (Only when the choice of format is ours to make.)
    const secs = (Date.now() - t0) / 1000;
    if (fmt === "flac" && streamFmt === "auto" && total && secs > 6 && T.want && Q[plannedNext()] === e) {
      const eta = (total - a.got) / Math.max(1, (a.got - g0) / secs);
      const left = curTrackDur() - T.pos;
      if (eta > 15 && eta > left - 12) { try { rd.cancel(); } catch {} return "slow"; }
    }
  }
  if (total && a.got < total) throw new Error("cut short");
  a.url = URL.createObjectURL(new Blob(a.chunks, { type: a.type || "audio/flac" }));
  a.chunks = [];
  a.stream = as.stream || { fmt };
  a.state = "ready";
  return "ok";
}

// Preload the planned next entry into the idle element. CDs are excluded:
// prefetching would seek the single laser away from the live stream.
function prepareNext() {
  // The phone's player moves on to whatever is lined up by itself, so a track
  // that is no longer the plan has to be taken back out.
  const drop = () => { pending = null; if (nativeOut.mobile && otherEl().n.src) otherEl().unload(); };
  if (!Q.length || playMode === "looptrack") { drop(); return; }
  const ni = plannedNext();
  if (ni < 0 || ni === qIndex) { drop(); return; }
  if (pending && pending.index === ni && pending.id === (Q[ni].tid ?? Q[ni].n)) return; // already lined up
  drop();
  const e = Q[ni];
  if (e.kind === "cd") return;
  // Don't compete with the track that is playing for a thin connection: line
  // the next one up once this one is fully buffered, or is nearly over.
  const d = curTrackDur(), b = audio.buffered;
  const buffered = b && b.length ? b.end(b.length - 1) : 0;
  if (d && !(d - T.pos < (singleDeck() ? 60 : 45) || buffered >= d - 2 || nativeOut.on)) return;
  if (singleDeck()) {
    // Download the whole of the next track now, so that changing to it needs
    // nothing from the network (see "tracks ahead" below).
    pending = { el: null, index: ni, id: e.tid ?? e.n };
    aheadStart(e);
    return;
  }
  const el = otherEl();
  el.preload = "auto";
  el.loop = false;
  el.src = streamURL(e.tid, 0, e);
  pending = { el, index: ni, id: e.tid ?? e.n };
}

function markPlaying() {
  const e = cur();
  const curTid = e && e.kind === "lib" ? e.tid : null;
  const curN = e && e.kind === "cd" ? e.n : null;
  document.querySelectorAll("#expander .trk").forEach(r => {
    const on = curTid != null && Number(r.dataset.trackId) === curTid;
    r.classList.toggle("playing", on);
    r.classList.toggle("paused", on && !T.want);
  });
  document.querySelectorAll("#avTracks .trk, #arvAlbums .trk").forEach(r => {
    const on = (curTid != null && Number(r.dataset.tid) === curTid)
            || (curN != null && Number(r.dataset.cdn) === curN);
    r.classList.toggle("playing", on);
    r.classList.toggle("paused", on && !T.want);
  });
  document.querySelectorAll("#trkBody tr[data-tid]").forEach(r => {
    const on = curTid != null && Number(r.dataset.tid) === curTid;
    r.classList.toggle("playing", on);
    r.classList.toggle("paused", on && !T.want);
  });
}

// Transport play/pause. When something is loaded it toggles; when nothing is
// loaded yet (e.g. just opened a #song/ link, or highlighted a track) it starts
// from the highlighted album track, else from the current queue.
function transportPlay() {
  if (partyOn()) { partyToggle(); return; }
  if (cur() && T.want) { userPause(); return; }
  if (!cur() || (!audio.src && !resumeAt && !T.pos)) {
    // nothing loaded yet: start from the highlighted album track, else the queue
    const sel = !$("#albumView").hidden && $("#avTracks .trk.sel");
    if (sel && avRel) { playQueue(avRel, Number(sel.dataset.qi)); return; }
    if (!Q.length) { showToast("Nothing is queued. Pick an album or a track to play."); return; }
  }
  // resume: the same stream if it is still good, otherwise a fresh one from
  // where we were (after a reload, a failure, or a long time in the background)
  T.want = true;
  T.attempt = 0;
  T.moved = T.asked = Date.now();
  T.started = 0;
  hideToast();
  if (audio.src && !audio.error && T.state !== "failed") {
    // Paused a long while with part of the track still to download: the
    // connection it was coming over is probably gone. Start a fresh stream here.
    const idle = T.pausedAt ? Date.now() - T.pausedAt : 0;
    if (!nativeOut.on && !cdPlaying && idle > RESUME_FRESH_MS && !bufferedToEnd()) {
      setState("loading");
      loadAt(seekBase + (audio.currentTime || 0) || T.pos);
      tryPlay();
      return;
    }
    T.resuming = !nativeOut.on && !cdPlaying;
    setState("loading");
    tryPlay();
    return;
  }
  const at = resumeAt || T.pos;
  resumeAt = 0;
  audio.loop = playMode === "looptrack";
  setState("loading");
  loadAt(at);
  tryPlay();
  refreshPlayingUI();
}
// Jump to a time in the current track. Originals seek in place; a transcoded
// stream is restarted at the offset and displayed time is remapped.
function seekTo(target) {
  const trk = cur();
  if (!trk) return;
  if (partyOn() && !party.applying) { partySeek(target); return; }
  target = Math.max(0, target);
  T.pos = target;
  T.moved = Date.now();
  if (audio.src && !audio.error) audio.currentTime = target;
  else { loadAt(target); if (T.want) tryPlay(); }
}
$("#toggle").onclick = transportPlay;
$("#prev").onclick = () => {
  if (!cur()) return;
  if (partyOn()) { partyOp({ op: "prev" }); return; }
  T.asked = Date.now();
  if (T.pos > 3 || qIndex <= 0) seekTo(0);
  else { qIndex--; playCurrent(); }
};
$("#next").onclick = nextTrack;
function nextTrack() {
  if (!cur()) return;
  if (partyOn()) { partyOp({ op: "next" }); return; }
  T.asked = Date.now(); // always the listener (the queue moving on by itself goes through trackEnd)
  const ni = plannedNext();
  if (ni >= 0 && ni !== qIndex) { qIndex = ni; playCurrent(); return; }
  if (playMode === "looptrack") { seekTo(0); return; } // repeating one track: skip starts it over
  // Nothing to skip to. A lone track is done with: playback stops and it leaves
  // the queue. At the end of a longer queue, playback just stops there.
  if (Q.length === 1) removeFromQueue(0); else stopPlayback();
}

// Play modes: classic four-way cycle.
const PLAY_MODES = [
  ["through", "arrow-right", "play through"],
  ["loopall", "repeat", "loop all"],
  ["looptrack", "repeat-1", "loop track"],
  ["shuffle", "shuffle", "shuffle"],
];
let playMode = localStorage.getItem("polycarbonate.mode") || "through";

function paintModeBtns() {
  const m = PLAY_MODES.find(x => x[0] === playMode) || PLAY_MODES[0];
  for (const id of ["#modeBtn"]) {
    const b = $(id);
    if (!b) continue;
    b.innerHTML = icon(m[1]);
    b.title = m[2];
    b.classList.toggle("on", playMode !== "through");
  }
}
function cycleMode() {
  if (partyOn()) return;
  const i = PLAY_MODES.findIndex(x => x[0] === playMode);
  const prev = playMode;
  playMode = PLAY_MODES[(i + 1) % PLAY_MODES.length][0];
  try { localStorage.setItem("polycarbonate.mode", playMode); } catch {}
  paintModeBtns();
  audio.loop = playMode === "looptrack";
  if (playMode === "shuffle" && prev !== "shuffle") shuffleNow();
  else if (prev === "shuffle" && playMode !== "shuffle") unshuffle();
  renderQueuePanel();
  prepareNext(); // the planned next track may have changed
}
$("#modeBtn").onclick = cycleMode;
paintModeBtns();

// Space toggles playback anywhere except while typing in a field.
document.addEventListener("keydown", e => {
  if (e.code !== "Space" || e.repeat) return;
  const t = e.target;
  if (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.tagName === "SELECT" || t.isContentEditable) return;
  e.preventDefault(); // keep the page from scrolling
  transportPlay();
});

eachAudio("ended", e => { if (e.target === audio) trackEnd(); });
// The end of the current stream. Called from the "ended" event and, because
// iOS does not always send one, from the watchdog when the player is sitting
// at the end of the track.
function trackEnd() {
  if (!Q.length || T.endHandled) return;
  // A connection that drops can make a stream simply stop. If we are well short
  // of the track's real length, that was not the end: pick it up again.
  // (iOS can also report "ended" with a zero duration the moment a stream
  // starts; taking that at face value skips through the whole queue.)
  clearTimeout(T.pauseTimer);
  const d = curTrackDur();
  if (T.want && cur() && cur().kind !== "cd" && d > 0 && T.pos < d - 3) { recover(); return; }
  T.endHandled = true;
  const ni = plannedNext();
  const lined = pending && pending.index === ni && pending.el === otherEl();
  if (nativeOut.mobile && !lined && otherEl().n.src) otherEl().unload(); // (it would have started by itself)
  if (ni < 0) { // played through to the end of the queue
    T.want = false;
    setState("paused");
    return;
  }
  T.attempt = 0;
  T.pos = 0;
  T.started = Date.now();
  // Gapless path: the idle element already holds the right track.
  if (pending && pending.index === ni && pending.el === otherEl()) {
    qIndex = ni;
    audio = pending.el;
    pending = null;
    cdPlaying = null;
    seekBase = 0;
    T.moved = Date.now();
    T.endHandled = false;
    setState("loading");
    tryPlay();
    refreshPlayingUI();
    return;
  }
  qIndex = ni;
  playCurrent();
}

eachAudio("playing", onActive(() => {
  T.loading = false;
  T.moved = Date.now();
  // A start that took long on a fresh track counts as a slow connection.
  if (T.attempt === 0 && T.started && Date.now() - T.started > 6000 && cur() && cur().kind === "lib") netPoorUntil = Date.now() + 10 * 60 * 1000;
  T.started = 0;
  T.pausedAt = 0;
  T.resuming = false;
  if (T.state === "retrying" || T.state === "loading" || T.state === "buffering" || T.state === "failed") hideToast();
  T.want = true;
  setState("playing");
}));
eachAudio("timeupdate", onActive(() => {
  const t = seekBase + (audio.currentTime || 0);
  if (!T.loading && Math.abs(t - T.pos) > 0.05) { // (a stream being loaded reads 0 until it starts)
    if (t > T.pos && t - T.pos < 2 && T.state === "playing") { if (T.attempt && t > 5) T.attempt = 0; } // steady again
    T.pos = t;
    T.moved = Date.now();
    if (T.want && T.state === "buffering") setState("playing");
    // close to the end: look again the moment it should be over, instead of
    // waiting for the watchdog (keeps the gap between tracks short)
    const d = curTrackDur();
    if (d > 0 && d - t < 1.2 && !T.endTimer) T.endTimer = setTimeout(() => { T.endTimer = 0; if (T.want && !T.loading && !audio.loop && (audio.ended || audio.paused)) trackEnd(); }, Math.max(60, (d - t) * 1000 + 80));
  }
  prepareNext();
}));
eachAudio("waiting", onActive(() => {
  if (T.want && T.state === "playing") setState("buffering");
  if (cur()?.kind === "cd") showToast("Reading the disc", true);
}));
eachAudio("error", e => {
  if (e.target !== audio) { if (pending && pending.el === e.target) pending = null; return; } // a failed preload just isn't used
  if (T.want) recover();
});
// A pause we did not ask for (the system took the audio away: a call, another
// app, the car disconnecting) is still a pause: reflect it instead of fighting it.
// (Decided a moment later: a track that ends also reports a pause first.)
eachAudio("pause", onActive(() => {
  savePosition();
  clearTimeout(T.pauseTimer);
  if (T.loading || audio.ended || !T.want || T.state === "retrying") return;
  T.pauseTimer = setTimeout(() => {
    if (!T.want || T.loading || T.state === "retrying" || !audio.paused || audio.ended) return;
    T.want = false;
    if (partyOn()) party.localPaused = true;
    T.pausedAt = T.pausedAt || Date.now();
    setState("paused");
  }, 150);
}));
// ...and a play we did not start (a media key acting on the element directly).
// On a phone this is the system handing the audio back after a call. The
// stream has sat idle for as long as the call took, so it gets the same short
// leash as any other resume.
eachAudio("play", onActive(() => { if (!T.want) { if (partyOn()) party.localPaused = false; T.want = true; T.moved = T.asked = Date.now(); T.resuming = !T.loading && !nativeOut.on && !cdPlaying; setState("loading"); } }));
{ let lastSave = 0; eachAudio("timeupdate", onActive(() => { const n = Date.now(); if (n - lastSave > 5000) { lastSave = n; savePosition(); } })); }
// Coming back to the app: make sure what's shown is what's happening.
document.addEventListener("visibilitychange", () => { if (!document.hidden) { paintTransport(); if (cur()) paintSeek(curTrackDur() ? Math.min(1, (seekBase + (audio.currentTime || 0)) / curTrackDur()) : 0); } });

// CD stream buffer health, shown beside the clock while a disc plays.
function paintBuf() {
  const el = $("#bufHealth");
  if (cur()?.kind !== "cd" || !audio.buffered.length) { el.hidden = true; return; }
  const ahead = Math.max(0, audio.buffered.end(audio.buffered.length - 1) - (audio.currentTime || 0));
  el.hidden = false;
  el.textContent = `buf ${ahead.toFixed(1)}s`;
  el.classList.toggle("bufLow", ahead < 2);
}
eachAudio("progress", onActive(paintBuf));
eachAudio("timeupdate", onActive(paintBuf));
// Seek bar: scrub by dragging; the anchor thumb appears on hover/drag only.
const npBar = $("#npBar");
let scrubbing = false;

function paintSeek(frac) {
  const d = curTrackDur();
  $("#npProgress").style.width = `${frac * 100}%`;
  $("#npThumb").style.left = `${frac * 100}%`;
  $("#npCur").textContent = fmtSec(frac * d);
  $("#npDur").textContent = fmtSec(d);
}
function barFrac(e) {
  const r = npBar.getBoundingClientRect();
  return Math.min(1, Math.max(0, (e.clientX - r.left) / r.width));
}
eachAudio("timeupdate", onActive(() => {
  const d = curTrackDur();
  if (scrubbing || !d) return;
  paintSeek((seekBase + (audio.currentTime || 0)) / d);
}));
npBar.addEventListener("pointerdown", e => {
  if (!curTrackDur()) return;
  scrubbing = true;
  npBar.classList.add("dragging");
  npBar.setPointerCapture(e.pointerId);
  paintSeek(barFrac(e));
});
npBar.addEventListener("pointermove", e => { if (scrubbing) paintSeek(barFrac(e)); });
npBar.addEventListener("pointerup", e => {
  if (!scrubbing) return;
  scrubbing = false;
  npBar.classList.remove("dragging");
  const target = barFrac(e) * curTrackDur();
  if (!audio.src) { if (cur()) resumeAt = target; return; } // restored, not started yet
  seekTo(target);
});

// ---------- misc ----------

function fmtSec(s) {
  s = Math.floor(s || 0);
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}
function fmtDur(ms) { return fmtSec(ms / 1000); }
function fmtCodec(t) {
  if (!t.codec) return "";
  if (t.codec === "dsd" && t.sampleRate) {
    const mult = Math.round(t.sampleRate / 44100); // DSD64/128/256…
    return `DSD${mult} 1-bit/${(t.sampleRate / 1e6).toFixed(2)} MHz`;
  }
  let s = t.codec.toUpperCase();
  if (t.bits) s += ` ${t.bits}-bit`;
  if (t.sampleRate) s += `/${(t.sampleRate / 1000).toFixed(t.sampleRate % 1000 ? 1 : 0)} kHz`;
  return s;
}

window.addEventListener("resize", () => closeExpander());

// Tile captions marquee on hover when overflowing, like the transport bar.
let marqTile = null;
function clearTileMarquee() {
  if (!marqTile) return;
  for (const m of marqTile.querySelectorAll(".mq.scrolling")) {
    m.classList.remove("scrolling");
  }
  for (const p of marqTile.querySelectorAll(".mqBox")) {
    p.classList.remove("mqBox");
  }
  marqTile = null;
}
grid.addEventListener("pointerover", e => {
  const tile = e.target.closest?.(".tile");
  if (tile === marqTile) return;
  clearTileMarquee();
  if (!tile) return;
  marqTile = tile;
  for (const sel of [".t1", ".t2a"]) {
    const p = tile.querySelector(sel);
    const m = p?.querySelector(".mq");
    if (!m) continue;
    const over = m.scrollWidth - p.clientWidth;
    if (over > 4) {
      m.style.setProperty("--mqd", `-${over + 10}px`);
      m.style.animationDuration = `${Math.max(3, over / 30)}s`;
      m.classList.add("scrolling");
      p.classList.add("mqBox");
    }
  }
});
grid.addEventListener("pointerout", e => {
  if (marqTile && !marqTile.contains(e.relatedTarget)) clearTileMarquee();
});

// Pointer-driven tilt on album covers (delegated; ±5° toward the cursor).
let tiltCover = null;
grid.addEventListener("pointermove", e => {
  const cover = e.target.closest?.(".cover");
  // Only reset the tilt on leave; keep the sheen where the cursor last was so
  // it fades out in place instead of snapping back to center.
  if (cover !== tiltCover && tiltCover) {
    for (const p of ["--rx", "--ry"]) tiltCover.style.removeProperty(p);
  }
  tiltCover = cover;
  if (!cover) return;
  const r = cover.getBoundingClientRect();
  const px = (e.clientX - r.left) / r.width;   // 0..1
  const py = (e.clientY - r.top) / r.height;
  cover.style.setProperty("--ry", `${((px - 0.5) * 10).toFixed(2)}deg`);
  cover.style.setProperty("--rx", `${((0.5 - py) * 10).toFixed(2)}deg`);
  cover.style.setProperty("--mx", `${(px * 100).toFixed(1)}%`);
  cover.style.setProperty("--my", `${(py * 100).toFixed(1)}%`);
});
grid.addEventListener("pointerleave", () => {
  if (tiltCover) {
    for (const p of ["--rx", "--ry"]) tiltCover.style.removeProperty(p);
    tiltCover = null;
  }
});

// Top bar tracks scroll 1:1 (iOS-toolbar style): it slides up by exactly the
// scroll delta so it feels glued to momentum/smooth scrolling, rather than
// snapping on a threshold.
const hdrEl = document.querySelector("header");
let lastScrollY = window.scrollY;
let hdrOffset = 0; // px the header is pushed up; 0 shown, full = hidden
function applyHeader() {
  const h = hdrEl.offsetHeight || 48;
  const o = Math.min(h, Math.max(0, hdrOffset));
  hdrEl.style.transform = `translateY(${-o}px)`;
  hdrEl.style.opacity = String(1 - o / h);
  hdrEl.style.pointerEvents = o > h - 4 ? "none" : "";
  // while it is away, the strip at the top of the screen takes a tap to bring it back
  document.documentElement.classList.toggle("hdrGone", o > h - 4);
}
// (The strip is a pseudo-element of <html>, so a tap on it arrives as a click
// on the root element itself.)
document.documentElement.addEventListener("click", e => {
  if (e.target !== document.documentElement || hdrOffset === 0) return;
  hdrOffset = 0;
  applyHeader();
});
window.addEventListener("scroll", () => {
  const y = window.scrollY;
  const dy = y - lastScrollY;
  lastScrollY = y;
  // (Phones collapse it too; a tap on the top edge or any downward swipe brings
  // it back, see the gesture section.)
  const menusOpen = [...document.querySelectorAll("#appMenuDrop, #filterMenu, #sortMenu")].some(m => !m.hidden);
  if (menusOpen || y <= 0) hdrOffset = 0;
  else hdrOffset = Math.min(hdrEl.offsetHeight || 48, Math.max(0, hdrOffset + dy));
  applyHeader();
}, { passive: true });

// Art URLs get a per-id version stamp so replaced covers bust the cache.
const artVer = {};
// Cover art URL. `cssPx` is the size it will be shown at; the server keeps
// downscaled copies in these buckets and we ask for the smallest that covers
// cssPx at this screen's pixel density (omit cssPx for the original). The
// version token makes each URL immutable, so the browser never re-asks.
const ART_SIZES = [96, 192, 384, 768, 1200];
function artURL(id, cssPx) {
  const q = [];
  if (cssPx) {
    const need = cssPx * Math.min(window.devicePixelRatio || 1, 3);
    const s = ART_SIZES.find(x => x >= need);
    if (s) q.push(`s=${s}`);
  }
  if (SHARE) return `/api/share/${SHARE}/art/${id}` + (q.length ? `?${q.join("&")}` : "");
  const v = artVer[id] || artV.get(id);
  if (v) q.push(`v=${v}`);
  q.push(tokQ());
  return api(`/api/art/${id}`) + (q.length ? `?${q.join("&")}` : "");
}

// ---------- modal ----------

const modal = $("#modal");
const modalBox = $("#modalBox");
modal.onclick = e => { if (e.target === modal) closeModal(); };
document.addEventListener("keydown", e => { if (e.key === "Escape") closeModal(); });
function openModal(html) { modalBox.innerHTML = html; modal.hidden = false; }
function closeModal() { modal.hidden = true; modalBox.innerHTML = ""; }

// After an edit, the release row is re-created with a new id: reload the
// grid and reopen the expander at the new tile.
async function refreshAndReopen(newId) {
  closeModal();
  closeExpander();
  await loadReleases();
  const tile = grid.querySelector(`.tile[data-id="${newId}"]`);
  const rel = releases.find(r => r.id === newId);
  if (tile && rel) toggleExpander(tile, rel);
}

// ---------- tag editor ----------

const SUGGESTED_KEYS = [
  "ALBUM", "ALBUMARTIST", "ALBUMARTISTSORT", "ARTIST", "ARTISTSORT", "DATE",
  "ORIGINALDATE", "GENRE", "COMPOSER", "CONDUCTOR", "PERFORMER", "ENSEMBLE",
  "LABEL", "CATALOGNUMBER", "BARCODE", "MEDIA", "RELEASECOUNTRY", "COMMENT",
  "RECORDINGDATE", "DISCNUMBER", "DISCTOTAL", "TRACKTOTAL",
  // the other form of a name (see "Names" in Settings)
  "ALBUM_TRANSLATED", "ALBUM_ORIGINAL", "ALBUMARTIST_TRANSLATED", "ALBUMARTIST_ORIGINAL",
];
// The three layers a track's title and artist can be edited in.
const NAME_LAYERS = [["", "As tagged"], ["_ORIGINAL", "Original"], ["_TRANSLATED", "Translated"]];

async function openTagEditor(relId) {
  openModal(`<div class="mhead"><h3>Edit tags</h3></div><div class="mbody">Loading…</div>`);
  const data = await (await fetch(`/api/releases/${relId}/tags`)).json();
  const rel = data.release;

  // Album-level = keys whose full value-set is identical on every track.
  const perTrack = data.tracks.map(t => t.tags);
  const keySet = sig => JSON.stringify(sig);
  const albumPairs = [];
  const seen = new Set();
  for (const [k] of perTrack[0] || []) {
    if (seen.has(k)) continue;
    seen.add(k);
    if (["TITLE", "TRACKNUMBER", "TRACK", "ARTIST"].includes(k) || /^(TITLE|ARTIST)_(ORIGINAL|TRANSLATED)$/.test(k)) continue;
    const sig0 = keySet((perTrack[0] || []).filter(p => p[0] === k).map(p => p[1]));
    if (perTrack.every(tt => keySet(tt.filter(p => p[0] === k).map(p => p[1])) === sig0)) {
      for (const [, v] of (perTrack[0] || []).filter(p => p[0] === k)) albumPairs.push([k, v]);
    }
  }
  const editable = data.tracks.some(t => t.editable);

  const rows = albumPairs.map(([k, v]) => tagRow(k, v)).join("");
  const trackRows = data.tracks.map(t => {
    const tag = n => (t.tags.find(p => p[0] === n) || [, ""])[1];
    return `<tr data-tid="${t.id}" data-editable="${t.editable}">
      <td class="tno">${esc(tag("TRACKNUMBER"))}</td>
      <td><input class="ti-title" value="${esc(tag("TITLE"))}" ${t.editable ? "" : "disabled"}></td>
      <td><input class="ti-artist" value="${esc(tag("ARTIST"))}" ${t.editable ? "" : "disabled"}></td>
      <td class="tfile" title="${esc(t.file)}">${esc(t.file)}</td></tr>`;
  }).join("");

  openModal(`
    <div class="mhead">
      <h3>Edit tags <span class="mhSub">${esc(rel.album)}</span></h3>
      <button id="mClose">${icon("x")}</button>
    </div>
    <div class="mbody">
      ${editable ? "" : `<p class="warn">Tags can't be written to this kind of file.</p>`}
      <h4>Album tags <span class="hint">(applied to every track; duplicate a key for multiple values)</span></h4>
      <table class="tagTable"><tbody id="tagRows">${rows}</tbody></table>
      <button id="addTag" class="act">+ add tag</button>
      <datalist id="tagKeys">${SUGGESTED_KEYS.map(k => `<option value="${k}">`).join("")}</datalist>
      <h4>Tracks</h4>
      <table class="trkTable">
        <thead><tr><th>#</th><th>Title</th><th>Artist</th>
          <th><select id="trkLayer" title="which form of the titles and artists these columns edit">${NAME_LAYERS.map(([v, n]) => `<option value="${v}">${n}</option>`).join("")}</select></th></tr></thead>
        <tbody id="trkRows">${trackRows}</tbody>
      </table>
      <div class="mfoot">
        <span id="mStatus"></span>
        <button id="mSave" class="primary" ${editable ? "" : "disabled"}>Save to files</button>
      </div>
    </div>`);

  $("#mClose").onclick = closeModal;
  $("#addTag").onclick = () => {
    $("#tagRows").insertAdjacentHTML("beforeend", tagRow("", ""));
    wireRemoves();
  };
  wireRemoves();

  const originalKeys = new Set(albumPairs.map(p => p[0]));
  // Titles and artists per layer: as loaded, and as edited so far. The inputs
  // show one layer at a time; switching stores what was typed and shows the next.
  const origTrack = {}, nowTrack = {};
  for (const t of data.tracks) {
    const tag = n => (t.tags.find(p => p[0] === n) || [, ""])[1];
    origTrack[t.id] = {}; nowTrack[t.id] = {};
    for (const [sfx] of NAME_LAYERS) {
      origTrack[t.id]["TITLE" + sfx] = nowTrack[t.id]["TITLE" + sfx] = tag("TITLE" + sfx);
      origTrack[t.id]["ARTIST" + sfx] = nowTrack[t.id]["ARTIST" + sfx] = tag("ARTIST" + sfx);
    }
  }
  let layer = "";
  const stashLayer = () => {
    for (const tr of document.querySelectorAll("#trkRows tr")) {
      const tid = Number(tr.dataset.tid);
      nowTrack[tid]["TITLE" + layer] = tr.querySelector(".ti-title").value;
      nowTrack[tid]["ARTIST" + layer] = tr.querySelector(".ti-artist").value;
    }
  };
  $("#trkLayer").onchange = e => {
    stashLayer();
    layer = e.target.value;
    for (const tr of document.querySelectorAll("#trkRows tr")) {
      const tid = Number(tr.dataset.tid);
      tr.querySelector(".ti-title").value = nowTrack[tid]["TITLE" + layer];
      tr.querySelector(".ti-artist").value = nowTrack[tid]["ARTIST" + layer];
      // (what the other layer says, as a hint of what goes here)
      tr.querySelector(".ti-title").placeholder = layer ? nowTrack[tid].TITLE : "";
      tr.querySelector(".ti-artist").placeholder = layer ? nowTrack[tid].ARTIST : "";
    }
  };

  $("#mSave").onclick = async () => {
    stashLayer();
    const set = {};
    for (const tr of document.querySelectorAll("#tagRows tr")) {
      const k = tr.querySelector(".tk").value.trim().toUpperCase();
      const v = tr.querySelector(".tv").value;
      if (!k || v.trim() === "") continue;
      (set[k] ||= []).push(v);
    }
    const remove = [...originalKeys].filter(k => !(k in set));
    const tracks = [];
    for (const tr of document.querySelectorAll("#trkRows tr")) {
      if (tr.dataset.editable !== "true") continue;
      const tid = Number(tr.dataset.tid);
      const tset = {}, trem = [];
      for (const k of Object.keys(nowTrack[tid])) {
        const v = nowTrack[tid][k];
        if (v !== origTrack[tid][k]) { if (v.trim()) tset[k] = [v]; else trem.push(k); }
      }
      if (Object.keys(tset).length || trem.length) tracks.push({ id: tid, set: tset, remove: trem });
    }
    $("#mStatus").textContent = "Writing…";
    const resp = await fetch(`/api/releases/${relId}/tags`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ album: { set, remove }, tracks }),
    });
    const body = await resp.json();
    if (!resp.ok) { $("#mStatus").textContent = body.error || "failed"; return; }
    refreshAndReopen(body.release.id);
  };
}

function tagRow(k, v) {
  return `<tr>
    <td><input class="tk" list="tagKeys" value="${esc(k)}" placeholder="KEY"></td>
    <td><input class="tv" value="${esc(v)}" placeholder="value"></td>
    <td><button class="rm" title="Remove">${icon("x")}</button></td></tr>`;
}
function wireRemoves() {
  document.querySelectorAll("#tagRows .rm").forEach(b => b.onclick = () => b.closest("tr").remove());
}
function esc(s) {
  return String(s ?? "").replace(/[&<>"']/g, c =>
    ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
}

// Metadata fragments separated by spacing, not punctuation (see DESIGN.md).
function sepSpans(parts) {
  return parts.filter(Boolean).map(p => `<span class="mPart">${esc(p)}</span>`).join("");
}

// ---------- art finder ----------

async function openArtFinder(relId) {
  const rel = releases.find(r => r.id === relId);
  openModal(`
    <div class="mhead">
      <h3>Find art <span class="mhSub">${esc(rel?.album || "")}</span></h3>
      <button id="mClose">${icon("x")}</button>
    </div>
    <div class="mbody">
      <div class="artSearch">
        <input id="artQ" placeholder="Search MusicBrainz…" value="${esc(rel ? rel.album : "")}">
        <button id="artGo" class="act">Search</button>
        <label class="hint"><input type="checkbox" id="artEmbed"> also embed into FLAC files</label>
      </div>
      <div id="artGrid" class="artGrid">Searching…</div>
    </div>`);
  $("#mClose").onclick = closeModal;
  const search = async q => {
    $("#artGrid").textContent = "Searching…";
    const url = `/api/releases/${relId}/artsearch` + (q ? `?q=${encodeURIComponent(q)}` : "");
    const resp = await fetch(url);
    const cands = await resp.json();
    if (!resp.ok) { $("#artGrid").textContent = cands.error || "search failed"; return; }
    if (!cands.length) { $("#artGrid").textContent = "No results."; return; }
    const box = $("#artGrid");
    box.innerHTML = "";
    for (const c of cands) {
      const card = document.createElement("div");
      card.className = "artCard";
      card.innerHTML = `<img loading="lazy" src="${esc(c.thumb || "")}">
        <div class="ac1">${esc(c.title)}</div>
        <div class="ac2">${sepSpans([c.artist, c.date, c.country, c.format, c.tracks ? c.tracks + " trk" : "", c.label, c.catno, c.barcode])}</div>`;
      card.querySelector("img").onerror = () => card.classList.add("noimg");
      card.onclick = async () => {
        card.classList.add("busy");
        const resp = await fetch(`/api/releases/${relId}/art`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ mbid: c.id, embed: $("#artEmbed").checked }),
        });
        const body = await resp.json();
        if (!resp.ok) { card.classList.remove("busy"); alert(body.error || "failed"); return; }
        artVer[body.release.id] = Date.now();
        refreshAndReopen(body.release.id);
      };
      box.appendChild(card);
    }
  };
  $("#artGo").onclick = () => search($("#artQ").value);
  $("#artQ").addEventListener("keydown", e => { if (e.key === "Enter") search($("#artQ").value); });
  search("");
}

// ---------- metadata match ----------

const DIFF_FIELDS = [
  ["ALBUM", d => d.album],
  ["ALBUMARTIST", d => d.albumArtist],
  ["ALBUMARTISTSORT", d => d.albumArtistSort],
  ["DATE", d => d.date],
  ["ORIGINALDATE", d => d.originalDate],
  ["LABEL", d => d.label],
  ["CATALOGNUMBER", d => d.catno],
  ["BARCODE", d => d.barcode],
  ["MEDIA", d => d.media],
  ["RELEASECOUNTRY", d => d.country],
  ["GENRE", d => (d.genres || []).join("; ")],
];

async function openMatchModal(relId) {
  const rel = releases.find(r => r.id === relId);
  openModal(`
    <div class="mhead">
      <h3>Match metadata <span class="mhSub">${esc(rel?.album || "")}</span></h3>
      <button id="mClose">${icon("x")}</button>
    </div>
    <div class="mbody">
      <div class="artSearch">
        <select id="mmSource">
          <option value="discogs">Discogs</option>
          <option value="mb">MusicBrainz</option>
        </select>
        <input id="mmAlbum" placeholder="Album" value="${esc(rel?.album || "")}">
        <input id="mmArtist" placeholder="Artist" value="${esc(rel && !rel.isVarious ? rel.albumArtist : "")}">
        <input id="mmCode" placeholder="UPC / cat#" title="Barcode or catalog number. Overrides text search">
        <input id="mmMatrix" placeholder="Matrix / runout" title="Hub imprint (Discogs only): the most precise identifier; overrides everything else">
        <button id="mmGo" class="act">Search</button>
      </div>
      <div id="mmResults" class="mmResults"></div>
      <div id="mmDetail"></div>
    </div>`);
  $("#mClose").onclick = closeModal;

  const search = async () => {
    $("#mmDetail").innerHTML = "";
    $("#mmResults").textContent = "Searching…";
    const src = $("#mmSource").value;
    const code = $("#mmCode").value.trim();
    const matrix = $("#mmMatrix").value.trim();
    const isBarcode = /^[\d\s\-]{8,}$/.test(code);
    const u = `/api/releases/${relId}/match?source=${src}` +
      `&album=${encodeURIComponent($("#mmAlbum").value)}&artist=${encodeURIComponent($("#mmArtist").value)}` +
      (code ? (isBarcode ? `&barcode=${encodeURIComponent(code)}` : `&catno=${encodeURIComponent(code)}`) : "") +
      (matrix ? `&matrix=${encodeURIComponent(matrix)}` : "");
    const resp = await fetch(u);
    const cands = await resp.json();
    if (!resp.ok) { $("#mmResults").textContent = cands.error || "search failed"; return; }
    if (!cands.length) { $("#mmResults").textContent = "No results."; return; }
    const box = $("#mmResults");
    box.innerHTML = "";
    for (const c of cands) {
      const row = document.createElement("div");
      row.className = "mmRow";
      row.innerHTML = `<img loading="lazy" src="${esc(c.thumb || "")}">
        <div class="mmMain">
          <div class="ac1">${esc(c.title)}${c.artist ? ` <span class="mmArtist">${esc(c.artist)}</span>` : ""}
            ${c.note ? `<span class="mmNote">[${esc(c.note)}]</span>` : ""}</div>
          <div class="ac2">${sepSpans([c.date, c.country, c.format, c.label, c.catno,
            c.barcode ? "UPC " + c.barcode : "", c.tracks ? c.tracks + " trk" : "",
            c.have ? c.have.toLocaleString() + " have" : ""])}</div>
        </div>
        ${c.url ? `<a class="mmLink" href="${esc(c.url)}" target="_blank" rel="noreferrer" title="Open source page">${icon("external-link")}</a>` : ""}`;
      row.querySelector("img").onerror = e => e.target.style.visibility = "hidden";
      row.querySelector(".mmLink")?.addEventListener("click", e => e.stopPropagation());
      row.onclick = () => loadDetail(c);
      box.appendChild(row);
    }
    if (src === "discogs") enrichDiscogsRows(cands, box);
  };

  // Discogs search rows often need the full record to tell pressings apart
  // (format free-text like "ARC Pressing", first line of notes). Enrich the
  // rendered rows one by one; the server paces Discogs calls.
  let enrichGen = 0;
  async function enrichDiscogsRows(cands, box) {
    const gen = ++enrichGen;
    for (let i = 0; i < cands.length; i++) {
      const row = box.children[i];
      if (gen !== enrichGen || !row || !row.isConnected) return;
      try {
        const resp = await fetch(`/api/match/details?source=discogs&id=${encodeURIComponent(cands[i].id)}&lite=1`);
        if (!resp.ok) continue;
        const d = await resp.json();
        if (gen !== enrichGen || !row.isConnected) return;
        const bits = [];
        if (d.mediaDesc && d.mediaDesc !== "Album") bits.push(d.mediaDesc);
        const note = (d.notes || "").split("\n").map(s => s.trim()).filter(Boolean)[0] || "";
        if (note) bits.push(note.length > 130 ? note.slice(0, 127) + "…" : note);
        if (bits.length) {
          const div = document.createElement("div");
          div.className = "mmExtra";
          div.innerHTML = sepSpans(bits);
          row.querySelector(".mmMain").appendChild(div);
        }
      } catch { /* keep enriching remaining rows */ }
    }
  }

  const loadDetail = async c => {
    $("#mmDetail").innerHTML = "Loading details…";
    const [dResp, tResp] = await Promise.all([
      fetch(`/api/match/details?source=${c.source}&id=${encodeURIComponent(c.id)}`),
      fetch(`/api/releases/${relId}/tags`),
    ]);
    const det = await dResp.json();
    if (!dResp.ok) { $("#mmDetail").textContent = det.error || "failed"; return; }
    const tagData = await tResp.json();

    // Current album-level value per key (first value wins, GENREs joined).
    const current = {};
    const t0 = tagData.tracks[0]?.tags || [];
    for (const key of DIFF_FIELDS.map(f => f[0])) {
      const vals = t0.filter(p => p[0] === key).map(p => p[1]);
      current[key] = key === "GENRE" ? vals.join("; ") : (vals[0] || "");
    }

    const idKey = det.source === "discogs" ? "DISCOGS_RELEASE_ID" : "MUSICBRAINZ_ALBUMID";
    const rows = [];
    for (const [key, getv] of DIFF_FIELDS) {
      const prop = (getv(det) || "").trim();
      if (!prop && !current[key]) continue;
      const same = prop === current[key];
      rows.push(`<tr>
        <td><input type="checkbox" class="dfCk" data-key="${key}" ${prop && !same ? "checked" : ""} ${prop ? "" : "disabled"}></td>
        <td class="dfKey">${key}${key === "MEDIA" && det.mediaDesc ? ` <span class="hint">(${esc(det.mediaDesc)})</span>` : ""}</td>
        <td class="dfCur">${esc(current[key] || "—")}</td>
        <td class="dfNew ${same ? "dfSame" : ""}">${esc(prop || "—")}</td></tr>`);
    }
    rows.push(`<tr>
      <td><input type="checkbox" class="dfCk" data-key="${idKey}" checked></td>
      <td class="dfKey">${idKey}</td><td class="dfCur"></td><td class="dfNew">${esc(det.id)}</td></tr>`);

    // Track titles.
    const nLocal = tagData.tracks.length, nRemote = (det.tracks || []).length;
    let trackSection;
    if (nLocal === nRemote && nLocal > 0) {
      const diffs = det.tracks.map((dt, i) => {
        const cur = (tagData.tracks[i].tags.find(p => p[0] === "TITLE") || [, ""])[1];
        return cur !== dt.title ? `<div class="mmTd"><span>${i + 1}.</span> ${esc(cur)} <b>→</b> ${esc(dt.title)}</div>` : "";
      }).filter(Boolean);
      trackSection = diffs.length
        ? `<label><input type="checkbox" id="dfTracks" checked> apply track titles (${diffs.length} change${diffs.length > 1 ? "s" : ""})</label>
           <div class="mmTdiffs">${diffs.join("")}</div>`
        : `<span class="hint">track titles already match</span>`;
    } else {
      trackSection = `<span class="warn">track count differs (local ${nLocal}, ${det.source} ${nRemote}): titles not applied</span>`;
    }

    $("#mmDetail").innerHTML = `
      <h4>Proposed tags <a class="hint" href="${esc(det.url)}" target="_blank" rel="noreferrer">view on ${det.source === "discogs" ? "Discogs" : "MusicBrainz"} ${icon("external-link")}</a></h4>
      <table class="trkTable dfTable">
        <thead><tr><th></th><th>Tag</th><th>Current</th><th>Proposed</th></tr></thead>
        <tbody>${rows.join("")}</tbody>
      </table>
      <div class="mmOpts">
        ${trackSection}
        ${det.coverUrl ? `<label><input type="checkbox" id="dfCover"> set cover art from this release</label>` : ""}
      </div>
      <div class="mfoot"><span id="mStatus"></span><button id="dfApply" class="primary">Apply to files</button></div>`;

    $("#dfApply").onclick = async () => {
      const set = {};
      for (const ck of document.querySelectorAll(".dfCk:checked")) {
        const key = ck.dataset.key;
        if (key === idKey) { set[key] = [det.id]; continue; }
        const field = DIFF_FIELDS.find(f => f[0] === key);
        const v = (field[1](det) || "").trim();
        if (!v) continue;
        set[key] = key === "GENRE" ? det.genres : [v];
      }
      const tracks = [];
      if ($("#dfTracks")?.checked && nLocal === nRemote) {
        det.tracks.forEach((dt, i) => {
          const cur = (tagData.tracks[i].tags.find(p => p[0] === "TITLE") || [, ""])[1];
          if (tagData.tracks[i].editable && dt.title && cur !== dt.title) {
            tracks.push({ id: tagData.tracks[i].id, set: { TITLE: [dt.title] }, remove: [] });
          }
        });
      }
      $("#mStatus").textContent = "Writing tags…";
      const resp = await fetch(`/api/releases/${relId}/tags`, {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ album: { set, remove: [] }, tracks }),
      });
      const body = await resp.json();
      if (!resp.ok) { $("#mStatus").textContent = body.error || "failed"; return; }
      let newId = body.release.id;
      if ($("#dfCover")?.checked && det.coverUrl) {
        $("#mStatus").textContent = "Fetching cover…";
        const aResp = await fetch(`/api/releases/${newId}/art`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ url: det.coverUrl }),
        });
        const aBody = await aResp.json();
        if (aResp.ok) { newId = aBody.release.id; artVer[newId] = Date.now(); }
        else { $("#mStatus").textContent = "tags saved; cover failed: " + (aBody.error || ""); }
      }
      refreshAndReopen(newId);
    };
  };

  $("#mmGo").onclick = search;
  for (const id of ["mmAlbum", "mmArtist", "mmCode", "mmMatrix"]) {
    $("#" + id).addEventListener("keydown", e => { if (e.key === "Enter") search(); });
  }
  search();
}

// ---------- history / journal ----------

async function openHistory(relId) {
  openModal(`<div class="mhead"><h3>Edit history</h3><button id="mClose">${icon("x")}</button></div><div class="mbody">Loading…</div>`);
  const entries = await (await fetch(`/api/releases/${relId}/journal`)).json();
  const rel = releases.find(r => r.id === relId);

  const changedKeys = e => {
    if (!e.before || !e.after) return "";
    const sig = pairs => { const m = {}; for (const [k, v] of pairs) (m[k] ||= []).push(v); return m; };
    const b = sig(e.before), a = sig(e.after);
    const keys = new Set([...Object.keys(b), ...Object.keys(a)]);
    return [...keys].filter(k => JSON.stringify(b[k]) !== JSON.stringify(a[k])).join(", ");
  };

  const rows = entries.map(e => `
    <tr>
      <td class="hTs">${new Date(e.ts).toLocaleString()}</td>
      <td class="hOp">${e.op}</td>
      <td class="hFile" title="${esc(e.path)}">${esc(e.path.split(/[\\/]/).pop())}</td>
      <td class="hKeys">${esc(changedKeys(e))}</td>
      <td>${e.before ? `<button class="act hRevert" data-id="${e.id}">Revert</button>` : ""}</td>
    </tr>`).join("");

  openModal(`
    <div class="mhead"><h3>Edit history <span class="mhSub">${esc(rel?.album || "")}</span></h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody">
      ${entries.length ? `
        <div class="mmOpts">
          <button id="hRevertAll" class="act">${icon("undo-2")} Revert album to state before first edit</button>
        </div>
        <table class="trkTable">
          <thead><tr><th>When</th><th>Op</th><th>File</th><th>Changed</th><th></th></tr></thead>
          <tbody>${rows}</tbody>
        </table>` : `<p class="hint">No recorded edits for this album. (Edits made before the journal existed were not captured.)</p>`}
      <span id="mStatus"></span>
    </div>`);
  $("#mClose").onclick = closeModal;

  document.querySelectorAll(".hRevert").forEach(b => b.onclick = async () => {
    $("#mStatus").textContent = "Reverting…";
    const resp = await fetch("/api/journal/revert", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id: b.dataset.id }),
    });
    const body = await resp.json();
    if (!resp.ok) { $("#mStatus").textContent = body.error || "failed"; return; }
    refreshAndReopen(body.release.id);
  });
  $("#hRevertAll") && ($("#hRevertAll").onclick = async () => {
    $("#mStatus").textContent = "Reverting all…";
    const resp = await fetch(`/api/releases/${relId}/journal/revertall`, { method: "POST" });
    const body = await resp.json();
    if (!resp.ok) { $("#mStatus").textContent = body.error || "failed"; return; }
    refreshAndReopen(body.release.id);
  });
}

// ---------- audio analysis ----------

const fmtN = (v, d = 1, suffix = "") => v == null ? "–" : v.toFixed(d) + suffix;

const AN_HEAD = `<thead><tr><th>#</th><th>Title</th>
  <th title="TT dynamic range">DR</th>
  <th title="R128 integrated loudness">LUFS</th>
  <th title="true peak, 4x oversampled">dBTP</th>
  <th title="L/R correlation">Corr</th>
  <th title="interchannel time skew (confidence)">Az µs</th>
  <th title="spectral cutoff">kHz</th>
  <th title="flat-top clipping runs">Clip</th></tr></thead>`;

function analysisCells(a) {
  return a ? [
    a.dr == null ? "–" : `DR${Math.round(a.dr)}`,
    fmtN(a.lufs, 1),
    fmtN(a.truePeakDb, 2),
    fmtN(a.corr, 2),
    a.azimuthUs == null ? "–" : `${a.azimuthUs.toFixed(1)}<span class="anConf"> (${fmtN(a.azimuthConf, 2)})</span>`,
    a.cutoffHz == null ? "–" : (a.cutoffHz / 1000).toFixed(1),
    a.clipRuns || "",
  ] : ["–", "–", "–", "–", "–", "–", ""];
}

function analysisTable(data) {
  const al = data.album;
  const albumCells = [
    al.dr == null ? "–" : `DR${Math.round(al.dr)}`,
    fmtN(al.lufs, 1),
    al.truePeakDb == null ? "–" : al.truePeakDb.toFixed(2),
    "",
    al.azimuthUs == null ? "–" : al.azimuthUs.toFixed(1),
    al.cutoffMin == null ? "–" : (al.cutoffMin / 1000).toFixed(1),
    al.clipRuns || "",
  ];
  const albumRow = `<tr class="anAlbumRow"><td></td><td class="anT">Album</td>
    ${albumCells.map(c => `<td>${c}</td>`).join("")}</tr>`;
  const rows = data.tracks.map(t => {
    const c = analysisCells(t.analysis);
    return `<tr><td class="tno">${trackNoOf(t)}</td><td class="anT">${esc(t.title)}</td>
      ${c.map(x => `<td>${x}</td>`).join("")}</tr>`;
  }).join("");
  return `<table class="trkTable anTable">${AN_HEAD}<tbody>${albumRow}${rows}</tbody></table>`;
}

let anPollTimer = null;

async function openAnalysis(relId, compareId) {
  clearTimeout(anPollTimer);
  const data = await (await fetch(`/api/releases/${relId}/analysis`)).json();
  let cmp = null;
  if (compareId) {
    cmp = await (await fetch(`/api/releases/${compareId}/analysis`)).json();
  }
  let running = data.job?.running;
  // Missing data analyzes itself; no button to press.
  if (!running && data.album.analyzed < data.album.total) {
    await fetch(`/api/releases/${relId}/analyze`, { method: "POST" });
    running = true;
  }
  const others = releases.filter(r => r.id !== relId);

  openModal(`
    <div class="mhead"><h3>Analysis <span class="mhSub">${esc(data.release.album)}</span></h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody">
      <div class="mmOpts anRun">
        ${running ? `<span class="hint">analyzing ${data.job ? `${data.job.done}/${data.job.total}` : ""}…</span>` : ""}
        ${data.job?.error ? `<span class="warn">${esc(data.job.error)}</span>` : ""}
        <select id="anCompare">
          <option value="">Compare with…</option>
          ${others.map(r => `<option value="${r.id}" ${cmp && cmp.release.id === r.id ? "selected" : ""}>${esc(r.album)} [${esc(r.albumArtist)}]</option>`).join("")}
        </select>
      </div>
      ${analysisTable(data)}
      ${cmp ? `<h4>${esc(cmp.release.album)} <span class="mhSub">${esc(cmp.release.albumArtist)}</span></h4>${analysisTable(cmp)}` : ""}
    </div>`);

  $("#mClose").onclick = () => { clearTimeout(anPollTimer); closeModal(); };
  $("#anCompare").onchange = e => {
    const v = e.target.value;
    clearTimeout(anPollTimer);
    openAnalysis(relId, v ? Number(v) : undefined);
  };
  if (running) {
    anPollTimer = setTimeout(() => {
      if (!modal.hidden) openAnalysis(relId, compareId);
    }, 1500);
  }
}

// ---------- album view (shared by library albums and the CD in the drive; the CD's side is in cd.js) ----------

let cdPlaying = null; // {n, sec} while playing straight off the disc
let avCd = null;      // the disc being shown while the CD view is open

function hideAlbum() {
  $("#albumView").hidden = true;
  avCd = null;
  avRel = null;
  updateCrumbs();
}
$("#avClose").onclick = closeAlbumView;

// ---------- breadcrumbs: Albums ▸ Artist ▸ Album ▸ Now Playing ----------

let crumbPeek = null;

function updateCrumbs() {
  const bar = $("#crumbs");
  const npOpen = !$("#npView").hidden;
  const avOpen = !$("#albumView").hidden;
  const arOpen = !$("#artistView").hidden;
  const plOpen = !$("#playlistView").hidden;
  const mtOpen = !$("#matchView").hidden;
  const upOpen = !$("#uploadView").hidden;
  const stOpen = !$("#settingsView").hidden;
  if (!npOpen && !avOpen && !arOpen && !plOpen && !mtOpen && !upOpen && !stOpen) { bar.hidden = true; return; }

  const parts = [];
  const closeAllViews = () => go(tabRoute());
  if (!SHARE) parts.push({ label: { artists: "Artists", tracks: "Tracks", playlists: "Playlists" }[view] || "Albums", go: closeAllViews }); // a shared link has no library root
  if (upOpen && !avOpen && !arOpen && !plOpen) parts.push({ label: "Upload", go: npOpen ? () => closeNowPlaying() : null });
  if (stOpen && !avOpen && !arOpen && !plOpen) parts.push({ label: "Settings", go: npOpen ? () => closeNowPlaying() : null });
  if (mtOpen && !avOpen && !arOpen && !plOpen) parts.push({ label: "Match library", go: npOpen ? () => closeNowPlaying() : null });
  if (plOpen && !avOpen && !arOpen && plShown) parts.push({ label: plShown.name, go: npOpen ? () => closeNowPlaying() : null });

  let artist = null, albumLabel = null, albumGo = null;
  if (npOpen && cur()) {
    const e = cur();
    artist = e.albumArtist;
    albumLabel = e.album;
    albumGo = () => {
      closeNowPlaying();
      closeArtistView();
      if (e.kind === "cd") openCdView(); else if (e.releaseId) openAlbumView(e.releaseId);
    };
  } else if (avOpen) {
    if (avCd) {
      const q = cdAlbum();
      artist = q.albumArtist;
      albumLabel = q.album;
    } else if (avRel || avPending) {
      artist = (avRel || avPending).albumArtist;
      albumLabel = (avRel || avPending).album;
    }
  } else if (arOpen) {
    artist = $("#arvName").textContent;
  }
  if (artist && artist !== "Unknown Artist") {
    const a = artist;
    parts.push({ label: a, go: () => { closeNowPlaying(); closeAlbumView(); openArtistView(a); } });
  }
  if ((npOpen || avOpen) && albumLabel) {
    parts.push({ label: albumLabel, go: albumGo }); // null when it's the current view
  }
  if (npOpen) parts.push({ label: "Now Playing", go: null });

  bar.innerHTML = "";
  parts.forEach((p, i) => {
    if (i) bar.insertAdjacentHTML("beforeend", `<span class="crSep">${icon("chevron-right")}</span>`);
    const last = i === parts.length - 1;
    const el = document.createElement(last || !p.go ? "span" : "button");
    el.className = last ? "crCur" : "crSeg";
    el.textContent = p.label;
    if (!last && p.go) el.onclick = p.go;
    bar.appendChild(el);
  });
  // Queue toggle, pinned to the right end of the strip.
  const qt = document.createElement("button");
  qt.className = "crQueue queueTgl" + (queueDrawerOpen() ? " on" : "");
  qt.title = "Queue";
  qt.innerHTML = icon("list-music");
  qt.onclick = toggleQueueDrawer;
  bar.appendChild(qt);
  bar.hidden = false;
  fitCrumbs();
  // Peek briefly on navigation, then collapse until hovered.
  bar.classList.add("peek");
  clearTimeout(crumbPeek);
  crumbPeek = setTimeout(() => bar.classList.remove("peek"), 1800);
}

// Show as much of the trail as the strip can hold: every level in full when it
// fits; otherwise the earliest levels drop out (the first one left carries a
// back chevron) and only then does the current title shorten.
function fitCrumbs() {
  const bar = $("#crumbs");
  if (bar.hidden) return;
  const kids = [...bar.children].filter(k => !k.classList.contains("crQueue"));
  kids.forEach(k => k.classList.remove("crHide", "crFirst"));
  bar.querySelectorAll(".crBack").forEach(x => x.remove());
  const over = () => bar.scrollWidth > bar.clientWidth + 1;
  let i = 0;
  // kids alternate: seg, sep, seg, sep, ..., current
  while (over() && i < kids.length - 1) {
    kids[i].classList.add("crHide");
    if (kids[i + 1] && kids[i + 1].classList.contains("crSep")) kids[i + 1].classList.add("crHide");
    i += 2;
  }
  if (i > 0) {
    const first = kids.find(k => !k.classList.contains("crHide"));
    if (first && first.classList.contains("crSeg")) { first.classList.add("crFirst"); first.insertAdjacentHTML("afterbegin", `<span class="crBack">${icon("chevron-left")}</span>`); }
  }
}
addEventListener("resize", fitCrumbs);

// Clicking an artist name anywhere opens that artist's own page.
function gotoArtist(name) {
  if (name) openArtistView(name); // the shelf stays as it is underneath, for Back
}
$("#avArtist").onclick = () => gotoArtist($("#avArtist").textContent);
wireArtistCtx($("#avArtist"), () => $("#avArtist").textContent);
wireArtistCtx($("#arvName"), () => $("#arvName").textContent);

let artistScroll = 0; // where the artist page was scrolled to when it was left
function hideArtist() {
  if (!$("#artistView").hidden) artistScroll = $("#artistView").scrollTop;
  $("#artistView").hidden = true;
  updateCrumbs();
}
$("#arvClose").onclick = closeArtistView;

// Artist page: every album by the artist, tracklists pre-expanded.
let artistShown = null; // name the artist page is currently built for
async function showArtist(name) {
  // (a link may name the artist in a form this account is not shown)
  if (!releases.some(r => r.albumArtist === name)) {
    const byOther = releases.find(r => r.albumArtistOriginal === name || r.albumArtistTranslated === name);
    if (byOther) name = byOther.albumArtist;
  }
  artistShown = name;
  const rels = releases.filter(r => r.albumArtist === name)
    .sort((a, b) => (a.year - b.year) || cmpAlbum(a, b));
  if (!rels.length) return;
  $("#arvName").textContent = name;
  $("#arvName").title = otherName(name, rels[0].albumArtistOriginal, rels[0].albumArtistTranslated);
  const totalMs = rels.reduce((a, r) => a + r.totalMs, 0);
  $("#arvMeta").innerHTML = sepSpans([
    `${rels.length} album${rels.length > 1 ? "s" : ""}`,
    `${rels.reduce((a, r) => a + r.trackCount, 0)} tracks`,
    fmtDur(totalMs),
  ]);
  const withArt = rels.find(r => r.hasArt);
  const bg = $("#arvBgImg");
  bg.onerror = () => bg.removeAttribute("src");
  if (withArt) bg.src = artURL(withArt.id, 170); else bg.removeAttribute("src"); // blurred backdrop: small is plenty

  const box = $("#arvAlbums");
  box.innerHTML = "";
  $("#artistView").hidden = false;
  $("#artistView").scrollTop = 0;
  updateCrumbs();

  box.innerHTML = rels.map(r => `<section class="arvAlbum skel">
      ${r.hasArt ? `<img class="arvArt" src="${artURL(r.id, 170)}" alt="">` : `<div class="arvArt sk"></div>`}
      <div class="arvRight"><div class="arvTitleRow"><h3 class="arvTitle">${esc(r.album)}</h3><span class="arvYear">${r.year || ""}</span></div>
      <div class="arvTracks">${skelRows(r.trackCount)}</div></div></section>`).join("");
  const fulls = await Promise.all(rels.map(r => fetch(`/api/releases/${r.id}`).then(x => x.json())));
  if ($("#artistView").hidden || artistShown !== name) return;
  box.innerHTML = "";
  box.classList.add("filled");
  for (const rel of fulls) {
    const sec = document.createElement("section");
    sec.className = "arvAlbum";
    sec.innerHTML = `
      <img class="arvArt" loading="lazy" src="${rel.hasArt ? artURL(rel.id, 170) : ""}" alt="">
      <div class="arvRight">
        <div class="arvTitleRow">
          <h3 class="arvTitle"></h3>
          <span class="arvYear">${rel.year || ""}</span>
          <button class="act arvPlay">${icon("play")}</button>
          <div class="menuWrap arvMenuWrap">
            <button class="act arvMenuBtn" title="More">${icon("menu")}</button>
            <div class="menu arvMenu" hidden></div>
          </div>
        </div>
        <div class="arvTracks"></div>
      </div>`;
    sec.querySelector(".arvTitle").textContent = rel.album;
    sec.querySelector(".arvTitle").onclick = () => { closeArtistView(); openAlbumView(rel.id); };
    sec.querySelector(".arvArt").onclick = () => { closeArtistView(); openAlbumView(rel.id); };
    sec.querySelector(".arvPlay").onclick = () => playQueue(rel, 0);
    sec.querySelector(".arvPlay").oncontextmenu = e => {
      e.preventDefault();
      openContextMenu(e.clientX, e.clientY, releaseToEntries(rel),
        { album: () => { closeArtistView(); openAlbumView(rel.id); }, save: { kind: "album", id: rel.id } }, linkFor("album", rel.id));
    };
    buildAlbumMenu(rel, sec.querySelector(".arvMenuBtn"), sec.querySelector(".arvMenu"));
    const tbox = sec.querySelector(".arvTracks");
    rel.tracks.forEach((t, i) => {
      const row = avTrackRow(t, i, "lib",
        () => ({ entries: [srcEntry(rel, t)], nav: { album: () => { closeArtistView(); openAlbumView(rel.id); } }, link: linkFor("song", rel.id, t.id) }));
      row.playTrack = () => playQueue(rel, i);
      row.ondblclick = e => { e.stopPropagation(); if (!isTouch()) row.playTrack(); };
      tbox.appendChild(row);
    });
    box.appendChild(sec);
  }
  markPlaying();
}

// Marquee a track title (in the shelf / album / artist track lists) when it
// overflows: on hover, and persistently while the row is selected. Reuses the
// same `mq` keyframes as the tile/transport captions.
function trkTitleMarquee(row, on) {
  const nm = row && row.querySelector(".nm"), m = nm && nm.querySelector(".mq");
  if (!m) return;
  if (!on) { m.classList.remove("scrolling"); return; }
  const over = m.scrollWidth - nm.clientWidth;
  if (over > 4) {
    m.style.setProperty("--mqd", `-${over + 12}px`);
    m.style.animationDuration = `${Math.max(2.5, over / 30)}s`;
    m.classList.add("scrolling");
  }
}
// Select a track row (deselect siblings), keeping the selected title marqueeing.
function selectTrack(row, box) {
  box.querySelectorAll(".trk.sel").forEach(x => {
    x.classList.remove("sel");
    if (x !== trkHoverRow) trkTitleMarquee(x, false);
  });
  row.classList.add("sel");
  trkTitleMarquee(row, true);
  // (the same track is the selected one in the Tracks tab, which scrolls to it when opened)
  const tid = Number(row.dataset.tid || row.dataset.trackId); // (album and artist pages; the shelf under an album tile)
  if (tid) trkSelId = tid;
}
let trkHoverRow = null;
document.addEventListener("pointerover", e => {
  const row = e.target.closest ? e.target.closest("#expander .trk, #avTracks .trk, #arvAlbums .trk") : null;
  if (row === trkHoverRow) return;
  if (trkHoverRow && !trkHoverRow.classList.contains("sel")) trkTitleMarquee(trkHoverRow, false);
  trkHoverRow = row;
  if (row) trkTitleMarquee(row, true);
});

function avTrackRow(t, i, kind, ctx) {
  const row = document.createElement("div");
  row.className = "trk";
  row.dataset.qi = i;
  if (kind === "cd") row.dataset.cdn = t.n;
  else row.dataset.tid = t.id;
  row.innerHTML = `<span class="no"></span><span class="nm"><span class="mq"></span></span><span class="trkBy"></span><span class="du"></span>`;
  row.querySelector(".no").textContent = trackNoOf(t) || t.n || i + 1;
  row.querySelector(".nm .mq").textContent = t.title;
  row.querySelector(".nm").title = otherName(t.title, t.titleOriginal, t.titleTranslated);
  row.querySelector(".du").textContent = fmtDur(t.durationMs);
  row.onclick = e => {
    e.stopPropagation();
    const box = row.closest("#avTracks, .arvTracks");
    if (box) selectTrack(row, box);
    if (isTouch() && row.playTrack) row.playTrack(); // no double-click on touch: a tap plays
  };
  if (ctx) row.oncontextmenu = e => {
    e.preventDefault();
    const c = ctx();
    openContextMenu(e.clientX, e.clientY, c.entries, c.nav, c.link);
  };
  return row;
}

// toast: transient feedback (CD spin-up latency etc.)
let toastTimer = null;
// A toast fades in and out. A plain notice (no button, not sticky) belongs to
// the screen it appeared on: moving elsewhere dismisses it.
let toastLocal = false, toastGone = 0;
function showToast(msg, sticky, action) {
  const t = $("#toast");
  clearTimeout(toastTimer); clearTimeout(toastGone);
  t.classList.remove("leaving");
  t.textContent = msg;
  if (action) {
    const b = document.createElement("button");
    b.className = "toastAct";
    b.textContent = action.label;
    b.onclick = e => { e.stopPropagation(); hideToast(); action.fn(); };
    t.appendChild(b);
  }
  t.hidden = false;
  toastLocal = !sticky && !action;
  if (!sticky) toastTimer = setTimeout(hideToast, action ? 7000 : 4000);
}
function hideToast() {
  clearTimeout(toastTimer); clearTimeout(toastGone);
  const t = $("#toast");
  if (t.hidden || t.classList.contains("leaving")) return;
  toastLocal = false;
  t.classList.add("leaving");
  toastGone = setTimeout(() => { t.hidden = true; t.classList.remove("leaving"); }, 260);
}
// Leaving the screen a plain notice was about.
function toastLeftBehind() { if (toastLocal) hideToast(); }

function avFill(v) {
  // Artwork with graceful fallbacks (CAA release art is often missing for
  // one pressing but present on the release group).
  const art = $("#avArt");
  const chain = [v.art, ...(v.artFallbacks || [])].filter(Boolean);
  let ci = 0;
  art.onerror = () => {
    ci++;
    if (ci < chain.length) art.src = chain[ci];
    else art.removeAttribute("src");
  };
  if (chain.length) art.src = chain[0]; else art.removeAttribute("src");
  const bg = $("#avBgImg");
  bg.onerror = () => bg.removeAttribute("src");
  if (chain.length) bg.src = chain[0]; else bg.removeAttribute("src");

  $("#avTitle").textContent = v.album;
  $("#avArtist").textContent = v.artist;
  $("#avMeta").innerHTML = sepSpans(v.metaParts);
  const box = $("#avTracks");
  box.classList.toggle("filled", !!box.querySelector(".skRow")); // rows replacing placeholders fade in
  box.innerHTML = "";
  v.tracks.forEach((t, i) => {
    const row = avTrackRow(t, i, v.kind, v.entryAt && (() => ({ entries: [v.entryAt(i)], nav: v.nav, link: v.songLink && v.songLink(i) })));
    row.playTrack = () => v.playAt(i);
    row.ondblclick = e => { e.stopPropagation(); if (!isTouch()) row.playTrack(); };
    if (v.kind !== "cd" && t.artist && t.artist !== v.artist) {
      row.querySelector(".trkBy").textContent = t.artist;
    }
    box.appendChild(row);
  });
  // Play from the highlighted track if one is selected, else from the top.
  $("#avPlay").onclick = () => {
    const sel = box.querySelector(".trk.sel");
    v.playAt(sel ? Number(sel.dataset.qi) : 0);
  };
  $("#albumView").hidden = false;
  markPlaying();
  updateCrumbs();
}

let avRel = null; // the library release shown in the album view
let avBuilt = null; // id of the release the album view's contents were last built for (survives closing)

// An album that exists in more than one version (variants of one another)
// lists them on its page. Picking one opens that version: Play, the menus,
// "add to my library" and "add to playlist" all then act on the one showing.
function paintVersions(relId) {
  const box = $("#avVersions");
  const me = releases.find(r => String(r.id) === String(relId));
  const group = me && me.groupId ? releases.filter(r => r.groupId === me.groupId) : [];
  if (group.length < 2) { box.hidden = true; box.innerHTML = ""; return; }
  group.sort((a, b) => (b.groupPrimary ? 1 : 0) - (a.groupPrimary ? 1 : 0) || (a.year - b.year) || a.id - b.id);
  box.innerHTML = `<div class="avVT">${group.length} versions</div>` + group.map(r => {
    const mine = myLib.owned.has(r.id), saved = myLib.albums.has(r.id);
    const bits = [r.year || "", r.media || r.source, (r.codecs || "").toUpperCase(), `${r.trackCount} tracks`, fmtDur(r.totalMs), fmtBytes(r.totalBytes)].filter(Boolean);
    const marks = [mine ? "yours" : r.owner ? `from ${r.owner}` : "", saved ? "in your library" : ""].filter(Boolean);
    return `<button class="avV${r.id === me.id ? " on" : ""}" data-id="${r.id}" aria-pressed="${r.id === me.id}">
      <span class="avVMain">${sepSpans(bits)}</span>${marks.length ? `<span class="avVMarks">${sepSpans(marks)}</span>` : ""}</button>`;
  }).join("");
  box.hidden = false;
}

// Placeholder rows shown while a track list is on its way.
function skelRows(n) {
  return Array.from({ length: Math.max(1, Math.min(n || 8, 30)) }, (_, i) =>
    `<div class="skRow"><span class="sk skNum"></span><span class="sk skLine" style="width:${34 + ((i * 37) % 41)}%"></span><span class="sk skDur"></span></div>`).join("");
}
// The album page opens immediately with what the album list already knows
// (cover, title, artist, counts); the tracks follow when they arrive.
let avPending = null; // the album whose page is open but still loading (for the breadcrumbs)
function avShell(r) {
  avCd = null;
  avRel = null;
  avPending = r;
  $("#avIdentify").hidden = true;
  $("#avRip").hidden = true;
  $("#avEject").hidden = true;
  $("#avStop").hidden = true;
  $("#avPlay").hidden = false;
  $("#avMenuWrap").hidden = true;
  $("#avSave").hidden = true;
  paintVersions(r.id);
  const art = $("#avArt"), bg = $("#avBgImg"), src = r.hasArt ? artURL(r.id, 300) : "";
  art.onerror = bg.onerror = null;
  if (src) { if (art.getAttribute("src") !== src) art.src = src; bg.src = src; } else { art.removeAttribute("src"); bg.removeAttribute("src"); }
  $("#avTitle").textContent = r.album;
  $("#avTitle").title = otherName(r.album, r.albumOriginal, r.albumTranslated);
  $("#avArtist").textContent = r.albumArtist;
  $("#avArtist").title = otherName(r.albumArtist, r.albumArtistOriginal, r.albumArtistTranslated);
  $("#avMeta").innerHTML = sepSpans([r.year || "", `${r.trackCount} tracks`, fmtDur(r.totalMs)]);
  $("#avTracks").innerHTML = skelRows(r.trackCount);
  $("#avPlay").onclick = null;
  $("#albumView").classList.add("loading");
  $("#albumView").hidden = false;
  $("#albumView").scrollTop = 0;
  updateCrumbs();
}
async function showAlbum(relId, highlightTid) {
  const known = releases.find(r => String(r.id) === String(relId));
  const already = !$("#albumView").hidden && avRel && String(avRel.id) === String(relId);
  if (known && !already) avShell(known);
  let rel;
  try {
    const res = await fetch(`/api/releases/${relId}`);
    if (!res.ok) throw new Error("release not found");
    rel = await res.json();
  } finally { $("#albumView").classList.remove("loading"); avPending = null; }
  // (the listener moved on while it loaded)
  if (known && !already && ($("#albumView").hidden || $("#avTitle").textContent !== known.album)) return;
  avCd = null;
  avRel = rel;
  avBuilt = rel && rel.id;
  $("#avIdentify").hidden = true;
  $("#avRip").hidden = true;
  $("#avEject").hidden = true;
  $("#avStop").hidden = true;
  $("#avPlay").hidden = false;
  $("#avMenuWrap").hidden = false;
  const codecs = [...new Set(rel.tracks.map(fmtCodec).filter(Boolean))];
  avFill({
    kind: "lib",
    art: rel.hasArt ? artURL(rel.id, 300) : "",
    album: rel.album,
    artist: rel.albumArtist,
    metaParts: [rel.year || "", `${rel.tracks.length} tracks`, fmtDur(rel.totalMs), codecs.join(", "), rel.source],
    tracks: rel.tracks,
    playAt: i => playQueue(rel, i),
    entryAt: i => srcEntry(rel, rel.tracks[i]),
    songLink: i => linkFor("song", rel.id, rel.tracks[i].id),
    nav: { artist: () => gotoArtist(rel.albumArtist) },
  });
  buildAlbumMenu(rel, $("#avMenuBtn"), $("#avMenu"));
  paintVersions(rel.id);
  if (highlightTid != null) flashTrack(highlightTid);
}

// Select (persistently) + scroll to a track row in the album view, with a brief
// attention flash: used by #song/ links. Leaving it .sel means the album's play
// button will start from it (see avFill), and it doesn't confusingly fade away.
function flashTrack(tid) {
  const box = $("#avTracks");
  const row = box?.querySelector(`.trk[data-tid="${CSS.escape(String(tid))}"]`);
  if (!row) return;
  selectTrack(row, box);
  row.classList.remove("hl");
  void row.offsetWidth;        // restart the flash if it's already applied
  row.classList.add("hl");
  row.scrollIntoView({ behavior: "smooth", block: "center" });
  setTimeout(() => row.classList.remove("hl"), 1700);
}

// Shared per-album hamburger: queue/transport actions + metadata tools +
// source links. Used by the album view and each artist-view album card.
function buildAlbumMenu(rel, btn, menu) {
  menu.innerHTML = `
    <button data-m="enq">Add to queue</button>
    <button data-m="next">Play next</button>
    ${SHARE ? "" : `<button data-m="pl">Add to playlist…</button>
    <button data-m="save">${myLib.albums.has(rel.id) ? "Remove from my library" : "Add to my library"}</button>
    ${nameCtxItems({ kind: "album", id: rel.id }, null).map((it, i) => `<button data-m="name${i}">${esc(it[0])}</button>`).join("")}`}
    ${canEdit(rel) ? `<button data-m="match">Match</button>
    <button data-m="tags">Edit Tags</button>
    <button data-m="art">Find Art</button>
    <button data-m="hist">History</button>
    <button data-m="analysis">Analysis</button>` : ""}
    ${canEdit(rel) ? `<button data-m="move">Move to…</button>
    <button data-m="remove">Remove from the server…</button>` : ""}
    ${rel.discogsId ? `<a href="https://www.discogs.com/release/${esc(rel.discogsId)}" target="_blank" rel="noreferrer">Discogs ${icon("external-link")}</a>` : ""}
    ${rel.mbid ? `<a href="https://musicbrainz.org/release/${esc(rel.mbid)}" target="_blank" rel="noreferrer">MusicBrainz ${icon("external-link")}</a>` : ""}`;
  btn.onclick = e => {
    e.stopPropagation();
    const was = menu.hidden;
    closeMenus();
    menu.hidden = !was;
  };
  menu.onclick = e => {
    const m = e.target.dataset?.m;
    if (!m) return;
    e.stopPropagation();
    menu.hidden = true;
    if (m === "enq") { enqueue(releaseToEntries(rel)); return; }
    if (m === "next") { playNextInQueue(releaseToEntries(rel)); return; }
    if (m === "pl") { pickPlaylist({ albums: [rel.id] }, rel.album); return; }
    if (m === "remove") { removeAlbum(rel); return; }
    if (m === "move") { pickSource(rel); return; }
    if (m.startsWith("name")) { nameCtxItems({ kind: "album", id: rel.id }, null)[Number(m.slice(4))]?.[1](); return; }
    if (m === "save") { toggleMine({ kind: "album", id: rel.id }).then(() => buildAlbumMenu(rel, btn, menu)); return; }
    ({ match: openMatchModal, tags: openTagEditor, art: openArtFinder, hist: openHistory, analysis: openAnalysis })[m](rel.id);
  };
}

// ---------- library-wide batch analysis ----------

let batchTimer = null;
let batchRunning = false;

async function pollBatch() {
  clearTimeout(batchTimer);
  const st = await (await fetch("/api/analyze/status")).json();
  batchRunning = st.running;
  $("#batchBtn").textContent = st.running ? "Stop library analysis" : "Analyze library";
  const el = $("#scanStatus");
  if (st.running) {
    const eta = st.etaSec > 0
      ? ` ~${st.etaSec >= 3600 ? Math.round(st.etaSec / 360) / 10 + "h" : Math.round(st.etaSec / 60) + "m"} left`
      : "";
    el.textContent = `analyzing ${st.tracksDone}/${st.tracksTotal}${eta}` +
      (st.currentAlbum ? ` (${st.currentAlbum.slice(0, 32)})` : "");
    batchTimer = setTimeout(pollBatch, 2500);
  } else if (st.error) {
    el.textContent = `analysis error: ${st.error.slice(0, 80)}`;
  } else if (st.tracksTotal > 0 && st.tracksDone === st.tracksTotal) {
    el.textContent = `analysis complete (${st.tracksTotal - st.skipped} new, ${st.skipped} cached)`;
    setTimeout(() => { if (!batchRunning) el.textContent = ""; }, 8000);
  }
}

$("#batchBtn").onclick = async () => {
  if (batchRunning) {
    await fetch("/api/analyze/stop", { method: "POST" });
  } else {
    await fetch("/api/analyze/all", { method: "POST" });
  }
  pollBatch();
};

pollBatch();

// ---------- library export ----------

$("#exportBtn").onclick = async () => {
  openModal(`<div class="mhead"><h3>Library export</h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody">Rendering…</div>`);
  const text = await (await fetch("/api/export")).text();
  openModal(`
    <div class="mhead"><h3>Library export</h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody">
      <p class="hint">${(text.length / 1024).toFixed(0)} KB</p>
      <textarea id="exportBox" readonly spellcheck="false"></textarea>
      <div class="mfoot"><span id="mStatus"></span><button id="exportCopy" class="primary">Copy to clipboard</button></div>
    </div>`);
  $("#exportBox").value = text;
  $("#mClose").onclick = closeModal;
  $("#exportCopy").onclick = async () => {
    const box = $("#exportBox");
    try {
      // navigator.clipboard needs a secure context; this is plain http.
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(box.value);
      } else {
        box.select();
        document.execCommand("copy");
        box.setSelectionRange(0, 0);
      }
      $("#mStatus").textContent = "Copied.";
    } catch {
      $("#mStatus").textContent = "Copy failed. Select the box and copy it by hand.";
    }
  };
};

// ---------- settings ----------

// Settings are in groups, one shown at a time; everything only an admin can
// change is in a group of its own. On a desktop they are a dialog; on a phone
// a screen of their own (#settings), like any other page.
const SET_GROUPS = [["playback", "Playback"], ["names", "Names"], ["account", "Account"], ["admin", "Admin"]];
let setGroup = "playback";
try { setGroup = localStorage.getItem("polycarbonate.setGroup") || setGroup; } catch {}

function settingsHTML(st) {
  const admin = can("admin");
  const groups = SET_GROUPS.filter(([g]) => g !== "admin" || admin);
  if (!groups.some(([g]) => g === setGroup)) setGroup = groups[0][0];
  const pane = (g, html) => `<div class="setPane" data-g="${g}" role="tabpanel"${g === setGroup ? "" : " hidden"}>${html}</div>`;
  return `
    <div class="setTabs" role="tablist">${groups.map(([g, l]) => `<button role="tab" data-g="${g}" aria-selected="${g === setGroup}">${l}</button>`).join("")}</div>
    ${pane("playback", `
      <h4 title="per browser; lossy formats are converted on the server">Streaming quality</h4>
      <select id="setFmt">
        <option value="auto">Automatic (original; Opus when the connection is poor)</option>
        <option value="flac">FLAC (original)</option>
        <option value="opus128">Opus 128 kbps</option>
        <option value="opus64">Opus 64 kbps</option>
        <option value="mp3v0">MP3 V0</option>
      </select>
      <h4 title="playback resample target for DSD files">DSD playback</h4>
      <div class="artSearch">
        <select id="setDsdRate">
          <option value="44100">44.1 kHz</option>
          <option value="48000">48 kHz</option>
          <option value="88200">88.2 kHz</option>
          <option value="96000">96 kHz</option>
          <option value="176400">176.4 kHz</option>
          <option value="192000">192 kHz</option>
        </select>
        <select id="setDsdBits">
          <option value="16">16-bit</option>
          <option value="24">24-bit</option>
        </select>
      </div>
      ${nativeOut.devices.length ? `<h4 title="plays straight to the device at each track's own sample rate, taking it over while in use">Output</h4>
      <select id="setOutput">
        <option value="">${nativeOut.devices.some(d => d.system) ? "Web player (older, less reliable in the background)" : "System audio"}</option>
        ${nativeOut.devices.map(d => d.system ? `<option value="${esc(d.uid)}">System player</option>` : `<option value="${esc(d.uid)}">${esc(d.name)} (${esc(d.transport)}, direct)</option>`).join("")}
      </select>
      <div id="setOutFmt" class="artSearch" hidden>
        <select id="setOutRate" title="sample rate sent to the device"></select>
        <select id="setOutBits" title="bit depth sent to the device"></select>
      </div>` : ""}`)}
    ${pane("names", `
      <h4 title="for titles, artists and albums tagged in two forms">Shown</h4>
      <div class="artSearch">
        <select id="setNamesArtist" title="which form of an artist's name is shown">
          <option value="original">Artists: original</option>
          <option value="translated">Artists: translated</option>
          <option value="tagged">Artists: as tagged</option>
        </select>
        <select id="setNamesAlbum" title="which form of an album's title is shown">
          <option value="original">Albums: original</option>
          <option value="translated">Albums: translated</option>
          <option value="tagged">Albums: as tagged</option>
        </select>
        <select id="setNamesTitle" title="which form of a track's title is shown">
          <option value="original">Tracks: original</option>
          <option value="translated">Tracks: translated</option>
          <option value="tagged">Tracks: as tagged</option>
        </select>
      </div>
      <h4 title="which form lists are ordered by">Order</h4>
      <div class="artSearch">
        <select id="setNamesSort">
          <option value="translated">Sort by translated</option>
          <option value="original">Sort by original</option>
          <option value="tagged">Sort as tagged</option>
        </select>
      </div>`)}
    ${pane("account", `
      <div id="setLastfm"></div>
      ${canChangePw ? `<h4>Password</h4>
      <div class="artSearch"><button id="setPassword" class="act">Change password</button></div>` : ""}
      ${canChangePw || admin ? `<h4 title="credentials for programs: an MCP client (an AI assistant) or a script">API tokens</h4>
      <div id="setTokens"></div>` : ""}
      <h4>Server <span class="mhSub">${esc(API_BASE || location.host)}</span></h4>
      <div class="artSearch"><button id="setServer" class="act">Switch server</button></div>
      <h4>Account</h4>
      <div class="artSearch">
        <button id="setPrivacy" class="act">Privacy</button>
        ${canChangePw ? `<button id="setDelete" class="act danger">Delete account</button>` : ""}
      </div>`)}
    ${admin ? pane("admin", `
      <h4 title="create one under discogs.com Settings, Developers">Discogs token
        <span class="mhSub">${st.discogsToken ? "configured ✓" : "not set"}</span></h4>
      <div class="artSearch">
        <input id="setDiscogs" type="password" placeholder="${st.discogsToken ? "(unchanged)" : "paste token"}">
        <button id="setSave" class="primary">Save</button>
      </div>
      <div id="setLastfmAdmin"></div>
      <h4>Accounts</h4>
      <div id="setUsers"></div>
      <h4 title="links copied from here work without signing in for 7 days">Shared links</h4>
      <div class="artSearch"><button id="setRevokeShares" class="act">Invalidate all shared links</button></div>`) : ""}
    <span id="mStatus"></span>`;
}

// Fill box with the settings and make them work.
async function buildSettings(box) {
  const st = can("admin") ? await (await fetch("/api/settings")).json() : {};
  box.innerHTML = settingsHTML(st);
  box.querySelector(".setTabs").onclick = e => {
    const b = e.target.closest("button[data-g]");
    if (!b) return;
    setGroup = b.dataset.g;
    try { localStorage.setItem("polycarbonate.setGroup", setGroup); } catch {}
    box.querySelectorAll(".setTabs button").forEach(x => x.setAttribute("aria-selected", String(x === b)));
    box.querySelectorAll(".setPane").forEach(x => { x.hidden = x.dataset.g !== setGroup; });
    $("#mStatus").textContent = "";
  };
  if ($("#setPassword")) $("#setPassword").onclick = openChangePassword;
  if (!SHARE) paintLastfmSettings();
  $("#setServer").onclick = switchServer;
  $("#setPrivacy").onclick = openPrivacy;
  if ($("#setDelete")) $("#setDelete").onclick = openDeleteAccount;
  if ($("#setUsers")) renderUsers();
  if ($("#setTokens")) renderTokens();
  if ($("#setRevokeShares")) $("#setRevokeShares").onclick = async () => {
    const b = $("#setRevokeShares");
    if (!b.dataset.armed) { b.dataset.armed = "1"; b.textContent = "Invalidate every link handed out so far?"; return; } // second click confirms
    const r = await fetch("/api/shares/revoke", { method: "POST" });
    b.textContent = r.ok ? "All shared links are now invalid" : "Failed";
    b.disabled = true;
  };
  if ($("#setOutput")) {
    // Rate and depth choices come from what the selected device reports.
    const fillFmt = () => {
      const dev = nativeOut.devices.find(d => d.uid === nativeOut.uid);
      $("#setOutFmt").hidden = !dev || !!dev.system;
      if (!dev || dev.system) return;
      $("#setOutRate").innerHTML = `<option value="0">Match each track</option>` +
        dev.rates.filter(r => SERVER_RATES.includes(r)).map(r => `<option value="${r}">Always ${kHz(r)}</option>`).join("");
      $("#setOutBits").innerHTML = `<option value="0">Widest (${dev.max_bits || 32}-bit)</option>` +
        dev.bit_depths.map(b => `<option value="${b}">${b}-bit</option>`).join("");
      $("#setOutRate").value = String(nativeOut.rate);
      $("#setOutBits").value = String(nativeOut.bits);
      if ($("#setOutRate").value !== String(nativeOut.rate)) $("#setOutRate").value = "0";
      if ($("#setOutBits").value !== String(nativeOut.bits)) $("#setOutBits").value = "0";
    };
    $("#setOutput").value = nativeOut.uid;
    fillFmt();
    $("#setOutput").onchange = async e => { await setOutput(e.target.value); fillFmt(); };
    const applyFmt = () => {
      nativeOut.rate = Number($("#setOutRate").value) || 0;
      nativeOut.bits = Number($("#setOutBits").value) || 0;
      try { localStorage.setItem("polycarbonate.outRate", nativeOut.rate); localStorage.setItem("polycarbonate.outBits", nativeOut.bits); } catch {}
      setOutput(nativeOut.uid); // re-open the device with the new format, resuming in place
    };
    $("#setOutRate").onchange = applyFmt;
    $("#setOutBits").onchange = applyFmt;
  }
  $("#setFmt").value = streamFmt;
  $("#setFmt").onchange = e => {
    streamFmt = e.target.value;
    try { localStorage.setItem("polycarbonate.fmt", streamFmt); } catch {}
    restream();
  };
  // What is shown (for artists, albums and tracks each) and what lists are
  // ordered by are separate choices; the
  // server applies both, so the catalog is fetched again after a change.
  const nameSetting = (id, key, fallback) => {
    $(id).value = (typeof mySettings !== "undefined" && mySettings[key]) || fallback;
    $(id).onchange = async e => {
      try { await meJSON("/api/me/settings", "PUT", { [key]: e.target.value }); } catch (err) { meFail(err); return; }
      mySettings[key] = e.target.value;
      await loadReleases();
      try { applyLibrary(await meJSON("/api/me/library")); refreshLists(); } catch {} // (saved artists come back under the names now shown)
    };
  };
  const shown = (typeof mySettings !== "undefined" && mySettings.names) || "original"; // (the one choice there used to be)
  nameSetting("#setNamesArtist", "namesArtist", shown);
  nameSetting("#setNamesAlbum", "namesAlbum", shown);
  nameSetting("#setNamesTitle", "namesTitle", shown);
  nameSetting("#setNamesSort", "namesSort", "translated");
  $("#setDsdRate").value = dsdRate;
  $("#setDsdRate").onchange = e => {
    dsdRate = e.target.value;
    try { localStorage.setItem("polycarbonate.dsdRate", dsdRate); } catch {}
    if (isDSD(cur())) restream();
  };
  $("#setDsdBits").value = dsdBits;
  $("#setDsdBits").onchange = e => {
    dsdBits = e.target.value;
    try { localStorage.setItem("polycarbonate.dsdBits", dsdBits); } catch {}
    if (isDSD(cur())) restream();
  };
  if ($("#setSave")) $("#setSave").onclick = async () => {
    const tok = $("#setDiscogs").value.trim();
    if (!tok) return;
    const resp = await fetch("/api/settings", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ discogsToken: tok }),
    });
    $("#mStatus").textContent = resp.ok ? "Saved." : "Failed.";
    if (resp.ok) { $("#setDiscogs").value = ""; $("#setDiscogs").placeholder = "(unchanged)"; }
  };
}

$("#settingsBtn").onclick = async () => {
  closeMenus();
  if (isPhone()) { go("settings"); return; }
  openModal(`<div class="mhead"><h3>Settings</h3><button id="mClose">${icon("x")}</button></div><div class="mbody setBody"></div>`);
  $("#mClose").onclick = closeModal;
  await buildSettings(modalBox.querySelector(".setBody"));
};
$("#setClose").onclick = () => go(tabRoute());
function hideSettings() {
  if ($("#settingsView").hidden) return;
  $("#settingsView").hidden = true;
  $("#setScreen").innerHTML = ""; // (its fields have ids: there is only ever one copy)
  updateCrumbs();
}
async function showSettings() {
  if (!modal.hidden) closeModal();
  $("#settingsView").hidden = false;
  updateCrumbs();
  await buildSettings($("#setScreen"));
}

// ---------- now playing view (WebGL visualizations) ----------

const VIS_LIST = [
  "static", "scope", "lcd_bars", "vu_meters", "waterfall", "sdr_waterfall",
  "lissajous", "cymatics", "milk", "hyperspace", "vinyl", "rainstorm",
];

// Persist each shader's slider values so they survive switching away and back.
let visParamStore = {};
try { visParamStore = JSON.parse(localStorage.getItem("polycarbonate.visParams") || "{}"); } catch {}
function saveVisParams() {
  if (!visEngine) return;
  visParamStore[visName] = { ...visEngine.params };
  try { localStorage.setItem("polycarbonate.visParams", JSON.stringify(visParamStore)); } catch {}
}
let visEngine = null;
let visFeeder = null;
let visRaf = 0;
// The mobile version (touch-first devices: phones, tablets) has no visualizers:
// Now Playing is always the cover-and-title display, with no selector, and the
// audio never goes through the analysis graph. With a mouse the visualizers are
// there and the last one chosen is remembered.
const NO_VIS = TOUCH_FIRST;
if (NO_VIS) document.body.classList.add("noVis");
let visName = NO_VIS ? "static" : (localStorage.getItem("polycarbonate.vis") || "scope");
const visSrcCache = {};

async function loadVis(name) {
  if (!visSrcCache[name]) {
    visSrcCache[name] = await (await fetch(`vis/${name}.frag`)).text();
  }
  visEngine.setShader(visSrcCache[name]); // resets params to shader defaults
  const saved = visParamStore[name];      // restore the user's last values
  if (saved) for (const k in visEngine.params) if (k in saved) visEngine.params[k] = saved[k];
  renderVisParams();
}

function renderVisParams() {
  const box = $("#visParams");
  box.innerHTML = "";
  for (const s of visEngine.sliders) {
    const row = document.createElement("label");
    row.className = "vpRow";
    if (s.kind === "choice") {
      row.innerHTML = `<span class="vpName">${esc(s.label)}</span><select class="vpSel"></select>`;
      const sel = row.querySelector("select");
      sel.innerHTML = s.opts.map((o, i) => `<option value="${i}">${esc(o)}</option>`).join("");
      sel.value = String(visEngine.params[s.name]);
      sel.onchange = () => { visEngine.params[s.name] = Number(sel.value); saveVisParams(); };
    } else {
      row.innerHTML = `<span class="vpName">${esc(s.label)}</span>
        <input type="range" min="${s.min}" max="${s.max}" step="${(s.max - s.min) / 200}" value="${visEngine.params[s.name]}">
        <span class="vpVal"></span>`;
      const inp = row.querySelector("input");
      const val = row.querySelector(".vpVal");
      const show = () => val.textContent = Number(inp.value).toFixed(3);
      inp.oninput = () => { visEngine.params[s.name] = Number(inp.value); show(); saveVisParams(); };
      show();
    }
    box.appendChild(row);
  }
  if (!visEngine.sliders.length) {
    box.innerHTML = `<span class="hint">this visualization has no parameters</span>`;
  }
}

// What rate is the <audio> element actually receiving? Depends on the
// streaming mode: originals keep the file's rate, transcodes resample.
function elementRate(trk) {
  if (trk?.kind === "cd") return 44100; // CD streams are 44.1 FLAC
  if (outFmt() === "flac") {
    const rs = resampleRate(trk);
    if (rs) return rs;
    return isDSD(trk) ? Number(dsdRate) : (trk?.sampleRate || 44100);
  }
  return 48000; // opus/mp3 profiles are pinned to 48 kHz server-side
}

function visError(msg) {
  let el = $("#visErr");
  if (!el) {
    el = document.createElement("div");
    el.id = "visErr";
    $("#npView").appendChild(el);
  }
  el.textContent = msg;
  el.hidden = !msg;
}

function visFrame() {
  visRaf = 0;
  if (visName === "static") return;
  // While the GL context is lost, idle the loop (keep it alive) until restore.
  if (visCtxLost || (visEngine && visEngine.gl.isContextLost())) {
    visRaf = requestAnimationFrame(visFrame);
    return;
  }
  try {
    if (visFeeder) { pumpNativeTap(); visFeeder.update(); }
    const cv = $("#visCanvas");
    const w = cv.clientWidth * devicePixelRatio | 0;
    const h = cv.clientHeight * devicePixelRatio | 0;
    if (cv.width !== w || cv.height !== h) { cv.width = w; cv.height = h; }
    if (visEngine) visEngine.render(visFeeder);
  } catch (err) {
    if (visEngine && visEngine.gl.isContextLost()) {
      visRaf = requestAnimationFrame(visFrame); // transient: context dropping
      return;
    }
    console.error(err);
    visError(`visualizer error: ${err.message || err}`);
    return;
  }
  visRaf = requestAnimationFrame(visFrame);
}

// selectVis switches between the WebGL shaders and the "static" layout
// (art, track data, lyrics laid out over the palette gradient: no GL).
async function selectVis(name) {
  visName = name;
  if (NO_VIS) name = visName = "static";
  if (!SHARE && !NO_VIS) try { localStorage.setItem("polycarbonate.vis", visName); } catch {}
  const stat = name === "static";
  $("#npView").classList.toggle("static", stat);
  $("#staticView").hidden = !stat;
  $("#visParamsBtn").hidden = stat;
  $("#visParams").hidden = true;
  cancelAnimationFrame(visRaf);
  visError("");
  if (stat) {
    updateStaticView();
    // On a desktop the static display brings the lyrics with it. On the mobile
    // version the cover gets the screen and lyrics are a toggle that is remembered.
    if (NO_VIS) {
      let want = false;
      try { want = localStorage.getItem("polycarbonate.lyrics") === "1"; } catch {}
      if (want !== lyricsOn) {
        lyricsOn = want;
        $("#lyrBtn").classList.toggle("on", want);
        $("#lyrPanel").hidden = !want;
        if (want) { lyricsTrackId = null; loadLyrics(); }
      }
    } else if (!lyricsOn) {
      lyricsOn = true;
      $("#lyrBtn").classList.add("on");
      $("#lyrPanel").hidden = false;
      lyricsTrackId = null;
      loadLyrics();
    }
    return;
  }
  try {
    await loadVis(name);
  } catch (err) {
    visError(`shader ${name}: ${err.message || err}`);
  }
  visRaf = requestAnimationFrame(visFrame);
}

// Build an "artist · album [· year]" line where the artist links to the artist
// page and the album to its album view (both close Now Playing first). Shared
// by the static display and the top-left mini-meta.
function fillNpSub(sub, t, withYear) {
  sub.textContent = "";
  const artist = t.artist || t.albumArtist;
  if (artist) {
    const a = document.createElement("span");
    a.textContent = artist;
    if (t.albumArtist && t.albumArtist !== "Unknown Artist") {
      a.className = "lnk";
      a.onclick = e => { e.stopPropagation(); closeNowPlaying(); gotoArtist(t.albumArtist); };
    }
    sub.appendChild(a);
  }
  if (t.album) {
    const b = document.createElement("span");
    b.className = "npAlbum";
    b.textContent = t.album;
    if (t.releaseId) {
      b.classList.add("lnk");
      b.onclick = e => { e.stopPropagation(); closeNowPlaying(); openAlbumView(t.releaseId); };
    }
    sub.appendChild(b);
  }
  if (withYear && t.year) {
    const y = document.createElement("span");
    y.className = "npAlbum";
    y.textContent = t.year;
    sub.appendChild(y);
  }
}

function updateStaticView() {
  const t = cur();
  if (!t || $("#npView").hidden) return;
  setQueueArt($("#stArt"));
  $("#stTitle").textContent = t.title || "";
  fillNpSub($("#stSub"), t, true);
  $("#stFmt").textContent = t ? fmtCodec(t) : "";
  const art = queueArt();
  // The cover itself, blurred and saturated, is the backdrop (a small copy is
  // plenty); the palette colour shows through until it loads.
  let back = art;
  if (t.kind === "lib" && t.hasArt && t.releaseId) back = artURL(t.releaseId, 192 / Math.min(window.devicePixelRatio || 1, 3));
  $("#stBack").style.backgroundImage = back ? `url("${back}")` : "";
  if (art) {
    paletteFromImage(art).then(p => {
      if (p) $("#npView").style.setProperty("--stBg", p.bg);
    }).catch(() => {});
  }
}

// Create the analysis graph on the FIRST play, not when the Now Playing
// view opens: rerouting the element mid-listen can audibly change level,
// so the routing must be constant from the start of playback.
function ensureFeeder() {
  if (visFeeder || NO_VIS) return;
  try {
    visFeeder = new VIS.Feeder(audio.el);
    visFeeder.attach(otherEl().el); // both elements share the graph
    visFeeder.setSourceRate(elementRate(cur()));
  } catch (err) {
    console.error("feeder init", err);
  }
}
eachAudio("play", ensureFeeder);

async function showNowPlaying() {
  if (!cur()) return;
  $("#npView").hidden = false;
  document.body.classList.add("npOpen"); // the transport bar floats over the view
  setBehindNowPlaying(true);
  $("#npBtnTop").classList.add("on");
  try {
    if (NO_VIS) { await selectVis("static"); updateNpView(); updateCrumbs(); return; }
    ensureFeeder();
    setNativeTap(true);
    if (visFeeder.ctx.state === "suspended") visFeeder.ctx.resume();
    visFeeder.setSourceRate(elementRate(cur()));
    if (!visEngine) {
      buildEngine();
      const sel = $("#visSel");
      sel.innerHTML = VIS_LIST.map(n => `<option value="${n}">${esc(n.replace(/_/g, " "))}</option>`).join("");
      sel.value = visName;
      sel.onchange = () => selectVis(sel.value);
    }
    await selectVis(visName);
  } catch (err) {
    console.error(err);
    visError(`visualizer init failed: ${err.message || err}`);
  }
  updateNpView();
  updateCrumbs();
}

let visCtxLost = false;
function buildEngine() {
  visEngine = new VIS.Engine($("#visCanvas"));
  // Backgrounding a tab can make the browser drop the WebGL context, which
  // orphans textures/programs: recover by rebuilding instead of needing a
  // page refresh.
  const cv = $("#visCanvas");
  cv.addEventListener("webglcontextlost", e => { e.preventDefault(); visCtxLost = true; });
  cv.addEventListener("webglcontextrestored", async () => {
    try {
      buildEngine();
      if (visName !== "static") await loadVis(visName);
      visCtxLost = false;
      if (!$("#npView").hidden && !visRaf) visRaf = requestAnimationFrame(visFrame);
    } catch (err) { visError(`restore failed: ${err.message || err}`); }
  });
}

// Returning to the tab: resume the possibly auto-suspended audio context and
// restart the render loop if it stalled while hidden.
document.addEventListener("visibilitychange", () => {
  if (document.hidden || $("#npView").hidden) return;
  if (visFeeder && visFeeder.ctx.state === "suspended") visFeeder.ctx.resume();
  if (visName === "static" || visCtxLost) return;
  cancelAnimationFrame(visRaf);
  visRaf = requestAnimationFrame(visFrame);
});

// Direct output bypasses the browser's audio graph, so the engine hands back a
// copy of what it is sending the device for the visualizers to analyse.
let tapOn = false, tapBusy = false;
function setNativeTap(on) {
  on = !!(on && nativeOut.on && !nativeOut.mobile);
  if (on === tapOn) return;
  tapOn = on;
  if (TAURI) nativeOut.invoke("audio_tap", { on });
}
function pumpNativeTap() {
  if (!tapOn || tapBusy || !visFeeder) return;
  tapBusy = true;
  TAURI.core.invoke("audio_take_tap").then(buf => {
    tapBusy = false;
    if (!tapOn || !buf || !buf.byteLength) return;
    visFeeder.pushPCM(new Float32Array(buf instanceof ArrayBuffer ? buf : new Uint8Array(buf).buffer), nativeOut.format?.rate || 44100);
  }).catch(() => { tapBusy = false; });
}

function hideNowPlaying() {
  setNativeTap(false);
  cancelAnimationFrame(visRaf);
  visRaf = 0;
  if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
  $("#npView").hidden = true;
  document.body.classList.remove("npOpen");
  setBehindNowPlaying(false);
  $("#npBtnTop").classList.remove("on");
  updateCrumbs();
}

function updateNpView() {
  const t = cur();
  if ($("#npView").hidden || !t) return;
  setQueueArt($("#npvArt"));
  $("#npvTitle").textContent = t.title || "";
  fillNpSub($("#npvSub"), t, false);
  if (lyricsOn) loadLyrics();
  if (visName === "static") updateStaticView();
}

$("#npArt").onclick = openNowPlaying;
$("#npBtnTop").onclick = () => ($("#npView").hidden ? openNowPlaying() : closeNowPlaying());
// On touch the whole title block of the mini player opens Now Playing (the
// artist and album there are links only for a mouse; they are too small to aim
// at with a thumb, and Now Playing has them at a usable size).
$("#npMeta").addEventListener("click", e => {
  if (!isTouch()) return;
  e.stopPropagation();
  e.preventDefault();
  openNowPlaying();
}, true);
// Fullscreen means something on a desktop window; a phone app already is.
$("#fsBtn").hidden = !document.documentElement.requestFullscreen || TOUCH_FIRST;
$("#npvClose").onclick = closeNowPlaying;
document.addEventListener("keydown", e => {
  if (e.key !== "Escape" || !modal.hidden) return;
  if (!$("#npView").hidden) closeNowPlaying();
  else if (!$("#albumView").hidden) closeAlbumView();
  else if (!$("#artistView").hidden) closeArtistView();
});
function toggleFullscreen() {
  // Fullscreen the whole document, not just #npView: otherwise body-level
  // overlays (queue drawer, modals, login, breadcrumbs) aren't in the
  // fullscreen subtree and their buttons appear to "break".
  if (document.fullscreenElement) document.exitFullscreen();
  else document.documentElement.requestFullscreen?.();
}
$("#visCanvas").addEventListener("dblclick", toggleFullscreen);
$("#fsBtn").onclick = toggleFullscreen;
document.addEventListener("fullscreenchange", () => {
  const fs = !!document.fullscreenElement;
  $("#fsBtn").innerHTML = icon(fs ? "minimize" : "maximize");
  $("#fsBtn").title = fs ? "Exit fullscreen" : "Fullscreen";
});
$("#visParamsBtn").onclick = () => { $("#visParams").hidden = !$("#visParams").hidden; };
eachAudio("play", onActive(updateNpView));
eachAudio("pause", onActive(updateNpView));

// Transport text: overflowing lines marquee-scroll on hover.
$("#npMeta").addEventListener("mouseenter", () => {
  for (const sel of ["#npTitle", "#npSub"]) {
    const p = $(sel), m = p.querySelector(".mq");
    const over = m.scrollWidth - p.clientWidth;
    if (over > 4) {
      m.style.setProperty("--mqd", `-${over + 14}px`);
      m.style.animationDuration = `${Math.max(3, over / 30)}s`;
      m.classList.add("scrolling");
    }
  }
});
$("#npMeta").addEventListener("mouseleave", () => {
  document.querySelectorAll("#npMeta .mq.scrolling").forEach(m => m.classList.remove("scrolling"));
});

// ---------- lyrics (LRCLIB / .lrc sidecars) ----------

let lyricsOn = false;
let lyricsTrackId = null;
let lyricsLines = null;  // [{t, txt}] when synced
let lyricsIdx = -1;

function parseLRC(text) {
  const out = [];
  for (const raw of text.split(/\r?\n/)) {
    const times = [...raw.matchAll(/\[(\d+):(\d+(?:\.\d+)?)\]/g)];
    if (!times.length) continue;
    const txt = raw.replace(/\[[^\]]*\]/g, "").trim();
    for (const t of times) out.push({ t: Number(t[1]) * 60 + Number(t[2]), txt });
  }
  out.sort((a, b) => a.t - b.t);
  return out.length ? out : null;
}

async function loadLyrics() {
  const trk = cur();
  const box = $("#lyrBox");
  if (!trk) { box.innerHTML = ""; return; }
  const key = trk.kind === "cd" ? `cd:${trk.discid}:${trk.n}` : `t:${trk.tid}`;
  if (lyricsTrackId === key) return;
  lyricsTrackId = key;
  lyricsLines = null;
  lyricsIdx = -1;
  $("#lyrPanel").classList.add("none");
  box.innerHTML = `<div class="hint">Looking for lyrics</div>`;
  const url = trk.kind === "cd"
    ? `/api/lyrics?key=${encodeURIComponent(key)}&artist=${encodeURIComponent(trk.artist || trk.albumArtist)}` +
      `&title=${encodeURIComponent(trk.title)}&album=${encodeURIComponent(trk.album)}` +
      `&duration=${Math.round((trk.durationMs || 0) / 1000)}`
    : `/api/tracks/${trk.tid}/lyrics`;
  let d;
  try {
    d = await (await fetch(url)).json();
  } catch {
    box.innerHTML = `<div class="hint">lyrics fetch failed</div>`;
    return;
  }
  if (lyricsTrackId !== key) return; // track changed mid-fetch
  lyricsLines = d.synced ? parseLRC(d.synced) : null;
  $("#lyrPanel").classList.toggle("none", !lyricsLines && !d.plain);
  $("#lyrPanel").classList.toggle("plain", !lyricsLines && !!d.plain); // unsynced text reads from the top
  if (lyricsLines) {
    box.innerHTML = lyricsLines.map((l, i) =>
      `<div class="lyrLine" data-i="${i}">${esc(l.txt) || "&nbsp;"}</div>`).join("");
  } else if (d.plain) {
    box.innerHTML = `<div class="lyrPlain">${esc(d.plain)}</div>`;
  } else {
    box.innerHTML = `<div class="hint">No lyrics for this track</div>`;
  }
  $("#lyrPanel").scrollTop = 0; // fresh track, fresh scroll
}

function lyricsTick() {
  if (!lyricsOn || !lyricsLines) return;
  const cur = seekBase + (audio.currentTime || 0);
  let i = lyricsLines.length - 1;
  while (i >= 0 && lyricsLines[i].t > cur) i--;
  if (i === lyricsIdx) return;
  lyricsIdx = i;
  // Sung lines dim, the current one stands out, the ones to come sit between.
  const lines = $("#lyrBox").children;
  for (let k = 0; k < lines.length; k++) {
    lines[k].classList.toggle("on", k === i);
    lines[k].classList.toggle("past", k < i);
  }
  if (i >= 0 && lines[i]) {
    // Scroll the panel itself (scrollIntoView would also drag the page around).
    const panel = $("#lyrPanel"), el = lines[i];
    panel.scrollTo({ top: el.offsetTop - panel.clientHeight / 2 + el.offsetHeight / 2, behavior: "smooth" });
  }
}
// Click a synced line to jump to it.
$("#lyrBox").addEventListener("click", e => {
  const el = e.target.closest(".lyrLine");
  if (!el || !lyricsLines) return;
  const l = lyricsLines[Number(el.dataset.i)];
  if (!l) return;
  if (!audio.src) { resumeAt = l.t; transportPlay(); } else seekTo(l.t);
  lyricsIdx = -2;
});

$("#npAddBtn").onclick = () => { const e = cur(); if (e && e.kind === "lib" && e.tid != null) pickPlaylist({ tracks: [e.tid] }, e.title); };
$("#lyrBtn").onclick = () => {
  lyricsOn = !lyricsOn;
  if (NO_VIS) try { localStorage.setItem("polycarbonate.lyrics", lyricsOn ? "1" : "0"); } catch {}
  $("#lyrBtn").classList.toggle("on", lyricsOn);
  $("#lyrPanel").hidden = !lyricsOn;
  if (lyricsOn) { lyricsTrackId = null; loadLyrics(); }
};
eachAudio("timeupdate", onActive(lyricsTick));
eachAudio("seeked", onActive(() => { lyricsIdx = -2; lyricsTick(); }));

// ---------- queue panel ----------

// Pointer-driven row reorder (native HTML5 DnD is unreliable, esp. Firefox).
// The grabbed row lifts out as a floating clone that follows the pointer; the
// real row becomes an invisible gap that slides to each insertion point while
// the rest of the list reflows with a FLIP animation. On release the clone
// snaps to the gap and the queue model is rebuilt from the final DOM order.
function startQueueDrag(e, from, row, list, pickedUp) {
  if (e.cancelable && e.pointerType !== "touch") e.preventDefault();
  // While a row is held on a touch screen, finger movement drags it instead of
  // scrolling the list.
  const noScroll = ev => { if (ev.cancelable) ev.preventDefault(); };
  document.addEventListener("touchmove", noScroll, { passive: false });
  qRenderFlush(); // ensure every row is in the DOM before we reorder from it
  const startRect = row.getBoundingClientRect();
  const startY = e.clientY;
  const grabY = e.clientY - startRect.top;
  const curEntry = Q[qIndex];
  let dragging = false, float = null;

  const begin = () => {
    dragging = true;
    document.body.style.userSelect = "none";
    float = row.cloneNode(true);
    float.classList.add("qFloat");
    float.style.width = startRect.width + "px";
    float.style.left = startRect.left + "px";
    float.style.top = startRect.top + "px";
    document.body.appendChild(float);
    row.classList.add("qGhost");
  };

  // Move the gap to sit before `before` (or to the end), animating the rows
  // that shift via First-Last-Invert-Play.
  const flipMove = before => {
    const movers = [...list.querySelectorAll(".qRow")];
    const firsts = movers.map(m => m.getBoundingClientRect().top);
    if (before) list.insertBefore(row, before); else list.appendChild(row);
    movers.forEach((m, k) => {
      const delta = firsts[k] - m.getBoundingClientRect().top;
      if (!delta) return;
      m.style.transition = "none";
      m.style.transform = `translateY(${delta}px)`;
      requestAnimationFrame(() => {
        m.style.transition = "transform .18s ease";
        m.style.transform = "";
      });
    });
  };

  const onMove = ev => {
    if (!dragging) {
      if (Math.abs(ev.clientY - startY) < 4) return;
      begin();
    }
    float.style.top = (ev.clientY - grabY) + "px";
    const sibs = [...list.querySelectorAll(".qRow:not(.qGhost)")];
    let before = null;
    for (const s of sibs) {
      const r = s.getBoundingClientRect();
      if (ev.clientY < r.top + r.height / 2) { before = s; break; }
    }
    if (before !== row.nextElementSibling) flipMove(before);
  };

  const onUp = () => {
    document.removeEventListener("pointermove", onMove);
    document.removeEventListener("pointerup", onUp);
    document.removeEventListener("pointercancel", onUp);
    document.removeEventListener("touchmove", noScroll);
    document.body.style.userSelect = "";
    if (!dragging) return;
    // swallow the click that follows this pointerup so it can't jump tracks
    document.addEventListener("click",
      ev2 => { ev2.stopPropagation(); ev2.preventDefault(); }, { capture: true, once: true });
    const dest = row.getBoundingClientRect();
    float.style.transition = "top .16s ease, left .16s ease";
    float.style.top = dest.top + "px";
    float.style.left = dest.left + "px";
    const done = () => {
      if (!float) return;
      float.remove(); float = null;
      row.classList.remove("qGhost");
      // Rebuild Q from the new DOM order; each row's data-qi indexes the pre-drag Q.
      const snap = Q;
      Q = [...list.querySelectorAll(".qRow")].map(r => snap[Number(r.dataset.qi)]);
      qIndex = Q.indexOf(curEntry);
      renderQueuePanel();
    };
    float.addEventListener("transitionend", done, { once: true });
    setTimeout(done, 240); // fallback if the snap distance is zero
  };

  document.addEventListener("pointermove", onMove);
  document.addEventListener("pointerup", onUp);
  document.addEventListener("pointercancel", onUp);
  if (pickedUp) begin(); // held long enough on touch: lift it straight away
}

// Row controls are wired once via delegation (below), and the (potentially huge)
// row list is built as a single HTML string: per-row createElement + querySelector
// + addEventListener was the hitch on a shuffle-all-sized queue. We also skip the
// build entirely while the drawer is closed, rendering lazily when it opens.
// The grip (dots) and remove (×) are drawn in CSS, not per-row SVG <use>: at
// shuffle-all size that's ~10k fewer SVG nodes. And rather than build the whole
// (possibly 1000s-long) list in one blocking pass, we render the first screenful
// synchronously so the drawer opens instantly, then fill the rest across frames.
const Q_PLAY = icon("play");
function qRowHTML(e, i) {
  return `<div class="qRow${i === qIndex ? " cur" : ""}${i < qIndex ? " past" : ""}" data-qi="${i}">` +
    `<span class="qGrip" title="Drag to reorder"></span>` +
    `<span class="qNo">${i === qIndex ? Q_PLAY : i + 1}</span>` +
    `<span class="qT"><span class="qTitle">${esc(e.title || "")}</span><span class="qSub">${esc(e.artist || e.albumArtist || "")}</span></span>` +
    (!SHARE && e.kind === "lib" && e.tid != null ? `<button class="qAdd" title="Add to playlist" aria-label="Add to playlist">+</button>` : "") +
    (i === qIndex ? `<span class="qRm" aria-hidden="true"></span>` : `<button class="qRm" title="Remove from queue">×</button>`) + `</div>`;
}
let qRenderToken = 0, qRenderNext = 0;
// Finish a pending chunked render immediately (e.g. before a drag needs the full DOM).
function qRenderFlush() {
  const list = $("#queueList");
  if (!list || qRenderNext <= 0 || qRenderNext >= Q.length) return;
  const html = [];
  for (let i = qRenderNext; i < Q.length; i++) html.push(qRowHTML(Q[i], i));
  list.insertAdjacentHTML("beforeend", html.join(""));
  qRenderNext = Q.length;
  qRenderToken++; // cancel the scheduled filler
}
function renderQueuePanel() {
  const list = $("#queueList");
  if (!list) return;
  $("#queueCount").textContent = Q.length ? `${qIndex + 1} / ${Q.length}` : "empty";
  saveQueue();
  if (!queueDrawerOpen()) { list.dataset.stale = "1"; qRenderNext = 0; return; }
  list.dataset.stale = "";
  const token = ++qRenderToken;
  const FIRST = 120, CHUNK = 300;
  list.innerHTML = Q.slice(0, FIRST).map(qRowHTML).join("");
  qRenderNext = Math.min(FIRST, Q.length);
  const cur = list.querySelector(".qRow.cur");
  if (cur && qIndex < FIRST) cur.scrollIntoView({ block: "nearest" });
  const step = () => {
    if (token !== qRenderToken) return; // superseded or flushed
    const html = [];
    const end = Math.min(qRenderNext + CHUNK, Q.length);
    for (let i = qRenderNext; i < end; i++) html.push(qRowHTML(Q[i], i));
    list.insertAdjacentHTML("beforeend", html.join(""));
    qRenderNext = end;
    if (qRenderNext < Q.length) requestAnimationFrame(step);
    else if (qIndex >= FIRST) { const c = list.querySelector(".qRow.cur"); if (c) c.scrollIntoView({ block: "nearest" }); }
  };
  if (qRenderNext < Q.length) requestAnimationFrame(step);
}
$("#queueList").addEventListener("click", ev => {
  const row = ev.target.closest(".qRow");
  if (!row) return;
  const i = Number(row.dataset.qi);
  if (ev.target.closest(".qRm")) { ev.stopPropagation(); removeFromQueue(i); return; }
  if (ev.target.closest(".qAdd")) { ev.stopPropagation(); if (Q[i]) pickPlaylist({ tracks: [Q[i].tid] }, Q[i].title); return; }
  if (partyOn()) { partyOp({ op: "jump", index: i }); return; }
  qIndex = i; playCurrent();
});
// Any part of a row picks it up. With a mouse the drag starts once the pointer
// moves; on touch a swipe must still scroll the list, so a row is picked up by
// holding it briefly (the grip picks up at once).
$("#queueList").addEventListener("pointerdown", ev => {
  const row = ev.target.closest(".qRow");
  if (!row || ev.target.closest("button.qRm, button.qAdd") || (ev.pointerType === "mouse" && ev.button !== 0)) return;
  const list = $("#queueList"), from = Number(row.dataset.qi);
  if (ev.pointerType !== "touch" || ev.target.closest(".qGrip")) { startQueueDrag(ev, from, row, list, false); return; }
  const x0 = ev.clientX, y0 = ev.clientY;
  const cancel = () => { clearTimeout(hold); document.removeEventListener("pointermove", moved); document.removeEventListener("pointerup", cancel); document.removeEventListener("pointercancel", cancel); };
  const moved = e2 => { if (Math.hypot(e2.clientX - x0, e2.clientY - y0) > 8) cancel(); };
  const hold = setTimeout(() => { cancel(); if (navigator.vibrate) navigator.vibrate(8); startQueueDrag(ev, from, row, list, true); }, 230);
  document.addEventListener("pointermove", moved);
  document.addEventListener("pointerup", cancel);
  document.addEventListener("pointercancel", cancel);
});

// The queue is a right-side slide-out drawer, reachable from the top bar, the
// breadcrumb strip, and the Now Playing tools (all buttons carry .queueTgl).
function queueDrawerOpen() { return $("#queueDrawer").classList.contains("open"); }
function openQueueDrawer() {
  showDrawer($("#queueDrawer"));
  $("#queueScrim").hidden = false;
  document.querySelectorAll(".queueTgl").forEach(b => b.classList.add("on"));
  renderQueuePanel();
}
function closeQueueDrawer() {
  hideDrawer($("#queueDrawer"));
  $("#queueScrim").hidden = true;
  document.querySelectorAll(".queueTgl").forEach(b => b.classList.remove("on"));
}
function toggleQueueDrawer() { queueDrawerOpen() ? closeQueueDrawer() : openQueueDrawer(); }
document.querySelectorAll(".queueTgl").forEach(b => b.onclick = toggleQueueDrawer);
$("#queueScrim").onclick = closeQueueDrawer;
$("#queueDrawerClose").onclick = closeQueueDrawer;
document.addEventListener("keydown", e => {
  if (e.key === "Escape" && queueDrawerOpen()) { e.stopPropagation(); closeQueueDrawer(); }
});
$("#queueClear").onclick = () => {
  // keep the current track, drop the rest
  if (Q.length < 2 || partyOn()) return;
  const undo = { Q, qIndex, queueOrig };
  Q = [Q[qIndex]];
  qIndex = 0;
  queueOrig = null;
  renderQueuePanel();
  prepareNext();
  showToast(`Cleared ${undo.Q.length - 1} from the queue.`, false, { label: "Undo", fn: () => {
    const playing = cur();
    ({ Q, queueOrig } = undo);
    qIndex = Math.max(0, Q.indexOf(playing));
    renderQueuePanel();
    prepareNext();
  } });
};

// ---------- per-track context menu ----------

const ctxMenu = $("#ctxMenu");
function closeCtx() { ctxMenu.hidden = true; }
document.addEventListener("click", closeCtx);
document.addEventListener("scroll", closeCtx, true);

// Show a context menu of actions for a set of entries (one track, or a whole
// ---------- deep links ----------
// Hash-based so no server routing is needed. Album/song links key off the
// release id (unambiguous, but re-created on a rescan/edit: a stale link just
// reports it's gone); artist links key off the name, which is stable.
function linkFor(kind, a, b) {
  // In the app, links point at the server's own web UI so they work when shared.
  const base = API_BASE ? API_BASE + "/" : location.href.split("#")[0];
  if (kind === "album") return `${base}#album/${a}`;
  if (kind === "song") return `${base}#song/${a}/${b}`;
  if (kind === "artist") return `${base}#artist/${encodeURIComponent(a)}`;
  return base;
}

async function copyText(text, okMsg) {
  try {
    // navigator.clipboard needs a secure context; behind Caddy that's fine, but
    // on plain http (direct to :8080) fall back to a throwaway textarea + execCommand.
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
    } else {
      const ta = document.createElement("textarea");
      ta.value = text;
      ta.style.cssText = "position:fixed;top:0;left:0;opacity:0";
      document.body.appendChild(ta);
      ta.select();
      document.execCommand("copy");
      ta.remove();
    }
    showToast(okMsg || "Copied.");
  } catch {
    showToast("Copy failed.");
  }
}

// Right-click on any artist name: Go to artist + Copy link (no play entries,
// since we don't want to fetch every album just to build a queue on hover).
function wireArtistCtx(el, getName) {
  if (!el) return;
  el.oncontextmenu = e => {
    e.preventDefault();
    e.stopPropagation();
    const name = getName();
    if (!name) return;
    openContextMenu(e.clientX, e.clientY, [], { artist: () => gotoArtist(name), save: { kind: "artist", name } }, linkFor("artist", name));
  };
}

// album/artist). `nav` optionally adds Go-to-album / Go-to-artist. `link` (a
// deep-link URL) optionally adds Copy link. Play items are skipped when there
// are no entries (e.g. an artist-name right-click).
function openContextMenu(x, y, entries, nav, link) {
  const items = [];
  if (entries && entries.length) {
    items.push(["Play", () => setQueue(entries.slice(), 0)]);
    items.push(["Play next", () => playNextInQueue(entries.slice())]);
    items.push(["Add to queue", () => enqueue(entries.slice())]);
  }
  for (const it of userCtxItems(entries, nav)) items.push(it);
  if (nav?.album) items.push(["Go to album", nav.album]);
  if (nav?.artist) items.push(["Go to artist", nav.artist]);
  if (link && !SHARE) items.push(["Copy link", () => copyLink(link)]);
  ctxMenu.innerHTML = items.map((it, i) => `<button data-i="${i}">${esc(it[0])}</button>`).join("");
  ctxMenu.querySelectorAll("button").forEach((b, i) => b.onclick = e => {
    e.stopPropagation(); closeCtx(); items[i][1]();
  });
  ctxMenu.hidden = false;
  const w = ctxMenu.offsetWidth, h = ctxMenu.offsetHeight;
  ctxMenu.style.left = Math.min(x, innerWidth - w - 8) + "px";
  ctxMenu.style.top = Math.min(y, innerHeight - h - 8) + "px";
}

// ---------- volume ----------

const vol = $("#vol");
const VOL_FILL = "#3d568c"; // darker, muted take on the accent

function paintVol() {
  const p = Math.round(Number(vol.value) * 100);
  vol.style.background = `linear-gradient(to right, ${VOL_FILL} ${p}%, var(--bg) ${p}%)`;
  $("#volPct").textContent = `${p}%`;
  // Button glyph tracks the level (muted / low / high).
  const v = Number(vol.value);
  $("#volBtn").innerHTML = icon(v === 0 ? "volume-x" : v < 0.5 ? "volume-1" : "volume-2");
}
vol.value = localStorage.getItem("polycarbonate.vol") ?? "1";
audioEls.forEach(el => el.volume = Number(vol.value));
paintVol();
vol.oninput = () => {
  audioEls.forEach(el => el.volume = Number(vol.value));
  paintVol();
  paintChain();
  try { localStorage.setItem("polycarbonate.vol", vol.value); } catch {}
};
// Volume button toggles the slider popup; clicks inside it don't close it.
$("#volBtn").onclick = e => {
  e.stopPropagation();
  const p = $("#volPop");
  const was = p.hidden;
  closeMenus();
  if (!was) return;
  p.style.transform = "";
  p.hidden = false;
  const r = p.getBoundingClientRect();
  const dx = r.left < 8 ? 8 - r.left : r.right > innerWidth - 8 ? innerWidth - 8 - r.right : 0;
  if (dx) p.style.transform = `translateX(calc(-50% + ${Math.round(dx)}px))`;
  vol.focus();
};
$("#volPop").addEventListener("click", e => e.stopPropagation());

// ---------- login UI ----------

function openChangePassword() {
  closeMenus();
  openModal(`
    <div class="mhead"><h3>Change password</h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody">
      <form id="pwForm" class="pwForm">
        <input id="pwCur" type="password" placeholder="Current password" autocomplete="current-password">
        <input id="pwNew" type="password" placeholder="New password (8+ characters)" autocomplete="new-password">
        <input id="pwNew2" type="password" placeholder="Confirm new password" autocomplete="new-password">
        <div id="pwErr" class="loginErr" hidden></div>
        <div class="pwActions"><button type="submit" id="pwSubmit">Update password</button></div>
      </form>
    </div>`);
  $("#mClose").onclick = closeModal;
  setTimeout(() => $("#pwCur").focus(), 30);
  $("#pwForm").onsubmit = async e => {
    e.preventDefault();
    const cur = $("#pwCur").value, nw = $("#pwNew").value, nw2 = $("#pwNew2").value;
    const err = $("#pwErr");
    err.hidden = true;
    if (nw.length < 8) { err.textContent = "New password must be at least 8 characters."; err.hidden = false; return; }
    if (nw !== nw2) { err.textContent = "The new passwords don't match."; err.hidden = false; return; }
    const btn = $("#pwSubmit");
    btn.disabled = true;
    try {
      const res = await fetch("/api/password", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ current: cur, new: nw }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        err.textContent = d.error || "Could not change the password.";
        err.hidden = false;
        return;
      }
      closeModal();
      showToast("Password changed");
    } finally {
      btn.disabled = false;
    }
  };
}
$("#pwBtn").onclick = openChangePassword;

// ---------- session ----------
const ROLE_NAMES = { playback: "Playback", library: "Library", admin: "Admin" };

// Show only what this account's access level can use (the server enforces it
// regardless; this just keeps dead buttons off the screen).
// Who may change an album (tags, cover, match, history): an admin, or the
// library account that owns it.
const canEdit = rel => can("admin") || (can("library") && !!rel && myLib.owned.has(rel.id));
// Whether this account may change its own password: any account except a
// shared, blank-password one (the server says which; see userdata.js).
let canChangePw = false;
function applyRoleUI() {
  for (const id of ["#exportBtn", "#matchBtn", "#uploadBtn"]) $(id).hidden = !can("library");
  if (!can("library")) $("#cdBtn").hidden = true; // (shown by cd.js, in the app, when there is a drive)
  // acting on the whole library is for admins
  for (const id of ["#scan", "#batchBtn", "#variantsBtn"]) $(id).hidden = !can("admin");
  $("#pwBtn").hidden = !canChangePw; // every account with a password of its own
  $("#authBtn").textContent = authUser ? `Sign out (${authUser})` : "Sign out";
}

// The server rejected our token (expired, signed out elsewhere, account
// removed): forget it and return to the sign-in screen.
let authDropping = false;
function onAuthExpired() {
  if (authDropping || NEEDS_SIGNIN) return;
  authDropping = true;
  delete conn.auth[API_BASE];
  saveConn();
  location.reload();
}

function switchServer() {
  try { sessionStorage.setItem("polycarbonate.pick", "1"); } catch {}
  location.reload();
}
$("#switchBtn").onclick = switchServer;
$("#authBtn").onclick = async () => {
  closeMenus();
  try { await fetch("/api/logout", { method: "POST" }); } catch {}
  authDropping = true;
  delete conn.auth[API_BASE];
  saveConn();
  location.reload();
};

// Resolve what was typed to a reachable Polycarbonate server. A bare host is tried as
// https first, then http (LAN boxes).
async function probeServer(raw) {
  raw = raw.trim().replace(/\/+$/, "");
  if (!raw) throw new Error("Enter the server address.");
  const cands = /^https?:\/\//i.test(raw) ? [raw] : [`https://${raw}`, `http://${raw}`];
  let last = "No Polycarbonate server answered there.";
  for (const base of cands) {
    try {
      const ctl = new AbortController();
      const t = setTimeout(() => ctl.abort(), 8000);
      const res = await _fetch(`${base}/api/ping`, { signal: ctl.signal });
      clearTimeout(t);
      const j = res.ok ? await res.json().catch(() => null) : null;
      if (j && j.app === "polycarbonate") return base === location.origin ? "" : base;
      last = "That address answered, but it isn't a Polycarbonate server.";
    } catch {}
  }
  throw new Error(last);
}

// The privacy page (privacy.html, which the server also serves on its own) in a dialog.
async function openPrivacy() {
  openModal(`<div class="mhead"><h3>Privacy</h3><button id="mClose">${icon("x")}</button></div><div class="mbody privacyBody">${skelRows(6)}</div>`);
  $("#mClose").onclick = closeModal;
  try {
    const doc = new DOMParser().parseFromString(await (await _fetch("privacy.html")).text(), "text/html");
    const main = doc.querySelector("#privacy");
    main.querySelector("h1").remove();
    if (modalBox.querySelector(".privacyBody")) modalBox.querySelector(".privacyBody").innerHTML = main.innerHTML;
  } catch { if (modalBox.querySelector(".privacyBody")) modalBox.querySelector(".privacyBody").textContent = "The privacy page could not be loaded."; }
}

// Delete the signed-in account: what goes is shown first, and the password is asked for.
function openDeleteAccount() {
  openModal(`<div class="mhead"><h3>Delete account <span class="mhSub">${esc(authUser)}</span></h3><button id="mClose">${icon("x")}</button></div>
    <form class="mbody" id="delForm">
      <p class="delWhat">Your account on ${esc((API_BASE || location.host).replace(/^https?:\/\//, ""))} is removed, with its playlists, saved library, settings, API tokens and Last.fm link. This can't be undone.</p>
      ${myLib.owned.size ? `<label class="delAlbums"><input type="checkbox" id="delAlbums"> Also remove the ${myLib.owned.size === 1 ? "album" : `${myLib.owned.size} albums`} I added <span class="dim">(otherwise ${myLib.owned.size === 1 ? "it stays" : "they stay"} in the library; one that someone else has saved passes to them)</span></label>` : ""}
      <div class="artSearch"><input id="delPass" type="password" placeholder="Password" aria-label="Password" autocomplete="current-password"></div>
      <div class="mfoot"><span id="mStatus" role="status"></span><button type="button" class="act" id="delCancel">Cancel</button><button class="act danger" id="delGo">Delete account</button></div>
    </form>`);
  $("#mClose").onclick = $("#delCancel").onclick = closeModal;
  $("#delForm").onsubmit = async e => {
    e.preventDefault();
    $("#delGo").disabled = true;
    const r = await fetch("/api/me", { method: "DELETE", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ password: $("#delPass").value, albums: !!($("#delAlbums") && $("#delAlbums").checked) }) });
    if (!r.ok) {
      const d = await r.json().catch(() => ({}));
      $("#mStatus").textContent = d.error || "That didn't work.";
      $("#delGo").disabled = false;
      return;
    }
    // Gone: forget the session and return to the sign-in screen.
    authDropping = true;
    delete conn.auth[API_BASE];
    saveConn();
    location.reload();
  };
  setTimeout(() => $("#delPass") && $("#delPass").focus(), 30);
}

// Sign-in screen: server (this one, a saved one, or a new address) + account.
function openSignin() {
  const sel = $("#siServer"), url = $("#siUrl"), user = $("#siUser"), pass = $("#siPass"), err = $("#siErr"), btn = $("#siSubmit");
  const opts = [];
  if (!IS_APP) opts.push(["", location.host]);
  for (const u of conn.servers) opts.push([u, u.replace(/^https?:\/\//, "")]);
  opts.push(["+", "Other server"]);
  sel.innerHTML = opts.map(([v, l]) => `<option value="${esc(v)}">${esc(l)}</option>`).join("");
  sel.value = opts.some(o => o[0] === conn.server) ? conn.server : opts[0][0];
  const sync = () => {
    const other = sel.value === "+";
    url.hidden = !other;
    const saved = other ? null : conn.auth[sel.value];
    user.value = saved?.user || "";
    pass.value = "";
    pass.placeholder = saved?.token ? "Password (signed in already)" : "Password";
    err.hidden = true;
  };
  sel.onchange = () => { sync(); (sel.value === "+" ? url : user).focus(); };
  sync();
  // "Switch server" can be backed out of while the old session is still good.
  $("#siCancel").hidden = !(pickServer && authToken && (!IS_APP || API_BASE));
  $("#siCancel").onclick = () => location.reload();
  $("#signinView").hidden = false;
  setTimeout(() => (sel.value === "+" ? url : user.value ? pass : user).focus(), 30);

  let httpWarned = "";
  $("#siPrivacy").onclick = openPrivacy;
  $("#siHelp").hidden = !IS_APP;
  $("#signinForm").onsubmit = async e => {
    e.preventDefault();
    err.hidden = true;
    btn.disabled = true;
    const fail = msg => { err.textContent = msg; err.hidden = false; btn.disabled = false; };
    let base;
    try { base = sel.value === "+" ? await probeServer(url.value) : sel.value; }
    catch (ex) { return fail(ex.message); }
    // A server reached over plain http: the password and everything after it
    // would travel unencrypted. Say so once per server, and go on only if
    // Sign in is pressed again.
    const origin = base || location.origin;
    conn.httpOk = Array.isArray(conn.httpOk) ? conn.httpOk : [];
    if (/^http:\/\//i.test(origin) && !conn.httpOk.includes(origin) && httpWarned !== origin) {
      httpWarned = origin;
      err.textContent = `${origin.replace(/^http:\/\//i, "")} is not using https, so your password and everything else you send it can be read on the way. Press Sign in again to go on anyway.`;
      err.classList.add("siWarn");
      err.hidden = false;
      btn.disabled = false;
      return;
    }
    err.classList.remove("siWarn");
    if (httpWarned === origin) { conn.httpOk.push(origin); saveConn(); }
    const name = user.value.trim();
    const done = () => {
      if (base && !conn.servers.includes(base)) conn.servers.push(base);
      conn.server = base;
      saveConn();
      location.reload();
    };
    try {
      // Still signed in there as this account and no password typed: just go.
      const saved = conn.auth[base];
      if (!pass.value && saved?.token && (!name || name === saved.user)) {
        const me = await _fetch(`${base}/api/me`, { headers: { Authorization: "Bearer " + saved.token } });
        if (me.ok) return done();
        delete conn.auth[base];
      }
      if (!name) return fail("Enter a username.");
      const res = await _fetch(`${base}/api/login`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ username: name, password: pass.value }),
      });
      if (res.status === 429) return fail("Too many attempts. Try again in a minute.");
      if (!res.ok) return fail("Wrong username or password.");
      const d = await res.json();
      conn.auth[base] = { token: d.token, user: d.username || name, role: d.role || "playback" };
      done();
    } catch {
      fail("Could not reach the server.");
    }
  };
}

// Confirm the stored session with the server and pick up the account's
// current access level (an admin may have changed it since last visit).
async function verifySession() {
  applyRoleUI();
  try {
    const res = await fetch("/api/me");
    if (!res.ok) return;
    const d = await res.json();
    const wasLib = can("library");
    authUser = d.username || authUser;
    authRole = d.role || authRole;
    conn.auth[API_BASE] = { token: authToken, user: authUser, role: authRole };
    saveConn();
    applyRoleUI();
    if (!wasLib && can("library")) cdWatch();
  } catch {}
}

// Accounts table in Settings (admin).
async function renderUsers() {
  const box = $("#setUsers");
  if (!box) return;
  const res = await fetch("/api/users");
  if (!res.ok) return;
  const users = await res.json();
  const roleSel = (cur, attrs) => `<select ${attrs}>${Object.keys(ROLE_NAMES).map(r =>
    `<option value="${r}"${r === cur ? " selected" : ""}>${ROLE_NAMES[r]}</option>`).join("")}</select>`;
  box.innerHTML = `<table class="usrTable">${users.map(u => `
    <tr data-u="${esc(u.username)}">
      <td class="usrN">${esc(u.username)}</td>
      <td>${roleSel(u.role, 'class="usrRole"')}</td>
      <td><input class="usrPw" type="password" placeholder="New password" autocomplete="new-password"></td>
      <td><button class="act usrSet">Set password</button></td>
      <td><button class="act usrDel" title="Delete account"${u.username === authUser ? " disabled" : ""}>${icon("trash-2")}</button></td>
    </tr>`).join("")}
    <tr class="usrNew">
      <td><input id="usrNewName" type="text" placeholder="New account" autocapitalize="none" autocorrect="off" spellcheck="false"></td>
      <td>${roleSel("playback", 'id="usrNewRole"')}</td>
      <td><input id="usrNewPw" type="password" placeholder="Password" autocomplete="new-password"></td>
      <td colspan="2"><button class="act" id="usrAdd">Add</button></td>
    </tr></table>`;
  const call = async (method, path, body) => {
    const r = await fetch(path, { method, headers: { "Content-Type": "application/json" }, body: body ? JSON.stringify(body) : undefined });
    const d = await r.json().catch(() => ({}));
    $("#mStatus").textContent = r.ok ? "" : (d.error || "Failed.");
    if (r.ok) renderUsers();
    return r.ok;
  };
  box.querySelectorAll("tr[data-u]").forEach(tr => {
    const path = `/api/users/${encodeURIComponent(tr.dataset.u)}`;
    const orig = tr.querySelector(".usrRole").value;
    // The access level saves as soon as it is picked; the password is its own
    // field with its own button. Neither needs the other.
    tr.querySelector(".usrRole").onchange = async e => {
      const pw = tr.querySelector(".usrPw").value; // a password typed alongside goes with it
      const ok = await call("PUT", path, pw ? { role: e.target.value, password: pw } : { role: e.target.value });
      if (ok) $("#mStatus").textContent = `${tr.dataset.u} is now ${ROLE_NAMES[e.target.value].toLowerCase()}.`;
      else e.target.value = orig;
    };
    tr.querySelector(".usrSet").onclick = async () => {
      const pw = tr.querySelector(".usrPw").value;
      if (!pw) { $("#mStatus").textContent = "Type the new password first."; return; }
      if (await call("PUT", path, { password: pw })) $("#mStatus").textContent = `Password for ${tr.dataset.u} changed.`;
    };
    const del = tr.querySelector(".usrDel");
    del.onclick = () => {
      if (del.dataset.armed) return call("DELETE", path);
      del.dataset.armed = "1";               // second click confirms
      del.textContent = "Delete?";
      setTimeout(() => { if (del.isConnected) renderUsers(); }, 4000);
    };
  });
  $("#usrAdd").onclick = () => call("POST", "/api/users", {
    username: $("#usrNewName").value.trim(), password: $("#usrNewPw").value, role: $("#usrNewRole").value,
  });
}

// API tokens: list, mint, revoke. Everyone keeps their own, at their own
// access level or below; an admin sees every account's. A new token is shown
// once, in a field to copy from; after that only its last characters identify it.
async function renderTokens(fresh) {
  const box = $("#setTokens");
  if (!box) return;
  const res = await fetch("/api/tokens");
  if (!res.ok) return;
  const toks = await res.json();
  const day = t => t ? new Date(t * 1000).toLocaleDateString() : "";
  const mcpURL = (API_BASE || location.origin) + "/mcp";
  box.innerHTML = `<table class="usrTable">${toks.map(t => `
    <tr data-id="${t.id}">
      <td class="usrN" title="ends in ${esc(t.hint)}">${esc(t.name)}</td>
      <td>${ROLE_NAMES[t.role] || esc(t.role)}</td>
      ${can("admin") ? `<td class="tokDim" title="the account it acts as">${esc(t.username)}</td>` : ""}
      <td class="tokDim" title="last used">${t.lastUsed ? day(t.lastUsed) : "unused"}</td>
      <td><button class="act tokDel" title="Revoke">${icon("trash-2")}</button></td>
    </tr>`).join("")}
    <tr class="usrNew">
      <td><input id="tokNewName" type="text" placeholder="New token (what will use it)" autocapitalize="none" autocorrect="off" spellcheck="false"></td>
      <td><select id="tokNewRole" title="what the token may do: no more than this account can">${Object.keys(ROLE_NAMES).filter(r => can(r)).map(r => `<option value="${r}">${ROLE_NAMES[r]}</option>`).join("")}</select></td>
      <td colspan="3"><button class="act" id="tokAdd">Create</button></td>
    </tr></table>
    ${fresh ? `<div class="artSearch tokFresh">
      <input id="tokValue" type="text" readonly value="${esc(fresh.token)}" title="shown once: copy it now">
      <button class="act" id="tokCopy">Copy</button>
    </div>
    <div class="artSearch tokFresh">
      <input type="text" readonly value="${esc(mcpURL)}" title="the MCP endpoint this token signs in to">
    </div>` : ""}`;
  const call = async (method, path, body) => {
    const r = await fetch(path, { method, headers: { "Content-Type": "application/json" }, body: body ? JSON.stringify(body) : undefined });
    const d = await r.json().catch(() => ({}));
    $("#mStatus").textContent = r.ok ? "" : (d.error || "Failed.");
    return r.ok ? d : null;
  };
  box.querySelectorAll("tr[data-id]").forEach(tr => {
    const del = tr.querySelector(".tokDel");
    del.onclick = async () => {
      if (del.dataset.armed) { if (await call("DELETE", `/api/tokens/${tr.dataset.id}`)) renderTokens(); return; }
      del.dataset.armed = "1";               // second click confirms
      del.textContent = "Revoke?";
      setTimeout(() => { if (del.isConnected && !fresh) renderTokens(); }, 4000);
    };
  });
  $("#tokAdd").onclick = async () => {
    const made = await call("POST", "/api/tokens", { name: $("#tokNewName").value.trim(), role: $("#tokNewRole").value });
    if (made) { await renderTokens(made); $("#mStatus").textContent = "Copy the token now. It is not shown again."; }
  };
  if (fresh) {
    $("#tokValue").onfocus = e => e.target.select();
    $("#tokCopy").onclick = async () => {
      try { await navigator.clipboard.writeText(fresh.token); $("#mStatus").textContent = "Copied."; }
      catch { $("#tokValue").select(); }
    };
  }
}

// ---------- variants (duplicate / variant manager) ----------

function fmtBytes(n) {
  if (!n) return "—";
  const u = ["B", "KB", "MB", "GB"];
  let v = n, i = 0;
  while (v >= 1024 && i < u.length - 1) { v /= 1024; i++; }
  return `${v.toFixed(v < 10 && i > 0 ? 1 : 0)} ${u[i]}`;
}
function fmtFormat(m) {
  const bits = m.maxBits ? (m.minBits !== m.maxBits ? `${m.minBits}–${m.maxBits}` : m.maxBits) + "-bit" : "";
  const khz = m.sampleRate ? `${(m.sampleRate / 1000).toFixed(m.sampleRate % 1000 ? 1 : 0)} kHz` : "";
  return [m.codecs, bits, khz].filter(Boolean).join(" · ");
}
const num1 = (v, s) => (v == null ? "—" : v.toFixed(1) + (s || ""));

async function showVariants() {
  closeMenus();
  $("#varList").textContent = "Scanning for duplicates…";
  $("#variantsView").hidden = false;
  $("#variantsView").scrollTop = 0;
  let groups = [];
  try { groups = await (await fetch("/api/variants")).json(); } catch {}
  renderVariants(groups);
}
function hideVariants() { $("#variantsView").hidden = true; }

function renderVariants(groups) {
  const conf = groups.filter(g => g.confirmed).length;
  const cand = groups.length - conf;
  $("#varSub").textContent = groups.length
    ? `${conf} merged · ${cand} candidate${cand === 1 ? "" : "s"} to review`
    : "No duplicate albums detected.";
  const list = $("#varList");
  list.innerHTML = "";
  groups.forEach(g => list.appendChild(renderVariantGroup(g)));
}

function renderVariantGroup(g) {
  const card = document.createElement("div");
  card.className = "varGroup" + (g.confirmed ? " confirmed" : "");

  const head = document.createElement("div");
  head.className = "varHead";
  const title = document.createElement("div");
  title.className = "varTitle";
  const a = document.createElement("span"); a.className = "varArtist"; a.textContent = g.artist || "Unknown Artist";
  const t = document.createElement("span"); t.className = "varAlbum"; t.textContent = g.title || "";
  title.append(a, t);
  const tag = document.createElement("span");
  tag.className = "varTag " + (g.confirmed ? "ok" : "cand");
  tag.textContent = g.confirmed ? "merged" : `${g.members.length} candidates`;
  head.append(title, tag);
  card.appendChild(head);

  const best = (sel, hi) => {
    let b = null;
    for (const m of g.members) { const v = sel(m); if (v == null) continue; if (b == null || (hi ? v > b : v < b)) b = v; }
    return b;
  };
  const bestDR = best(m => m.avgDr, true), bestBits = best(m => m.maxBits, true);
  const name = "prim-" + (g.gid || g.members.map(m => m.releaseId).join("-"));

  const wrap = document.createElement("div");
  wrap.className = "varTableWrap";
  const table = document.createElement("table");
  table.className = "varTable";
  table.innerHTML = `<thead><tr><th></th><th>Source</th><th>Format</th><th>Tracks</th>
    <th>Length</th><th>Size</th><th title="Dynamic range (TT DR)">DR</th>
    <th title="Integrated loudness (LUFS)">Loud</th><th title="Max true peak (dBTP)">TP</th><th></th></tr></thead>`;
  const tb = document.createElement("tbody");
  for (const m of g.members) {
    const tr = document.createElement("tr");
    if (m.releaseId === g.primaryId) tr.classList.add("prim");
    const sel = document.createElement("td");
    sel.className = "varSel";
    if (!g.confirmed) {
      const cb = document.createElement("input");
      cb.type = "checkbox"; cb.checked = true; cb.className = "varInc"; cb.dataset.id = m.releaseId;
      cb.title = "Include in group";
      sel.appendChild(cb);
    }
    const radio = document.createElement("input");
    radio.type = "radio"; radio.name = name; radio.className = "varPrim"; radio.dataset.id = m.releaseId;
    radio.checked = m.releaseId === g.primaryId; radio.disabled = g.confirmed;
    radio.title = "Primary (the one that plays)";
    sel.appendChild(radio);
    tr.appendChild(sel);

    const cell = (txt, cls) => { const td = document.createElement("td"); td.textContent = txt; if (cls) td.className = cls; return td; };
    tr.appendChild(cell(m.source));
    tr.appendChild(cell(fmtFormat(m), bestBits && m.maxBits === bestBits ? "hi" : ""));
    tr.appendChild(cell(m.trackCount));
    tr.appendChild(cell(fmtDur(m.totalMs)));
    tr.appendChild(cell(fmtBytes(m.totalBytes)));
    tr.appendChild(cell(m.avgDr == null ? "—" : "DR" + Math.round(m.avgDr), m.avgDr != null && m.avgDr === bestDR ? "hi" : ""));
    tr.appendChild(cell(num1(m.avgLufs)));
    tr.appendChild(cell(num1(m.maxTruePeakDb)));

    const act = document.createElement("td");
    act.className = "varAct";
    const play = document.createElement("button"); play.className = "act"; play.innerHTML = icon("play"); play.title = "Play this one";
    play.onclick = () => playVariant(m.releaseId);
    const open = document.createElement("button"); open.className = "act"; open.innerHTML = icon("disc"); open.title = "Open album";
    open.onclick = () => { closeVariants(); openAlbumView(m.releaseId); };
    act.append(play, open);
    tr.appendChild(act);
    tb.appendChild(tr);
  }
  table.appendChild(tb);
  wrap.appendChild(table);
  card.appendChild(wrap);

  const foot = document.createElement("div");
  foot.className = "varFoot";
  if (g.confirmed) {
    const diss = document.createElement("button"); diss.className = "act danger"; diss.textContent = "Unmerge";
    diss.onclick = () => dissolveVariant(g.gid);
    foot.appendChild(diss);
  } else {
    const hint = document.createElement("span"); hint.className = "hint";
    hint.textContent = "Choose the primary, uncheck any that don't belong, then merge.";
    const merge = document.createElement("button"); merge.className = "primary"; merge.textContent = "Merge as variants";
    merge.onclick = () => confirmVariant(card);
    foot.append(hint, merge);
  }
  card.appendChild(foot);
  return card;
}

async function playVariant(id) {
  try { playQueue(await (await fetch(`/api/releases/${id}`)).json(), 0); } catch {}
}
async function confirmVariant(card) {
  const ids = [...card.querySelectorAll(".varInc")].filter(c => c.checked).map(c => Number(c.dataset.id));
  if (ids.length < 2) { showToast("Pick at least two to merge"); return; }
  let primaryId = Number(card.querySelector(".varPrim:checked")?.dataset.id || 0);
  if (!ids.includes(primaryId)) primaryId = ids[0];
  const res = await fetch("/api/variants", {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ ids, primaryId }),
  });
  if (!res.ok) { showToast("Merge failed"); return; }
  showToast("Merged");
  showVariants();
  loadReleases();
}
async function dissolveVariant(gid) {
  const res = await fetch(`/api/variants/${gid}`, { method: "DELETE" });
  if (!res.ok) { showToast("Unmerge failed"); return; }
  showToast("Unmerged");
  showVariants();
  loadReleases();
}
$("#variantsBtn").onclick = openVariants;
$("#varClose").onclick = closeVariants;

// ---------- routing ----------
// Every view is a URL (the same hash links "Copy link" hands out), and all
// navigation goes through it: opening a view pushes its route, and the route
// is what decides what is on screen. Browser back/forward, the app's swipe
// gestures and pasted links therefore all behave the same way.
//
//   (none) | artists | tracks      the three tabs
//   artist/<name>                  artist page
//   album/<id> | song/<id>/<tid>   album page (optionally landing on a track)
//   cd | variants                  CD page, variants manager
//   now                            Now Playing, over whatever was showing
let curRoute = null;   // the route on screen (hash without "#"; null before first load)
let underRoute = "";   // what is showing beneath Now Playing
let underTitle = "Polycarbonate";
let pendingNav = null, navQueued = false;
try { history.scrollRestoration = "manual"; } catch {}

const tabRoute = () => (SHARE ? shareData.home : view === "albums" ? "" : view);
const routeKind = r => (r || "").split("/")[0] || "albums";
// Inside a share link every route sits under the link's own prefix, so a
// reload (or forwarding the address) keeps the token.
const routeURL = r => (SHARE ? `#${SHARE_PREFIX}/${SHARE}${r ? "/" + r : ""}` : r ? "#" + r : location.pathname + location.search);
const hashRoute = () => {
  const h = location.hash.slice(1);
  const pre = `${SHARE_PREFIX}/${SHARE}`;
  return SHARE ? (h.startsWith(pre) ? h.slice(pre.length).replace(/^\//, "") : null) : h;
};

// Ask for a route. Requests made in the same tick collapse to the last one, so
// handlers written as "close this, open that" produce a single history entry.
function go(route, opts) {
  pendingNav = { route: route || "", replace: !!(opts && opts.replace) };
  if (!navQueued) { navQueued = true; queueMicrotask(flushNav); }
}
function flushNav() {
  navQueued = false;
  const n = pendingNav;
  pendingNav = null;
  if (!n || n.route === curRoute) return;
  const leavingNP = routeKind(curRoute) === "now";
  // Closing Now Playing returns to the entry it was opened from.
  if (leavingNP && n.route === underRoute && history.state && history.state.np) { history.back(); return; }
  const state = { np: n.route === "now" };
  // Leaving Now Playing for somewhere else replaces it, so Back skips it.
  if (n.replace || leavingNP) history.replaceState(state, "", routeURL(n.route));
  else history.pushState(state, "", routeURL(n.route));
  applyRoute(n.route);
}

// Navigation entry points used throughout the UI.
function openAlbumView(id, tid) { go(tid != null ? `song/${id}/${tid}` : `album/${id}`); }
function closeAlbumView() { if (["album", "song", "cd"].includes(routeKind(curRoute))) go(tabRoute()); }
function openArtistView(name) { go(`artist/${encodeURIComponent(name)}`); }
function closeArtistView() { if (routeKind(curRoute) === "artist") go(tabRoute()); }
function openCdView() { go("cd"); }
function openVariants() { closeMenus(); go("variants"); }
function closeVariants() { if (routeKind(curRoute) === "variants") go(tabRoute()); }
function openNowPlaying() { if (cur()) go("now"); }
function closeNowPlaying() { if (routeKind(curRoute) === "now") go(underRoute); }

// On a phone a screen arrives the way it will leave: in from the right when
// going somewhere, from the left when coming back, Now Playing up from the
// bottom. The class goes on the layer the route is about to show, so it runs
// as the layer appears. (navQuiet: a swipe has already done the moving.)
let navQuiet = false;
const ROUTE_LAYER = { album: "#albumView", song: "#albumView", cd: "#albumView", artist: "#artistView", playlist: "#playlistView", match: "#matchView", upload: "#uploadView", settings: "#settingsView", now: "#npView" };
function cueEnter(route) {
  const skip = navQuiet;
  navQuiet = false;
  if (skip || !isPhone() || route == null || (route || "") === curRoute) return;
  const k = routeKind(route || ""), from = routeKind(curRoute || "");
  const el = ROUTE_LAYER[k] && $(ROUTE_LAYER[k]);
  if (!el || from === "now") return; // (closing Now Playing uncovers what was there)
  const back = trail.length >= 2 && trail[trail.length - 2] === route;
  const cls = k === "now" ? "enterUp" : back ? "enterLeft" : "enterRight";
  el.classList.remove("enterLeft", "enterRight", "enterUp");
  void el.offsetWidth;
  el.classList.add(cls);
  clearTimeout(el._enter);
  el._enter = setTimeout(() => el.classList.remove(cls), 420);
}

// Put the screen in the state a route describes.
async function applyRoute(route) {
  cueEnter(route);
  // Keep a trail of the routes walked through, so the back swipe knows what it
  // is going back to. (The history API can't be asked, and its per-entry state
  // does not survive a link to the address already showing.) Arriving at the
  // route one step back in the trail counts as going back.
  if (route != null && route !== curRoute) {
    toastLeftBehind();
    if (trail.length >= 2 && trail[trail.length - 2] === route) trail.pop();
    else trail.push(route);
    if (trail.length > 200) trail.shift();
  }
  if (SHARE) {
    if (route === null) { location.reload(); return; } // the address left the link: start over normally
    // A link has one landing view instead of the library tabs.
    if (!route || ["albums", "artists", "tracks", "cd", "variants", "playlists", "playlist", "match", "upload", "settings"].includes(routeKind(route)) || (shareData.kind === "track" && route !== "now")) {
      route = shareData.home;
      history.replaceState(history.state, "", routeURL(route));
    }
    document.body.classList.toggle("shareHome", route === shareData.home);
  }
  route = route || "";
  if (route === curRoute) return;
  const prev = curRoute;
  curRoute = route;
  const p = route.split("/").map(x => { try { return decodeURIComponent(x); } catch { return x; } });
  const k = p[0] || "albums";
  const title = (name, under) => {
    document.title = name ? `${name} (Polycarbonate)` : "Polycarbonate";
    if (under !== false) underTitle = document.title;
  };
  try {
    // A party's address, opened signed in: offer to join, over wherever this is.
    if (k === "party" && !SHARE) {
      const back = prev == null || routeKind(prev) === "party" ? tabRoute() : prev;
      curRoute = prev;
      trail.pop();
      history.replaceState(history.state, "", routeURL(back));
      if (p[1]) partyOpenLink(p[1]);
      if (back !== prev) await applyRoute(back);
      return;
    }
    if (k === "now") {
      if (!cur() && !SHARE) { curRoute = underRoute; history.replaceState({}, "", routeURL(underRoute)); return; }
      await showNowPlaying();
      title(cur().title, false);
      return;
    }
    if (!$("#npView").hidden) hideNowPlaying();
    // Back from Now Playing to what was underneath: it is still there.
    if (routeKind(prev) === "now" && route === underRoute) { document.title = underTitle; return; }
    underRoute = route;
    if (!["album", "song", "cd"].includes(k)) hideAlbum();
    if (k !== "artist") hideArtist();
    if (k !== "variants") hideVariants();
    if (k !== "playlist") hidePlaylist();
    if (k !== "match") hideMatch();
    if (k !== "upload") hideUpload();
    if (k !== "settings") hideSettings();
    if (k === "albums" || k === "artists" || k === "tracks" || k === "playlists") {
      if (view !== k) { view = k; closeExpander(); renderChips(); switchMainView(); }
      // Back on the Tracks tab from an album or artist page opened over it,
      // with a different track selected there: go to that one.
      else if (k === "tracks" && trkSelId !== trkRevealedId) { await ensureTracks(); requestAnimationFrame(trkRevealSelected); }
      title("");
    } else if (k === "album" && p[1]) { await showAlbum(p[1]); title(avRel && avRel.album); }
    else if (k === "song" && p[1] && p[2]) { await showAlbum(p[1], p[2]); title(avRel && avRel.album); }
    else if (k === "artist" && p[1]) {
      if (!releases.some(r => r.albumArtist === p[1])) throw new Error("artist gone");
      // Coming back to the page that is already built keeps its scroll position.
      if (artistShown === p[1] && $("#arvAlbums").children.length) {
        $("#artistView").hidden = false;
        $("#artistView").scrollTop = artistScroll;
        updateCrumbs();
      }
      else await showArtist(p[1]);
      title(p[1]);
    } else if (k === "cd") { await showCd(); title("CD"); }
    else if (k === "variants") { await showVariants(); title("Variants"); }
    else if (k === "playlist" && p[1]) { title(await showPlaylist(p[1])); }
    else if (k === "match") { await showMatch(); title("Match library"); }
    else if (k === "upload") { await showUpload(); title("Upload"); }
    else if (k === "settings") { await showSettings(); title("Settings"); }
    else throw new Error("unknown route");
  } catch {
    showToast("That link couldn't be opened. It may have been removed or rescanned.");
    hideAlbum(); hideArtist(); hideVariants(); hidePlaylist(); hideMatch(); hideUpload(); hideSettings();
    curRoute = underRoute = tabRoute();
    history.replaceState({}, "", routeURL(curRoute));
    title("");
  }
}
const trail = [];
addEventListener("popstate", () => applyRoute(hashRoute()));
addEventListener("hashchange", () => applyRoute(hashRoute()));

// Now Playing covers the whole screen: what is underneath must not be reachable
// by keyboard or screen reader while it is open.
function setBehindNowPlaying(on) {
  document.querySelectorAll("header, main, #artistView, #albumView, #playlistView, #matchView, #uploadView, #settingsView").forEach(el => { el.inert = on; });
}

// Covers fade in as they arrive instead of popping (the rule in style.css
// applies to covers in lists; an image that fails is treated as arrived).
for (const type of ["load", "error"]) document.addEventListener(type, e => {
  const t = e.target;
  if (t && t.tagName === "IMG") t.classList.add("ld");
}, true);

// ---------- touch gestures ----------
// A sideways swipe anywhere (not just from the screen edge) goes back or
// forward; at the top level a swipe to the right opens the menu instead, and a
// swipe closes whichever drawer is open. A swipe down on the Now Playing cover
// closes it. Any downward swipe, or a tap on the very top of the screen, brings
// the collapsed top bar back.
// A swipe back is interactive, like the system's edge swipe: the screen follows
// the finger, and letting go past a third of the width (or with a flick)
// finishes it. Where the screen underneath really is the destination (Now
// Playing over anything, an album or artist opened from a top-level list) it
// is simply uncovered; otherwise a plain backing shows and the destination
// slides in once it has loaded.
const ROOT_KINDS = ["albums", "artists", "tracks", "playlists"];
const topLayer = () => ["#npView", "#albumView", "#artistView", "#playlistView", "#matchView", "#uploadView", "#settingsView"].map(q => $(q)).find(el => el && !el.hidden) || null;
function playEnter(cls) {
  const el = topLayer() || [...document.querySelectorAll("main")].find(m => !m.hidden);
  if (!el) return;
  el.classList.remove("enterLeft", "enterRight", "enterUp");
  void el.offsetWidth;
  el.classList.add(cls);
  clearTimeout(el._enter);
  el._enter = setTimeout(() => el.classList.remove(cls), 420);
}
{
  let sx = 0, sy = 0, st = 0, target = null, tracking = false;
  let decided = "", drag = null, side = null;
  // The finger's recent speed (px/ms), for what happens on letting go.
  let lx = 0, ly = 0, lt = 0, vx = 0, vy = 0;
  const EASE = "cubic-bezier(.2, .8, .2, 1)";
  // How long the rest of a movement should take: as fast as the finger was
  // going, within limits, so a flick finishes briskly and a slow drag gently.
  const settleMs = (dist, v) => Math.round(Math.min(280, Math.max(130, dist / Math.max(0.9, Math.abs(v)))));
  const quiet = () => !document.querySelector(".qFloat") && modal.hidden && $("#signinView").hidden;
  const canBackDrag = () => sx >= 24 // the very edge belongs to the system's own gesture
    && quiet()
    && !queueDrawerOpen() && !$("#navDrawer").classList.contains("open")
    && !horizontalWidget(target) && !ROOT_KINDS.includes(routeKind(curRoute))
    && !(SHARE && curRoute === shareData.home) && !!topLayer();
  const beginDrag = () => {
    const el = topLayer(), prev = trail.length >= 2 ? trail[trail.length - 2] : null;
    const real = el.id === "npView" || (prev != null && ROOT_KINDS.includes(routeKind(prev)));
    // An album opened from an artist page (or the reverse): the page being
    // returned to is hidden but still built, so it can be shown underneath.
    let under = null, shown = null;
    if (!real && prev != null) {
      const [k, a] = prev.split("/");
      if (k === "album" && el.id === "artistView" && avBuilt != null && String(avBuilt) === a) shown = $("#albumView");
      else if (k === "artist" && el.id === "albumView" && artistShown != null && artistShown === decodeURIComponent(a || "")) shown = $("#artistView");
      if (shown) { shown.hidden = false; shown.classList.add("swipeBelow"); shown.style.transition = "none"; }
    }
    if (!real && !shown) { under = document.createElement("div"); under.className = "swipeUnder"; el.before(under); }
    // What is underneath starts a little dimmed (and, where it is a page of
    // its own, a little to the left) and comes up to meet the finger.
    const dim = document.createElement("div");
    dim.className = "swipeDim";
    dim.style.zIndex = String((parseInt(getComputedStyle(el).zIndex, 10) || 50) - 1); // just beneath the screen being moved
    el.before(dim);
    // Now Playing's transport floats over it as a separate bar: it travels along.
    const also = el.id === "npView" ? [$("footer")] : [];
    for (const x of [el, ...also]) x.style.transition = "none";
    el.classList.add("swiping");
    drag = {
      el, also, under, shown, dim, real: real || !!shown,
      // p: how far across, 0 to 1. ms: animate there over this long (0 = follow the finger).
      to(p, ms) {
        const how = ms ? `transform ${ms}ms ${EASE}` : "none";
        for (const x of [el, ...also]) { x.style.transition = how; x.style.transform = p ? `translate3d(${p * 100}%, 0, 0)` : ""; }
        dim.style.transition = ms ? `opacity ${ms}ms ${EASE}` : "none";
        dim.style.opacity = String(0.5 * (1 - p));
        if (shown) { shown.style.transition = how; shown.style.transform = `translate3d(${-18 * (1 - p)}%, 0, 0)`; }
      },
    };
    drag.to(0, 0);
  };
  const endDrag = () => {
    if (!drag) return;
    const { el, also, under, shown, dim } = drag;
    const went = drag.went;
    drag = null;
    // (if the swipe was abandoned, the page underneath goes back into hiding;
    // if it completed, the route has just made it the visible one)
    if (shown) { shown.classList.remove("swipeBelow"); shown.style.transition = "none"; shown.style.transform = ""; if (!went) shown.hidden = true; }
    el.classList.remove("swiping");
    for (const x of [el, ...also]) { x.style.transition = "none"; x.style.transform = ""; }
    void el.offsetWidth;
    for (const x of [el, ...also, ...(shown ? [shown] : [])]) x.style.transition = "";
    dim.remove();
    if (under) under.remove();
  };

  // A drawer follows the finger too: the menu out from the left edge of a
  // top-level screen and back again, the queue back out to the right.
  const drawerOf = which => which === "queue" ? { el: $("#queueDrawer"), scrim: $("#queueScrim"), sign: 1 } : { el: $("#navDrawer"), scrim: $("#navScrim"), sign: -1 };
  const beginSide = (which, opening) => {
    const d = drawerOf(which);
    if (opening) { buildNavDrawer(); clearTimeout(d.el._shut); d.el.classList.remove("shut"); d.scrim.hidden = false; }
    const w = d.el.getBoundingClientRect().width || 300;
    d.el.style.transition = "none";
    d.scrim.style.transition = "none";
    side = {
      ...d, which, opening, w,
      // open: 0 (away) to 1 (fully out)
      to(open) {
        this.open = open;
        d.el.style.transform = `translate3d(${d.sign * (1 - open) * 100}%, 0, 0)`;
        d.scrim.style.opacity = String(open);
      },
    };
    side.to(opening ? 0 : 1);
  };
  const endSide = finishOpen => {
    if (!side) return;
    const d = side;
    side = null;
    // Hand over to the drawer's own transition from wherever it has got to.
    d.el.style.transition = "";
    d.scrim.style.transition = "";
    void d.el.offsetWidth;
    d.el.style.transform = "";
    d.scrim.style.opacity = "";
    if (d.which === "queue") { if (finishOpen) openQueueDrawer(); else closeQueueDrawer(); }
    else if (finishOpen) openNavDrawer(); else closeNavDrawer();
  };

  // Now Playing is pulled down by its cover.
  let pull = null;
  const beginPull = () => {
    const els = [$("#npView"), $("footer")];
    for (const x of els) x.style.transition = "none";
    pull = { els, to(y, ms) { for (const x of els) { x.style.transition = ms ? `transform ${ms}ms ${EASE}, opacity ${ms}ms ease` : "none"; x.style.transform = y ? `translate3d(0, ${y}px, 0)` : ""; } els[0].style.opacity = String(1 - Math.min(0.5, y / innerHeight)); } };
  };
  const endPull = () => {
    if (!pull) return;
    const { els } = pull;
    pull = null;
    for (const x of els) { x.style.transition = "none"; x.style.transform = ""; x.style.opacity = ""; }
    void els[0].offsetWidth;
    for (const x of els) x.style.transition = "";
  };
  const cancelAll = () => { endDrag(); if (side) endSide(!side.opening); endPull(); };

  addEventListener("touchmove", e => {
    if (!tracking || decided === "no" || e.touches.length !== 1) return;
    const t = e.touches[0], dx = t.clientX - sx, dy = t.clientY - sy;
    const now = performance.now();
    if (now - lt > 0) { vx = 0.6 * vx + 0.4 * (t.clientX - lx) / (now - lt); vy = 0.6 * vy + 0.4 * (t.clientY - ly) / (now - lt); }
    lx = t.clientX; ly = t.clientY; lt = now;
    if (!decided) {
      if (Math.abs(dx) < 10 && Math.abs(dy) < 10) return;
      const sideways = Math.abs(dx) > Math.abs(dy) * 1.4, navOpen = $("#navDrawer").classList.contains("open");
      decided = "no";
      if (sideways && quiet() && !horizontalWidget(target)) {
        if (queueDrawerOpen()) { if (dx > 0) { decided = "side"; beginSide("queue", false); } }
        else if (navOpen) { if (dx < 0) { decided = "side"; beginSide("nav", false); } }
        else if (dx > 0 && canBackDrag()) { decided = "back"; beginDrag(); }
        else if (dx > 0 && sx >= 24 && isPhone() && ROOT_KINDS.includes(routeKind(curRoute)) && !(SHARE && curRoute === shareData.home)) { decided = "side"; beginSide("nav", true); }
      } else if (dy > 0 && Math.abs(dy) > Math.abs(dx) * 1.8 && quiet() && !$("#npView").hidden && target.closest && target.closest("#staticView, #npvTop")) {
        decided = "pull"; beginPull();
      }
    }
    if (decided === "no") return;
    if (e.cancelable) e.preventDefault(); // ours now: no scrolling underneath
    if (decided === "back" && drag) drag.to(Math.min(1, Math.max(0, dx) / innerWidth), 0);
    else if (decided === "side" && side) {
      const moved = side.sign * dx / side.w; // towards its own edge is positive
      side.to(Math.min(1, Math.max(0, side.opening ? -moved : 1 - moved)));
    } else if (decided === "pull" && pull) pull.to(Math.max(0, dy), 0);
  }, { passive: false });
  addEventListener("touchcancel", () => { tracking = false; decided = ""; cancelAll(); });
  const horizontalWidget = el => !!(el.closest && el.closest('input, select, textarea, #npBar, #vol, .qGrip, .rzH, [role="slider"], #trkScroll, .varTableWrap, .mbody table, .setTabs'));
  addEventListener("touchstart", e => {
    tracking = e.touches.length === 1;
    if (!tracking) return;
    const t = e.touches[0];
    sx = lx = t.clientX; sy = ly = t.clientY; st = Date.now(); lt = performance.now(); vx = vy = 0; target = e.target;
    decided = "";
    cancelAll();
  }, { passive: true });
  addEventListener("touchend", e => {
    if (!tracking) return;
    tracking = false;
    const t = e.changedTouches[0], dx = t.clientX - sx, dy = t.clientY - sy, dt = Date.now() - st;
    const ax = Math.abs(dx), ay = Math.abs(dy);
    if (performance.now() - lt > 90) vx = vy = 0; // the finger had stopped before lifting
    if (decided === "back" && drag) {
      decided = "";
      const d = drag, p = Math.min(1, Math.max(0, dx) / innerWidth);
      const done = vx > 0.45 ? dx > 30 : vx < -0.3 ? false : p > 0.33;
      const ms = settleMs((done ? 1 - p : p) * innerWidth, vx);
      d.to(done ? 1 : 0, ms);
      setTimeout(() => {
        if (drag !== d) return; // (another touch took over)
        if (!done) { endDrag(); return; }
        d.went = true;
        let finished = false;
        const finish = () => { if (finished) return; finished = true; removeEventListener("popstate", onPop); if (drag === d) endDrag(); if (!d.real) playEnter("enterLeft"); };
        const onPop = () => setTimeout(finish, 0); // after the route has been applied
        addEventListener("popstate", onPop);
        setTimeout(finish, 500);
        navQuiet = true; // (the swipe was the animation)
        history.back();
      }, ms);
      return;
    }
    if (decided === "side" && side) {
      decided = "";
      const towardsOpen = -side.sign * vx; // speed in the opening direction
      endSide(towardsOpen > 0.35 ? true : towardsOpen < -0.35 ? false : side.open > 0.5);
      return;
    }
    if (decided === "pull" && pull) {
      decided = "";
      const d = pull, y = Math.max(0, dy), done = vy > 0.5 ? y > 30 : vy < -0.3 ? false : y > innerHeight * 0.22;
      const ms = settleMs(done ? innerHeight - y : y, vy);
      d.to(done ? innerHeight : 0, ms);
      setTimeout(() => {
        if (pull !== d) return;
        if (done) { navQuiet = true; closeNowPlaying(); setTimeout(endPull, 0); } else endPull();
      }, ms);
      return;
    }
    decided = "";
    // a tap on the top edge, or a downward swipe, shows the top bar
    if ((ax < 8 && ay < 8 && sy < 70 && hdrOffset > 0) || (dy > 40 && ay > ax)) {
      if (hdrOffset !== 0) { hdrOffset = 0; applyHeader(); }
    }
    if (!quiet()) return;
    if (dt > 600) return;
    if (ax < 70 || ax < ay * 2.2 || horizontalWidget(target)) return;
    if (dx > 0 || queueDrawerOpen() || $("#navDrawer").classList.contains("open")) return; // (those follow the finger, above)
    if (SHARE && curRoute === shareData.home) return;
    // forward: the screen comes in from the right, if there is one to go to
    history.forward();
  }, { passive: true });
}

// The app has no browser chrome, so give it the usual back/forward controls:
// Cmd/Ctrl+[ and ], Alt+arrows, and the side buttons on a mouse. (Trackpad and
// edge swipes are switched on natively.)
if (IS_APP) {
  addEventListener("keydown", e => {
    const mod = e.metaKey || e.ctrlKey;
    if ((mod && e.key === "[") || (e.altKey && e.key === "ArrowLeft")) { e.preventDefault(); history.back(); }
    else if ((mod && e.key === "]") || (e.altKey && e.key === "ArrowRight")) { e.preventDefault(); history.forward(); }
  });
  addEventListener("mouseup", e => {
    if (e.button === 3) { e.preventDefault(); history.back(); }
    else if (e.button === 4) { e.preventDefault(); history.forward(); }
  });
}

// ---------- Escape closes the topmost layer, and only that ----------
// One handler ahead of all others decides what is on top: pop-ups and menus,
// then a dialog, then a drawer, then a side panel, then the current view, then
// the open shelf.
addEventListener("keydown", e => {
  if (e.key !== "Escape") return;
  const open = sel => [...document.querySelectorAll(sel)].some(x => !x.hidden);
  let did = true;
  if (!$("#signinView").hidden) did = false;
  else if (open("#volPop, #chainPop, #ctxMenu, #trkColsMenu, #appMenuDrop, .menu, .dd:not(.sub)")) {
    closeMenus(); closeCtx(); $("#chainPop").hidden = true;
  }
  else if (!modal.hidden) closeModal();
  else if (queueDrawerOpen()) closeQueueDrawer();
  else if ($("#navDrawer").classList.contains("open")) closeNavDrawer();
  else if (!$("#npView").hidden && !$("#visParams").hidden) $("#visParams").hidden = true;
  else if (!$("#npView").hidden) closeNowPlaying();
  else if (!$("#albumView").hidden) closeAlbumView();
  else if (!$("#artistView").hidden) closeArtistView();
  else if (!$("#variantsView").hidden) closeVariants();
  else if ($("#expander.open")) closeExpander(true);
  else did = false;
  if (did) { e.preventDefault(); e.stopImmediatePropagation(); }
}, true);

// Android's back button (the app calls this): close whatever is on top, the
// same way Escape does for the layers that are not pages; then go back a page;
// and at the top level say so, so the app steps aside instead of quitting.
window.polycarbonateBack = () => {
  const open = sel => [...document.querySelectorAll(sel)].some(x => !x.hidden);
  if (!$("#signinView").hidden) return false;
  if (open("#volPop, #chainPop, #ctxMenu, #trkColsMenu, #appMenuDrop, .menu, .dd:not(.sub)")) { closeMenus(); closeCtx(); $("#chainPop").hidden = true; return true; }
  if (!modal.hidden) { closeModal(); return true; }
  if (queueDrawerOpen()) { closeQueueDrawer(); return true; }
  if ($("#navDrawer").classList.contains("open")) { closeNavDrawer(); return true; }
  if (!$("#npView").hidden && !$("#visParams").hidden) { $("#visParams").hidden = true; return true; }
  if (["albums", "artists", "tracks", "playlists"].includes(routeKind(curRoute))) {
    if ($("#expander.open")) { closeExpander(true); return true; }
    return false; // a top-level tab: nothing further back
  }
  history.back();
  return true;
};

// ---------- accessibility ----------
// Names: every icon-only button already has a tooltip; mirror it as the
// accessible name (kept up to date as the UI re-renders).
function labelControls(root) {
  for (const b of (root.querySelectorAll ? root.querySelectorAll("button[title]:not([aria-label]), a[title]:not([aria-label])") : [])) {
    if (!b.textContent.trim()) b.setAttribute("aria-label", b.title);
  }
}
labelControls(document);
new MutationObserver(ms => { for (const m of ms) for (const n of m.addedNodes) if (n.nodeType === 1) { labelControls(n); makeRowsOperable(n); } })
  .observe(document.body, { childList: true, subtree: true });

// Track rows and queue entries are operated with the mouse by (double-)click;
// make them reachable and playable from the keyboard as well. Enter plays,
// the context-menu key (or Shift+F10) opens the same menu as a right-click.
function makeRowsOperable(root) {
  if (!root.querySelectorAll) return;
  const rows = [...root.querySelectorAll(".trk, #trkBody tr[data-ti], .qRow")];
  if (root.matches && root.matches(".trk, #trkBody tr[data-ti], .qRow")) rows.push(root);
  for (const r of rows) {
    if (r.tabIndex === 0) continue;
    r.tabIndex = 0;
    if (r.classList.contains("trk")) r.setAttribute("role", "button");
  }
}
makeRowsOperable(document);
document.addEventListener("keydown", e => {
  if (e.key !== "Enter") return; // Space stays play/pause everywhere
  const r = e.target;
  if (!r.matches || !r.matches(".trk, #trkBody tr[data-ti], .qRow")) return;
  e.preventDefault();
  if (r.matches(".qRow")) r.click();
  else r.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
});

// Tabs, toast, dialogs, the player and its sliders carry proper roles/states.
$("#tabs").setAttribute("role", "tablist");
document.querySelectorAll("#tabs button").forEach(b => b.setAttribute("role", "tab"));
const _renderChips = renderChips;
renderChips = function () { _renderChips(); document.querySelectorAll("#tabs button").forEach(b => b.setAttribute("aria-selected", String(b.dataset.tab === view))); };
$("#toast").setAttribute("role", "status");
$("#toast").setAttribute("aria-live", "polite");
$("#modalBox").setAttribute("role", "dialog");
$("#modalBox").setAttribute("aria-modal", "true");
$("#player").setAttribute("aria-label", "Player");
$("#siPass").setAttribute("aria-label", "Password");
$("#siUrl").setAttribute("aria-label", "Server address");
vol.setAttribute("aria-label", "Volume");
vol.addEventListener("input", () => vol.setAttribute("aria-valuetext", `${Math.round(vol.value * 100)}%`));
vol.setAttribute("aria-valuetext", `${Math.round(vol.value * 100)}%`);

// The seek bar is a slider: focusable, announces position, arrows move 5s.
{
  const bar = $("#npBar");
  bar.tabIndex = 0;
  bar.setAttribute("role", "slider");
  bar.setAttribute("aria-label", "Seek");
  bar.setAttribute("aria-valuemin", "0");
  const sync = () => {
    const d = curTrackDur() || 0, t = Math.min(d, seekBase + (audio.currentTime || 0));
    bar.setAttribute("aria-valuemax", String(Math.round(d)));
    bar.setAttribute("aria-valuenow", String(Math.round(t)));
    bar.setAttribute("aria-valuetext", `${fmtSec(t)} of ${fmtSec(d)}`);
  };
  eachAudio("timeupdate", onActive(sync));
  bar.addEventListener("keydown", e => {
    const step = e.key === "ArrowRight" || e.key === "ArrowUp" ? 5 : e.key === "ArrowLeft" || e.key === "ArrowDown" ? -5 : 0;
    if (!step || !audio.src) return;
    e.preventDefault();
    seekTo(Math.max(0, Math.min(curTrackDur() - 1, seekBase + (audio.currentTime || 0) + step)));
  });
}

// Dialogs and drawers take focus when they open and give it back when they close.
{
  let before = null;
  const _open = openModal, _close = closeModal;
  openModal = function (html) {
    before = document.activeElement;
    _open(html);
    const h = modalBox.querySelector("h3");
    if (h) { h.id = "modalTitle"; modalBox.setAttribute("aria-labelledby", "modalTitle"); }
    (modalBox.querySelector("input, select, textarea, button:not(#mClose)") || modalBox.querySelector("button"))?.focus();
  };
  closeModal = function () {
    const was = !modal.hidden;
    _close();
    if (was && before && before.isConnected) before.focus();
  };
  // Keep Tab inside an open dialog.
  modal.addEventListener("keydown", e => {
    if (e.key !== "Tab") return;
    const f = [...modalBox.querySelectorAll("button, a[href], input, select, textarea, [tabindex='0']")].filter(x => !x.disabled && x.offsetParent);
    if (!f.length) return;
    const first = f[0], last = f[f.length - 1];
    if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
    else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
  });
  const _show = showDrawer, _hide = hideDrawer;
  let drawerBefore = null;
  showDrawer = function (el) { drawerBefore = document.activeElement; _show(el); el.querySelector("button")?.focus(); };
  hideDrawer = function (el) { const was = el.classList.contains("open"); _hide(el); if (was && drawerBefore && drawerBefore.isConnected) drawerBefore.focus(); };
}

// The chain popover also opens on keyboard focus.
$("#chainChip").setAttribute("aria-label", "Signal path");
$("#chainChip").addEventListener("focus", () => { if (!$("#chainChip").hidden) $("#chainPop").hidden = false; });
$("#chainChip").addEventListener("blur", () => { $("#chainPop").hidden = true; });

// ---------- share links ----------
// "Copy link" hands out a link that works without signing in, for a week, when
// this account is allowed to share (library and admin); otherwise it is the
// plain address, which asks the recipient to sign in.
async function copyLink(plain) {
  const m = /#(album|song|artist)\/([^/]+)(?:\/(.+))?$/.exec(plain);
  if (!m || !can("library")) return copyText(plain, "Link copied.");
  const body = m[1] === "song" ? { kind: "track", id: Number(m[3]) }
    : m[1] === "album" ? { kind: "album", id: Number(m[2]) }
    : { kind: "artist", artist: decodeURIComponent(m[2]) };
  const base = plain.split("#")[0];
  const mint = fetch("/api/shares", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) })
    .then(r => { if (!r.ok) throw new Error("share"); return r.json(); })
    .then(d => `${base}#share/${d.token}`);
  const done = "Link copied. It works without signing in for 7 days.";
  try {
    // Handing the clipboard a promise keeps this within the original click.
    if (!navigator.clipboard || !window.ClipboardItem || !window.isSecureContext) throw 0;
    await navigator.clipboard.write([new ClipboardItem({ "text/plain": mint.then(u => new Blob([u], { type: "text/plain" })) })]);
    showToast(done);
  } catch {
    try {
      const url = await mint;
      showToast("Link ready.", true, { label: "Copy", fn: () => copyText(url, done) });
    } catch { showToast("Could not create the link."); }
  }
}

// Landing for a share link. The link's releases become the whole "library" of
// this visit and the normal views render them: a track opens in Now Playing on
// the cover-and-title display, an album on its album page, an artist on the
// artist page.
async function openShare() {
  document.body.classList.add("shareMode");
  if (PARTY_GUEST) return; // party.js takes it from here
  let d = null;
  try { const r = await fetch(`/api/share/${SHARE}`); if (r.ok) d = await r.json(); } catch {}
  if (!d || !d.releases || !d.releases.length) { $("#shareGone").hidden = false; return; }
  shareData.kind = d.kind;
  for (const r of d.releases) shareData.releases.set(r.id, r);
  releases = d.releases;
  if (d.kind === "track") {
    const rel = d.releases[0];
    document.body.classList.add("shareTrack");
    shareData.home = "now";
    Q = [srcEntry(rel, rel.tracks[0])];
    qIndex = 0;
    visName = "static";
    refreshPlayingUI();
    const big = $("#sharePlay");
    big.hidden = false;
    big.onclick = transportPlay;
    eachAudio("play", () => { big.hidden = true; });
  } else if (d.kind === "album") {
    shareData.home = `album/${d.releases[0].id}`;
  } else {
    shareData.home = `artist/${encodeURIComponent(d.artist)}`;
  }
  await applyRoute(hashRoute() || "");
  paintTransport();
}
for (const id of ["#shareSignin", "#shareSignin2", "#shareGoneSignin"]) $(id).onclick = () => { location.href = location.pathname + location.search; };

if (SHARE) openShare();
else if (NEEDS_SIGNIN) openSignin();
else { verifySession(); initNativeOut(); }
if (!NEEDS_SIGNIN && !SHARE) gridSkeleton();
loadReleases().then(() => { restoreQueue(); applyRoute(hashRoute()); });
pollScan();

// PWA: register the service worker (installable + offline shell).
if ("serviceWorker" in navigator && !IS_APP) {
  addEventListener("load", () => navigator.serviceWorker.register("/sw.js").catch(() => {}));
}

// Picking a version on the album page swaps to it in place (Back returns to
// where the album was opened from, not through each version looked at).
$("#avVersions").addEventListener("click", e => {
  const b = e.target.closest(".avV");
  if (b && !b.classList.contains("on")) go(`album/${b.dataset.id}`, { replace: true });
});

// In the apps a link that would open a new window goes to the system's browser
// instead: a web view has no window of its own to open it in, and the app's
// view must not be replaced by another site.
if (IS_APP && window.__TAURI__) {
  const openOutside = url => { if (/^https?:/i.test(String(url))) window.__TAURI__.core.invoke("open_external", { url: String(url) }).catch(() => {}); };
  document.addEventListener("click", e => {
    const a = e.target.closest && e.target.closest("a[href]");
    if (!a || !/^https?:/i.test(a.getAttribute("href") || "")) return; // (the app's own routes are #fragments)
    e.preventDefault();
    openOutside(a.href);
  });
  window.open = url => { openOutside(url); return null; };
}
