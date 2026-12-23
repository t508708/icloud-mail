package hmesync

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type projectionCursorRepo struct {
	Repository
	rows    []domain.AppleWebSession
	writes  map[int64]string
	cursors []int64
	blocked int64
}

func (r *projectionCursorRepo) ListAppleSessionProjectionCandidates(_ context.Context, _ string, limit int, after int64) ([]domain.AppleWebSession, error) {
	r.cursors = append(r.cursors, after)
	var result []domain.AppleWebSession
	for _, row := range r.rows {
		if row.AccountID > after && r.writes[row.AccountID] == "" {
			result = append(result, row)
			if len(result) == limit {
				break
			}
		}
	}
	return result, nil
}

func (r *projectionCursorRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	if id <= r.blocked {
		return domain.Account{}, errors.New("temporary account read failure")
	}
	return domain.Account{ID: id, Email: "a@example.com", Enabled: true}, nil
}

func (r *projectionCursorRepo) UpdateAppleSessionProjectionIfCurrent(_ context.Context, _ string, row domain.AppleWebSession, _ *time.Time, state string) (bool, error) {
	r.writes[row.AccountID] = state
	return true, nil
}

func TestProjectionCursorPassesFullPageOfTransientFailures(t *testing.T) {
	repo := &projectionCursorRepo{writes: make(map[int64]string), blocked: 32}
	for id := int64(1); id <= 33; id++ {
		repo.rows = append(repo.rows, domain.AppleWebSession{
			AccountID: id, AppleID: "a@example.com", Region: "global",
			Ciphertext: `{"apple_id":"a@example.com","region":"global"}`,
		})
	}
	s := &Service{repo: repo, cipher: plainSessionCipher{}}
	var cursor int64
	if n, err := s.backfillAppleSessionProjections(context.Background(), "account_web", 32, &cursor); n != 0 || err == nil || cursor != 32 {
		t.Fatalf("first page: n=%d cursor=%d err=%v", n, cursor, err)
	}
	if n, err := s.backfillAppleSessionProjections(context.Background(), "account_web", 32, &cursor); n != 1 || err != nil || cursor != 33 || repo.writes[33] != "no_embedded_account" {
		t.Fatalf("later account was starved: n=%d cursor=%d writes=%v err=%v", n, cursor, repo.writes, err)
	}
	if _, err := s.backfillAppleSessionProjections(context.Background(), "account_web", 32, &cursor); err != nil || cursor != 0 {
		t.Fatalf("cursor did not wrap: cursor=%d err=%v", cursor, err)
	}
	repo.blocked = 0
	if n, err := s.backfillAppleSessionProjections(context.Background(), "account_web", 32, &cursor); n != 32 || err != nil {
		t.Fatalf("earlier failures were not revisited: n=%d err=%v", n, err)
	}
	if got := fmt.Sprint(repo.cursors); got != "[0 32 33 0]" {
		t.Fatalf("unexpected cursor sequence: %s", got)
	}
}

func TestProjectionContentErrorIsRecordedOnce(t *testing.T) {
	repo := &projectionCursorRepo{writes: make(map[int64]string), rows: []domain.AppleWebSession{{
		AccountID: 1, AppleID: "a@example.com", Region: "cn",
		Ciphertext: `{"apple_id":"a@example.com","region":"global"}`,
	}}}
	s := &Service{repo: repo, cipher: plainSessionCipher{}}
	if n, err := s.BackfillAppleSessionProjections(context.Background(), "account_web", 32); n != 1 || err == nil || repo.writes[1] != "decrypt_error" {
		t.Fatalf("n=%d writes=%v err=%v", n, repo.writes, err)
	}
	if n, err := s.BackfillAppleSessionProjections(context.Background(), "account_web", 32); n != 0 || err != nil {
		t.Fatalf("completed error projection was repeated: n=%d err=%v", n, err)
	}
}
