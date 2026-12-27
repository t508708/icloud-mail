package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"sort"
	"sync"
	"time"

	imapv2 "github.com/emersion/go-imap/v2"
	imapclientv2 "github.com/emersion/go-imap/v2/imapclient"

	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

type archiveConnSlotKey struct{}

type archiveConnSlot struct {
	mu   sync.Mutex
	conn *idleDeadlineConn
}

func (s *archiveConnSlot) set(conn *idleDeadlineConn) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.conn = conn
	s.mu.Unlock()
}

func (s *archiveConnSlot) setActiveTimeout(d time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	conn.setActiveTimeout(d)
}

func archiveProbeTimeout(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		return 8 * time.Second
	}
	return timeout
}

func archiveActiveIOTimeout(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		return 15 * time.Second
	}
	return timeout * 2
}

func isTimeoutError(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

type archiveCandidate struct {
	uid          uint32
	internalDate time.Time
	rawSize      int64
	upstreamSeen bool
	aliasIDs     []int64
	parsed       parsedMessage
}

func archiveCursorReset(previous *domain.IMAPSyncState, accountID int64, validity, upperUID uint32) (reset, rewind bool) {
	if previous == nil || previous.AccountID != accountID || previous.UIDValidity != validity {
		return true, false
	}
	// UIDNEXT is exclusive. Even equality with LastUID puts the cursor past the tail.
	rewind = previous.LastUID > upperUID
	return rewind, rewind
}

func (f *Fetcher) fetchArchiveIncremental(
	ctx context.Context,
	account domain.Account,
	password string,
	aliases []domain.Alias,
	previous *domain.IMAPSyncState,
	snapshotPositions map[int64]domain.MailboxSnapshotPosition,
	settings fetchSettings,
) (out domain.MailboxSyncResult, retErr error) {
	failure := domain.MailboxSyncResult{}
	if previous != nil {
		failure.State = *previous
	}
	if err := ctx.Err(); err != nil {
		return failure, err
	}
	observed := account
	account, settings, err := f.resolveIMAPSettings(ctx, account, password, settings)
	if err != nil {
		return failure, err
	}
	if settings.nativeAuth != nil {
		defer func() { retErr = redactNativeError(retErr, settings.nativeSensitive.list()...) }()
	}
	aliasAddresses, err := prepareAliases(account, aliases, settings.maxAliases)
	if err != nil {
		return failure, err
	}
	if err := validateLegacySnapshotPositions(aliases, snapshotPositions); err != nil {
		return failure, err
	}
	host, address, username, err := accountEndpoint(account)
	if err != nil {
		return failure, err
	}

	probeTimeout := archiveProbeTimeout(settings.timeout)
	activeIOTimeout := archiveActiveIOTimeout(settings.timeout)
	unpooledConn := &archiveConnSlot{}
	acquireCtx := context.WithValue(ctx, archiveConnSlotKey{}, unpooledConn)

	domain.ReportMailboxSyncProgress(ctx, domain.MailboxSyncPhaseConnecting, 5)
	setupStarted := time.Now()
	lease, err := acquireArchiveLease(acquireCtx, account.ID, address, host, username, password, settings)
	setupDuration := time.Since(setupStarted)
	if err != nil {
		return failure, err
	}
	client, session, reused, release := lease.client, lease.session, lease.reused, lease.release
	setActiveTimeout := func(d time.Duration) {
		if session != nil {
			session.setActiveTimeout(client, d)
			return
		}
		unpooledConn.setActiveTimeout(d)
	}
	reusable := true
	defer func() {
		setActiveTimeout(0)
		if release != nil {
			release(retErr == nil && reusable)
		}
	}()
	readStarted := time.Now()
	defer func() {
		out.ConnectionReused = reused
		out.ConnectionSetupDuration = setupDuration
		out.MailboxReadDuration = time.Since(readStarted)
		settings.pool.observeStage(false, out.MailboxReadDuration)
	}()
	selectInbox := func(timeout time.Duration) (*imapv2.SelectData, error) {
		setActiveTimeout(timeout)
		selectCtx, cancelSelect := context.WithTimeout(ctx, timeout)
		stopSelect := watchArchiveClient(selectCtx, client)
		data, selectErr := client.Select("INBOX", &imapv2.SelectOptions{ReadOnly: true}).Wait()
		selectStoppedCleanly := stopSelect()
		selectCtxErr := selectCtx.Err()
		cancelSelect()
		if selectErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			if !selectStoppedCleanly && selectCtxErr != nil &&
				!errors.Is(selectErr, context.DeadlineExceeded) && !isTimeoutError(selectErr) {
				return nil, fmt.Errorf("%w: %v", selectCtxErr, selectErr)
			}
			return nil, selectErr
		}
		if !selectStoppedCleanly && selectCtxErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, selectCtxErr
		}
		return data, nil
	}
	domain.ReportMailboxSyncProgress(ctx, domain.MailboxSyncPhaseScanning, 15)
	initialSelectTimeout := activeIOTimeout
	if reused {
		initialSelectTimeout = probeTimeout
	}
	mailbox, err := selectInbox(initialSelectTimeout)
	if err != nil && reused && ctx.Err() == nil {
		setActiveTimeout(0)
		unpooledConn.set(nil)
		oldRelease := release
		client, session, release = nil, nil, nil
		oldRelease(false)

		domain.ReportMailboxSyncProgress(ctx, domain.MailboxSyncPhaseConnecting, 5)
		reconnectStarted := time.Now()
		freshLease, reconnectErr := acquireArchiveLease(acquireCtx, account.ID, address, host, username, password, settings)
		setupDuration += time.Since(reconnectStarted)
		if reconnectErr != nil {
			return failure, reconnectErr
		}
		client, session, reused, release = freshLease.client, freshLease.session, freshLease.reused, freshLease.release
		domain.ReportMailboxSyncProgress(ctx, domain.MailboxSyncPhaseScanning, 15)
		mailbox, err = selectInbox(activeIOTimeout)
	}
	if err != nil {
		reusable = false
		if ctxErr := ctx.Err(); ctxErr != nil {
			return failure, ctxErr
		}
		return failure, fmt.Errorf("select INBOX read-only: %w", err)
	}
	if mailbox == nil || mailbox.UIDValidity == 0 || mailbox.UIDNext == 0 {
		reusable = false
		return failure, errors.New("select INBOX read-only: invalid mailbox UID state")
	}
	setActiveTimeout(activeIOTimeout)

	syncedAt := settings.now().UTC()
	upperUID := uint32(mailbox.UIDNext - 1)
	reset, rewind := archiveCursorReset(previous, account.ID, mailbox.UIDValidity, upperUID)
	result := domain.MailboxSyncResult{
		State: domain.IMAPSyncState{
			AccountID:   account.ID,
			UIDValidity: mailbox.UIDValidity,
			LastUID:     upperUID,
			UpdatedAt:   syncedAt,
		},
		Reset:     reset,
		TargetUID: upperUID,
	}
	windowSince := syncedAt.Add(-settings.activeRecentWindow)
	pendingWindow := (!reset || rewind) && !previous.ActiveWindowSince.IsZero()
	if pendingWindow {
		windowSince = previous.ActiveWindowSince
	}
	// Recover by time, not by a fixed count of messages. Keep a pending window
	// pinned until all of its batches commit, even after sleep or restart.
	recoverWindow := rewind && pendingWindow
	if recoverWindow || (settings.activeRecent && !pendingWindow && (reset || syncedAt.Sub(previous.UpdatedAt) > settings.activeRecentWindow)) {
		lastUID := uint32(0)
		if !reset {
			lastUID = previous.LastUID
		}
		boundary, err := establishActiveArchiveCursor(ctx, client, lastUID, upperUID, windowSince)
		if err != nil {
			return failure, fmt.Errorf("establish active recent cursor: %w", err)
		}
		result.State.LastUID, result.HasMore = boundary, boundary < upperUID
		result.RecoveryBoundaryUID = boundary
		baseline := result.State
		previous = &baseline
	}
	publish := func() (domain.MailboxSyncResult, error) {
		if (settings.activeRecent || pendingWindow) && result.HasMore {
			result.State.ActiveWindowSince = windowSince
		}
		domain.ReportMailboxSyncProgress(ctx, domain.MailboxSyncPhaseValidating, 25)
		updates, err := reconcileLegacySnapshotPositions(
			ctx, client, snapshotPositions, mailbox.UIDValidity,
		)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return failure, ctxErr
			}
			return failure, fmt.Errorf("validate legacy mailbox snapshots: %w", err)
		}
		result.LegacySnapshotUpdates = updates
		if save, _ := ctx.Value(junkArchiveKey{}).(junkPublisher); save != nil && len(aliasAddresses) > 0 && !result.HasMore {
			// A pooled IDLE listener must always resume on INBOX, even after
			// a failed EXAMINE (which deselects the previous mailbox).
			err := archiveRecentJunk(ctx, client, account, observed, aliases, aliasAddresses, host, result.State, settings, save)
			if err != nil && ctx.Err() == nil {
				slog.Warn("垃圾箱验证码读取失败", "account_id", account.ID)
			}
			if err != nil || ctx.Err() != nil {
				reusable = false
			} else {
				_, restoreErr := client.Select("INBOX", &imapv2.SelectOptions{ReadOnly: true}).Wait()
				reusable = restoreErr == nil
			}
			if err := ctx.Err(); err != nil {
				return failure, err
			}
		}
		return result, nil
	}
	// Accounts without enabled aliases do not need an archive cursor window;
	// advance directly to the observed upper bound while still reconciling any
	// legacy snapshots.
	if len(aliasAddresses) == 0 {
		domain.ReportMailboxSyncProgress(ctx, domain.MailboxSyncPhaseReading, 20)
		result.State.LastUID = upperUID
		result.HasMore = false
		return publish()
	}
	// A new installation or UIDVALIDITY generation establishes a bounded recent
	// window. The following incremental batch examines every UID after this
	// boundary, preserving the no-unbounded-backfill behavior while retaining
	// both upstream-read and upstream-unread messages in the v2 archive.
	if reset && settings.targetAliasAddress == "" && !settings.activeRecent && !recoverWindow {
		lastUID, hasMore, err := establishArchiveRecentCursor(
			ctx, client, mailbox.NumMessages, upperUID, settings.maxCandidates,
		)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return failure, ctxErr
			}
			return failure, fmt.Errorf("establish recent mailbox cursor: %w", err)
		}
		result.State.LastUID = lastUID
		result.HasMore = hasMore
		domain.ReportMailboxSyncProgress(ctx, domain.MailboxSyncPhaseReading, 20)
		return publish()
	}
	if reset && !settings.activeRecent && !recoverWindow {
		// The first on-demand request reads a bounded recent UID window in the
		// same connection, instead of requiring a second request after baseline.
		baseline := result.State
		baseline.LastUID = 0
		if upperUID > demandAliasUIDWindow {
			baseline.LastUID = upperUID - demandAliasUIDWindow
		}
		previous = &baseline
	}
	result.State.LastUID = previous.LastUID
	if previous.LastUID == upperUID {
		// Recovery may clamp its initial boundary to an already committed tail.
		// That is a successful empty observation, not an unadvanced pending batch.
		result.HasMore = false
		return publish()
	}

	var uids []uint32
	var hasMore bool
	var processedThrough uint32
	if settings.targetAliasAddress != "" {
		uids, hasMore, processedThrough, err = discoverAliasArchiveUIDs(client, previous.LastUID, upperUID, settings.targetAliasAddress, host, settings.maxIncrementalCandidates)
	} else {
		uids, hasMore, processedThrough, err = discoverArchiveUIDs(client, previous.LastUID, upperUID, settings.maxIncrementalCandidates)
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return failure, ctxErr
		}
		return failure, fmt.Errorf("discover new mailbox UIDs: %w", err)
	}
	result.State.LastUID = processedThrough
	result.HasMore = hasMore
	domain.ReportMailboxSyncProgress(ctx, domain.MailboxSyncPhaseReading, 20)
	if len(uids) == 0 {
		return publish()
	}

	candidates, err := fetchArchiveCandidateHeaders(
		client, uids, aliasAddresses, account, settings,
	)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return failure, ctxErr
		}
		return failure, err
	}
	keepStagedMessages := false
	defer func() {
		if keepStagedMessages {
			return
		}
		for _, message := range result.ArchivedMessages {
			if message.RawMIMEPath != "" {
				_ = os.Remove(message.RawMIMEPath)
			}
		}
	}()
	eligible := make([]archiveCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return failure, err
		}
		if (settings.activeRecent || pendingWindow) && candidate.internalDate.Before(windowSince) {
			continue
		}
		eligible = append(eligible, candidate)
	}
	archived, err := fetchArchivedMessages(client, eligible, account.ID, mailbox.UIDValidity, syncedAt, settings)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return failure, ctxErr
		}
		return failure, err
	}
	result.ArchivedMessages = append(result.ArchivedMessages, archived...)
	published, err := publish()
	if err != nil {
		return failure, err
	}
	keepStagedMessages = true
	return published, nil
}

func validateLegacySnapshotPositions(
	aliases []domain.Alias,
	positions map[int64]domain.MailboxSnapshotPosition,
) error {
	enabled := make(map[int64]struct{}, len(aliases))
	for _, alias := range aliases {
		if alias.Enabled {
			enabled[alias.ID] = struct{}{}
		}
	}
	for aliasID, position := range positions {
		if _, ok := enabled[aliasID]; !ok {
			return fmt.Errorf("invalid legacy mailbox snapshot position: alias %d is not enabled", aliasID)
		}
		if position.AliasID != aliasID || position.UIDValidity == 0 || position.UID == 0 {
			return fmt.Errorf("invalid legacy mailbox snapshot position for alias %d", aliasID)
		}
	}
	return nil
}

// reconcileLegacySnapshotPositions validates every persisted legacy position
// in one UID FETCH. A missing UID is authoritative evidence of EXPUNGE; an
// older UIDVALIDITY is stale by definition. No headers or bodies are fetched,
// and the archive cursor is left untouched.
func reconcileLegacySnapshotPositions(
	ctx context.Context,
	client *imapclientv2.Client,
	positions map[int64]domain.MailboxSnapshotPosition,
	uidValidity uint32,
) (map[int64]domain.LatestMessage, error) {
	requested := make(map[uint32]struct{}, len(positions))
	set := imapv2.UIDSet{}
	for _, position := range positions {
		if position.UIDValidity != uidValidity {
			continue
		}
		if _, exists := requested[position.UID]; !exists {
			requested[position.UID] = struct{}{}
			set.AddNum(imapv2.UID(position.UID))
		}
	}
	if len(requested) == 0 {
		return legacySnapshotUpdatesForFoundUIDs(positions, uidValidity, nil), nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	found := make(map[uint32]struct{}, len(requested))
	command := client.Fetch(set, &imapv2.FetchOptions{UID: true})
	defer command.Close()
	for message := command.Next(); message != nil; message = command.Next() {
		var uid uint32
		for item := message.Next(); item != nil; item = message.Next() {
			if item, ok := item.(imapclientv2.FetchItemDataUID); ok {
				uid = uint32(item.UID)
			}
		}
		if _, ok := requested[uid]; !ok || uid == 0 {
			return nil, fmt.Errorf("snapshot validation returned unexpected UID %d", uid)
		}
		if _, duplicate := found[uid]; duplicate {
			return nil, fmt.Errorf("snapshot validation returned duplicate UID %d", uid)
		}
		found[uid] = struct{}{}
	}
	if err := command.Close(); err != nil {
		return nil, fmt.Errorf("snapshot UID FETCH: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return legacySnapshotUpdatesForFoundUIDs(positions, uidValidity, found), nil
}

func legacySnapshotUpdatesForFoundUIDs(
	positions map[int64]domain.MailboxSnapshotPosition,
	uidValidity uint32,
	found map[uint32]struct{},
) map[int64]domain.LatestMessage {
	updates := make(map[int64]domain.LatestMessage)
	for aliasID, position := range positions {
		_, exists := found[position.UID]
		if position.UIDValidity != uidValidity || !exists {
			updates[aliasID] = emptyLegacySnapshot(aliasID, uidValidity)
		}
	}
	return updates
}

func emptyLegacySnapshot(aliasID int64, uidValidity uint32) domain.LatestMessage {
	return domain.LatestMessage{
		AliasID:       aliasID,
		UIDValidity:   uidValidity,
		SnapshotState: domain.SnapshotEmpty,
	}
}

func archiveTLSRetryTimeout(host string, timeout time.Duration) time.Duration {
	if nativeIMAPHostRegion(host) != "cn" {
		return 0
	}
	return min(timeout, 10*time.Second)
}

func dialArchiveTLS(ctx context.Context, address, serverName string, settings fetchSettings) (net.Conn, error) {
	tlsConfig := &tls.Config{
		ServerName:             serverName,
		MinVersion:             tls.VersionTLS12,
		SessionTicketsDisabled: true,
		ClientSessionCache:     nil,
	}
	timeout := settings.timeout
	retry := archiveTLSRetryTimeout(serverName, timeout)
	for {
		if settings.pool != nil {
			settings.pool.mu.Lock()
			settings.pool.metrics.FreshDials++
			settings.pool.mu.Unlock()
		}
		connection, err := settings.dialContext(ctx, address)
		if err != nil {
			return nil, err
		}
		handshakeContext, cancel := context.WithTimeout(ctx, timeout)
		var secured net.Conn
		if netproxy.IsAppleIMAPHost(serverName) && netproxy.EffectiveAppleTLSProfile() != netproxy.AppleTLSProfileStdlib {
			utlsConfig := tlsConfig.Clone()
			utlsCtx := handshakeContext
			if settings.tlsSessionCache != nil {
				utlsConfig.SessionTicketsDisabled = false
				utlsCtx = netproxy.WithAppleUTLSSessionCache(handshakeContext, settings.tlsSessionCache)
			}
			secured, err = netproxy.DialAppleUTLS(utlsCtx, connection, serverName, nil, utlsConfig)
		} else {
			stdTLS := tls.Client(connection, tlsConfig)
			err = stdTLS.HandshakeContext(handshakeContext)
			secured = stdTLS
		}
		cancel()
		if err == nil {
			return secured, nil
		}
		_ = connection.Close()
		// A stalled CN handshake can recover on a fresh socket. Never replay
		// credentials or switch the account's proxy, region or TLS profile.
		if retry <= 0 || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		timeout, retry = retry, 0
	}
}

func dialArchiveIMAP(ctx context.Context, address, serverName string, settings fetchSettings) (*imapclientv2.Client, error) {
	tlsConnection, err := dialArchiveTLS(ctx, address, serverName, settings)
	if err != nil {
		return nil, err
	}
	options := &imapclientv2.Options{WordDecoder: headerWordDecoder}
	wrapped := &idleDeadlineConn{Conn: tlsConnection}
	if session := settings.connection; session != nil {
		session.mu.Lock()
		session.conn = wrapped
		session.mu.Unlock()
		options.UnilateralDataHandler = &imapclientv2.UnilateralDataHandler{Mailbox: func(data *imapclientv2.UnilateralDataMailbox) {
			session.mu.Lock()
			idling := session.listening
			session.mu.Unlock()
			if idling && data != nil && data.NumMessages != nil {
				select {
				case session.events <- struct{}{}:
				default:
				}
			}
		}}
		return imapclientv2.New(wrapped, options), nil
	}
	if slot, ok := ctx.Value(archiveConnSlotKey{}).(*archiveConnSlot); ok && slot != nil {
		slot.set(wrapped)
	}
	return imapclientv2.New(wrapped, options), nil
}

// discoverArchiveUIDs examines a bounded oldest sequence window after the
// committed UID. It returns every UID in that window, including messages that
// are already \Seen upstream. Sequence probes keep the response bounded for
// sparse UID spaces; the leading/trailing sentinels detect EXPUNGE races.
func discoverArchiveUIDs(client *imapclientv2.Client, lastUID, upperUID uint32, limit int) ([]uint32, bool, uint32, error) {
	if limit < 1 {
		return nil, false, lastUID, errors.New("incremental UID limit must be positive")
	}
	if lastUID > upperUID {
		return nil, false, lastUID, fmt.Errorf("stored cursor UID %d exceeds mailbox upper UID %d", lastUID, upperUID)
	}
	if lastUID == upperUID {
		return nil, false, upperUID, nil
	}

	mailbox := client.Mailbox()
	if mailbox == nil || mailbox.NumMessages == 0 {
		return nil, false, upperUID, nil
	}
	numMessages := mailbox.NumMessages
	// A small numeric interval can be searched directly. SEARCH is only used
	// for range discovery here; unlike the legacy path, it deliberately has no
	// \Seen predicate because v2 archives both read and unread mail.
	if uint64(upperUID)-uint64(lastUID) <= uint64(limit) {
		set := imapv2.UIDSet{}
		set.AddRange(imapv2.UID(lastUID+1), imapv2.UID(upperUID))
		data, err := client.UIDSearch(&imapv2.SearchCriteria{UID: []imapv2.UIDSet{set}}, nil).Wait()
		if err != nil {
			return nil, false, lastUID, err
		}
		uids, err := validateArchiveUIDSearch(data.AllUIDs(), lastUID, upperUID)
		if err != nil {
			return nil, false, lastUID, err
		}
		return uids, false, upperUID, nil
	}

	firstSequence, err := findArchiveFirstSequenceAfterUID(client, numMessages, lastUID, upperUID)
	if err != nil {
		return nil, false, lastUID, err
	}
	if firstSequence > uint64(numMessages) {
		return nil, false, upperUID, nil
	}
	first := uint32(firstSequence)
	rangeFirst := first
	if rangeFirst > 1 {
		rangeFirst--
	}
	rangeLast := uint64(numMessages)
	remaining := uint64(numMessages) - firstSequence + 1
	if uint64(limit) < remaining {
		rangeLast = firstSequence + uint64(limit) - 1
	}

	var trailingUID uint32
	trailingSequence := uint32(0)
	if rangeLast < uint64(numMessages) {
		trailingSequence = uint32(rangeLast + 1)
		trailing, fetchErr := fetchArchiveSequenceUIDs(client, trailingSequence, trailingSequence)
		if fetchErr != nil {
			return nil, false, lastUID, fmt.Errorf("read incremental trailing sequence sentinel: %w", fetchErr)
		}
		trailingUID = trailing[0]
	}
	discovered, err := fetchArchiveSequenceUIDFlags(client, rangeFirst, uint32(rangeLast))
	if err != nil {
		return nil, false, lastUID, err
	}
	if trailingSequence != 0 {
		trailing, fetchErr := fetchArchiveSequenceUIDs(client, trailingSequence, trailingSequence)
		if fetchErr != nil {
			return nil, false, lastUID, fmt.Errorf("recheck incremental trailing sequence sentinel: %w", fetchErr)
		}
		if trailing[0] != trailingUID {
			return nil, false, lastUID, fmt.Errorf(
				"mailbox trailing sequence sentinel changed from UID %d to UID %d",
				trailingUID, trailing[0],
			)
		}
	}
	if len(discovered) == 0 {
		return nil, false, lastUID, errors.New("incremental sequence range returned no messages")
	}
	leadingUID := discovered[0].uid
	if first > 1 && leadingUID > lastUID {
		return nil, false, lastUID, errors.New("mailbox sequence boundary changed before batch fetch")
	}
	leading, fetchErr := fetchArchiveSequenceUIDs(client, rangeFirst, rangeFirst)
	if fetchErr != nil {
		return nil, false, lastUID, fmt.Errorf("recheck mailbox leading sequence: %w", fetchErr)
	}
	if len(leading) != 1 || leading[0] != leadingUID {
		return nil, false, lastUID, errors.New("mailbox sequence boundary changed after batch fetch")
	}
	if first > 1 {
		// The first response is a sentinel at the committed boundary; it is not
		// part of the new UID batch.
		discovered = discovered[1:]
	}
	if len(discovered) == 0 {
		return nil, false, lastUID, errors.New("incremental sequence range contained only boundary sentinel")
	}
	// EXISTS may grow after SELECT. The range is strictly ordered and both
	// sentinels are stable, so leave the appended suffix for the next SELECT.
	hasMore := rangeLast < uint64(numMessages) && trailingUID <= upperUID
	for i, message := range discovered {
		if message.uid <= lastUID {
			return nil, false, lastUID, fmt.Errorf("incremental sequence batch returned unexpected UID %d", message.uid)
		}
		if message.uid > upperUID {
			discovered = discovered[:i]
			hasMore = false
			break
		}
	}
	processedThrough := upperUID
	if hasMore {
		processedThrough = discovered[len(discovered)-1].uid
	}
	uids := make([]uint32, len(discovered))
	for index, message := range discovered {
		uids[index] = message.uid
	}
	return uids, hasMore, processedThrough, nil
}

func validateArchiveUIDSearch(discovered []imapv2.UID, lastUID, upperUID uint32) ([]uint32, error) {
	uids := make([]uint32, 0, len(discovered))
	seen := make(map[uint32]struct{}, len(discovered))
	for _, raw := range discovered {
		uid := uint32(raw)
		if uid <= lastUID || uid > upperUID {
			return nil, fmt.Errorf("server returned unexpected UID %d", uid)
		}
		if _, duplicate := seen[uid]; duplicate {
			return nil, fmt.Errorf("server returned duplicate UID %d", uid)
		}
		seen[uid] = struct{}{}
		uids = append(uids, uid)
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
	return uids, nil
}

type archiveSequenceMessage struct {
	sequence uint32
	uid      uint32
	seen     bool
}

func findArchiveFirstSequenceAfterUID(client *imapclientv2.Client, numMessages uint32, lastUID, upperUID uint32) (uint64, error) {
	return archiveSequenceLowerBound(numMessages, lastUID, upperUID, func(sequence uint64) (uint32, error) {
		uids, err := fetchArchiveSequenceUIDs(client, uint32(sequence), uint32(sequence))
		if err != nil {
			return 0, err
		}
		if len(uids) != 1 {
			return 0, fmt.Errorf("sequence %d returned %d UIDs", sequence, len(uids))
		}
		return uids[0], nil
	})
}

func archiveSequenceLowerBound(numMessages, lastUID, upperUID uint32, probe func(uint64) (uint32, error)) (uint64, error) {
	low, high := uint64(1), uint64(numMessages)+1
	// Track the first known post-SELECT append separately: the lower bound
	// may land there when every UID in (lastUID, upperUID] was expunged.
	afterUpper := high
	middle := min(uint64(lastUID)+1, uint64(numMessages))
	for low < high {
		uid, err := probe(middle)
		if err != nil {
			return 0, err
		}
		switch {
		case uid > upperUID:
			high, afterUpper = middle, middle
		case uid <= lastUID:
			low = middle + 1
		case uid == lastUID+1:
			return middle, nil
		default:
			high = middle
		}
		middle = low + (high-low)/2
	}
	if low == afterUpper {
		return uint64(numMessages) + 1, nil
	}
	return low, nil
}

func fetchArchiveSequenceUIDs(client *imapclientv2.Client, first, last uint32) ([]uint32, error) {
	messages, err := fetchArchiveSequenceRange(client, first, last, false)
	if err != nil {
		return nil, err
	}
	uids := make([]uint32, len(messages))
	for index, message := range messages {
		uids[index] = message.uid
	}
	return uids, nil
}

func fetchArchiveSequenceUIDFlags(client *imapclientv2.Client, first, last uint32) ([]archiveSequenceMessage, error) {
	return fetchArchiveSequenceRange(client, first, last, true)
}

func fetchArchiveSequenceRange(client *imapclientv2.Client, first, last uint32, includeFlags bool) ([]archiveSequenceMessage, error) {
	if first == 0 || last < first {
		return nil, fmt.Errorf("invalid mailbox sequence range %d:%d", first, last)
	}
	want := uint64(last) - uint64(first) + 1
	if want > uint64(maxSequenceFetchMessages) {
		return nil, fmt.Errorf("fetch sequence range %d:%d exceeds bounded response limit %d", first, last, maxSequenceFetchMessages)
	}
	options := &imapv2.FetchOptions{UID: true, Flags: includeFlags}
	sequenceSet := imapv2.SeqSet{}
	sequenceSet.AddRange(first, last)
	command := client.Fetch(sequenceSet, options)
	defer command.Close()
	messages := make([]archiveSequenceMessage, 0, int(want))
	seenSequences := make(map[uint32]struct{}, int(want))
	seenUIDs := make(map[uint32]struct{}, int(want))
	for message := command.Next(); message != nil; message = command.Next() {
		item := archiveSequenceMessage{sequence: message.SeqNum}
		for data := message.Next(); data != nil; data = message.Next() {
			switch data := data.(type) {
			case imapclientv2.FetchItemDataUID:
				item.uid = uint32(data.UID)
			case imapclientv2.FetchItemDataFlags:
				for _, flag := range data.Flags {
					if flag == imapv2.FlagSeen {
						item.seen = true
						break
					}
				}
			}
		}
		if item.sequence < first || item.sequence > last || item.uid == 0 {
			return nil, fmt.Errorf("fetch sequence range %d:%d returned invalid message", first, last)
		}
		if _, duplicate := seenSequences[item.sequence]; duplicate {
			return nil, fmt.Errorf("fetch sequence range %d:%d returned duplicate sequence %d", first, last, item.sequence)
		}
		if _, duplicate := seenUIDs[item.uid]; duplicate {
			return nil, fmt.Errorf("fetch sequence range %d:%d returned duplicate UID %d", first, last, item.uid)
		}
		seenSequences[item.sequence] = struct{}{}
		seenUIDs[item.uid] = struct{}{}
		messages = append(messages, item)
	}
	if err := command.Close(); err != nil {
		return nil, fmt.Errorf("fetch sequence range %d:%d: %w", first, last, err)
	}
	sort.Slice(messages, func(i, j int) bool { return messages[i].sequence < messages[j].sequence })
	if uint64(len(messages)) != want {
		return nil, fmt.Errorf("fetch sequence range %d:%d returned an unstable mailbox view", first, last)
	}
	for index, message := range messages {
		if message.sequence != first+uint32(index) || (index > 0 && message.uid <= messages[index-1].uid) {
			return nil, fmt.Errorf("fetch sequence range %d:%d returned an unstable mailbox view", first, last)
		}
	}
	return messages, nil
}

// SINCE is a server-side date filter, not a timestamp comparison. Widen by
// one day for INTERNALDATE timezones; candidate headers enforce the exact
// timestamp before any body is read. ESEARCH keeps the response constant-size
// where supported; rev1 peers return only the date-filtered UID metadata.
func establishActiveArchiveCursor(ctx context.Context, client *imapclientv2.Client, lastUID, upperUID uint32, since time.Time) (uint32, error) {
	if err := ctx.Err(); err != nil {
		return lastUID, err
	}
	if lastUID > upperUID {
		return lastUID, errors.New("active archive cursor exceeds mailbox upper UID")
	}
	if lastUID == upperUID {
		return upperUID, nil
	}
	set := imapv2.UIDSet{}
	set.AddRange(imapv2.UID(lastUID+1), imapv2.UID(upperUID))
	criteria := &imapv2.SearchCriteria{UID: []imapv2.UIDSet{set}, Since: since.UTC().AddDate(0, 0, -1)}
	var options *imapv2.SearchOptions
	if client.Caps().Has(imapv2.CapESearch) {
		options = &imapv2.SearchOptions{ReturnMin: true, ReturnCount: true}
	}
	data, err := client.UIDSearch(criteria, options).Wait()
	if err != nil {
		return lastUID, err
	}
	if err := ctx.Err(); err != nil {
		return lastUID, err
	}
	if data == nil {
		return lastUID, errors.New("active archive search returned no response")
	}
	var first uint32
	if options != nil {
		first = data.Min
		if (first == 0) != (data.Count == 0) {
			return lastUID, errors.New("active archive search returned inconsistent minimum and count")
		}
		if uint64(data.Count) > uint64(upperUID)-uint64(lastUID) {
			return lastUID, errors.New("active archive search returned an out-of-range count")
		}
	} else {
		// Read the compact ranges directly rather than expanding a busy day's
		// SEARCH result into an additional allocation per matching message.
		set, ok := data.All.(imapv2.UIDSet)
		if !ok || set.Dynamic() {
			return lastUID, errors.New("active archive search returned an invalid UID set")
		}
		for _, span := range set {
			lo, hi := min(uint32(span.Start), uint32(span.Stop)), max(uint32(span.Start), uint32(span.Stop))
			if lo <= lastUID || hi > upperUID {
				return lastUID, errors.New("active archive search returned an out-of-range UID")
			}
			if first == 0 || lo < first {
				first = lo
			}
		}
	}
	if first == 0 {
		return upperUID, nil
	}
	if first <= lastUID || first > upperUID {
		return lastUID, errors.New("active archive search returned an out-of-range UID")
	}
	return first - 1, nil
}
