package reviews_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
	"github.com/StuHelper/stuhelper-reviews/postgres"
)

type gatedInteractionRepository struct {
	r.Repository
	lock func(context.Context, r.Transaction, string) error
}

func (repo gatedInteractionRepository) Transaction(ctx context.Context, run func(r.Transaction) error) error {
	return repo.Repository.Transaction(ctx, func(tx r.Transaction) error {
		return run(gatedInteractionTransaction{tx, repo.lock, ctx})
	})
}

type gatedInteractionTransaction struct {
	r.Transaction
	lock func(context.Context, r.Transaction, string) error
	ctx  context.Context
}

func (tx gatedInteractionTransaction) Lock(key string) error {
	return tx.lock(tx.ctx, tx.Transaction, key)
}

func TestConcurrentVoteAndReplyUseSameDiscussionLockOrder(t *testing.T) {
	f := fixture(t)
	root := create(t, f, "shared-discussion", input("course", "autumn", 4))
	repo := f.service.Repo
	replyLockedRoot, voteAttemptedRoot := make(chan struct{}), make(chan struct{})
	type actionKey struct{}
	p := r.Principal{Subject: "same-member"}
	f.service.Repo = gatedInteractionRepository{repo, func(ctx context.Context, tx r.Transaction, key string) error {
		switch {
		case key == root.ID && ctx.Value(actionKey{}) == "vote":
			close(voteAttemptedRoot)
		case key == root.ID && ctx.Value(actionKey{}) == "reply":
			if err := tx.Lock(key); err != nil {
				return err
			}
			close(replyLockedRoot)
			select {
			case <-voteAttemptedRoot:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return tx.Lock(key)
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	replies, votes := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := f.service.Reply(context.WithValue(ctx, actionKey{}, "reply"), p, root.ID, "reply-key",
			r.Input{Kind: "reply", TargetID: "course", Body: "Concurrent reply"})
		replies <- err
	}()
	select {
	case <-replyLockedRoot:
	case err := <-replies:
		t.Fatalf("reply exited before acquiring discussion lock: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go func() {
		_, err := f.service.Action(context.WithValue(ctx, actionKey{}, "vote"), p, root.ID, "vote-key",
			r.Action{Action: "vote", Vote: 1})
		votes <- err
	}()
	if err := <-replies; err != nil {
		t.Errorf("concurrent reply: %v", err)
	}
	if err := <-votes; err != nil {
		t.Errorf("concurrent vote: %v", err)
	}
	f.service.Repo = repo
	view, err := f.service.Get(t.Context(), p, root.ID)
	if err != nil || view.MyVote != 1 {
		t.Fatalf("vote did not persist: %+v %v", view, err)
	}
	page, err := f.service.List(t.Context(), p, r.Filter{Kind: "reply", RootID: root.ID, Limit: 10})
	if err != nil || len(page.Items) != 1 || page.Items[0].Body != "Concurrent reply" {
		t.Fatalf("reply did not persist: %+v %v", page, err)
	}
}

func TestCancelVoteOnHiddenContentReturnsOnlyOwnReceipt(t *testing.T) {
	f := fixture(t)
	ctx := t.Context()
	entry := create(t, f, "Hidden-review", input("course", "autumn", 4))
	owner := r.Principal{Subject: "vote-owner"}
	if _, err := f.service.Action(ctx, owner, entry.ID, "owned-vote", r.Action{Action: "vote", Vote: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Action(ctx, student, entry.ID, "withdraw-entry", r.Action{Action: "withdraw", Revision: 1}); err != nil {
		t.Fatal(err)
	}
	publicID := publicEntryID(t, f.service, entry.ID)
	f.access.revoked = true
	caller := r.Principal{Subject: "unrelated"}
	handler := httpapi.Handler{Service: f.service, Authenticate: func(*http.Request) (r.Principal, error) {
		return caller, nil
	}}.Routes()
	cancel := func(key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/reviews/"+publicID+"/actions",
			strings.NewReader(`{"action":"vote","vote":0}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("Origin", "http://example.com")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	countVoteEvents := func(want int) {
		t.Helper()
		db := f.service.Repo.(*postgres.Repository).DB
		var count int
		err := db.QueryRowContext(ctx, "SELECT count(*) FROM reviews.outbox WHERE data->>'type'='reviews.voted.v1'").Scan(&count)
		if err != nil || count != want {
			t.Fatalf("vote events: got %d, want %d; %v", count, want, err)
		}
	}
	if response := cancel("cancel-other"); response.Code != http.StatusNotFound {
		t.Errorf("non-voter status %d and body %s", response.Code, response.Body.String())
	}
	countVoteEvents(1)
	caller = owner
	for range 2 {
		response := cancel("cancel-owned")
		var body map[string]any
		err := json.Unmarshal(response.Body.Bytes(), &body)
		if response.Code != http.StatusOK || err != nil || len(body) != 1 || body["id"] != publicID {
			t.Errorf("own cancellation receipt %d %s (%v)", response.Code, response.Body.String(), err)
		}
	}
	countVoteEvents(2)
	votes, err := f.service.MyVotes(ctx, owner, "", 20)
	if err != nil || len(votes) != 0 {
		t.Fatalf("vote remains after cancellation: %+v %v", votes, err)
	}
	if response := cancel("different-key"); response.Code != http.StatusNotFound {
		t.Fatalf("new cancellation accepted after removal: %d", response.Code)
	}
}

func TestAuthorEditWindowStartsWhenPublicationBecomesVisible(t *testing.T) {
	f := fixture(t)
	gate := closureModerationGate{make(chan struct{}), make(chan struct{})}
	f.service.Moderation = gate
	type createResult struct {
		result r.Result
		err    error
	}
	results := make(chan createResult, 1)
	go func() {
		result, err := f.service.Create(t.Context(), student, "delayed-moderation", input("course", "autumn", 4))
		results <- createResult{result, err}
	}()
	<-gate.entered
	f.now = f.now.Add(time.Minute)
	publishedAt := f.now
	close(gate.release)
	created := <-results
	if created.err != nil {
		t.Fatal(created.err)
	}
	f.now = f.now.Add(4*time.Minute + 30*time.Second)
	view, err := f.service.Get(t.Context(), student, created.result.ID)
	if err != nil || view.PublishedAt == nil || !view.PublishedAt.Equal(publishedAt) || !view.CanEdit {
		t.Errorf("actual publication did not start a new edit window: %+v %v", view, err)
	}
	_, err = f.service.Action(t.Context(), student, created.result.ID, "withdraw-within-window", r.Action{Action: "withdraw", Revision: 1})
	if err != nil {
		t.Fatalf("cannot withdraw within the actual window: %v", err)
	}
}
