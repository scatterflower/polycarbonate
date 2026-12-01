"use strict";
// CDs. The disc is read by the app, in the drive of the machine it runs on
// (the Rust side: app/cdrip): each track is extracted, checked against
// AccurateRip or by reading it twice, and encoded to FLAC. This file is the
// rest: noticing a disc, the CD page, the rip dialog with its live progress,
// and sending the result to the library as an upload. In a browser there is
// no drive to read, and none of this shows.
// Loaded after upload.js; shares the globals of the other scripts.

const cd = {
  ok: false,    // this build can read CDs (the desktop app)
  drives: [],   // [{id, vendor, model, disc}]
  disc: null,   // {id, drive, tracks, mbToc, arId, matches, matchIdx}
  job: null,    // the rip in progress, or the last one until it is put away
  timer: 0,
  player: "",   // where the app serves the disc's tracks for playing
};
const cdInvoke = (cmd, args) => TAURI.core.invoke(cmd, args);
const cdPad = n => String(n).padStart(2, "0");
// Write markup only when it differs from what is there: redrawing an icon on
// every progress tick makes it flicker (WebView2 fetches the sprite anew).
function cdSet(el, html) { if (el.__html !== html) { el.innerHTML = html; el.__html = html; } }
const cdSpeed = x => `${x >= 9.95 ? x.toFixed(0) : x.toFixed(1)}×`;

// A drive's read offset, once known, is kept for the next disc (which may be
// one AccurateRip can't confirm it from).
function cdOffsets() { try { return JSON.parse(localStorage.getItem("polycarbonate.cdOffsets")) || {}; } catch { return {}; } }
function cdRememberOffset(drive, offset) {
  const all = cdOffsets();
  all[drive] = offset;
  try { localStorage.setItem("polycarbonate.cdOffsets", JSON.stringify(all)); } catch {}
}

// ---------- noticing a disc ----------
// Asking which drives hold a disc doesn't spin anything up, so it is polled;
// the disc itself is read once, when it first appears.
async function cdWatch() {
  clearTimeout(cd.timer);
  if (!TAURI || SHARE || !can("library")) { $("#cdBtn").hidden = true; cdPaintNow(); return; }
  if (!cd.job || !cd.job.running) {
    try { cd.drives = await cdInvoke("cd_drives"); cd.ok = true; }
    catch { cd.ok = false; $("#cdBtn").hidden = true; return; } // a build with no CD support: nothing more to do
    if (!cd.player) { try { cd.player = await cdInvoke("cd_player"); } catch { /* the disc can still be ripped */ } }
    $("#cdBtn").hidden = !cd.drives.length;
    const d = cd.drives.find(x => x.disc);
    if (!d) cd.disc = null;
    else if (!cd.disc || cd.disc.id !== d.id) { try { await cdRead(d); } catch { cd.disc = null; } }
  }
  cdPaintNow();
  cd.timer = setTimeout(cdWatch, document.hidden ? 45000 : 15000);
}

// Read a disc's table of contents and ask the server what it is.
async function cdRead(d) {
  const t = await cdInvoke("cd_toc", { drive: d.id });
  const disc = { id: d.id, drive: t.drive, tracks: t.tracks.filter(x => x.audio), mbToc: t.mbToc, arId: t.accurateRipId, matches: [], matchIdx: 0 };
  // The same disc as before keeps what was already found out about it.
  if (cd.disc && cd.disc.arId === disc.arId) { disc.matches = cd.disc.matches; disc.matchIdx = cd.disc.matchIdx; }
  cd.disc = disc;
  if (!disc.matches.length) {
    try { disc.matches = (await meJSON(`/api/cd/lookup?toc=${encodeURIComponent(t.mbToc)}`)).matches || []; } catch { /* unidentified: it can still be ripped */ }
  }
  return disc;
}

// The disc as an album: what it was identified as, with cover art from the
// Cover Art Archive.
function cdAlbum() {
  const disc = cd.disc, m = disc.matches[disc.matchIdx] || null, p = disc.pick || null;
  if (p) {
    // A release picked by hand in the rip dialog stands in for the lookup's.
    const d = p.details, mb = p.source === "mb";
    return {
      kind: "cd", discid: disc.arId, match: m, pick: p,
      album: d.album, albumArtist: d.albumArtist || "Unknown Artist", date: d.date || "", year: Number((d.date || "").slice(0, 4)) || 0,
      genre: (d.genres || [])[0] || "",
      artUrl: d.coverUrl || (mb ? `https://coverartarchive.org/release/${p.id}/front-500` : ""),
      artFallbacks: mb ? [`https://coverartarchive.org/release/${p.id}/front-500`] : [],
      tracks: disc.tracks.map((t, i) => ({
        n: t.n,
        title: p.tracks[i] ? p.tracks[i].title : `Track ${cdPad(t.n)}`,
        artist: (p.tracks[i] && p.tracks[i].artist) || d.albumArtist || "",
        durationMs: Math.round(t.sectors / 75 * 1000),
        codec: "cdda",
        url: cd.player ? `${cd.player}/${t.n}.wav?drive=${encodeURIComponent(disc.id)}` : "",
      })),
    };
  }
  return {
    kind: "cd",
    discid: disc.arId,
    match: m,
    album: m ? m.title : "Audio CD",
    albumArtist: m ? m.artist : "Unknown Artist",
    date: m ? m.date || "" : "",
    year: m ? Number((m.date || "").slice(0, 4)) || 0 : 0,
    artUrl: m ? `https://coverartarchive.org/release/${m.mbid}/front-500` : "",
    artFallbacks: m && m.rgid ? [`https://coverartarchive.org/release-group/${m.rgid}/front-500`] : [],
    tracks: disc.tracks.map((t, i) => ({
      n: t.n,
      title: m && m.trackTitles[i] ? m.trackTitles[i] : `Track ${cdPad(t.n)}`,
      artist: m ? m.artist : "",
      durationMs: Math.round(t.sectors / 75 * 1000),
      codec: "cdda",
      // (played straight from the drive: the app serves each track as a WAV)
      url: cd.player ? `${cd.player}/${t.n}.wav?drive=${encodeURIComponent(disc.id)}` : "",
    })),
  };
}

// The header button: the disc in the drive, or the rip under way.
function cdPaintNow() {
  const b = $("#cdNow"), job = cd.job;
  if (job && (job.running || job.phase === "send" || job.phase === "cover" || job.phase === "filing")) {
    b.hidden = false;
    cdSet(b, `${icon("disc")}<span class="cdA">${job.phase === "rip" ? "Ripping" : "Adding"}</span><span class="cdT">${esc(job.meta.album)}</span><span class="cdA cdNum"></span>`);
    b.lastElementChild.textContent = job.phase === "rip" ? `${Math.round((job.disc || 0) * 100)}%` : ""; // (only the number changes as it goes)
    return;
  }
  if (!cd.ok || !cd.disc || !can("library")) { b.hidden = true; return; }
  const a = cdAlbum();
  b.hidden = false;
  const known = a.match || a.pick;
  cdSet(b, `${icon("disc")}<span class="cdA">${esc(known ? a.albumArtist : "Audio CD")}</span>` +
    `<span class="cdT">${esc(known ? a.album : `${a.tracks.length} tracks`)}</span>`);
}

// ---------- the CD page ----------
async function showCd() {
  if (!TAURI || !can("library")) throw new Error("no drive here");
  try { cd.drives = await cdInvoke("cd_drives"); cd.ok = true; } catch { throw new Error("no drive here"); }
  const d = cd.drives.find(x => x.disc);
  const ripping = cd.job && cd.job.running;
  if (!ripping) {
    if (d) {
      showToast("Reading the disc", true);
      try { await cdRead(d); } catch (e) { cd.disc = null; hideToast(); showToast(String(e && e.message || e)); }
      hideToast();
    } else cd.disc = null;
  }
  cdPaintNow();
  if (!cd.disc) {
    openModal(`<div class="mhead"><h3>CD</h3><button id="mClose">${icon("x")}</button></div>
      <div class="mbody"><p class="hint">No disc in the drive</p><div class="mfoot"><button id="cdRetry" class="act">Check again</button></div></div>`);
    const leave = () => { closeModal(); if (routeKind(curRoute) === "cd") go(tabRoute()); };
    $("#mClose").onclick = leave;
    $("#cdRetry").onclick = () => { closeModal(); showCd().catch(leave); };
    return;
  }
  avCd = cd.disc;
  avRel = null;
  for (const id of ["#avMenuWrap", "#avSave", "#avVersions"]) $(id).hidden = true;
  $("#avPlay").hidden = !cd.player;

  const render = () => {
    const a = cdAlbum();
    avFill({
      kind: "cd",
      art: a.artUrl,
      artFallbacks: a.artFallbacks,
      album: a.album,
      artist: a.albumArtist,
      metaParts: [a.year || "", `${a.tracks.length} tracks`, fmtDur(a.tracks.reduce((s, t) => s + t.durationMs, 0)), "Compact Disc", cd.disc.drive],
      tracks: a.tracks,
      // The disc plays straight from the drive (not while it is being ripped: one laser).
      playAt: i => { if (cd.job && cd.job.running) showToast("The drive is busy ripping"); else if (cd.player) playQueue(cdAlbum(), i); },
      entryAt: i => { const s = cdAlbum(); return srcEntry(s, s.tracks[i]); },
      nav: {},
    });
    cdPaintNow();
  };
  const sel = $("#avIdentify"), ms = cd.disc.matches;
  sel.hidden = ms.length < 2;
  sel.innerHTML = ms.map((m, i) => `<option value="${i}">${esc(m.title)} [${esc(m.artist)}] ${esc(m.date || "")} ${esc(m.country || "")}</option>`).join("");
  sel.value = String(cd.disc.matchIdx);
  sel.onchange = () => { cd.disc.matchIdx = Number(sel.value); cd.disc.pick = null; render(); };
  cd.render = render;
  $("#avRip").hidden = false;
  $("#avRip").onclick = openRipDialog;
  $("#avEject").hidden = false;
  $("#avEject").onclick = cdEject;
  $("#avStop").onclick = cdStop;
  cdPaintStop();
  render();
}

// Stop: end playback from the disc and let go of the drive, so the disc can
// come out (a paused track still holds the drive otherwise).
function cdStop() {
  if (cur() && cur().kind === "cd") stopPlayback();
  if (cd.ok) cdInvoke("cd_stop").catch(() => {});
  cd.playing = false;
  cdPaintStop();
}
// Stop shows on the CD page while the disc is what is loaded in the player.
function cdPaintStop() {
  const on = !!(cur() && cur().kind === "cd");
  $("#avStop").hidden = !(on && avCd && routeKind(curRoute) === "cd");
  // Playback moved on to something else: the drive is no longer needed.
  if (cd.playing && !on && cd.ok) cdInvoke("cd_stop").catch(() => {});
  cd.playing = on;
}
queueMicrotask(() => { for (const t of ["play", "pause", "ended"]) eachAudio(t, () => setTimeout(cdPaintStop, 0)); });

async function cdEject() {
  const disc = cd.disc;
  if (!disc) return;
  if (cd.job && cd.job.running) { showToast("The drive is busy ripping"); return; }
  if (cur() && cur().kind === "cd") stopPlayback();
  try { await cdInvoke("cd_eject", { drive: disc.id }); } catch (e) { showToast(String(e && e.message || e)); return; }
  cd.disc = null;
  cdPaintNow();
  if (routeKind(curRoute) === "cd") go(tabRoute());
}

// ---------- ripping ----------
const CD_PHASE = { offset: "Measuring the drive", read: "Reading", verify: "Checking", reread: "Reading again" };
// How hard the FLAC encoder works: the audio is identical, the files a little smaller.
const CD_FLAC = [["fast", "FLAC, fast"], ["standard", "FLAC, standard"], ["high", "FLAC, high"]];

// One track's outcome, as the dialog shows it: [class, label, tooltip].
function cdVerdict(r) {
  const more = [r.reread ? `${r.reread} sector${r.reread === 1 ? "" : "s"} read again` : "", `CRC ${r.crc32.toUpperCase()}`, `read at ${cdSpeed(r.speed)}`].filter(Boolean).join("\n");
  if (r.status === "accurate") return ["cdOk", `Accurate (${r.confidence})`,
    `Matches ${r.confidence} other rip${r.confidence === 1 ? "" : "s"} in AccurateRip` + (r.pressing != null ? `\nA different pressing, ${Math.abs(r.pressing)} samples ${r.pressing > 0 ? "later" : "earlier"}` : "") + "\n" + more];
  if (r.status === "verified") return ["cdOk", "Verified", "Read twice with the same result\nNot in AccurateRip\n" + more];
  if (r.status === "differs") return ["cdWarn", "No match", `Read twice with the same result, which is not one AccurateRip has (0 of ${r.of})\n` + more];
  return ["cdBad", "Damaged", `${r.unsure} sector${r.unsure === 1 ? "" : "s"} never read the same way twice\n` + more];
}

function openRipDialog() {
  if (cd.job && (cd.job.phase === "done" || (cd.job.phase === "failed" && cd.disc))) cd.job = null; // put away: this is a new rip
  const job = cd.job;
  if (!cd.disc && !job) return;
  const a = job ? job.meta : cdAlbum();
  const drive = job ? job.meta.drive : cd.disc.drive;
  const known = cdOffsets()[drive];
  openModal(`
    <div class="mhead"><h3>Rip <span class="mhSub">${esc(a.album)}</span></h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody" id="cdRipBody">
      <div class="artSearch">
        <input id="cdArtist" placeholder="Artist" aria-label="Artist" value="${esc(a.albumArtist)}">
        <input id="cdAlbum" placeholder="Album" aria-label="Album" value="${esc(a.album)}">
        <input id="cdDate" placeholder="Date" aria-label="Date" style="width:104px;flex:none" value="${esc(a.date || "")}">
        <input id="cdGenre" placeholder="Genre" aria-label="Genre" style="width:120px;flex:none" value="${esc(a.genre || "")}">
        <button id="cdFindBtn" class="act" title="Find the release" aria-label="Find the release" aria-expanded="false">${icon("search")}</button>
      </div>
      <div id="cdFind" hidden>
        <form class="artSearch" id="cdFindForm">
          <select id="cdFindSrc" aria-label="Where to look"><option value="mb">MusicBrainz</option><option value="discogs">Discogs</option></select>
          <input id="cdFindCode" placeholder="UPC / cat#" aria-label="UPC or catalogue number">
          <button class="act">Search</button>
        </form>
        <div id="cdFindList"></div>
      </div>
      <div class="artSearch cdOpts">
        <select id="cdSource" aria-label="Source" title="Source"></select>
        <select id="cdFlac" aria-label="Compression" title="Compression. The audio is the same at every setting.">${CD_FLAC.map(([v, l]) => `<option value="${v}">${l}</option>`).join("")}</select>
        <input id="cdOffset" placeholder="Read offset" aria-label="Read offset" title="The drive's read offset in samples. Left blank, it is worked out." inputmode="numeric" style="width:104px;flex:none" value="${job && job.meta.offsetField != null ? esc(job.meta.offsetField) : known != null ? known : ""}">
        <span class="mtMeta">${esc(drive)}</span>
      </div>
      <table class="trkTable"><tbody id="cdRows">
        ${a.tracks.map(t => `<tr data-n="${t.n}"><td class="tno">${t.n}</td><td><input class="cdTitle" aria-label="Title of track ${t.n}" value="${esc(t.title)}"></td><td class="cdSt"></td></tr>`).join("")}
      </tbody></table>
      <div class="cdBar" id="cdBar" hidden><div></div></div>
      <div class="mfoot">
        <span id="mStatus" role="status"></span>
        <button id="cdDiscard" class="act" hidden>Discard</button>
        <button id="cdStop" class="act" hidden>Stop</button>
        <button id="cdGo" class="primary">Rip to library</button>
      </div>
    </div>`);
  $("#mClose").onclick = closeModal;
  // Sources are the library's top-level folders; a CD goes to Rips unless told otherwise.
  const fill = list => {
    const sel = $("#cdSource");
    if (!sel) return;
    sel.innerHTML = list.map(s => `<option value="${esc(s)}">${esc(UP_SOURCE_NAMES[s] || s)}</option>`).join("");
    const want = job ? job.meta.source : mySettings.cdSource || "rips";
    sel.value = list.includes(want) ? want : list.includes("rips") ? "rips" : list[0];
  };
  fill([job ? job.meta.source : mySettings.cdSource || "rips"]);
  $("#cdFlac").value = CD_FLAC.some(f => f[0] === (job ? job.meta.flac : mySettings.cdFlac)) ? (job ? job.meta.flac : mySettings.cdFlac) : "standard";
  meJSON("/api/sources").then(d => fill((d.sources || []).map(x => x.name || x))).catch(() => {});
  $("#cdFindBtn").onclick = () => {
    const box = $("#cdFind"), open = box.hidden;
    box.hidden = !open;
    $("#cdFindBtn").setAttribute("aria-expanded", String(open));
    if (open) cdFind();
  };
  $("#cdFindForm").onsubmit = e => { e.preventDefault(); cdFind(); };
  $("#cdStop").onclick = () => {
    const job = cd.job;
    $("#cdStop").disabled = true;
    // While the cover is being fetched, Stop means "never mind the cover".
    if (job && job.phase === "cover") { job.skipCover = true; if (job.abortCover) job.abortCover(); return; }
    cdInvoke("cd_cancel");
  };
  $("#cdDiscard").onclick = () => { cdInvoke("cd_clear"); cd.job = null; cdPaint(); cdPaintNow(); };
  $("#cdGo").onclick = () => {
    const phase = cd.job && cd.job.phase;
    if (phase === "review" || phase === "unsent") { cdSend(); return; }
    if (phase === "failed") cd.job = null;
    cdStart();
  };
  cdPaint();
}

// Look the release up by name or code (the artist and album fields are the
// query) and take everything from the one that is picked.
async function cdFind() {
  const box = $("#cdFindList");
  box.innerHTML = skelRows(4);
  const code = $("#cdFindCode").value.trim();
  const q = new URLSearchParams({ source: $("#cdFindSrc").value, album: $("#cdAlbum").value.trim(), artist: $("#cdArtist").value.trim() });
  if (code) q.set(/^\d{8,}$/.test(code) ? "barcode" : "catno", code);
  let cands;
  try { cands = await meJSON(`/api/cd/search?${q}`); } catch (e) { box.textContent = e.message; return; }
  if (!$("#cdFindList")) return;
  const n = cd.disc ? cd.disc.tracks.length : 0;
  // Releases with as many tracks as the disc come first.
  cands.sort((x, y) => (y.tracks === n) - (x.tracks === n));
  box.innerHTML = cands.length ? cands.map((c, i) => `<button class="usRow" data-i="${i}"><span class="usT">${esc(c.title)}</span>
    <span class="mtMeta">${sepSpans([c.artist, c.date, c.country, c.label, c.catno, c.format, c.tracks ? `${c.tracks} tracks` : ""].filter(Boolean))}</span></button>`).join("") : `<div class="plEmpty">Nothing found.</div>`;
  box.onclick = async e => {
    const row = e.target.closest(".usRow");
    if (!row || !cd.disc) return;
    const c = cands[Number(row.dataset.i)];
    box.innerHTML = skelRows(2);
    let d;
    try { d = await meJSON(`/api/match/details?source=${encodeURIComponent(c.source)}&id=${encodeURIComponent(c.id)}`); } catch (err) { box.textContent = err.message; return; }
    if (!$("#cdFindList") || !cd.disc) return;
    // Which of the release's discs this is: the one with as many tracks.
    const discs = new Map();
    for (const t of d.tracks || []) { const k = t.disc || 1; if (!discs.has(k)) discs.set(k, []); discs.get(k).push(t); }
    const hit = [...discs.entries()].find(([, ts]) => ts.length === n);
    const tracks = hit ? hit[1] : (d.tracks || []).length === n ? d.tracks : [];
    cd.disc.pick = { source: c.source, id: c.id, details: d, tracks, discNo: hit && discs.size > 1 ? hit[0] : 0, discTotal: discs.size > 1 ? discs.size : 0 };
    const a = cdAlbum();
    $("#cdArtist").value = a.albumArtist; $("#cdAlbum").value = a.album; $("#cdDate").value = a.date;
    if (a.genre) $("#cdGenre").value = a.genre;
    document.querySelectorAll("#cdRows .cdTitle").forEach((el, i) => { if (tracks[i]) el.value = tracks[i].title; });
    document.querySelector("#modalBox .mhSub").textContent = a.album;
    $("#cdFind").hidden = true;
    $("#cdFindBtn").setAttribute("aria-expanded", "false");
    cdSet($("#mStatus"), esc(tracks.length ? "" : `That release lists ${(d.tracks || []).length} tracks; the disc has ${n}`));
    if (routeKind(curRoute) === "cd" && avCd && cd.render) cd.render(); // the page under the dialog
    cdPaintNow();
  };
}

async function cdStart() {
  const disc = cd.disc;
  if (!disc || (cd.job && cd.job.running)) return;
  const artist = $("#cdArtist").value.trim(), album = $("#cdAlbum").value.trim();
  if (!artist || !album) { cdSet($("#mStatus"), esc("Artist and album are needed")); return; }
  const a = cdAlbum(), m = a.match;
  const date = $("#cdDate").value.trim(), genre = $("#cdGenre").value.trim();
  const offsetField = $("#cdOffset").value.trim();
  if (offsetField && !/^[+-]?\d{1,4}$/.test(offsetField)) { cdSet($("#mStatus"), esc("The read offset is a number of samples")); return; }
  const titles = [...document.querySelectorAll("#cdRows .cdTitle")].map((el, i) => el.value.trim() || `Track ${cdPad(disc.tracks[i].n)}`);
  const tracks = disc.tracks.map((t, i) => ({ n: t.n, title: titles[i], durationMs: a.tracks[i].durationMs }));
  const common = [["ALBUM", album], ["ALBUMARTIST", artist], ["TRACKTOTAL", String(tracks.length)], ["DATE", date], ["GENRE", genre], ["MEDIA", "CD"]];
  const pick = a.pick;
  if (pick) {
    // The release picked by hand: its id, and what it says about the issue.
    const d = pick.details;
    common.push([pick.source === "discogs" ? "DISCOGS_RELEASE_ID" : "MUSICBRAINZ_ALBUMID", pick.id], ["LABEL", d.label], ["CATALOGNUMBER", d.catno], ["BARCODE", d.barcode],
      ["RELEASECOUNTRY", d.country], ["ORIGINALDATE", d.originalDate], ["ALBUMARTISTSORT", artist === d.albumArtist ? d.albumArtistSort : ""]);
    if (pick.discNo) common.push(["DISCNUMBER", String(pick.discNo)], ["DISCTOTAL", String(pick.discTotal)]);
    tracks.forEach((t, i) => { t.artist = (pick.tracks[i] && pick.tracks[i].artist) || ""; });
  } else if (m) common.push(["MUSICBRAINZ_ALBUMID", m.mbid], ["MUSICBRAINZ_RELEASEGROUPID", m.rgid], ["BARCODE", m.barcode], ["RELEASECOUNTRY", m.country]);
  setMySetting("cdSource", $("#cdSource").value);
  if ($("#cdFlac").value !== (mySettings.cdFlac || "standard")) setMySetting("cdFlac", $("#cdFlac").value);
  if (cur() && cur().kind === "cd") stopPlayback(); // the drive can't play and rip at once
  cd.job = {
    running: true, phase: "rip", disc: 0, cur: null, results: {}, encoding: new Set(), sent: null, error: "",
    meta: { albumArtist: artist, album, date, genre, tracks, source: $("#cdSource").value, flac: $("#cdFlac").value, drive: disc.drive, offsetField, artUrl: a.artUrl, artFallbacks: a.artFallbacks },
  };
  cdPaint(); cdPaintNow();
  try {
    await cdInvoke("cd_rip", {
      drive: disc.id,
      offset: offsetField ? Number(offsetField) : null,
      compression: $("#cdFlac").value,
      tracks: tracks.map(t => ({ n: t.n, tags: [["TITLE", t.title], ["ARTIST", t.artist || artist], ["TRACKNUMBER", String(t.n)], ...common].filter(kv => kv[1]) })),
    });
  } catch (e) {
    cd.job = null;
    cdPaint(); cdPaintNow();
    if ($("#mStatus")) cdSet($("#mStatus"), esc(String(e && e.message || e)));
  }
}

// Progress from the ripper.
if (TAURI) TAURI.event.listen("polycarbonate-cd", ({ payload: e }) => {
  const job = cd.job;
  if (!job) return;
  if (e.type === "database") job.db = e;
  else if (e.type === "offset") {
    job.offset = e;
    if (e.source !== "unknown") cdRememberOffset(job.meta.drive, e.offset);
  } else if (e.type === "progress") { job.cur = e; job.disc = e.disc; }
  else if (e.type === "encoding") job.encoding.add(e.track); // (the drive is already on the next track)
  else if (e.type === "track") { job.results[e.n] = e; job.encoding.delete(e.n); }
  else if (e.type === "sending") {
    job.sent = e;
    // Every file has gone: if the closing event never arrives, carry on without it.
    if (e.done >= e.total) setTimeout(() => { if (job.onSent) { const f = job.onSent; job.onSent = null; f({}); } }, 4000);
  } else if (e.type === "sent") { if (job.onSent) { const f = job.onSent; job.onSent = null; f(e); } }
  else if (e.type === "done") {
    job.running = false;
    job.cur = null;
    if (e.cancelled) { cdInvoke("cd_clear"); cd.job = null; }
    else if (e.error) { job.phase = "failed"; job.error = e.error; cdInvoke("cd_clear"); }
    else if (Object.values(job.results).some(r => r.status === "differs" || r.status === "damaged")) job.phase = "review"; // the listener decides
    else cdSend();
  }
  cdPaint(); cdPaintNow();
});

// Bring the open rip dialog (if any) in line with the job.
function cdPaint() {
  if (!$("#cdRipBody")) return;
  const job = cd.job, busy = !!job && (job.running || job.phase === "send" || job.phase === "cover" || job.phase === "filing");
  for (const el of document.querySelectorAll("#cdRipBody input, #cdRipBody select, #cdFindBtn")) el.disabled = !!job;
  if (job) $("#cdFind").hidden = true;
  const n = document.querySelectorAll("#cdRows tr").length;
  for (const tr of document.querySelectorAll("#cdRows tr")) {
    const tn = Number(tr.dataset.n), cell = tr.querySelector(".cdSt");
    const r = job && job.results[tn], c = job && job.cur && job.cur.track === tn ? job.cur : null;
    // Read already, and with the encoder (or waiting for it) while the drive reads on.
    const at = t => job.meta.tracks.findIndex(x => x.n === t);
    const enc = job && !r && (job.encoding.has(tn) || (job.cur && job.cur.phase !== "offset" && at(tn) < at(job.cur.track)));
    tr.classList.toggle("cdOn", !!c && !r && !enc);
    if (r) {
      const [cls, label, tip] = cdVerdict(r);
      cell.className = `cdSt ${cls}`;
      cell.title = tip;
      cdSet(cell, `${icon(cls === "cdOk" ? "circle-check" : "triangle-alert")}<span>${esc(label)}</span>`);
    } else if (enc) {
      cell.className = "cdSt"; cell.title = ""; cdSet(cell, `<span>Encoding</span>`);
    } else if (c) {
      cell.className = "cdSt";
      cell.title = "";
      cdSet(cell, `<span>${CD_PHASE[c.phase] || ""}</span><span class="cdNum">${Math.round(c.done * 100)}%</span>` +
        (c.speed > 0 ? `<span class="cdNum cdX">${cdSpeed(c.speed)}</span>` : ""));
    } else { cell.className = "cdSt"; cell.title = ""; cdSet(cell, ""); }
  }
  const bar = $("#cdBar"), st = $("#mStatus"), go = $("#cdGo");
  bar.hidden = !busy;
  $("#cdStop").hidden = !(job && (job.running || job.phase === "send" || job.phase === "cover"));
  if (!job || !job.skipCover) $("#cdStop").disabled = false;
  $("#cdStop").textContent = job && job.phase === "cover" ? "Skip" : "Stop";
  $("#cdDiscard").hidden = !(job && (job.phase === "review" || job.phase === "unsent"));
  go.hidden = busy;
  go.textContent = "Rip to library";
  if (!job) { cdSet(st, ""); return; }
  if (job.phase === "rip") {
    const c = job.cur, done = c ? Math.max(0, job.meta.tracks.findIndex(t => t.n === c.track)) : Object.keys(job.results).length;
    bar.firstElementChild.style.width = `${(job.disc || 0) * 100}%`;
    const off = job.offset ? `read offset ${job.offset.offset > 0 ? "+" : ""}${job.offset.offset}` : "";
    cdSet(st, sepSpans([c && c.phase === "offset" ? CD_PHASE.offset : `Track ${Math.min(done + 1, n)} of ${n}`, c && c.speed > 0 ? cdSpeed(c.speed) : "", off,
      job.db ? (job.db.found ? "in AccurateRip" : job.db.error ? "AccurateRip unreachable" : "not in AccurateRip") : ""]));
  } else if (job.phase === "send") {
    const s = job.sent || { done: 0, total: 1, frac: 0, rate: 0 };
    bar.firstElementChild.style.width = `${s.frac * 100}%`;
    cdSet(st, sepSpans([`Sending ${Math.min(s.done + 1, s.total)} of ${s.total}`, s.rate > 0 ? `${(s.rate / 1048576).toFixed(1)} MB/s` : ""]));
  } else if (job.phase === "cover") {
    bar.firstElementChild.style.width = "100%";
    cdSet(st, esc("Getting the cover"));
  } else if (job.phase === "filing") {
    bar.firstElementChild.style.width = "100%";
    cdSet(st, esc("Adding to the library"));
  } else if (job.phase === "review") {
    const bad = Object.values(job.results).filter(r => r.status === "differs" || r.status === "damaged").length;
    cdSet(st, esc(`${bad} track${bad === 1 ? "" : "s"} could not be confirmed`));
    go.textContent = "Add to the library anyway";
  } else if (job.phase === "failed") {
    cdSet(st, esc(job.error));
    go.textContent = "Try again";
  } else if (job.phase === "unsent") {
    cdSet(st, esc(job.error));
    go.textContent = "Send again";
  } else if (job.phase === "done") {
    cdSet(st, esc("In the library"));
    go.hidden = true;
  }
}

// ---------- into the library ----------
// The finished files go up as an upload batch of one album, filed with the
// tags they were just given.
async function cdSend() {
  const job = cd.job;
  if (!job || job.running || job.phase === "send" || job.phase === "cover" || job.phase === "filing") return;
  job.phase = "send";
  const { meta } = job, tracks = meta.tracks;
  job.sent = { done: 0, total: tracks.length, frac: 0, rate: 0 };
  cdPaint(); cdPaintNow();
  const fail = msg => { job.phase = "unsent"; job.error = msg; cdPaint(); cdPaintNow(); if (!$("#cdRipBody")) showToast(msg); };
  let batch;
  try { batch = await meJSON("/api/uploads", "POST", { source: meta.source }); } catch (e) { fail(e.message); return; }
  const key = `${meta.albumArtist} - ${meta.album}`.replace(/[\\/]/g, "_");
  // The app sends the files itself (see cd.rs); the page only watches.
  const files = tracks.map(t => ({ n: t.n, name: `${cdPad(t.n)} - ${t.title.replace(/[\\/:*?"<>|\u0000-\u001f]/g, "_")}.flac` }));
  try {
    const sent = new Promise((resolve, reject) => { job.onSent = e => e.error || e.cancelled ? reject(new Error(e.error || "Stopped")) : resolve(); });
    await cdInvoke("cd_send", { server: API_BASE, token: authToken, batch: batch.id, album: key, files });
    await sent;
  } catch (e) { fail(String(e && e.message || e)); return; }
  // The cover, when there is one to be had (the album can get one later
  // otherwise). It must never hold the album up: each address gets a few
  // seconds, and Stop skips it.
  job.phase = "cover";
  cdPaint(); cdPaintNow();
  for (const url of [meta.artUrl, ...(meta.artFallbacks || [])].filter(Boolean)) {
    if (job.skipCover) break;
    const ctl = new AbortController(), timer = setTimeout(() => ctl.abort(), 8000);
    job.abortCover = () => ctl.abort();
    try {
      const r = await fetch(url, { signal: ctl.signal });
      if (!r.ok) continue;
      const blob = await r.blob();
      if (!/^image\/(jpeg|png)$/.test(blob.type)) continue;
      await Promise.race([
        upPut(batch.id, key, new File([blob], blob.type === "image/png" ? "cover.png" : "cover.jpg", { type: blob.type }), () => {}),
        new Promise((_, no) => setTimeout(() => no(new Error("slow")), 20000)),
      ]);
      break;
    } catch { /* no cover this way */ } finally { clearTimeout(timer); job.abortCover = null; }
  }
  job.phase = "filing";
  cdPaint(); cdPaintNow();
  try { await meJSON(`/api/uploads/${batch.id}/analyze`, "POST", { matchFrom: "none" }); } catch (e) { fail(e.message); return; }
  // Filed albums leave the batch; the batch goes when it is empty.
  let failed = "";
  for (let i = 0; i < 120; i++) {
    await new Promise(r => setTimeout(r, 1500));
    let d;
    try { d = await meJSON("/api/uploads"); } catch { continue; }
    const b = d.batches.find(x => x.id === batch.id);
    if (!b || !b.albums.length) break;
    const bad = b.albums.find(x => x.state === "failed");
    if (bad) { failed = bad.error || "The album could not be added"; break; }
  }
  if (failed) { fail(failed); return; }
  cdInvoke("cd_clear");
  job.phase = "done";
  cdPaint(); cdPaintNow();
  await loadReleases();
  loadMe();
  const rel = releases.filter(r => r.album === meta.album && r.albumArtist === meta.albumArtist).sort((x, y) => y.id - x.id)[0];
  showToast(`${meta.album} is in the library.`, false, rel ? { label: "Open", fn: () => { closeModal(); openAlbumView(rel.id); } } : undefined);
}

$("#cdBtn").onclick = () => { closeMenus(); openCdView(); };
// The header button goes to the disc, or, while one is being ripped or added, back to that dialog.
$("#cdNow").onclick = () => { if (cd.job && cd.job.phase !== "done") openRipDialog(); else openCdView(); };
cdWatch();
