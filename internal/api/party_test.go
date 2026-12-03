package api

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// events reads a party's event stream into a channel of "name data" strings.
func events(t *testing.T, base, id, query string) (<-chan string, func()) {
	t.Helper()
	req, _ := http.NewRequest("GET", base+"/api/parties/"+id+"/events?"+query, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 {
		t.Fatalf("events: HTTP %d", res.StatusCode)
	}
	ch := make(chan string, 64)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		name := ""
		for sc.Scan() {
			line := sc.Text()
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				name = v
			} else if v, ok := strings.CutPrefix(line, "data: "); ok {
				ch <- name + " " + v
			}
		}
	}()
	return ch, func() { res.Body.Close() }
}

func next(t *testing.T, ch <-chan string, name string) map[string]any {
	t.Helper()
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("stream closed waiting for %q", name)
			}
			if v, found := strings.CutPrefix(ev, name+" "); found {
				var m map[string]any
				json.Unmarshal([]byte(v), &m)
				return m
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("no %q event", name)
		}
	}
}

func TestParty(t *testing.T) {
	s, _, host, play, a, b := splitFixture(t)
	srv := httptest.NewServer(s)
	defer srv.Close()

	ids := func(rel int64) []int64 {
		_, body := do(s, "GET", fmt.Sprintf("/api/releases/%d", rel), host, nil)
		var r struct{ Tracks []struct{ ID int64 } }
		json.Unmarshal(body, &r)
		var out []int64
		for _, t := range r.Tracks {
			out = append(out, t.ID)
		}
		return out
	}
	one, three := ids(a), ids(b) // [One, Two], [Three]

	// A playback account can't open a party to people without accounts.
	if code, _ := do(s, "POST", "/api/parties", play, map[string]any{"access": "link"}); code != 403 {
		t.Errorf("playback account, link party: HTTP %d", code)
	}
	if code, body := do(s, "POST", "/api/parties", host, map[string]any{"invite": []string{"nobody-here"}}); code != 400 || !strings.Contains(string(body), "nobody-here") {
		t.Errorf("inviting an unknown account: %d %s", code, body)
	}
	code, body := do(s, "POST", "/api/parties", host, map[string]any{"name": "  Friday  night ", "tracks": one, "index": 1})
	var st partyState
	json.Unmarshal(body, &st)
	if code != 200 || len(st.ID) != 22 || st.Name != "Friday night" || st.Access != "invite" || st.Control != "host" || st.Index != 1 || st.Playing || st.PosMs != 0 {
		t.Fatalf("create: %d %s", code, body)
	}
	path := "/api/parties/" + st.ID

	// Invite-only: not there for an uninvited account, nor for anyone without one.
	if code, _ := do(s, "POST", path+"/join", play, nil); code != 404 {
		t.Errorf("uninvited join: HTTP %d", code)
	}
	if code, _ := do(s, "POST", path+"/join", "", map[string]any{"name": "x"}); code != 404 {
		t.Errorf("guest join of a private party: HTTP %d", code)
	}
	if code, _ := do(s, "GET", "/api/share/"+st.ID, "", nil); code != 404 {
		t.Errorf("private party as a share link: HTTP %d", code)
	}
	if _, body := do(s, "GET", "/api/parties", play, nil); strings.TrimSpace(string(body)) != "[]" {
		t.Errorf("uninvited account's list: %s", body)
	}
	if code, _ := do(s, "PATCH", path, play, map[string]any{"control": "all"}); code != 404 {
		t.Errorf("uninvited account changing settings: HTTP %d", code)
	}

	// Invited by name: it is on that account's list, and it can come in.
	if code, body := do(s, "PATCH", path, host, map[string]any{"invite": []string{"Listener"}}); code != 200 {
		t.Fatalf("invite: %d %s", code, body)
	}
	if _, body := do(s, "GET", "/api/parties", play, nil); !strings.Contains(string(body), `"invited":true`) || !strings.Contains(string(body), `"title":"Two"`) {
		t.Errorf("invited account's list: %s", body)
	}
	if code, _ := do(s, "GET", path+"/events", play, nil); code != 409 {
		t.Errorf("events before joining: HTTP %d", code)
	}
	if code, body := do(s, "POST", path+"/join", play, nil); code != 200 || !strings.Contains(string(body), `"name":"listener"`) {
		t.Fatalf("invited join: %d %s", code, body)
	}
	do(s, "POST", path+"/join", host, nil)
	hostEv, closeHost := events(t, srv.URL, st.ID, "tok="+host)
	defer closeHost()
	if q := next(t, hostEv, "queue"); len(q["entries"].([]any)) != 2 {
		t.Fatalf("first queue event: %v", q)
	}
	next(t, hostEv, "state")
	playEv, closePlay := events(t, srv.URL, st.ID, "tok="+play)
	defer closePlay()
	next(t, playEv, "state")

	// Only the host steers, until it says otherwise.
	if code, _ := do(s, "POST", path+"/control", play, map[string]any{"op": "play"}); code != 403 {
		t.Errorf("listener steering a host-only party: HTTP %d", code)
	}
	before := time.Now().UnixMilli()
	if code, body := do(s, "POST", path+"/control", host, map[string]any{"op": "play"}); code != 200 {
		t.Fatalf("play: %d %s", code, body)
	}
	got := next(t, playEv, "state")
	for got["playing"] != true {
		got = next(t, playEv, "state")
	}
	if at := int64(got["at"].(float64)); at < before+int64(partyLead/time.Millisecond)-50 || got["posMs"].(float64) != 0 || got["index"].(float64) != 1 {
		t.Errorf("state after play: %v (asked at %d)", got, before)
	}
	if len(got["members"].([]any)) != 2 || got["members"].([]any)[0].(map[string]any)["host"] != true {
		t.Errorf("members: %v", got["members"])
	}
	do(s, "PATCH", path, host, map[string]any{"control": "all"})
	if code, _ := do(s, "POST", path+"/control", play, map[string]any{"op": "pause"}); code != 200 {
		t.Errorf("listener steering once allowed: HTTP %d", code)
	}

	// The queue: add next, move, remove; the current entry is followed.
	do(s, "POST", path+"/control", play, map[string]any{"op": "add", "tracks": three, "next": true}) // One, Two*, Three
	q := next(t, hostEv, "queue")
	titles := func(q map[string]any) string {
		out := ""
		for _, e := range q["entries"].([]any) {
			out += e.(map[string]any)["title"].(string) + " "
		}
		return out
	}
	if titles(q) != "One Two Three " {
		t.Errorf("after add next: %q", titles(q))
	}
	do(s, "POST", path+"/control", host, map[string]any{"op": "move", "from": 1, "to": 0}) // Two*, One, Three
	if q = next(t, hostEv, "queue"); titles(q) != "Two One Three " {
		t.Errorf("after move: %q", titles(q))
	}
	do(s, "POST", path+"/control", host, map[string]any{"op": "remove", "index": 1}) // Two*, Three
	q = next(t, hostEv, "queue")
	var cur partyState
	_, body = do(s, "POST", path+"/join", host, nil)
	json.Unmarshal(body[strings.Index(string(body), `"state":`)+8:len(body)-2], &cur)
	if titles(q) != "Two Three " || cur.Index != 0 || cur.Playing {
		t.Errorf("after remove: %q, state %+v", titles(q), cur)
	}

	// By link: someone without an account joins under a name, hears what is in
	// the queue and nothing else, and can't add to it.
	if code, _ := do(s, "PATCH", path, host, map[string]any{"access": "link"}); code != 200 {
		t.Fatalf("to link access: HTTP %d", code)
	}
	code, body = do(s, "POST", path+"/join", "", map[string]any{"name": "  Sam   from next door "})
	var joined struct {
		Me, Name, Key string
		Guest         bool
	}
	json.Unmarshal(body, &joined)
	if code != 200 || !joined.Guest || joined.Name != "Sam from next door" || len(joined.Key) < 32 || strings.Contains(joined.Me, joined.Key) {
		t.Fatalf("guest join: %d %s", code, body)
	}
	guestEv, closeGuest := events(t, srv.URL, st.ID, "key="+joined.Key)
	defer closeGuest()
	next(t, guestEv, "state")
	if code, _ := do(s, "GET", fmt.Sprintf("/api/share/%s/stream/%d", st.ID, one[1]), "", nil); code != 200 {
		t.Errorf("guest stream of a queued track: HTTP %d", code)
	}
	if code, _ := do(s, "GET", fmt.Sprintf("/api/share/%s/stream/%d", st.ID, one[0]), "", nil); code != 404 {
		t.Errorf("guest stream of a track not in the queue: HTTP %d", code)
	}
	if code, _ := do(s, "GET", fmt.Sprintf("/api/stream/%d", one[1]), "", nil); code != 401 {
		t.Errorf("guest on the library's own stream: HTTP %d", code)
	}
	req := httptest.NewRequest("POST", path+"/control", strings.NewReader(`{"op":"seek","posMs":900}`))
	req.Header.Set("X-Party-Key", joined.Key)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Errorf("guest seek in an everyone-steers party: HTTP %d %s", rec.Code, rec.Body)
	}
	req = httptest.NewRequest("POST", path+"/control", strings.NewReader(fmt.Sprintf(`{"op":"add","tracks":[%d]}`, one[0])))
	req.Header.Set("X-Party-Key", joined.Key)
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Errorf("guest adding from the library: HTTP %d", rec.Code)
	}

	// Back to invited accounts only: the guest is shown out.
	do(s, "PATCH", path, host, map[string]any{"access": "invite"})
	next(t, guestEv, "end")
	if code, _ := do(s, "GET", fmt.Sprintf("/api/share/%s/stream/%d", st.ID, one[1]), "", nil); code != 404 {
		t.Errorf("guest stream after the party went private: HTTP %d", code)
	}

	// Only the host ends it; then it is gone for everyone.
	if code, _ := do(s, "DELETE", path, play, nil); code != 403 {
		t.Errorf("listener ending the party: HTTP %d", code)
	}
	if code, _ := do(s, "DELETE", path, host, nil); code != 200 {
		t.Errorf("host ending the party: HTTP %d", code)
	}
	next(t, playEv, "end")
	if code, _ := do(s, "POST", path+"/join", play, nil); code != 404 {
		t.Errorf("join after the end: HTTP %d", code)
	}
}

// The party moves on by itself when a track runs out.
func TestPartyAdvances(t *testing.T) {
	h := newPartyHub()
	p := &party{id: "x", queue: []partyEntry{{TID: 1, DurationMs: 1150}, {TID: 2, DurationMs: 60000}}, members: map[string]*partyMember{}, subs: map[*partySub]bool{}}
	sub := &partySub{ch: make(chan []byte, 8), member: &partyMember{key: "u:1"}}
	p.subs[sub] = true
	h.mu.Lock()
	h.parties["x"] = p
	p.set(h.now(), 0, 1000, true) // 150 ms of the track left, starting after the lead
	h.arm(p)
	h.mu.Unlock()
	start := time.Now()
	select {
	case msg := <-sub.ch:
		took := time.Since(start)
		if !strings.Contains(string(msg), `"index":1`) || !strings.Contains(string(msg), `"posMs":0`) || !strings.Contains(string(msg), `"playing":true`) {
			t.Errorf("after the first track: %s", msg)
		}
		if want := partyLead + 150*time.Millisecond; took < want-20*time.Millisecond || took > want+400*time.Millisecond {
			t.Errorf("moved on after %v, want about %v", took, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the party did not move on")
	}
}
