"use strict";
// Upload: send albums to the server, confirm what each one is, and file them
// into the library. Loaded after match.js; shares the globals of the other
// scripts. A batch can be one album or a whole folder tree of them.

const UP_AUDIO = /\.(flac|mp3|m4a|ogg|opus|wav|dsf|dff|aiff?|ape|wv)$/i, UP_ART = /\.(jpe?g|png)$/i;
// Folder names are shown capitalised.
const UP_SOURCE_NAMES = new Proxy({}, { get: (_, s) => typeof s === "string" && s ? s[0].toUpperCase() + s.slice(1) : s });
const up = {
  data: null,          // the server's list: {batches, sources, discogsReady}
  confirmed: new Set(),// "batch/n" the uploader has ticked as correct
  asTagged: new Set(), // "batch/n" to be filed with the files' own tags
  sending: null,       // {done, total, bytes, totalBytes, name} while files are going up
  filing: new Set(),   // batches being added to the library as they are
  found: [],           // albums recognised as already in the library (nothing was sent)
  timer: 0,
};
const upKey = (b, a) => `${b.id}/${a.n}`;

$("#uploadBtn").onclick = () => { closeMenus(); go("upload"); };
$("#upClose").onclick = () => go(tabRoute());
function hideUpload() {
  if ($("#uploadView").hidden) return;
  up.found = [];
  $("#uploadView").hidden = true;
  clearTimeout(up.timer);
  updateCrumbs();
}
async function showUpload() {
  if (!can("library")) throw new Error("not allowed");
  $("#uploadView").hidden = false;
  updateCrumbs();
  await upLoad();
}
async function upLoad() {
  clearTimeout(up.timer);
  let d;
  try { d = await meJSON("/api/uploads"); } catch (e) { meFail(e); return; }
  // Repaint only when something changed: redrawing the list on every poll made
  // the placeholders restart and the whole screen flicker.
  const sig = JSON.stringify(d);
  const changed = sig !== up.sig;
  up.data = d; up.sig = sig;
  if (changed) upPaint();
  // Keep watching while lookups run; and check back now and then regardless,
  // so the screen catches up if the server re-queues something on its own.
  const busy = up.data.batches.some(b => b.albums.some(a => a.state === "analyzing" || a.state === "filing"));
  // Batches that were being added as they are: gone from the list means done.
  for (const id of [...up.filing]) {
    const b = up.data.batches.find(x => x.id === id);
    if (b && b.albums.some(a => a.state === "filing")) continue;
    up.filing.delete(id);
    const failed = b ? b.albums.filter(a => a.state === "failed").length : 0;
    showToast(failed ? `Added to the library. ${failed} album${failed === 1 ? "" : "s"} could not be added.` : "Added to the library. Match them any time from Match library.", failed > 0);
    loadReleases().then(() => loadMe());
  }
  if (!$("#uploadView").hidden && (busy || up.data.batches.length)) up.timer = setTimeout(upLoad, busy ? 2000 : 20000);
}
const upRows = () => up.data.batches.flatMap(b => b.albums.map(a => ({ b, a })));

function upEdits(a) {
  const sum = a.summary, fill = $("#upFill").checked, over = $("#upOver").checked, titles = $("#upTitles").checked;
  const fills = sum.changes.filter(c => c.kind === "fill"), diffs = sum.changes.filter(c => c.kind === "change");
  const parts = [`<span class="mtE">${a.matchFrom === "discogs" ? "Discogs" : "MusicBrainz"} ID</span>`];
  if (fill && fills.length) parts.push(`<span class="mtE" title="${esc(fills.map(c => `${c.key} = ${c.new}`).join("\n"))}">adds ${esc(fills.map(c => c.key.toLowerCase()).join(", "))}</span>`);
  if (diffs.length) parts.push(`<span class="mtE ${over ? "mtChg" : "mtKeep"}" title="${esc(diffs.map(c => `${c.key}: ${c.cur} > ${c.new}`).join("\n"))}">${over ? "changes" : "keeps the files'"} ${esc(diffs.map(c => c.key.toLowerCase()).join(", "))}</span>`);
  const nT = sum.titleChanges.length;
  if (nT && sum.localTracks === sum.remoteTracks) parts.push(`<span class="mtE ${titles ? "mtChg" : "mtKeep"}" title="${esc(sum.titleChanges.slice(0, 30).map(t => `${t[0]} > ${t[1]}`).join("\n"))}">${titles ? "renames" : "keeps the files'"} ${nT} track title${nT === 1 ? "" : "s"}</span>`);
  if (a.notFlac) parts.push(`<span class="mtE mtChg">${a.notFlac} file${a.notFlac === 1 ? "" : "s"} of a kind that can't be tagged</span>`);
  return parts.join("");
}

function upPaint() {
  const d = up.data, rows = upRows(), sending = up.sending;
  if (!$("#upSource").options.length) {
    $("#upSource").innerHTML = d.sources.map(s => `<option value="${esc(s)}">${esc(UP_SOURCE_NAMES[s] || s)}</option>`).join("") + `<option value=":new">New source…</option>`;
    $("#upSource").value = mySettings.uploadSource && d.sources.includes(mySettings.uploadSource) ? mySettings.uploadSource : d.sources[0];
    // What happens to tags on upload: keep the files' own (the default; albums
    // can be matched later from Match library) or match each album first.
    const want = mySettings.uploadTags || "none";
    $("#upFrom").value = want === "discogs" && !d.discogsReady ? "none" : want;
  }
  $("#upFrom").querySelector('[value="discogs"]').disabled = !d.discogsReady;
  $("#upPickDir").hidden = TOUCH_FIRST; // phones can't pick folders
  for (const id of ["#upPickDir", "#upPickFiles", "#upSource", "#upFrom"]) $(id).disabled = !!sending;
  const ready = rows.filter(r => r.a.state === "ready");
  $("#upSub").innerHTML = rows.length ? sepSpans([`${rows.length} album${rows.length === 1 ? "" : "s"} waiting`, ready.length < rows.length ? `${rows.length - ready.length} still being worked out` : ""].filter(Boolean)) : "";
  $("#upProg").hidden = !sending;
  if (sending) {
    $("#upProgBar").firstElementChild.style.width = `${sending.totalBytes ? Math.min(100, 100 * sending.bytes / sending.totalBytes) : 0}%`;
    $("#upProgText").textContent = sending.checking ? "Checking what the library already has" : `Sending ${sending.done + 1 > sending.total ? sending.total : sending.done + 1} of ${sending.total}: ${sending.name}`;
  }
  // forget ticks for rows that are gone or no longer ready
  const live = new Set(ready.map(r => upKey(r.b, r.a)));
  for (const set of [up.confirmed, up.asTagged]) for (const k of [...set]) if (!live.has(k)) set.delete(k);
  const nGo = up.confirmed.size + up.asTagged.size;
  const high = ready.filter(r => r.a.tier === "high" && !up.confirmed.has(upKey(r.b, r.a)) && !up.asTagged.has(upKey(r.b, r.a)));
  $("#upOpts").hidden = !ready.length;
  // albums that arrived but were never looked up, and ones whose lookup failed
  const waiting = rows.filter(r => r.a.state === "uploading" || r.a.state === "failed");
  const nFailed = waiting.filter(r => r.a.state === "failed").length;
  $("#upLookup").hidden = !waiting.length || !!sending;
  const asIs = $("#upFrom").value === "none";
  $("#upLookup").textContent = asIs ? `Add ${waiting.length} album${waiting.length === 1 ? "" : "s"} to the library`
    : nFailed === waiting.length ? `Try ${nFailed} failed lookup${nFailed === 1 ? "" : "s"} again` : `Look up ${waiting.length} album${waiting.length === 1 ? "" : "s"}`;
  $("#upConfirmHigh").hidden = !high.length;
  $("#upConfirmHigh").textContent = `Confirm ${high.length} high confidence`;
  $("#upCommit").textContent = nGo ? `Add ${nGo} to the library` : "Add to the library";
  $("#upCommit").disabled = !nGo;
  $("#upDrop").classList.toggle("small", rows.length > 0);

  $("#upFound").hidden = !up.found.length;
  $("#upFound").innerHTML = up.found.length ? `<div class="avVT">Already in the library</div>` + up.found.map(f => `<div class="upFoundRow">${icon("circle-check")}
      <span class="upFoundT">${esc(f.album)}</span><span class="mtMeta">${sepSpans([f.artist, "nothing was uploaded", "it is in your library"].filter(Boolean))}</span></div>`).join("") : "";
  $("#upList").innerHTML = rows.map(({ b, a }) => {
    const k = upKey(b, a), src = UP_SOURCE_NAMES[b.source] || b.source;
    const local = sepSpans([a.artist, a.year || "", a.tracks ? `${a.tracks} tracks` : `${a.files || ""} files`, a.totalMs ? fmtDur(a.totalMs) : "", `to ${src}`].filter(Boolean));
    const name = a.album || (a.key ? a.key.split("/").pop() : "Untitled");
    let body, acts = "";
    if (a.state === "filing") body = `<div class="mtMeta">Adding to the library</div><div class="upBusy"><span class="sk skLine" style="width:44%"></span></div>`;
    else if (a.state === "uploading") body = `<div class="mtMeta">${sepSpans([`${a.files} file${a.files === 1 ? "" : "s"} arrived`, fmtBytes(a.bytes), "not looked up yet"])}</div>`;
    else if (a.state === "analyzing") body = a.working
      ? `<div class="mtMeta">Looking it up</div><div class="upBusy"><span class="sk skLine" style="width:58%"></span><span class="sk skLine" style="width:36%"></span></div>`
      : `<div class="mtMeta">Waiting its turn to be looked up</div>`;
    else if (a.state === "failed") body = `<div class="mtFlags"><span>${icon("triangle-alert")}${esc(a.error || "Something went wrong")}</span></div>`;
    else if (a.dup) {
      // the library already has this exact audio: nothing to match or store
      body = `<div class="mtCT">Already in the library</div><div class="mtWhy"><span>identical audio</span><span>it will be added to your library</span></div>`;
    } else {
      const s = a.summary, c = s.cand, tagged = up.asTagged.has(k);
      body = tagged
        ? `<div class="mtCT">Filed with the files' own tags</div><div class="mtMeta">${sepSpans([a.album, a.artist, a.year || "", `${a.tracks} tracks`].filter(Boolean))}</div>
           <div class="mtFlags"><span>${icon("triangle-alert")}not linked to MusicBrainz or Discogs</span></div>`
        : (c ? `<a class="mtCT" href="${esc(c.url || "")}" target="_blank" rel="noreferrer">${esc(c.title)} ${icon("external-link")}</a>
            <div class="mtMeta">${sepSpans([c.artist, c.date, c.label, c.format, `${s.remoteTracks} tracks`].filter(Boolean))}</div>`
          : `<div class="mtMeta">Nothing found on ${a.matchFrom === "discogs" ? "Discogs" : "MusicBrainz"}</div>`)
          + (s.reasons.length ? `<div class="mtWhy">${sepSpans(s.reasons)}</div>` : "")
          + (s.flags.length ? `<div class="mtFlags">${s.flags.map(f => `<span>${icon("triangle-alert")}${esc(f)}</span>`).join("")}</div>` : "")
          + (c ? `<div class="mtEdits">${upEdits(a)}</div>` : "");
      acts = `<button class="act" data-do="search" title="Search by hand">${icon("search")}</button>
        <button class="act${tagged ? " on" : ""}" data-do="tagged" title="It isn't listed anywhere: use the files' own tags">${icon("tags")}</button>`;
    }
    const canTick = a.state === "ready" && (a.dup || a.summary.cand || up.asTagged.has(k));
    return `<div class="mtRow upRow${up.confirmed.has(k) || up.asTagged.has(k) ? " sel" : ""}" data-k="${k}">
      <input type="checkbox" class="mtCk" title="This is right" aria-label="This is right: ${esc(name)}" ${up.confirmed.has(k) || up.asTagged.has(k) ? "checked" : ""} ${canTick ? "" : "disabled"}>
      <div class="mtArt upArt">${icon("file-music")}</div>
      <div class="mtLocal"><div class="mtLT">${esc(name)}</div><div class="mtMeta">${local}</div></div>
      <div class="mtArrow">${icon("arrow-right")}</div>
      <div class="mtCand">${body}</div>
      <div class="mtScore">${a.state === "ready" && !a.dup && a.summary.cand && !up.asTagged.has(k) ? Math.round(a.score * 100) + "%" : ""}</div>
      <div class="mtActs">${acts}<button class="act" data-do="discard" title="Discard this upload">${icon("trash-2")}</button></div></div>`;
  }).join("");
}

// ---------- sending files ----------
// Albums are told apart by the folder each file came from.
function upGroup(list) {
  const groups = new Map();
  for (const { file, path } of list) {
    if (!UP_AUDIO.test(file.name) && !UP_ART.test(file.name)) continue;
    const dir = path.includes("/") ? path.slice(0, path.lastIndexOf("/")) : "";
    if (!groups.has(dir)) groups.set(dir, []);
    groups.get(dir).push(file);
  }
  for (const [k, files] of groups) if (!files.some(f => UP_AUDIO.test(f.name))) groups.delete(k); // a folder of only pictures
  return groups;
}
// The name the server stores a file under (it tidies whitespace and edges).
const upServerName = n => n.replace(/[\\/\u0000-\u001f]/g, " ").split(/\s+/).filter(Boolean).join(" ").replace(/^[. ]+|[. ]+$/g, "");
function upPut(batchId, album, file, onProgress) {
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest();
    x.open("PUT", `${API_BASE}/api/uploads/${batchId}/file?album=${encodeURIComponent(album)}&name=${encodeURIComponent(file.name)}`);
    x.setRequestHeader("Authorization", "Bearer " + authToken);
    // A connection can die without saying so, leaving the request hanging for
    // ever and the whole upload stuck behind it. If no bytes move for a minute
    // (or no answer comes two minutes after the last byte), give up on this
    // attempt so it is retried.
    let stall = 0;
    const arm = ms => { clearTimeout(stall); stall = setTimeout(() => { x.abort(); reject(new Error(`${file.name} could not be sent (the connection stalled)`)); }, ms); };
    arm(60000);
    x.upload.onprogress = e => { onProgress(e.loaded); arm(e.loaded >= e.total ? 120000 : 60000); };
    x.onloadend = () => clearTimeout(stall);
    x.onload = () => { if (x.status >= 200 && x.status < 300) resolve(); else { let m = `${file.name} was refused`; try { m = JSON.parse(x.responseText).error || m; } catch {} reject(new Error(m)); } };
    x.onerror = () => reject(new Error(`${file.name} could not be sent (connection lost)`));
    x.send(file);
  });
}
// The checksum of a FLAC file's audio, which every FLAC carries in its first 42
// bytes. Reading it costs nothing, so each album can be checked against the
// library before a single file is sent.
async function upFlacSig(file) {
  if (!/\.flac$/i.test(file.name)) return "";
  let b;
  try { b = new Uint8Array(await file.slice(0, 42).arrayBuffer()); } catch { return ""; }
  if (b.length < 42 || b[0] !== 0x66 || b[1] !== 0x4c || b[2] !== 0x61 || b[3] !== 0x43 || (b[4] & 0x7f) !== 0) return "";
  const hex = [...b.slice(26, 42)].map(x => x.toString(16).padStart(2, "0")).join("");
  return /^0+$/.test(hex) ? "" : hex;
}
// Drop from `groups` every album the library already holds track for track,
// and put those in the uploader's library instead. Anything that can't be
// checked this way (other formats, loose files) is simply sent; the server
// checks again on arrival.
async function upSkipKnown(groups) {
  const ask = [];
  for (const [key, files] of groups) {
    if (!key) continue; // loose files may be several albums
    const audio = files.filter(f => UP_AUDIO.test(f.name));
    const sigs = await Promise.all(audio.map(upFlacSig));
    if (sigs.length && sigs.every(Boolean)) ask.push({ key, sigs });
  }
  const found = [];
  for (let i = 0; i < ask.length; i += 150) {
    try { found.push(...(await meJSON("/api/uploads/check", "POST", { albums: ask.slice(i, i + 150) })).found); } catch { return; }
  }
  if (!found.length) return;
  try { await meJSON("/api/uploads/claim", "POST", { releases: found.map(f => f.releaseId) }); } catch { return; }
  for (const f of found) groups.delete(f.key);
  up.found.unshift(...found);
  loadMe();
}
async function upSend(list) {
  if (up.sending) return;
  const groups = upGroup(list);
  if (groups.size) {
    up.sending = { done: 0, total: 0, bytes: 0, totalBytes: 0, name: "", checking: true };
    upPaint();
    await upSkipKnown(groups);
    up.sending = null;
    if (!groups.size) { upPaint(); showToast(`Already in the library: ${up.found.length === 1 ? "that album was" : "those albums were"} added to yours without uploading.`); return; }
  }
  const files = [...groups.entries()].flatMap(([dir, fs]) => fs.map(f => ({ dir, f })));
  if (!files.length) { showToast("Nothing there the library can take (audio files, with their cover images)."); return; }
  setMySetting("uploadSource", $("#upSource").value);
  // An earlier upload that stopped part-way (same Source) is carried on: files
  // that already arrived whole are skipped instead of being sent again.
  let batch = (up.data ? up.data.batches : []).find(b => b.source === $("#upSource").value && b.albums.some(a => a.state === "uploading"));
  let skipped = 0;
  if (batch) {
    const have = new Map(batch.albums.filter(a => a.state === "uploading").map(a => [a.key, a.have || {}]));
    for (let i = files.length - 1; i >= 0; i--) {
      const h = have.get(files[i].dir);
      if (h && h[upServerName(files[i].f.name)] === files[i].f.size) { files.splice(i, 1); skipped++; }
    }
  } else {
    try { batch = await meJSON("/api/uploads", "POST", { source: $("#upSource").value }); } catch (e) { meFail(e); return; }
  }
  if (!files.length) {
    showToast(`All ${skipped} of those files had already arrived.`);
    await upAfterArrival(batch.id);
    return;
  }
  const totalBytes = files.reduce((n, x) => n + x.f.size, 0);
  up.sending = { done: 0, total: files.length, bytes: 0, totalBytes, name: "" };
  let sent = 0, failed = [];
  for (const { dir, f } of files) { // one at a time: a home upload link is the limit, not the server
    up.sending.name = f.name;
    upPaint();
    let ok = false;
    // A dropped connection or a server restart mid-file is retried for about a
    // minute before the file is given up on.
    for (let attempt = 0; attempt < 7 && !ok; attempt++) {
      try { await upPut(batch.id, dir, f, loaded => { up.sending.bytes = sent + loaded; upPaint(); }); ok = true; }
      catch (e) { if (attempt === 6 || /refused|not a kind/.test(e.message)) { failed.push(e.message); break; } await new Promise(r => setTimeout(r, Math.min(15000, 2000 * (attempt + 1)))); }
    }
    sent += f.size;
    up.sending.bytes = sent;
    up.sending.done++;
  }
  up.sending = null;
  if (failed.length) showToast(`${failed.length} file${failed.length === 1 ? "" : "s"} didn't make it: ${failed[0]} Choose the same folders again to send what is missing.`, true);
  await upAfterArrival(batch.id);
}
// Once the files are in: add them as they are, or look each album up first.
async function upAfterArrival(batchId) {
  const mode = $("#upFrom").value;
  if (mode === "none") up.filing.add(batchId);
  try { await meJSON(`/api/uploads/${batchId}/analyze`, "POST", { matchFrom: mode }); } catch (e) { up.filing.delete(batchId); meFail(e); }
  up.sig = "";
  upLoad();
}
$("#upPickDir").onclick = () => $("#upDirIn").click();
$("#upPickFiles").onclick = () => $("#upFileIn").click();
for (const id of ["#upDirIn", "#upFileIn"]) $(id).onchange = e => {
  const list = [...e.target.files].map(file => ({ file, path: file.webkitRelativePath || file.name }));
  e.target.value = "";
  upSend(list);
};
// Dropping folders: walk them.
async function upWalk(entry, prefix, out) {
  if (entry.isFile) { const file = await new Promise((res, rej) => entry.file(res, rej)); out.push({ file, path: prefix + file.name }); return; }
  if (!entry.isDirectory) return;
  const reader = entry.createReader();
  for (;;) {
    const batch = await new Promise((res, rej) => reader.readEntries(res, rej));
    if (!batch.length) break;
    for (const e of batch) await upWalk(e, prefix + entry.name + "/", out);
  }
}
{
  const view = $("#uploadView");
  let depth = 0;
  view.addEventListener("dragenter", e => { e.preventDefault(); depth++; view.classList.add("dropping"); });
  view.addEventListener("dragover", e => e.preventDefault());
  view.addEventListener("dragleave", () => { if (--depth <= 0) { depth = 0; view.classList.remove("dropping"); } });
  view.addEventListener("drop", async e => {
    e.preventDefault(); depth = 0; view.classList.remove("dropping");
    const entries = [...e.dataTransfer.items].map(i => i.webkitGetAsEntry && i.webkitGetAsEntry()).filter(Boolean);
    const out = [];
    for (const en of entries) { try { await upWalk(en, "", out); } catch {} }
    upSend(out);
  });
}

// An upload that stopped before its lookup began (the page was closed, the
// connection went) leaves albums waiting. Either send the rest by choosing the
// same folders again, or look up what is there.
$("#upLookup").onclick = async () => {
  for (const b of up.data.batches) {
    if (!b.albums.some(a => a.state === "uploading" || a.state === "failed")) continue;
    await upAfterArrival(b.id);
  }
};

// ---------- reviewing ----------
for (const id of ["#upFill", "#upOver", "#upTitles"]) $(id).onchange = upPaint;
$("#upFrom").onchange = e => { setMySetting("uploadTags", e.target.value); upPaint(); };
$("#upConfirmHigh").onclick = () => { for (const { b, a } of upRows()) if (a.state === "ready" && a.tier === "high" && !up.asTagged.has(upKey(b, a))) up.confirmed.add(upKey(b, a)); upPaint(); };
$("#upCommit").onclick = async () => {
  const btn = $("#upCommit");
  btn.disabled = true;
  showToast("Filing into the library", true);
  let added = 0, failed = [];
  for (const b of up.data.batches) {
    const pick = set => b.albums.filter(a => set.has(upKey(b, a))).map(a => a.n);
    const match = pick(up.confirmed), asTagged = pick(up.asTagged);
    if (!match.length && !asTagged.length) continue;
    try {
      const r = await meJSON(`/api/uploads/${b.id}/commit`, "POST", { match, asTagged, fill: $("#upFill").checked, overwrite: $("#upOver").checked, titles: $("#upTitles").checked });
      added += r.added.length; failed.push(...r.failed);
    } catch (e) { failed.push({ error: e.message }); }
  }
  up.confirmed.clear(); up.asTagged.clear();
  showToast(failed.length ? `Added ${added}. ${failed.length} could not be filed: ${failed[0].error}` : `Added ${added} album${added === 1 ? "" : "s"} to the library.`, failed.length > 0);
  await loadReleases();
  loadMe(); // they are owned by the uploader, so they are in "my library"
  upLoad();
};
$("#upList").addEventListener("click", async e => {
  const row = e.target.closest(".upRow");
  if (!row) return;
  const k = row.dataset.k, [bid, n] = k.split("/");
  if (e.target.classList.contains("mtCk")) {
    if (up.asTagged.has(k)) { if (!e.target.checked) up.asTagged.delete(k); }
    else if (e.target.checked) up.confirmed.add(k); else up.confirmed.delete(k);
    upPaint();
    return;
  }
  const b = e.target.closest("[data-do]");
  if (!b) return;
  if (b.dataset.do === "discard") {
    try { await meJSON(`/api/uploads/${bid}/albums/${n}`, "DELETE"); } catch (err) { meFail(err); }
    upLoad();
  } else if (b.dataset.do === "tagged") {
    if (up.asTagged.has(k)) up.asTagged.delete(k); else { up.asTagged.add(k); up.confirmed.delete(k); }
    upPaint();
  } else if (b.dataset.do === "search") upSearchDialog(bid, Number(n));
});

// Pick the release by hand when the lookup found the wrong one, or nothing.
function upSearchDialog(bid, n) {
  const a = up.data.batches.find(b => b.id === bid).albums.find(x => x.n === n);
  openModal(`<div class="mhead"><h3>Find the release <span class="mhSub">${esc(a.album || "")}</span></h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody"><form class="artSearch" id="usForm">
      <select id="usSource"><option value="mb">MusicBrainz</option><option value="discogs" ${up.data.discogsReady ? "" : "disabled"}>Discogs</option></select>
      <input id="usAlbum" placeholder="Album" value="${esc(a.album || "")}"><input id="usArtist" placeholder="Artist" value="${esc(a.artist || "")}">
      <input id="usCode" placeholder="UPC / cat#"><button class="act">Search</button></form>
      <div id="usList"></div></div>`);
  $("#mClose").onclick = closeModal;
  $("#usSource").value = a.matchFrom || ($("#upFrom").value === "discogs" ? "discogs" : "mb");
  const run = async () => {
    const box = $("#usList");
    box.innerHTML = skelRows(5);
    const code = $("#usCode").value.trim(), p = new URLSearchParams({ source: $("#usSource").value, album: $("#usAlbum").value, artist: $("#usArtist").value });
    if (code) p.set(/^\d{8,}$/.test(code) ? "barcode" : "catno", code);
    let cands;
    try { cands = await meJSON(`/api/uploads/${bid}/albums/${n}/search?${p}`); } catch (e) { box.textContent = e.message; return; }
    box.innerHTML = cands.length ? cands.map((c, i) => `<button class="usRow" data-i="${i}"><span class="usT">${esc(c.title)}</span>
      <span class="mtMeta">${sepSpans([c.artist, c.date, c.country, c.label, c.catno, c.format, c.tracks ? `${c.tracks} tracks` : ""].filter(Boolean))}</span></button>`).join("") : `<div class="plEmpty">Nothing found.</div>`;
    box.onclick = async e => {
      const r = e.target.closest(".usRow");
      if (!r) return;
      const c = cands[Number(r.dataset.i)];
      box.innerHTML = skelRows(3);
      try { await meJSON(`/api/uploads/${bid}/albums/${n}/choose`, "POST", { source: c.source, id: c.id }); } catch (err) { meFail(err); }
      closeModal();
      up.asTagged.delete(`${bid}/${n}`); up.confirmed.delete(`${bid}/${n}`);
      upLoad();
    };
  };
  $("#usForm").onsubmit = e => { e.preventDefault(); run(); };
  run();
}

// "New source…" at the end of the list makes one and selects it.
{
  let last = "";
  $("#upSource").addEventListener("focus", () => { last = $("#upSource").value; });
  $("#upSource").addEventListener("change", async () => {
    const sel = $("#upSource");
    if (sel.value !== ":new") { last = sel.value; return; }
    const name = await createSource();
    if (name && up.data && !up.data.sources.includes(name)) up.data.sources.push(name);
    sel.innerHTML = ""; // (filled again from the list, with the new one in it)
    if (name) setMySetting("uploadSource", name); else if (last) setMySetting("uploadSource", last);
    upPaint();
  });
}
