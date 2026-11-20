package ls26uplink

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"
)

// memoryStore exists only in tests. Production must have a ready MySQL schema.
type memoryStore struct {
	mu   sync.Mutex
	rows map[string]Record
	now  time.Time
}

func memory() *memoryStore { return &memoryStore{rows: map[string]Record{}, now: time.Now().UTC()} }
func copyRecord(r Record) Record {
	if r.Reply != nil {
		v := *r.Reply
		r.Reply = &v
	}
	return r
}
func (m *memoryStore) Reserve(_ context.Context, r Record) (Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := validateRecord(r, m.now); e != nil {
		return Record{}, false, e
	}
	if old, ok := m.rows[r.Key]; ok {
		if immutableFingerprint(old) != immutableFingerprint(r) {
			return copyRecord(old), false, ErrConflict
		}
		return copyRecord(old), false, nil
	}
	if expired(r, m.now) {
		return Record{}, false, ErrExpired
	}
	for _, old := range m.rows {
		if old.SessionID == r.SessionID && old.RunID == r.RunID {
			return Record{}, false, ErrConflict
		}
	}
	m.rows[r.Key] = copyRecord(r)
	return copyRecord(r), true, nil
}
func (m *memoryStore) Get(_ context.Context, key string) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[key]
	if !ok {
		return Record{}, ErrNotFound
	}
	return copyRecord(r), nil
}
func (m *memoryStore) GetByRun(_ context.Context, session, run string) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.SessionID == session && r.RunID == run {
			return copyRecord(r), nil
		}
	}
	return Record{}, ErrNotFound
}
func (m *memoryStore) Next(_ context.Context, s Scope, n int) ([]Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !validScope(s) || n < 1 || n > 32 {
		return nil, ErrInvalid
	}
	out := []Record{}
	for _, r := range m.rows {
		if r.Scope == s && r.State == StateAccepted && !expired(r, m.now) {
			out = append(out, copyRecord(r))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	if len(out) > n {
		out = out[:n]
	}
	return out, nil
}
func (m *memoryStore) mutate(key string, fn func(Record) (Record, bool, error)) (Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[key]
	if !ok {
		return Record{}, false, ErrNotFound
	}
	n, f, e := fn(copyRecord(r))
	if e == nil {
		m.rows[key] = copyRecord(n)
	}
	return n, f, e
}
func (m *memoryStore) SetReply(_ context.Context, k, p string, v Reply) (Record, error) {
	r, _, e := m.mutate(k, func(r Record) (Record, bool, error) { n, e := setReply(r, p, v, m.now); return n, false, e })
	return r, e
}
func (m *memoryStore) ClaimOutput(_ context.Context, k, p, l string) (Record, bool, error) {
	return m.mutate(k, func(r Record) (Record, bool, error) { return claimOutput(r, p, l, m.now) })
}
func (m *memoryStore) Cancel(_ context.Context, k, p, why string) (Record, error) {
	r, _, e := m.mutate(k, func(r Record) (Record, bool, error) { n, e := cancel(r, p, why); return n, false, e })
	return r, e
}
func (m *memoryStore) Close() error { return nil }

var _ Store = (*memoryStore)(nil)

func fixture(now time.Time) Record {
	s := Scope{UserID: "owner", TenantID: "tenant", ProductID: "product", DeviceID: "device", RobotDeviceID: "robot", SourceNodeID: "node"}
	r := Record{Scope: s, SessionID: "session", ClientTurnID: "turn", RunID: "run", TurnID: "turn", UtteranceID: "utterance", Revision: 1, Epochs: Epochs{1, 1, 1, 1, 1}, LiveProcessID: "process-1", Owner: "impo", Proof: "REPLACE_WITH_PRIVATE_CREDENTIAL", Text: "查询设备状态", AcceptedAt: now.Format(time.RFC3339Nano), DeadlineAt: now.Add(time.Minute).Format(time.RFC3339Nano), State: StateAccepted}
	r.Key = CanonicalKey(s, r.SessionID, r.ClientTurnID)
	r.TextSHA256 = textHash(r.Text)
	return r
}
func replyFixture() Reply {
	return Reply{ParentID: "parent", MessageID: "message", Text: "设备在线", TextSHA256: textHash("设备在线")}
}
func reserve(t *testing.T, m *memoryStore) Record {
	t.Helper()
	r := fixture(m.now)
	if _, fresh, e := m.Reserve(t.Context(), r); e != nil || !fresh {
		t.Fatalf("reserve fresh=%v err=%v", fresh, e)
	}
	return r
}

func TestReserveImmutableIdentityAndConflict(t *testing.T) {
	m := memory()
	r := reserve(t, m)
	if _, fresh, e := m.Reserve(t.Context(), r); e != nil || fresh {
		t.Fatal(fresh, e)
	}
	mutations := []func(*Record){func(r *Record) { r.Text = "其他命令"; r.TextSHA256 = textHash(r.Text) }, func(r *Record) { r.Revision++ }, func(r *Record) { r.Epochs.AudioEpoch++ }, func(r *Record) { r.CaptureFence++ }, func(r *Record) { r.LiveProcessID = "new-process" }, func(r *Record) { r.Proof = "abcdef0123456789abcdef0123456789" }}
	for _, change := range mutations {
		n := r
		change(&n)
		if _, _, e := m.Reserve(t.Context(), n); !errors.Is(e, ErrConflict) {
			t.Fatalf("conflict: %v", e)
		}
	}
	n := r
	n.Key = "other-key"
	if _, _, e := m.Reserve(t.Context(), n); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
}

func TestValidateRejectsMalformedAdmission(t *testing.T) {
	m := memory()
	for name, change := range map[string]func(*Record){"owner": func(r *Record) { r.Owner = "lifelike" }, "epoch": func(r *Record) { r.Epochs.MediaEpoch = 0 }, "hash": func(r *Record) { r.TextSHA256 = "bad" }, "future": func(r *Record) { r.AcceptedAt = m.now.Add(time.Hour).Format(time.RFC3339Nano) }, "window": func(r *Record) { r.DeadlineAt = m.now.Add(121 * time.Second).Format(time.RFC3339Nano) }, "state": func(r *Record) { r.State = StateOutputIntent }, "reply": func(r *Record) { v := replyFixture(); r.Reply = &v }, "proof": func(r *Record) { r.Proof = "short" }} {
		t.Run(name, func(t *testing.T) {
			r := fixture(m.now)
			change(&r)
			if _, _, e := m.Reserve(t.Context(), r); !errors.Is(e, ErrInvalid) {
				t.Fatal(e)
			}
		})
	}
}

func TestReplyProofDeadlineAndSingleMessage(t *testing.T) {
	m := memory()
	r := reserve(t, m)
	v := replyFixture()
	if _, e := m.SetReply(t.Context(), r.Key, "wrong-proof", v); !errors.Is(e, ErrUnauthorized) {
		t.Fatal(e)
	}
	if _, e := m.SetReply(t.Context(), r.Key, r.Proof, v); e != nil {
		t.Fatal(e)
	}
	if _, e := m.SetReply(t.Context(), r.Key, r.Proof, v); e != nil {
		t.Fatal(e)
	}
	v.MessageID = "other"
	if _, e := m.SetReply(t.Context(), r.Key, r.Proof, v); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	row, _ := m.Get(t.Context(), r.Key)
	row.Reply.Text = "mutated"
	again, _ := m.Get(t.Context(), r.Key)
	if again.Reply.Text == "mutated" {
		t.Fatal("mutable alias")
	}
}

func TestClaimOnceProcessFenceAndExpiry(t *testing.T) {
	m := memory()
	r := reserve(t, m)
	m.SetReply(t.Context(), r.Key, r.Proof, replyFixture())
	if _, _, e := m.ClaimOutput(t.Context(), r.Key, r.Proof, "restarted"); !errors.Is(e, ErrProcessMismatch) {
		t.Fatal(e)
	}
	if row, fresh, e := m.ClaimOutput(t.Context(), r.Key, r.Proof, r.LiveProcessID); e != nil || !fresh || row.State != StateOutputIntent {
		t.Fatal(row.State, fresh, e)
	}
	if _, fresh, e := m.ClaimOutput(t.Context(), r.Key, r.Proof, r.LiveProcessID); e != nil || fresh {
		t.Fatal(fresh, e)
	}
	m.now = m.now.Add(2 * time.Minute)
	if _, fresh, e := m.Reserve(t.Context(), r); e != nil || fresh {
		t.Fatal("existing intent must stay consumed", e)
	}
	rows, e := m.Next(t.Context(), r.Scope, 1)
	if e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
}

func TestExpiredPendingCannotAcceptOrClaim(t *testing.T) {
	for _, ready := range []bool{false, true} {
		m := memory()
		r := reserve(t, m)
		if ready {
			m.SetReply(t.Context(), r.Key, r.Proof, replyFixture())
		}
		m.now = m.now.Add(time.Minute)
		if ready {
			if _, _, e := m.ClaimOutput(t.Context(), r.Key, r.Proof, r.LiveProcessID); !errors.Is(e, ErrExpired) {
				t.Fatal(e)
			}
		} else {
			if _, e := m.SetReply(t.Context(), r.Key, r.Proof, replyFixture()); !errors.Is(e, ErrExpired) {
				t.Fatal(e)
			}
		}
		rows, _ := m.Next(t.Context(), r.Scope, 32)
		if len(rows) != 0 {
			t.Fatal(rows)
		}
	}
}

func TestCancelRaceCannotResurrect(t *testing.T) {
	for i := 0; i < 100; i++ {
		m := memory()
		r := reserve(t, m)
		var wg sync.WaitGroup
		wg.Add(3)
		go func() { defer wg.Done(); m.SetReply(context.Background(), r.Key, r.Proof, replyFixture()) }()
		go func() { defer wg.Done(); m.ClaimOutput(context.Background(), r.Key, r.Proof, r.LiveProcessID) }()
		go func() { defer wg.Done(); m.Cancel(context.Background(), r.Key, r.Proof, "barge_in") }()
		wg.Wait()
		row, _ := m.Get(t.Context(), r.Key)
		if row.State != StateCancelled {
			t.Fatal(row.State)
		}
		if _, e := m.SetReply(t.Context(), r.Key, r.Proof, replyFixture()); !errors.Is(e, ErrTerminal) {
			t.Fatal(e)
		}
		if _, fresh, e := m.ClaimOutput(t.Context(), r.Key, r.Proof, r.LiveProcessID); e == nil || fresh {
			t.Fatal(fresh, e)
		}
	}
}

func TestNextExactScopeAndRunLookup(t *testing.T) {
	m := memory()
	r := reserve(t, m)
	rows, e := m.Next(t.Context(), r.Scope, 1)
	if e != nil || len(rows) != 1 {
		t.Fatal(rows, e)
	}
	s := r.Scope
	s.SourceNodeID = "other"
	rows, e = m.Next(t.Context(), s, 1)
	if e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
	if _, e = m.Next(t.Context(), s, 33); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	row, e := m.GetByRun(t.Context(), r.SessionID, r.RunID)
	if e != nil || row.Key != r.Key {
		t.Fatal(row, e)
	}
	if _, e = m.GetByRun(t.Context(), "other", r.RunID); !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
	n := r
	n.ClientTurnID = "other"
	n.Key = CanonicalKey(n.Scope, n.SessionID, n.ClientTurnID)
	if _, _, e := m.Reserve(t.Context(), n); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
}
