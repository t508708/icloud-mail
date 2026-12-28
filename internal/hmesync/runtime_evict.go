package hmesync

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"icloud-api/internal/store"
)

const runtimeAccountLimit = 4096

var errRuntimeCapacity = errors.New("account runtime capacity reached")

type runtimeFlow struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type runtimeAccountFlows struct {
	flows    map[*runtimeFlow]struct{}
	evicting bool
	eviction *runtimeEviction
}

type runtimeEviction struct {
	done chan struct{}
	err  error
}

func (s *Service) beginRuntimeFlow(ctx context.Context, accountID int64) (context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	s.runtimeFlowMu.Lock()
	if s.runtimeFlows == nil {
		s.runtimeFlows = make(map[int64]*runtimeAccountFlows)
	}
	state := s.runtimeFlows[accountID]
	if state == nil {
		if len(s.runtimeFlows) >= runtimeAccountLimit {
			s.runtimeFlowMu.Unlock()
			return nil, nil, wrapError(CodeUpstreamError, ErrUpstream, errRuntimeCapacity)
		}
		state = &runtimeAccountFlows{flows: make(map[*runtimeFlow]struct{})}
		s.runtimeFlows[accountID] = state
	}
	if state.evicting {
		s.runtimeFlowMu.Unlock()
		return nil, nil, wrapError(CodeAccountChanged, ErrAccountChanged, nil)
	}
	flowCtx, cancel := context.WithCancel(ctx)
	flow := &runtimeFlow{cancel: cancel, done: make(chan struct{})}
	state.flows[flow] = struct{}{}
	s.retainAuthGeneration(accountID)
	s.runtimeFlowMu.Unlock()
	var once sync.Once
	return flowCtx, func() {
		once.Do(func() {
			cancel()
			s.runtimeFlowMu.Lock()
			delete(state.flows, flow)
			s.releaseAuthGeneration(accountID)
			close(flow.done)
			if len(state.flows) == 0 && !state.evicting {
				delete(s.runtimeFlows, accountID)
			}
			s.runtimeFlowMu.Unlock()
		})
	}, nil
}

func (s *Service) EvictLockedAccount(accountID int64) {
	s.clearRuntimeChallenges(accountID)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.EvictRuntimeAccount(ctx, accountID)
}

// EvictRuntimeAccount cancels old account work and waits for its publication and
// cleanup to finish before allowing replacement flows to start.
func (s *Service) EvictRuntimeAccount(ctx context.Context, accountID int64) error {
	if accountID < 1 {
		return errors.New("账号 ID 无效")
	}
	s.runtimeFlowMu.Lock()
	if s.runtimeFlows == nil {
		s.runtimeFlows = make(map[int64]*runtimeAccountFlows)
	}
	state := s.runtimeFlows[accountID]
	if state == nil {
		state = &runtimeAccountFlows{flows: make(map[*runtimeFlow]struct{})}
		s.runtimeFlows[accountID] = state
	}
	if state.evicting {
		eviction := state.eviction
		s.runtimeFlowMu.Unlock()
		select {
		case <-eviction.done:
			return eviction.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	eviction := &runtimeEviction{done: make(chan struct{})}
	state.evicting, state.eviction = true, eviction
	var flows []*runtimeFlow
	for flow := range state.flows {
		flows = append(flows, flow)
	}
	s.runtimeFlowMu.Unlock()
	var result error
	handedOff := false
	finalizeEviction := func(finalErr error) {
		s.runtimeFlowMu.Lock()
		eviction.err = finalErr
		state.evicting = false
		close(eviction.done)
		if len(state.flows) == 0 {
			delete(s.runtimeFlows, accountID)
		}
		s.runtimeFlowMu.Unlock()
	}
	defer func() {
		if handedOff {
			return
		}
		finalizeEviction(result)
	}()
	s.invalidateAutomaticLogin(accountID)
	s.EvictAccountTransport(accountID)
	for _, flow := range flows {
		flow.cancel()
	}
	for i, flow := range flows {
		select {
		case <-flow.done:
		case <-ctx.Done():
			result = ctx.Err()
			remaining := append([]*runtimeFlow(nil), flows[i:]...)
			handedOff = true
			// 未确认所有旧 flow 收敛前绝不提前解除 evicting，交由后台收尾等待全部退出后再放行。
			go func(finalErr error) {
				for _, pending := range remaining {
					<-pending.done
				}
				finalizeEviction(finalErr)
			}(result)
			return result
		}
	}
	release, err := s.acquireOperation(ctx, accountID)
	if err != nil {
		result = err
		return result
	}
	defer release()
	ids := s.clearRuntimeChallenges(accountID)
	// 再次失效覆盖等待当前操作期间创建的自动认证。
	s.invalidateAutomaticLogin(accountID)
	s.EvictAccountTransport(accountID)
	resolver, ok := s.localCodeCoordinator.(LocalCodeChallengeResolver)
	if !ok {
		return nil
	}
	for _, id := range ids {
		if err := resolver.ResolveChallenge(ctx, accountID, id, "failed"); err != nil && !errors.Is(err, store.ErrNotFound) && !errors.Is(err, sql.ErrNoRows) {
			result = errors.Join(result, err)
		}
	}
	return result
}

func (s *Service) clearRuntimeChallenges(accountID int64) []string {
	s.challengeMu.Lock()
	var ids []string
	for id, flow := range s.challenges {
		if flow.accountID == accountID {
			ids = append(ids, id)
			delete(s.challenges, id)
		}
	}
	delete(s.accountFlows, accountID)
	if flow, ok := s.accountAuthChallenges[accountID]; ok {
		ids = append(ids, flow.id)
		delete(s.accountAuthChallenges, accountID)
	}
	s.challengeMu.Unlock()
	return ids
}
