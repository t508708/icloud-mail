package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/mail"
)

func rc16Row(values ...driver.Value) driver.Rows {
	return &stubRows{cols: make([]string, len(values)), data: [][]driver.Value{values}}
}

func TestRC16LockAndReconcile(t *testing.T) {
	now := time.Date(2026, 12, 28, 0, 0, 0, 123456789, time.UTC)
	ctx := context.Background()
	state := domain.AccountRiskState{AccountID: 91, State: domain.RiskStateFrozenLocked, RiskScore: 100}
	parked := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	raw, _ := encodePlannedAliasCreationTimes([]time.Time{now, now.Add(time.Hour)})
	next := timestamp(now)
	locked := true
	resume := false
	writes := map[string]string{}
	conn := &stubConn{}
	conn.queryFn = func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "SELECT updated_at FROM accounts"):
			return rc16Row(timestamp(now)), nil
		case strings.Contains(q, "SELECT account_id FROM account_risk_states"):
			return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(91)}, {int64(92)}, {int64(93)}}}, nil
		case strings.Contains(q, "FOR UPDATE SKIP LOCKED"):
			switch args[0].Value {
			case int64(92):
				return rc16Row("healthy", nil), nil
			case int64(93):
				return &stubRows{cols: []string{"state", "until"}}, nil
			}
			return rc16Row(state.State, nil), nil
		case strings.Contains(q, "SELECT state,reason_code,reason_detail,frozen_until") && strings.Contains(q, "FOR UPDATE"):
			if !locked {
				return rc16Row("healthy", "", "", nil), nil
			}
			return rc16Row(state.State, "APPLE_ACCOUNT_LOCKED", "locked", nil), nil
		case strings.Contains(q, "SELECT state, frozen_until"):
			return rc16Row(state.State, nil), nil
		case strings.Contains(q, "SELECT planned_at_json") && strings.Contains(q, "FOR UPDATE"):
			if resume {
				return rc16Row(raw), nil
			}
			return rc16Row(raw, next), nil
		default:
			t.Fatalf("unexpected query %s", q)
			return nil, nil
		}
	}
	conn.execFn = func(q string, args []driver.NamedValue) (driver.Result, error) {
		if strings.HasPrefix(q, "INSERT INTO account_risk_states") {
			return driver.RowsAffected(1), nil
		}
		table := strings.Fields(q)[1]
		writes[table] = q
		if table == "accounts" {
			t.Fatal("manual account switch changed")
		}
		if table == "alias_creation_schedules" {
			if !strings.Contains(q, "enabled = TRUE") && !strings.Contains(q, "enabled=TRUE") {
				t.Fatal(q)
			}
			raw = args[0].Value.(string)
			next = args[1].Value.(int64)
			want := parked
			if resume {
				want = now
			}
			plan, err := decodePlannedAliasCreationTimes(raw)
			if err != nil || len(plan) != 2 || !plan[0].Equal(want) || !plan[1].Equal(want.Add(time.Hour)) || next != timestamp(want) {
				t.Fatalf("bad shift %v %v", plan, err)
			}
		} else if !resume && table != "account_auto_login_states" {
			want := timestamp(now)
			if table == "capability_sessions" || table == "account_jobs" || table == "auth_challenges" {
				want = deviceFirstMillis(now)
			}
			if args[0].Value != want {
				t.Fatalf("%s timestamp: %v", table, args)
			}
			if table == "apple_web_sessions" || table == "apple_account_sessions" {
				if args[1].Value != want || !strings.Contains(q, "projection_source_updated_at=") {
					t.Fatal(q)
				}
			}
		}
		return driver.RowsAffected(1), nil
	}
	s := newStubStore(conn, now)
	defer s.db.Close()
	if ok, err := s.LockAccountAndSyncSessions(ctx, state); err != nil || !ok {
		t.Fatalf("lock: %v %v", ok, err)
	}
	for table, field := range map[string]string{"apple_native_sessions": "status='locked'", "apple_account_sessions": "refresh_state='revoked'", "apple_web_sessions": "authenticated=FALSE", "apple_aps_devices": "connection_state='disconnected'", "apple_store_sessions": "status='error'", "capability_sessions": "status='revoked'", "account_auto_login_states": "demanded_at=NULL", "account_self_heal": "state='manual_required'", "auth_challenges": "status='failed'", "account_jobs": "status='cancelled'", "alias_creation_schedules": "last_error='APPLE_ACCOUNT_LOCKED'"} {
		if !strings.Contains(writes[table], field) {
			t.Errorf("missing %s %s", table, field)
		}
	}
	clear(writes)
	ids, err := s.ReconcileLockedAccountSessions(ctx)
	if err != nil || len(ids) != 1 || ids[0] != 91 || len(writes) != 11 {
		t.Fatalf("reconcile: %v %v %v", ids, writes, err)
	}
	clear(writes)
	locked = false
	if ok, err := s.LockAccountAndSyncSessions(ctx, state); err != nil || ok || len(writes) > 0 {
		t.Fatalf("unlocked account touched: %v %v", writes, err)
	}
	resume = true
	if err := s.UnfreezeAccountAndResume(ctx, 91); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"alias_creation_schedules", "account_auto_login_states", "account_self_heal"} {
		if !strings.Contains(writes[table], "APPLE_ACCOUNT_LOCKED") {
			t.Fatal(table)
		}
	}
}

func TestRC16LockedWrites(t *testing.T) {
	now := time.Now()
	ctx := context.Background()
	conn := &stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "SELECT updated_at FROM accounts"):
			return rc16Row(timestamp(now)), nil
		case strings.Contains(q, "SELECT EXISTS(SELECT 1 FROM account_risk_states"):
			return rc16Row(true), nil
		case strings.Contains(q, "NOT EXISTS") && strings.Contains(q, "account_risk_states") && strings.Contains(q, "frozen_locked"):
			return &stubRows{cols: []string{"a", "b", "c", "d"}}, nil
		default:
			t.Fatalf("unexpected query: %s", q)
			return nil, nil
		}
	}, execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
		t.Fatalf("write after lock: %s", q)
		return nil, nil
	}}
	s := newStubStore(conn, now)
	defer s.db.Close()
	web := domain.AppleWebSession{AccountID: 91, AppleID: "example@test.invalid", Authenticated: true, Ciphertext: "old"}
	_, webErr := s.SaveAppleWebSessionIfCurrent(ctx, domain.Account{ID: 91, UpdatedAt: now}, web, web)
	_, upsertErr := s.UpsertAppleWebSession(ctx, web)
	_, accountErr := s.UpsertAppleAccountSession(ctx, web)
	for _, err := range []error{webErr, upsertErr, accountErr,
		s.CompareAndSwapNativeSessionForAccount(ctx, "old", domain.NativeSession{AccountID: 91, Status: "authenticated", SessionCiphertext: "ans1.old"}, 0),
		s.UpdateAppleAPSConnection(ctx, AppleAPSDevice{AccountID: 91, Enabled: true}, "old", web.AppleID, 0),
		s.UpdateAppleAPSRegistration(ctx, 91, "", now, "old", false, web.AppleID, 0),
		s.SaveCapabilitySession(ctx, CapabilitySession{AccountID: 91, Capability: "store", Status: "ready"})} {
		if !errors.Is(err, ErrNativeAccountChanged) {
			t.Fatalf("write: %v", err)
		}
	}
}

func TestRC16SharedReceiverFilterPlaceholderAndRiskStatePriority(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	var lockedFilterSQL string
	var lockedFilterArgs []driver.NamedValue
	var updatedAccountIDs any
	var upsertRiskSQL string
	receiverID := int64(10)
	ownerID := int64(92)
	conn := &sliceStubConn{stubConn: stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM mail_receivers WHERE id="):
				return rc16Row(
					receiverID, "shared", "owner@icloud.com", domain.ReceiveModeWebmail, int64(1),
					ownerID, "ok", "", true, int64(2),
					"imap.mail.me.com", int64(993), "owner@icloud.com", "enc", true,
					timestamp(now), timestamp(now),
				), nil
			case strings.Contains(q, "SELECT updated_at FROM accounts"):
				return rc16Row(timestamp(now)), nil
			case strings.Contains(q, "SELECT id,updated_at,receiver_id,enabled FROM accounts WHERE receiver_id="):
				return &stubRows{
					cols: []string{"id", "updated_at", "receiver_id", "enabled"},
					data: [][]driver.Value{
						{int64(91), timestamp(now), receiverID, true},
						{int64(92), timestamp(now), receiverID, true},
					},
				}, nil
			case strings.Contains(q, "SELECT account_id FROM account_risk_states"):
				lockedFilterSQL = q
				lockedFilterArgs = append([]driver.NamedValue(nil), args...)
				return &stubRows{cols: []string{"account_id"}, data: [][]driver.Value{{int64(91)}}}, nil
			case strings.Contains(q, "FROM account_self_heal h JOIN accounts a"):
				return rc16Row(
					int64(92), "healthy", int64(0), int64(0),
					int64(0), int64(0), "", timestamp(now), "", int64(0), "owner@icloud.com", int64(0),
				), nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			switch {
			case strings.Contains(q, "UPDATE accounts") && strings.Contains(q, "last_sync_status"):
				if len(args) > 0 {
					updatedAccountIDs = args[0].Value
				}
			case strings.Contains(q, "INSERT INTO account_risk_states"):
				upsertRiskSQL = q
			}
			return driver.RowsAffected(1), nil
		},
	}}
	s := newSliceStubStore(conn, now)
	defer s.db.Close()

	receiver := domain.MailReceiver{
		ID:             receiverID,
		ReceiverType:   domain.ReceiveModeWebmail,
		SourceVersion:  1,
		OwnerAccountID: &ownerID,
		Enabled:        true,
		UpdatedAt:      now,
	}
	accounts := []domain.Account{
		{ID: 91, Enabled: true, ReceiverID: &receiverID, UpdatedAt: now},
		{ID: 92, Enabled: true, ReceiverID: &receiverID, UpdatedAt: now},
	}
	err := s.ApplySharedReceiverBatch(ctx, receiver, accounts, nil, nil, mail.SharedReceiverBatch{
		State: domain.IMAPSyncState{UIDValidity: 1, LastUID: 10, UpdatedAt: now},
		Reset: true,
	})
	if err != nil {
		t.Fatalf("ApplySharedReceiverBatch: %v", err)
	}
	if !strings.Contains(lockedFilterSQL, "ANY($1::bigint[]) AND state=$2") || strings.Contains(lockedFilterSQL, "state=$1") {
		t.Fatalf("invalid PostgreSQL placeholder rebind: %q", lockedFilterSQL)
	}
	if len(lockedFilterArgs) != 2 || lockedFilterArgs[1].Value != domain.RiskStateFrozenLocked {
		t.Fatalf("unexpected locked filter args: %+v", lockedFilterArgs)
	}
	if updatedAccountIDs == nil || !strings.Contains(fmt.Sprint(updatedAccountIDs), "92") || strings.Contains(fmt.Sprint(updatedAccountIDs), "91") {
		t.Fatalf("expected only unlocked member #92 to receive sync health update, got %v", updatedAccountIDs)
	}

	// Verify writeRiskState protects manual unfreeze via updated_at while allowing permanent lock to override temporary freeze.
	if err := s.UpsertAccountRiskState(ctx, domain.AccountRiskState{
		AccountID: 91,
		State:     domain.RiskStateFrozenLocked,
		RiskScore: 100,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertAccountRiskState: %v", err)
	}
	for _, want := range []string{
		"account_risk_states.state = 'healthy' OR account_risk_states.state = '') AND account_risk_states.updated_at <= excluded.updated_at",
		"account_risk_states.state NOT IN ('healthy', '')",
		"account_risk_states.frozen_until IS NOT NULL AND excluded.frozen_until IS NULL AND excluded.risk_score >= account_risk_states.risk_score",
		"CASE WHEN account_risk_states.updated_at > excluded.updated_at",
	} {
		if !strings.Contains(upsertRiskSQL, want) {
			t.Fatalf("writeRiskState SQL missing %q in:\n%s", want, upsertRiskSQL)
		}
	}
}

func TestRC16LockedAccountBlocksRuntimeJobResurrection(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	lease := AccountRuntimeLease{
		AccountID:  91,
		OwnerID:    "node-1",
		OwnerEpoch: 3,
		LeaseUntil: now.Add(time.Minute),
	}
	var executedSQL []string
	var executedArgs [][]driver.NamedValue
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM accounts WHERE id"):
				return rc16Row(int64(91)), nil
			case strings.Contains(q, "FROM account_runtime_leases"):
				return rc16Row(
					lease.AccountID, lease.OwnerID, lease.OwnerEpoch,
					deviceFirstMillis(lease.LeaseUntil), false, nil,
					deviceFirstMillis(now), deviceFirstMillis(now),
				), nil
			case strings.Contains(q, "FROM account_risk_states"):
				return rc16Row(int64(1)), nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			executedSQL = append(executedSQL, q)
			executedArgs = append(executedArgs, append([]driver.NamedValue(nil), args...))
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	job := AccountJob{
		ID:          "job-91",
		AccountID:   91,
		JobType:     "session_restore",
		DedupeKey:   "runtime:91:session_restore",
		OwnerEpoch:  lease.OwnerEpoch,
		LockOwner:   lease.OwnerID,
		LockUntil:   now.Add(time.Minute),
		MaxAttempts: 8,
		NextRunAt:   now.Add(time.Hour),
		PayloadJSON: "{}",
	}
	if _, err := s.SeedRuntimeJobs(ctx, lease, []AccountJob{job}); !errors.Is(err, ErrNativeAccountChanged) {
		t.Fatalf("SeedRuntimeJobs on locked account = %v, want ErrNativeAccountChanged", err)
	}
	if _, err := s.SeedRuntimeJob(ctx, lease, job); !errors.Is(err, ErrNativeAccountChanged) {
		t.Fatalf("SeedRuntimeJob on locked account = %v, want ErrNativeAccountChanged", err)
	}
	if _, err := s.EnqueueAccountJob(ctx, job); !errors.Is(err, ErrNativeAccountChanged) {
		t.Fatalf("EnqueueAccountJob on locked account = %v, want ErrNativeAccountChanged", err)
	}
	if _, err := s.ClaimAccountJob(ctx, lease, lease.OwnerID, time.Minute); !errors.Is(err, ErrNativeAccountChanged) {
		t.Fatalf("ClaimAccountJob on locked account = %v, want ErrNativeAccountChanged", err)
	}
	if len(executedSQL) != 0 {
		t.Fatalf("expected zero job mutations for blocked seed/enqueue/claim, got %v", executedSQL)
	}
	if !strings.Contains(s.accountJobClaimQuery(), "rs.state='frozen_locked'") || !strings.Contains(runtimeDueJobsSQL, "rs.state='frozen_locked'") {
		t.Fatal("claim and due queries must exclude frozen_locked accounts")
	}
	if err := s.RescheduleRuntimeJob(ctx, lease, job, now.Add(time.Hour), "ACCOUNT_RISK_FROZEN", "frozen"); err != nil {
		t.Fatalf("RescheduleRuntimeJob: %v", err)
	}
	if len(executedSQL) != 1 || !strings.Contains(executedSQL[0], "status='cancelled'") || !strings.Contains(executedSQL[0], "APPLE_ACCOUNT_LOCKED") {
		t.Fatalf("expected locked RescheduleRuntimeJob to cancel job, got %v", executedSQL)
	}
	nonRuntimeJob := job
	nonRuntimeJob.DedupeKey = "custom:91:task"
	if err := s.RetryAccountJob(ctx, lease, nonRuntimeJob, now.Add(time.Minute), "TEMP", "retry"); err != nil {
		t.Fatalf("RetryAccountJob: %v", err)
	}
	if len(executedSQL) != 2 || len(executedArgs[1]) < 3 || executedArgs[1][0].Value != "cancelled" || executedArgs[1][2].Value != "APPLE_ACCOUNT_LOCKED" {
		t.Fatalf("expected locked RetryAccountJob to cancel job, got sql=%q args=%+v", executedSQL[1], executedArgs[1])
	}
	if err := s.FailRuntimeJobCooldown(ctx, lease, job, now.Add(6*time.Hour), "AUTH_ERR", "failed"); err != nil {
		t.Fatalf("FailRuntimeJobCooldown: %v", err)
	}
	if len(executedSQL) != 3 || !strings.Contains(executedSQL[2], "status='cancelled'") || !strings.Contains(executedSQL[2], "APPLE_ACCOUNT_LOCKED") {
		t.Fatalf("expected locked FailRuntimeJobCooldown to cancel job, got sql=%q", executedSQL[2])
	}
}

func TestRC16UnfrozenDeviceRegistrationReseedsAfterLockedCancel(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	lease := AccountRuntimeLease{
		AccountID:  91,
		OwnerID:    "node-1",
		OwnerEpoch: 4,
		LeaseUntil: now.Add(time.Minute),
	}
	futureNext := now.Add(5 * time.Hour)
	var updatedPending bool
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM accounts WHERE id"):
				return rc16Row(int64(91)), nil
			case strings.Contains(q, "FROM account_runtime_leases"):
				return rc16Row(
					lease.AccountID, lease.OwnerID, lease.OwnerEpoch,
					deviceFirstMillis(lease.LeaseUntil), false, nil,
					deviceFirstMillis(now), deviceFirstMillis(now),
				), nil
			case strings.Contains(q, "FROM account_risk_states"):
				return &stubRows{}, nil
			case strings.Contains(q, "FROM account_jobs WHERE account_id="):
				return rc16Row(
					"job-reg-91", int64(91), "device_registration", "cancelled", "runtime:91:device_registration",
					int64(80), "direct", int64(3), "", nil,
					int64(1), int64(8), "{}", "{}", "APPLE_ACCOUNT_LOCKED", "",
					deviceFirstMillis(futureNext), deviceFirstMillis(now.Add(-time.Hour)), deviceFirstMillis(now.Add(-time.Minute)),
				), nil
			case strings.Contains(q, "FROM account_jobs WHERE id="):
				return rc16Row(
					"job-reg-91", int64(91), "device_registration", "pending", "runtime:91:device_registration",
					int64(80), "direct", lease.OwnerEpoch, "", nil,
					int64(0), int64(8), "{}", "{}", "", "",
					deviceFirstMillis(now.Add(time.Minute)), deviceFirstMillis(now.Add(-time.Hour)), deviceFirstMillis(now),
				), nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "UPDATE account_jobs SET status='pending'") {
				updatedPending = true
			}
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	saved, err := s.SeedRuntimeJob(ctx, lease, AccountJob{
		AccountID:   91,
		JobType:     "device_registration",
		DedupeKey:   "runtime:91:device_registration",
		Priority:    80,
		EgressGroup: "direct",
		OwnerEpoch:  lease.OwnerEpoch,
		MaxAttempts: 8,
		NextRunAt:   now.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("SeedRuntimeJob after unfreeze: %v", err)
	}
	if !updatedPending || saved.Status != "pending" {
		t.Fatalf("expected locked-cancelled device_registration to reseed to pending after unfreeze, updatedPending=%v saved=%+v", updatedPending, saved)
	}
}

func TestRC16ListHealthyAccountRiskUpdatedAt(t *testing.T) {
	now := time.Date(2026, 12, 28, 13, 30, 0, 0, time.UTC)
	var gotSQL string
	conn := &sliceStubConn{stubConn: stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			gotSQL = q
			if len(args) != 1 {
				t.Fatalf("expected 1 arg, got %d", len(args))
			}
			return &stubRows{
				cols: []string{"account_id", "updated_at"},
				data: [][]driver.Value{{int64(91), now}},
			}, nil
		},
	}}
	s := newSliceStubStore(conn, now)
	defer s.db.Close()

	got, err := s.ListHealthyAccountRiskUpdatedAt(context.Background(), []int64{91, 92})
	if err != nil {
		t.Fatalf("ListHealthyAccountRiskUpdatedAt: %v", err)
	}
	if !strings.Contains(gotSQL, "ANY($1::bigint[]) AND state = 'healthy'") {
		t.Fatalf("unexpected query: %s", gotSQL)
	}
	if !got[91].Equal(now) || len(got) != 1 {
		t.Fatalf("unexpected result map: %+v", got)
	}
}

func TestRC16UnfreezePrioritizesBootstrapSessionRestore(t *testing.T) {
	now := time.Date(2026, 12, 28, 13, 55, 0, 0, time.UTC)
	var sessionRestoreSQL string
	var sessionRestoreArgs []driver.NamedValue
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "SELECT updated_at FROM accounts"):
				return rc16Row(timestamp(now)), nil
			case strings.Contains(q, "SELECT state, frozen_until"):
				return rc16Row(domain.RiskStateFrozenLocked, nil), nil
			case strings.Contains(q, "SELECT planned_at_json"):
				return &stubRows{cols: []string{"planned_at_json"}}, nil
			default:
				t.Fatalf("unexpected query: %s", q)
				return nil, nil
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "UPDATE account_jobs j SET status='pending'") {
				sessionRestoreSQL = q
				sessionRestoreArgs = append([]driver.NamedValue(nil), args...)
			}
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	if err := s.UnfreezeAccountAndResume(context.Background(), 91); err != nil {
		t.Fatalf("UnfreezeAccountAndResume: %v", err)
	}
	if sessionRestoreSQL == "" {
		t.Fatal("expected session_restore unfreeze UPDATE to execute")
	}
	for _, want := range []string{
		"WHEN j.dedupe_key LIKE 'runtime-restore:%' THEN $1::bigint",
		"b.dedupe_key LIKE 'runtime-restore:%'",
		"THEN $3::bigint",
		"ELSE $4::bigint",
		"updated_at=$5",
	} {
		if !strings.Contains(sessionRestoreSQL, want) {
			t.Fatalf("session_restore unfreeze SQL missing %q:\n%s", want, sessionRestoreSQL)
		}
	}
	if len(sessionRestoreArgs) != 7 {
		t.Fatalf("expected 7 args, got %d: %+v", len(sessionRestoreArgs), sessionRestoreArgs)
	}
	if sessionRestoreArgs[0].Value != deviceFirstMillis(now) ||
		sessionRestoreArgs[1].Value != int64(91) ||
		sessionRestoreArgs[2].Value != deviceFirstMillis(now.Add(time.Hour)) ||
		sessionRestoreArgs[3].Value != deviceFirstMillis(now) ||
		sessionRestoreArgs[4].Value != deviceFirstMillis(now) ||
		sessionRestoreArgs[5].Value != int64(91) ||
		sessionRestoreArgs[6].Value != int64(91) {
		t.Fatalf("unexpected session_restore unfreeze args: %+v", sessionRestoreArgs)
	}
}

func TestRC16FinishCancelledBootstrapSessionRestoreWakesPeriodicWhenUnlocked(t *testing.T) {
	now := time.Date(2026, 12, 28, 14, 0, 0, 0, time.UTC)
	lease := AccountRuntimeLease{
		AccountID:  91,
		OwnerID:    "node-1",
		OwnerEpoch: 4,
		LeaseUntil: now.Add(time.Minute),
	}
	job := AccountJob{
		ID:               "bootstrap-91",
		AccountID:        91,
		JobType:          "session_restore",
		DedupeKey:        "runtime-restore:91",
		OwnerEpoch:       lease.OwnerEpoch,
		LockOwner:        "node-1",
		LockUntil:        now.Add(time.Minute),
		Attempts:         1,
		MaxAttempts:      8,
		LastErrorCode:    "APPLE_ACCOUNT_LOCKED",
		LastErrorMessage: "locked",
		NextRunAt:        now,
	}

	runCase := func(locked bool) (wakeSQL string, wakeArgs []driver.NamedValue) {
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM accounts WHERE id"):
					return rc16Row(int64(91)), nil
				case strings.Contains(q, "FROM account_runtime_leases"):
					return rc16Row(
						lease.AccountID, lease.OwnerID, lease.OwnerEpoch,
						deviceFirstMillis(lease.LeaseUntil), false, nil,
						deviceFirstMillis(now), deviceFirstMillis(now),
					), nil
				case strings.Contains(q, "FROM account_risk_states"):
					if locked {
						return rc16Row(int64(1)), nil
					}
					return &stubRows{cols: []string{"one"}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(q, "SET next_run_at=") && strings.Contains(q, "dedupe_key=") {
					wakeSQL = q
					wakeArgs = append([]driver.NamedValue(nil), args...)
				}
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()
		if err := s.FinishAccountJob(context.Background(), lease, job, "cancelled", "{}"); err != nil {
			t.Fatalf("FinishAccountJob(locked=%v): %v", locked, err)
		}
		return wakeSQL, wakeArgs
	}

	// Case 1: Account already unfrozen (!locked) -> must immediately wake periodic session_restore in same tx.
	wakeSQL, wakeArgs := runCase(false)
	if wakeSQL == "" || len(wakeArgs) != 6 ||
		wakeArgs[0].Value != deviceFirstMillis(now) ||
		wakeArgs[1].Value != deviceFirstMillis(now) ||
		wakeArgs[2].Value != int64(91) ||
		wakeArgs[3].Value != "runtime:91:session_restore" ||
		wakeArgs[4].Value != deviceFirstMillis(now) ||
		wakeArgs[5].Value != int64(91) {
		t.Fatalf("expected immediate periodic wake when unlocked, sql=%q args=%+v", wakeSQL, wakeArgs)
	}

	// Case 2: Account still locked -> must NOT wake periodic session_restore.
	lockedWakeSQL, _ := runCase(true)
	if lockedWakeSQL != "" {
		t.Fatalf("must not wake periodic session_restore while account is locked, got sql=%q", lockedWakeSQL)
	}
}

func TestRC16UnfreezeSessionRestorePostgresPreparedExec(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("ICLOUD_API_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("ICLOUD_API_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("sql.Open(pgx): %v", err)
	}
	defer db.Close()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer tx.Rollback()

	for _, ddl := range []string{
		`CREATE TEMP TABLE accounts (id BIGINT PRIMARY KEY, enabled BOOLEAN NOT NULL) ON COMMIT DROP`,
		`CREATE TEMP TABLE account_jobs (
			id TEXT PRIMARY KEY,
			account_id BIGINT NOT NULL,
			job_type TEXT NOT NULL,
			status TEXT NOT NULL,
			dedupe_key TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			last_error_code TEXT NOT NULL DEFAULT '',
			last_error_message TEXT NOT NULL DEFAULT '',
			next_run_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL
		) ON COMMIT DROP`,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			t.Fatalf("setup temp table failed: %v", err)
		}
	}

	now := time.Date(2026, 12, 28, 14, 10, 0, 0, time.UTC)
	nowMs := deviceFirstMillis(now)
	hourMs := deviceFirstMillis(now.Add(time.Hour))

	for _, stmt := range []string{
		`INSERT INTO accounts (id, enabled) VALUES (1, TRUE), (2, TRUE), (3, TRUE)`,
		`INSERT INTO account_jobs (id, account_id, job_type, status, dedupe_key, attempts, last_error_code, next_run_at, updated_at) VALUES
			('b1', 1, 'session_restore', 'cancelled', 'runtime-restore:1', 2, 'APPLE_ACCOUNT_LOCKED', 1, 1),
			('p1', 1, 'session_restore', 'cancelled', 'runtime:1:session_restore', 2, 'APPLE_ACCOUNT_LOCKED', 1, 1),
			('b2', 2, 'session_restore', 'completed', 'runtime-restore:2', 1, '', 1, 1),
			('p2', 2, 'session_restore', 'cancelled', 'runtime:2:session_restore', 2, 'APPLE_ACCOUNT_LOCKED', 1, 1),
			('b3', 3, 'session_restore', 'running', 'runtime-restore:3', 1, '', 1, 1),
			('p3', 3, 'session_restore', 'cancelled', 'runtime:3:session_restore', 2, 'APPLE_ACCOUNT_LOCKED', 1, 1)`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed temp rows failed: %v", err)
		}
	}

	rebound := rebindPostgres(unfreezeLockedSessionRestoreJobsSQL)
	for _, accountID := range []int64{1, 2, 3} {
		if _, err := tx.ExecContext(ctx, rebound, nowMs, accountID, hourMs, nowMs, nowMs, accountID, accountID); err != nil {
			t.Fatalf("prepared exec failed for account %d: %v", accountID, err)
		}
	}

	check := func(id, wantStatus string, wantNext int64) {
		t.Helper()
		var status string
		var next int64
		if err := tx.QueryRowContext(ctx, `SELECT status, next_run_at FROM account_jobs WHERE id = $1`, id).Scan(&status, &next); err != nil {
			t.Fatalf("query job %s: %v", id, err)
		}
		if status != wantStatus || next != wantNext {
			t.Fatalf("job %s got (status=%s, next=%d), want (status=%s, next=%d)", id, status, next, wantStatus, wantNext)
		}
	}
	check("b1", "pending", nowMs)
	check("p1", "pending", hourMs)
	check("b2", "completed", 1)
	check("p2", "pending", nowMs)
	check("b3", "running", 1)
	check("p3", "pending", hourMs)
}

func TestRC16SeedSkipsBootstrapRevivalWhenPeriodicRestoreDue(t *testing.T) {
	now := time.Date(2026, 12, 28, 14, 15, 0, 0, time.UTC)
	ctx := context.Background()
	lease := AccountRuntimeLease{
		AccountID:  91,
		OwnerID:    "node-1",
		OwnerEpoch: 5,
		LeaseUntil: now.Add(time.Minute),
	}
	bootstrapJob := AccountJob{
		AccountID:   91,
		JobType:     "session_restore",
		DedupeKey:   "runtime-restore:91",
		Priority:    1000,
		EgressGroup: "direct",
		OwnerEpoch:  lease.OwnerEpoch,
		MaxAttempts: 8,
		NextRunAt:   now.Add(10 * time.Second),
	}

	runCase := func(periodicDue bool, periodicEpoch int64) (revived bool, saved AccountJob) {
		conn := &stubConn{
			queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM accounts WHERE id"):
					return rc16Row(int64(91)), nil
				case strings.Contains(q, "FROM account_runtime_leases"):
					return rc16Row(
						lease.AccountID, lease.OwnerID, lease.OwnerEpoch,
						deviceFirstMillis(lease.LeaseUntil), false, nil,
						deviceFirstMillis(now), deviceFirstMillis(now),
					), nil
				case strings.Contains(q, "FROM account_risk_states"):
					return &stubRows{cols: []string{"one"}}, nil
				case strings.Contains(q, "SELECT 1 FROM account_jobs") && strings.Contains(q, "dedupe_key="):
					if !strings.Contains(q, "owner_epoch=") || len(args) != 4 || args[2].Value != lease.OwnerEpoch {
						t.Fatalf("expected owner_epoch predicate matching lease epoch %d, sql=%q args=%+v", lease.OwnerEpoch, q, args)
					}
					if periodicDue && periodicEpoch == lease.OwnerEpoch {
						return rc16Row(int64(1)), nil
					}
					return &stubRows{cols: []string{"one"}}, nil
				case strings.Contains(q, "FROM account_jobs WHERE account_id="):
					return rc16Row(
						"bootstrap-91", int64(91), "session_restore", "cancelled", "runtime-restore:91",
						int64(1000), "direct", lease.OwnerEpoch, "", nil, int64(1), int64(8),
						"{}", "{}", "APPLE_ACCOUNT_LOCKED", "locked",
						deviceFirstMillis(now), deviceFirstMillis(now.Add(-time.Minute)), deviceFirstMillis(now),
					), nil
				case strings.Contains(q, "FROM account_jobs WHERE id="):
					return rc16Row(
						"bootstrap-91", int64(91), "session_restore", "pending", "runtime-restore:91",
						int64(1000), "direct", lease.OwnerEpoch, "", nil, int64(0), int64(8),
						"{}", "{}", "", "",
						deviceFirstMillis(bootstrapJob.NextRunAt), deviceFirstMillis(now.Add(-time.Minute)), deviceFirstMillis(now),
					), nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(q, "UPDATE account_jobs SET status='pending'") {
					revived = true
				}
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()
		var err error
		saved, err = s.SeedRuntimeJob(ctx, lease, bootstrapJob)
		if err != nil {
			t.Fatalf("SeedRuntimeJob(periodicDue=%v, periodicEpoch=%d): %v", periodicDue, periodicEpoch, err)
		}
		return revived, saved
	}

	// Case 1: Same-epoch periodic session_restore is already due/running -> skip reviving cancelled bootstrap job.
	if revived, saved := runCase(true, lease.OwnerEpoch); revived || saved.Status != "cancelled" {
		t.Fatalf("expected cancelled bootstrap job to stay cancelled when same-epoch periodic restore is due, revived=%v status=%s", revived, saved.Status)
	}

	// Case 2: Stale-epoch due periodic session_restore will be rescheduled by handover -> must still revive bootstrap job.
	if revived, saved := runCase(true, lease.OwnerEpoch-1); !revived || saved.Status != "pending" {
		t.Fatalf("expected cancelled bootstrap job to revive when due periodic restore belongs to old epoch, revived=%v status=%s", revived, saved.Status)
	}

	// Case 3: Periodic session_restore is NOT due -> revive cancelled bootstrap job normally.
	if revived, saved := runCase(false, lease.OwnerEpoch); !revived || saved.Status != "pending" {
		t.Fatalf("expected cancelled bootstrap job to revive when periodic restore is not due, revived=%v status=%s", revived, saved.Status)
	}
}
