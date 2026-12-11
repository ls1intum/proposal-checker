// Package sessions is the in-memory store of running reviews with SSE replay
// (port of src/lib/sessions.ts).
package sessions

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	sessionTTL          = time.Hour
	completedSessionTTL = 10 * time.Minute
	maxSessions         = 50
)

var transientEvents = map[string]bool{"check-thinking": true, "merge-thinking": true, "check-tokens": true, "merge-tokens": true}

// Event is one stored SSE event. Data is the JSON payload including _ts.
type Event struct {
	Name string
	Data json.RawMessage
	TS   int64
}

// Subscriber receives events in order. Events are queued without limit so a
// slow client never blocks the pipeline; the queue is dropped on unsubscribe.
type Subscriber struct {
	mu     sync.Mutex
	queue  []Event
	closed bool
	notify chan struct{}
}

func newSubscriber() *Subscriber { return &Subscriber{notify: make(chan struct{}, 1)} }

func (s *Subscriber) push(e Event) {
	s.mu.Lock()
	s.queue = append(s.queue, e)
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// close ends the subscription; Next returns nil once the queue is empty.
func (s *Subscriber) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// Next waits for the next batch of events. It returns nil when ctx ends or
// the session was removed.
func (s *Subscriber) Next(ctx context.Context) []Event {
	for {
		s.mu.Lock()
		if len(s.queue) > 0 {
			q := s.queue
			s.queue = nil
			s.mu.Unlock()
			return q
		}
		if s.closed {
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil
		case <-s.notify:
		}
	}
}

// Options are the fields set when a session is created.
type Options struct {
	UserID, UserEmail, UserName string
	Provider                    string
	Model                       string
	Mode                        string
	SelectedGroups              []string
	FileName                    string
	RetryCount                  int
	SupervisorID, StudentID     string
}

// Session is one review run.
type Session struct {
	ID string
	Options
	CreatedAt time.Time

	mu     sync.Mutex
	status string
	events []Event
	subs   map[*Subscriber]bool
	cancel context.CancelFunc
}

// Status returns running, done or error.
func (s *Session) Status() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Store holds all sessions.
type Store struct {
	mu       sync.Mutex
	sessions map[string]*Session
	now      func() time.Time
}

// New creates a store and starts the 5-minute cleanup loop until ctx ends.
func New(ctx context.Context) *Store {
	st := &Store{sessions: map[string]*Session{}, now: time.Now}
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				st.cleanup()
			}
		}
	}()
	return st
}

func (st *Store) cleanup() {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	for id, s := range st.sessions {
		ttl := completedSessionTTL
		if s.Status() == "running" {
			ttl = sessionTTL
		}
		if now.Sub(s.CreatedAt) > ttl {
			st.removeLocked(id)
		}
	}
}

// removeLocked deletes a session and ends its open streams.
func (st *Store) removeLocked(id string) {
	s := st.sessions[id]
	if s == nil {
		return
	}
	s.mu.Lock()
	for sub := range s.subs {
		sub.close()
	}
	s.subs = map[*Subscriber]bool{}
	s.mu.Unlock()
	delete(st.sessions, id)
}

// evictIfNeeded removes the oldest finished session at the cap. Running
// sessions are never evicted (their pipelines still send events).
func (st *Store) evictIfNeeded() {
	if len(st.sessions) < maxSessions {
		return
	}
	var oldest *Session
	for _, s := range st.sessions {
		if s.Status() == "running" {
			continue
		}
		if oldest == nil || s.CreatedAt.Before(oldest.CreatedAt) {
			oldest = s
		}
	}
	if oldest != nil {
		st.removeLocked(oldest.ID)
	}
}

func (st *Store) build(id string, o Options) *Session {
	return &Session{ID: id, Options: o, CreatedAt: st.now(), status: "running", subs: map[*Subscriber]bool{}}
}

// Create makes a new running session and returns its id.
func (st *Store) Create(o Options) string {
	id := uuid.NewString()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.evictIfNeeded()
	st.sessions[id] = st.build(id, o)
	return id
}

// CreateWithID replaces a session (retry). Old subscribers get a "retry" event.
func (st *Store) CreateWithID(id string, o Options) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if old := st.sessions[id]; old != nil {
		old.mu.Lock()
		ev := Event{Name: "retry", Data: json.RawMessage(`{"message":"Review is being retried"}`)}
		for sub := range old.subs {
			sub.push(ev)
		}
		old.subs = map[*Subscriber]bool{}
		old.mu.Unlock()
		delete(st.sessions, id)
	}
	st.evictIfNeeded()
	st.sessions[id] = st.build(id, o)
}

// Get returns a session or nil.
func (st *Store) Get(id string) *Session {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sessions[id]
}

// All returns all sessions, newest first.
func (st *Store) All() []*Session {
	st.mu.Lock()
	out := make([]*Session, 0, len(st.sessions))
	for _, s := range st.sessions {
		out = append(out, s)
	}
	st.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

// SetCancel stores the function that aborts the running pipeline.
func (st *Store) SetCancel(id string, cancel context.CancelFunc) {
	if s := st.Get(id); s != nil {
		s.mu.Lock()
		s.cancel = cancel
		s.mu.Unlock()
	}
}

// Cancel ends a running session with an error event and aborts its pipeline.
// It reports false when the session already finished (the other side won).
func (st *Store) Cancel(id, reason string) bool {
	s := st.Get(id)
	if s == nil {
		return false
	}
	if !st.Finish(id, "error", -1, NamedEvent{"error", map[string]any{"error": reason}}) {
		return false
	}
	s.mu.Lock()
	c := s.cancel
	s.mu.Unlock()
	if c != nil {
		c()
	}
	return true
}

// NamedEvent is an event for Finish.
type NamedEvent struct {
	Name string
	Data any
}

// Finish atomically emits the final events and moves a running session to
// status. Only the first caller wins; it returns false for every later one,
// and when expectedRetry >= 0 does not match the current attempt.
func (st *Store) Finish(id, status string, expectedRetry int, events ...NamedEvent) bool {
	s := st.Get(id)
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != "running" || (expectedRetry >= 0 && s.RetryCount != expectedRetry) {
		return false
	}
	for _, e := range events {
		st.emitLocked(s, e.Name, e.Data)
	}
	s.status = status
	s.pruneLocked()
	return true
}

// stamp turns data into a JSON object and appends _ts, keeping the key order.
func stamp(data any, ts int64) json.RawMessage {
	b, err := json.Marshal(data)
	if err != nil || len(b) == 0 || b[0] != '{' {
		if err != nil {
			b = []byte("null")
		}
		b = append(append([]byte(`{"value":`), b...), '}')
	}
	tsPart := `"_ts":` + strconv.FormatInt(ts, 10) + `}`
	if string(b) == "{}" {
		return json.RawMessage("{" + tsPart)
	}
	out := make([]byte, 0, len(b)+len(tsPart)+1)
	out = append(out, b[:len(b)-1]...)
	out = append(out, ',')
	out = append(out, tsPart...)
	return out
}

// Emit stores and broadcasts an event. It is a no-op once the session is
// finished, or when expectedRetry >= 0 and the session moved to another attempt.
func (st *Store) Emit(id, event string, data any, expectedRetry int) {
	s := st.Get(id)
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != "running" || (expectedRetry >= 0 && s.RetryCount != expectedRetry) {
		return
	}
	st.emitLocked(s, event, data)
}

func (st *Store) emitLocked(s *Session, event string, data any) {
	ts := st.now().UnixMilli()
	ev := Event{Name: event, Data: stamp(data, ts), TS: ts}
	s.events = append(s.events, ev)
	for sub := range s.subs {
		sub.push(ev)
	}
}

// SetStatus finishes a session without final events (see Finish).
func (st *Store) SetStatus(id, status string, expectedRetry int) bool {
	return st.Finish(id, status, expectedRetry)
}

// pruneLocked drops transient events except the last one per source.
func (s *Session) pruneLocked() {
	seen := map[string]bool{}
	keep := make([]bool, len(s.events))
	for i := len(s.events) - 1; i >= 0; i-- {
		e := s.events[i]
		keep[i] = true
		if !transientEvents[e.Name] {
			continue
		}
		var g struct {
			GroupID any `json:"groupId"`
		}
		_ = json.Unmarshal(e.Data, &g)
		key := e.Name + ":" + groupKey(g.GroupID)
		if seen[key] {
			keep[i] = false
		} else {
			seen[key] = true
		}
	}
	out := s.events[:0:0]
	for i, e := range s.events {
		if keep[i] {
			out = append(out, e)
		}
	}
	s.events = out
}

func groupKey(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

// SessionInfo is the first event sent to every subscriber.
type SessionInfo struct {
	StartTime      int64    `json:"startTime"`
	Provider       string   `json:"provider"`
	Mode           string   `json:"mode"`
	SelectedGroups []string `json:"selectedGroups"`
}

// Subscribe returns the session info, the replay snapshot and a live subscriber.
// running reports whether the session was still running at subscribe time.
func (st *Store) Subscribe(id string) (info SessionInfo, replay []Event, sub *Subscriber, running bool, ok bool) {
	s := st.Get(id)
	if s == nil {
		return info, nil, nil, false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	groups := s.SelectedGroups
	if groups == nil {
		groups = []string{}
	}
	info = SessionInfo{StartTime: s.CreatedAt.UnixMilli(), Provider: s.Provider, Mode: s.Mode, SelectedGroups: groups}
	replay = append([]Event(nil), s.events...)
	sub = newSubscriber()
	s.subs[sub] = true
	return info, replay, sub, s.status == "running", true
}

// Unsubscribe removes a subscriber. The pipeline keeps running.
func (st *Store) Unsubscribe(id string, sub *Subscriber) {
	if s := st.Get(id); s != nil {
		s.mu.Lock()
		delete(s.subs, sub)
		s.mu.Unlock()
	}
}

// Active reports whether a review has a running in-memory worker.
func (st *Store) Active(id string) bool {
	s := st.Get(id)
	return s != nil && s.Status() == "running"
}
