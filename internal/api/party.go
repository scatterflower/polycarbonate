package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Listening parties: several people hear the same queue at the same moment.
//
// The server holds each party's queue and its clock: which entry is current,
// whether it is playing, and the position at a known instant. Every listener
// keeps an event stream open, is told whenever any of that changes, and
// steers its own player to where the party is. Nothing is stored: a party
// lives in memory and is gone when its host ends it, when it has sat empty
// for a while, or when the server restarts.
//
// Who may come in is the host's choice: only the accounts invited by name, or
// anyone holding the party's link, with or without an account. A guest (no
// account) hears the party and nothing else: its link opens exactly the
// tracks in the party's queue, through the share-link endpoints.

const (
	partyInvite = "invite" // accounts the host names
	partyLink   = "link"   // anyone with the link, account or not

	controlHost = "host" // only the host steers
	controlAll  = "all"  // everyone in the party does

	maxParties      = 200
	maxPartyMembers = 250
	maxPartyQueue   = 5000
	maxPartyName    = 80
	maxGuestName    = 40

	// A change that starts sound somewhere new (play, seek, another track)
	// takes effect this far ahead, so every listener has the stream ready and
	// starts together instead of each catching up afterwards.
	partyLead = 900 * time.Millisecond
	// A listener whose connection drops stays on the list this long: a phone
	// changing networks is not someone leaving and coming back.
	partyGrace = 12 * time.Second
	// A party nobody is connected to is ended after this long.
	partyIdle = 30 * time.Minute
)

// partyEntry is one track of a party's queue, with what a player needs to
// show and play it.
type partyEntry struct {
	TID         int64  `json:"tid"`
	ReleaseID   int64  `json:"releaseId"`
	Title       string `json:"title"`
	Artist      string `json:"artist"`
	Album       string `json:"album"`
	AlbumArtist string `json:"albumArtist"`
	Year        int    `json:"year"`
	DurationMs  int64  `json:"durationMs"`
	Codec       string `json:"codec"`
	SampleRate  int    `json:"sampleRate"`
	Bits        int    `json:"bits"`
	HasArt      bool   `json:"hasArt"`
}

type partyMember struct {
	key      string // "u:<account id>", or a guest's secret
	name     string
	guest    bool
	uid      int64
	conns    int
	lastSeen time.Time
	joined   time.Time
}

type partySub struct {
	ch     chan []byte
	member *partyMember
}

type party struct {
	id       string
	name     string
	hostID   int64
	hostName string
	access   string
	control  string
	invited  map[string]bool // account names, lower case

	queue   []partyEntry
	index   int
	playing bool
	posMs   int64     // position at `at`
	at      time.Time // may be a little in the future (partyLead)
	rev     int64     // every change
	qrev    int64     // changes to the queue

	members map[string]*partyMember
	subs    map[*partySub]bool
	timer   *time.Timer
	idle    time.Time // when the last listener went (zero while someone is connected)
}

type partyHub struct {
	mu      sync.Mutex
	parties map[string]*party
	now     func() time.Time
}

func newPartyHub() *partyHub {
	h := &partyHub{parties: map[string]*party{}, now: time.Now}
	go func() {
		for range time.Tick(time.Minute) {
			h.reap()
		}
	}()
	return h
}

func (s *Server) partyRoutes() {
	s.route("GET /api/parties", s.listParties)
	s.route("POST /api/parties", s.createParty)
	s.route("PATCH /api/parties/{id}", s.updateParty)
	s.route("DELETE /api/parties/{id}", s.endParty)
	s.route("GET /api/parties/{id}/info", s.partyInfo)
	s.route("POST /api/parties/{id}/join", s.joinParty)
	s.route("POST /api/parties/{id}/leave", s.leaveParty)
	s.route("GET /api/parties/{id}/events", s.partyEvents)
	s.route("POST /api/parties/{id}/control", s.controlParty)
}

func newPartyID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b) // 22 characters
}

// --- the clock ---

func (p *party) cur() *partyEntry {
	if p.index >= 0 && p.index < len(p.queue) {
		return &p.queue[p.index]
	}
	return nil
}

// pos is where the current track is at a given instant.
func (p *party) pos(now time.Time) int64 {
	if !p.playing || !now.After(p.at) {
		return p.posMs
	}
	return p.posMs + now.Sub(p.at).Milliseconds()
}

// set moves the party to an entry and position. A party that is (or becomes)
// playing takes it up a moment from now.
func (p *party) set(now time.Time, index int, posMs int64, playing bool) {
	if len(p.queue) == 0 {
		index, posMs, playing = 0, 0, false
	} else {
		index = max(0, min(index, len(p.queue)-1))
		if d := p.queue[index].DurationMs; d > 0 && posMs > d-500 {
			posMs = max(0, d-500)
		}
	}
	p.index, p.posMs, p.playing = index, max(0, posMs), playing
	p.at = now
	if playing {
		p.at = now.Add(partyLead)
	}
}

// arm schedules the move to the next track for when the current one ends.
func (h *partyHub) arm(p *party) {
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	e := p.cur()
	if !p.playing || e == nil || e.DurationMs <= 0 {
		return
	}
	now := h.now()
	left := time.Duration(e.DurationMs-p.pos(now)) * time.Millisecond
	if p.at.After(now) {
		left += p.at.Sub(now)
	}
	rev := p.rev
	p.timer = time.AfterFunc(max(left, 0), func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.parties[p.id] != p || p.rev != rev {
			return
		}
		// The next track follows without a gap: every listener is already
		// at the end of this one, so it starts now, not a moment from now.
		now := h.now()
		if p.index+1 < len(p.queue) {
			p.index, p.posMs, p.at = p.index+1, 0, now
		} else {
			p.playing, p.posMs, p.at = false, 0, now
		}
		h.changed(p, false)
	})
}

// --- telling the listeners ---

type partyMemberView struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Host  bool   `json:"host,omitempty"`
	Guest bool   `json:"guest,omitempty"`
}

type partyState struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Host    string            `json:"host"`
	Access  string            `json:"access"`
	Control string            `json:"control"`
	Invited []string          `json:"invited"`
	Index   int               `json:"index"`
	Playing bool              `json:"playing"`
	PosMs   int64             `json:"posMs"`
	At      int64             `json:"at"`  // server clock, ms: when posMs is (or will be) true
	Now     int64             `json:"now"` // server clock, ms, as this was written
	Rev     int64             `json:"rev"`
	QRev    int64             `json:"qrev"`
	Members []partyMemberView `json:"members"`
}

// memberID is what the others see of a member: never a guest's secret.
func (m *partyMember) publicID() string {
	if m.guest {
		return "g:" + m.key[:6]
	}
	return m.key
}

func (h *partyHub) state(p *party) partyState {
	st := partyState{
		ID: p.id, Name: p.name, Host: p.hostName, Access: p.access, Control: p.control,
		Index: p.index, Playing: p.playing, PosMs: p.posMs, At: p.at.UnixMilli(), Now: h.now().UnixMilli(),
		Rev: p.rev, QRev: p.qrev, Invited: []string{}, Members: []partyMemberView{},
	}
	for n := range p.invited {
		st.Invited = append(st.Invited, n)
	}
	sort.Strings(st.Invited)
	ms := make([]*partyMember, 0, len(p.members))
	for _, m := range p.members {
		ms = append(ms, m)
	}
	sort.Slice(ms, func(i, j int) bool {
		if a, b := ms[i].uid == p.hostID, ms[j].uid == p.hostID; a != b {
			return a
		}
		if !ms[i].joined.Equal(ms[j].joined) {
			return ms[i].joined.Before(ms[j].joined)
		}
		return ms[i].key < ms[j].key
	})
	for _, m := range ms {
		st.Members = append(st.Members, partyMemberView{ID: m.publicID(), Name: m.name, Host: !m.guest && m.uid == p.hostID, Guest: m.guest})
	}
	return st
}

func sseEvent(name string, v any) []byte {
	b, _ := json.Marshal(v)
	return []byte("event: " + name + "\ndata: " + string(b) + "\n\n")
}

func (h *partyHub) send(p *party, msg []byte) {
	for sub := range p.subs {
		select {
		case sub.ch <- msg:
		default:
			// It is not keeping up: let it go, it will connect again and be
			// told where things are.
			delete(p.subs, sub)
			close(sub.ch)
		}
	}
}

// changed records a change and tells everyone. queue says the queue itself
// is different (it is sent again only then: it can be long).
func (h *partyHub) changed(p *party, queue bool) {
	p.rev++
	if queue {
		p.qrev++
		h.send(p, sseEvent("queue", map[string]any{"qrev": p.qrev, "entries": p.queue}))
	}
	h.send(p, sseEvent("state", h.state(p)))
	h.arm(p)
}

func (h *partyHub) end(p *party) {
	if p.timer != nil {
		p.timer.Stop()
	}
	h.send(p, sseEvent("end", map[string]any{}))
	for sub := range p.subs {
		delete(p.subs, sub)
		close(sub.ch)
	}
	delete(h.parties, p.id)
}

// reap drops listeners whose connection has been gone a while, and parties
// with nobody in them.
func (h *partyHub) reap() {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	for _, p := range h.parties {
		h.sweep(p, now)
		if !p.idle.IsZero() && now.Sub(p.idle) > partyIdle {
			h.end(p)
		}
	}
}

func (h *partyHub) sweep(p *party, now time.Time) {
	gone, connected := false, false
	for k, m := range p.members {
		if m.conns > 0 {
			connected = true
		} else if now.Sub(m.lastSeen) >= partyGrace {
			delete(p.members, k)
			gone = true
		}
	}
	if connected {
		p.idle = time.Time{}
	} else if p.idle.IsZero() {
		p.idle = now
	}
	if gone {
		p.rev++
		h.send(p, sseEvent("state", h.state(p)))
	}
}

// --- who is asking ---

// partyCaller is the account making the request, if there is one. Requests
// under a party are open to guests, so the gate has not looked.
func (s *Server) partyCaller(r *http.Request) (account, bool) {
	if who := caller(r); who.id != 0 {
		return who, true
	}
	tok := bearer(r)
	if tok == "" {
		tok = r.URL.Query().Get("tok")
	}
	return s.authenticate(tok)
}

func guestKey(r *http.Request) string {
	if k := r.Header.Get("X-Party-Key"); k != "" {
		return k
	}
	return r.URL.Query().Get("key")
}

// mayEnter says whether an account may be in the party.
func (p *party) mayEnter(who account) bool {
	return who.id == p.hostID || p.access == partyLink || p.invited[strings.ToLower(who.name)]
}

// member finds the party and the caller's place in it. With the hub locked.
// A caller who is not in the party (and may not be) gets nil and a status.
func (s *Server) partyMember(r *http.Request) (*party, *partyMember, account, int) {
	p := s.parties.parties[r.PathValue("id")]
	if p == nil {
		return nil, nil, account{}, http.StatusNotFound
	}
	if who, ok := s.partyCaller(r); ok {
		if !p.mayEnter(who) {
			return nil, nil, who, http.StatusNotFound // (not "forbidden": the party is none of its business)
		}
		return p, p.members[fmt.Sprintf("u:%d", who.id)], who, 0
	}
	if p.access != partyLink {
		return nil, nil, account{}, http.StatusNotFound
	}
	k := guestKey(r)
	if m := p.members[k]; k != "" && m != nil && m.guest {
		return p, m, account{}, 0
	}
	return p, nil, account{}, 0
}

func (p *party) mayControl(m *partyMember) bool {
	return m != nil && ((!m.guest && m.uid == p.hostID) || p.control == controlAll)
}

func partyErr(w http.ResponseWriter, code int) {
	msg := map[int]string{
		http.StatusNotFound:  "that party is over, or was never yours to join",
		http.StatusForbidden: "only the host can do that",
		http.StatusConflict:  "join the party first", // (not 401: that means the session itself is no good)
	}[code]
	if msg == "" {
		msg = "bad request"
	}
	httpErr(w, code, fmt.Errorf("%s", msg))
}

// --- handlers ---

func cleanPartyName(n, fallback string, limit int) string {
	n = strings.Join(strings.Fields(n), " ")
	if n == "" {
		n = fallback
	}
	if r := []rune(n); len(r) > limit {
		n = string(r[:limit])
	}
	return n
}

// entries turns track ids into queue entries, named the way the adding
// account sees them.
func (s *Server) partyEntries(r *http.Request, who account, ids []int64) ([]partyEntry, error) {
	rows, err := s.st.TrackRowsByIDs(ids)
	if err != nil {
		return nil, err
	}
	view := s.names(r.WithContext(context.WithValue(r.Context(), ctxKey{}, who)))
	out := make([]partyEntry, 0, len(rows))
	for i := range rows {
		t := &rows[i]
		view.trackRow(t)
		artist := t.Artist
		if artist == "" {
			artist = t.AlbumArtist
		}
		out = append(out, partyEntry{
			TID: t.ID, ReleaseID: t.ReleaseID, Title: t.Title, Artist: artist, Album: t.Album, AlbumArtist: t.AlbumArtist,
			Year: t.Year, DurationMs: t.DurationMs, Codec: t.Codec, SampleRate: t.SampleRate, Bits: t.Bits, HasArt: t.HasArt,
		})
	}
	return out, nil
}

// invitees checks a list of account names and returns them in lower case.
func (s *Server) invitees(names []string, host string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || strings.EqualFold(n, host) {
			continue
		}
		if _, _, _, err := s.st.UserRecord(n); err != nil {
			// Typed in another case than the account's own?
			found := false
			if users, lerr := s.st.ListUsers(); lerr == nil {
				for _, u := range users {
					found = found || strings.EqualFold(u.Username, n)
				}
			}
			if !found {
				return nil, fmt.Errorf("there is no account named %q", n)
			}
		}
		out[strings.ToLower(n)] = true
	}
	return out, nil
}

type partySettings struct {
	Name    *string   `json:"name"`
	Access  *string   `json:"access"`
	Control *string   `json:"control"`
	Invite  *[]string `json:"invite"` // the whole list
}

// apply checks and applies settings. With the hub locked.
func (s *Server) applyPartySettings(p *party, who account, in partySettings) (int, error) {
	if in.Access != nil {
		switch *in.Access {
		case partyInvite:
		case partyLink:
			// A link lets people without an account hear tracks: the same
			// thing a share link does, and open to the same accounts.
			if roleRank(who.role) < roleRank(RoleLibrary) {
				return http.StatusForbidden, fmt.Errorf("your account can invite people by name, but not by link")
			}
		default:
			return http.StatusBadRequest, fmt.Errorf("access is invite or link")
		}
	}
	if in.Control != nil && *in.Control != controlHost && *in.Control != controlAll {
		return http.StatusBadRequest, fmt.Errorf("control is host or all")
	}
	var invited map[string]bool
	if in.Invite != nil {
		var err error
		if invited, err = s.invitees(*in.Invite, p.hostName); err != nil {
			return http.StatusBadRequest, err
		}
	}
	if in.Name != nil {
		p.name = cleanPartyName(*in.Name, p.hostName+"'s party", maxPartyName)
	}
	if in.Access != nil {
		p.access = *in.Access
	}
	if in.Control != nil {
		p.control = *in.Control
	}
	if invited != nil {
		p.invited = invited
	}
	// Whoever no longer has a place is shown out.
	for sub := range p.subs {
		m := sub.member
		if (m.guest && p.access != partyLink) || (!m.guest && m.uid != p.hostID && p.access != partyLink && !p.invited[strings.ToLower(m.name)]) {
			select {
			case sub.ch <- sseEvent("end", map[string]any{}):
			default:
			}
			delete(p.subs, sub)
			close(sub.ch)
			delete(p.members, m.key)
		}
	}
	return 0, nil
}

// createParty: {name, access, control, invite: [names], tracks: [ids], index, posMs, playing}.
// The caller becomes the host; the tracks (usually its queue) are what plays.
func (s *Server) createParty(w http.ResponseWriter, r *http.Request) {
	var in struct {
		partySettings
		Tracks  []int64 `json:"tracks"`
		Index   int     `json:"index"`
		PosMs   int64   `json:"posMs"`
		Playing bool    `json:"playing"`
	}
	if err := readBody(r, &in); err != nil {
		httpErr(w, http.StatusBadRequest, err)
		return
	}
	who := caller(r)
	if len(in.Tracks) > maxPartyQueue {
		httpErr(w, http.StatusBadRequest, fmt.Errorf("that is too many tracks for a party"))
		return
	}
	entries, err := s.partyEntries(r, who, in.Tracks)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	h := s.parties
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.parties) >= maxParties {
		httpErr(w, http.StatusServiceUnavailable, fmt.Errorf("there are too many parties going on"))
		return
	}
	now := h.now()
	p := &party{
		id: newPartyID(), hostID: who.id, hostName: who.name, access: partyInvite, control: controlHost,
		invited: map[string]bool{}, queue: entries, members: map[string]*partyMember{}, subs: map[*partySub]bool{}, idle: now, qrev: 1,
	}
	if in.Name == nil {
		in.Name = new(string)
	}
	if code, err := s.applyPartySettings(p, who, in.partySettings); err != nil {
		httpErr(w, code, err)
		return
	}
	// The index is into what was asked for; tracks the catalog no longer has
	// were dropped, so a host part-way down its queue may land a little off.
	p.set(now, in.Index, in.PosMs, in.Playing && len(entries) > 0)
	p.at = now // (nobody else is here yet: the host's own sound carries straight on)
	h.parties[p.id] = p
	h.arm(p)
	writeJSON(w, h.state(p))
}

// partyListing is a party as the list shows it.
type partyListing struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Host    string `json:"host"`
	Access  string `json:"access"`
	Mine    bool   `json:"mine"`
	Invited bool   `json:"invited"`
	Members int    `json:"members"`
	Title   string `json:"title,omitempty"`
	Artist  string `json:"artist,omitempty"`
	Playing bool   `json:"playing"`
}

// listParties: the parties this account hosts, is invited to, or is in.
func (s *Server) listParties(w http.ResponseWriter, r *http.Request) {
	who := caller(r)
	h := s.parties
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []partyListing{}
	for _, p := range h.parties {
		mine, invited := p.hostID == who.id, p.invited[strings.ToLower(who.name)]
		if !mine && !invited && p.members[fmt.Sprintf("u:%d", who.id)] == nil {
			continue
		}
		l := partyListing{ID: p.id, Name: p.name, Host: p.hostName, Access: p.access, Mine: mine, Invited: invited, Playing: p.playing}
		for _, m := range p.members {
			if m.conns > 0 {
				l.Members++
			}
		}
		if e := p.cur(); e != nil {
			l.Title, l.Artist = e.Title, e.Artist
		}
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name+out[i].ID < out[j].Name+out[j].ID })
	writeJSON(w, out)
}

// partyInfo is what someone holding the address sees before joining.
func (s *Server) partyInfo(w http.ResponseWriter, r *http.Request) {
	h := s.parties
	h.mu.Lock()
	defer h.mu.Unlock()
	p, _, _, code := s.partyMember(r)
	if code != 0 {
		partyErr(w, code)
		return
	}
	n := 0
	for _, m := range p.members {
		if m.conns > 0 {
			n++
		}
	}
	writeJSON(w, map[string]any{"id": p.id, "name": p.name, "host": p.hostName, "access": p.access, "members": n})
}

func (s *Server) updateParty(w http.ResponseWriter, r *http.Request) {
	var in partySettings
	if err := readBody(r, &in); err != nil {
		httpErr(w, http.StatusBadRequest, err)
		return
	}
	who := caller(r)
	h := s.parties
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.parties[r.PathValue("id")]
	if p == nil || !p.mayEnter(who) {
		partyErr(w, http.StatusNotFound)
		return
	}
	if p.hostID != who.id {
		partyErr(w, http.StatusForbidden)
		return
	}
	if code, err := s.applyPartySettings(p, who, in); err != nil {
		httpErr(w, code, err)
		return
	}
	h.changed(p, false)
	writeJSON(w, h.state(p))
}

func (s *Server) endParty(w http.ResponseWriter, r *http.Request) {
	who := caller(r)
	h := s.parties
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.parties[r.PathValue("id")]
	if p == nil || !p.mayEnter(who) {
		partyErr(w, http.StatusNotFound)
		return
	}
	if p.hostID != who.id && who.role != RoleAdmin {
		partyErr(w, http.StatusForbidden)
		return
	}
	h.end(p)
	writeJSON(w, map[string]bool{"ok": true})
}

// joinParty: {name} (a guest's name; an account is known by its own). Returns
// who the caller is in the party and, for a guest, the key that says so from
// then on.
func (s *Server) joinParty(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	readBody(r, &in)
	h := s.parties
	h.mu.Lock()
	defer h.mu.Unlock()
	p, m, who, code := s.partyMember(r)
	if code != 0 {
		partyErr(w, code)
		return
	}
	now := h.now()
	if m == nil {
		if len(p.members) >= maxPartyMembers {
			httpErr(w, http.StatusServiceUnavailable, fmt.Errorf("the party is full"))
			return
		}
		if who.id != 0 {
			m = &partyMember{key: fmt.Sprintf("u:%d", who.id), name: who.name, uid: who.id}
		} else {
			m = &partyMember{key: mustToken(), name: cleanPartyName(in.Name, "Guest", maxGuestName), guest: true}
		}
		m.joined, m.lastSeen = now, now
		p.members[m.key] = m
		p.rev++
		h.send(p, sseEvent("state", h.state(p)))
	}
	out := map[string]any{"me": m.publicID(), "name": m.name, "guest": m.guest, "state": h.state(p)}
	if m.guest {
		out["key"] = m.key
	}
	writeJSON(w, out)
}

func (s *Server) leaveParty(w http.ResponseWriter, r *http.Request) {
	h := s.parties
	h.mu.Lock()
	defer h.mu.Unlock()
	p, m, _, code := s.partyMember(r)
	if code != 0 || m == nil {
		writeJSON(w, map[string]bool{"ok": true})
		return
	}
	for sub := range p.subs {
		if sub.member == m {
			delete(p.subs, sub)
			close(sub.ch)
		}
	}
	delete(p.members, m.key)
	h.sweep(p, h.now())
	p.rev++
	h.send(p, sseEvent("state", h.state(p)))
	writeJSON(w, map[string]bool{"ok": true})
}

// partyEvents is the stream a listener keeps open: the queue and the state
// now, then each change as it happens.
func (s *Server) partyEvents(w http.ResponseWriter, r *http.Request) {
	h := s.parties
	h.mu.Lock()
	p, m, _, code := s.partyMember(r)
	if code == 0 && m == nil {
		code = http.StatusConflict
	}
	if code != 0 {
		h.mu.Unlock()
		partyErr(w, code)
		return
	}
	sub := &partySub{ch: make(chan []byte, 32), member: m}
	p.subs[sub] = true
	m.conns++
	p.idle = time.Time{}
	first := append(sseEvent("queue", map[string]any{"qrev": p.qrev, "entries": p.queue}), sseEvent("state", h.state(p))...)
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		if p.subs[sub] {
			delete(p.subs, sub)
		}
		m.conns--
		m.lastSeen = h.now()
		h.mu.Unlock()
		// If it does not come back, take it off the list.
		time.AfterFunc(partyGrace+time.Second, func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.parties[p.id] == p {
				h.sweep(p, h.now())
			}
		})
	}()

	hd := w.Header()
	hd.Set("Content-Type", "text/event-stream")
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	if _, err := w.Write(append([]byte("retry: 2000\n\n"), first...)); err != nil {
		return
	}
	rc.Flush()
	keep := time.NewTicker(20 * time.Second)
	defer keep.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case msg, ok := <-sub.ch:
			if !ok {
				return
			}
			if _, err := w.Write(msg); err != nil {
				return
			}
			rc.Flush()
		case <-keep.C:
			// (Also carries the time, so a listener can keep its clock true.)
			if _, err := w.Write(sseEvent("tick", map[string]int64{"now": h.now().UnixMilli()})); err != nil {
				return
			}
			rc.Flush()
		}
	}
}

// controlParty steers the party: {op, ...}.
//
//	play | pause            (posMs optional: where the asker is)
//	seek   {posMs}
//	jump   {index}
//	next | prev
//	set    {tracks, index}   replace the queue and play from index
//	add    {tracks, next}    append, or put after the current track
//	remove {index}
//	move   {from, to}        to is the slot to land before, as the list stands
func (s *Server) controlParty(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Op     string  `json:"op"`
		PosMs  *int64  `json:"posMs"`
		Index  int     `json:"index"`
		From   int     `json:"from"`
		To     int     `json:"to"`
		Next   bool    `json:"next"`
		Tracks []int64 `json:"tracks"`
	}
	if err := readBody(r, &in); err != nil {
		httpErr(w, http.StatusBadRequest, err)
		return
	}
	// Looking tracks up needs the catalog, not the party: do it first.
	var entries []partyEntry
	if in.Op == "set" || in.Op == "add" {
		who, ok := s.partyCaller(r)
		if !ok {
			partyErr(w, http.StatusForbidden) // a guest has no library to add from
			return
		}
		if len(in.Tracks) > maxPartyQueue {
			httpErr(w, http.StatusBadRequest, fmt.Errorf("that is too many tracks for a party"))
			return
		}
		var err error
		if entries, err = s.partyEntries(r, who, in.Tracks); err != nil {
			httpErr(w, http.StatusInternalServerError, err)
			return
		}
	}
	h := s.parties
	h.mu.Lock()
	defer h.mu.Unlock()
	p, m, _, code := s.partyMember(r)
	if code == 0 && m == nil {
		code = http.StatusConflict
	}
	if code == 0 && !p.mayControl(m) {
		code = http.StatusForbidden
	}
	if code != 0 {
		partyErr(w, code)
		return
	}
	now := h.now()
	queue := false
	switch in.Op {
	case "play":
		if p.cur() == nil {
			break
		}
		pos := p.pos(now)
		if in.PosMs != nil {
			pos = *in.PosMs
		}
		p.set(now, p.index, pos, true)
	case "pause":
		pos := p.pos(now)
		if in.PosMs != nil {
			pos = *in.PosMs
		}
		p.set(now, p.index, pos, false)
	case "seek":
		if in.PosMs == nil {
			partyErr(w, http.StatusBadRequest)
			return
		}
		p.set(now, p.index, *in.PosMs, p.playing)
	case "jump":
		if in.Index < 0 || in.Index >= len(p.queue) {
			partyErr(w, http.StatusBadRequest)
			return
		}
		p.set(now, in.Index, 0, true)
	case "next":
		if p.index+1 < len(p.queue) {
			p.set(now, p.index+1, 0, true)
		} else {
			p.set(now, p.index, 0, false)
		}
	case "prev":
		if p.pos(now) > 3000 || p.index == 0 {
			p.set(now, p.index, 0, p.playing)
		} else {
			p.set(now, p.index-1, 0, true)
		}
	case "set":
		p.queue = entries
		queue = true
		p.set(now, in.Index, 0, len(entries) > 0)
	case "add":
		if len(p.queue)+len(entries) > maxPartyQueue {
			httpErr(w, http.StatusBadRequest, fmt.Errorf("the party's queue is full"))
			return
		}
		if len(entries) == 0 {
			break
		}
		wasEmpty := len(p.queue) == 0
		at := len(p.queue)
		if in.Next && !wasEmpty {
			at = p.index + 1
		}
		p.queue = append(p.queue[:at], append(entries, p.queue[at:]...)...)
		queue = true
		if wasEmpty {
			p.set(now, 0, 0, true)
		}
	case "remove":
		if in.Index < 0 || in.Index >= len(p.queue) {
			partyErr(w, http.StatusBadRequest)
			return
		}
		p.queue = append(p.queue[:in.Index], p.queue[in.Index+1:]...)
		queue = true
		switch {
		case in.Index < p.index:
			p.index--
		case in.Index == p.index:
			// What was playing is gone: the next one takes its place (or, at
			// the end of the queue, the one before, stopped).
			if p.index < len(p.queue) {
				p.set(now, p.index, 0, p.playing)
			} else {
				p.set(now, len(p.queue)-1, 0, false)
			}
		}
	case "move":
		n := len(p.queue)
		if in.From < 0 || in.From >= n || in.To < 0 || in.To > n {
			partyErr(w, http.StatusBadRequest)
			return
		}
		if in.To == in.From || in.To == in.From+1 {
			break
		}
		curAt := p.index
		moved := p.queue[in.From]
		rest := append(append([]partyEntry{}, p.queue[:in.From]...), p.queue[in.From+1:]...)
		to := in.To
		if to > in.From {
			to--
		}
		p.queue = append(rest[:to], append([]partyEntry{moved}, rest[to:]...)...)
		queue = true
		// The current entry keeps playing wherever it ended up.
		switch {
		case curAt == in.From:
			p.index = to
		case in.From < curAt && to >= curAt:
			p.index--
		case in.From > curAt && to <= curAt:
			p.index++
		}
	default:
		httpErr(w, http.StatusBadRequest, fmt.Errorf("unknown op %q", in.Op))
		return
	}
	h.changed(p, queue)
	writeJSON(w, map[string]any{"ok": true, "rev": p.rev})
}

// --- a guest's reach into the library ---

// linkParty is the party a guest's link opens, if it is one open by link.
func (h *partyHub) linkParty(id string) *party {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p := h.parties[id]; p != nil && p.access == partyLink {
		return p
	}
	return nil
}

// partyHolds says whether a track (or, with release set, an album's cover)
// is in the party's queue.
func (h *partyHub) partyHolds(id string, n int64, release bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.parties[id]
	if p == nil || p.access != partyLink {
		return false
	}
	for i := range p.queue {
		if (release && p.queue[i].ReleaseID == n) || (!release && p.queue[i].TID == n) {
			return true
		}
	}
	return false
}
