package sessions

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func newTestStore() *Store {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // no cleanup loop in tests
	st := New(ctx)
	t0 := time.UnixMilli(1_700_000_000_000)
	st.now = func() time.Time { t0 = t0.Add(time.Millisecond); return t0 }
	return st
}

func mustCreate(t *testing.T, st *Store, o Options) string {
	t.Helper()
	id, err := st.Create(o)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func names(evs []Event) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.Name
	}
	return out
}

func TestStampKeepsKeyOrder(t *testing.T) {
	got := string(stamp(map[string]any{"a": 1}, 5))
	if got != `{"a":1,"_ts":5}` {
		t.Fatalf("stamp map = %s", got)
	}
	type ordered struct {
		Z string `json:"z"`
		A string `json:"a"`
	}
	if got := string(stamp(ordered{"1", "2"}, 7)); got != `{"z":"1","a":"2","_ts":7}` {
		t.Fatalf("stamp struct = %s", got)
	}
	if got := string(stamp(struct{}{}, 9)); got != `{"_ts":9}` {
		t.Fatalf("stamp empty = %s", got)
	}
}

func TestReplayAndLiveEvents(t *testing.T) {
	st := newTestStore()
	id := mustCreate(t, st, Options{Provider: "logos-local", Mode: "proposal", SelectedGroups: []string{"structure"}})
	st.Emit(id, "step", map[string]any{"step": "upload"}, -1)

	info, replay, sub, running, ok := st.Subscribe(id)
	if !ok || !running {
		t.Fatalf("subscribe ok=%v running=%v", ok, running)
	}
	if info.Provider != "logos-local" || len(info.SelectedGroups) != 1 {
		t.Fatalf("info = %+v", info)
	}
	if len(replay) != 1 || replay[0].Name != "step" {
		t.Fatalf("replay = %v", names(replay))
	}

	st.Emit(id, "check-tokens", map[string]any{"groupId": "structure", "tokens": 10}, -1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	live := sub.Next(ctx)
	if len(live) != 1 || live[0].Name != "check-tokens" {
		t.Fatalf("live = %v", names(live))
	}
	var payload map[string]any
	if err := json.Unmarshal(live[0].Data, &payload); err != nil || payload["_ts"] == nil {
		t.Fatalf("live payload %s err %v", live[0].Data, err)
	}
}

func TestRetryGuardDropsStaleAttempt(t *testing.T) {
	st := newTestStore()
	id := mustCreate(t, st, Options{RetryCount: 0})
	_, _, oldSub, _, _ := st.Subscribe(id)

	if err := st.CreateWithID(id, Options{RetryCount: 1}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if got := names(oldSub.Next(ctx)); len(got) != 1 || got[0] != "retry" {
		t.Fatalf("old subscriber got %v, want [retry]", got)
	}

	st.Emit(id, "step", map[string]any{"step": "old"}, 0) // stale attempt
	st.Emit(id, "step", map[string]any{"step": "new"}, 1) // current attempt
	st.SetStatus(id, "error", 0)                          // stale attempt must not finish it
	if !st.Active(id) {
		t.Fatal("stale SetStatus finished the new attempt")
	}
	_, replay, _, _, _ := st.Subscribe(id)
	if len(replay) != 1 || string(replay[0].Data) == "" {
		t.Fatalf("replay = %v", names(replay))
	}
	var p map[string]any
	_ = json.Unmarshal(replay[0].Data, &p)
	if p["step"] != "new" {
		t.Fatalf("replayed %v, want the new attempt", p)
	}
}

func TestFinishPrunesTransientEvents(t *testing.T) {
	st := newTestStore()
	id := mustCreate(t, st, Options{})
	for i := 0; i < 3; i++ {
		st.Emit(id, "check-thinking", map[string]any{"groupId": "a", "text": i}, -1)
		st.Emit(id, "check-thinking", map[string]any{"groupId": "b", "text": i}, -1)
		st.Emit(id, "merge-tokens", map[string]any{"tokens": i}, -1)
	}
	st.Emit(id, "check-complete", map[string]any{"groupId": "a"}, -1)
	st.Emit(id, "complete", map[string]any{}, -1)
	st.SetStatus(id, "done", -1)

	if st.Active(id) {
		t.Fatal("session still active after done")
	}
	st.Emit(id, "late", map[string]any{}, -1) // ignored after finish
	_, replay, _, running, _ := st.Subscribe(id)
	if running {
		t.Fatal("running after done")
	}
	got := names(replay)
	want := []string{"check-thinking", "check-thinking", "merge-tokens", "check-complete", "complete"}
	if len(got) != len(want) {
		t.Fatalf("replay = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("replay = %v, want %v", got, want)
		}
	}
	// The kept transient events are the last ones per source.
	var last map[string]any
	_ = json.Unmarshal(replay[0].Data, &last)
	if last["text"] != float64(2) {
		t.Fatalf("kept %v, want the last thinking event", last)
	}
}

func TestCancel(t *testing.T) {
	st := newTestStore()
	id := mustCreate(t, st, Options{})
	cancelled := false
	if !st.SetCancel(id, 0, func() { cancelled = true }) {
		t.Fatal("SetCancel refused a running session")
	}
	if !st.Cancel(id, "Review cancelled") {
		t.Fatal("Cancel returned false")
	}
	if !cancelled || st.Active(id) {
		t.Fatalf("cancelled=%v active=%v", cancelled, st.Active(id))
	}
	if st.Cancel(id, "again") {
		t.Fatal("second Cancel returned true")
	}
	_, replay, _, _, _ := st.Subscribe(id)
	if got := names(replay); len(got) != 1 || got[0] != "error" {
		t.Fatalf("replay = %v, want [error]", got)
	}
}

func TestUnknownSession(t *testing.T) {
	st := newTestStore()
	if _, _, _, _, ok := st.Subscribe("missing"); ok {
		t.Fatal("subscribe to unknown session succeeded")
	}
	st.Emit("missing", "x", nil, -1)
	if st.Active("missing") {
		t.Fatal("unknown session active")
	}
}

func TestFinishHasOneWinner(t *testing.T) {
	st := newTestStore()
	id := mustCreate(t, st, Options{})
	if !st.Cancel(id, "Cancelled by user") {
		t.Fatal("cancel lost against nobody")
	}
	if st.Finish(id, "done", 0, NamedEvent{"result", map[string]any{}}, NamedEvent{"done", map[string]any{}}) {
		t.Fatal("result won after cancel")
	}
	_, replay, _, _, _ := st.Subscribe(id)
	if got := names(replay); len(got) != 1 || got[0] != "error" {
		t.Fatalf("replay = %v, want [error]", got)
	}

	id2 := mustCreate(t, st, Options{})
	if !st.Finish(id2, "done", 0, NamedEvent{"result", map[string]any{}}, NamedEvent{"done", map[string]any{}}) {
		t.Fatal("result lost against nobody")
	}
	if st.Cancel(id2, "late") {
		t.Fatal("cancel won after result")
	}
	_, replay, _, _, _ = st.Subscribe(id2)
	if got := names(replay); len(got) != 2 || got[0] != "result" || got[1] != "done" {
		t.Fatalf("replay = %v, want [result done]", got)
	}
}

func TestEvictionKeepsRunningAndClosesStreams(t *testing.T) {
	st := newTestStore()
	first := mustCreate(t, st, Options{}) // running, oldest
	done := mustCreate(t, st, Options{})
	st.SetStatus(done, "done", -1)
	_, _, sub, _, _ := st.Subscribe(done)
	for len(st.All()) < maxSessions {
		mustCreate(t, st, Options{})
	}
	mustCreate(t, st, Options{}) // at the cap: evicts the oldest finished session
	if _, err := st.Create(Options{}); err != ErrBusy {
		t.Fatalf("all sessions active: got %v, want ErrBusy", err)
	}
	if st.Get(first) == nil {
		t.Fatal("running session was evicted")
	}
	if st.Get(done) != nil {
		t.Fatal("finished session was not evicted")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if got := sub.Next(ctx); got != nil || ctx.Err() != nil {
		t.Fatalf("stream of the evicted session did not end: %v, ctx %v", got, ctx.Err())
	}
}

// The outcome is saved between Reserve and Publish: a cancel in between loses,
// the review counts as active and streams see the result only after Publish.
func TestReserveThenPublish(t *testing.T) {
	st := newTestStore()
	id := mustCreate(t, st, Options{})
	_, _, sub, _, _ := st.Subscribe(id)
	if !st.Reserve(id, 0) {
		t.Fatal("reserve lost against nobody")
	}
	if st.Cancel(id, "Cancelled by user") || st.Reserve(id, 0) {
		t.Fatal("second final transition won during finishing")
	}
	st.Emit(id, "check-tokens", map[string]any{}, -1) // dropped while finishing
	if !st.Active(id) {
		t.Fatal("finishing session not active")
	}
	if _, _, _, running, _ := st.Subscribe(id); !running {
		t.Fatal("finishing session reported as ended")
	}
	st.Publish(id, "done", NamedEvent{"result", map[string]any{}}, NamedEvent{"done", map[string]any{}})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if got := names(sub.Next(ctx)); len(got) != 2 || got[0] != "result" || got[1] != "done" {
		t.Fatalf("stream got %v, want [result done]", got)
	}
	if st.Active(id) {
		t.Fatal("published session still active")
	}
}

// Cleanup removes finished sessions after the grace time, never active ones.
func TestCleanupKeepsActiveSessions(t *testing.T) {
	st := newTestStore()
	now := time.UnixMilli(1_700_000_000_000)
	st.now = func() time.Time { return now }
	running := mustCreate(t, st, Options{})
	finished := mustCreate(t, st, Options{})
	st.Finish(finished, "done", -1)
	now = now.Add(5 * time.Hour)
	st.cleanup()
	if st.Get(running) == nil {
		t.Fatal("cleanup removed a running session")
	}
	if st.Get(finished) != nil {
		t.Fatal("cleanup kept a finished session")
	}
}

// The pipeline must not start for a session that was cancelled or removed
// (account erasure) after it was created, or for another attempt.
func TestSetCancelRefusesEndedSessions(t *testing.T) {
	st := newTestStore()
	noop := func() {}
	cancelled := mustCreate(t, st, Options{})
	st.Cancel(cancelled, "Cancelled by user")
	removed := mustCreate(t, st, Options{})
	st.Remove(removed)
	other := mustCreate(t, st, Options{RetryCount: 2})
	if st.SetCancel(cancelled, 0, noop) || st.SetCancel(removed, 0, noop) || st.SetCancel(other, 1, noop) {
		t.Fatal("SetCancel accepted an ended, removed or other attempt")
	}
	if !st.SetCancel(other, 2, noop) {
		t.Fatal("SetCancel refused the current attempt")
	}
}
