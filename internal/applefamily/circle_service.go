package applefamily

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"icloud-api/internal/applenative"
)

const circleSessionTTL = 2 * time.Minute
const circleSessionLimit = 1024

type CircleStartResult struct {
	Status    string    `json:"status"`
	CircleID  string    `json:"circle_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

type CircleStatusResult struct {
	Status   string        `json:"status"`
	CircleID string        `json:"circle_id"`
	Session  *NativeStatus `json:"session,omitempty"`
}

type CircleApproveResult struct {
	Transaction string `json:"txnid"`
	PairingCode string `json:"pairing_code"`
	ExpiresIn   int    `json:"expires_in"`
	Status      string `json:"status"`
}

type circleRequester struct {
	id          string
	accountID   int64
	adminID     int64
	challengeID string
	adsid       string
	transaction string
	idmsData    string
	client      *applenative.CircleClient
	status      string
	session     *NativeStatus
	expiresAt   time.Time
}

type circleResponder struct {
	mu             sync.Mutex
	flowID         string
	phase          string
	busy           bool
	processingStep int
	processingDone chan struct{}
	step1Done      chan struct{}
	step3          string
	step3ExpiresAt time.Time
	accountID      int64
	adminID        int64
	handle         string
	adsid          string
	transaction    string
	idmsData       string
	responder      *applenative.CircleResponder
	expiresAt      time.Time
}

func (s *Service) pruneCircleSessionsLocked() {
	now := s.now()
	for id, req := range s.circleRequesters {
		if !now.Before(req.expiresAt) {
			delete(s.circleRequesters, id)
		}
	}
	for tx, resp := range s.circleResponders {
		if !now.Before(resp.expiresAt) {
			delete(s.circleResponders, tx)
		}
	}
}

// Reserve before network work. Removing a map entry leaves borrowed pointers
// intact until their operation returns; cleanup never mutates their PAKE state.
func (s *Service) reserveCircleSession() (func(), error) {
	s.circleMu.Lock()
	s.pruneCircleSessionsLocked()
	if len(s.circleRequesters)+len(s.circleResponders)+s.circlePending >= circleSessionLimit {
		s.circleMu.Unlock()
		return nil, ErrNativeAuthBusy
	}
	s.circlePending++
	s.circleMu.Unlock()
	return func() {
		s.circleMu.Lock()
		s.circlePending--
		s.circleMu.Unlock()
	}, nil
}

func (s *Service) clearAccountCircles(accountID int64, reasons ...string) {
	reason := "worker_stopped"
	if len(reasons) != 0 {
		reason = reasons[0]
	}
	s.circleMu.Lock()
	defer s.circleMu.Unlock()
	for id, req := range s.circleRequesters {
		if req.accountID == accountID {
			delete(s.circleRequesters, id)
		}
	}
	for tx, resp := range s.circleResponders {
		if resp.accountID == accountID {
			delete(s.circleResponders, tx)
			slog.Info("CIRCLE", "account_id", accountID, "flow_id", resp.flowID, "role", "responder", "result", "cleared", "reason", reason)
		}
	}
}

func (s *Service) closeCircle() {
	s.circleMu.Lock()
	defer s.circleMu.Unlock()
	s.circleRequesters = make(map[string]*circleRequester)
	s.circleResponders = make(map[string]*circleResponder)
}

func (s *Service) withCircleChallenge(ctx context.Context, accountID, adminID int64, id string, operation func(context.Context, *nativeChallenge) error) error {
	return s.withNativeAuthOperation(ctx, accountID, func(ctx context.Context) error {
		ch, err := s.checkedChallenge(ctx, accountID, adminID, id)
		if err != nil {
			return err
		}
		defer s.releaseNativeChallenge(ch)
		ctx, cancel := ch.operationContext(ctx)
		defer cancel()
		if err := s.withNativeAuthSource(ctx, ch, func() error { return nil }); err != nil {
			return err
		}
		return operation(ctx, ch)
	})
}

func (s *Service) StartCircleLogin(ctx context.Context, accountID, adminID int64, challengeID string) (CircleStartResult, error) {
	var result CircleStartResult
	err := s.withCircleChallenge(ctx, accountID, adminID, challengeID, func(ctx context.Context, ch *nativeChallenge) error {
		idms := ch.state.IDMSToken()
		if idms == "" || ch.state.ADSID == "" {
			return ErrChallengeExpired
		}
		release, err := s.reserveCircleSession()
		if err != nil {
			return err
		}
		defer release()
		pushToken, err := s.apsPushToken(ctx, accountID, "")
		if err != nil {
			return err
		}
		defer clear(pushToken)
		if len(pushToken) != 32 {
			return ErrAPSNotConfigured
		}
		dsid := strings.TrimSpace(ch.state.DSID)
		if dsid == "" && !ch.sourceMissing && ch.source.Status == "authenticated" {
			previous, err := s.cipher.DecryptNativeSession(accountID, ch.source.SessionCiphertext, accountAppleLoginID(ch.account))
			if err != nil {
				return err
			}
			if previous.ADSID == ch.state.ADSID {
				dsid = previous.DSID
			}
		}
		if dsid == "" {
			return fmt.Errorf("%w: missing Circle DSID", applenative.ErrCircleProtocol)
		}
		client, step0B64, err := applenative.NewCircleClient(dsid)
		if err != nil {
			return err
		}
		circleID := uuid.NewString()
		exp := s.now().Add(circleSessionTTL)
		err = s.withNativeAuthSource(ctx, ch, func() error {
			s.circleMu.Lock()
			defer s.circleMu.Unlock()
			s.pruneCircleSessionsLocked()
			for id, existing := range s.circleRequesters {
				if existing.accountID == accountID {
					delete(s.circleRequesters, id)
				}
			}
			s.circleRequesters[circleID] = &circleRequester{
				id:          circleID,
				accountID:   accountID,
				adminID:     adminID,
				challengeID: challengeID,
				adsid:       ch.state.ADSID,
				transaction: client.Transaction(),
				client:      client,
				status:      "waiting_responder",
				expiresAt:   exp,
			}
			result = CircleStartResult{Status: "waiting_responder", CircleID: circleID, ExpiresAt: exp}
			return nil
		})
		if err != nil {
			return err
		}
		if err := ch.client.SendCircleStep(ctx, applenative.CircleStepRequest{
			ADSID: ch.state.ADSID, Token: idms, Responder: false,
			Transaction: client.Transaction(), Step: 0, PAKE: step0B64, PushToken: pushToken,
		}); err != nil {
			s.circleMu.Lock()
			delete(s.circleRequesters, circleID)
			s.circleMu.Unlock()
			return err
		}
		return s.withNativeAuthSource(ctx, ch, func() error { return nil })
	})
	return result, err
}

func (s *Service) GetCircleLoginStatus(ctx context.Context, accountID, adminID int64, circleID string) (CircleStatusResult, error) {
	if _, err := s.repo.GetAccount(ctx, accountID); err != nil {
		return CircleStatusResult{}, err
	}
	s.circleMu.Lock()
	defer s.circleMu.Unlock()
	req := s.circleRequesters[circleID]
	if req == nil || req.accountID != accountID || req.adminID != adminID {
		return CircleStatusResult{}, ErrChallengeExpired
	}
	if !s.now().Before(req.expiresAt) && req.status != "authenticated" {
		req.status = "expired"
	}
	return CircleStatusResult{Status: req.status, CircleID: req.id, Session: req.session}, nil
}

func (s *Service) SubmitCirclePairing(ctx context.Context, accountID, adminID int64, challengeID, circleID, pairingCode string) (CircleStatusResult, error) {
	pairingCode = strings.TrimSpace(pairingCode)
	if len(pairingCode) != 6 || strings.Trim(pairingCode, "0123456789") != "" {
		return CircleStatusResult{}, applenative.ErrCircleProtocol
	}
	var result CircleStatusResult
	err := s.withCircleChallenge(ctx, accountID, adminID, challengeID, func(ctx context.Context, ch *nativeChallenge) error {
		s.circleMu.Lock()
		req := s.circleRequesters[circleID]
		if req == nil || req.accountID != accountID || req.adminID != adminID || req.challengeID != challengeID || !s.now().Before(req.expiresAt) {
			s.circleMu.Unlock()
			return ErrChallengeExpired
		}
		if req.status != "awaiting_pairing_code" {
			s.circleMu.Unlock()
			return applenative.ErrCircleProtocol
		}
		step2B64, proveErr := req.client.Prove(pairingCode)
		tx := req.transaction
		idmsData := req.idmsData
		s.circleMu.Unlock()
		if proveErr != nil {
			return proveErr
		}
		pushToken, err := s.apsPushToken(ctx, accountID, "")
		if err != nil {
			return err
		}
		defer clear(pushToken)
		if len(pushToken) != 32 {
			return ErrAPSNotConfigured
		}
		s.circleMu.Lock()
		if s.circleRequesters[circleID] != req || !s.now().Before(req.expiresAt) {
			s.circleMu.Unlock()
			return ErrChallengeExpired
		}
		req.status = "waiting_code_delivery"
		s.circleMu.Unlock()
		if err := ch.client.SendCircleStep(ctx, applenative.CircleStepRequest{
			ADSID:       ch.state.ADSID,
			Token:       ch.state.IDMSToken(),
			Responder:   false,
			Transaction: tx,
			Step:        2,
			IDMSData:    idmsData,
			PAKE:        step2B64,
			PushToken:   pushToken,
		}); err != nil {
			s.circleMu.Lock()
			if req.status == "waiting_code_delivery" {
				req.status = "awaiting_pairing_code"
			}
			s.circleMu.Unlock()
			return err
		}
		return s.withNativeAuthSource(ctx, ch, func() error {
			s.circleMu.Lock()
			defer s.circleMu.Unlock()
			if s.circleRequesters[circleID] != req || !s.now().Before(req.expiresAt) {
				return ErrChallengeExpired
			}
			result = CircleStatusResult{Status: req.status, CircleID: circleID, Session: req.session}
			return nil
		})
	})
	return result, err
}

func (s *Service) ApproveCirclePairing(ctx context.Context, accountID, adminID int64, handle string) (CircleApproveResult, error) {
	return s.approveCirclePairing(ctx, accountID, adminID, handle, false)
}

func (s *Service) approveCirclePairing(ctx context.Context, accountID, adminID int64, handle string, holdingDeciding bool) (CircleApproveResult, error) {
	if _, err := uuid.Parse(handle); err != nil {
		return CircleApproveResult{}, ErrAPSAction
	}
	var result CircleApproveResult
	err := s.withNativeAuthOperation(ctx, accountID, func(ctx context.Context) error {
		worker, notice := s.apsApprovalWithMode(accountID, adminID, handle, holdingDeciding)
		if worker == nil || notice.Command != 700 || notice.CircleStep != 1 {
			return ErrAPSEventUnavailable
		}
		release, err := s.reserveCircleSession()
		if err != nil {
			return err
		}
		defer release()
		if err := s.approvalWorkerFence(ctx, worker); err != nil {
			return err
		}
		ctx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(worker.ctx, cancel)
		defer func() { stop(); cancel() }()
		device, err := s.repo.GetNativeDevice(ctx, accountID)
		if err != nil {
			return err
		}
		conn, err := s.openFamily(ctx, accountID)
		if err != nil {
			return err
		}
		defer conn.close()
		if notice.ADSID != "" && notice.ADSID != conn.secrets.ADSID {
			return ErrAPSEventUnavailable
		}
		if !hasRefreshableHeartbeat(conn.secrets) {
			return ErrAPSHeartbeat
		}
		if len(conn.creds.APSToken) != 32 {
			return ErrAPSNotConfigured
		}
		responder, step1B64, err := applenative.NewCircleResponder(conn.secrets.DSID, notice.CircleTransaction, notice.IDMSData, notice.PAKE)
		if err != nil {
			return err
		}
		gsaClient := s.deviceGSAClient(conn)
		defer gsaClient.Close()
		resp := &circleResponder{
			flowID: uuid.NewString(), phase: "issuing_step1", step1Done: make(chan struct{}),
			accountID: accountID, adminID: adminID, handle: handle, adsid: conn.secrets.ADSID,
			transaction: notice.CircleTransaction, idmsData: notice.IDMSData,
			responder: responder, expiresAt: s.now().Add(circleSessionTTL),
		}
		defer close(resp.step1Done)
		guard := func(publish func() error) error {
			return s.lockFamilyAccount(ctx, accountID, func() error {
				if err := s.checkFamilyConnection(ctx, conn); err != nil {
					return err
				}
				current, err := s.repo.GetNativeDevice(ctx, accountID)
				if err != nil {
					return err
				}
				if current.DeviceCiphertext != device.DeviceCiphertext {
					return ErrAPSEventUnavailable
				}
				if err := s.approvalWorkerFence(ctx, worker); err != nil {
					return err
				}
				return publish()
			})
		}
		if err := guard(func() error {
			s.apsMu.Lock()
			defer s.apsMu.Unlock()
			if s.apsWorkers[accountID] == worker && worker.ctx.Err() == nil {
				for i := range worker.events {
					event := &worker.events[i]
					if event.public.Transaction == handle && event.notice.Command == 700 &&
						event.notice.CircleStep == 1 && apsPendingApproval(*event, s.now()) {
						s.circleMu.Lock()
						s.pruneCircleSessionsLocked()
						if s.circleResponders[notice.CircleTransaction] != nil {
							s.circleMu.Unlock()
							return ErrAPSEventUnavailable
						}
						s.circleResponders[notice.CircleTransaction] = resp
						s.circleMu.Unlock()
						event.consumed = true
						event.processing = true
						return nil
					}
				}
			}
			return ErrAPSEventUnavailable
		}); err != nil {
			return err
		}
		defer s.finishApprovalProcessing(worker, handle)
		started := time.Now()
		beforeRetry := func() error {
			return guard(func() error {
				s.circleMu.Lock()
				live := s.circleResponders[notice.CircleTransaction] == resp && s.now().Before(resp.expiresAt)
				s.circleMu.Unlock()
				if !live {
					return ErrChallengeExpired
				}
				return nil
			})
		}
		if err := s.withHeartbeatTokenUnlocked(ctx, conn, gsaClient, beforeRetry, shouldRefreshCircleHeartbeat, func(token string) error {
			return gsaClient.SendCircleStep(ctx, applenative.CircleStepRequest{
				ADSID:       conn.secrets.ADSID,
				Token:       token,
				Responder:   true,
				Transaction: notice.CircleTransaction,
				Step:        1,
				IDMSData:    notice.IDMSData,
				PAKE:        step1B64,
				PushToken:   conn.creds.APSToken,
			})
		}); err != nil {
			resp.mu.Lock()
			resp.phase = "failed"
			resp.mu.Unlock()
			var upstream *applenative.CircleStepError
			confirmedUnsent := !errors.As(err, &upstream) || !upstream.DeliveryUnknown
			if confirmedUnsent {
				s.circleMu.Lock()
				if s.circleResponders[notice.CircleTransaction] == resp {
					delete(s.circleResponders, notice.CircleTransaction)
				}
				s.circleMu.Unlock()
			}
			s.logCircle(worker, notice, resp.flowID, "responder", "failed", "error", "step1_send_failed", started, err)
			s.apsMu.Lock()
			for i := range worker.events {
				if worker.events[i].public.Transaction == handle {
					worker.events[i].public.Body = "本次配对批准结果未确认"
					if confirmedUnsent {
						worker.events[i].consumed = false
						worker.events[i].public.Body = "本次配对批准未发送成功，可重新批准"
					}
					break
				}
			}
			s.apsMu.Unlock()
			return err
		}
		err = guard(func() error {
			s.circleMu.Lock()
			live := s.circleResponders[notice.CircleTransaction] == resp && s.now().Before(resp.expiresAt)
			s.circleMu.Unlock()
			if !live {
				return ErrChallengeExpired
			}
			s.apsMu.Lock()
			for i := range worker.events {
				if worker.events[i].public.Transaction == handle {
					worker.events[i].public.RespondedAction = "pairing_code_issued"
					break
				}
			}
			s.apsMu.Unlock()

			resp.mu.Lock()
			resp.phase = "awaiting_step2"
			resp.mu.Unlock()

			result = CircleApproveResult{
				Transaction: handle,
				PairingCode: responder.PairingCode(),
				ExpiresIn:   int(circleSessionTTL.Seconds()),
				Status:      "pairing_code_issued",
			}
			return nil
		})
		if err != nil {
			resp.mu.Lock()
			resp.phase = "failed"
			resp.mu.Unlock()
		}
		s.logCircle(worker, notice, resp.flowID, "responder", "issuing_step1", circleResult(err), "step1_send", started, err)
		return err
	})
	return result, err
}

func (s *Service) sendCircleResponderStep(ctx context.Context, worker *apsWorker, responder *circleResponder, step int, pake, idmsData string) error {
	return s.withNativeAuthOperation(ctx, worker.account.ID, func(ctx context.Context) error {
		device, err := s.repo.GetNativeDevice(ctx, worker.account.ID)
		if err != nil {
			return err
		}
		conn, err := s.openFamily(ctx, worker.account.ID)
		if err != nil {
			return err
		}
		defer conn.close()
		if conn.secrets.ADSID != responder.adsid {
			return ErrAPSEventUnavailable
		}
		if !hasRefreshableHeartbeat(conn.secrets) || len(conn.creds.APSToken) != 32 {
			return errors.New("missing circle responder credentials")
		}
		guard := func() error {
			return s.lockFamilyAccount(ctx, worker.account.ID, func() error {
				if err := s.checkFamilyConnection(ctx, conn); err != nil {
					return err
				}
				current, err := s.repo.GetNativeDevice(ctx, worker.account.ID)
				if err != nil {
					return err
				}
				if current.DeviceCiphertext != device.DeviceCiphertext {
					return ErrAPSEventUnavailable
				}
				if err := s.approvalWorkerFence(ctx, worker); err != nil {
					return err
				}
				s.circleMu.Lock()
				defer s.circleMu.Unlock()
				if s.circleResponders[responder.transaction] != responder || !s.now().Before(responder.expiresAt) {
					return ErrChallengeExpired
				}
				return nil
			})
		}
		if err := guard(); err != nil {
			return err
		}
		client := s.deviceGSAClient(conn)
		defer client.Close()
		if err := s.withHeartbeatTokenUnlocked(ctx, conn, client, guard, shouldRefreshCircleHeartbeat, func(token string) error {
			return client.SendCircleStep(ctx, applenative.CircleStepRequest{
				ADSID: conn.secrets.ADSID, Token: token, Responder: true,
				Transaction: responder.transaction, Step: step, IDMSData: idmsData, PAKE: pake, PushToken: conn.creds.APSToken,
			})
		}); err != nil {
			return err
		}
		return guard()
	})
}

func shouldRefreshCircleHeartbeat(err error) bool {
	var stepErr *applenative.CircleStepError
	if errors.As(err, &stepErr) && stepErr != nil && stepErr.DeliveryUnknown {
		return false
	}
	return errors.Is(err, applenative.ErrNativeSessionExpired) || errors.Is(err, applenative.ErrDeviceIdentityRequired)
}

func (s *Service) handleCircleAPSNotice(w *apsWorker, notice applenative.APSNotice) {
	started := time.Now()
	step, ok := applenative.PeekCirclePAKEStep(notice.PAKE)
	flow := circleNoticeID(notice.CircleTransaction)
	log := func(role, phase, result, reason string, err error) {
		s.logCircle(w, notice, flow, role, phase, result, reason, started, err)
	}
	if notice.CircleErrorCode != nil && *notice.CircleErrorCode != 0 {
		log("unknown", "received", "error", "apple_error", nil)
		return
	}
	if notice.Command != 700 || notice.CircleTransaction == "" || !ok {
		log("unknown", "received", "ignored", "invalid_pake", nil)
		return
	}
	s.circleMu.Lock()
	resp := s.circleResponders[notice.CircleTransaction]
	var req *circleRequester
	for _, candidate := range s.circleRequesters {
		if candidate.accountID == w.account.ID && candidate.transaction == notice.CircleTransaction {
			req = candidate
			break
		}
	}
	s.circleMu.Unlock()
	if resp != nil && resp.accountID == w.account.ID && (step == 2 || step == 4) {
		flow = resp.flowID
		if resp.step1Done != nil {
			select {
			case <-resp.step1Done:
			case <-w.ctx.Done():
				log("responder", "issuing_step1", "ignored", "worker_stopped", nil)
				return
			}
		}
		s.circleMu.Lock()
		live := s.circleResponders[notice.CircleTransaction] == resp && s.now().Before(resp.expiresAt)
		s.circleMu.Unlock()
		if !live {
			log("responder", "received", "ignored", "expired", nil)
			return
		}
		resp.mu.Lock()
		phase := resp.phase
		if resp.busy && step == 4 && resp.processingStep == 2 {
			done := resp.processingDone
			resp.mu.Unlock()
			select {
			case <-done:
				s.handleCircleAPSNotice(w, notice)
			case <-w.ctx.Done():
				log("responder", phase, "ignored", "worker_stopped", nil)
			}
			return
		}
		if resp.busy || phase == "completed" || step == 2 && phase == "step3_sent" {
			resp.mu.Unlock()
			log("responder", phase, "ignored", "duplicate_ignored", nil)
			return
		}
		if step == 2 && phase != "awaiting_step2" || step == 4 && phase != "step3_sent" {
			resp.mu.Unlock()
			log("responder", phase, "ignored", "unexpected_phase", nil)
			return
		}
		resp.busy = true
		resp.processingStep = step
		resp.processingDone = make(chan struct{})
		if step == 2 {
			resp.phase = "verifying_step2"
		}
		resp.mu.Unlock()
		defer func() { resp.mu.Lock(); resp.busy = false; close(resp.processingDone); resp.mu.Unlock() }()
		ctx, cancel := context.WithTimeout(w.ctx, 60*time.Second)
		defer cancel()
		idms := notice.IDMSData
		if idms == "" {
			idms = resp.idmsData
		}
		reason := "step3_send"
		err := s.approvalWorkerFence(ctx, w)
		var pake string
		if err == nil && step == 2 {
			if err = resp.responder.VerifyStep2Proof(notice.PAKE); err != nil {
				reason = "proof_mismatch"
			} else {
				pake = resp.step3
				if !s.now().Before(resp.step3ExpiresAt) {
					pake = ""
				}
				if pake == "" {
					var code TrustedDeviceCodeResult
					code, err = s.GenerateTrustedDeviceCode(ctx, w.account.ID)
					if err != nil {
						reason = "device_code_failed"
					} else {
						pake, err = resp.responder.SealStep3(code.Code)
						resp.step3 = pake
						resp.step3ExpiresAt = code.GeneratedAt.Add(time.Duration(code.ExpiresIn) * time.Second)
					}
				}
			}
		} else if err == nil {
			reason = "step5_send"
			pake, err = resp.responder.RespondStep4(notice.PAKE)
		}
		if err == nil {
			sendStep := 3
			if step == 4 {
				sendStep = 5
			}
			err = s.sendCircleResponderStep(ctx, w, resp, sendStep, pake, idms)
		}
		resp.mu.Lock()
		if err != nil {
			resp.phase = phase
		} else if step == 2 {
			resp.phase = "step3_sent"
		} else {
			resp.phase = "completed"
		}
		phase = resp.phase
		resp.mu.Unlock()
		if err == nil {
			s.apsMu.Lock()
			for i := range w.events {
				if w.events[i].public.Transaction == resp.handle {
					w.events[i].public.RespondedAction = "code_sent"
					w.events[i].public.Body = "设备验证码已发送，等待新设备完成配对"
					if step == 4 {
						w.events[i].public.Body = "设备配对流程已完成"
					}
					break
				}
			}
			s.apsMu.Unlock()
		}
		log("responder", phase, circleResult(err), reason, err)
		return
	}
	if req != nil && (step == 1 || step == 3) {
		s.circleMu.Lock()
		if s.circleRequesters[req.id] != req || !s.now().Before(req.expiresAt) {
			s.circleMu.Unlock()
			log("requester", "received", "ignored", "expired", nil)
			return
		}
		if step == 1 {
			if req.status != "waiting_responder" {
				s.circleMu.Unlock()
				log("requester", "received", "ignored", "duplicate_ignored", nil)
				return
			}
			err := req.client.AcceptStep1(notice.PAKE)
			if err == nil {
				req.idmsData, req.status = notice.IDMSData, "awaiting_pairing_code"
			} else {
				req.status = "failed"
			}
			s.circleMu.Unlock()
			log("requester", "step1_received", circleResult(err), "accept_step1", err)
			return
		}
		if req.status != "waiting_code_delivery" {
			s.circleMu.Unlock()
			log("requester", "received", "ignored", "unexpected_phase", nil)
			return
		}
		code, err := req.client.ReceiveStep3(notice.PAKE)
		req.status = "verifying_code"
		if err != nil {
			req.status = "failed"
		}
		s.circleMu.Unlock()
		if err != nil {
			log("requester", "failed", "error", "receive_step3", err)
			return
		}
		ctx, cancel := context.WithTimeout(w.ctx, 45*time.Second)
		defer cancel()
		method := "trusted_device"
		auth, err := s.VerifyNativeCode(ctx, w.account.ID, req.adminID, req.challengeID, code, &method, nil)
		s.circleMu.Lock()
		if err == nil && auth.Status == "authenticated" {
			req.status, req.session = "authenticated", auth.Session
		} else {
			req.status = "failed"
		}
		s.circleMu.Unlock()
		log("requester", "step3_received", circleResult(err), "verify_code", err)
		return
	}
	reason := "transaction_missing"
	if resp != nil || req != nil {
		reason = "pake_step_mismatch"
	}
	if step == 0 && notice.CircleStep == 1 {
		reason = "awaiting_approval"
	}
	log("unknown", "received", "ignored", reason, nil)
}

func circleNoticeID(tx string) string {
	sum := sha256.Sum256([]byte(tx))
	return hex.EncodeToString(sum[:4])
}

func circleResult(err error) string {
	if err != nil {
		return "error"
	}
	return "ok"
}

func (s *Service) logCircle(w *apsWorker, notice applenative.APSNotice, flow, role, phase, result, reason string, started time.Time, err error) {
	step, ok := applenative.PeekCirclePAKEStep(notice.PAKE)
	if !ok {
		step = -1
	}
	if errors.Is(err, applenative.ErrNativeSessionExpired) {
		reason = "heartbeat_expired"
	}
	fields := []any{"account_id", w.account.ID, "flow_id", flow, "cmd", notice.Command,
		"aps_step", notice.CircleStep, "pake_step", step, "role", role, "phase", phase,
		"result", result, "reason", reason, "elapsed_ms", time.Since(started).Milliseconds(),
		"has_pake", notice.PAKE != "", "has_idmsdata", notice.IDMSData != ""}
	var upstream *applenative.CircleStepError
	if errors.As(err, &upstream) {
		fields = append(fields, "http_status", upstream.HTTPStatus)
		if upstream.Code != nil {
			fields = append(fields, "ec", *upstream.Code)
		}
	} else if notice.CircleErrorCode != nil {
		fields = append(fields, "ec", *notice.CircleErrorCode)
	}
	slog.Info("CIRCLE", fields...)
}
