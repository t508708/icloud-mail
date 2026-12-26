package autocreate

import (
	"context"
	"database/sql"
	"slices"
	"testing"

	"icloud-api/internal/domain"
)

type w3a1SingleRepo struct {
	Repository
	reads int
}

func (r *w3a1SingleRepo) GetAliasCreationSchedule(_ context.Context, id int64) (domain.AliasCreationSchedule, error) {
	r.reads++
	if id == 2 {
		return domain.AliasCreationSchedule{}, sql.ErrNoRows
	}
	return domain.AliasCreationSchedule{AccountID: id, Enabled: true}, nil
}

type w3a1BatchRepo struct {
	*w3a1SingleRepo
	batches int
	ids     []int64
}

func (r *w3a1BatchRepo) ListAliasCreationSchedulesByAccountIDs(_ context.Context, ids []int64) (map[int64]domain.AliasCreationSchedule, error) {
	r.batches++
	r.ids = ids
	return map[int64]domain.AliasCreationSchedule{1: {AccountID: 1, Enabled: true}}, nil
}

func TestW3A1GetSchedules(t *testing.T) {
	batch := &w3a1BatchRepo{w3a1SingleRepo: &w3a1SingleRepo{}}
	legacy := &w3a1SingleRepo{}
	for _, repo := range []Repository{batch, legacy} {
		m := &Manager{repo: repo}
		got, err := m.GetSchedules(context.Background(), []int64{1, 2, 1})
		if err != nil || len(got) != 2 || !got[1].Enabled || got[2].Enabled || got[2].AccountID != 2 {
			t.Fatalf("%v %v", got, err)
		}
	}
	if batch.reads != 0 || batch.batches != 1 || !slices.Equal(batch.ids, []int64{1, 2}) || legacy.reads != 2 {
		t.Fatal("wrong schedule read count or IDs")
	}
}
