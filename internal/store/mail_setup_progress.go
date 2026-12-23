package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

type MailSetupProgress struct {
	State          string
	CandidateEmail string
	OperationID    string
	TargetEmail    string
	ForwardStatus  string
	ForwardID      string
	UpdatedAt      time.Time
}

func (s *Store) GetMailSetupProgress(ctx context.Context, account domain.Account) (MailSetupProgress, error) {
	var current domain.Account
	var p MailSetupProgress
	var updatedAt int64
	login := account.LoginID()
	err := s.queryRowContext(ctx, `SELECT a.email, a.apple_login_id,
		COALESCE(p.state,''), COALESCE(p.candidate_email,''), COALESCE(p.operation_id,''), COALESCE(p.updated_at, 0),
		COALESCE(f.target_email,''), COALESCE(f.forward_status,''), COALESCE(f.forward_id,'')
		FROM accounts a
		LEFT JOIN mail_setup_progress p ON p.account_id=a.id AND p.apple_id=?
		LEFT JOIN mail_forward_intents f ON f.account_id=a.id AND f.apple_id=?
		WHERE a.id=?`, login, login, account.ID).Scan(&current.Email, &current.AppleLoginID,
		&p.State, &p.CandidateEmail, &p.OperationID, &updatedAt, &p.TargetEmail, &p.ForwardStatus, &p.ForwardID)
	if err == sql.ErrNoRows {
		return MailSetupProgress{}, nil
	}
	if err != nil {
		return MailSetupProgress{}, err
	}
	if current.LoginID() != login {
		return MailSetupProgress{}, nil
	}
	if updatedAt > 0 {
		p.UpdatedAt = timeFromTimestamp(updatedAt)
	}
	return p, nil
}

func (s *Store) writeMailSetup(ctx context.Context, account domain.Account, write func(*sql.Tx, int64) (bool, error)) (bool, error) {
	if account.LoginID() == "" {
		return false, ErrNativeAccountChanged
	}
	var changed bool
	err := s.nativeWriteTx(ctx, account.ID, account.LoginID(), nil, func(tx *sql.Tx) error {
		var err error
		changed, err = write(tx, timestamp(s.now()))
		return err
	})
	return changed && err == nil, err
}

func mailSetupChanged(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (s *Store) BeginMailSetup(ctx context.Context, account domain.Account, candidate, operationID string, setForward ...bool) (bool, error) {
	candidate = domain.NormalizeEmail(candidate)
	if candidate == "" || strings.TrimSpace(operationID) == "" {
		return false, errors.New("missing mail setup candidate or operation ID")
	}
	return s.writeMailSetup(ctx, account, func(tx *sql.Tx, now int64) (bool, error) {
		ok, err := mailSetupChanged(s.txExecContext(ctx, tx, `INSERT INTO mail_setup_progress
			(account_id, apple_id, state, candidate_email, operation_id, updated_at) VALUES (?, ?, 'submitted', ?, ?, ?)
			ON CONFLICT (account_id, apple_id) DO UPDATE SET state='submitted',
			candidate_email=excluded.candidate_email, operation_id=excluded.operation_id, updated_at=excluded.updated_at
			WHERE mail_setup_progress.state='missing'`, account.ID, account.LoginID(), candidate, operationID, now))
		if err != nil || !ok || len(setForward) == 0 || !setForward[0] {
			return ok, err
		}
		return true, s.setMailForwardIntentTx(ctx, tx, account, candidate, operationID, now)
	})
}

func (s *Store) FinishMailSetup(ctx context.Context, account domain.Account, operationID, state string) (bool, error) {
	if strings.TrimSpace(operationID) == "" || (state != "unconfirmed" && state != "ready" && state != "missing") {
		return false, errors.New("invalid mail setup operation ID or state")
	}
	return s.writeMailSetup(ctx, account, func(tx *sql.Tx, now int64) (bool, error) {
		staleBefore := timestamp(s.now().Add(-mailSetupProgressStaleAge))
		ok, err := mailSetupChanged(s.txExecContext(ctx, tx, `UPDATE mail_setup_progress SET state=?, updated_at=?
			WHERE account_id=? AND apple_id=? AND operation_id=?
			AND (state='submitted' OR (state='unconfirmed' AND ?='ready') OR (state='unconfirmed' AND ?='missing' AND updated_at<=?))`,
			state, now, account.ID, account.LoginID(), operationID, state, state, staleBefore))
		if err != nil || !ok || state != "missing" {
			return ok, err
		}
		_, err = s.txExecContext(ctx, tx, `DELETE FROM mail_forward_intents
			WHERE account_id=? AND apple_id=? AND forward_id=? AND forward_status='pending'`,
			account.ID, account.LoginID(), operationID)
		return true, err
	})
}

func (s *Store) setMailForwardIntentTx(ctx context.Context, tx *sql.Tx, account domain.Account, target, forwardID string, now int64) error {
	_, err := s.txExecContext(ctx, tx, `INSERT INTO mail_forward_intents
		(account_id, apple_id, target_email, forward_id, forward_status, updated_at) VALUES (?, ?, ?, ?, 'pending', ?)
		ON CONFLICT (account_id, apple_id) DO UPDATE SET target_email=excluded.target_email,
		forward_id=excluded.forward_id, forward_status='pending', updated_at=excluded.updated_at`,
		account.ID, account.LoginID(), target, forwardID, now)
	return err
}

func (s *Store) SetMailForwardIntent(ctx context.Context, account domain.Account, target, forwardID string) error {
	target = domain.NormalizeEmail(target)
	if target == "" || strings.TrimSpace(forwardID) == "" {
		return errors.New("missing mail forward target or ID")
	}
	_, err := s.writeMailSetup(ctx, account, func(tx *sql.Tx, now int64) (bool, error) {
		return true, s.setMailForwardIntentTx(ctx, tx, account, target, forwardID, now)
	})
	return err
}

func (s *Store) FinishMailForwardIntent(ctx context.Context, account domain.Account, forwardID, status string) (bool, error) {
	if strings.TrimSpace(forwardID) == "" || strings.TrimSpace(status) == "" {
		return false, errors.New("missing mail forward ID or status")
	}
	return s.writeMailSetup(ctx, account, func(tx *sql.Tx, now int64) (bool, error) {
		return mailSetupChanged(s.txExecContext(ctx, tx, `UPDATE mail_forward_intents SET forward_status=?, updated_at=?
			WHERE account_id=? AND apple_id=? AND forward_id=?
			AND (forward_status='pending' OR (forward_status='pending_first_alias' AND ?='confirmed'))`,
			status, now, account.ID, account.LoginID(), forwardID, status))
	})
}
