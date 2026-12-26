package httpserver

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type w3a1ReadinessSpy struct {
	applefamily.ForwardingBackend
	reads atomic.Int32
}

func (r *w3a1ReadinessSpy) GetHMEConnection(context.Context, int64) (domain.HMEConnectionInfo, error) {
	r.reads.Add(1)
	return domain.HMEConnectionInfo{}, context.Canceled
}

func TestW3A1ReadOnlyAuditAndInvalidation(t *testing.T) {
	spy := &w3a1ReadinessSpy{}
	s := &Server{store: &store.Store{}, familyService: &applefamily.Service{}, publicStatusUntil: time.Now()}
	s.familyService.SetForwardingBackend(spy)
	s.capReconcileWatermarks.Store(int64(7), time.Now())
	for _, action := range []string{"key_rotation_status", "key_rotation_inventory"} {
		s.audit(nil, nil, "", action, "account", "7", "success", "")
	}
	if s.publicStatusUntil.IsZero() {
		t.Fatal("poll invalidated status")
	}
	s.invalidateAccountRealtimeCaches(context.Background(), 7)
	if _, present := s.capReconcileWatermarks.Load(int64(7)); present || !s.publicStatusUntil.IsZero() || spy.reads.Load() != 0 {
		t.Fatal("expected memory-only invalidation")
	}
}

func TestW3A1ReadHandlers(t *testing.T) {
	// Keep maintenance writes and per-row lookups out of the HTTP handlers.
	for _, tc := range []struct{ file, handler, required, forbidden, other string }{
		{"admin_system.go", "adminSystemSelfCheck", "sidecarDiagnostics", "expireSystemChallenges", "reconcileStaleCapabilities"},
		{"admin_system.go", "adminSystemAntiBanOverview", "FrozenAccountLabel", "GetAccount", "ListAccounts"},
		{"pool.go", "adminPoolAccounts", "GetSchedules", "GetSchedule", "GetAliasCreationSchedule"},
	} {
		file, err := parser.ParseFile(token.NewFileSet(), tc.file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		calls := map[string]int{}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != tc.handler {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						calls[sel.Sel.Name]++
					}
				}
				return true
			})
		}
		if calls[tc.required] != 1 || calls[tc.forbidden]+calls[tc.other] != 0 {
			t.Errorf("%s calls: %v", tc.handler, calls)
		}
	}
}

func TestW3A1SidecarSharedProbe(t *testing.T) {
	var state, other systemMaintenanceState
	var calls atomic.Int32
	now := time.Now()
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	first, cancel := context.WithCancel(ctx)
	defer cancel()
	release := make(chan struct{})
	probe := func(run context.Context) []applenative.SidecarNodeDiagnostics {
		if calls.Add(1) == 1 {
			cancel()
			select {
			case <-release:
			case <-run.Done():
				return nil
			}
		}
		return []applenative.SidecarNodeDiagnostics{{Node: "local", Healthy: true}}
	}
	_, err := state.sidecarDiagnostics(first, now, probe)
	close(release)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("first caller: %v", err)
	}
	for _, tc := range []struct {
		state *systemMaintenanceState
		sec   int
		want  int32
	}{
		{&state, 0, 1}, {&state, 14, 1}, {&state, 15, 2}, {&other, 15, 3},
	} {
		nodes, err := tc.state.sidecarDiagnostics(ctx, now.Add(time.Duration(tc.sec)*time.Second), probe)
		if err != nil || len(nodes) != 1 || !nodes[0].Healthy || calls.Load() != tc.want {
			t.Fatalf("after %ds: %v, calls=%d err=%v", tc.sec, nodes, calls.Load(), err)
		}
	}
}

func TestW3A1DoctorFamilyIdle(t *testing.T) {
	for _, status := range []string{"not_configured", "idle", "standby", "unknown", ""} {
		if !doctorOptionalIdle("family", status, "") || doctorOptionalIdle("gsa_native", status, "") || doctorOptionalIdle("mail_receiver", status, domain.ReceiveModeWebmail) {
			t.Errorf("unexpected idle handling for %q", status)
		}
	}
	for _, status := range []string{"ready", "failed", "action_required", "revoked"} {
		if doctorOptionalIdle("family", status, "") {
			t.Errorf("ignored %s", status)
		}
	}
}
