"use strict";
// Match library: look every unlinked album up on MusicBrainz or Discogs and
// review the proposals in bulk. Loaded after userdata.js; shares its globals.

const mt = { source: "mb", tab: "high", data: null, sel: new Set(), timer: 0 };
const MT_TABS = [["high", "High confidence"], ["review", "Needs review"], ["none", "No match"], ["applied", "Applied"], ["rejected", "Rejected"]];
const mtBucket = it => it.status === "applied" ? "applied" : it.status === "rejected" ? "rejected" : it.tier;
const mtSourceName = () => mt.source === "discogs" ? "Discogs" : "MusicBrainz";

$("#matchBtn").onclick = () => { closeMenus(); go("match"); };
$("#mtClose").onclick = () => go(tabRoute());
function hideMatch() {
  if ($("#matchView").hidden) return;
  $("#matchView").hidden = true;
  clearTimeout(mt.timer);
  updateCrumbs();
}
async function showMatch() {
  if (!can("library")) throw new Error("not allowed");
  $("#matchView").hidden = false;
  updateCrumbs();
  if (!mt.data) $("#mtList").innerHTML = skelRows(8);
  await mtLoad(true);
}
async function mtLoad(first) {
  clearTimeout(mt.timer);
  let d;
  try { d = await meJSON(`/api/automatch?source=${mt.source}`); } catch (e) { meFail(e); return; }
  const wasRunning = mt.data && mt.data.job.running;
  mt.data = d;
  if (first) { // open on the tab with work in it
    const n = t => d.items.filter(it => mtBucket(it) === t).length;
    mt.tab = n("high") ? "high" : n("review") ? "review" : mt.tab;
  }
  mtPaint();
  if (d.job.running && !$("#matchView").hidden) mt.timer = setTimeout(() => mtLoad(false), d.job.stopping ? 700 : 2500);
  else if (wasRunning && !d.job.running && d.job.error) showToast(`Some lookups failed and will be retried next time (${d.job.error}).`);
}
const mtShown = () => mt.data.items.filter(it => mtBucket(it) === mt.tab);

// What applying one proposal would write, given the options ticked.
function mtEdits(sum) {
  const fill = $("#mtFill").checked, over = $("#mtOver").checked, titles = $("#mtTitles").checked;
  const fills = sum.changes.filter(c => c.kind === "fill"), diffs = sum.changes.filter(c => c.kind === "change");
  const parts = [`<span class="mtE">${mt.source === "discogs" ? "Discogs" : "MusicBrainz"} ID</span>`];
  if (fill && fills.length) parts.push(`<span class="mtE" title="${esc(fills.map(c => `${c.key} = ${c.new}`).join("\n"))}">adds ${esc(fills.map(c => c.key.toLowerCase()).join(", "))}</span>`);
  if (diffs.length) parts.push(`<span class="mtE ${over ? "mtChg" : "mtKeep"}" title="${esc(diffs.map(c => `${c.key}: ${c.cur} > ${c.new}`).join("\n"))}">${over ? "changes" : "keeps your"} ${esc(diffs.map(c => c.key.toLowerCase()).join(", "))}</span>`);
  const nT = sum.titleChanges.length;
  if (nT && sum.localTracks === sum.remoteTracks) parts.push(`<span class="mtE ${titles ? "mtChg" : "mtKeep"}" title="${esc(sum.titleChanges.slice(0, 30).map(t => `${t[0]} > ${t[1]}`).join("\n"))}">${titles ? "renames" : "keeps your"} ${nT} track title${nT === 1 ? "" : "s"}</span>`);
  return parts.join("");
}

function mtPaint() {
  const d = mt.data, job = d.job;
  $("#mtSource").value = mt.source;
  $("#mtSource").querySelector('[value="discogs"]').disabled = !d.discogsReady;
  const looked = d.items.length, left = Math.max(0, d.unlinked - d.items.filter(it => it.status !== "applied").length);
  $("#mtSub").innerHTML = sepSpans([`${d.albums.toLocaleString()} albums`, `${d.unlinked.toLocaleString()} not linked to ${mtSourceName()}`, looked ? `${looked.toLocaleString()} looked up` : ""].filter(Boolean));
  const mine = job.running && job.source === mt.source;
  $("#mtGo").textContent = job.stopping ? "Stopping" : job.running ? "Stop" : left ? `Look up ${left.toLocaleString()} album${left === 1 ? "" : "s"}` : "Nothing left to look up";
  $("#mtGo").disabled = job.stopping || (!job.running && !left);
  $("#mtGo").classList.toggle("primary", !job.running);
  $("#mtGo").classList.toggle("act", job.running);
  $("#mtProg").textContent = job.running ? `${job.done} of ${job.total}${job.current ? `: ${job.current}` : ""}${mine ? "" : ` (${job.source === "discogs" ? "Discogs" : "MusicBrainz"})`}` : "";
  $("#mtProg").classList.toggle("busy", job.running);

  const counts = Object.fromEntries(MT_TABS.map(([k]) => [k, 0]));
  for (const it of d.items) counts[mtBucket(it)]++;
  $("#mtTabs").innerHTML = MT_TABS.map(([k, l]) => `<button role="tab" aria-selected="${mt.tab === k}" class="${mt.tab === k ? "on" : ""}" data-tab="${k}" ${counts[k] ? "" : "disabled"}>${l}<span class="mtN">${counts[k]}</span></button>`).join("");

  const shown = mtShown(), actionable = mt.tab === "high" || mt.tab === "review";
  for (const id of [...mt.sel]) if (!shown.some(it => it.release.id === id)) mt.sel.delete(id);
  $("#mtOpts").hidden = !shown.length || mt.tab === "applied";
  $("#mtOpts").classList.toggle("rejecting", !actionable);
  const nSel = mt.sel.size;
  $("#mtAll").checked = !!shown.length && nSel === shown.length;
  $("#mtAll").indeterminate = nSel > 0 && nSel < shown.length;
  $("#mtAllLbl").textContent = nSel ? `${nSel} selected` : "Select all";
  $("#mtApply").hidden = !actionable;
  $("#mtApply").textContent = nSel ? `Apply ${nSel}` : `Apply all ${shown.length}`;
  $("#mtReject").textContent = mt.tab === "rejected" ? (nSel ? `Restore ${nSel}` : "Restore all") : (nSel ? `Reject ${nSel}` : "Reject");
  $("#mtReject").disabled = mt.tab !== "rejected" && !nSel;

  $("#mtList").innerHTML = shown.length ? shown.map(it => {
    const r = it.release, s = it.summary, c = s.cand;
    const local = sepSpans([r.albumArtist, r.year || "", `${s.localTracks} tracks`, s.bandcamp ? "Bandcamp" : r.source].filter(Boolean));
    const cand = c ? `<a class="mtCT" href="${esc(c.url || "")}" target="_blank" rel="noreferrer">${esc(c.title)} ${icon("external-link")}</a>
        <div class="mtMeta">${sepSpans([c.artist, c.date, c.label, c.format, `${s.remoteTracks} tracks`].filter(Boolean))}</div>` : `<div class="mtMeta">Nothing found</div>`;
    return `<div class="mtRow${mt.sel.has(r.id) ? " sel" : ""}" data-id="${r.id}">
      <input type="checkbox" class="mtCk" aria-label="Select ${esc(r.album)}" ${mt.sel.has(r.id) ? "checked" : ""} ${mt.tab === "applied" ? "disabled" : ""}>
      ${r.hasArt ? `<img class="mtArt" src="${artURL(r.id, 48)}" alt="" loading="lazy">` : `<div class="mtArt"></div>`}
      <div class="mtLocal"><button class="mtLT" data-open="${r.id}">${esc(r.album)}</button><div class="mtMeta">${local}</div></div>
      <div class="mtArrow">${icon("arrow-right")}</div>
      <div class="mtCand">${cand}
        ${s.reasons.length ? `<div class="mtWhy">${sepSpans(s.reasons)}</div>` : ""}
        ${s.flags.length ? `<div class="mtFlags">${s.flags.map(f => `<span>${icon("triangle-alert")}${esc(f)}</span>`).join("")}</div>` : ""}
        ${c && it.status !== "applied" ? `<div class="mtEdits">${mtEdits(s)}</div>` : ""}</div>
      <div class="mtScore" title="how closely it matches">${c ? Math.round(it.score * 100) + "%" : ""}</div>
      <div class="mtActs">
        ${actionable && c ? `<button class="act" data-do="apply" title="Apply this match">${icon("check")}</button>` : ""}
        ${mt.tab === "rejected" ? `<button class="act" data-do="restore" title="Put back for review">${icon("undo-2")}</button>` : mt.tab !== "applied" && c ? `<button class="act" data-do="reject" title="Not this">${icon("x")}</button>` : ""}
        ${mt.tab !== "applied" ? `<button class="act" data-do="other" title="Search by hand">${icon("search")}</button>` : ""}
      </div></div>`;
  }).join("") : `<div class="plEmpty">${looked ? "Nothing in this list." : `Look the library up on ${mtSourceName()} to get proposals. Nothing is written until you apply one.`}</div>`;
}

async function mtApply(ids) {
  if (!ids.length) return;
  const b = $("#mtApply");
  b.disabled = true;
  showToast(`Writing ${ids.length} album${ids.length === 1 ? "" : "s"}`, true);
  try {
    const r = await meJSON("/api/automatch/apply", "POST", { source: mt.source, releases: ids, fill: $("#mtFill").checked, overwrite: $("#mtOver").checked, titles: $("#mtTitles").checked });
    showToast(`Linked ${r.applied} album${r.applied === 1 ? "" : "s"} to ${mtSourceName()}.${r.skipped.length ? ` ${r.skipped.length} skipped (not FLAC).` : ""} Each change can be reverted from the album's History.`);
  } catch (e) { meFail(e); }
  b.disabled = false;
  mt.sel.clear();
  await loadReleases(); // ids may have changed with the rescan
  mtLoad(false);
}
async function mtReject(ids, undo) {
  if (!ids.length) return;
  try { await meJSON("/api/automatch/reject", "POST", { source: mt.source, releases: ids, undo: !!undo }); } catch (e) { meFail(e); }
  mt.sel.clear();
  mtLoad(false);
}

$("#mtSource").onchange = e => { mt.source = e.target.value; mt.sel.clear(); mt.data = null; $("#mtList").innerHTML = skelRows(8); mtLoad(true); };
$("#mtGo").onclick = async () => {
  const stop = mt.data.job.running;
  // show the press at once; the list catches up on the next refresh
  if (stop) { mt.data.job.stopping = true; mtPaint(); }
  try { await meJSON(stop ? "/api/automatch/stop" : "/api/automatch/start", "POST", { source: mt.source }); } catch (e) { meFail(e); }
  mtLoad(false);
  if (stop) setTimeout(() => mtLoad(false), 1500);
};
$("#mtTabs").onclick = e => { const b = e.target.closest("button[data-tab]"); if (b && !b.disabled) { mt.tab = b.dataset.tab; mt.sel.clear(); mtPaint(); } };
$("#mtAll").onchange = e => { mt.sel = new Set(e.target.checked ? mtShown().map(it => it.release.id) : []); mtPaint(); };
for (const id of ["#mtFill", "#mtOver", "#mtTitles"]) $(id).onchange = mtPaint;
$("#mtApply").onclick = () => mtApply(mt.sel.size ? [...mt.sel] : mtShown().filter(it => it.summary.cand).map(it => it.release.id));
$("#mtReject").onclick = () => {
  const all = mtShown().map(it => it.release.id);
  if (mt.tab === "rejected") mtReject(mt.sel.size ? [...mt.sel] : all, true); else mtReject([...mt.sel]);
};
$("#mtList").addEventListener("click", e => {
  const row = e.target.closest(".mtRow");
  if (!row) return;
  const id = Number(row.dataset.id);
  if (e.target.classList.contains("mtCk")) { if (e.target.checked) mt.sel.add(id); else mt.sel.delete(id); mtPaint(); return; }
  if (e.target.closest("[data-open]")) { openAlbumView(id); return; }
  const b = e.target.closest("[data-do]");
  if (!b) return;
  if (b.dataset.do === "apply") mtApply([id]);
  else if (b.dataset.do === "reject") mtReject([id]);
  else if (b.dataset.do === "restore") mtReject([id], true);
  else if (b.dataset.do === "other") openMatchModal(id);
});
