package mail

import (
	"context"
	"errors"
	"fmt"
	"sort"

	imapv2 "github.com/emersion/go-imap/v2"

	"icloud-api/internal/domain"
)

// UIDValidityMismatchError means the queued UIDs belong to an older mailbox
// generation and must not be applied to the currently selected mailbox.
type UIDValidityMismatchError struct {
	Expected uint32
	Actual   uint32
}

func (e *UIDValidityMismatchError) Error() string {
	return fmt.Sprintf("IMAP UIDVALIDITY mismatch: expected %d, actual %d", e.Expected, e.Actual)
}

// MarkSeen marks the requested INBOX UIDs as read with one writable IMAP
// session and one silent UID STORE command.
func (f *Fetcher) MarkSeen(
	ctx context.Context,
	account domain.Account,
	password string,
	expectedUIDValidity uint32,
	uids []uint32,
) (retErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	uniqueUIDs, err := normalizeUIDs(uids)
	if err != nil {
		return err
	}
	if len(uniqueUIDs) == 0 {
		return nil
	}
	if expectedUIDValidity == 0 {
		return fmt.Errorf("%w: expected UIDVALIDITY is zero", ErrInvalidIMAPConfig)
	}
	settings := f.settings()
	account, settings, err = f.resolveIMAPSettings(ctx, account, password, settings)
	if err != nil {
		return err
	}
	if settings.nativeAuth != nil {
		defer func() { retErr = redactNativeError(retErr, settings.nativeSensitive.list()...) }()
	}
	host, address, username, err := accountEndpoint(account)
	if err != nil {
		return err
	}
	client, _, release, err := acquireArchiveConnection(ctx, account.ID, address, host, username, password, settings)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("connect IMAP %s to mark messages seen: %w", address, err)
	}

	defer func() { release(retErr == nil) }()
	mailbox, err := client.Select("INBOX", &imapv2.SelectOptions{ReadOnly: false}).Wait()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("select INBOX read-write to mark messages seen: %w", err)
	}
	if mailbox == nil {
		return errors.New("select INBOX read-write to mark messages seen: empty mailbox status")
	}
	if mailbox.UIDValidity == 0 {
		return errors.New("select INBOX read-write to mark messages seen: UIDVALIDITY is zero")
	}
	if mailbox.UIDValidity != expectedUIDValidity {
		return &UIDValidityMismatchError{
			Expected: expectedUIDValidity,
			Actual:   mailbox.UIDValidity,
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	set := imapv2.UIDSet{}
	for _, uid := range uniqueUIDs {
		set.AddNum(imapv2.UID(uid))
	}
	flags := &imapv2.StoreFlags{
		Op:     imapv2.StoreFlagsAdd,
		Silent: true,
		Flags:  []imapv2.Flag{imapv2.FlagSeen},
	}
	if err := client.Store(set, flags, nil).Close(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("mark IMAP messages seen with UID STORE: %w", err)
	}
	return nil
}

func normalizeUIDs(uids []uint32) ([]uint32, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	unique := make(map[uint32]struct{}, len(uids))
	for _, uid := range uids {
		if uid == 0 {
			return nil, errors.New("mark IMAP messages seen: UID is zero")
		}
		unique[uid] = struct{}{}
	}
	result := make([]uint32, 0, len(unique))
	for uid := range unique {
		result = append(result, uid)
	}
	sort.Slice(result, func(i, j int) bool { return result[i] < result[j] })
	return result, nil
}
