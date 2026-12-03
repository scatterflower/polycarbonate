"use strict";
// Listening parties: several people hear the same queue at the same moment.
// Loaded after app.js and userdata.js; shares their globals.
//
// The server keeps the party's queue and its clock (which entry, playing or
// not, and the position at a known instant of its own time). This file keeps
// an event stream open to it, works out where the party is right now on the
// server's clock, and steers the player there. While a party is on, the
// queue and the transport are the party's: app.js hands every request to
// change them to the functions here, which pass it on to the server (or say
// that only the host can); nothing changes locally until the party says so.

// ---------- the server's clock ----------
// Positions are given against the server's time, so this device needs to know
// how far its own clock is from it. Several quick round trips; the fastest one
// is the least skewed by the network.
const partyClock = { offset: 0, rtt: Infinity };
async function partyClockSync(rounds) {
  for (let i = 0; i < (rounds || 5); i++) {
    const t0 = performance.now(), wall = Date.now();
    try {
      const d = await (await fetch("/api/ping", { cache: "no-store" })).json();
      const rtt = performance.now() - t0;
      if (d && d.now && rtt < partyClock.rtt) { partyClock.rtt = rtt; partyClock.offset = d.now - (wall + rtt / 2); }
    } catch {}
  }
}
const partyNow = () => Date.now() + partyClock.offset;

// ---------- talking to the server ----------
async function partyFetch(path, method, body, key) {
  const headers = { "Content-Type": "application/json" };
  const k = key || (party && party.key);
  if (k) headers["X-Party-Key"] = k;
  const r = await fetch(`/api/parties${path}`, { method: method || "GET", headers, body: method && method !== "GET" ? JSON.stringify(body || {}) : undefined });
  if (!r.ok) {
    let m = "That didn't work.";
    try { m = (await r.json()).error || m; } catch {}
    const e = new Error(m[0].toUpperCase() + m.slice(1) + (/[.!?]$/.test(m) ? "" : "."));
    e.status = r.status;
    throw e;
  }
  return r.json();
}
const partyCan = () => !!(party && party.state && (party.state.control === "all" || party.state.members.some(m => m.id === party.me && m.host)));
const partyHost = () => !!(party && party.state && party.state.members.some(m => m.id === party.me && m.host));
const PARTY_HOST_ONLY = "Only the host steers this party.";

// Ask the party to do something (see controlParty in party.go).
async function partyOp(body, quiet) {
  if (!partyOn()) return;
  if (!partyCan()) { if (!quiet) showToast(PARTY_HOST_ONLY); return; }
  try { await partyFetch(`/${party.id}/control`, "POST", body); }
  catch (e) { if (!quiet) showToast(e.status === 403 ? PARTY_HOST_ONLY : e.message); }
}
const partyTids = entries => entries.filter(e => e.kind === "lib" && e.tid != null).map(e => e.tid);
function partySetQueue(entries, index) {
  const tids = partyTids(entries);
  if (!tids.length) { showToast("Only tracks from the library can go into a party."); return; }
  const at = entries[index] && entries[index].kind === "lib" ? partyTids(entries.slice(0, index)).length : 0;
  partyOp({ op: "set", tracks: tids, index: at });
}
function partyAdd(entries, next) {
  const tids = partyTids(entries);
  if (!tids.length) { showToast("Only tracks from the library can go into a party."); return; }
  partyOp({ op: "add", tracks: tids, next: !!next });
}
// Play / pause. Someone who steers does it for everyone. Someone who doesn't
// can still step out (stop their own sound) and step back in to where the
// party has got to.
function partyToggle() {
  const p = party, st = p.state;
  if (!st) return;
  T.asked = Date.now();
  if (p.localPaused) {
    p.localPaused = false;
    if (!st.playing && partyCan()) partyOp({ op: "play" });
    else if (!st.playing) showToast("The party is paused.");
    partyApply();
    return;
  }
  if (partyCan()) {
    if (st.playing) partyOp({ op: "pause", posMs: Math.round(Math.max(0, seekBase + (audio.currentTime || 0)) * 1000) });
    else partyOp({ op: "play" });
    return;
  }
  if (st.playing) { p.localPaused = true; partyApply(); }
  else showToast("The party is paused.");
}
// A pause from outside the page (the lock screen, a headset button).
function partyPause() {
  if (partyCan()) partyOp({ op: "pause", posMs: Math.round(Math.max(0, seekBase + (audio.currentTime || 0)) * 1000) });
  else { party.localPaused = true; partyApply(); }
}
function partySeek(target) {
  if (partyCan()) partyOp({ op: "seek", posMs: Math.round(target * 1000) });
  else { showToast(PARTY_HOST_ONLY); const d = curTrackDur(); if (d) paintSeek(Math.min(1, T.pos / d)); }
}

// ---------- following the party ----------
function partyEntry(x) {
  return { kind: "lib", ...x, art: x.hasArt ? artURL(x.releaseId, 64) : "", artFallbacks: [] };
}
// How far this player may be from the party before it is moved. A seek is
// heard, so small differences are left alone; the phone's own player is slower
// to land a seek, so it is given more room.
const partyTol = () => (nativeOut.on ? 0.5 : 0.35);

// Start the sound `lead` seconds from now (the party's changes take effect a
// moment ahead, so everyone has the stream ready and starts together).
function partyStart(lead) {
  const p = party;
  clearTimeout(p.startTimer);
  p.startTimer = 0;
  setState("loading");
  if (lead > 0.05) p.startTimer = setTimeout(() => { p.startTimer = 0; if (partyOn() && party === p && T.want) tryPlay(); }, lead * 1000);
  else tryPlay();
}

// Bring the player to where the party is. Called on every word from the
// server and every couple of seconds in between.
function partyApply() {
  const p = party;
  if (!p || !p.live || !p.state) return;
  const st = p.state;
  p.applying = true;
  try {
    if (p.qApplied !== p.qrev) {
      const keep = cur();
      Q = p.entries.map(partyEntry);
      queueOrig = null;
      pending = null;
      p.qApplied = p.qrev;
      // The same track still current: it plays on, undisturbed.
      if (keep && Q[st.index] && keep.kind === "lib" && keep.tid === Q[st.index].tid && audio.src) { Q[st.index] = keep; qIndex = st.index; }
      else qIndex = -2;
      renderQueuePanel();
    }
    const e = Q[st.index];
    if (!e) { // nothing in the party to play
      clearTimeout(p.startTimer); p.startTimer = 0;
      if (qIndex !== -1 || audio.src) { stopPlayback(); qIndex = -1; renderQueuePanel(); }
      return;
    }
    const want = st.playing && !p.localPaused;
    const lead = st.playing ? (st.at - partyNow()) / 1000 : 0; // > 0: it has not started yet
    const dur = (e.durationMs || 0) / 1000;
    let target = lead > 0 || !st.playing ? st.posMs / 1000 : (st.posMs + (partyNow() - st.at)) / 1000;
    if (dur && target > dur - 0.3) {
      if (st.playing) return; // at its very end: the party is about to move on, and will say so
      target = Math.max(0, dur - 0.3);
    }
    const local = seekBase + (T.state === "playing" ? audio.now : audio.currentTime || 0);

    if (qIndex !== st.index) {
      // Tracks follow one another without a gap on each device, and no two
      // devices reach the end at quite the same instant. One that has just
      // moved on by itself, or is about to, is where it should be.
      if (want && T.want && !p.startTimer) {
        if (qIndex === st.index + 1 && dur && dur - target < 3) return;
        if (qIndex === st.index - 1 && target < 3 && T.state === "playing" && curTrackDur() - local < 3) return;
      }
      qIndex = st.index;
      clearTimeout(T.timer);
      pending = null;
      resumeAt = 0;
      T.attempt = 0;
      T.started = Date.now();
      T.want = want;
      T.pausedAt = want ? 0 : Date.now();
      audioEls.forEach(d => { d.loop = false; });
      loadAt(target);
      if (want) partyStart(lead);
      else { clearTimeout(p.startTimer); p.startTimer = 0; setState("paused"); }
      refreshPlayingUI();
      const d = curTrackDur();
      if (d) paintSeek(Math.min(1, target / d));
      p.fixedAt = Date.now();
      p.fixSeen = true;
      return;
    }
    if (!want) {
      clearTimeout(p.startTimer); p.startTimer = 0;
      if (T.want || T.state === "loading") {
        T.want = false;
        T.pausedAt = T.pausedAt || Date.now();
        clearTimeout(T.timer);
        try { audio.pause(); } catch {}
        setState("paused");
      }
      // Paused by the party (not just stepped out of): sit where it sits.
      if (!st.playing && audio.src && !audio.error && Math.abs(local - target) > 0.3) {
        audio.currentTime = target;
        T.pos = target;
        if (dur) paintSeek(Math.min(1, target / dur));
      }
      return;
    }
    if (!T.want) { // the party is playing and this player is not: join in
      T.want = true;
      T.attempt = 0;
      T.moved = Date.now();
      T.started = 0;
      hideToast();
      if (audio.src && !audio.error && T.state !== "failed") { if (Math.abs(local - target) > 0.2) audio.currentTime = target; }
      else loadAt(target);
      partyStart(lead);
      p.fixedAt = Date.now();
      p.fixSeen = true;
      return;
    }
    if (lead > 0.05) {
      // Playing, and the party has jumped elsewhere in the track: go there,
      // hold, and start with everyone else.
      if (!p.startTimer || Math.abs(local - target) > 0.2) {
        T.loading = true; // (the pause is ours)
        try { audio.pause(); } catch {}
        audio.currentTime = target;
        T.pos = target;
        if (dur) paintSeek(Math.min(1, target / dur));
        partyStart(lead);
        p.fixedAt = Date.now();
        p.fixSeen = true;
      }
      return;
    }
    if (T.state !== "playing" || p.startTimer) return; // still getting going
    const drift = local - target;
    const since = Date.now() - p.fixedAt;
    // What a correction left behind says how long this player takes to land a
    // seek: aim that much further on next time.
    if (!p.fixSeen && since > 1500) {
      p.fixSeen = true;
      if (Math.abs(drift) < 2) p.lag = Math.max(0, Math.min(1.5, p.lag - drift * 0.7));
    }
    if (Math.abs(drift) > partyTol() && since > 4000 && (!dur || dur - target > 2)) {
      audio.currentTime = target + p.lag;
      p.fixedAt = Date.now();
      p.fixSeen = false;
    }
  } finally { p.applying = false; }
}

function partyOnState(st) {
  const p = party;
  if (!p) return;
  const before = p.state;
  p.state = st;
  // Someone new: say so (once the first list is in).
  if (before && p.seenFirst) {
    const had = new Set(before.members.map(m => m.id));
    const came = st.members.filter(m => !had.has(m.id) && m.id !== p.me);
    if (came.length === 1) showToast(`${came[0].name} joined the party.`);
    else if (came.length > 1) showToast(`${came.length} people joined the party.`);
  }
  p.seenFirst = true;
  // Still on the list? (The host may have closed the party to this account.)
  partyApply();
  partyPaint();
  if (PARTY_GUEST) partyGuestView();
}

function partyConnect() {
  const p = party;
  if (!p || !p.live) return;
  if (p.es) { try { p.es.close(); } catch {} }
  const q = p.key ? `key=${encodeURIComponent(p.key)}` : tokQ();
  const es = new EventSource(api(`/api/parties/${p.id}/events?${q}`));
  p.es = es;
  es.addEventListener("queue", ev => { if (party !== p) return; const d = JSON.parse(ev.data); p.entries = d.entries || []; p.qrev = d.qrev; });
  es.addEventListener("state", ev => { if (party === p) partyOnState(JSON.parse(ev.data)); });
  es.addEventListener("end", () => { if (party === p) partyOver("The party has ended."); });
  es.onerror = () => {
    if (party !== p || !p.live || es.readyState !== 2) return; // (still trying by itself)
    // Refused rather than dropped: the party is over, or this listener has
    // been forgotten (a long time away). Find out which.
    clearTimeout(p.retry);
    p.retry = setTimeout(async () => {
      if (party !== p || !p.live) return;
      try {
        const r = await partyFetch(`/${p.id}/join`, "POST", { name: p.name });
        if (r.key) p.key = r.key;
        p.me = r.me;
        partyConnect();
      } catch (e) {
        if (e.status === 404) partyOver("The party has ended.");
        else p.retry = setTimeout(() => { if (party === p && p.live) partyConnect(); }, 4000);
      }
    }, 1500);
  };
}
setInterval(() => { if (partyOn()) partyApply(); }, 2000);
setInterval(() => { if (partyOn() && !document.hidden) partyClockSync(2); }, 5 * 60 * 1000);
document.addEventListener("visibilitychange", () => { if (!document.hidden && partyOn()) { partyClockSync(2).then(partyApply); } });

// ---------- coming and going ----------
async function partyJoin(id, guestName) {
  if (partyOn()) { if (party.id === id) return; await partyLeave(true); }
  await partyClockSync();
  const r = await partyFetch(`/${id}/join`, "POST", { name: guestName || "" });
  // What was playing here waits until the party is left.
  const stash = { Q, qIndex, queueOrig, pos: T.pos || 0 };
  const same = cur() && cur().kind === "lib" && r.state && r.state.members.some(m => m.id === r.me && m.host);
  if (!same) { // (a host's own queue is the party's: it plays straight on)
    T.loading = true;
    audioEls.forEach(d => { try { d.pause(); } catch {} });
    T.loading = false;
    T.want = false;
    setState("paused");
  }
  party = {
    id, key: r.key || "", me: r.me, name: r.name, guest: !!r.guest, state: null, entries: [], qrev: 0, qApplied: -1,
    live: true, localPaused: false, applying: false, stash, mine: !!same, es: null, startTimer: 0, retry: 0,
    fixedAt: 0, fixSeen: true, lag: 0, seenFirst: false,
  };
  document.body.classList.add("inParty");
  hideToast(); // (an invitation to this very party, say)
  partyConnect();
  partyPaint();
}

// Put the player back as it was before the party.
function partyRestore(p) {
  clearTimeout(p.startTimer);
  clearTimeout(p.retry);
  if (p.es) { try { p.es.close(); } catch {} }
  p.live = false;
  party = null;
  document.body.classList.remove("inParty", "partyListen");
  // The host's queue was the party's all along: it stays, and plays on.
  if (p.mine && cur()) { queueOrig = null; pending = null; renderQueuePanel(); partyPaint(); prepareNext(); return; }
  T.loading = true;
  audioEls.forEach(d => { try { d.pause(); } catch {} d.unload(); });
  T.loading = false;
  clearTimeout(T.timer);
  pending = null;
  T.want = false;
  ({ Q, qIndex, queueOrig } = p.stash);
  if (cur()) {
    T.pos = resumeAt = p.stash.pos;
    T.state = "paused";
    refreshPlayingUI();
    const d = curTrackDur();
    paintSeek(d ? Math.min(1, T.pos / d) : 0);
  } else {
    Q = []; qIndex = -1;
    stopPlayback();
    if (!$("#npView").hidden && !SHARE) go(underRoute || tabRoute());
  }
  renderQueuePanel();
  partyPaint();
}
async function partyLeave(quiet) {
  const p = party;
  if (!p) return;
  try { await partyFetch(`/${p.id}/leave`, "POST", {}); } catch {}
  if (party !== p) return;
  partyRestore(p);
  if (PARTY_GUEST) partyGate("left");
  else if (!quiet) showToast("You left the party.");
}
function partyOver(msg) {
  const p = party;
  if (!p) return;
  partyRestore(p);
  if (!modal.hidden && $("#partyDlg")) closeModal();
  if (PARTY_GUEST) partyGate("over");
  else showToast(msg);
}
addEventListener("pagehide", () => {
  // Closing the page is leaving. (Told as the page goes, so no waiting.)
  if (!partyOn()) return;
  const headers = { "Content-Type": "application/json" };
  if (party.key) headers["X-Party-Key"] = party.key; else headers.Authorization = "Bearer " + authToken;
  try { _fetch(api(`/api/parties/${party.id}/leave`), { method: "POST", headers, body: "{}", keepalive: true }); } catch {}
});

// ---------- what shows ----------
const partyLink = id => (IS_APP ? API_BASE + "/" : location.origin + location.pathname) + `#party/${id}`;
function partyPaint() {
  const on = partyOn();
  document.body.classList.toggle("partyListen", on && !!party.state && !partyCan());
  const n = on && party.state ? party.state.members.length : 0;
  for (const id of ["#partyBtn", "#npPartyBtn"]) {
    const b = $(id);
    b.hidden = !on;
    b.querySelector(".partyN").textContent = n > 1 ? String(n) : "";
    b.title = on && party.state ? `${party.state.name} (${n} listening)` : "Listening party";
  }
  if (on && !modal.hidden && $("#partyDlg")) partyDialogBody();
  if (typeof paintModeBtns === "function") paintModeBtns();
}

// The dialog: start a party or join one; in one, who is there and its settings.
let partyList = [];
async function openPartyDialog() {
  closeMenus();
  openModal(`<div class="mhead"><h3>Listening party</h3><button id="mClose">${icon("x")}</button></div><div class="mbody" id="partyDlg"></div>`);
  $("#mClose").onclick = closeModal;
  if (!partyOn()) { try { partyList = await partyFetch("", "GET"); } catch { partyList = []; } }
  if ($("#partyDlg")) partyDialogBody();
}
function partyDialogBody() {
  const box = $("#partyDlg");
  if (!box) return;
  if (partyOn() && party.state) { partyInBody(box); return; }
  const mayLink = can("library");
  box.innerHTML =
    (partyList.length ? `<div class="partyList">${partyList.map(p => `<div class="partyRow">
        <div class="partyRowT"><div class="partyName">${esc(p.name)}</div><div class="partySub">${sepSpans([esc(p.host), `${p.members} listening`, p.title ? esc(p.title) : ""].filter(Boolean))}</div></div>
        <button class="act" data-join="${esc(p.id)}">Join</button></div>`).join("")}</div>` : "") +
    `<form id="partyNew">
      <label class="partyF"><span>Name</span><input id="partyName" type="text" maxlength="80" autocomplete="off" value="${esc(authUser ? authUser + "'s party" : "")}"></label>
      <label class="partyF"><span>Who can join</span><select id="partyAccess"><option value="invite">Invited accounts</option>${mayLink ? `<option value="link">Anyone with the link</option>` : ""}</select></label>
      <label class="partyF" id="partyInviteF"><span>Invite</span><input id="partyInvite" type="text" autocomplete="off" autocapitalize="none" spellcheck="false" placeholder="Account names"></label>
      <label class="partyC"><input id="partyAll" type="checkbox"><span>Everyone can steer</span></label>
      <div class="mfoot"><span id="mStatus" role="status"></span><button class="primary">Start</button></div>
    </form>`;
  box.querySelectorAll("[data-join]").forEach(b => b.onclick = () => partyJoinFromUI(b.dataset.join));
  $("#partyNew").onsubmit = async ev => {
    ev.preventDefault();
    const tids = partyTids(Q);
    const lib = cur() && cur().kind === "lib";
    const body = {
      name: $("#partyName").value, access: $("#partyAccess").value, control: $("#partyAll").checked ? "all" : "host",
      invite: $("#partyInvite").value.split(/[,\s]+/).filter(Boolean),
      tracks: tids, index: lib ? partyTids(Q.slice(0, qIndex)).length : 0,
      posMs: lib ? Math.round(Math.max(0, seekBase + (audio.currentTime || 0) || T.pos || 0) * 1000) : 0,
      playing: !!(lib && T.want),
    };
    try {
      const st = await partyFetch("", "POST", body);
      await partyJoin(st.id);
    } catch (e) { if ($("#mStatus")) $("#mStatus").textContent = e.message; }
  };
}
async function partyJoinFromUI(id) {
  try { await partyJoin(id); if (!modal.hidden && $("#partyDlg")) partyDialogBody(); }
  catch (e) { showToast(e.status === 404 ? "That party is over." : e.message); if (!modal.hidden && $("#partyDlg")) closeModal(); }
}
function partyInBody(box) {
  const st = party.state, host = partyHost();
  const focus = document.activeElement && document.activeElement.id;
  const typed = $("#partyInviteMore") ? $("#partyInviteMore").value : "";
  box.innerHTML = `<div class="partyHead"><div class="partyName">${esc(st.name)}</div><div class="partySub">${sepSpans([esc(st.host), `${st.members.length} listening`])}</div></div>
    <div class="partyMembers">${st.members.map(m => `<div class="partyM"><span class="partyMN">${esc(m.name)}</span>${m.host ? `<span class="partyTag">host</span>` : m.guest ? `<span class="partyTag">guest</span>` : ""}${m.id === party.me ? `<span class="partyTag">you</span>` : ""}</div>`).join("")}</div>` +
    (host ? `<label class="partyF"><span>Who can join</span><select id="partyAccess"><option value="invite">Invited accounts</option>${can("library") ? `<option value="link">Anyone with the link</option>` : ""}</select></label>
      <div class="partyF"><span>Invited</span><div class="partyInv">${st.invited.map(n => `<button class="partyChip" data-uninvite="${esc(n)}" title="Remove">${esc(n)} ×</button>`).join("")}
        <form id="partyInvForm"><input id="partyInviteMore" type="text" autocomplete="off" autocapitalize="none" spellcheck="false" placeholder="Account name"><button class="act">Invite</button></form></div></div>
      <label class="partyC"><input id="partyAll" type="checkbox"${st.control === "all" ? " checked" : ""}><span>Everyone can steer</span></label>` : "") +
    `<div class="mfoot"><span id="mStatus" role="status"></span>
      ${st.access === "link" ? `<button class="act" id="partyCopy">Copy link</button>` : ""}
      <button class="act" id="partyLeaveBtn">Leave</button>
      ${host ? `<button class="act danger" id="partyEndBtn">End party</button>` : ""}</div>`;
  const patch = async body => { try { await partyFetch(`/${party.id}`, "PATCH", body); } catch (e) { if ($("#mStatus")) $("#mStatus").textContent = e.message; partyDialogBody(); } };
  if (host) {
    $("#partyAccess").value = st.access;
    $("#partyAccess").onchange = ev => patch({ access: ev.target.value });
    $("#partyAll").onchange = ev => patch({ control: ev.target.checked ? "all" : "host" });
    $("#partyInviteMore").value = typed;
    if (focus === "partyInviteMore") $("#partyInviteMore").focus();
    $("#partyInvForm").onsubmit = ev => {
      ev.preventDefault();
      const add = $("#partyInviteMore").value.split(/[,\s]+/).filter(Boolean);
      if (!add.length) return;
      $("#partyInviteMore").value = "";
      patch({ invite: [...st.invited, ...add] });
    };
    box.querySelectorAll("[data-uninvite]").forEach(b => b.onclick = () => patch({ invite: st.invited.filter(n => n !== b.dataset.uninvite) }));
    $("#partyEndBtn").onclick = async () => { try { await partyFetch(`/${party.id}`, "DELETE", {}); } catch (e) { showToast(e.message); } };
  }
  if ($("#partyCopy")) $("#partyCopy").onclick = () => copyText(partyLink(party.id), "Link copied. Anyone who has it can listen in.");
  $("#partyLeaveBtn").onclick = () => { closeModal(); partyLeave(); };
}
for (const id of ["#partyMenuBtn", "#partyBtn", "#npPartyBtn"]) $(id).onclick = openPartyDialog;

// A party's address opened while signed in: ask before joining (it changes
// what is playing, and the press is what lets a browser start the sound).
async function partyOpenLink(id) {
  if (partyOn() && party.id === id) { openPartyDialog(); return; }
  let info;
  try { info = await partyFetch(`/${id}/info`, "GET"); }
  catch { showToast("That party is over, or you are not invited to it."); return; }
  openModal(`<div class="mhead"><h3>Listening party</h3><button id="mClose">${icon("x")}</button></div>
    <div class="mbody"><div class="partyHead"><div class="partyName">${esc(info.name)}</div><div class="partySub">${sepSpans([esc(info.host), `${info.members} listening`])}</div></div>
    <div class="mrow"><button class="act" id="partyNo">Not now</button><button class="primary" id="partyYes">Join</button></div></div>`);
  $("#mClose").onclick = $("#partyNo").onclick = closeModal;
  $("#partyYes").onclick = async () => { closeModal(); await partyJoinFromUI(id); };
}

// Invitations: an account is told when a party it is invited to appears.
const partySeen = new Set();
async function partyPoll() {
  if (SHARE || NEEDS_SIGNIN || document.hidden || partyOn()) return;
  let list;
  try { const r = await fetch("/api/parties"); if (!r.ok) return; list = await r.json(); } catch { return; }
  for (const p of list) {
    if (!p.invited || p.mine || partySeen.has(p.id)) continue;
    partySeen.add(p.id);
    showToast(`${p.host} invited you to "${p.name}".`, true, { label: "Join", fn: () => partyJoinFromUI(p.id) });
  }
}
if (!SHARE && !NEEDS_SIGNIN) {
  setTimeout(partyPoll, 3000);
  setInterval(partyPoll, 45000);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) partyPoll(); });
}

// ---------- a guest ----------
// Someone who opened a party's link without an account here. They give a
// name, and get Now Playing, the queue and the list of who is listening.
function partyGate(mode, info) {
  const g = $("#partyGate");
  g.hidden = false;
  $("#partyGateName").textContent = mode === "over" ? "Polycarbonate" : (info && info.name) || $("#partyGateName").textContent || "Listening party";
  $("#partyGateSub").textContent = mode === "over" ? "This party has ended, or the link is no longer good."
    : mode === "left" ? "You left the party."
    : mode === "wait" ? "Nothing is playing yet."
    : info ? `${info.host} is hosting. ${info.members} listening.` : "";
  $("#partyGateForm").hidden = mode === "over" || mode === "wait";
}
function partyGuestView() {
  if (!partyOn()) return;
  if (!cur()) { partyGate("wait"); return; }
  $("#partyGate").hidden = true;
  if (curRoute !== "now") applyRoute(hashRoute() || "");
}
async function partyGuestStart() {
  document.body.classList.add("partyGuest");
  shareData.kind = "track"; // (one screen: Now Playing)
  shareData.home = "now";
  visName = "static";
  let info = null;
  try { info = await partyFetch(`/${PARTY_GUEST}/info`, "GET"); } catch {}
  if (!info) { partyGate("over"); return; }
  try { $("#partyGuestName").value = localStorage.getItem("polycarbonate.partyName") || ""; } catch {}
  partyGate("join", info);
  $("#partyGateForm").onsubmit = async ev => {
    ev.preventDefault();
    const name = $("#partyGuestName").value.trim();
    try { localStorage.setItem("polycarbonate.partyName", name); } catch {}
    T.asked = Date.now();
    try { await partyJoin(PARTY_GUEST, name); $("#partyGateForm").hidden = true; }
    catch (e) { partyGate("over"); }
  };
}
$("#partyGateSignin").onclick = () => { location.href = location.pathname + location.search; };
if (PARTY_GUEST) partyGuestStart();
