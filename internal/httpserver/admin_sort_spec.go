package httpserver

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"sort"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/applog"
	"icloud-api/internal/store"
)

func adminListSort(c *gin.Context, resource string) (store.SortSpec, bool) {
	values, err := url.ParseQuery(c.Request.URL.RawQuery)
	spec, sortErr := store.ParseSortSpec(resource, values.Get("sort"), values.Get("order"))
	if err != nil || sortErr != nil || len(values["sort"]) > 1 || len(values["order"]) > 1 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "不支持的排序字段或排序方向")
		return store.SortSpec{}, false
	}
	c.Request = c.Request.WithContext(store.WithListSort(c.Request.Context(), resource, spec))
	return spec, true
}

func sortedLess(spec store.SortSpec, comparison, tie int) bool {
	if comparison == 0 {
		return tie < 0
	}
	if spec.Order == "desc" {
		return comparison > 0
	}
	return comparison < 0
}

func sortAccountHealth(items []adminAccountHealth, spec store.SortSpec) {
	if spec.Key == "" {
		return
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		var comparison int
		switch spec.Key {
		case "email":
			comparison = cmp.Compare(a.account.Email, b.account.Email)
		case "alias_count":
			comparison = cmp.Compare(a.account.AliasCount, b.account.AliasCount)
		case "health_bucket":
			comparison = cmp.Compare(a.bucket, b.bucket)
		case "credential_expires_at":
			value := func(t *time.Time) time.Time {
				if t == nil {
					return time.Time{}
				}
				return *t
			}
			comparison = value(a.expiresAt).Compare(value(b.expiresAt))
		case "created_at":
			comparison = a.account.CreatedAt.Compare(b.account.CreatedAt)
		case "updated_at":
			comparison = a.account.UpdatedAt.Compare(b.account.UpdatedAt)
		}
		return sortedLess(spec, comparison, cmp.Compare(a.account.ID, b.account.ID))
	})
}

func applicationLogLess(spec store.SortSpec) func(applog.Entry, applog.Entry) bool {
	if spec.Key == "" {
		return nil
	}
	return func(a, b applog.Entry) bool {
		comparison := cmp.Compare(a.ID, b.ID)
		switch spec.Key {
		case "time":
			comparison = a.Time.Compare(b.Time)
		case "level":
			comparison = cmp.Compare(a.Level, b.Level)
		}
		return sortedLess(spec, comparison, cmp.Compare(a.ID, b.ID))
	}
}

func (s *Server) unattributedSortSource(ctx context.Context, receiverID, after int64, limit int, status string, spec store.SortSpec) ([]store.UnattributedMessage, error) {
	if spec.Key == "" {
		return s.store.ListUnattributedMessagesByStatus(ctx, receiverID, after, limit, status)
	}
	items := make([]store.UnattributedMessage, 0)
	for {
		page, err := s.store.ListUnattributedMessagesByStatus(ctx, receiverID, after, 200, status)
		if err != nil {
			return nil, err
		}
		items = append(items, page...)
		if len(page) < 200 {
			return items, nil
		}
		after = page[len(page)-1].ID
	}
}

func sortUnattributed(items []store.UnattributedMessage, spec store.SortSpec) {
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		comparison := cmp.Compare(a.ID, b.ID)
		switch spec.Key {
		case "received_at":
			comparison = a.ReceivedAt.Compare(b.ReceivedAt)
		case "status":
			comparison = cmp.Compare(a.Status, b.Status)
		}
		return sortedLess(spec, comparison, cmp.Compare(a.ID, b.ID))
	})
}
