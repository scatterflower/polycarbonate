"use strict";
// Per-account data: settings that follow the account, the personal library
// ("My library"), and playlists. Loaded after app.js; shares its globals.

let myPlaylists = [];   // [{id, name, count, totalMs, art:[releaseId]}]
let meLoaded = false;   // the account's data has arrived
let mySettings = {};    // server-side key/value settings for this account
let plShown = null;     // the playlist open in the playlist view: {id, name, items}

const meJSON = async (path, method, body) => {
  const r = await fetch(path, method ? { method, headers: { "Content-Type": "application/json" }, body: JSON.stringify(body || {}) } : undefined);
  if (!r.ok) { let m = "That didn't work."; try { m = (await r.json()).error || m; } catch {} throw new Error(m); }
  return r.json();
};
const meFail = e => showToast(e && e.message ? e.message : "That didn't work.");

function applyLibrary(lib) {
  for (const k of ["albums", "tracks", "artists", "trackAlbums", "owned"]) { myLib[k].clear(); for (const v of lib[k] || []) myLib[k].add(v); }
}

// Everything the account owns, fetched once signed in.
async function loadMe() {
  if (SHARE || NEEDS_SIGNIN) return;
  try {
    const [st, lib, pls, lf] = await Promise.all([meJSON("/api/me/settings"), meJSON("/api/me/library"), meJSON("/api/me/playlists"), meJSON("/api/me/lastfm").catch(() => null)]);
    mySettings = st; applyLibrary(lib); myPlaylists = pls; lfState = lf;
    libScope = st.libraryScope === "mine" ? "mine" : "all";
    meJSON("/api/me").then(me => { canChangePw = !!me.canChangePassword; applyRoleUI(); }).catch(() => {});
  } catch { return; }
  finally { meLoaded = true; }
  paintScope();
  if (libScope === "mine") refreshLists();
  if (view === "playlists") renderPlaylists();
}

// A setting that follows the account between devices.
function setMySetting(key, value) {
  mySettings[key] = value;
  meJSON("/api/me/settings", "PUT", { [key]: value }).catch(() => {});
}

// ---------- full library / my library ----------
function refreshLists() {
  if (view === "tracks") { if (tracksData) renderTracksView(); }
  else if (view !== "playlists") renderGrid();
}
function paintScope() {
  const b = $("#scopeBtn");
  b.hidden = !!SHARE || view === "playlists";
  b.innerHTML = `${icon(libScope === "mine" ? "bookmark" : "library")}<span>${libScope === "mine" ? "My library" : "Full library"}</span>`;
  b.classList.toggle("on", libScope === "mine");
}
function setScope(v) {
  libScope = v === "mine" ? "mine" : "all";
  setMySetting("libraryScope", libScope);
  toastLeftBehind();
  paintScope();
  closeExpander();
  refreshLists();
  if ($("#navDrawer").classList.contains("open")) buildNavDrawer();
  if (libScope === "mine" && !myLib.albums.size && !myLib.tracks.size && !myLib.artists.size)
    showToast("Your library is empty. Add albums, artists or tracks from their menus.");
}
$("#scopeBtn").onclick = () => setScope(libScope === "mine" ? "all" : "mine");
$("#navBody").addEventListener("click", e => {
  const b = e.target.closest(".navItem[data-scope]");
  if (b) { setScope(b.dataset.scope); closeNavDrawer(); }
});

const isMine = t => t.kind === "album" ? myLib.albums.has(t.id) : t.kind === "track" ? myLib.tracks.has(t.id) : myLib.artists.has(t.name);
async function toggleMine(t) {
  const on = !isMine(t);
  try { applyLibrary(await meJSON("/api/me/library", "POST", { kind: t.kind, id: t.id, name: t.name, on })); }
  catch (e) { meFail(e); return; }
  showToast(on ? "Added to your library." : "Removed from your library.");
  if (libScope === "mine") refreshLists();
  paintSaveButtons();
}

// The save toggle on the album and artist pages.
function saveBtnHTML(on) { return `${icon(on ? "circle-check" : "circle-plus")}`; }
function paintSaveButtons() {
  if (avRel && !$("#albumView").hidden) paintVersions(avRel.id); // "in your library" marks follow
  const a = $("#avSave");
  if (avRel && !SHARE) {
    const on = myLib.albums.has(avRel.id);
    a.hidden = false; a.innerHTML = saveBtnHTML(on); a.classList.toggle("on", on);
    a.title = on ? "In your library (remove)" : "Add to my library";
  } else a.hidden = true;
  const b = $("#arvSave");
  if (b) {
    const on = myLib.artists.has(artistShown);
    b.innerHTML = saveBtnHTML(on); b.classList.toggle("on", on);
    b.title = on ? "In your library (remove)" : "Add this artist to my library";
  }
}
$("#avSave").onclick = () => { if (avRel) toggleMine({ kind: "album", id: avRel.id }); };
{
  const _menu = buildAlbumMenu;
  buildAlbumMenu = function (rel, btn, menu) { _menu(rel, btn, menu); if (btn.id === "avMenuBtn") paintSaveButtons(); };
  const _artist = showArtist;
  showArtist = async function (name) {
    const r = await _artist(name);
    if (!SHARE && !$("#arvSave")) {
      const b = document.createElement("button");
      b.id = "arvSave"; b.className = "act";
      b.onclick = () => toggleMine({ kind: "artist", name: artistShown });
      $("#arvMeta").after(b);
    }
    paintSaveButtons();
    return r;
  };
}

// Remove an album you own from the server (an admin can remove any). Asked
// for twice over, because it takes the files away for everyone.
function removeAlbum(rel) {
  const n = rel.tracks ? rel.tracks.length : rel.trackCount;
  openModal(`<div class="mhead"><h3>Remove from the server</h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody"><p>Remove "${esc(rel.album)}" and its ${n} track${n === 1 ? "" : "s"} from the server, for everyone?</p>
    <p class="mhNote">It can be brought back from the server's trash for 14 days. If someone else has it in their library, it passes to them instead and nothing is deleted.</p>
    <div class="mrow"><button class="act" id="rmCancel">Cancel</button><button class="primary danger" id="rmGo">Remove</button></div></div>`);
  $("#mClose").onclick = $("#rmCancel").onclick = closeModal;
  $("#rmGo").onclick = async () => {
    $("#rmGo").disabled = true;
    let r;
    try { r = await meJSON(`/api/releases/${rel.id}`, "DELETE"); } catch (e) { closeModal(); meFail(e); return; }
    closeModal();
    if (routeKind(curRoute) === "album" || routeKind(curRoute) === "song") go(tabRoute(), { replace: true });
    showToast(r.removed ? `Removed "${rel.album}".` : `"${rel.album}" is in ${r.passedTo}'s library too, so it is theirs now and stays on the server.`);
    await loadReleases();
    loadMe();
  };
}

// Extra entries for the right-click / long-press menu.
function userCtxItems(entries, nav) {
  if (SHARE) return [];
  const out = [];
  const ids = (entries || []).filter(e => e.kind === "lib" && e.tid != null).map(e => e.tid);
  if (ids.length) out.push(["Add to playlist…", () => pickPlaylist({ tracks: ids }, ids.length === 1 ? entries[0].title : `${ids.length} tracks`)]);
  if (ids.length === 1 && lfState && lfState.radio) out.push(["Start radio", () => startRadio(ids[0], entries[0].title)]);
  const t = (nav && nav.save) || (ids.length === 1 ? { kind: "track", id: ids[0] } : null);
  if (t) out.push([isMine(t) ? "Remove from my library" : "Add to my library", () => toggleMine(t)]);
  for (const it of nameCtxItems(t, ids.length === 1 ? entries[0] : null)) out.push(it);
  return out;
}

// "Show ... as…" for the thing a menu is about and for what it belongs to (a
// track's album and artist, an album's artist), each only if it has two forms.
function nameCtxItems(t, entry) {
  if (SHARE || !t) return [];
  const rel = t.kind === "album" ? releases.find(x => x.id === t.id) : entry && entry.releaseId != null ? releases.find(x => x.id === entry.releaseId) : null;
  const out = [];
  if (t.kind === "track") {
    // A track's own title if it has two forms; its album and artist where there is something to switch.
    const own = nameForms(t, entry);
    if (own) out.push(["Show title as…", () => pickNameForm(t, own)]);
    if (rel && (own || nameForms({ kind: "album", id: rel.id }))) out.push(["Show album's names as…", () => pickNameForm({ kind: "album", id: rel.id })]);
    if (rel && nameForms({ kind: "artist", name: rel.albumArtist })) out.push(["Show artist's names as…", () => pickNameForm({ kind: "artist", name: rel.albumArtist })]);
    return out;
  }
  // An album's or an artist's own menu always has it: the choice covers every
  // title under it, whether or not its own name has two forms.
  if (t.kind === "album") out.push(["Show album's names as…", () => pickNameForm(t)]);
  const artist = t.kind === "artist" ? t.name : rel && rel.albumArtist;
  if (artist) out.push(["Show artist's names as…", () => pickNameForm({ kind: "artist", name: artist })]);
  return out;
}

// ---------- which form of a name, for this one thing ----------
// The two forms of an album's, artist's or track's name, if it has two (as far as this screen knows).
function nameForms(t, entry) {
  const pair = (shown, o, tr) => o && tr && o !== tr ? { shown, original: o, translated: tr } : null;
  if (t.kind === "album") {
    const r = releases.find(x => x.id === t.id);
    return r ? pair(r.album, r.albumOriginal, r.albumTranslated) : null;
  }
  if (t.kind === "artist") {
    const is = (...n) => n.includes(t.name);
    for (const r of releases) if (is(r.albumArtist, r.albumArtistOriginal, r.albumArtistTranslated) && r.albumArtistOriginal) return pair(r.albumArtist, r.albumArtistOriginal, r.albumArtistTranslated);
    for (const r of tracksData || []) if (is(r.artist, r.artistOriginal, r.artistTranslated) && r.artistOriginal) return pair(r.artist, r.artistOriginal, r.artistTranslated);
    return null;
  }
  const r = (tracksData || []).find(x => x.id === t.id);
  if (r) return pair(r.title, r.titleOriginal, r.titleTranslated);
  return entry ? pair(entry.title, entry.titleOriginal, entry.titleTranslated) : null;
}

// Choose the form for one track's title, for an album (its title and its
// tracks'), or for an artist (the name, and every title on their albums),
// over the account's general choice. The narrower choice wins.
async function pickNameForm(t, names) {
  names = names || nameForms(t) || { shown: t.kind === "album" ? (releases.find(x => x.id === t.id) || {}).album || "" : t.name || "", original: "", translated: "" };
  let mine = {};
  try { mine = await meJSON("/api/me/names"); } catch (e) { meFail(e); return; }
  const cur = (t.kind === "artist"
    ? Object.entries(mine.artists || {}).find(([n]) => n === names.original || n === names.translated || n === t.name)?.[1]
    : (t.kind === "album" ? mine.albums : mine.tracks)?.[t.id]) || "";
  const what = { track: names.shown, album: `${names.shown} and its tracks`, artist: `${names.shown} and everything by them` }[t.kind];
  const row = (form, label, sample) => `<button class="plPickRow" data-form="${form}"><span class="plPickArt">${form === cur ? icon("check") : ""}</span><span class="plPickName">${esc(label)}</span><span class="plPickN">${esc(sample || "")}</span></button>`;
  openModal(`<div class="mhead"><h3>${t.kind === "track" ? "Show title as" : "Show names as"}</h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody plPick"><div class="plPickWhat">${esc(what)}</div>
      ${row("original", "Original", names.original)}
      ${row("translated", "Translated", names.translated)}
      ${row("", "My usual choice", "")}
    </div>`);
  $("#mClose").onclick = closeModal;
  modalBox.querySelector(".plPick").onclick = async e => {
    const b = e.target.closest(".plPickRow");
    if (!b) return;
    closeModal();
    try { await meJSON("/api/me/names", "PUT", { kind: t.kind, id: t.id, name: t.name, form: b.dataset.form }); } catch (err) { meFail(err); return; }
    await loadReleases(); // (the server applies it; everything is fetched in the new form)
    try { applyLibrary(await meJSON("/api/me/library")); refreshLists(); } catch {}
    // An open page is built again from what the server now says.
    if (!$("#albumView").hidden && avRel) await showAlbum(avRel.id);
    if (!$("#artistView").hidden && artistShown) {
      // (the page goes by the artist's name as shown, which may just have changed)
      const forms = [names.shown, names.original, names.translated];
      const now = t.kind === "artist" && forms.includes(artistShown)
        ? (releases.find(r => forms.includes(r.albumArtist)) || {}).albumArtist || artistShown : artistShown;
      artistShown = null;
      if (now !== routeArtistName()) go(`artist/${encodeURIComponent(now)}`, { replace: true }); else await showArtist(now);
    }
    if (plShown && !$("#playlistView").hidden) showPlaylist(plShown.id);
  };
}

// ---------- playlists ----------
async function reloadPlaylists() {
  try { myPlaylists = await meJSON("/api/me/playlists"); } catch {}
  if (view === "playlists") renderPlaylists();
}
const plCount = n => `${n.toLocaleString()} track${n === 1 ? "" : "s"}`;
function mosaicHTML(art) {
  if (!art || !art.length) return `<div class="noart">${icon("list-music")}</div>`;
  const ids = art.length >= 4 ? art.slice(0, 4) : [art[0]];
  return ids.map(id => `<img src="${artURL(id, ids.length > 1 ? 120 : 240)}" alt="" loading="lazy">`).join("");
}

// Ask for a name (new playlist, rename). Resolves to the trimmed name, or null.
function askName(title, value, action) {
  return new Promise(res => {
    openModal(`<div class="mhead"><h3>${esc(title)}</h3><button id="mClose">${icon("x")}</button></div>
      <form class="mbody" id="nameForm"><input id="nameIn" type="text" maxlength="200" aria-label="Name" autocomplete="off">
      <div class="mrow"><button type="button" class="act" id="nameCancel">Cancel</button><button class="primary">${esc(action)}</button></div></form>`);
    const input = $("#nameIn");
    input.value = value || ""; input.focus(); input.select();
    let done = false;
    const finish = v => { if (done) return; done = true; closeModal(); res(v); };
    $("#mClose").onclick = $("#nameCancel").onclick = () => finish(null);
    $("#nameForm").onsubmit = e => { e.preventDefault(); const v = input.value.trim(); if (v) finish(v); };
  });
}

async function createPlaylist(source, suggested) {
  const name = await askName("New playlist", suggested || "", "Create");
  if (!name) return null;
  try {
    const p = await meJSON("/api/me/playlists", "POST", { name, tracks: source.tracks || [], albums: source.albums || [] });
    await reloadPlaylists();
    showToast(p.added ? `Created "${p.name}" with ${plCount(p.added)}.` : `Created "${p.name}".`, false, { label: "Open", fn: () => go(`playlist/${p.id}`) });
    return p;
  } catch (e) { meFail(e); return null; }
}

// Choose where to put something: an existing playlist, or a new one.
async function pickPlaylist(source, label) {
  await reloadPlaylists();
  openModal(`<div class="mhead"><h3>Add to playlist</h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody plPick">${label ? `<div class="plPickWhat">${esc(label)}</div>` : ""}
      <button class="plPickRow" data-new="1"><span class="plPickArt">${icon("plus")}</span><span class="plPickName">New playlist</span></button>
      ${myPlaylists.map(p => `<button class="plPickRow" data-id="${p.id}"><span class="plPickArt plMosaic">${mosaicHTML(p.art)}</span><span class="plPickName">${esc(p.name)}</span><span class="plPickN">${plCount(p.count)}</span></button>`).join("")}
    </div>`);
  $("#mClose").onclick = closeModal;
  modalBox.querySelector(".plPick").onclick = async e => {
    const b = e.target.closest(".plPickRow");
    if (!b) return;
    closeModal();
    if (b.dataset.new) { createPlaylist(source, ""); return; }
    const p = myPlaylists.find(x => String(x.id) === b.dataset.id);
    try {
      const r = await meJSON(`/api/me/playlists/${p.id}/items`, "POST", { tracks: source.tracks || [], albums: source.albums || [] });
      showToast(`Added ${plCount(r.added)} to "${p.name}".`, false, { label: "Open", fn: () => go(`playlist/${p.id}`) });
      reloadPlaylists();
      if (plShown && plShown.id === p.id) showPlaylist(p.id);
    } catch (err) { meFail(err); }
  };
}

// The queue becomes a playlist.
$("#queueSave").onclick = () => {
  const ids = Q.filter(e => e.kind === "lib" && e.tid != null).map(e => e.tid);
  if (!ids.length) { showToast("Nothing in the queue to save."); return; }
  const d = new Date();
  createPlaylist({ tracks: ids }, `Queue, ${d.toLocaleDateString(undefined, { month: "short", day: "numeric" })}`);
};

// The Playlists tab: one card per playlist.
function renderPlaylists() {
  paintScope();
  const el = $("#playlistsView");
  if (!meLoaded) { // still fetching: placeholders
    el.innerHTML = Array.from({ length: 6 }, () => `<div class="plCard skel"><div class="cover sk"></div><div class="sk skLine" style="width:70%"></div><div class="sk skLine" style="width:40%"></div></div>`).join("");
    return;
  }
  el.innerHTML = `<button class="plCard plNew" data-new="1"><div class="cover"><div class="noart">${icon("plus")}</div></div><div class="t1">New playlist</div><div class="t2">&nbsp;</div></button>`
    + `<button class="plCard plNew" data-import="1"><div class="cover"><div class="noart">${icon("file-up")}</div></div><div class="t1">Import playlist</div><div class="t2">&nbsp;</div></button>`
    + myPlaylists.map(p => `<button class="plCard" data-id="${p.id}"><div class="cover plMosaic">${mosaicHTML(p.art)}</div>
      <div class="t1">${esc(p.name)}</div><div class="t2">${plCount(p.count)}${p.totalMs ? ` · ${fmtDur(p.totalMs)}` : ""}</div></button>`).join("");
}
$("#playlistsView").onclick = e => {
  const c = e.target.closest(".plCard");
  if (!c) return;
  if (c.dataset.new) createPlaylist({}, ""); else if (c.dataset.import) importPlaylistDialog(); else go(`playlist/${c.dataset.id}`);
};

function hidePlaylist() {
  if ($("#playlistView").hidden) return;
  $("#playlistView").hidden = true;
  updateCrumbs();
}
// Open one playlist. Returns its name (for the window title).
async function showPlaylist(id) {
  // Open at once with what the list of playlists already knows.
  const known = myPlaylists.find(p => String(p.id) === String(id));
  const already = !$("#playlistView").hidden && plShown && String(plShown.id) === String(id);
  if (known && !already) {
    plShown = { id: known.id, name: known.name, items: [] };
    $("#plName").textContent = known.name;
    $("#plMeta").innerHTML = sepSpans([plCount(known.count), known.totalMs ? fmtDur(known.totalMs) : ""].filter(Boolean));
    $("#plArt").innerHTML = mosaicHTML(known.art);
    $("#plTracks").innerHTML = skelRows(known.count);
    for (const b of ["#plPlay", "#plShuffle", "#plQueue"]) $(b).disabled = true;
    $("#playlistView").hidden = false;
    $("#playlistView").scrollTop = 0;
    updateCrumbs();
  }
  const d = await meJSON(`/api/me/playlists/${id}`);
  plShown = d;
  $("#plTracks").classList.toggle("filled", !!$("#plTracks .skRow"));
  paintPlaylist();
  $("#playlistView").hidden = false;
  updateCrumbs();
  return d.name;
}
function paintPlaylist() {
  const d = plShown, items = d.items;
  $("#plName").textContent = d.name;
  const total = items.reduce((a, t) => a + (t.durationMs || 0), 0);
  $("#plMeta").innerHTML = sepSpans([plCount(items.length), total ? fmtDur(total) : ""].filter(Boolean));
  const art = [...new Set(items.filter(t => t.hasArt).map(t => t.releaseId))].slice(0, 4);
  $("#plArt").innerHTML = mosaicHTML(art);
  for (const b of ["#plPlay", "#plShuffle", "#plQueue"]) $(b).disabled = !items.length;
  $("#plTracks").innerHTML = items.length ? items.map((t, i) => `<div class="plRow" data-i="${i}" data-item="${t.itemId}" tabindex="0">
      <span class="plGrip" title="Drag to reorder">${icon("grip-vertical")}</span>
      <span class="plN">${i + 1}</span>
      <div class="plT"><div class="plTitle">${esc(t.title)}</div><div class="plSub">${esc(t.artist || t.albumArtist)}<span class="plAlbum">${esc(t.album)}</span></div></div>
      <span class="plDur">${fmtDur(t.durationMs)}</span>
      <button class="plRm" title="Remove from this playlist">${icon("x")}</button></div>`).join("")
    : `<div class="plEmpty">Nothing here yet. Use "Add to playlist…" on a track, an album or the queue.</div>`;
}
const plEntries = () => plShown.items.map(trkEntry);
$("#plPlay").onclick = () => { if (plShown.items.length) setQueue(plEntries(), 0); };
$("#plShuffle").onclick = () => {
  const e = plEntries();
  for (let i = e.length - 1; i > 0; i--) { const j = Math.floor(Math.random() * (i + 1)); [e[i], e[j]] = [e[j], e[i]]; }
  if (e.length) setQueue(e, 0);
};
$("#plQueue").onclick = () => { enqueue(plEntries()); showToast(`Added ${plCount(plShown.items.length)} to the queue.`); };
$("#plClose").onclick = () => go("playlists");
$("#plRename").onclick = async () => {
  const name = await askName("Rename playlist", plShown.name, "Rename");
  if (!name || name === plShown.name) return;
  try { await meJSON(`/api/me/playlists/${plShown.id}`, "PATCH", { name }); plShown.name = name; paintPlaylist(); updateCrumbs(); reloadPlaylists(); }
  catch (e) { meFail(e); }
};
// A playlist as a file: JSON that names each track the way a person would, so
// it can be brought into any server (or kept as a backup).
$("#plExport").onclick = async () => {
  const p = plShown;
  let text;
  try { text = JSON.stringify(await meJSON(`/api/me/playlists/${p.id}/export`), null, 2); } catch (e) { meFail(e); return; }
  const fileName = (p.name.replace(/[\\/:*?"<>|\u0000-\u001f]+/g, " ").replace(/\s+/g, " ").trim() || "playlist") + ".json";
  const file = () => new File([text], fileName, { type: "application/json" });
  // A page in a browser can hand over a download; inside the app only the
  // system's share sheet can take a file out (where there is one).
  const canShare = (() => { try { return !!navigator.canShare && navigator.canShare({ files: [file()] }); } catch { return false; } })();
  const canSave = !window.__TAURI__ || canShare;
  openModal(`<div class="mhead"><h3>Export playlist <span class="mhSub">${esc(p.name)}</span></h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody">
      <textarea id="exportBox" readonly spellcheck="false" aria-label="Playlist as JSON"></textarea>
      <div class="mfoot"><span id="mStatus" role="status"></span>${canSave ? `<button id="plSaveFile" class="act">Save file</button>` : ""}<button id="plCopy" class="primary">Copy</button></div>
    </div>`);
  $("#exportBox").value = text;
  $("#mClose").onclick = closeModal;
  $("#plCopy").onclick = async () => {
    const box = $("#exportBox");
    try {
      if (navigator.clipboard && window.isSecureContext) await navigator.clipboard.writeText(text);
      else { box.select(); document.execCommand("copy"); box.setSelectionRange(0, 0); }
      $("#mStatus").textContent = "Copied.";
    } catch { $("#mStatus").textContent = "Copy failed. Select the box and copy it by hand."; }
  };
  if (canSave) $("#plSaveFile").onclick = async () => {
    if (window.__TAURI__ || (TOUCH_FIRST && canShare)) {
      try { await navigator.share({ files: [file()] }); } catch {}
      return;
    }
    const a = document.createElement("a");
    a.href = URL.createObjectURL(file());
    a.download = fileName;
    document.body.append(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(a.href), 10000);
    $("#mStatus").textContent = "Saved.";
  };
};
// Bring a playlist in: paste the JSON or choose the file.
function importPlaylistDialog() {
  openModal(`<div class="mhead"><h3>Import playlist</h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody">
      <textarea id="exportBox" spellcheck="false" aria-label="Playlist as JSON" placeholder="Paste a playlist here"></textarea>
      <input id="plFile" type="file" accept=".json,application/json" hidden>
      <div class="mfoot"><span id="mStatus" role="status"></span><button id="plChoose" class="act">Choose file</button><button id="plImport" class="primary" disabled>Import</button></div>
    </div>`);
  const box = $("#exportBox"), go_ = $("#plImport");
  $("#mClose").onclick = closeModal;
  box.oninput = () => { go_.disabled = !box.value.trim(); $("#mStatus").textContent = ""; };
  $("#plChoose").onclick = () => $("#plFile").click();
  $("#plFile").onchange = async e => {
    const f = e.target.files[0];
    if (!f) return;
    if (f.size > 4 << 20) { $("#mStatus").textContent = "That file is too large."; return; }
    box.value = await f.text();
    box.oninput();
  };
  go_.onclick = async () => {
    let data;
    try { data = JSON.parse(box.value); } catch { $("#mStatus").textContent = "That is not a playlist file."; return; }
    go_.disabled = true;
    try {
      const r = await meJSON("/api/me/playlists/import", "POST", data);
      await reloadPlaylists();
      if (!r.missing.length) {
        closeModal();
        showToast(`Imported "${r.name}" with ${plCount(r.added)}.`, false, { label: "Open", fn: () => go(`playlist/${r.id}`) });
        return;
      }
      // Some of it is not in this library: say which.
      openModal(`<div class="mhead"><h3>Imported <span class="mhSub">${esc(r.name)}</span></h3><button id="mClose">${icon("x")}</button></div>
        <div class="mbody">
          <p>${plCount(r.added)} added. ${r.missing.length === 1 ? "One track is" : `${r.missing.length} tracks are`} not in this library:</p>
          <div class="plMissing">${r.missing.map(t => `<div class="plRow"><div class="plT"><div class="plTitle">${esc(t.title || "")}</div><div class="plSub">${esc(t.artist || "")}<span class="plAlbum">${esc(t.album || "")}</span></div></div></div>`).join("")}</div>
          <div class="mrow"><button class="primary" id="plOpenNew">Open</button></div>
        </div>`);
      $("#mClose").onclick = closeModal;
      $("#plOpenNew").onclick = () => { closeModal(); go(`playlist/${r.id}`); };
    } catch (e) {
      go_.disabled = false;
      const m = (e && e.message) || "Import failed.";
      $("#mStatus").textContent = m[0].toUpperCase() + m.slice(1);
    }
  };
}
$("#plDelete").onclick = () => {
  const p = plShown;
  openModal(`<div class="mhead"><h3>Delete playlist</h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody"><p>Delete "${esc(p.name)}"? The ${plCount(p.items.length)} in it stay in the library. This can't be undone.</p>
    <div class="mrow"><button class="act" id="delCancel">Cancel</button><button class="primary danger" id="delGo">Delete</button></div></div>`);
  $("#mClose").onclick = $("#delCancel").onclick = closeModal;
  $("#delGo").onclick = async () => {
    closeModal();
    try { await meJSON(`/api/me/playlists/${p.id}`, "DELETE"); await reloadPlaylists(); go("playlists", { replace: true }); showToast(`Deleted "${p.name}".`); }
    catch (e) { meFail(e); }
  };
};
async function savePlaylistOrder() {
  const order = plShown.items.map(t => t.itemId);
  try { await meJSON(`/api/me/playlists/${plShown.id}/items`, "PUT", { order }); reloadPlaylists(); }
  catch (e) { meFail(e); showPlaylist(plShown.id); }
}
$("#plTracks").addEventListener("click", e => {
  const row = e.target.closest(".plRow");
  if (!row || e.target.closest(".plGrip")) return;
  const i = Number(row.dataset.i);
  if (e.target.closest(".plRm")) { plShown.items.splice(i, 1); paintPlaylist(); savePlaylistOrder(); return; }
  setQueue(plEntries(), i);
});
$("#plTracks").addEventListener("keydown", e => { if (e.key === "Enter" && e.target.classList.contains("plRow")) e.target.click(); });
$("#plTracks").addEventListener("contextmenu", e => {
  const row = e.target.closest(".plRow");
  if (!row) return;
  e.preventDefault();
  const t = plShown.items[Number(row.dataset.i)];
  openContextMenu(e.clientX, e.clientY, [trkEntry(t)], { album: () => openAlbumView(t.releaseId), artist: () => gotoArtist(t.albumArtist) }, linkFor("song", t.releaseId, t.id));
});
// Reorder by dragging a row's grip.
$("#plTracks").addEventListener("pointerdown", e => {
  const grip = e.target.closest(".plGrip");
  if (!grip || (e.pointerType === "mouse" && e.button !== 0)) return;
  e.preventDefault();
  const list = $("#plTracks"), row = grip.closest(".plRow");
  row.classList.add("dragging");
  try { grip.setPointerCapture(e.pointerId); } catch {}
  const move = ev => {
    const before = [...list.children].find(r => r !== row && ev.clientY < r.getBoundingClientRect().top + r.offsetHeight / 2);
    if (before) { if (before !== row.nextSibling) list.insertBefore(row, before); } else if (list.lastChild !== row) list.appendChild(row);
  };
  const up = () => {
    grip.removeEventListener("pointermove", move); grip.removeEventListener("pointerup", up); grip.removeEventListener("pointercancel", up);
    row.classList.remove("dragging");
    const order = [...list.children].map(r => Number(r.dataset.item));
    if (order.every((id, i) => id === plShown.items[i].itemId)) return;
    const by = new Map(plShown.items.map(t => [t.itemId, t]));
    plShown.items = order.map(id => by.get(id));
    paintPlaylist();
    savePlaylistOrder();
  };
  grip.addEventListener("pointermove", move); grip.addEventListener("pointerup", up); grip.addEventListener("pointercancel", up);
});

// ---------- song radio ----------
// A station grown from one track: the server picks what in the library sits
// near it (see internal/api/radio.go). The tags behind it are never shown.
async function startRadio(tid, title) {
  showToast("Building a station", true);
  let d;
  try { d = await meJSON(`/api/radio?track=${tid}`); } catch (e) { meFail(e); return; }
  const entries = d.tracks.map(trkEntry);
  if (cur() && cur().kind === "lib" && cur().tid === tid && T.want) {
    // already listening to the seed: keep it playing and line the station up after it
    Q = [Q[qIndex], ...entries.slice(1)];
    qIndex = 0; queueOrig = null;
    renderQueuePanel(); prepareNext();
  } else setQueue(entries, 0);
  showToast(`Radio from "${title}": ${plCount(entries.length)}.`, false, { label: "Queue", fn: () => openQueueDrawer() });
}

// ---------- Last.fm: account link and scrobbling ----------
let lfState = null; // {configured, radio, connected, username, artists:{lookedUp, known}}
let scrob = { tid: null };
function scrobbleTick() {
  if (!lfState || !lfState.connected || mySettings.scrobble === "off") return;
  const e = cur();
  if (!e || e.kind !== "lib" || e.tid == null) return;
  const pos = T.pos, d = curTrackDur();
  // a new track, or the same one started over after it already counted
  if (scrob.tid !== e.tid || (scrob.done && pos < 3 && scrob.last > 10))
    scrob = { tid: e.tid, started: Math.floor(Date.now() / 1000 - pos), played: 0, last: pos, now: false, done: false };
  const dp = pos - scrob.last;
  if (dp > 0 && dp < 2) scrob.played += dp; // time actually heard; seeking does not count
  scrob.last = pos;
  const mine = scrob;
  const send = (event, extra) => meJSON("/api/me/scrobble", "POST", { track: e.tid, event, ...extra })
    .then(() => { if (event === "now") mine.nowOk = true; else mine.doneOk = true; })
    .catch(err => {
      mine.err = err.message;
      if (/Connect again/.test(err.message)) { lfState.connected = false; showToast(err.message); }
    })
    .finally(() => { if (scrob === mine) paintChain(); });
  if (!scrob.now && T.state === "playing") { scrob.now = true; send("now"); }
  // Last.fm's rule: longer than 30 s, and half of it or four minutes heard
  scrob.need = d > 30 ? Math.min(d / 2, 240) : 0;
  if (!scrob.done && scrob.need && scrob.played >= scrob.need) { scrob.done = true; send("scrobble", { startedAt: scrob.started }); paintChain(); }
}
// What the playback-chain popover says about this play.
function scrobbleStatus() {
  const e = cur();
  if (!lfState || !lfState.connected || !e) return "";
  if (mySettings.scrobble === "off") return "Scrobbling is off";
  if (e.kind !== "lib") return "Not scrobbled (not a library track)";
  if (scrob.tid !== e.tid) return "Waiting for playback";
  if (scrob.doneOk) return `Scrobbled to ${lfState.username}`;
  if (scrob.err) return `Not sent: ${scrob.err}`;
  if (scrob.done) return "Sending scrobble";
  if (!scrob.need) return "Too short to scrobble";
  const left = Math.max(0, scrob.need - scrob.played);
  return `${scrob.nowOk ? "Now playing sent" : "Sending now playing"}, scrobbles after ${fmtSec(left)} more`;
}
eachAudio("timeupdate", onActive(scrobbleTick));

async function paintLastfmSettings() {
  // The account's own link to Last.fm is one section; the server's API key,
  // which only an admin sets, is another (in the Admin group).
  const box = $("#setLastfm"), adminBox = $("#setLastfmAdmin");
  if (!box && !adminBox) return;
  try { lfState = await meJSON("/api/me/lastfm"); } catch { return; }
  const st = lfState;
  if (adminBox) adminBox.innerHTML = `<h4 title="used for scrobbling and, behind the scenes, for radio">Last.fm API <span class="mhSub">${st.configured ? "configured ✓" : st.radio ? "no shared secret" : "not set up"}</span></h4>
      <div class="artSearch"><input id="lfKey" type="password" placeholder="${st.radio ? "API key (unchanged)" : "API key"}" title="create an API account at last.fm/api/account/create">
      <input id="lfSecret" type="password" placeholder="${st.configured ? "shared secret (unchanged)" : "shared secret"}"><button id="lfSave" class="primary">Save</button></div>
      ${st.radio ? `<div class="mhNote">Radio data: ${st.artists.lookedUp} artists looked up, ${st.artists.known} known to Last.fm.</div>` : ""}`;
  if (box) box.innerHTML = !st.configured ? "" // nothing an account can do until the server is set up
    : `<h4>Last.fm <span class="mhSub">${st.connected ? `scrobbling as ${esc(st.username)}` : "not connected"}</span></h4>` + (st.connected
      ? `<div class="artSearch"><label class="mCheck"><input id="lfOn" type="checkbox" ${mySettings.scrobble === "off" ? "" : "checked"}> Scrobble what I play</label><button id="lfOff" class="act">Disconnect</button></div>`
      : `<div class="artSearch" id="lfLink"><button id="lfConnect" class="act">Connect my Last.fm account</button></div>`);
  if ($("#lfSave")) $("#lfSave").onclick = async () => {
    const body = {};
    if ($("#lfKey").value.trim()) body.lastfmKey = $("#lfKey").value.trim();
    if ($("#lfSecret").value.trim()) body.lastfmSecret = $("#lfSecret").value.trim();
    if (!Object.keys(body).length) return;
    try { await meJSON("/api/settings", "PUT", body); } catch (e) { meFail(e); return; }
    paintLastfmSettings();
  };
  if ($("#lfOn")) $("#lfOn").onchange = e => setMySetting("scrobble", e.target.checked ? "on" : "off");
  if ($("#lfOff")) $("#lfOff").onclick = async () => { try { await meJSON("/api/me/lastfm", "DELETE"); } catch {} paintLastfmSettings(); };
  if ($("#lfConnect")) $("#lfConnect").onclick = async () => {
    let c;
    try { c = await meJSON("/api/me/lastfm/connect", "POST"); } catch (e) { meFail(e); return; }
    // Approval happens on Last.fm's own page; then this page asks for the result.
    $("#lfLink").innerHTML = `<a class="act" href="${esc(c.url)}" target="_blank" rel="noreferrer">Open Last.fm to approve ${icon("external-link")}</a>
      <button id="lfCopy" class="act">Copy link</button><button id="lfFinish" class="primary">I've approved it</button>`;
    try { window.open(c.url, "_blank", "noreferrer"); } catch {}
    $("#lfCopy").onclick = () => { navigator.clipboard.writeText(c.url).then(() => showToast("Link copied.")).catch(() => {}); };
    $("#lfFinish").onclick = async () => {
      try { lfState = await meJSON("/api/me/lastfm/finish", "POST", { token: c.token }); } catch (e) { meFail(e); return; }
      paintLastfmSettings();
    };
  };
}

// The scope button follows the tab (it has no meaning on the Playlists tab).
{
  const _chips = renderChips;
  renderChips = function () { _chips(); paintScope(); };
}
loadMe();

// The artist named by the address showing, if it is an artist page.
function routeArtistName() {
  const p = (curRoute || "").split("/");
  if (p[0] !== "artist" || !p[1]) return "";
  try { return decodeURIComponent(p[1]); } catch { return p[1]; }
}

// ---------- sources (the library's top-level folders) ----------
const sourceLabel = s => s ? s[0].toUpperCase() + s.slice(1) : s;

// Ask for a new source's name and make it. Returns its name, or null.
async function createSource() {
  const name = await askName("New source", "", "Create");
  if (!name) return null;
  try { return (await meJSON("/api/sources", "POST", { name })).name; } catch (e) { meFail(e); return null; }
}

// Move an album to another source: one of those there are, or a new one.
async function pickSource(rel) {
  let list;
  try { list = (await meJSON("/api/sources")).sources; } catch (e) { meFail(e); return; }
  openModal(`<div class="mhead"><h3>Move to</h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody plPick"><div class="plPickWhat">${esc(rel.album)}</div>
      ${list.map(x => `<button class="plPickRow" data-src="${esc(x.name)}"${x.name === rel.source ? " disabled" : ""}><span class="plPickArt">${icon(x.name === rel.source ? "check" : "folder")}</span><span class="plPickName">${esc(sourceLabel(x.name))}</span><span class="plPickN">${x.albums.toLocaleString()}</span></button>`).join("")}
      <button class="plPickRow" data-new="1"><span class="plPickArt">${icon("plus")}</span><span class="plPickName">New source</span></button>
    </div>`);
  $("#mClose").onclick = closeModal;
  modalBox.querySelector(".plPick").onclick = async e => {
    const b = e.target.closest(".plPickRow");
    if (!b || b.disabled) return;
    closeModal();
    const to = b.dataset.new ? await createSource() : b.dataset.src;
    if (!to) return;
    try { await meJSON(`/api/releases/${rel.id}/move`, "POST", { source: to }); } catch (err) { meFail(err); return; }
    showToast(`Moved to ${sourceLabel(to)}.`);
    await loadReleases();
    if (!$("#albumView").hidden && avRel && avRel.id === rel.id) await showAlbum(rel.id);
    if (!$("#artistView").hidden && artistShown) { const n = artistShown; artistShown = null; await showArtist(n); }
  };
}
