package applefamily

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type sidecarAffinityRepository interface {
	GetAccountSidecarNode(context.Context, int64) (string, error)
	BindAccountSidecarNode(context.Context, domain.Account, string) (string, error)
	CommitAccountSidecarNode(context.Context, store.AccountRuntimeLease, store.DeviceGeneration, string) error
	CommitAccountSidecarNodeFrom(context.Context, store.AccountRuntimeLease, store.DeviceGeneration, string, string) error
}

func (s *Service) selectedSidecar(ctx context.Context, account domain.Account) (*applenative.DeviceSidecarClient, error) {
	if s.sidecarPool == nil {
		if s.sidecar == nil {
			return nil, applenative.ErrSidecarNotConfigured
		}
		return s.sidecar, nil
	}
	repo, ok := s.repo.(sidecarAffinityRepository)
	if !ok {
		return nil, ErrRuntimeNotConfigured
	}
	node, err := repo.GetAccountSidecarNode(ctx, account.ID)
	if err == nil {
		return s.sidecarPool.Node(node)
	}
	if !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	identity, err := s.egressIdentityForAccount(account)
	if err != nil {
		return nil, err
	}
	group := identity.Fingerprint()
	if mapped, exists := s.cfg.DeviceSidecarEgressGroups[group]; exists {
		group = mapped
	} else if identity.Endpoint == "" && len(identity.Chain) == 0 && identity.Protocol == "" {
		group = ""
	} else if len(s.cfg.DeviceSidecarEgressGroups) == 0 && s.sidecarPool.HasSingleDefaultNode() {
		// Single-node default deployments isolate egress per request via
		// proxy_url + require_proxy on the sidecar; multi-node or explicitly
		// routed pools remain fail-closed for unmapped proxy fingerprints.
		group = ""
	}
	node, err = s.sidecarPool.SelectNode(group)
	if err != nil {
		return nil, err
	}
	node, err = repo.BindAccountSidecarNode(ctx, account, node)
	if err != nil {
		return nil, err
	}
	return s.sidecarPool.Node(node)
}

func (s *Service) SidecarDiagnostics(ctx context.Context) []applenative.SidecarNodeDiagnostics {
	if s.sidecarPool != nil {
		return s.sidecarPool.Diagnostics(ctx)
	}
	if s.sidecar == nil {
		return []applenative.SidecarNodeDiagnostics{}
	}
	item := applenative.SidecarNodeDiagnostics{Node: "default", Status: "unavailable"}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if diag, err := s.sidecar.Diagnostics(ctx); err == nil {
		item.Healthy = true
		item.Status = "ok"
		diag.Status = "ok"
		diag.LibrarySHA256 = ""
		item.Diagnostics = diag
	}
	return []applenative.SidecarNodeDiagnostics{item}
}

// MigrateSidecarAccount restores durable material before changing account routing.
func (s *Service) MigrateSidecarAccount(ctx context.Context, accountID int64, node string, ownerEpoch int64, generationNo, revision int) error {
	if s.sidecarPool == nil {
		return applenative.ErrSidecarNotConfigured
	}
	repo, ok := s.repo.(interface {
		sidecarAffinityRepository
		GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
		GetAccountLease(context.Context, int64) (store.AccountRuntimeLease, error)
	})
	if !ok {
		return ErrRuntimeNotConfigured
	}
	s.apsMu.Lock()
	runtime := s.runtime
	s.apsMu.Unlock()
	if runtime == nil {
		return ErrRuntimeNotOwner
	}
	if err := runtime.fence(ctx, accountID); err != nil {
		return err
	}
	runtime.mu.Lock()
	a := runtime.accounts[accountID]
	runtime.mu.Unlock()
	if a == nil {
		return ErrRuntimeNotOwner
	}
	select {
	case <-a.op:
		defer func() { a.op <- struct{}{} }()
	case <-ctx.Done():
		return ctx.Err()
	case <-a.ctx.Done():
		return ErrRuntimeNotOwner
	}
	var reconnect bool
	var stopped, committed bool
	var sourceNode string
	var sameNode bool
	var stoppedWorker *apsWorker
	err := s.withAccountLock(ctx, accountID, func() error {
		if err := runtime.fence(ctx, accountID); err != nil {
			return err
		}
		lease, err := repo.GetAccountLease(ctx, accountID)
		if err != nil {
			return err
		}
		if lease.OwnerEpoch != ownerEpoch {
			return ErrRuntimeNotOwner
		}
		generation, err := repo.GetActiveDeviceGeneration(ctx, accountID)
		if err != nil {
			return err
		}
		if generation.GenerationNo != generationNo || generation.ProfileRevision != revision {
			return store.ErrDeviceFirstConflict
		}
		account, err := s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		if err := s.certificateRotationAllowed(ctx, accountID); err != nil {
			return err
		}
		sourceNode, err = repo.GetAccountSidecarNode(ctx, accountID)
		if err != nil {
			return err
		}
		if _, err := s.sidecarPool.Node(node); err != nil {
			return err
		}
		sourceOffline := false
		if strings.TrimSpace(sourceNode) != "" {
			if _, srcErr := s.sidecarPool.Node(sourceNode); errors.Is(srcErr, applenative.ErrSidecarNodeUnknown) {
				sourceOffline = true
			} else if srcErr != nil {
				return srcErr
			}
		}
		if !sourceOffline {
			if _, err := s.selectedSidecar(ctx, account); err != nil {
				return err
			}
			same, err := s.sidecarPool.SameNodeContext(ctx, sourceNode, node)
			if err != nil {
				return err
			}
			if same {
				sameNode = true
				return nil
			}
		} else if strings.EqualFold(strings.TrimSpace(sourceNode), strings.TrimSpace(node)) {
			return applenative.ErrSidecarNodeUnknown
		}
		s.apsMu.Lock()
		worker := s.apsWorkers[accountID]
		reconnect = worker != nil && worker.ctx.Err() == nil
		s.apsMu.Unlock()
		stoppedWorker = s.detachAPSWorker(accountID, true)
		stopped = true
		return nil
	})
	s.waitAPSWorkerStopped(stoppedWorker)
	if err == nil && !sameNode {
		err = s.withAccountLock(ctx, accountID, func() error {
			if err := runtime.fence(ctx, accountID); err != nil {
				return err
			}
			lease, err := repo.GetAccountLease(ctx, accountID)
			if err != nil {
				return err
			}
			if lease.OwnerEpoch != ownerEpoch {
				return ErrRuntimeNotOwner
			}
			generation, err := repo.GetActiveDeviceGeneration(ctx, accountID)
			if err != nil {
				return err
			}
			if generation.GenerationNo != generationNo || generation.ProfileRevision != revision {
				return store.ErrDeviceFirstConflict
			}
			account, err := s.repo.GetAccount(ctx, accountID)
			if err != nil {
				return err
			}
			if err := s.certificateRotationAllowed(ctx, accountID); err != nil {
				return err
			}
			currentSource, err := repo.GetAccountSidecarNode(ctx, accountID)
			if err != nil {
				return err
			}
			if currentSource != sourceNode {
				return store.ErrDeviceFirstConflict
			}
			bundle, err := runtime.decodeBundle(account, generation)
			if err != nil {
				return err
			}
			if bundle.Snapshot == nil {
				return ErrAuthRequired
			}
			target, err := s.sidecarPool.Node(node)
			if err != nil {
				return err
			}
			identifier, err := decodeDeviceID(bundle.Identity.IdentifierB64)
			if err != nil {
				return err
			}
			defer clear(identifier)
			if err := runtime.fence(ctx, accountID); err != nil {
				return err
			}
			if err = target.RestoreSnapshot(ctx, identifier, *bundle.Snapshot); err != nil {
				return err
			}
			token, err := s.apsPushToken(ctx, accountID, bundle.Identity.APSTokenB64)
			if err != nil {
				return err
			}
			defer clear(token)
			proxy, requireProxy, proxyErr := s.resolveAccountEgress(ctx, account)
			if proxyErr != nil {
				return proxyErr
			}
			if requireProxy && strings.TrimSpace(proxy.Endpoint) == "" {
				return applenative.ErrSidecarProxyRequired
			}
			proxyURL, upstreamProxyURL, err := normalizeSidecarProxyChain(proxy)
			if err != nil {
				return err
			}
			mac, err := s.persistentDeviceMAC(ctx, accountID, bundle.Identity)
			if err != nil {
				return err
			}
			hwProfile := applenative.ResolveDeviceHardwareProfile(bundle.Identity)
			target = target.WithDeviceOptions(applenative.SidecarDeviceOptions{
				ProxyURL:         proxyURL,
				UpstreamProxyURL: upstreamProxyURL,
				UserAgent:        hwProfile.AKDUserAgent,
				OSVersion:        hwProfile.OSVersion,
				RequireProxy:     requireProxy,
				IdentityVersion:  bundle.Identity.IdentityVersion,
				MACAddress:       mac,
			})
			if _, err = target.GetHeaders(ctx, identifier, bundle.Identity.SerialNumber, token, applenative.ResolveDeviceHardwareProfile(bundle.Identity)); err != nil {
				return err
			}
			if err = runtime.fence(ctx, accountID); err != nil {
				return err
			}
			if err = repo.CommitAccountSidecarNodeFrom(ctx, lease, generation, sourceNode, node); err != nil {
				return err
			}
			committed = true
			return nil
		})
	}
	if reconnect && stopped {
		reconnectCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		var reconnectErr error
		if _, reconnectErr = s.certificateRotationLease(reconnectCtx, accountID, ownerEpoch); reconnectErr == nil {
			// Read durable routing even when commit returned an ambiguous transport error.
			var current string
			current, reconnectErr = repo.GetAccountSidecarNode(reconnectCtx, accountID)
			if reconnectErr == nil && !committed && current != sourceNode && current != node {
				reconnectErr = store.ErrDeviceFirstConflict
			}
			if reconnectErr == nil {
				_, reconnectErr = s.ConnectAPS(reconnectCtx, accountID, 0)
			}
		}
		err = errors.Join(err, reconnectErr)
	}
	return err
}

func (s *Service) EgressHealth() []EgressSnapshot {
	if s.breaker == nil {
		return []EgressSnapshot{}
	}
	return s.breaker.Snapshots()
}

type RuntimeHealth struct {
	Mode            string `json:"mode"`
	Running         bool   `json:"running"`
	OwnedAccounts   int    `json:"owned_accounts"`
	UnhealthyLeases int    `json:"unhealthy_leases"`
}

func (s *Service) RuntimeHealth() RuntimeHealth {
	result := RuntimeHealth{Mode: s.cfg.DeviceRuntimeMode}
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r == nil {
		return result
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	result.Running = r.ctx.Err() == nil && !r.stopping
	result.OwnedAccounts = len(r.accounts)
	for _, a := range r.accounts {
		if a.draining || a.ctx.Err() != nil || !r.now().Before(a.stopAt) {
			result.UnhealthyLeases++
		}
	}
	return result
}
